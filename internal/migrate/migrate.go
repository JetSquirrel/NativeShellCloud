package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"nshc/internal/backend"
	"nshc/internal/files"
	"nshc/internal/project"
	"nshc/internal/provider"
)

func mustJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b) + "\n"
}

// Options control one migrate run.
type Options struct {
	To     string
	DryRun bool
	// SimulateDrop drops one record during Copy to show Verify blocking the switch.
	SimulateDrop bool
	// EntryCmd is a shell command that deploys the target's entry. It runs
	// after Prepare and before Freeze, so the deploy costs no write downtime.
	// It sees NSHC_PROJECT, NSHC_TARGET, NSHC_TARGET_KIND, NSHC_TARGET_LOCATOR.
	EntryCmd string
	// EntryCheck is an origin where the target's entry answers directly (not
	// the public address, which still points at the source). Before Freeze its
	// /api/health must report the database under preparation.
	EntryCheck string
	// SwitchCmd is a shell command run right after Switch, to repoint the
	// public address. Its failure is reported; the switch is not undone.
	SwitchCmd string
	// CheckTimeout bounds the wait for EntryCheck; zero means 5 minutes.
	CheckTimeout time.Duration
	// KeepSessions copies the source's unexpired sessions to the target just
	// before the switch, so whoever is signed in stays signed in. Off unless
	// asked for: RFC §05 says sessions are not copied.
	KeepSessions bool
}

// hook runs a deploy command of the operator's with the target in its
// environment.
func (e *Env) hook(ctx context.Context, command string, t *project.Target) error {
	abs, _ := filepath.Abs(e.Dir)
	shell, flag := "sh", "-c"
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("sh"); err != nil {
			shell, flag = "cmd", "/C"
		}
	}
	c := exec.CommandContext(ctx, shell, flag, command)
	c.Env = append(os.Environ(), "NSHC_PROJECT="+abs, "NSHC_TARGET="+t.Name, "NSHC_TARGET_KIND="+t.Kind, "NSHC_TARGET_LOCATOR="+t.Locator)
	c.Stdout, c.Stderr = e.Out, e.Out
	return c.Run()
}

// awaitEntry waits until origin's /api/health reports state five times in a
// row. A new Worker answers from some edge locations minutes before others,
// so one good answer is not enough.
func awaitEntry(ctx context.Context, origin, state string, timeout time.Duration) error {
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	deadline, streak, last := time.Now().Add(timeout), 0, "no answer"
	client := &http.Client{Timeout: 10 * time.Second}
	for time.Now().Before(deadline) {
		got := func() string {
			req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(origin, "/")+"/api/health", nil)
			if err != nil {
				return err.Error()
			}
			res, err := client.Do(req)
			if err != nil {
				return err.Error()
			}
			defer res.Body.Close()
			var out struct {
				OK    bool   `json:"ok"`
				State string `json:"write_state"`
			}
			if err := json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&out); err != nil || !out.OK {
				return fmt.Sprintf("HTTP %d", res.StatusCode)
			}
			return "write_state=" + out.State
		}()
		if got == "write_state="+state {
			if streak++; streak == 5 {
				return nil
			}
		} else {
			streak, last = 0, got
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("entry at %s did not report write_state=%s within %s (last: %s)", origin, state, timeout, last)
}

// answersAfterMove reports whether the entry at origin is of an nshc whose
// entries went on answering reads and sign-ins once the app had moved away.
// Those say nothing about mail in their health. An entry that cannot be
// reached is not reported: nor can anyone else read from it here.
func answersAfterMove(ctx context.Context, origin string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(origin, "/")+"/api/health", nil)
	if err != nil {
		return false
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var out map[string]any
	if json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&out) != nil || out["ok"] != true {
		return false
	}
	_, told := out["mail"]
	return !told
}

// ErrBlocked means the plan found blockers; nothing was written.
var ErrBlocked = errors.New("migration blocked; nothing was written")

