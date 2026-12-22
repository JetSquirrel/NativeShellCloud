package migrate

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/project"
)

// setup deploys a CF app with members a (signed in, one todo) and b (invited).
func setup(t *testing.T) (context.Context, string) {
	t.Helper()
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "rec"+t.Name())
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	m, _ := project.LoadMembers(filepath.Join(dir, project.MembersFile))
	m.Members = append(m.Members, project.Member{Email: "b@x.io", Role: "member"})
	if err := project.SaveMembers(filepath.Join(dir, project.MembersFile), m); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, tg := range newEnv(t, dir).S.Targets {
			if tg.Kind == "aws" {
				_ = backend.DropPGDatabase(context.Background(), admin, tg.Locator)
			}
		}
	})
	e := newEnv(t, dir)
	if err := e.Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	withAPI(t, ctx, dir, "cf-01", func(api backend.API) {
		a := backend.SimIdentity("cf", "a@x.io")
		if err := api.SignIn(ctx, a); err != nil {
			t.Fatal(err)
		}
		if _, err := api.Create(ctx, a, "todos", map[string]any{"title": "one"}, "t1"); err != nil {
			t.Fatal(err)
		}
	})
	return ctx, dir
}

func withAPI(t *testing.T, ctx context.Context, dir, target string, fn func(backend.API)) {
	t.Helper()
	e := newEnv(t, dir)
	b, err := e.Open(ctx, e.S.Target(target))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	fn(b.API())
}

func writeState(t *testing.T, ctx context.Context, dir, target string) string {
	t.Helper()
	e := newEnv(t, dir)
	b, err := e.Open(ctx, e.S.Target(target))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	s, _, err := b.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The process dies after both databases switched but before state.json was
// saved. --abort must not reopen the old end: the new end may hold writes.
func TestAbortAfterSwitchDoesNotReopenSource(t *testing.T) {
	ctx, dir := setup(t)
	if err := newEnv(t, dir).Migrate(ctx, Options{To: "aws"}); err != nil {
		t.Fatal(err)
	}
	// Rewind the local file to what it held just before the switch was saved.
	e := newEnv(t, dir)
	e.S.Active = "cf-01"
	e.S.Target("cf-01").Status = "active"
	e.S.Target("aws-01").Status = "preparing"
	mig := &e.S.Migrations[len(e.S.Migrations)-1]
	mig.Phase, mig.Finished = "switching", 0
	if err := e.S.Save(dir); err != nil {
		t.Fatal(err)
	}
	aws := backend.SimIdentity("aws", "a@x.io")
	withAPI(t, ctx, dir, "aws-01", func(api backend.API) {
		if _, err := api.Create(ctx, aws, "todos", map[string]any{"title": "written on the new end"}, "t2"); err != nil {
			t.Fatal(err)
		}
	})

	if err := newEnv(t, dir).Abort(ctx); err != nil {
		t.Fatalf("abort: %v", err)
	}
	if s := writeState(t, ctx, dir, "cf-01"); s != backend.StateMoved {
		t.Errorf("old end is %s after abort, want moved", s)
	}
	if s := writeState(t, ctx, dir, "aws-01"); s != backend.StateOpen {
		t.Errorf("new end is %s after abort, want open", s)
	}
	e = newEnv(t, dir)
	if e.S.Active != "aws-01" || e.S.OpenMigration() != nil || e.S.Target("cf-01").Status != "retained" {
		t.Errorf("state not repaired: active=%s open=%v", e.S.Active, e.S.OpenMigration())
	}
	withAPI(t, ctx, dir, "aws-01", func(api backend.API) {
		rs, err := api.List(ctx, aws, "todos")
		if err != nil || len(rs) != 2 {
			t.Errorf("new end has %d rows (err=%v), want 2", len(rs), err)
		}
	})
}

// Source moved, target never opened: both ends are closed, so going back is safe.
func TestAbortWhenTargetNeverOpened(t *testing.T) {
	ctx, dir := setup(t)
	if err := newEnv(t, dir).Migrate(ctx, Options{To: "aws"}); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, dir)
	tb, err := e.Open(ctx, e.S.Target("aws-01"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tb.SetState(ctx, backend.StateImport, ""); err != nil {
		t.Fatal(err)
	}
	tb.Close()
	e.S.Active = "cf-01"
	e.S.Target("cf-01").Status = "active"
	mig := &e.S.Migrations[len(e.S.Migrations)-1]
	mig.Phase, mig.Finished = "switching", 0
	if err := e.S.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := newEnv(t, dir).Abort(ctx); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("abort: %v, want ErrRolledBack", err)
	}
	if s := writeState(t, ctx, dir, "cf-01"); s != backend.StateOpen {
		t.Errorf("old end is %s, want open", s)
	}
	if s := writeState(t, ctx, dir, "aws-01"); s != backend.StateFrozen {
		t.Errorf("target is %s, want frozen", s)
	}
}

// signInOnRead performs a first sign-in while the operator is being asked to
// confirm, then answers "y".
type signInOnRead struct {
	fn   func()
	done bool
}

func (r *signInOnRead) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		r.fn()
	}
	return copy(p, "y\n"), nil
}

// b is only invited when the plan is made, and signs in for the first time
// before the freeze. Identities are taken from the frozen snapshot, so b
// moves with everyone else and can use the new write end.
func TestMemberActivatedAfterPlanMovesToo(t *testing.T) {
	ctx, dir := setup(t)
	e := newEnv(t, dir)
	e.Yes = false
	e.In = bufio.NewReader(&signInOnRead{fn: func() {
		withAPI(t, ctx, dir, "cf-01", func(api backend.API) {
			if err := api.SignIn(ctx, backend.SimIdentity("cf", "b@x.io")); err != nil {
				t.Errorf("b sign-in: %v", err)
			}
		})
	}})
	if err := e.Migrate(ctx, Options{To: "aws"}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if a := newEnv(t, dir).S.Active; a != "aws-01" {
		t.Fatalf("active = %s, want aws-01", a)
	}
	withAPI(t, ctx, dir, "aws-01", func(api backend.API) {
		b := backend.SimIdentity("aws", "b@x.io")
		if err := api.SignIn(ctx, b); err != nil {
			t.Fatalf("b on the new write end: %v", err)
		}
		if _, err := api.Create(ctx, b, "todos", map[string]any{"title": "b writes"}, "b-1"); err != nil {
			t.Fatalf("b writes on the new write end: %v", err)
		}
	})
}
