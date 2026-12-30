package migrate

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/project"
)

func newEnv(t *testing.T, dir string) *Env {
	t.Helper()
	e, err := NewEnv(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	e.Out, e.In, e.Yes = io.Discard, bufio.NewReader(strings.NewReader("")), true
	return e
}

// TestRoundTrip is CF → AWS → CF with four records, plus the blocked and
// rolled-back paths. On AWS, T1 is changed, T2 deleted and T4 added; T3 is
// another member's. Needs Docker (postgres:16) unless NSHC_PG_URL is set.
func TestRoundTrip(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "rt"+strings.ReplaceAll(t.Name(), "/", "")+"x")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	m, _ := project.LoadMembers(filepath.Join(dir, project.MembersFile))
	m.Members = append(m.Members, project.Member{Email: "b@x.io", Role: "member"})
	if err := project.SaveMembers(filepath.Join(dir, project.MembersFile), m); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e := newEnv(t, dir)
		for _, tg := range e.S.Targets {
			if tg.Kind == "aws" {
				_ = backend.DropPGDatabase(context.Background(), admin, tg.Locator)
			}
		}
	})

	e := newEnv(t, dir)
	if err := e.Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	A, B := backend.SimIdentity("cf", "a@x.io"), backend.SimIdentity("cf", "b@x.io")
	api := func(e *Env) (backend.API, func()) {
		b, err := e.Open(ctx, e.S.ActiveTarget())
		if err != nil {
			t.Fatal(err)
		}
		return b.API(), func() { b.Close() }
	}
	cf, done := api(e)
	for _, id := range []*backend.Identity{A, B} {
		if err := cf.SignIn(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	T1, _ := cf.Create(ctx, A, "todos", map[string]any{"title": "发布第一个 NSH 应用"}, "t1")
	T2, _ := cf.Create(ctx, A, "todos", map[string]any{"title": "临时任务"}, "t2")
	T3, err := cf.Create(ctx, B, "todos", map[string]any{"title": "仅 B 可见的采购单"}, "t3")
	if err != nil {
		t.Fatal(err)
	}
	done()

	// Rolled back: a dropped record fails Verify; source writable again.
	if err := newEnv(t, dir).Migrate(ctx, Options{To: "aws", SimulateDrop: true}); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("want ErrRolledBack, got %v", err)
	}
	e = newEnv(t, dir)
	cf, done = api(e)
	if _, err := cf.Update(ctx, A, "todos", T2.ID, map[string]any{"done": false}); err != nil {
		t.Fatalf("source not writable after rollback: %v", err)
	}
	done()

	// Act 2.
	if err := newEnv(t, dir).Migrate(ctx, Options{To: "aws"}); err != nil {
		t.Fatal(err)
	}
	e = newEnv(t, dir)
	aws, done := api(e)
	Aa := backend.SimIdentity("aws", "a@x.io")
	if _, err := aws.Update(ctx, Aa, "todos", T1.ID, map[string]any{"done": true}); err != nil {
		t.Fatal(err)
	}
	if err := aws.Delete(ctx, Aa, "todos", T2.ID); err != nil {
		t.Fatal(err)
	}
	T4, err := aws.Create(ctx, Aa, "todos", map[string]any{"title": "检查迁回后的数据"}, "t4")
	if err != nil {
		t.Fatal(err)
	}
	done()

	// Act 3: identities for CF came along, so no --link needed.
	if err := newEnv(t, dir).Migrate(ctx, Options{To: "cf"}); err != nil {
		t.Fatal(err)
	}
	e = newEnv(t, dir)
	if e.S.Active != "cf-02" {
		t.Fatalf("active = %s, want cf-02", e.S.Active)
	}
	cf2, done := api(e)
	defer done()
	la, _ := cf2.List(ctx, A, "todos")
	lb, _ := cf2.List(ctx, B, "todos")
	got := map[string]any{}
	for _, r := range la {
		got[r.ID] = r.Fields["done"]
	}
	if len(la) != 2 || got[T1.ID] != true || got[T4.ID] != false {
		t.Errorf("A after return: %+v", la)
	}
	if _, ok := got[T2.ID]; ok {
		t.Error("T2 came back")
	}
	if len(lb) != 1 || lb[0].ID != T3.ID {
		t.Errorf("B after return: %+v", lb)
	}
	// Old AWS end refuses writes with a location.
	if st := e.S.Target("aws-01").Status; st != "isolated" {
		t.Errorf("rolled-back aws-01 status = %s, want isolated", st)
	}
	old, err := e.Open(ctx, e.S.Target("aws-02"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	_, err = old.API().Create(ctx, Aa, "todos", map[string]any{"title": "late"}, "late")
	var ae *backend.APIError
	if !errors.As(err, &ae) || ae.Code != "moved" || ae.Location == "" {
		t.Errorf("old end: %v", err)
	}
}