// ErrRolledBack means a started migration was stopped: the target is
// isolated (kept for inspection) and the source is writable again.
var ErrRolledBack = errors.New("migration rolled back; source is the write end")

// Migrate runs Plan → Prepare → Freeze → Copy → Verify → Switch → Retain.
func (e *Env) Migrate(ctx context.Context, o Options) error {
	prov, err := provider.Get(o.To)
	if err != nil {
		return err
	}
	unlock, err := e.lock("migrate")
	if err != nil {
		return err
	}
	defer unlock()
	src := e.S.ActiveTarget()
	if src == nil {
		return fmt.Errorf("nothing deployed yet; run `nshc deploy --target cf` first")
	}
	if m := e.S.OpenMigration(); m != nil {
		return fmt.Errorf("migration %s is at phase %q; run `nshc migrate --abort` or inspect with `nshc status`", m.ID, m.Phase)
	}
	if o.To == src.Kind {
		return fmt.Errorf("%s is already on %s; same-provider moves are not in the POC", src.Name, provider.Spelling(o.To))
	}

	// ---------- Plan (read-only) ----------
	if provider.AnyReal(e.Creds) {
		e.printf("Real databases are used where the labels below say so; entries are deployed separately\n")
	} else {
		e.printf("LOCAL SIMULATION — no cloud account is used\n")
	}
	e.row("Source", "%-9s %s", src.Name, e.label(src.Kind))
	nextName := e.S.NextName(prov.NamePrefix())
	e.row("Target", "%-9s %s", nextName, e.label(o.To))
	var blockers []string
	if bl, err := provider.Check(e.P.App, []string{o.To}); err != nil {
		return err
	} else {
		for _, b := range bl {
			blockers = append(blockers, b.String())
		}
	}
	digest, err := project.SourceDigest(e.Dir)
	if err != nil {
		return err
	}
	if digest == src.SourceDigest {
		e.row("Source code", "unchanged  sha256:%s", digest[:12])
	} else {
		e.row("Source code", "CHANGED since %s was deployed", src.Name)
		blockers = append(blockers, "business source differs from what "+src.Name+" runs; run `nshc deploy` on "+src.Name+" first")
	}
	// The site is deployed with the target's entry, not copied from the
	// source: it has to be on this machine.
	siteDigest, siteFiles, err := e.P.SiteDigest()
	if err != nil {
		blockers = append(blockers, err.Error())
	} else if e.P.App.Site != nil {
		e.row("Site", "%s · %d files · sha256:%s", e.P.App.Site.Dir, siteFiles, siteDigest[:12])
		if src.SiteDigest != "" && src.SiteDigest != siteDigest {
			e.printf("             differs from what %s serves; the target gets these files\n", src.Name)
		}
	}
	sb, err := e.Open(ctx, src)
	if err != nil {
		return err
	}
	defer sb.Close()
	if src.Entry != "" && answersAfterMove(ctx, src.Entry) {
		blockers = append(blockers, fmt.Sprintf("the entry of %s was deployed by an earlier nshc: after the switch it would keep answering reads and sign-ins, also to members removed since; run `nshc deploy --target %s` first", src.Name, provider.Spelling(src.Kind)))
	}
	if d, err := sb.PlanMembers(ctx, e.P.Members.Emails()); err != nil {
		return err
	} else if !d.Empty() {
		blockers = append(blockers, fmt.Sprintf("%s is out of sync with members on %s; run `nshc deploy --target %s` first", filepath.Base(e.MembersPath), src.Name, provider.Spelling(src.Kind)))
	}
	pre, err := sb.Export(ctx)
	if err != nil {
		return err
	}
	links := planIdentities(pre, prov.IdentityKind())
	e.row("Identities", "%d active member(s) · same mailbox signs in on %s", len(links), provider.Spelling(o.To))
	size := len(mustJSON(pre))
	e.row("Data", "%d records · %d users · ~%d KB", pre.Count(), len(pre.Users), size/1024+1)
	if why := e.filesUnreachable(o.To); why != "" {
		blockers = append(blockers, why)
	}
	want, bytes := wantFiles(e.P.App, pre)
	if len(want) > 0 {
		e.row("Files", "%d · %s · copied through this machine, most of it before the write lock", len(want), bytesText(bytes))
	}
	blockers = append(blockers, prov.PlanBlockers(size)...)
	if len(blockers) > 0 {
		for _, b := range blockers {
			e.printf("✗ %s\n", b)
		}
		e.row("Writes", "%s stays writable", src.Name)
		return ErrBlocked
	}
	if o.DryRun {
		e.printf("dry run: would create %s, freeze %s, copy %d records, verify and ask before switching\n", nextName, src.Name, pre.Count())
		return nil
	}
	if !e.confirm("Prepare " + nextName + " and freeze writes on " + src.Name + "?") {
		return fmt.Errorf("cancelled; nothing was written")
	}

	// ---------- Prepare ----------
	t, err := e.NewTarget(ctx, o.To)
	if err != nil {
		return err
	}
	t.SourceDigest = src.SourceDigest
	e.S.Targets = append(e.S.Targets, t)
	src = e.S.Target(src.Name) // append may have moved the slice
	mig := project.Migration{ID: fmt.Sprintf("m-%d", time.Now().UnixMilli()), From: src.Name, To: t.Name, Phase: "prepare", Links: map[string]string{}, Started: time.Now().UnixMilli()}
	for email, sub := range links {
		mig.Links[email] = sub
	}
	e.S.Migrations = append(e.S.Migrations, mig)
	save := func(phase string) error {
		m := e.S.OpenMigration()
		m.Phase = phase
		return e.save()
	}
	if err := save("prepare"); err != nil {
		return err
	}
	tgt := e.S.Target(t.Name)
	tb, err := e.Open(ctx, tgt)
	if err != nil {
		return err
	}
	defer tb.Close()
	if err := tb.Apply(ctx, backend.StateImport); err != nil {
		return e.fail(ctx, sb, tb, fmt.Errorf("prepare %s: %w", t.Name, err))
	}
	e.printf("✓ Prepared %s · business writes closed (import)\n", t.Name)

	// ---------- Files: a place for them, and most of them, while the source still takes writes ----------
	var srcFiles, tgtFiles files.Store
	compared := map[string]files.Info{} // the files this migration has compared with their records
	if len(e.P.App.Storages()) > 0 {
		if srcFiles, err = e.Files(ctx, src); err == nil && srcFiles == nil {
			err = fmt.Errorf("%s has no place for files on record; run `nshc deploy --target %s` first", src.Name, provider.Spelling(src.Kind))
		}
		if err != nil {
			return e.fail(ctx, sb, tb, err)
		}
		if err := provider.EnsureFiles(ctx, e.site(), tgt); err != nil {
			return e.fail(ctx, sb, tb, fmt.Errorf("a place for the files of %s: %w", t.Name, err))
		}
		if err := e.save(); err != nil {
			return err
		}
		if tgtFiles, err = e.Files(ctx, tgt); err == nil {
			err = provider.ProveFiles(ctx, e.site(), tgtFiles, backend.NewUUID())
		}
		if err != nil {
			return e.fail(ctx, sb, tb, fmt.Errorf("files of %s: %w", t.Name, err))
		}
		n, err := copyFiles(ctx, srcFiles, tgtFiles, want, compared, true)
		if err != nil {
			return e.fail(ctx, sb, tb, err)
		}
		e.row("Files", "%d copied · %s still writable", n, src.Name)
	}

	// ---------- Entry: deployed and answering while the source still takes writes ----------
	// The operator's command comes first; without one the adapter deploys the
	// entry if it knows how.
	if o.EntryCmd != "" {
		if err := e.hook(ctx, o.EntryCmd, tgt); err != nil {
			return e.fail(ctx, sb, tb, fmt.Errorf("entry command: %w", err))
		}
	} else if origin, err := prov.DeployEntry(ctx, e.site(), tgt); err == nil {
		if tgt.Entry == "" {
			tgt.Entry = origin
		}
		tgt.SiteDigest = siteDigest
		if o.EntryCheck == "" {
			o.EntryCheck = origin
		}
	} else if !errors.Is(err, provider.ErrNotBuiltIn) {
		return e.fail(ctx, sb, tb, fmt.Errorf("deploy entry: %w", err))
	}
	if o.EntryCheck != "" {
		if err := awaitEntry(ctx, o.EntryCheck, backend.StateImport, o.CheckTimeout); err != nil {
			return e.fail(ctx, sb, tb, err)
		}
		e.row("Entry", "%s answers for %s · %s still writable", o.EntryCheck, t.Name, src.Name)
	}

	// ---------- Freeze ----------
	if err := sb.SetState(ctx, backend.StateFrozen, ""); err != nil {
		return e.fail(ctx, sb, tb, err)
	}
	if err := save("freeze"); err != nil {
		return err
	}
	if err := sb.ProveGate(ctx); err != nil {
		return e.fail(ctx, sb, tb, err)
	}
	e.row("Write lock", "%s  (gate proven: a test write was rejected)", src.Name)

	// ---------- Copy ----------
	snap, err := sb.Export(ctx)
	if err != nil {
		return e.fail(ctx, sb, tb, err)
	}
	// The plan was made before the freeze. Identities are taken from the frozen
	// snapshot, so someone who became an active member since then moves too.
	links = planIdentities(snap, prov.IdentityKind())
	m0 := e.S.OpenMigration()
	m0.Links = map[string]string{}
	for email, sub := range links {
		m0.Links[email] = sub
	}
	expected := withLinks(snap, links, prov.IdentityKind())
	toImport := cloneSnap(expected)
	if o.SimulateDrop {
		dropOne(toImport)
		e.printf("! --simulate-drop: one record withheld from the import\n")
	}
	if err := save("copy"); err != nil {
		return err
	}
	if err := tb.Import(ctx, toImport); err != nil {
		return e.fail(ctx, sb, tb, fmt.Errorf("import: %w", err))
	}
	owners := map[string]bool{}
	for _, rs := range snap.Data {
		for _, r := range rs {
			owners[r.OwnerID] = true
		}
	}
	e.row("Snapshot", "%d records · %d owners", snap.Count(), len(owners))

	if tgtFiles != nil {
		want, bytes := wantFiles(e.P.App, snap)
		n, err := settleFiles(ctx, srcFiles, tgtFiles, want, compared)
		if err != nil {
			return e.fail(ctx, sb, tb, err)
		}
		e.row("Files", "%d · %s · each compared by size and SHA-256 as it was copied, %d since the write lock", len(want), bytesText(bytes), n)
	}

	// ---------- Verify ----------
	if err := save("verify"); err != nil {
		return err
	}
	got, err := tb.Export(ctx)
	if err != nil {
		return e.fail(ctx, sb, tb, err)
	}
	if diffs := Compare(expected, got); len(diffs) > 0 {
		e.row("Compare", "%d difference(s)", len(diffs))
		for i, d := range diffs {
			if i == 5 {
				e.printf("             … %d more\n", len(diffs)-5)
				break
			}
			e.printf("             %s\n", d)
		}
		return e.fail(ctx, sb, tb, errors.New("target does not match the source snapshot"))
	}
	e.row("Compare", "%d / %d identical · users and identities match", expected.Count(), expected.Count())
	n, err := e.probe(ctx, tb, expected, tb.Kind())
	if err != nil {
		return e.fail(ctx, sb, tb, fmt.Errorf("probe: %w", err))
	}
	after, err := tb.Export(ctx)
	if err != nil {
		return e.fail(ctx, sb, tb, err)
	}
	if diffs := Compare(expected, after); len(diffs) > 0 {
		return e.fail(ctx, sb, tb, fmt.Errorf("target changed during probe: %s", diffs[0]))
	}
	e.row("Probe", "%d checks passed on %s · probe rows and users removed", n, t.Name)

	// ---------- Switch ----------
	if !e.confirm("Switch?") {
		return e.fail(ctx, sb, tb, errors.New("switch declined"))
	}
	// Record the intent first: from here on the databases, not this file, say
	// which end is the write end (see Abort).
	if err := save("switching"); err != nil {
		return e.fail(ctx, sb, tb, err)
	}
	// Sessions go last, so that a sign-in or sign-out during the copy is not
	// missed. They are not part of the comparison: losing them costs a sign-in,
	// not data, so a failure here does not stop the switch.
	if !o.KeepSessions {
		e.row("Sessions", "not copied · members sign in again (--keep-sessions copies them)")
	} else if n, err := copySessions(ctx, sb, tb); err != nil {
		e.printf("! sessions were not copied (%v): members sign in again on %s\n", err, t.Name)
	} else {
		e.row("Sessions", "%d copied · whoever is signed in stays signed in", n)
	}
	movedTo := tgt.Entry
	if movedTo == "" {
		movedTo = e.S.Endpoint
	}
	if movedTo == "" && !prov.Real(e.Creds) {
		movedTo = tgt.URL()
	}
	if err := sb.SetState(ctx, backend.StateMoved, movedTo); err != nil {
		return e.fail(ctx, sb, tb, err)
	}
	if err := tb.SetState(ctx, backend.StateOpen, ""); err != nil {
		// Source is moved and target not open: both closed, which is safe. Stop.
		return fmt.Errorf("target did not open (%v); both ends are read-only — run `nshc migrate --abort` to return to %s, or inspect with `nshc status`", err, src.Name)
	}
	e.markSwitched(src, tgt)
	if err := save("switched"); err != nil {
		return err
	}
	e.row("Active", "%-9s %s", tgt.Name, tgt.URL())
	if o.SwitchCmd != "" {
		if err := e.hook(ctx, o.SwitchCmd, tgt); err != nil {
			e.printf("! switch command failed (%v): the write end is %s, but the public address was not repointed\n", err, tgt.Name)
		} else {
			e.row("Address", "switch command done")
		}
	} else if err := prov.SwitchRoute(ctx, e.site(), tgt); err == nil {
		e.row("Address", "repointed to %s", tgt.Name)
	} else if !errors.Is(err, provider.ErrNotBuiltIn) {
		e.printf("! repointing the public address failed (%v): the write end is %s\n", err, tgt.Name)
	}

	// Post-switch: old end refuses writes with a location.
	if err := e.checkOldEnd(ctx, sb, sb.Kind(), expected); err != nil {
		e.printf("! old end check: %v\n", err)
	} else {
		e.row("Old end", "%s closed · every request answers 409 moved → %s", src.Name, tgt.URL())
	}

	// ---------- Retain ----------
	m := e.S.OpenMigration()
	m.Records = expected.Count()
	m.Finished = time.Now().UnixMilli()
	m.Phase = "done"
	if err := e.save(); err != nil {
		return err
	}
	e.row("Retain", "%s kept read-only; migration credentials revoked (simulated)", src.Name)
	return nil
}

