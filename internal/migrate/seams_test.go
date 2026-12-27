package migrate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/model"
	"nshc/internal/project"
	"nshc/internal/provider"
)

// hosted is a third kind of target, added without touching the migration
// code: a database on the same engine as cf, under another name, whose
// adapter deploys the entry and repoints the address itself.
type hosted struct {
	provider.Provider // cf: capabilities, identities, limits
	origin            string
	deployed, routed  []string
}

func (*hosted) Kind() string                      { return "hosted" }
func (*hosted) NamePrefix() string                { return "nsh-cf" }
func (*hosted) Real(provider.Credentials) bool    { return false }
func (*hosted) Label(provider.Credentials) string { return "hosted D1 (test)" }
func (h *hosted) Allocate(_ context.Context, _ *provider.Project, name string) (string, error) {
	return filepath.Join(".nshc", name+".sqlite"), nil
}
func (h *hosted) Open(_ context.Context, s *provider.Project, t *project.Target) (backend.Backend, error) {
	return backend.OpenD1Local(s.App, filepath.Join(s.Dir, t.Locator))
}
func (h *hosted) DeployEntry(_ context.Context, _ *provider.Project, t *project.Target) (string, error) {
	h.deployed = append(h.deployed, t.Name)
	return h.origin, nil
}
func (h *hosted) SwitchRoute(_ context.Context, _ *provider.Project, t *project.Target) error {
	h.routed = append(h.routed, t.Name)
	return nil
}

var theHosted = &hosted{}

func init() {
	cf, err := provider.Get("cf")
	if err != nil {
		panic(err)
	}
	theHosted.Provider = cf
	provider.Register(theHosted)
}

func TestThirdKindOfTargetThroughTheRegistry(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "seams")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	// The hosted entry, standing in front of a database under preparation.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "write_state": backend.StateImport})
	}))
	defer srv.Close()
	theHosted.origin, theHosted.deployed, theHosted.routed = srv.URL, nil, nil

	if err := newEnv(t, dir).Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, dir)
	b, err := e.Open(ctx, e.S.ActiveTarget())
	if err != nil {
		t.Fatal(err)
	}
	a := backend.SimIdentity("cf", "a@x.io")
	if err := b.API().SignIn(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := b.API().Create(ctx, a, "todos", map[string]any{"title": "kept"}, "r1"); err != nil {
		t.Fatal(err)
	}
	b.Close()

	// No --entry-cmd, --switch-cmd or --link: the adapter does the first two,
	// and the identities are the ones the member already has on this engine.
	if err := newEnv(t, dir).Migrate(ctx, Options{To: "hosted"}); err != nil {
		t.Fatal(err)
	}
	e = newEnv(t, dir)
	tg := e.S.ActiveTarget()
	if tg == nil || tg.Name != "nsh-cf-01" || tg.Kind != "hosted" || tg.Entry != srv.URL {
		t.Fatalf("active target = %+v, want nsh-cf-01 of kind hosted behind %s", tg, srv.URL)
	}
	if strings.Join(theHosted.deployed, ",") != "nsh-cf-01" || strings.Join(theHosted.routed, ",") != "nsh-cf-01" {
		t.Fatalf("adapter calls: deployed %v, routed %v", theHosted.deployed, theHosted.routed)
	}
	b, err = e.Open(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	rs, err := b.API().List(ctx, a, "todos")
	if err != nil || len(rs) != 1 || rs[0].Fields["title"] != "kept" {
		t.Fatalf("data on the hosted target: %v %v", rs, err)
	}
	// A second target of the kind gets the next number of its own prefix, and
	// the cf numbering is untouched by it.
	if n := e.S.NextName("nsh-cf"); n != "nsh-cf-02" {
		t.Errorf("next hosted name = %s", n)
	}
	if n := e.S.NextName("cf"); n != "cf-02" {
		t.Errorf("next cf name = %s", n)
	}
	if _, err := provider.Check(e.P.App, []string{"nope"}); err == nil || !strings.Contains(err.Error(), "hosted") {
		t.Errorf("unknown kind error should list the registered kinds: %v", err)
	}
}

func TestCapabilitiesComeFromTheAdapter(t *testing.T) {
	app, err := model.Parse("cloud.ts", strings.Replace(`import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  todos: collection({ title: field.string().min(1).max(200) }).owner()
})
`, ".owner()", ".owner({ enforce: 'database' })", 1))
	if err != nil {
		t.Fatal(err)
	}
	bl, err := provider.Check(app, []string{"cf", "aws"})
	if err != nil || len(bl) != 1 || bl[0].Target != "cf" || !strings.Contains(bl[0].Why, "row-level security") {
		t.Fatalf("blockers: %v %v", bl, err)
	}
}

func TestProjectLock(t *testing.T) {
	dir := t.TempDir()
	store := project.FileStore{Dir: dir}
	unlock, err := store.Lock("migrate")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Lock("deploy"); err == nil {
		t.Fatal("the lock was taken twice")
	}
	unlock()
	lock := filepath.Join(dir, ".nshc", "lock")

	// Held by another process that is alive: refused, and it says who.
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Skip("no sleep command")
	}
	pid := other.Process.Pid
	if err := os.WriteFile(lock, []byte(itoa(pid)+" migrate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Lock("deploy"); err == nil || !strings.Contains(err.Error(), itoa(pid)) {
		t.Fatalf("lock of a live process: %v", err)
	}
	// A command refused by the lock changes nothing.
	pdir := filepath.Join(t.TempDir(), "locked")
	if err := project.Init(pdir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pdir, ".nshc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, ".nshc", "lock"), []byte(itoa(pid)+" migrate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := newEnv(t, pdir).Deploy(context.Background(), "cf"); err == nil || !strings.Contains(err.Error(), "another nshc") {
		t.Fatalf("deploy under a held lock: %v", err)
	}
	if s, _ := project.LoadState(pdir); len(s.Targets) != 0 {
		t.Fatalf("deploy under a held lock created %v", s.Targets)
	}

	// Its holder gone: taken over.
	_ = other.Process.Kill()
	_ = other.Wait()
	unlock, err = store.Lock("deploy")
	if err != nil {
		t.Fatalf("abandoned lock not taken over: %v", err)
	}
	unlock()
	// Released: the file stays, because removing it would race with the next
	// holder, but it names nobody and the lock can be taken again.
	if b, err := os.ReadFile(lock); err != nil || len(b) != 0 {
		t.Fatalf("released lock still says %q (%v)", b, err)
	}
	unlock, err = store.Lock("migrate")
	if err != nil {
		t.Fatalf("released lock not taken again: %v", err)
	}
	unlock()
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }
