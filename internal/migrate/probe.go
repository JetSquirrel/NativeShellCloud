package migrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/model"
)

func probeSample(c model.Collection, tag string) map[string]any {
	sample := map[string]any{}
	for _, f := range c.Fields {
		if f.Type != "string" {
			continue
		}
		s := tag
		if len(s) > f.Max {
			s = s[:f.Max]
		}
		if len(s) < f.Min {
			s += strings.Repeat("a", f.Min-len(s))
		}
		sample[f.Name] = s
	}
	return sample
}

func apiCode(err error) string {
	var ae *backend.APIError
	if errors.As(err, &ae) {
		return ae.Code
	}
	if err == nil {
		return "ok"
	}
	return "error: " + err.Error()
}

// probe runs write and isolation checks on the real target before switch.
// Only two probe users may write (write state "probe"); they and their rows
// are removed afterwards. Returns the number of checks passed.
func (e *Env) probe(ctx context.Context, tb backend.Backend, expected *backend.Snapshot, kind string) (n int, err error) {
	if err := tb.SetState(ctx, backend.StateProbe, ""); err != nil {
		return 0, err
	}
	stamp := backend.NowMS()
	p1 := backend.SimIdentity(kind, fmt.Sprintf("probe-1-%d@nshc.invalid", stamp))
	p2 := backend.SimIdentity(kind, fmt.Sprintf("probe-2-%d@nshc.invalid", stamp))
	defer func() {
		removed, rerr := tb.RemoveProbes(ctx)
		if err == nil && rerr != nil {
			err = rerr
		}
		if want := min(len(e.P.App.Collections), 1); err == nil && removed != want {
			err = fmt.Errorf("expected to remove %d probe row(s), removed %d", want, removed)
		}
		if serr := tb.SetState(ctx, backend.StateImport, ""); err == nil && serr != nil {
			err = serr
		}
	}()
	for _, p := range []*backend.Identity{p1, p2} {
		if err := tb.AddProbe(ctx, p); err != nil {
			return n, err
		}
	}
	api := tb.API()
	if len(e.P.App.Collections) == 0 {
		// Nothing to write to: the app is a site. What can be checked is that
		// the gate lets the probe users in and keeps everyone else out.
		for _, c := range []struct {
			name string
			id   *backend.Identity
			ok   bool
		}{{"probe A signs in", p1, true}, {"probe B signs in", p2, true}, {"anonymous rejected", nil, false}} {
			serr := api.SignIn(ctx, c.id)
			if (serr == nil) != c.ok {
				return n, fmt.Errorf("%s: %s", c.name, apiCode(serr))
			}
			n++
		}
		return n, nil
	}
	coll := e.P.App.Collections[0]
	sample := coll.Sample("nshc probe")
	check := func(name string, ok bool, detail string) error {
		if !ok {
			return fmt.Errorf("%s: %s", name, detail)
		}
		n++
		return nil
	}

	rec, cerr := api.Create(ctx, p1, coll.Name, sample, "probe-1")
	if err := check("probe A creates", cerr == nil, apiCode(cerr)); err != nil {
		return n, err
	}
	again, cerr := api.Create(ctx, p1, coll.Name, sample, "probe-1")
	if err := check("retry with same request_id returns the same row", cerr == nil && again.ID == rec.ID, apiCode(cerr)); err != nil {
		return n, err
	}
	l2, lerr := api.List(ctx, p2, coll.Name)
	if err := check("probe B sees nothing of A or real users", lerr == nil && len(l2) == 0, fmt.Sprintf("%s, %d rows", apiCode(lerr), len(l2))); err != nil {
		return n, err
	}
	var boolField string
	for _, f := range coll.Fields {
		if f.Type == "boolean" {
			boolField = f.Name
		}
	}
	if boolField != "" {
		_, uerr := api.Update(ctx, p2, coll.Name, rec.ID, map[string]any{boolField: true})
		if err := check("probe B cannot update A's row", apiCode(uerr) == "not_found_or_forbidden", apiCode(uerr)); err != nil {
			return n, err
		}
	}
	derr := api.Delete(ctx, p2, coll.Name, rec.ID)
	if err := check("probe B cannot delete A's row", apiCode(derr) == "not_found_or_forbidden", apiCode(derr)); err != nil {
		return n, err
	}
	l1, lerr := api.List(ctx, p1, coll.Name)
	if err := check("probe A's row unchanged", lerr == nil && len(l1) == 1 && fmt.Sprint(l1[0].Fields) == fmt.Sprint(rec.Fields), apiCode(lerr)); err != nil {
		return n, err
	}
	_, aerr := api.List(ctx, nil, coll.Name)
	if err := check("anonymous rejected", apiCode(aerr) == "unauthenticated", apiCode(aerr)); err != nil {
		return n, err
	}

	// Real members: read through the real API path; writes must still be closed.
	subs := map[string]string{}
	for _, i := range expected.Identities {
		if i.Provider == kind {
			subs[i.AppUserID] = i.Subject
		}
	}
	wrote := false
	for _, u := range expected.Users {
		sub, ok := subs[u.ID]
		if !ok || u.Status != "active" || u.Probe {
			continue
		}
		id := &backend.Identity{Provider: kind, Subject: sub, Email: u.Email, EmailVerified: true}
		for _, c := range e.P.App.Collections {
			got, lerr := api.List(ctx, id, c.Name)
			var gotIDs, wantIDs []string
			for _, r := range got {
				gotIDs = append(gotIDs, r.ID)
			}
			for _, r := range firstPage(expected.Data[c.Name], u.ID) {
				wantIDs = append(wantIDs, r.ID)
			}
			if err := check(u.Email+" reads exactly own "+c.Name, lerr == nil && fmt.Sprint(gotIDs) == fmt.Sprint(wantIDs),
				fmt.Sprintf("%s, got %d want %d", apiCode(lerr), len(gotIDs), len(wantIDs))); err != nil {
				return n, err
			}
		}
		if !wrote {
			_, werr := api.Create(ctx, id, coll.Name, sample, "probe-real")
			if err := check("real member cannot write before switch", apiCode(werr) == "frozen", apiCode(werr)); err != nil {
				return n, err
			}
			wrote = true
		}
	}
	return n, nil
}

