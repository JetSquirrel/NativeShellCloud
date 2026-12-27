package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nshc/internal/backend"
	"nshc/internal/conformance"
	"nshc/internal/migrate"
	"nshc/internal/project"
)

const photosTS = `import { app, auth, collection, field, storage } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  photos: storage({ types: ['image/*', 'text/plain'], maxSize: '1MB' }).owner(),
  todos: collection({ title: field.string().trim().min(1).max(200), done: field.boolean(false) }).owner(),
})
`

// uploadJS drives the generated client: what an app does with a storage.
const uploadJS = `
const { auth, files, configure, CloudError } = await import('./cloud.ts')
const [, , origin, email, step] = process.argv
configure({ endpoint: origin })
await auth.start(email)
await auth.verify(email, '123456')
const out = {}
if (step === 'add') {
  const f = await files.photos.upload(new File(['hello ' + email], 'héllo.txt', { type: 'text/plain;charset=utf-8' }))
  out.id = f.id
  out.refused = await files.photos.upload(new File(['x'], 'a.pdf', { type: 'application/pdf' })).then(() => 'taken', e => e instanceof CloudError ? e.code : String(e))
}
out.list = (await files.photos.list()).map(f => [f.id, f.name, f.type, f.size])
out.text = []
for (const [id] of out.list) out.text.push(await (await fetch(await files.photos.url(id))).text())
console.log(JSON.stringify(out))
process.exit(0)
`

type served struct {
	origin string
	stop   func()
}

func serveHere(t *testing.T, dir string) served {
	t.Helper()
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	addr, done := fmt.Sprintf("127.0.0.1:%d", port), make(chan error, 1)
	go func() { done <- cmdServe(ctx, dir, []string{"--addr", addr, "--dev-code", "123456"}) }()
	stop := func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("serve did not stop")
		}
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if res, err := http.Get("http://" + addr + "/api/health"); err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return served{"http://" + addr, stop}
			}
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatal("serve did not answer")
		}
	}
}

