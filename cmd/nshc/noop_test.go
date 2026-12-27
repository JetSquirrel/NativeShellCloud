package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/project"
)

// The member list can be started from nothing: the first add makes the
// file, and it has to be an owner.
func TestMembersAddCreatesTheFile(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	if err := cmdMembers(ctx, dir, []string{"add", "b@x.io"}); err == nil {
		t.Fatal("a list without an owner was written")
	}
	if _, err := os.Stat(filepath.Join(dir, project.MembersFile)); err == nil {
		t.Fatal("a refused add left a file")
	}
	if err := cmdMembers(ctx, dir, []string{"add", "a@x.io", "--role", "owner"}); err != nil {
		t.Fatal(err)
	}
	m, err := project.LoadMembers(filepath.Join(dir, project.MembersFile))
	if err != nil || len(m.Members) != 1 || m.Members[0].Role != "owner" {
		t.Fatalf("%+v %v", m, err)
	}
	// Any other command says how to make it.
	_, err = project.LoadMembers(filepath.Join(t.TempDir(), project.MembersFile))
	if err == nil || !strings.Contains(err.Error(), "nshc members add") {
		t.Fatalf("a missing list: %v", err)
	}
}
