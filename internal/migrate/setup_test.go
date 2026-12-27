package migrate

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/project"
	"nshc/internal/provider"
)

// A first deploy to an account that is not ready stops before anything is
// made, and says what is missing.
func TestDeployStopsBeforeAnAccountThatIsNotReady(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "notready")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, dir)
	var out bytes.Buffer
	e.Out = &out
	// A Cloudflare switch with no token: nothing can be made there.
	e.Creds = creds{provider.KeyCFRemote: "1"}
	err := e.Deploy(ctx, "cf")
	if err == nil || !strings.Contains(err.Error(), "nshc setup cf") || !strings.Contains(err.Error(), "Nothing was created") {
		t.Fatalf("deploy: %v", err)
	}
	if !strings.Contains(out.String(), "✗ Credentials") {
		t.Errorf("the missing thing is not named:\n%s", out.String())
	}
	if len(e.S.Targets) != 0 {
		t.Errorf("a target was recorded: %+v", e.S.Targets)
	}
}

// A model change the target cannot take leaves no trace: generated/ and the
// history are as they were.
func TestRefusedModelChangeWritesNothing(t *testing.T) {
	ctx, dir := setup(t)
	if err := newEnv(t, dir).Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	snap := func() string {
		var b strings.Builder
		for _, d := range []string{"generated", filepath.Join("cloud", "history")} {
			filepath.WalkDir(filepath.Join(dir, d), func(p string, e os.DirEntry, err error) error {
				if err == nil && !e.IsDir() {
					c, _ := os.ReadFile(p)
					b.WriteString(p + "\n" + string(c))
				}
				return nil
			})
		}
		return b.String()
	}
	before := snap()
	src, err := os.ReadFile(filepath.Join(dir, "cloud.ts"))
	if err != nil {
		t.Fatal(err)
	}
	// A new field without a default: rows that exist would have none.
	changed := strings.Replace(string(src), "done: field.boolean(false)", "done: field.boolean(false),\n    note: field.string().min(1).max(50)", 1)
	if changed == string(src) {
		t.Fatalf("the template's cloud.ts is not what this test edits:\n%s", src)
	}
	if err := os.WriteFile(filepath.Join(dir, "cloud.ts"), []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	err = newEnv(t, dir).Deploy(ctx, "cf")
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("deploy of a refused change: %v", err)
	}
	if snap() != before {
		t.Error("a refused change rewrote generated/ or added to cloud/history")
	}
}