// firstPage is what List answers for one member: their oldest records, one
// page of them. Every record was compared before the probe (Compare).
func firstPage(all []backend.Record, owner string) []backend.Record {
	var own []backend.Record
	for _, r := range all {
		if r.OwnerID == owner {
			own = append(own, r)
		}
	}
	slices.SortFunc(own, func(a, b backend.Record) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return own[:min(len(own), backend.PageSize)]
}

// checkOldEnd confirms the retained source answers writes with 409 moved.
func (e *Env) checkOldEnd(ctx context.Context, sb backend.Backend, kind string, s *backend.Snapshot) error {
	if len(e.P.App.Collections) == 0 {
		// No collection to write to; the state the entry reads is the check.
		if st, _, err := sb.State(ctx); err != nil || st != backend.StateMoved {
			return fmt.Errorf("old end is %q (%v), want moved", st, err)
		}
		return nil
	}
	for _, i := range s.Identities {
		if i.Provider != kind {
			continue
		}
		var email string
		for _, u := range s.Users {
			if u.ID == i.AppUserID && u.Status == "active" {
				email = u.Email
			}
		}
		if email == "" {
			continue
		}
		id := &backend.Identity{Provider: kind, Subject: i.Subject, Email: email, EmailVerified: true}
		sample := e.P.App.Collections[0].Sample("after switch")
		_, err := sb.API().Create(ctx, id, e.P.App.Collections[0].Name, sample, "old-end-check")
		if apiCode(err) != "moved" {
			return fmt.Errorf("old end answered %s, want moved", apiCode(err))
		}
		return nil
	}
	return fmt.Errorf("no member identity on %s to test with", kind)
}
