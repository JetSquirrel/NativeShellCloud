package migrate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/project"
	"nshc/internal/provider"
)

// A project has its write end and two previews at once. None reads another's
// data, a preview never becomes the write end, and destroying one leaves the
// rest as they were. Runs on SQLite stand-ins alone.
func TestPreviewTargets(t *testing.T) {
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(t.TempDir(), "todo")
	must(project.Init(dir, "a@x.io", "todo.example.com"))

	// A preview may come first: the project then has no write end.
	must(newEnv(t, dir).DeployPreview(ctx, "cf", "pr-1"))
	if s := newEnv(t, dir).S; s.Active != "" || s.Preview("pr-1") == nil || s.Preview("pr-1").Name != "cf-01" {
		t.Fatalf("after the first preview: active %q, targets %+v", s.Active, s.Targets)
	}
	must(newEnv(t, dir).Deploy(ctx, "cf"))
	must(newEnv(t, dir).DeployPreview(ctx, "cf", "feature/list"))
	s := newEnv(t, dir).S
	if s.Active != "cf-02" || s.Preview("feature/list").Name != "cf-03" {
		t.Fatalf("active %q, targets %+v", s.Active, s.Targets)
	}

	// One record in each, as the same member.
	add := func(target, title string) {
		t.Helper()
		e := newEnv(t, dir)
		b, err := e.Open(ctx, e.S.Target(target))
		must(err)
		defer b.Close()
		id := backend.SimIdentity(b.Kind(), "a@x.io")
		must(b.API().SignIn(ctx, id))
		_, err = b.API().Create(ctx, id, "todos", map[string]any{"title": title}, "r-"+target)
		must(err)
	}
	titles := func(target string) string {
		t.Helper()
		e := newEnv(t, dir)
		b, err := e.Open(ctx, e.S.Target(target))
		must(err)
		defer b.Close()
		id := backend.SimIdentity(b.Kind(), "a@x.io")
		must(b.API().SignIn(ctx, id)) // an invited member is one from the first sign-in
		rs, err := b.API().List(ctx, id, "todos")
		must(err)
		var out []string
		for _, r := range rs {
			out = append(out, r.Fields["title"].(string))
		}
		return strings.Join(out, ",")
	}
	for _, n := range []string{"cf-01", "cf-02", "cf-03"} {
		add(n, "in "+n)
	}
	for _, n := range []string{"cf-01", "cf-02", "cf-03"} {
		if got := titles(n); got != "in "+n {
			t.Errorf("%s holds %q", n, got)
		}
	}

	// Deploying a label again updates its preview; the data stays.
	must(newEnv(t, dir).DeployPreview(ctx, "cf", "pr-1"))
	if s := newEnv(t, dir).S; len(s.Targets) != 3 || s.Active != "cf-02" {
		t.Fatalf("after updating pr-1: active %q, %d targets", s.Active, len(s.Targets))
	}
	if got := titles("cf-01"); got != "in cf-01" {
		t.Errorf("pr-1 after its update holds %q", got)
	}
	// A label keeps its kind.
	if err := newEnv(t, dir).DeployPreview(ctx, "aws", "pr-1"); err == nil || !strings.Contains(err.Error(), "preview pr-1 is cf-01") {
		t.Fatalf("pr-1 on another kind: %v", err)
	}
	if err := newEnv(t, dir).DeployPreview(ctx, "cf", "-x"); err == nil {
		t.Fatal("a label that starts with a dash was accepted")
	}

	// A preview accepts writes and is destroyed all the same; the write end
	// is not, and the other preview is untouched.
	must(newEnv(t, dir).Destroy(ctx, "cf-01", false))
	if _, err := os.Stat(filepath.Join(dir, ".nshc", "cf-01.sqlite")); !os.IsNotExist(err) {
		t.Errorf("the database of the destroyed preview is still there: %v", err)
	}
	if err := newEnv(t, dir).Destroy(ctx, "cf-02", false); err == nil || !strings.Contains(err.Error(), "write end") {
		t.Fatalf("destroy of the write end: %v", err)
	}
	if got := titles("cf-02") + "|" + titles("cf-03"); got != "in cf-02|in cf-03" {
		t.Errorf("after destroying pr-1: %s", got)
	}
	// The label is free again, the name is not.
	must(newEnv(t, dir).DeployPreview(ctx, "cf", "pr-1"))
	if p := newEnv(t, dir).S.Preview("pr-1"); p == nil || p.Name != "cf-04" {
		t.Fatalf("pr-1 made again: %+v", p)
	}
	if got := titles("cf-04"); got != "" {
		t.Errorf("a new preview starts with %q", got)
	}
}

