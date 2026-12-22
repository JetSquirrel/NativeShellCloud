package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/project"
)

// The model of a deployed app grows: a field with a default, a collection.
// Rows written before keep their values and their request hashes, on both
// kinds of database, and a change that is not an addition changes nothing.
func TestModelGrows(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(t.TempDir(), "grow")
	must(project.Init(dir, "a@x.io", "todo.example.com"))
	t.Cleanup(func() {
		for _, tg := range newEnv(t, dir).S.Targets {
			if tg.Kind == "aws" {
				_ = backend.DropPGDatabase(context.Background(), admin, tg.Locator)
			}
		}
	})
	cloud := filepath.Join(dir, "cloud.ts")
	orig, err := os.ReadFile(cloud)
	must(err)
	edit := func(old, new string) {
		t.Helper()
		b, err := os.ReadFile(cloud)
		must(err)
		if !strings.Contains(string(b), old) {
			t.Fatalf("cloud.ts has no %q", old)
		}
		must(os.WriteFile(cloud, []byte(strings.Replace(string(b), old, new, 1)), 0o644))
	}
	// as runs fn against the write end's API as member a.
	as := func(provider string, fn func(api backend.API, a *backend.Identity)) {
		t.Helper()
		e := newEnv(t, dir)
		b, err := e.Open(ctx, e.S.ActiveTarget())
		must(err)
		defer b.Close()
		a := backend.SimIdentity(provider, "a@x.io")
		must(b.API().SignIn(ctx, a))
		fn(b.API(), a)
	}

	must(newEnv(t, dir).Deploy(ctx, "cf"))
	var firstID string
	as("cf", func(api backend.API, a *backend.Identity) {
		r, err := api.Create(ctx, a, "todos", map[string]any{"title": "before"}, "r-before")
		must(err)
		firstID = r.ID
	})

	// ---- on D1: a string field that may be empty, and a new collection ----
	edit("done: field.boolean(false)", "done: field.boolean(false),\n    note: field.string().max(100)")
	edit("}).owner()", "}).owner(),\n  tags: collection({ name: field.string().min(1).max(40) }).owner()")
	must(newEnv(t, dir).Deploy(ctx, "cf"))
	as("cf", func(api backend.API, a *backend.Identity) {
		rs, err := api.List(ctx, a, "todos")
		if err != nil || len(rs) != 1 || rs[0].Fields["note"] != "" || rs[0].Fields["title"] != "before" {
			t.Fatalf("row written before the field: %v %v", rs, err)
		}
		// The request first sent before the model grew is still the same request.
		again, err := api.Create(ctx, a, "todos", map[string]any{"title": "before"}, "r-before")
		if err != nil || again.ID != firstID {
			t.Fatalf("retry across the change: %v %v", again, err)
		}
		// A build that does not know the field leaves it out; one that does sets it.
		if _, err := api.Create(ctx, a, "todos", map[string]any{"title": "old build"}, "r-old"); err != nil {
			t.Fatal(err)
		}
		r, err := api.Create(ctx, a, "todos", map[string]any{"title": "new build", "note": "hello"}, "r-new")
		if err != nil || r.Fields["note"] != "hello" {
			t.Fatalf("create with the new field: %v %v", r, err)
		}
		if _, err := api.Create(ctx, a, "tags", map[string]any{"name": "home"}, "t-1"); err != nil {
			t.Fatalf("create in the new collection: %v", err)
		}
	})

	// ---- what is not an addition is refused, and nothing changes ----
	grown, err := os.ReadFile(cloud)
	must(err)
	for name, change := range map[string][2]string{
		"a field removed":             {"note: field.string().max(100)", "extra: field.boolean(false)"},
		"a limit changed":             {"max(200)", "max(300)"},
		"a new field with no default": {"note: field.string().max(100)", "note: field.string().max(100),\n    must: field.string().min(1).max(10)"},
		"a collection removed":        {",\n  tags: collection({ name: field.string().min(1).max(40) }).owner()", ""},
	} {
		edit(change[0], change[1])
		err := newEnv(t, dir).Deploy(ctx, "cf")
		if err == nil || !strings.Contains(err.Error(), "can only grow") {
			t.Errorf("%s: %v", name, err)
		}
		must(os.WriteFile(cloud, grown, 0o644))
	}
	as("cf", func(api backend.API, a *backend.Identity) {
		if rs, err := api.List(ctx, a, "todos"); err != nil || len(rs) != 3 {
			t.Fatalf("after the refused changes: %v %v", rs, err)
		}
	})

	// ---- the grown model moves to PostgreSQL, and grows again there ----
	must(newEnv(t, dir).Migrate(ctx, Options{To: "aws"}))
	edit("note: field.string().max(100)", "note: field.string().max(100),\n    starred: field.boolean(true)")
	must(newEnv(t, dir).Deploy(ctx, "aws"))
	as("aws", func(api backend.API, a *backend.Identity) {
		rs, err := api.List(ctx, a, "todos")
		if err != nil || len(rs) != 3 {
			t.Fatalf("rows on PostgreSQL: %v %v", rs, err)
		}
		for _, r := range rs {
			if r.Fields["starred"] != true {
				t.Errorf("row %s written before the field: starred = %v", r.ID, r.Fields["starred"])
			}
		}
		again, err := api.Create(ctx, a, "todos", map[string]any{"title": "before"}, "r-before")
		if err != nil || again.ID != firstID {
			t.Fatalf("retry of a request from two models ago: %v %v", again, err)
		}
		if _, err := api.Create(ctx, a, "todos", map[string]any{"title": "before", "starred": false}, "r-before"); err == nil {
			t.Fatal("the same request_id with other content was accepted")
		}
		r, err := api.Create(ctx, a, "todos", map[string]any{"title": "pg", "note": "n", "starred": false}, "r-pg")
		if err != nil || r.Fields["starred"] != false || r.Fields["note"] != "n" {
			t.Fatalf("create with both new fields: %v %v", r, err)
		}
	})

	// And back: the target is created with the whole model at once.
	must(newEnv(t, dir).Migrate(ctx, Options{To: "cf"}))
	as("cf", func(api backend.API, a *backend.Identity) {
		if rs, err := api.List(ctx, a, "todos"); err != nil || len(rs) != 4 {
			t.Fatalf("rows after the way back: %v %v", rs, err)
		}
		if rs, err := api.List(ctx, a, "tags"); err != nil || len(rs) != 1 {
			t.Fatalf("tags after the way back: %v %v", rs, err)
		}
	})
	_ = orig
}