// fail isolates the target and reopens the source when the target has taken
// no business writes (it never opened, so it cannot have).
func (e *Env) fail(ctx context.Context, sb, tb backend.Backend, cause error) error {
	m := e.S.OpenMigration()
	if tb != nil {
		_ = tb.SetState(ctx, backend.StateFrozen, "")
	}
	if t := e.S.Target(m.To); t != nil {
		t.Status = "isolated"
	}
	if err := sb.SetState(ctx, backend.StateOpen, ""); err != nil {
		m.Phase = "failed-source-frozen"
		m.Error = cause.Error()
		_ = e.save()
		return fmt.Errorf("%v; ALSO failed to reopen source: %v", cause, err)
	}
	m.Phase = "aborted"
	m.Error = cause.Error()
	m.Finished = time.Now().UnixMilli()
	_ = e.save()
	e.printf("✗ %v\n", cause)
	e.row("Rollback", "%s isolated · %s writable again", m.To, m.From)
	return ErrRolledBack
}

func (e *Env) markSwitched(src, tgt *project.Target) {
	src.Status = "retained"
	tgt.Status = "active"
	e.S.Active = tgt.Name
}

// Abort ends an unfinished migration. The local state file can be behind the
// databases (the process may have died mid-switch), so the decision is made
// from the write states the two ends actually report:
//
//   - target open (or already moved on): the switch happened. The target may
//     hold new writes, so the source is never reopened; the state file is
//     brought up to date instead.
//   - otherwise the target never opened, so it holds no business writes: it is
//     isolated and the source reopened.
func (e *Env) Abort(ctx context.Context) error {
	unlock, err := e.lock("abort")
	if err != nil {
		return err
	}
	defer unlock()
	m := e.S.OpenMigration()
	if m == nil {
		return fmt.Errorf("no unfinished migration")
	}
	src, tgt := e.S.Target(m.From), e.S.Target(m.To)
	if src == nil {
		return fmt.Errorf("migration %s names unknown source %s", m.ID, m.From)
	}
	sb, err := e.Open(ctx, src)
	if err != nil {
		return err
	}
	defer sb.Close()
	srcState, _, err := sb.State(ctx)
	if err != nil {
		return fmt.Errorf("cannot read the write state of %s: %w", src.Name, err)
	}
	var tb backend.Backend
	tgtState := ""
	if tgt != nil {
		// A target whose schema was never applied cannot be read; it is treated as never opened.
		if b, err := e.Open(ctx, tgt); err == nil {
			defer b.Close()
			if s, _, err := b.State(ctx); err == nil {
				tb, tgtState = b, s
			} else if srcState == backend.StateMoved {
				return fmt.Errorf("%s is moved but the write state of %s cannot be read (%v); not changing either end", src.Name, tgt.Name, err)
			}
		} else if srcState == backend.StateMoved {
			return fmt.Errorf("%s is moved but %s cannot be opened (%v); not changing either end", src.Name, tgt.Name, err)
		}
	}
	if tgtState == backend.StateOpen || tgtState == backend.StateMoved {
		if srcState != backend.StateMoved {
			return fmt.Errorf("%s is %s while %s is %s: both ends may be accepting writes; not changing either end", src.Name, srcState, tgt.Name, tgtState)
		}
		e.markSwitched(src, tgt)
		if snap, err := tb.Export(ctx); err == nil {
			m.Records = snap.Count()
		}
		m.Phase = "done"
		m.Finished = time.Now().UnixMilli()
		if err := e.save(); err != nil {
			return err
		}
		e.printf("The switch had already happened: %s is moved and %s is open.\n", src.Name, tgt.Name)
		e.row("Active", "%-9s %s  (local state repaired; nothing was rolled back)", tgt.Name, tgt.URL())
		e.printf("To go back to %s, run `nshc migrate --to %s`.\n", e.label(src.Kind), provider.Spelling(src.Kind))
		return nil
	}
	return e.fail(ctx, sb, tb, errors.New("aborted by user"))
}

