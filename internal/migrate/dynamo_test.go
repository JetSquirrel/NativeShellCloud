package migrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/project"
)

// TestRoundTripDynamo is the round trip of TestRoundTrip with DynamoDB as the AWS
// end: CF → DynamoDB → CF with T1–T4, and a rolled-back attempt first.
func TestRoundTripDynamo(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" || os.Getenv("NSHC_SKIP_DDB") != "" {
		t.Skip("NSHC_SKIP_PG or NSHC_SKIP_DDB set")
	}
	ctx := context.Background()
	if _, err := backend.EnsureDynamoLocal(ctx, os.Getenv("NSHC_DDB_ENDPOINT"), func(s string) { t.Log(s) }); err != nil {
		t.Skipf("no DynamoDB stand-in: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "ddbrt")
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
		for i := range e.S.Targets {
			if tg := &e.S.Targets[i]; tg.Kind == backend.DynamoKind && tg.Status != "destroyed" {
				if b, err := e.Open(context.Background(), tg); err == nil {
					_ = b.(*backend.Dynamo).Drop(context.Background())
				}
			}
		}
	})
	api := func() (backend.API, func()) {
		e := newEnv(t, dir)
		b, err := e.Open(ctx, e.S.ActiveTarget())
		if err != nil {
			t.Fatal(err)
		}
		return b.API(), func() { b.Close() }
	}

	if err := newEnv(t, dir).Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	A, B := backend.SimIdentity("cf", "a@x.io"), backend.SimIdentity("cf", "b@x.io")
	cf, done := api()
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

	// A dropped record fails Verify; the source is writable again.
	if err := newEnv(t, dir).Migrate(ctx, Options{To: backend.DynamoKind, SimulateDrop: true}); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("want ErrRolledBack, got %v", err)
	}
	cf, done = api()
	if _, err := cf.Update(ctx, A, "todos", T2.ID, map[string]any{"done": false}); err != nil {
		t.Fatalf("source not writable after rollback: %v", err)
	}
	done()

	if err := newEnv(t, dir).Migrate(ctx, Options{To: backend.DynamoKind, KeepSessions: true}); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, dir)
	if e.S.Active != "aws-02" || e.S.Target("aws-01").Status != "isolated" {
		t.Fatalf("active = %s, aws-01 is %s", e.S.Active, e.S.Target("aws-01").Status)
	}
	ddb, done := api()
	Ad, Bd := backend.SimIdentity("aws", "a@x.io"), backend.SimIdentity("aws", "b@x.io")
	// A retried request from before the move finds its record on the new end.
	if again, err := ddb.Create(ctx, Ad, "todos", map[string]any{"title": "发布第一个 NSH 应用"}, "t1"); err != nil || again.ID != T1.ID {
		t.Errorf("retry of t1 after the move: %+v (%v)", again, err)
	}
	if _, err := ddb.Update(ctx, Ad, "todos", T1.ID, map[string]any{"done": true}); err != nil {
		t.Fatal(err)
	}
	if err := ddb.Delete(ctx, Ad, "todos", T2.ID); err != nil {
		t.Fatal(err)
	}
	T4, err := ddb.Create(ctx, Ad, "todos", map[string]any{"title": "检查迁回后的数据"}, "t4")
	if err != nil {
		t.Fatal(err)
	}
	if lb, err := ddb.List(ctx, Bd, "todos"); err != nil || len(lb) != 1 || lb[0].ID != T3.ID {
		t.Errorf("B on DynamoDB: %+v (%v)", lb, err)
	}
	if err := ddb.Delete(ctx, Bd, "todos", T1.ID); err == nil {
		t.Error("B deleted A's record on DynamoDB")
	}
	done()

	if err := newEnv(t, dir).Migrate(ctx, Options{To: "cf"}); err != nil {
		t.Fatal(err)
	}
	e = newEnv(t, dir)
	if e.S.Active != "cf-02" {
		t.Fatalf("active = %s, want cf-02", e.S.Active)
	}
	cf2, done := api()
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
	old, err := e.Open(ctx, e.S.Target("aws-02"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	_, err = old.API().Create(ctx, Ad, "todos", map[string]any{"title": "late"}, "late")
	var ae *backend.APIError
	if !errors.As(err, &ae) || ae.Code != "moved" || ae.Location == "" {
		t.Errorf("old end: %v", err)
	}

	// The old end is deleted with its table.
	if err := newEnv(t, dir).Destroy(ctx, "aws-02", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := old.State(ctx); err == nil {
		t.Error("the table of a destroyed target still answers")
	}
}

// TestMoveBeforeAnyoneSignedIn moves an app nobody has used yet: no
// identities and no records, which one end reads as null and the other as [].
func TestMoveBeforeAnyoneSignedIn(t *testing.T) {
	if os.Getenv("NSHC_SKIP_DDB") != "" {
		t.Skip("NSHC_SKIP_DDB set")
	}
	ctx := context.Background()
	if _, err := backend.EnsureDynamoLocal(ctx, os.Getenv("NSHC_DDB_ENDPOINT"), func(s string) { t.Log(s) }); err != nil {
		t.Skipf("no DynamoDB stand-in: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "unused")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e := newEnv(t, dir)
		for i := range e.S.Targets {
			if tg := &e.S.Targets[i]; tg.Kind == backend.DynamoKind {
				if b, err := e.Open(context.Background(), tg); err == nil {
					_ = b.(*backend.Dynamo).Drop(context.Background())
				}
			}
		}
	})
	if err := newEnv(t, dir).Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{backend.DynamoKind, "cf"} {
		if err := newEnv(t, dir).Migrate(ctx, Options{To: to}); err != nil {
			t.Fatalf("to %s: %v", to, err)
		}
	}
}

// TestPostgresToDynamo moves an app from PostgreSQL to DynamoDB: the way off
// a server that bills by the hour. Both ends are behind the same entry
// function, so members keep the identities they have.
func TestPostgresToDynamo(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" || os.Getenv("NSHC_SKIP_DDB") != "" {
		t.Skip("NSHC_SKIP_PG or NSHC_SKIP_DDB set")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	if _, err := backend.EnsureDynamoLocal(ctx, os.Getenv("NSHC_DDB_ENDPOINT"), func(s string) { t.Log(s) }); err != nil {
		t.Skipf("no DynamoDB stand-in: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "pg2ddb")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e := newEnv(t, dir)
		for i := range e.S.Targets {
			tg := &e.S.Targets[i]
			switch tg.Kind {
			case "aws":
				_ = backend.DropPGDatabase(context.Background(), admin, tg.Locator)
			case backend.DynamoKind:
				if b, err := e.Open(context.Background(), tg); err == nil {
					_ = b.(*backend.Dynamo).Drop(context.Background())
				}
			}
		}
	})
	if err := newEnv(t, dir).Deploy(ctx, "aws"); err != nil {
		t.Fatal(err)
	}
	A := backend.SimIdentity("aws", "a@x.io")
	open := func() backend.Backend {
		e := newEnv(t, dir)
		b, err := e.Open(ctx, e.S.ActiveTarget())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { b.Close() })
		return b
	}
	pg := open()
	if err := pg.API().SignIn(ctx, A); err != nil {
		t.Fatal(err)
	}
	r, err := pg.API().Create(ctx, A, "todos", map[string]any{"title": "  搬到 DynamoDB  "}, "r1")
	if err != nil {
		t.Fatal(err)
	}
	want, err := pg.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := newEnv(t, dir).Migrate(ctx, Options{To: backend.DynamoKind}); err != nil {
		t.Fatal(err)
	}
	ddb := open()
	if _, ok := ddb.(*backend.Dynamo); !ok {
		t.Fatalf("the write end is %T", ddb)
	}
	got, err := ddb.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The hash PostgreSQL's trigger computed came along as it was.
	if d := Compare(want, got); len(d) != 0 {
		t.Errorf("DynamoDB differs from PostgreSQL: %v", d)
	}
	// The identity is the one the member had: no new one was made.
	if len(got.Identities) != 1 || got.Identities[0].Provider != "aws" {
		t.Errorf("identities on DynamoDB: %+v", got.Identities)
	}
	again, err := ddb.API().Create(ctx, A, "todos", map[string]any{"title": "搬到 DynamoDB"}, "r1")
	if err != nil || again.ID != r.ID {
		t.Errorf("a retry across the move: %+v (%v)", again, err)
	}
	if _, err := pg.API().Update(ctx, A, "todos", r.ID, map[string]any{"done": true}); apiCode(err) != "moved" {
		t.Errorf("the PostgreSQL end after the move: %v", err)
	}
}
