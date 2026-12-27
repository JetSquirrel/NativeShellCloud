package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nshc/internal/migrate"
	"nshc/internal/project"
)

// An nsh app that already exists gets a backend without any of its own files
// being written, and deploys with no target named.
func TestInitAdoptsAnNshAppAndDeploysWithoutATarget(t *testing.T) {
	dir := t.TempDir()
	own := map[string]string{
		"nsh.json":   `{"name":"mine","id":"com.example.mine","capabilities":{"network":{"hosts":["api.example.com"]}}}`,
		"App.tsx":    "export default 1\n",
		".gitignore": "node_modules\n.nshc",
	}
	for f, c := range own {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmdInit(dir, []string{"--owner", "A@x.io", "--endpoint", "https://api.example.com"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"nsh.json", "App.tsx"} {
		if b, _ := os.ReadFile(filepath.Join(dir, f)); string(b) != own[f] {
			t.Errorf("%s was changed: %s", f, b)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "tsconfig.json")); err == nil {
		t.Error("init wrote a tsconfig.json into an app that had none")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); string(b) != "node_modules\n.nshc\ngenerated/\n" {
		t.Errorf(".gitignore = %q", b)
	}
	m, err := project.LoadMembers(filepath.Join(dir, project.MembersFile))
	if err != nil || len(m.Members) != 1 || m.Members[0].Email != "a@x.io" || m.Members[0].Role != "owner" {
		t.Fatalf("members: %+v %v", m, err)
	}
	// A second init must not replace the cloud.ts the developer now edits.
	if err := cmdInit(dir, []string{"--owner", "a@x.io"}); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("second init: %v", err)
	}

	if err := cmdDeploy(context.Background(), dir, []string{"--yes"}); err != nil {
		t.Fatal(err)
	}
	s, err := project.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if a := s.ActiveTarget(); a == nil || a.Kind != "cf" || a.Status != "active" {
		t.Fatalf("write end after deploy: %+v", a)
	}
	if s.Endpoint != "https://api.example.com" {
		t.Errorf("endpoint = %q", s.Endpoint)
	}
	if _, err := os.Stat(filepath.Join(dir, "generated", "cloud.ts")); err != nil {
		t.Errorf("the client the app imports was not generated: %v", err)
	}
}

// The kind of a first deploy comes from what cloud.ts declares.
func TestDefaultKindFollowsCloudTS(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	kindOf := func() string {
		t.Helper()
		e, err := migrate.NewEnv(dir, "")
		if err != nil {
			t.Fatal(err)
		}
		k, err := defaultKind(e)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	if k := kindOf(); k != "cf" {
		t.Errorf("Todo template: %s, want cf", k)
	}
	path := filepath.Join(dir, "cloud.ts")
	b, _ := os.ReadFile(path)
	strict := strings.Replace(string(b), ".owner()", ".owner({ enforce: 'database' })", 1)
	if strict == string(b) {
		t.Fatal("template cloud.ts has no .owner()")
	}
	if err := os.WriteFile(path, []byte(strict), 0o644); err != nil {
		t.Fatal(err)
	}
	// D1 has no row-level security, so the first kind that qualifies is aws.
	if k := kindOf(); k != "aws" {
		t.Errorf("ownership enforced by the database: %s, want aws", k)
	}
}

// nshc dev keeps a stand-in of its own: the write end's record and data are
// as they were, and nothing that is real is made or opened.
func TestDev(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	t.Run("refuses a real database", func(t *testing.T) {
		t.Setenv("NSHC_PG_URL", "postgres://admin:x@db.invalid:5432/postgres")
		err := cmdDev(context.Background(), dir, []string{"--target", "aws"})
		if err == nil || !strings.Contains(err.Error(), "this machine only") {
			t.Fatalf("dev with NSHC_PG_URL set: %v", err)
		}
		if s, _ := project.LoadState(dir); len(s.Targets) != 0 {
			t.Fatalf("a target was created: %+v", s.Targets)
		}
	})
	if err := cmdDev(context.Background(), dir, []string{"--target", "docker"}); err == nil || !strings.Contains(err.Error(), "docker stand-ins") {
		t.Fatalf("dev --target docker: %v", err)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	// A write end, with a record dev must not see.
	if err := cmdDeploy(context.Background(), dir, []string{"--yes"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdAPI(context.Background(), dir, []string{"--as", "a@x.io", "signin"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdAPI(context.Background(), dir, []string{"--as", "a@x.io", "todos", "add", "title=kept"}); err != nil {
		t.Fatal(err)
	}
	before, _ := project.LoadState(dir)
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- cmdDev(ctx, dir, []string{"--addr", addr}) }()
	post := func(path, token, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", "http://"+addr+path, strings.NewReader(body))
		req.Header.Set("content-type", "application/json")
		if token != "" {
			req.Header.Set("authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if res, err := http.Get("http://" + addr + "/api/health"); err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				break
			}
		}
		select {
		case err := <-done:
			t.Fatalf("dev ended: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("dev did not answer")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Sign in with the fixed code and list: the stand-in is empty.
	if code, body := post("/api/auth/start", "", `{"email":"a@x.io"}`); code != 200 {
		t.Fatalf("auth/start = %d %s", code, body)
	}
	code, body := post("/api/auth/verify", "", `{"email":"a@x.io","code":"123456"}`)
	var out struct{ Token string }
	if err := json.Unmarshal([]byte(body), &out); code != 200 || err != nil || out.Token == "" {
		t.Fatalf("auth/verify = %d %s", code, body)
	}
	req, _ := http.NewRequest("GET", "http://"+addr+"/api/todos", nil)
	req.Header.Set("authorization", "Bearer "+out.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || strings.Contains(string(lb), "kept") {
		t.Errorf("list on the dev stand-in = %d %s; it must not hold the write end's record", res.StatusCode, lb)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("dev: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("dev did not stop")
	}
	after, _ := project.LoadState(dir)
	if after.Active != before.Active || *after.ActiveTarget() != *before.ActiveTarget() {
		t.Errorf("dev changed the write end's record:\n%+v\n%+v", before.ActiveTarget(), after.ActiveTarget())
	}
	own := after.Preview(migrate.DevLabel)
	if own == nil || own.Kind != "cf" || own.Name == after.Active || own.Where != "local" {
		t.Fatalf("dev stand-in: %+v", own)
	}
}

// What a command line without a command means depends on the directory.
func TestBareCommand(t *testing.T) {
	empty, app, proj := t.TempDir(), t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(app, "nsh.json"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(proj, "nsh.json"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(proj, "cloud.ts"), []byte(""), 0o644)
	for _, c := range []struct {
		dir  string
		args []string
		run  string
		hint bool
	}{
		{proj, nil, "deploy", false},
		{proj, []string{"--yes"}, "deploy --yes", false},
		{proj, []string{"status"}, "status", false},
		{app, nil, "", true},
		{app, []string{"--yes"}, "--yes", false},
		{empty, nil, "", false},
	} {
		run, hint := bare(c.dir, c.args)
		if strings.Join(run, " ") != c.run || (hint != "") != c.hint {
			t.Errorf("bare(%v) = %v, hint %q; want %q, hint %v", c.args, run, hint, c.run, c.hint)
		}
	}
}

// --preview may stand alone, and a label that is empty or misplaced is an
// error, never a deploy of the write end.
func TestPreviewFlag(t *testing.T) {
	for in, want := range map[string]string{
		"--preview":              "--preview=@",
		"--preview --yes":        "--preview=@ --yes",
		"--preview pr-9 --yes":   "--preview pr-9 --yes",
		"--yes --preview":        "--yes --preview=@",
		"--target cf --preview=": "--target cf --preview=",
	} {
		if got := strings.Join(previewArgs(strings.Fields(in)), " "); got != want {
			t.Errorf("previewArgs(%q) = %q, want %q", in, got, want)
		}
	}
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := cmdDeploy(ctx, dir, []string{"--yes"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, ".nshc", "state.json"))
	for _, args := range [][]string{
		{"--preview", "", "--yes"}, // BRANCH= ; nshc deploy --preview "$BRANCH"
		{"--preview=", "--yes"},
		{"--preview", "--yes", "pr-9"},   // the label after another flag
		{"--preview", "fix#12", "--yes"}, // not a label
	} {
		if err := cmdDeploy(ctx, dir, args); err == nil {
			t.Errorf("deploy %q succeeded", args)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, ".nshc", "state.json")); string(after) != string(before) {
		t.Errorf("a refused preview changed the state:\n%s", after)
	}
	if err := cmdDeploy(ctx, dir, []string{"--preview", "pr-9", "--yes"}); err != nil {
		t.Fatal(err)
	}
	// Outside a repository the label of a bare --preview is "preview".
	if err := cmdDeploy(ctx, dir, []string{"--preview", "--yes"}); err != nil {
		t.Fatal(err)
	}
	s, _ := project.LoadState(dir)
	if s.Active != "cf-01" || s.Preview("pr-9") == nil || s.Preview(gitBranch(dir)) == nil || len(s.Targets) != 3 {
		t.Fatalf("active %q, targets %+v", s.Active, s.Targets)
	}
}