// planIdentities returns, for every active member, the identity to add on
// the target (email -> subject), "" for one who has it already from an
// earlier round trip. Both entries sign people in by a code mailed to their
// address, so a member's identity on any cloud is that address: nothing has
// to be proven by hand, and nobody is left behind.
func planIdentities(s *backend.Snapshot, to string) map[string]string {
	has := map[string]bool{}
	for _, i := range s.Identities {
		if i.Provider == to {
			has[i.AppUserID] = true
		}
	}
	links := map[string]string{}
	for _, u := range s.Users {
		if u.Probe || u.Status != "active" || u.Email == "" {
			continue
		}
		if has[u.ID] {
			links[u.Email] = ""
		} else {
			links[u.Email] = backend.OTPIdentity(to, u.Email).Subject
		}
	}
	return links
}

// copySessions copies the unexpired sessions of the source to the target.
func copySessions(ctx context.Context, sb, tb backend.Backend) (int, error) {
	ss, err := sb.Sessions(ctx, backend.NowMS())
	if err != nil {
		return 0, err
	}
	return len(ss), tb.AddSessions(ctx, ss)
}

func cloneSnap(s *backend.Snapshot) *backend.Snapshot {
	var c backend.Snapshot
	_ = json.Unmarshal([]byte(mustJSON(s)), &c)
	return &c
}

