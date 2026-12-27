package gen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/model"
)

// A Storage like nsh's, in memory, with a way for the test to look inside.
const nshStub = `const m = new Map()
export const Storage = {
  async getItem(k) { return m.has(k) ? m.get(k) : null },
  async setItem(k, v) { m.set(k, String(v)) },
  async removeItem(k) { m.delete(k) },
  dump() { return Object.fromEntries(m) },
}
`

// TestGeneratedClient runs generated/cloud.ts in Node: configure() points
// it at another entry, and a token only goes to the entry that issued it.
func TestGeneratedClient(t *testing.T) {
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
	must(os.WriteFile(filepath.Join(dir, "cloud.ts"), []byte(Client(app, "https://built.example/")), 0o644))
	mod := filepath.Join(dir, "node_modules", "nsh")
	must(os.MkdirAll(mod, 0o755))
	must(os.WriteFile(filepath.Join(mod, "package.json"), []byte(`{"name":"nsh","type":"module","main":"index.js"}`), 0o644))
	must(os.WriteFile(filepath.Join(mod, "index.js"), []byte(nshStub), 0o644))
	script, _ := filepath.Abs("testdata/client_smoke.mjs")
	out, err := exec.Command(node, "--no-warnings", script, dir).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok ") {
		t.Fatalf("client smoke failed: %v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}

func TestGeneratedStorage(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	app, err := model.Parse("cloud.ts", `import { app, auth, storage } from 'nsh-cloud'
export default app({ auth: auth.emailOTP(), photos: storage({ types: ['image/*'], maxSize: '1MB' }) })
`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, text := range map[string]string{
		"worker.ts": Worker(app), "schema.sql": D1Schema(app, "open"), "cloud.ts": Client(app, "https://built.example"),
		"node_modules/nsh/package.json": `{"name":"nsh","type":"module","main":"index.js"}`, "node_modules/nsh/index.js": nshStub,
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script, _ := filepath.Abs("testdata/files_smoke.mjs")
	out, err := exec.Command(node, "--no-warnings", script, dir).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok ") {
		t.Fatalf("files smoke failed: %v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}