// creds answers every lookup from a map.
type creds map[string]string

func (c creds) Lookup(_, key string) string { return c[key] }

// With an adapter that deploys entries and repoints the address itself, a
// preview gets its entry and never the address, and a migration neither
// reads nor moves it.
func TestPreviewNeverGetsTheAddressAndMigrationPassesItBy(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "seams")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "write_state": backend.StateOpen})
	}))
	defer srv.Close()
	theHosted.origin, theHosted.deployed, theHosted.routed = srv.URL, nil, nil
	// The app's public address is this server too: deploy waits for it.
	st := newEnv(t, dir)
	st.S.Endpoint = srv.URL
	if err := st.Store.Save(st.S); err != nil {
		t.Fatal(err)
	}

	if err := newEnv(t, dir).DeployPreview(ctx, "hosted", "pr-1"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(theHosted.deployed, ",") != "nsh-cf-01" || len(theHosted.routed) != 0 {
		t.Fatalf("preview: deployed %v, routed %v", theHosted.deployed, theHosted.routed)
	}
	if err := newEnv(t, dir).Deploy(ctx, "hosted"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(theHosted.routed, ",") != "nsh-cf-02" {
		t.Fatalf("write end: routed %v", theHosted.routed)
	}
	// The source's entry reports the write state during a migration, so the
	// stand-in server cannot play it; migrate from a plain cf write end.
	dir2 := filepath.Join(t.TempDir(), "moved")
	if err := project.Init(dir2, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := newEnv(t, dir2).Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	if err := newEnv(t, dir2).DeployPreview(ctx, "cf", "pr-2"); err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "write_state": backend.StateImport})
	}))
	defer srv2.Close()
	theHosted.origin, theHosted.deployed, theHosted.routed = srv2.URL, nil, nil
	if err := newEnv(t, dir2).Migrate(ctx, Options{To: "hosted"}); err != nil {
		t.Fatal(err)
	}
	s := newEnv(t, dir2).S
	p := s.Preview("pr-2")
	if s.Active != "nsh-cf-01" || p == nil || p.Name != "cf-02" || p.Status != "preview" {
		t.Fatalf("after the migration: active %q, preview %+v", s.Active, p)
	}
	e := newEnv(t, dir2)
	b, err := e.Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if st, _, err := b.State(ctx); err != nil || st != backend.StateOpen {
		t.Fatalf("the preview's write state after the migration: %q %v", st, err)
	}
}

// A target made as a stand-in is not updated by a command for which its kind
// is a real account, nor the other way round.
func TestDeployRefusesTheWrongSideOfATarget(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := newEnv(t, dir).Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, ".nshc", "state.json"))
	e := newEnv(t, dir)
	e.Creds = creds{provider.KeyCFRemote: "1"}
	if err := e.Deploy(ctx, "cf"); err == nil || !strings.Contains(err.Error(), "stand-in on this machine") {
		t.Fatalf("a real deploy onto a stand-in: %v", err)
	}
	e = newEnv(t, dir)
	e.Creds = creds{provider.KeyCFRemote: "1"}
	if err := e.DeployDev(ctx, "cf"); err == nil || !strings.Contains(err.Error(), "real here") {
		t.Fatalf("a dev stand-in where cf is real: %v", err)
	}
	// The record of a target in an account, reached without the switch.
	e = newEnv(t, dir)
	e.S.ActiveTarget().Where = "cloud"
	if err := e.Store.Save(e.S); err != nil {
		t.Fatal(err)
	}
	if err := newEnv(t, dir).Deploy(ctx, "cf"); err == nil || !strings.Contains(err.Error(), "made in a cloud account") {
		t.Fatalf("a local deploy onto a real target: %v", err)
	}
	e = newEnv(t, dir)
	e.S.ActiveTarget().Where = "local"
	if err := e.Store.Save(e.S); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, ".nshc", "state.json")); string(after) != string(before) {
		t.Errorf("a refused deploy changed the state:\n%s", after)
	}
}