func withLinks(s *backend.Snapshot, links map[string]string, to string) *backend.Snapshot {
	out := cloneSnap(s)
	byEmail := map[string]string{}
	for _, u := range out.Users {
		byEmail[u.Email] = u.ID
	}
	now := backend.NowMS()
	for email, sub := range links {
		if sub == "" {
			continue
		}
		out.Identities = append(out.Identities, backend.IdentityRow{Provider: to, Subject: sub, AppUserID: byEmail[email], CreatedAt: now})
	}
	out.Sort()
	return out
}

func dropOne(s *backend.Snapshot) {
	for k, rs := range s.Data {
		if len(rs) > 0 {
			s.Data[k] = rs[1:]
			return
		}
	}
}

// Compare lists every difference between two canonical snapshots:
// missing/extra rows, any field, owner, timestamps, users and identities.
func Compare(want, got *backend.Snapshot) []string {
	var d []string
	if want.ModelDigest != got.ModelDigest {
		d = append(d, "model digest differs")
	}
	if !sameRows(want.Users, got.Users) {
		d = append(d, "app users differ")
	}
	if !sameRows(want.Identities, got.Identities) {
		d = append(d, "identity mappings differ")
	}
	for coll, ws := range want.Data {
		gm := map[string]backend.Record{}
		for _, r := range got.Data[coll] {
			gm[r.ID] = r
		}
		for _, w := range ws {
			g, ok := gm[w.ID]
			if !ok {
				d = append(d, fmt.Sprintf("%s %s missing on target", coll, w.ID))
				continue
			}
			delete(gm, w.ID)
			if w.OwnerID != g.OwnerID {
				d = append(d, fmt.Sprintf("%s %s owner %s ≠ %s", coll, w.ID, w.OwnerID, g.OwnerID))
			}
			if w.RequestID != g.RequestID || w.RequestHash != g.RequestHash || w.CreatedAt != g.CreatedAt || w.UpdatedAt != g.UpdatedAt {
				d = append(d, fmt.Sprintf("%s %s request_id/request_hash/timestamps differ", coll, w.ID))
			}
			if !reflect.DeepEqual(norm(w.Fields), norm(g.Fields)) {
				d = append(d, fmt.Sprintf("%s %s fields %v ≠ %v", coll, w.ID, w.Fields, g.Fields))
			}
		}
		for id := range gm {
			d = append(d, fmt.Sprintf("%s %s unexpected on target", coll, id))
		}
	}
	for coll, gs := range got.Data {
		if _, ok := want.Data[coll]; ok {
			continue
		}
		for _, r := range gs {
			d = append(d, fmt.Sprintf("%s %s unexpected on target", coll, r.ID))
		}
	}
	return d
}

// sameRows compares two lists. No rows are the same whether a backend reads
// them as nil or as an empty list.
func sameRows[T any](a, b []T) bool {
	return len(a) == 0 && len(b) == 0 || reflect.DeepEqual(norm(a), norm(b))
}

// norm round-trips through JSON so int/float differences vanish.
func norm(v any) any {
	var out any
	_ = json.Unmarshal([]byte(mustJSON(v)), &out)
	return out
}
