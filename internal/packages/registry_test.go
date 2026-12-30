package packages

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nshc/internal/files"
	"nshc/internal/files/s3test"
	"nshc/internal/model"
)

// testdata was made and signed by nsh 0.11.0: builds 12 and 13 of one app,
// 13 with a patch from 12. The keys were thrown away.

func fixture(t *testing.T) *App {
	t.Helper()
	app, err := LoadApp("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Takes(); err != nil {
		t.Fatal(err)
	}
	return app
}

func trust(context.Context, string, *App, *Build) error { return nil }

func read(t *testing.T, build int) *Bundle {
	t.Helper()
	b, err := Read(context.Background(), fixture(t), fmt.Sprintf("testdata/dist%d", build), trust)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadTakesWhatNshSigned(t *testing.T) {
	b := read(t, 13)
	if b.Number != 13 || b.Version != "1.3.0" || b.MinRuntime != "0.11.0" || len(b.Files) != 5 {
		t.Fatalf("%+v", b.Build)
	}
}

func TestReadRefusesWhatAnAppWould(t *testing.T) {
	edit := func(dir, name string, f func(string) string) {
		p := filepath.Join(dir, name)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f(string(b))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const pkg = "com.example.notes-13.nshpkg"
	for want, change := range map[string]func(dir string, app *App){
		"was not signed with the key": func(dir string, _ *App) {
			edit(dir, manifestFile, func(s string) string { return strings.Replace(s, `"build": 13`, `"build": 14`, 1) })
		},
		"not the contents of a .pub": func(_ string, app *App) { app.Updater.PublicKey = "nonsense" },
		"not the file that":          func(dir string, _ *App) { edit(dir, pkg, func(s string) string { return s + "x" }) },
		// The missing file by its name: what the system says about it differs (Windows: "cannot find the file").
		"notes.zh.md": func(dir string, _ *App) { os.Remove(filepath.Join(dir, "notes.zh.md")) },
		"is a signing key": func(dir string, _ *App) {
			_ = os.MkdirAll(filepath.Join(dir, "keys"), 0o755)
			_ = os.WriteFile(filepath.Join(dir, "keys", "update.secret"), nil, 0o600)
		},
		"and this app is":     func(_ string, app *App) { app.ID = "com.example.other" },
		"the manifest's sign": func(dir string, _ *App) { os.Remove(filepath.Join(dir, signatureFile)) },
		"has no latest.json":  func(dir string, _ *App) { os.Remove(filepath.Join(dir, manifestFile)) },
		"is not a file of at most": func(dir string, _ *App) { // a link to somewhere else
			os.Remove(filepath.Join(dir, pkg))
			if err := os.Symlink(filepath.Join("..", "secret"), filepath.Join(dir, pkg)); err != nil {
				t.Skip(err)
			}
		},
	} {
		dir, app := t.TempDir(), fixture(t)
		if err := os.CopyFS(dir, os.DirFS("testdata/dist13")); err != nil {
			t.Fatal(err)
		}
		change(dir, app)
		if _, err := Read(context.Background(), app, dir, trust); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got: %v", want, err)
		}
	}
}

func TestNshVerify(t *testing.T) {
	if _, err := exec.LookPath("nsh"); err != nil {
		t.Skip("no nsh CLI")
	}
	ctx, app := context.Background(), fixture(t)
	if _, err := Read(ctx, app, "testdata/dist13", NshVerify); err != nil {
		t.Fatal(err)
	}
	// Signed, and not the build the manifest speaks of.
	r := read(t, 13).Build
	if err := NshVerify(ctx, "testdata/dist12/com.example.notes-12.nshpkg", app, &r); err == nil || !strings.Contains(err.Error(), "not the one") {
		t.Errorf("another build: %v", err)
	}
	app.Updater.Packages.Roots = []string{app.Updater.PublicKey}
	if _, err := Read(ctx, app, "testdata/dist13", NshVerify); err == nil || !strings.Contains(err.Error(), "would refuse the package") {
		t.Errorf("a root that did not certify the key: %v", err)
	}
}

func TestConfig(t *testing.T) {
	dir, app := t.TempDir(), fixture(t)
	for _, bad := range []string{"http://updates.example.com", "https://updates.example.com/x", "https://a.workers.dev", "https://x'y.example.com", "https://localhost", "updates.example.com"} {
		if _, err := NewConfig(dir, app, bad); err == nil {
			t.Errorf("origin %s was taken", bad)
		}
	}
	if _, err := LoadConfig(dir, app); err == nil || !strings.Contains(err.Error(), "--package-origin") {
		t.Errorf("no config: %v", err)
	}
	const origin = "https://updates.example.com"
	want, err := NewConfig(dir, app, origin)
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := want.Save(dir); err != nil || len(wrote) != 2 {
		t.Fatal(wrote, err)
	}
	if got, err := LoadConfig(dir, app); err != nil || *got != *want {
		t.Fatalf("%+v %v", got, err)
	}
	ts, _ := os.ReadFile(filepath.Join(dir, ClientFile))
	if !strings.Contains(string(ts), "const ORIGIN = 'https://updates.example.com'\nconst APP = 'com.example.notes'\n") {
		t.Error("updates.ts does not ask that address")
	}
	// Again: nothing is written over.
	if err := os.WriteFile(filepath.Join(dir, ClientFile), append(ts, "// mine\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	again, err := NewConfig(dir, app, origin)
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := again.Save(dir); err != nil || len(wrote) != 0 {
		t.Error(wrote, err)
	}
	if _, err := NewConfig(dir, app, "https://other.example.com"); err == nil || !strings.Contains(err.Error(), "the apps that are out ask there") {
		t.Errorf("another address: %v", err)
	}
	if err := CheckClient(dir, &Config{App: app.ID, Origin: "https://other.example.com"}); err == nil {
		t.Error("code that asks another address was taken")
	}
	if err := CheckClient(t.TempDir(), want); err != nil {
		t.Errorf("an app without updates.ts: %v", err)
	}
	app.ID = "com.example.other"
	if _, err := LoadConfig(dir, app); err == nil {
		t.Error("the config of another app was taken")
	}
	// A file of that name that is the app's own.
	if err := os.Remove(filepath.Join(dir, ConfigFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewConfig(dir, app, origin); err == nil || !strings.Contains(err.Error(), "nshc did not write it") {
		t.Errorf("somebody else's updates.ts: %v", err)
	}
}

// account is a Cloud: a bucket, and the Worker under Node once it is put.
type account struct {
	t       *testing.T
	s3      *files.S3
	bucket  *s3test.Bucket
	made    bool
	host    string
	worker  string // address of the running Worker
	puts    int
	breakIt func(key string, body []byte) []byte // what the Worker reads instead
	onPut   func()
}

func (a *account) Bucket(context.Context) (*files.S3, error) {
	if !a.made {
		return nil, nil
	}
	return a.s3, nil
}
func (a *account) MakeBucket(ctx context.Context) (*files.S3, error) {
	a.made = true
	return a.Bucket(ctx)
}
func (a *account) Attach(_ context.Context, host string) error { a.host = host; return nil }
func (a *account) PutWorker(_ context.Context, script []byte) error {
	a.puts++
	if a.onPut != nil {
		a.onPut()
	}
	if a.worker != "" {
		return nil
	}
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		b := a.bucket.Get(key)
		if a.breakIt != nil {
			b = a.breakIt(key, b)
		}
		if b == nil {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(b)
	}))
	a.t.Cleanup(store.Close)
	file := filepath.Join(a.t.TempDir(), "worker.mjs")
	if err := os.WriteFile(file, script, 0o644); err != nil {
		return err
	}
	c := exec.Command("node", "testdata/serve.mjs", file, store.URL)
	c.Stderr = os.Stderr
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	a.t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	line := bufio.NewScanner(out)
	if !line.Scan() {
		return errors.New("the Worker did not start")
	}
	a.worker = "http://127.0.0.1:" + line.Text()
	return nil
}

// RoundTrip is the public internet: the attached host leads to the Worker.
func (a *account) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != a.host {
		return nil, errors.New("no such host")
	}
	to, _ := url.Parse(a.worker)
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", to.Host
	return http.DefaultTransport.RoundTrip(r)
}

// setup returns a registry that was not made yet.
func setup(t *testing.T) (*account, *Registry) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	s3, bucket, stop := s3test.New()
	t.Cleanup(stop)
	a := &account{t: t, s3: s3, bucket: bucket}
	return a, &Registry{
		App: fixture(t), Config: &Config{Version: 1, App: "com.example.notes", Origin: "https://updates.example.com"},
		Cloud: a, Confirm: func(string) bool { return true }, Out: io.Discard, HTTP: &http.Client{Transport: a}, Wait: 50 * time.Millisecond,
	}
}

func ready(t *testing.T) (*account, *Registry) {
	t.Helper()
	a, p := setup(t)
	if err := p.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, p
}

// ship pushes r and releases it.
func ship(t *testing.T, p *Registry, r *Bundle) {
	t.Helper()
	if err := p.Push(context.Background(), r, nil); err != nil {
		t.Fatal(err)
	}
	if err := p.Release(context.Background(), r.Number, nil); err != nil {
		t.Fatal(err)
	}
}

func (a *account) get(path string, headers ...string) (int, string, http.Header) {
	a.t.Helper()
	req, _ := http.NewRequest("GET", "https://updates.example.com"+path, nil)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := (&http.Client{Transport: a}).Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

const at = "/v1/com.example.notes/1/0.11.0/42/"

func fails(t *testing.T, what string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: want %q, got: %v", what, want, err)
	}
}

func TestInit(t *testing.T) {
	ctx := context.Background()
	a, p := setup(t)
	_, err := p.List(ctx)
	fails(t, "list without a registry", err, "no package registry")
	fails(t, "push without a registry", p.Push(ctx, read(t, 12), nil), "no package registry")
	p.Confirm = func(string) bool { return false }
	if err := p.Init(ctx); err == nil || a.made {
		t.Fatalf("made without a yes: %v", err)
	}
	p.Confirm = func(string) bool { return true }
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	p.Confirm = func(string) bool { t.Error("asked again"); return false }
	if err := p.Init(ctx); err != nil || a.puts != 2 {
		t.Fatalf("again: %v, %d", err, a.puts)
	}
	// A project with a newer nshc was here.
	o, err := a.s3.Read(ctx, markerKey)
	if err != nil {
		t.Fatal(err)
	}
	newer, _ := json.Marshal(marker{Version: 1, Worker: workerVersion + 1})
	if _, err := a.s3.Write(ctx, markerKey, newer, o.ETag); err != nil {
		t.Fatal(err)
	}
	if err := p.Init(ctx); err != nil || a.puts != 2 {
		t.Fatalf("put an older Worker back: %v, %d", err, a.puts)
	}
}

// A release changes the Worker, which all apps share, only when it is older
// than the index this nshc writes.
func TestAReleaseLeavesTheWorkerAlone(t *testing.T) {
	ctx := context.Background()
	a, p := ready(t)
	ship(t, p, read(t, 12))
	if a.puts != 1 {
		t.Fatalf("the Worker was put %d times", a.puts)
	}
	o, err := a.s3.Read(ctx, markerKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.s3.Write(ctx, markerKey, []byte(`{"version":1,"worker":0}`), o.ETag); err != nil {
		t.Fatal(err)
	}
	ship(t, p, read(t, 13))
	if a.puts != 2 {
		t.Fatalf("an older Worker was left: %d", a.puts)
	}
}

func TestABucketOfSomebodyElseIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	a, p := setup(t)
	a.made = true
	if _, err := a.s3.Write(ctx, "holiday/photo", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	fails(t, "init", p.Init(ctx), "left alone")
	if a.puts != 0 || a.host != "" {
		t.Error("a Worker was put in front of it")
	}
}

func TestPushThenRelease(t *testing.T) {
	ctx := context.Background()
	a, p := ready(t)
	for i, build := range []int{12, 13} {
		r := read(t, build)
		if err := p.Push(ctx, r, nil); err != nil {
			t.Fatal(err)
		}
		// In the registry, and no app hears of it.
		code, got, _ := a.get(at + manifestFile)
		if i == 0 && code != 404 || i == 1 && got != string(read(t, 12).data[manifestFile]) {
			t.Fatalf("build %d is given out at the push: HTTP %d", build, code)
		}
		if err := p.Release(ctx, r.Number, nil); err != nil {
			t.Fatal(err)
		}
		// All that an app asks for, next to the manifest.
		for name, want := range r.data {
			if code, got, _ := a.get(at + name); code != 200 || got != string(want) {
				t.Errorf("build %d, %s: HTTP %d, %d bytes", build, name, code, len(got))
			}
		}
	}
	if x, err := p.List(ctx); err != nil || x.Current != 13 || len(x.Builds) != 2 || x.Builds[0].Released == 0 {
		t.Fatalf("list: %+v %v", x, err)
	}

	pkg := string(read(t, 13).data["com.example.notes-13.nshpkg"])
	const file = at + "com.example.notes-13.nshpkg"
	for header, want := range map[string]string{"bytes=100-": pkg[100:], "bytes=10-19": pkg[10:20]} {
		if code, got, h := a.get(file, "Range", header); code != 206 || got != want || !strings.HasPrefix(h.Get("Content-Range"), "bytes 1") {
			t.Errorf("Range %s: HTTP %d, %d bytes, %s", header, code, len(got), h.Get("Content-Range"))
		}
	}
	if code, _, _ := a.get(file, "Range", "bytes=999999-"); code != 416 {
		t.Errorf("a range past the end: HTTP %d", code)
	}
	if code, got, _ := a.get(file, "Range", "bytes=-5"); code != 200 || got != pkg {
		t.Errorf("a range nsh does not ask for: HTTP %d", code)
	}
	for _, name := range []string{manifestFile, "com.example.notes-13.nshpkg"} {
		if _, _, h := a.get(at + name); h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s may be kept, and would outlive the next release", name)
		}
	}
	// A download that began with another file starts over.
	_, _, h := a.get(file)
	if code, got, _ := a.get(file, "Range", "bytes=100-", "If-Range", h.Get("Etag")); code != 206 || got != pkg[100:] {
		t.Errorf("If-Range with the file's own tag: HTTP %d", code)
	}
	if code, got, _ := a.get(file, "Range", "bytes=100-", "If-Range", `"other"`); code != 200 || got != pkg {
		t.Errorf("If-Range with another file's tag: HTTP %d, %d bytes", code, len(got))
	}
	for _, path := range []string{"/", "/registry.json", "/com.example.notes/index.json", at + "index.json", "/v1/com.example.notes/12/0.11.0/100/latest.json",
		"/v1/com.example.notes/x/0.11.0/7/latest.json", "/v1/com.example.other/12/0.11.0/7/latest.json", at + "constructor", at + strings.Repeat("0", 64), at + "..%2findex.json"} {
		if code, _, _ := a.get(path); code != 404 {
			t.Errorf("%s: HTTP %d", path, code)
		}
	}
	res, err := (&http.Client{Transport: a}).Post("https://updates.example.com"+at+manifestFile, "text/plain", strings.NewReader("x"))
	if err != nil || res.StatusCode != 405 {
		t.Errorf("POST: %v %v", res, err)
	}

	// The same again only checks; an older one, or other contents, is refused.
	p.Confirm = func(string) bool { t.Error("asked about nothing new"); return true }
	if err := p.Push(ctx, read(t, 13), nil); err != nil {
		t.Errorf("the same push again: %v", err)
	}
	if err := p.Release(ctx, 13, nil); err != nil {
		t.Errorf("the same release again: %v", err)
	}
	older := read(t, 12)
	older.Number = 11
	fails(t, "an older push", p.Push(ctx, older, nil), "older than build 13")
	fails(t, "a build that is not there", p.Release(ctx, 99, nil), "not in the registry")
	other := read(t, 13)
	other.Files[manifestFile] = File{SHA256: strings.Repeat("0", 64)}
	fails(t, "other contents under a released build", p.Push(ctx, other, nil), "other contents")
	p.App.Updater.PublicKey = p.App.Updater.Packages.Roots[0]
	fails(t, "a key that changed since the push", p.Check(ctx, 13, nil), "was not signed with the key")
}

// Two apps in one registry: neither is given what is the other's.
func TestTwoApps(t *testing.T) {
	ctx := context.Background()
	a, p := ready(t)
	ship(t, p, read(t, 13))
	q := *p
	q.Config = &Config{Version: 1, App: "com.example.other", Origin: p.Config.Origin}
	if err := q.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if x, err := q.List(ctx); err != nil || len(x.Builds) != 0 {
		t.Fatalf("a new app has %+v %v", x, err)
	}
	ship(t, &q, read(t, 12))
	for app, build := range map[string]int{"com.example.notes": 13, "com.example.other": 12} {
		if _, got, _ := a.get("/v1/" + app + "/1/0.11.0/0/" + manifestFile); got != string(read(t, build).data[manifestFile]) {
			t.Errorf("%s is not given build %d", app, build)
		}
	}
	sum := read(t, 13).Files["com.example.notes-13.nshpkg"].SHA256
	if code, _, _ := a.get("/v1/com.example.other/1/0.11.0/0/" + sum); code != 404 {
		t.Errorf("one app's file under the other's address: HTTP %d", code)
	}
}

// An app on an older nsh is given the newest released build it runs.
func TestAnOlderRuntimeGetsWhatItRuns(t *testing.T) {
	a, p := ready(t)
	old, now := read(t, 12), read(t, 13)
	now.MinRuntime = "0.12.0" // as the index has it; the manifest is not read again
	ship(t, p, old)
	ship(t, p, now)
	for runtime, want := range map[string]*Bundle{"0.11.9": old, "0.12.0": now, "0.12.0-beta.1": now, "1.0.0": now, "0.1.0": now} {
		for _, f := range []string{manifestFile, signatureFile} {
			if code, got, _ := a.get("/v1/com.example.notes/1/" + runtime + "/0/" + f); code != 200 || got != string(want.data[f]) {
				t.Errorf("runtime %s, %s: not build %d (HTTP %d)", runtime, f, want.Number, code)
			}
		}
	}
}

// Whatever goes wrong before the end, apps keep what they had, and running
// the command again finishes it.
func TestAFailedReleaseIsNotGivenOut(t *testing.T) {
	ctx := context.Background()
	a, p := ready(t)
	ship(t, p, read(t, 12))
	current := func() string {
		_, got, _ := a.get(at + manifestFile)
		var m struct{ Version string }
		_ = json.Unmarshal([]byte(got), &m)
		return m.Version
	}
	next := read(t, 13)
	if err := p.Push(ctx, next, nil); err != nil {
		t.Fatal(err)
	}
	a.breakIt = func(key string, b []byte) []byte {
		if strings.HasSuffix(key, "o/"+next.Files[next.Package].SHA256) {
			return append([]byte("x"), b[1:]...)
		}
		return b
	}
	err := p.Release(ctx, 13, nil)
	fails(t, "a package that arrives broken", err, "NOT released")
	fails(t, "a package that arrives broken", err, "not the bytes")
	if v := current(); v != "1.2.0" {
		t.Fatalf("apps are given %s", v)
	}
	a.breakIt = nil
	// Somebody else changes the index while this release is checked.
	done := false
	a.breakIt = func(key string, body []byte) []byte {
		if !done && strings.Contains(key, "/o/") {
			done = true
			b, x, etag, err := p.open(ctx)
			if err != nil {
				t.Error(err)
				return body
			}
			x.Builds[0].Pushed++
			if err := p.writeIndex(ctx, b, x, etag); err != nil {
				t.Error(err)
			}
		}
		return body
	}
	fails(t, "two at once", p.Release(ctx, 13, nil), "somebody else")
	if v := current(); v != "1.2.0" || !done {
		t.Fatalf("apps are given %s", v)
	}
	a.breakIt = nil
	p.Confirm = func(string) bool { return false }
	if err := p.Release(ctx, 13, nil); err == nil || current() != "1.2.0" {
		t.Fatalf("released without a yes: %v", err)
	}
	p.Confirm = func(string) bool { return true }
	if err := p.Release(ctx, 13, nil); err != nil || current() != "1.3.0" {
		t.Fatalf("the last try: %v", err)
	}
}

// Every build may call its package app.nshpkg.
func TestTheSameFileNameInEveryBuild(t *testing.T) {
	a, p := ready(t)
	for _, build := range []int{12, 13} {
		r := read(t, build)
		r.Files["app.nshpkg"], r.data["app.nshpkg"] = r.Files[r.Package], r.data[r.Package]
		delete(r.Files, r.Package)
		r.Package = "app.nshpkg"
		ship(t, p, r)
		if _, got, _ := a.get(at + "app.nshpkg"); got != string(r.data["app.nshpkg"]) {
			t.Errorf("build %d is not what its name gives", build)
		}
	}
}

// A build that was never released stays away from apps for good, also from
// those whose nsh cannot run the one that came after it.
func TestABuildThatWasSkippedIsNeverGivenOut(t *testing.T) {
	ctx := context.Background()
	a, p := ready(t)
	ship(t, p, read(t, 12))
	if err := p.Push(ctx, read(t, 13), nil); err != nil {
		t.Fatal(err)
	}
	next := read(t, 13)
	next.Number, next.MinRuntime = 14, "0.12.0"
	ship(t, p, next)
	if _, got, _ := a.get(at + manifestFile); got != string(read(t, 12).data[manifestFile]) {
		t.Error("an older nsh is given the build that was skipped")
	}
}

// A build that was not released yet may be pushed again, corrected.
func TestPushAgain(t *testing.T) {
	ctx := context.Background()
	a, p := ready(t)
	first := read(t, 12)
	first.Number = 13
	if err := p.Push(ctx, first, nil); err != nil {
		t.Fatal(err)
	}
	ship(t, p, read(t, 13))
	if _, got, _ := a.get(at + manifestFile); got != string(read(t, 13).data[manifestFile]) {
		t.Error("the first push is given out")
	}
	if x, _ := p.List(ctx); len(x.Builds) != 1 {
		t.Errorf("%+v", x)
	}
}

func parseModel(t *testing.T, fields string) *model.App {
	t.Helper()
	app, err := model.Parse("cloud.ts", `import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  todos: collection({ title: field.string().trim().min(1).max(200)`+fields+` }).owner(),
})
`)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// New code may run on a backend that has more than it asks for, and not on
// one that has less.
func TestABuildNeedsItsBackend(t *testing.T) {
	ctx := context.Background()
	_, p := ready(t)
	small, big := parseModel(t, ""), parseModel(t, ", done: field.boolean(false)")
	if err := p.Push(ctx, read(t, 12), small); err != nil {
		t.Fatal(err)
	}
	if err := p.Push(ctx, read(t, 13), big); err != nil {
		t.Fatal(err)
	}
	for _, have := range []*model.App{small, big, nil} {
		if err := p.Check(ctx, 12, have); err != nil {
			t.Error(err)
		}
	}
	err := p.Release(ctx, 13, small)
	fails(t, "a field that is missing", err, "does not declare")
	fails(t, "a field that is missing", err, "done")
	if err := p.Release(ctx, 13, big); err != nil {
		t.Error(err)
	}
}

// A bad build is stopped by going back to one that was released: the apps
// that took it keep it, and no other is given it.
func TestStopABuild(t *testing.T) {
	ctx := context.Background()
	a, p := ready(t)
	ship(t, p, read(t, 12))
	ship(t, p, read(t, 13))
	given := func() string {
		_, got, _ := a.get(at + manifestFile)
		return got
	}
	asked := ""
	p.Confirm = func(q string) bool { asked = q; return true }
	if err := p.Release(ctx, 12, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(asked, "Stop giving out build 13") || given() != string(read(t, 12).data[manifestFile]) {
		t.Fatalf("asked %q, and build 13 is still given out", asked)
	}
	x, err := p.List(ctx)
	if err != nil || x.Current != 12 || x.Find(13).Released == 0 {
		t.Fatalf("%+v %v", x, err)
	}
	// Apps have build 13: nothing at or below it can follow.
	same := read(t, 12)
	same.Number = 13
	fails(t, "other code as the stopped build", p.Push(ctx, same, nil), "other contents")
	// The correction is a higher build, and the stopped one can come back.
	fix := read(t, 13)
	fix.Number = 14
	if err := p.Push(ctx, fix, nil); err != nil {
		t.Fatal(err)
	}
	if err := p.Release(ctx, 13, nil); err != nil || given() != string(read(t, 13).data[manifestFile]) {
		t.Fatalf("the stopped build again: %v", err)
	}
	// A build that was never released, below what apps were given.
	ship(t, p, fix)
	late := read(t, 12)
	late.Number = 11
	fails(t, "a push below what apps have", p.Push(ctx, late, nil), "older than build 14")
}

func TestABuildWithoutARuntimeIsRefused(t *testing.T) {
	if runtimeOf("") != "" || runtimeOf("1.2") != "1.2" || runtimeOf("0.12.0-beta.1") != "0.12.0" || runtimeOf("x") != "" {
		t.Error("runtimeOf")
	}
	_, p := ready(t)
	r := read(t, 12)
	r.MinRuntime = ""
	if err := p.Push(context.Background(), r, nil); err != nil {
		t.Fatal(err)
	}
	fails(t, "no minRuntime", p.Release(context.Background(), 12, nil), "no version")
}