// A storage on this machine from end to end: the generated client uploads to
// the Worker, the app moves to AWS's stand-in and back, and the files, whose
// they are and what may be done with them stay the same.
func TestStorageAcrossClouds(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	ctx := context.Background()
	if _, err := backend.EnsureDynamoLocal(ctx, os.Getenv("NSHC_DDB_ENDPOINT"), func(s string) { t.Log(s) }); err != nil {
		t.Skipf("no DynamoDB stand-in: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(t.TempDir(), fmt.Sprintf("photos%d", time.Now().UnixNano()%1e6))
	must(project.Init(dir, "a@x.io", "127.0.0.1"))
	must(os.WriteFile(filepath.Join(dir, "cloud.ts"), []byte(photosTS), 0o644))
	mp := filepath.Join(dir, project.MembersFile)
	m, err := project.LoadMembers(mp)
	must(err)
	m.Members = append(m.Members, project.Member{Email: "b@x.io", Role: "member"}, project.Member{Email: "c@x.io", Role: "member"})
	must(project.SaveMembers(mp, m))
	env := func() *migrate.Env {
		e, err := migrate.NewEnv(dir, "")
		must(err)
		e.Yes, e.Out, e.In = true, io.Discard, bufio.NewReader(strings.NewReader(""))
		return e
	}
	t.Cleanup(func() {
		e := env()
		for _, tg := range e.S.Targets {
			if tg.Status != "destroyed" {
				if err := e.Destroy(context.Background(), tg.Name, tg.Name == e.S.Active); err != nil {
					t.Errorf("destroy %s: %v", tg.Name, err)
				}
			}
		}
		if left, _ := os.ReadDir(filepath.Join(dir, ".nshc", "files")); len(left) > 0 {
			t.Errorf("files left after destroying every target: %v", left)
		}
	})
	must(env().Deploy(ctx, "cf"))

	gen := filepath.Join(dir, "generated")
	mod := filepath.Join(gen, "node_modules", "nsh")
	must(os.MkdirAll(mod, 0o755))
	must(os.WriteFile(filepath.Join(mod, "package.json"), []byte(`{"name":"nsh","type":"module","main":"index.js"}`), 0o644))
	must(os.WriteFile(filepath.Join(mod, "index.js"), []byte("const m = new Map()\nexport const Storage = { async getItem(k) { return m.get(k) ?? null }, async setItem(k, v) { m.set(k, v) }, async removeItem(k) { m.delete(k) } }\n"), 0o644))
	must(os.WriteFile(filepath.Join(gen, "upload.mjs"), []byte(uploadJS), 0o644))
	type result struct {
		ID, Refused string
		List        [][]any
		Text        []string
	}
	client := func(origin, email, step string) (r result) {
		cmd := exec.Command(node, "--no-warnings", filepath.Join(gen, "upload.mjs"), origin, email, step)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err == nil {
			err = json.Unmarshal(out, &r)
		}
		if err != nil {
			t.Errorf("client %s %s: %v\n%s", email, step, err, &stderr)
		}
		return r
	}
	// Every sign-in is held for 1.5 seconds: who does not wait for another
	// runs beside them.
	together := func(fs ...func()) {
		var wg sync.WaitGroup
		for _, f := range fs {
			wg.Go(f)
		}
		wg.Wait()
	}
	ids := map[string]string{}
	sees := func(origin, who string) func() {
		return func() {
			r := client(origin, who, "list")
			if len(r.List) != 1 || r.List[0][0] != ids[who] || r.List[0][1] != "héllo.txt" || r.List[0][2] != "text/plain" || r.Text[0] != "hello "+who {
				t.Errorf("%s sees %+v", who, r)
			}
		}
	}
	// The member of the conformance run is a third one: a code is asked for
	// once a minute.
	conform := func(origin string) {
		app := env().P.App
		rs := conformance.Run(ctx, conformance.Options{Origin: origin, Email: "c@x.io", Code: func() (string, error) { return "123456", nil },
			Collection: app.Collection("todos"), Storage: app.Collection("photos"), Write: true})
		if len(rs) < 45 {
			t.Errorf("only %d checks ran", len(rs))
		}
		for _, r := range rs {
			if !r.OK {
				t.Errorf("%s: %s%s", r.Name, r.Got, r.Skipped)
			}
		}
	}

	s := serveHere(t, dir)
	var ra, rb result
	together(func() { ra = client(s.origin, "a@x.io", "add") }, func() { rb = client(s.origin, "b@x.io", "add") }, func() { conform(s.origin) })
	s.stop()
	if ids["a@x.io"], ids["b@x.io"] = ra.ID, rb.ID; ra.ID == "" || rb.ID == "" || ra.Refused != "invalid" || rb.Refused != "invalid" {
		t.Fatalf("uploads: %+v %+v", ra, rb)
	}

	for _, to := range []string{backend.DynamoKind, "cf"} {
		must(env().Migrate(ctx, migrate.Options{To: to}))
		s := serveHere(t, dir)
		together(sees(s.origin, "a@x.io"), sees(s.origin, "b@x.io"), func() { conform(s.origin) })
		s.stop()
	}

	// The command line, on the same files.
	src := filepath.Join(t.TempDir(), "note.txt")
	must(os.WriteFile(src, []byte("from the command line"), 0o644))
	must(cmdAPI(ctx, dir, []string{"--as", "a@x.io", "photos", "add", src}))
	back := filepath.Join(t.TempDir(), "back.txt")
	must(cmdAPI(ctx, dir, []string{"--as", "a@x.io", "photos", "get", ids["a@x.io"], back}))
	if b, _ := os.ReadFile(back); string(b) != "hello a@x.io" {
		t.Errorf("read back %q", b)
	}
	if err := cmdAPI(ctx, dir, []string{"--as", "b@x.io", "photos", "get", ids["a@x.io"], back + "2"}); err == nil {
		t.Error("b read a file of a")
	}
	must(cmdAPI(ctx, dir, []string{"--as", "a@x.io", "photos", "rm", ids["a@x.io"]}))
}
