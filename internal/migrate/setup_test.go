package migrate

import (
	"bytes"
	"context"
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
