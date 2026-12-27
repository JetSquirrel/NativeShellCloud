package migrate

import (
	"context"
	"fmt"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/provider"
)

// Destroy deletes a target: its database and what the adapter deployed for
// it. The target's record stays, marked destroyed, so its name is never
// given to another. The write end holds the app's only live data, so it is
// deleted only with writeEnd, which is how an app is taken down for good.
func (e *Env) Destroy(ctx context.Context, name string, writeEnd bool) error {
	unlock, err := e.lock("destroy")
	if err != nil {
		return err
	}
	defer unlock()
	t := e.S.Target(name)
	switch {
	case t == nil:
		return fmt.Errorf("no target named %s; run `nshc status`", name)
	case t.Status == "destroyed":
		return fmt.Errorf("%s was already destroyed", name)
	case (t.Name == e.S.Active || t.Status == "active") && !writeEnd:
		return fmt.Errorf("%s is the write end; migrate away from it first, or take the app down with --write-end", name)
	case writeEnd && e.S.Active == "":
		return fmt.Errorf("the project has no write end; %s is destroyed without --write-end", name)
	case writeEnd && t.Name != e.S.Active:
		return fmt.Errorf("%s is not the write end (%s is); --write-end is for that one only", name, e.S.Active)
	}
	if m := e.S.OpenMigration(); m != nil && (m.From == name || m.To == name) {
		return fmt.Errorf("%s is part of unfinished migration %s; run `nshc migrate --abort` first", name, m.ID)
	}
	if w := e.S.Watch; writeEnd && w != nil {
		// Left behind, it would check an app that is gone, and be billed for it.
		return fmt.Errorf("the app is watched from AWS (%s, %s), about $%.2f a month; run `nshc watch disable` first", w.Name, w.Region, w.Monthly)
	}
	prov, err := provider.Get(t.Kind)
	if err != nil {
		return err
	}
	// What the databases say outranks the file: an end that accepts writes is
	// never deleted here, whatever its record claims.
	records := "unknown number of"
	if t.Where != "" {
		switch real := prov.Real(e.Creds); {
		case t.Where == "local" && real:
			return fmt.Errorf("%s is a stand-in on this machine, and here %s targets are real (%s); run without the remote switch to destroy it", t.Name, t.Kind, prov.Label(e.Creds))
		case t.Where == "cloud" && !real:
			return fmt.Errorf("%s was made in a cloud account, and here %s targets are stand-ins (%s); set what it was deployed with (docs/real-cloud.md)", t.Name, t.Kind, prov.Label(e.Creds))
		}
	}
	if b, err := e.Open(ctx, t); err == nil {
		state, _, serr := b.State(ctx)
		if snap, xerr := b.Export(ctx); xerr == nil {
			records = fmt.Sprint(snap.Count())
		}
		b.Close()
		// A preview is open by design and was never the app's data.
		if serr != nil {
			if t.Status != "preparing" && !writeEnd && t.Status != "preview" {
				return fmt.Errorf("could not verify live write state of %s (refusing to delete an end that may still accept writes): %w", name, serr)
			}
			e.printf("! could not check live write state of %s: %v\n", name, serr)
		} else if state == backend.StateOpen && !writeEnd && t.Status != "preview" {
			return fmt.Errorf("%s accepts writes (write state open); it was left alone", name)
		}
	} else {
		if t.Status != "preparing" && !writeEnd && t.Status != "preview" {
			return fmt.Errorf("could not open %s to verify live write state (refusing to delete an end that may still accept writes): %w", name, err)
		}
		e.printf("! could not open %s to check live write state: %v\n", name, err)
	}
	res, err := prov.Resources(ctx, e.site(), t)
	if err != nil {
		return err
	}
	if f := provider.FilesResource(e.site(), t); f != "" {
		res = append(res, f)
	}
	e.row("Destroy", "%s  %s  · %s · %s records", t.Name, e.label(t.Kind), t.Status, records)
	for _, r := range res {
		if kept, ok := strings.CutPrefix(r, "kept: "); ok {
			e.row("Kept", "%s", kept)
		} else {
			e.row("Delete", "%s", r)
		}
	}
	for i := len(e.S.Migrations) - 1; i >= 0; i-- {
		if m := e.S.Migrations[i]; m.Phase == "done" {
			if m.From == name {
				e.printf("! %s is the end the app was last migrated from. Without it there is no copy of the data as it was before that migration.\n", name)
			}
			break
		}
	}
	question := "Delete " + name + "? This cannot be undone."
	if writeEnd {
		e.printf("! %s is the write end. Its records and members are the app's only live copy, and the app stops working.\n", name)
		question = "Take the app down and delete " + name + "? This cannot be undone."
	}
	if !e.confirm(question) {
		return fmt.Errorf("cancelled; nothing was deleted")
	}
	if err := prov.Destroy(ctx, e.site(), t); err != nil {
		return fmt.Errorf("%s was not destroyed, or only in part: %w", name, err)
	}
	if err := provider.DropFiles(ctx, e.site(), t); err != nil {
		return fmt.Errorf("%s was destroyed except for its files: %w", name, err)
	}
	t.Status = "destroyed"
	if writeEnd {
		e.S.Active = ""
	}
	if err := e.save(); err != nil {
		return err
	}
	e.printf("✓ %s destroyed\n", name)
	return nil
}
