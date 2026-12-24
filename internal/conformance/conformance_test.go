package conformance_test

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"nshc/internal/backend"
	"nshc/internal/conformance"
	"nshc/internal/entry"
	"nshc/internal/gen"
	"nshc/internal/model"
)

const todoTS = `import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  todos: collection({
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false)
  }).owner()
})
`

func todo(t *testing.T) *model.App {
	t.Helper()
	app, err := model.Parse("cloud.ts", todoTS)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// report fails the test for every check that did not pass, and for any that
// did not run: with a member, a code and write access nothing may be left out.
func report(t *testing.T, rs []conformance.Result) {
	t.Helper()
	if len(rs) < 25 {
		t.Errorf("only %d checks ran", len(rs))
	}
	for _, r := range rs {
		switch {
		case r.OK:
		case r.Skipped != "":
			t.Errorf("not run: %s (%s)", r.Name, r.Skipped)
		default:
			t.Errorf("failed: %s\n    got: %s", r.Name, r.Got)
		}
	}
}

func options(app *model.App, origin string, floor time.Duration) conformance.Options {
	return conformance.Options{
		Origin: origin, Email: "A@x.io", Code: func() (string, error) { return "424242", nil },
		Collection: &app.Collections[0], Write: true, StartFloor: floor,
	}
}

// The same checks, over HTTP only, against the generated Worker.
func TestWorkerConforms(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	app, dir := todo(t), t.TempDir()
	for name, text := range map[string]string{"worker.ts": gen.Worker(app), "schema.sql": gen.D1Schema(app, "open")} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	server, _ := filepath.Abs("../gen/testdata/dev_server.mjs")
	srv := exec.Command(node, "--no-warnings", server, dir, fmt.Sprint(port), "a@x.io")
	srv.Env = append(os.Environ(), "TEST_CODE=424242")
	stdout, err := srv.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	srv.Stderr = os.Stderr
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Process.Kill(); srv.Wait() })
	ready := make(chan bool, 1)
	go func() { ready <- bufio.NewScanner(stdout).Scan() }()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("worker server exited before listening")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker server did not start")
	}
	// The test server runs the Worker with its code-request hold turned off.
	report(t, conformance.Run(context.Background(), options(app, fmt.Sprintf("http://127.0.0.1:%d", port), time.Nanosecond)))
}

// And against the entry function, connected with its own restricted role.
func TestEntryFunctionConforms(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	app := todo(t)
	name := fmt.Sprintf("nshc_conf_%d", time.Now().UnixNano())
	p, err := backend.OpenPGLocal(ctx, app, admin, name)
	must(err)
	t.Cleanup(func() {
		p.Close()
		_ = backend.DropPGDatabase(context.Background(), admin, name)
		_ = backend.DropPGRole(context.Background(), admin, backend.EntryRoleName(name))
	})
	must(p.Apply(ctx, backend.StateOpen))
	must(p.ApplyMembers(ctx, backend.MemberDiff{Invite: []string{"a@x.io"}}))
	role, err := p.SetEntryRole(ctx, "conformance-pw")
	must(err)
	u, err := neturl.Parse(p.DSN)
	must(err)
	u.User = neturl.UserPassword(role, "conformance-pw")
	ep, err := backend.OpenPG(ctx, app, u.String())
	must(err)
	t.Cleanup(func() { ep.Close() })
	floor := 150 * time.Millisecond
	h, err := entry.New(ep, entry.Options{DevCode: "424242", StartFloor: floor})
	must(err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	report(t, conformance.Run(ctx, options(app, srv.URL, floor)))

	// A frozen end refuses the write and says so.
	must(p.SetState(ctx, backend.StateFrozen, ""))
	rs := conformance.Run(ctx, options(app, srv.URL, floor))
	if n := conformance.Failed(rs); n != 0 {
		t.Errorf("%d checks failed on a frozen end: %+v", n, rs)
	}
	found := false
	for _, r := range rs {
		found = found || (r.OK && r.Name == "a write while frozen is 409 frozen")
	}
	if !found {
		t.Errorf("no frozen-write check passed: %+v", rs)
	}
}

// An entry that breaks the protocol is reported, check by check.
func TestBrokenEntryIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/health" {
			fmt.Fprint(w, `{"ok":true,"write_state":"open","database":"todo-prod"}`) // tells more than it may
			return
		}
		fmt.Fprint(w, `{"ok":true}`) // lets everyone in
	}))
	defer srv.Close()
	rs := conformance.Run(context.Background(), conformance.Options{Origin: srv.URL, StartFloor: time.Nanosecond})
	failed := map[string]bool{}
	for _, r := range rs {
		if !r.OK && r.Skipped == "" {
			failed[r.Name] = true
		}
	}
	for _, name := range []string{"health answers {ok, write_state} without a token", "no token is 401 unauthenticated", "a code nobody was sent is 401 invalid_code"} {
		if !failed[name] {
			t.Errorf("not reported: %s", name)
		}
	}
	if conformance.Failed(rs) != len(failed) {
		t.Errorf("Failed() = %d, want %d", conformance.Failed(rs), len(failed))
	}
}

// The same checks against the entry function in front of a DynamoDB table,
// where the entry, not the database, keeps members to their own records.
func TestEntryFunctionConformsOnDynamo(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" || os.Getenv("NSHC_SKIP_DDB") != "" {
		t.Skip("NSHC_SKIP_PG or NSHC_SKIP_DDB set")
	}
	ctx := context.Background()
	endpoint, err := backend.EnsureDynamoLocal(ctx, os.Getenv("NSHC_DDB_ENDPOINT"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no DynamoDB stand-in: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	app := todo(t)
	d, err := backend.OpenDynamo(ctx, app, backend.DynamoConfig{Table: fmt.Sprintf("nshc-conf-%d", time.Now().UnixNano()), Endpoint: endpoint})
	must(err)
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	must(d.Apply(ctx, backend.StateOpen))
	must(d.ApplyMembers(ctx, backend.MemberDiff{Invite: []string{"a@x.io"}}))
	floor := 150 * time.Millisecond
	h, err := entry.New(d, entry.Options{DevCode: "424242", StartFloor: floor})
	must(err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	report(t, conformance.Run(ctx, options(app, srv.URL, floor)))

	must(d.SetState(ctx, backend.StateFrozen, ""))
	rs := conformance.Run(ctx, options(app, srv.URL, floor))
	if n := conformance.Failed(rs); n != 0 {
		t.Errorf("%d checks failed on a frozen end: %+v", n, rs)
	}
	found := false
	for _, r := range rs {
		found = found || (r.OK && r.Name == "a write while frozen is 409 frozen")
	}
	if !found {
		t.Errorf("no frozen-write check passed: %+v", rs)
	}
}
