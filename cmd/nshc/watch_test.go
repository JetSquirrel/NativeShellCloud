package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nshc/internal/migrate"
	"nshc/internal/project"
	"nshc/internal/watch"
)

// Watching from the cloud is never a side effect: it needs the switch, and an
// app that is watched is not taken down with the canary still billed.
func TestWatchIsGuarded(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := cmdWatch(ctx, dir, []string{"enable", "--yes"}); err == nil || !strings.Contains(err.Error(), "NSHC_AWS_REMOTE=1") {
		t.Fatalf("enable without the switch: %v", err)
	}
	if err := cmdWatch(ctx, dir, []string{"enable", "--every", "10s"}); err == nil || !strings.Contains(err.Error(), "whole minutes") {
		t.Fatalf("every 10s in the cloud: %v", err)
	}
	if err := cmdWatch(ctx, dir, []string{"enabel"}); err == nil {
		t.Fatal("a misspelt subcommand ran the checks")
	}
	if err := cmdWatch(ctx, dir, []string{"disable"}); err != nil {
		t.Fatalf("disable with nothing on: %v", err)
	}

	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	e.Yes = true
	if err := e.Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	e.S.Watch = &project.Watch{Name: "nshc-todo", Region: "ap-east-1", Monthly: 26}
	if err := e.Store.Save(e.S); err != nil {
		t.Fatal(err)
	}
	if err := e.Destroy(ctx, "cf-01", true); err == nil || !strings.Contains(err.Error(), "nshc watch disable") {
		t.Fatalf("destroy of a watched app: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, e.S.Target("cf-01").Locator)); err != nil {
		t.Fatalf("its data: %v", err)
	}
}

// Alerts to a placeholder reach nobody, and the committed members file may
// hold one: the real list is then named with --members-file.
func TestWatchMailIsReal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "owner@example.com", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(t.TempDir(), "members.json")
	if err := os.WriteFile(real, []byte(`{"version":1,"members":[{"email":"a@x.io","role":"owner"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watchMail(e, ""); err == nil || !strings.Contains(err.Error(), "--members-file") {
		t.Errorf("a placeholder: %v", err)
	}
	if e, err = migrate.NewEnv(dir, real); err != nil {
		t.Fatal(err)
	}
	if got, err := watchMail(e, ""); err != nil || got != "a@x.io" {
		t.Errorf("the real list: %q %v", got, err)
	}
	if got, err := watchMail(e, "b@x.io"); err != nil || got != "b@x.io" {
		t.Errorf("--email: %q %v", got, err)
	}
}

// A role of that name belongs to a watch in another region. Making a second
// one fails, and cleaning up after that must not delete the first one's role.
func TestWatchLeavesATakenRoleAlone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "todo")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		code    string
		deletes bool
	}{{"EntityAlreadyExists", false}, {"AccessDenied", true}} {
		e, err := migrate.NewEnv(dir, "")
		if err != nil {
			t.Fatal(err)
		}
		var changed []string
		c := watch.Cloud{Log: func(string) {}, Run: func(_ context.Context, out any, args ...string) error {
			switch call := args[0] + " " + args[1]; call {
			case "synthetics describe-runtime-versions":
				return json.Unmarshal([]byte(`{"RuntimeVersions":[{"VersionName":"syn-nodejs-5.5"}]}`), out)
			case "iam create-role":
				return errors.New("An error occurred (" + tc.code + ")")
			case "synthetics get-canary":
				return errors.New("An error occurred (ResourceNotFoundException)")
			case "sts get-caller-identity":
				return json.Unmarshal([]byte(`{"Account":"000000000000"}`), out)
			case "logs describe-log-groups":
			default:
				changed = append(changed, call)
			}
			return nil
		}}
		w := &project.Watch{Name: "nshc-todo", URL: "https://todo.example.org", Email: "a@x.io", Account: "000000000000", Region: "ap-east-1", Minutes: 5}
		if err := watchMake(context.Background(), e, c, w, false); err == nil || !strings.Contains(err.Error(), tc.code) && tc.deletes {
			t.Fatalf("%s: %v", tc.code, err)
		}
		if slices.Contains(changed, "iam delete-role") != tc.deletes || !tc.deletes && len(changed) > 0 {
			t.Errorf("%s: then it ran %v", tc.code, changed)
		}
		if s, err := e.Store.Load(); err != nil || s.Watch != nil {
			t.Errorf("%s: a record is left: %+v %v", tc.code, s.Watch, err)
		}
	}
}

// The address watched is the public one, never the placeholder of nshc init.
func TestWatchOrigin(t *testing.T) {
	e := &migrate.Env{S: &project.State{Endpoint: "https://todo.example.com", Active: "cf-01",
		Targets: []project.Target{{Name: "cf-01", Entry: "https://x.workers.dev"}}}}
	for _, tc := range []struct{ given, endpoint, want string }{
		{"", "https://todo.example.com", "https://x.workers.dev"},
		{"", "https://todo.acme.org", "https://todo.acme.org"},
		{"https://other.org/", "https://todo.acme.org", "https://other.org"},
	} {
		e.S.Endpoint = tc.endpoint
		if got, err := watchOrigin(e, tc.given); err != nil || got != tc.want {
			t.Errorf("%+v: %q %v", tc, got, err)
		}
	}
}
