package migrate

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// healthOf serves /api/health for a target of the project the way an entry
// does (the target's real write state), and records the source's write state
// at every request: the check must be over while the source still takes
// writes.
func healthOf(t *testing.T, dir, source string, target func() string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		seen = append(seen, writeState(t, r.Context(), dir, source))
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "write_state": writeState(t, r.Context(), dir, target())})
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), seen...) }
}

// The entry of the new target is deployed and answering before the source
// stops taking writes, and the address is repointed right after the switch.
func TestEntryIsReadyBeforeFreeze(t *testing.T) {
	ctx, dir := setup(t)
	srv, seen := healthOf(t, dir, "cf-01", func() string { return "aws-01" })
	log := filepath.Join(t.TempDir(), "hooks.log")
	// Each hook records the target it was given and the source's state file phase.
	hook := func(name string) string {
		return `echo "` + name + ` $NSHC_TARGET $NSHC_TARGET_KIND $(test -n "$NSHC_TARGET_LOCATOR" && echo loc) $(basename "$NSHC_PROJECT")" >> ` + log
	}
	e := newEnv(t, dir)
	err := e.Migrate(ctx, Options{To: "aws", EntryCmd: hook("entry"), EntryCheck: srv.URL, SwitchCmd: hook("switch")})
	if err != nil {
		t.Fatal(err)
	}
	states := seen()
	if len(states) < 5 {
		t.Fatalf("health was asked %d times, want at least 5 good answers in a row", len(states))
	}
	for _, s := range states {
		if s != "open" {
			t.Fatalf("source was %q during the entry check; it must still be open: %v", s, states)
		}
	}
	raw, _ := os.ReadFile(log)
	base := filepath.Base(dir)
	want := "entry aws-01 aws loc " + base + "\nswitch aws-01 aws loc " + base + "\n"
	if string(raw) != want {
		t.Fatalf("hooks ran as %q, want %q", raw, want)
	}
	if got := writeState(t, ctx, dir, "aws-01"); got != "open" {
		t.Fatalf("target is %q after the switch", got)
	}
	if got := writeState(t, ctx, dir, "cf-01"); got != "moved" {
		t.Fatalf("source is %q after the switch", got)
	}
}

// An entry that answers for some other database, or a deploy command that
// fails, stops the migration before any write is refused.
func TestEntryNotReadyNeverFreezes(t *testing.T) {
	for _, tc := range []struct{ name, cmd string }{
		{"wrong database behind the entry", ""},
		{"deploy command fails", "exit 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, dir := setup(t)
			// The entry still fronts the source: it reports "open", not "import".
			srv, seen := healthOf(t, dir, "cf-01", func() string { return "cf-01" })
			e := newEnv(t, dir)
			err := e.Migrate(ctx, Options{To: "aws", EntryCmd: tc.cmd, EntryCheck: srv.URL, CheckTimeout: 3 * time.Second})
			if !errors.Is(err, ErrRolledBack) {
				t.Fatalf("got %v, want a rollback", err)
			}
			for _, s := range seen() {
				if s != "open" {
					t.Fatalf("source was %q at some point: %v", s, seen())
				}
			}
			if got := writeState(t, ctx, dir, "cf-01"); got != "open" {
				t.Fatalf("source is %q, want open", got)
			}
			e = newEnv(t, dir)
			if e.S.Active != "cf-01" || e.S.Target("aws-01").Status != "isolated" {
				t.Fatalf("active=%s aws-01=%s, want cf-01 active and aws-01 isolated", e.S.Active, e.S.Target("aws-01").Status)
			}
			if m := e.S.Migrations[len(e.S.Migrations)-1]; m.Phase != "aborted" || (tc.cmd == "" && !strings.Contains(m.Error, "write_state=import")) {
				t.Fatalf("migration recorded as %+v", m)
			}
		})
	}
}

// The entry of an earlier nshc goes on answering reads and sign-ins after the
// app has moved away. The plan says so, and nothing is written.
func TestAnOlderEntryBlocksThePlan(t *testing.T) {
	ctx, dir := setup(t)
	if err := newEnv(t, dir).Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	health := map[string]any{"ok": true, "write_state": "open"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(health) }))
	defer srv.Close()
	run := func(entry string) (string, error) {
		e := newEnv(t, dir)
		e.S.ActiveTarget().Entry = entry
		if err := e.S.Save(dir); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		e.Out = &out
		err := e.Migrate(ctx, Options{To: "aws", DryRun: true})
		return out.String(), err
	}
	out, err := run(srv.URL)
	if !errors.Is(err, ErrBlocked) || !strings.Contains(out, "nshc deploy --target cf") {
		t.Fatalf("an entry of an earlier nshc: %v\n%s", err, out)
	}
	health["mail"] = map[string]any{"state": "ok"}
	if out, err := run(srv.URL); err != nil {
		t.Fatalf("an entry of this nshc: %v\n%s", err, out)
	}
	srv.Close()
	if out, err := run(srv.URL); err != nil {
		t.Fatalf("an entry nobody can reach: %v\n%s", err, out)
	}
}
