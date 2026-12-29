package conformance_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nshc/internal/backend"
	"nshc/internal/conformance"
	"nshc/internal/entry"
	"nshc/internal/files"
	"nshc/internal/files/s3test"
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

	// A moved end refuses the write and names the new location.
	must(p.SetState(ctx, backend.StateMoved, "https://next.example.com"))
	rs = conformance.Run(ctx, options(app, srv.URL, floor))
	if n := conformance.Failed(rs); n != 0 {
		t.Errorf("%d checks failed on a moved end: %+v", n, rs)
	}
	foundMoved := false
	for _, r := range rs {
		foundMoved = foundMoved || (r.OK && r.Name == "a write while moved is 409 moved")
	}
	if !foundMoved {
		t.Errorf("no moved-write check passed: %+v", rs)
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
	for _, name := range []string{"health answers {ok, write_state, mail} without a token", "no token is 401 unauthenticated", "a code nobody was sent is 401 invalid_code"} {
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

const photosTS = `import { app, auth, storage } from 'nsh-cloud'
export default app({ auth: auth.emailOTP(), photos: storage({ types: ['image/*'], maxSize: '1MB' }).owner() })
`

// A storage behind the entry function: with its files in a directory, which
// the entry passes on, and in S3, where the client sends them itself. And
// between members: nobody reaches a file of another.
func TestStorageConforms(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	app, err := model.Parse("cloud.ts", photosTS)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := files.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s3, bucket, stop := s3test.New()
	bucket.Unlisted = true
	t.Cleanup(stop)
	for name, store := range map[string]files.Store{"directory": dir, "S3": s3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			db := fmt.Sprintf("nshc_files_%d", time.Now().UnixNano())
			p, err := backend.OpenPGLocal(ctx, app, admin, db)
			must(err)
			t.Cleanup(func() {
				p.Close()
				_ = backend.DropPGDatabase(context.Background(), admin, db)
			})
			must(p.Apply(ctx, backend.StateOpen))
			must(p.ApplyMembers(ctx, backend.MemberDiff{Invite: []string{"a@x.io", "b@x.io"}}))
			h, err := entry.New(p, entry.Options{Storages: app.Storages(), Files: store})
			must(err)
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			tokens := map[string]string{}
			for _, who := range []string{"a", "b"} {
				tokens[who] = strings.Repeat(who, 43)
				sum := sha256.Sum256([]byte(tokens[who]))
				must(p.CreateSession(ctx, hex.EncodeToString(sum[:]), who+"@x.io", backend.NowMS(), 3600_000))
				must(p.SignIn(ctx, backend.OTPIdentity(p.Kind(), who+"@x.io")))
			}
			rs := conformance.Run(ctx, conformance.Options{Origin: srv.URL, Token: tokens["a"], Storage: app.Collection("photos"), Write: true})
			ran := 0
			for _, r := range rs {
				if r.OK {
					ran++
				} else if r.Skipped == "" {
					t.Errorf("failed: %s\n    got: %s", r.Name, r.Got)
				}
			}
			if ran < 25 {
				t.Errorf("only %d checks passed", ran)
			}

			call := func(who, method, path, body string) (int, map[string]any) {
				req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+tokens[who])
				res, err := http.DefaultClient.Do(req)
				must(err)
				defer res.Body.Close()
				out := map[string]any{}
				_ = json.NewDecoder(res.Body).Decode(&out)
				return res.StatusCode, out
			}
			sum := sha256.Sum256([]byte("x"))
			status, made := call("a", "POST", "/api/photos", `{"request_id":"r","fields":{"name":"x","type":"image/png","size":1,"sha256":"`+hex.EncodeToString(sum[:])+`"}}`)
			if status != 201 {
				t.Fatalf("create: %d %v", status, made)
			}
			at := "/api/photos/" + made["id"].(string)
			others := []string{"PUT " + at + "/content", "POST " + at + "/ready", "GET " + at + "/url", "DELETE " + at}
			for _, r := range others {
				m, path, _ := strings.Cut(r, " ")
				if got, out := call("b", m, path, "x"); got != 404 {
					t.Errorf("b: %s = %d %v, want 404", r, got, out)
				}
			}
			// Frozen: neither content nor its confirmation is taken.
			must(p.SetState(ctx, backend.StateFrozen, ""))
			if name == "directory" {
				if got, out := call("a", "PUT", at+"/content", "x"); got != 409 || out["error"] != "frozen" {
					t.Errorf("an upload while frozen: %d %v", got, out)
				}
			}
			id := made["id"].(string)
			_ = store.Put(ctx, files.Key("photos", id), files.Info{Type: "image/png", Size: 1, SHA256: hex.EncodeToString(sum[:])}, strings.NewReader("x"))
			if got, out := call("a", "POST", at+"/ready", ""); got != 409 || out["error"] != "frozen" {
				t.Errorf("ready while frozen: %d %v", got, out)
			}
		})
	}
}
