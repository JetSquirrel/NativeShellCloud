package gen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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

// TestGeneratedWorker runs worker.ts in Node (type stripping) on node:sqlite
// with the generated D1 schema: the code that would ship, not a Go mirror.
func TestGeneratedWorker(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	app, err := model.Parse("cloud.ts", todoTS)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	// The Worker under test lists one origin; a second one lists none.
	listed := *app
	listed.Origins = []string{"https://app.example.com"}
	must(os.WriteFile(filepath.Join(dir, "worker.ts"), []byte(Worker(&listed)), 0o644))
	must(os.WriteFile(filepath.Join(dir, "bare.ts"), []byte(Worker(app)), 0o644))
	must(os.WriteFile(filepath.Join(dir, "schema.sql"), []byte(D1Schema(app, "open")), 0o644))
	script, _ := filepath.Abs("testdata/worker_smoke.mjs")
	// The first todo the smoke test creates; its stored hash must equal Go's.
	wantHash := model.RequestHash(app.Collection("todos"), map[string]any{"title": "发布第一个 NSH 应用", "done": false})
	out, err := exec.Command(node, "--no-warnings", script, dir, wantHash, filepath.Join(dir, "bare.ts")).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok ") {
		t.Fatalf("worker smoke failed: %v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}

// TestOpenSignupWorker runs the Worker of an app anyone may join: who gets a
// code, when an address becomes a member, and what holds the mail back.
func TestOpenSignupWorker(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	app, err := model.Parse("cloud.ts", strings.Replace(todoTS, "auth.emailOTP()", "auth.emailOTP({ signup: 'open' })", 1))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for f, c := range map[string]string{"worker.ts": Worker(app), "schema.sql": D1Schema(app, "open")} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script, _ := filepath.Abs("testdata/signup_smoke.mjs")
	out, err := exec.Command(node, "--no-warnings", script, dir).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok ") {
		t.Fatalf("sign-up smoke failed: %v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}
