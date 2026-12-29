package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/project"
)

// What is refused is refused before the backend is touched.
func TestDeployPackageFlags(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	const origin = "https://updates.example.com"
	for want, args := range map[string][]string{
		"no installed apps":        {"--preview", "pr-1", "--package", "3"},
		"a preview has":            {"--preview", "--package-origin", origin},
		"number of a build":        {"--package", "0"},
		"empty address":            {"--package-origin", ""},
		"must be an origin":        {"--package-origin", "updates.example.com"},
		"no package registry yet":  {"--package", "3"},
		"NSHC_CF_REMOTE=1":         {"--package-origin", origin},
		"invalid value \"dist/\"":  {"--package", "dist/"},
		"deploy takes no argument": {"--package-origin", origin, "dist"},
	} {
		err := cmdDeploy(context.Background(), dir, append(args, "--yes"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: want %q, got: %v", args, want, err)
		}
	}
	st, err := project.LoadState(dir)
	if err != nil || len(st.Targets) != 0 {
		t.Errorf("a refused command deployed something: %+v %v", st, err)
	}
	for _, f := range []string{"cloud.package.json", "updates.ts"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("a refused command wrote %s", f)
		}
	}
	for _, args := range [][]string{nil, {"push"}, {"list", "x"}, {"list", "--dry-run"}, {"release", "3"}} {
		if err := cmdPackage(context.Background(), dir, args); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Errorf("package %v: %v", args, err)
		}
	}
}
