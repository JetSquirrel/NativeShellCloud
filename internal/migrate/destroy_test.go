package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"nshc/internal/backend"
	"nshc/internal/project"
)

// After a round trip two targets are left behind. Destroy removes them and
// what they hold, never the write end, and never frees a name.
func TestDestroy(t *testing.T) {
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
	dir := filepath.Join(t.TempDir(), "gone")
	must(project.Init(dir, "a@x.io", "todo.example.com"))
	t.Cleanup(func() {
		for _, tg := range newEnv(t, dir).S.Targets {
			if tg.Kind == "aws" {
				_ = backend.DropPGDatabase(context.Background(), admin, tg.Locator)
			}
		}
	})
	must(newEnv(t, dir).Deploy(ctx, "cf"))
	must(newEnv(t, dir).Migrate(ctx, Options{To: "aws"}))
	pgDB := newEnv(t, dir).S.Target("aws-01").Locator
	dbExists := func() bool {
		c, err := pgx.Connect(ctx, admin)
		must(err)
		defer c.Close(ctx)
		var ok bool
		must(c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, pgDB).Scan(&ok))
		return ok
	}

	// The write end is never destroyed.
	if err := newEnv(t, dir).Destroy(ctx, "aws-01", false); err == nil || !strings.Contains(err.Error(), "write end") {
		t.Fatalf("destroy of the write end: %v", err)
	}
	if err := newEnv(t, dir).Destroy(ctx, "nope-01", false); err == nil {
		t.Fatal("destroy of an unknown target succeeded")
	}
	// Declined: nothing happens.
	e := newEnv(t, dir)
	e.Yes = false
	sqlite := filepath.Join(dir, e.S.Target("cf-01").Locator)
	if err := e.Destroy(ctx, "cf-01", false); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("declined destroy: %v", err)
	}
	if _, err := os.Stat(sqlite); err != nil {
		t.Fatalf("declined destroy removed the database: %v", err)
	}

	must(newEnv(t, dir).Destroy(ctx, "cf-01", false))
	if _, err := os.Stat(sqlite); !os.IsNotExist(err) {
		t.Fatalf("database file still there: %v", err)
	}
	e = newEnv(t, dir)
	if st := e.S.Target("cf-01").Status; st != "destroyed" {
		t.Fatalf("cf-01 is %s", st)
	}
	if _, err := e.Open(ctx, e.S.Target("cf-01")); err == nil {
		t.Fatal("a destroyed target was opened")
	}
	if _, err := os.Stat(sqlite); !os.IsNotExist(err) {
		t.Fatal("opening a destroyed target brought its file back")
	}
	if err := newEnv(t, dir).Destroy(ctx, "cf-01", false); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("second destroy: %v", err)
	}

	// The way back gets a new name; then the PostgreSQL end can go.
	must(newEnv(t, dir).Migrate(ctx, Options{To: "cf"}))
	if a := newEnv(t, dir).S.Active; a != "cf-02" {
		t.Fatalf("active = %s, want cf-02 (cf-01 must not be reused)", a)
	}
	if !dbExists() {
		t.Fatal("aws-01 lost its database before it was destroyed")
	}
	must(newEnv(t, dir).Destroy(ctx, "aws-01", false))
	if dbExists() {
		t.Fatal("database of aws-01 still exists")
	}
	// The write end is untouched by all of it.
	e = newEnv(t, dir)
	b, err := e.Open(ctx, e.S.ActiveTarget())
	must(err)
	defer b.Close()
	if st, _, err := b.State(ctx); err != nil || st != backend.StateOpen {
		t.Fatalf("write end is %s (%v)", st, err)
	}
	b.Close()

	// Taking the app down: the write end goes only when asked for by name
	// with writeEnd, and a later deploy starts a new target.
	if err := newEnv(t, dir).Destroy(ctx, "cf-02", false); err == nil || !strings.Contains(err.Error(), "--write-end") {
		t.Fatalf("destroying the write end without the flag: %v", err)
	}
	must(newEnv(t, dir).Destroy(ctx, "cf-02", true))
	e = newEnv(t, dir)
	if e.S.Active != "" || e.S.Target("cf-02").Status != "destroyed" {
		t.Fatalf("after taking the app down: active %q, cf-02 %s", e.S.Active, e.S.Target("cf-02").Status)
	}
	must(newEnv(t, dir).Deploy(ctx, "cf"))
	if a := newEnv(t, dir).S.Active; a != "cf-03" {
		t.Fatalf("a deploy after the app was taken down made %q, want cf-03", a)
	}
}
