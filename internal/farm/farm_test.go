package farm

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nshc/internal/project"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A bundle is the app's sources and nothing built or kept: no state, no
// dependencies, no generated files. Its members are the ones the run was
// given, whatever file they came from.
func TestPack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@example.com", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "src", "util.ts"), "export const x = 1\n")
	for _, f := range []string{".nshc/state.json", ".nsh/out/app.js", "node_modules/x/index.js", "generated/cloud.ts", "src/node_modules/y.js"} {
		write(t, filepath.Join(dir, filepath.FromSlash(f)), "no\n")
	}
	other := filepath.Join(t.TempDir(), "members.json")
	write(t, other, `{"version":1,"members":[{"email":"b@example.com","role":"owner"}]}`)

	b, err := Pack(context.Background(), dir, other)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	if err := Unpack(b, out); err != nil {
		t.Fatal(err)
	}
	var got []string
	filepath.WalkDir(out, func(path string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			rel, _ := filepath.Rel(out, path)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(got)
	want := []string{"App.tsx", "cloud.members.json", "cloud.ts", "nsh.json", "nshc.lock", "src/util.ts", "tsconfig.json"}
	for _, f := range want {
		if !slices.Contains(got, f) {
			t.Errorf("the bundle lacks %s; it has %v", f, got)
		}
	}
	for _, f := range got {
		if strings.Contains(f, "node_modules") || strings.HasPrefix(f, ".ns") || strings.HasPrefix(f, "generated") {
			t.Errorf("the bundle carries %s", f)
		}
	}
	m, _ := os.ReadFile(filepath.Join(out, project.MembersFile))
	if !strings.Contains(string(m), "b@example.com") || strings.Contains(string(m), "a@example.com") {
		t.Errorf("members in the bundle: %s", m)
	}

	// A bundle never writes outside the directory it is unpacked in.
	if err := Unpack(evil(t), filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("a bundle with ../ in a name was unpacked")
	}
	// Standard zip directory entries unpack cleanly alongside their files.
	if err := Unpack(withDirEntry(t), filepath.Join(t.TempDir(), "withdir")); err != nil {
		t.Errorf("a bundle with a directory entry failed: %v", err)
	}
	// Without the app's manifest there is nothing to run.
	os.Remove(filepath.Join(dir, "nsh.json"))
	if _, err := Pack(context.Background(), dir, other); err == nil {
		t.Error("a directory without nsh.json was packed")
	}
}

func evil(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("../escaped.txt")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("x"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func withDirEntry(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if _, err := zw.Create("src/"); err != nil {
		t.Fatal(err)
	}
	w, err := zw.Create("src/util.ts")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("export const x = 1\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAllowHost(t *testing.T) {
	hosts := func(path string) []any {
		b, _ := os.ReadFile(path)
		var m struct {
			Name         string
			Capabilities struct {
				Network struct{ Hosts []any }
				Camera  any
			}
		}
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if m.Name != "todo" {
			t.Fatalf("the manifest lost its name: %s", b)
		}
		return m.Capabilities.Network.Hosts
	}
	for name, src := range map[string]string{
		"listed":   `{"name":"todo","capabilities":{"network":{"hosts":["127.0.0.1"]}}}`,
		"another":  `{"name":"todo","capabilities":{"camera":true,"network":{"hosts":["todo.example.com"]}}}`,
		"no hosts": `{"name":"todo","capabilities":{"camera":true}}`,
		"none":     `{"name":"todo"}`,
	} {
		path := filepath.Join(t.TempDir(), "nsh.json")
		write(t, path, src)
		if err := allowHost(path, "127.0.0.1"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := hosts(path)
		if n := len(got); !slices.Contains(got, any("127.0.0.1")) || (name == "another" && n != 2) || (name == "listed" && n != 1) {
			t.Errorf("%s: hosts are %v", name, got)
		}
		after, _ := os.ReadFile(path)
		if name == "another" && !strings.Contains(string(after), "camera") {
			t.Errorf("%s: the manifest lost a capability: %s", name, after)
		}
	}
}

// The whole of one device's run, headless: the template app's own tests sign
// in with the run's code and add, change and delete records over HTTP, at a
// backend that exists for the run. The app's directory is as it was after.
func TestRunHeadless(t *testing.T) {
	if _, err := exec.LookPath("nsh"); err != nil {
		t.Skip("nsh not installed")
	}
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@example.com", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	m, err := project.LoadMembers(filepath.Join(dir, project.MembersFile))
	if err != nil {
		t.Fatal(err)
	}
	m.Members = append(m.Members, project.Member{Email: "b@example.com", Role: "member"})
	if err := project.SaveMembers(filepath.Join(dir, project.MembersFile), m); err != nil {
		t.Fatal(err)
	}
	spec, err := os.ReadFile("../migrate/testdata/App.test.tsx")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "App.test.tsx"), strings.ReplaceAll(string(spec), "424242", "246810"))
	before, _ := os.ReadFile(filepath.Join(dir, "nsh.json"))

	ctx := context.Background()
	b, err := Pack(ctx, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	run := func(code string) (string, error) {
		work := filepath.Join(t.TempDir(), "work")
		if err := Unpack(b, work); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := Run{Dir: work, Device: "headless", Code: code, Stdout: &out, Stderr: &out}.Do(ctx)
		return out.String(), err
	}
	if out, err := run("246810"); err != nil || !strings.Contains(out, "3 passed, 0 failed") {
		t.Fatalf("run: %v\n%s", err, out)
	}
	// The tests are the judge: with another code at the backend they fail,
	// and the run says so.
	if out, err := run("111111"); err == nil {
		t.Fatalf("a run whose tests cannot sign in passed:\n%s", out)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "nsh.json"))
	if !bytes.Equal(before, after) {
		t.Error("the app's nsh.json was changed")
	}
	if _, err := os.Stat(filepath.Join(dir, "generated")); err == nil {
		t.Error("the app's directory got a generated/ directory")
	}
}
