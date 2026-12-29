package backend

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"nshc/internal/model"
)

const todoTS = `import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  todos: collection({
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false)
  }).owner()
})
`

func todoApp(t *testing.T) *model.App {
	a, err := model.Parse("cloud.ts", todoTS)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Vectors stored as-is (no client normalization) must be accepted by the
// database exactly when the Go rule accepts them unchanged.
var titleVectors = []string{
	"发布第一个 NSH 应用", " lead", "trail ", "\u3000全角", "全角\u3000", "\ttab", "nl\n",
	"\u00a0nbsp", "\ufeffbom", "\u0085nel\u0085", "a\u3000b", "", "   ",
	strings.Repeat("😀", 200), strings.Repeat("😀", 201), strings.Repeat("字", 200), strings.Repeat("字", 201),
}

func goAccepts(f *model.Field, s string) bool {
	n := model.CodePoints(s)
	return model.NormalizeString(f, s) == s && n >= f.Min && n <= f.Max
}

func TestTitleParitySQLite(t *testing.T) {
	ctx := context.Background()
	app := todoApp(t)
	d, err := OpenD1Local(app, filepath.Join(t.TempDir(), "d1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Apply(ctx, StateOpen); err != nil {
		t.Fatal(err)
	}
	uid := NewUUID()
	if _, err := d.db.Exec(`INSERT INTO _nshc_app_users VALUES (?, 'p@x.io', 'active', 0, 0)`, uid); err != nil {
		t.Fatal(err)
	}
	f := app.Collections[0].Field("title")
	for i, v := range titleVectors {
		_, err := d.db.Exec(`INSERT INTO todos (id, owner_id, title, done, request_id, request_hash, created_at, updated_at) VALUES (?, ?, ?, 0, ?, ?, 0, 0)`, NewUUID(), uid, v, fmt.Sprint(i), strings.Repeat("0", 64))
		if db, g := err == nil, goAccepts(f, v); db != g {
			t.Errorf("SQLite %q: db accepts=%v go accepts=%v (%v)", v, db, g, err)
		}
	}
}

func pgOrSkip(t *testing.T) string {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	u, err := EnsurePG(context.Background(), os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	return u
}

func freshPG(t *testing.T, writeState string) *PGLocal {
	ctx := context.Background()
	admin := pgOrSkip(t)
	name := fmt.Sprintf("nshc_test_%d", NowMS())
	p, err := OpenPGLocal(ctx, todoApp(t), admin, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close(); _ = DropPGDatabase(context.Background(), admin, name) })
	if err := p.Apply(ctx, writeState); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTitleParityPostgres(t *testing.T) {
	ctx := context.Background()
	p := freshPG(t, StateOpen)
	uid := NewUUID()
	if _, err := p.pool.Exec(ctx, `INSERT INTO app_private.app_users VALUES ($1, 'p@x.io', 'active', false, now())`, uid); err != nil {
		t.Fatal(err)
	}
	f := todoApp(t).Collections[0].Field("title")
	for i, v := range titleVectors {
		_, err := p.pool.Exec(ctx, `INSERT INTO public.todos (owner_id, title, request_id) VALUES ($1, $2, $3)`, uid, v, fmt.Sprint(i))
		if db, g := err == nil, goAccepts(f, v); db != g {
			t.Errorf("PostgreSQL %q: db accepts=%v go accepts=%v (%v)", v, db, g, err)
		}
	}
}

// TestRLSDirectAttacks talks to PostgreSQL as a PostgREST client would,
// skipping every API-side check. Only grants and RLS stand in the way.
func TestRLSDirectAttacks(t *testing.T) {
	ctx := context.Background()
	p := freshPG(t, StateOpen)
	if err := p.ApplyMembers(ctx, MemberDiff{Invite: []string{"a@x.io", "b@x.io", "d@x.io"}}); err != nil {
		t.Fatal(err)
	}
	A, B, D := SimIdentity("aws", "a@x.io"), SimIdentity("aws", "b@x.io"), SimIdentity("aws", "d@x.io")
	for _, id := range []*Identity{A, B, D} {
		if err := p.SignIn(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := p.Create(ctx, A, "todos", map[string]any{"title": "A secret"}, "r1")
	if err != nil {
		t.Fatal(err)
	}
	raw := func(id *Identity, sql string, args ...any) (int64, error) {
		var n int64
		err := p.AsUser(ctx, id, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, sql, args...)
			n = tag.RowsAffected()
			return err
		})
		return n, err
	}
	expectRows := func(name string, id *Identity, want int64, sql string, args ...any) {
		t.Helper()
		n, err := raw(id, sql, args...)
		if err != nil || n != want {
			t.Errorf("%s: rows=%d err=%v, want rows=%d", name, n, err, want)
		}
	}
	expectDenied := func(name string, id *Identity, sql string, args ...any) {
		t.Helper()
		if _, err := raw(id, sql, args...); err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}
	expectRows("B selects A's row", B, 0, `SELECT * FROM public.todos WHERE id = $1`, rec.ID)
	expectRows("B updates A's row", B, 0, `UPDATE public.todos SET done = true WHERE id = $1`, rec.ID)
	expectRows("B deletes A's row", B, 0, `DELETE FROM public.todos WHERE id = $1`, rec.ID)
	expectRows("B deletes everything", B, 0, `DELETE FROM public.todos`)
	expectDenied("B inserts with A as owner", B, `INSERT INTO public.todos (owner_id, title, request_id) VALUES ((SELECT owner_id FROM public.todos LIMIT 1), 'x', 'r9')`)
	expectDenied("B inserts with chosen id", B, `INSERT INTO public.todos (id, title, request_id) VALUES ($1, 'x', 'r9')`, NewUUID())
	expectDenied("A moves own row to B", A, `UPDATE public.todos SET owner_id = gen_random_uuid() WHERE id = $1`, rec.ID)
	expectDenied("A rewrites created_at", A, `UPDATE public.todos SET created_at = now() WHERE id = $1`, rec.ID)
	expectDenied("anon reads", nil, `SELECT * FROM public.todos`)
	expectDenied("anon reads mapping", nil, `SELECT * FROM app_private.identities`)
	expectDenied("A reads mapping table", A, `SELECT * FROM app_private.identities`)
	expectDenied("A edits own mapping", A, `UPDATE app_private.app_users SET status = 'active'`)
	stranger := SimIdentity("aws", "stranger@x.io")
	expectDenied("unmapped user inserts", stranger, `INSERT INTO public.todos (title, request_id) VALUES ('x', 'r1')`)
	if err := p.SignIn(ctx, stranger); err == nil {
		t.Error("stranger claimed an invite")
	}
	// Disabled member loses access at once.
	if err := p.ApplyMembers(ctx, MemberDiff{Disable: []string{"d@x.io"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Create(ctx, D, "todos", map[string]any{"title": "late"}, "r1"); err == nil {
		t.Error("disabled member could write")
	}
	// A still sees exactly one unchanged row.
	rs, err := p.List(ctx, A, "todos")
	if err != nil || len(rs) != 1 || rs[0].Fields["title"] != "A secret" || rs[0].Fields["done"] != false {
		t.Errorf("A's row changed: %+v %v", rs, err)
	}
}

// Email may consume an invite, never attach to a user who already has an
// identity elsewhere (RFC §05 member lifecycle).
func TestFirstBindNeverAttachesToExistingUser(t *testing.T) {
	ctx := context.Background()
	d, err := OpenD1Local(todoApp(t), filepath.Join(t.TempDir(), "d1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Apply(ctx, StateOpen); err != nil {
		t.Fatal(err)
	}
	uid := NewUUID()
	if _, err := d.db.Exec(`INSERT INTO _nshc_app_users VALUES (?, 'c@x.io', 'active', 0, 0)`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(`INSERT INTO _nshc_identities VALUES ('aws', 'aws-c', ?, 0)`, uid); err != nil {
		t.Fatal(err)
	}
	err = d.SignIn(ctx, SimIdentity("cf", "c@x.io"))
	if apiCodeOf(err) != "link_required" {
		t.Fatalf("got %v, want link_required", err)
	}
}

func apiCodeOf(err error) string {
	if ae, ok := err.(*APIError); ok {
		return ae.Code
	}
	return fmt.Sprint(err)
}

func openPGTest(t *testing.T) (context.Context, *PGLocal) {
	t.Helper()
	ctx := context.Background()
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	url, err := EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	name := fmt.Sprintf("nshc_test_%d", time.Now().UnixNano())
	p, err := OpenPGLocal(ctx, todoApp(t), url, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		_ = DropPGDatabase(context.Background(), url, name)
	})
	if err := p.Apply(ctx, StateOpen); err != nil {
		t.Fatal(err)
	}
	return ctx, p
}

// A write that started before the freeze must be in the snapshot: the freeze
// waits for it. Without the FOR SHARE barrier in guard_write_state the freeze
// returned at once and the write committed after the export.
func TestFreezeWaitsForInFlightWrites(t *testing.T) {
	ctx, p := openPGTest(t)
	if err := p.ApplyMembers(ctx, MemberDiff{Invite: []string{"a@x.io"}}); err != nil {
		t.Fatal(err)
	}
	a := SimIdentity("aws", "a@x.io")
	if err := p.SignIn(ctx, a); err != nil {
		t.Fatal(err)
	}
	inFlight, release := make(chan struct{}), make(chan struct{})
	wrote := make(chan error, 1)
	go func() {
		wrote <- p.AsUser(ctx, a, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO public.todos (title, request_id) VALUES ('in flight', 'r1')`)
			close(inFlight)
			<-release
			return err
		})
	}()
	<-inFlight
	frozen := make(chan error, 1)
	go func() { frozen <- p.SetState(ctx, StateFrozen, "") }()
	select {
	case err := <-frozen:
		t.Fatalf("freeze returned while a write was still open (err=%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if err := <-wrote; err != nil {
		t.Fatalf("in-flight write: %v", err)
	}
	if err := <-frozen; err != nil {
		t.Fatalf("freeze: %v", err)
	}
	if err := p.ProveGate(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := p.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Count() != 1 {
		t.Fatalf("snapshot has %d rows, want the 1 in-flight write", snap.Count())
	}
	if _, err := p.Create(ctx, a, "todos", map[string]any{"title": "late"}, "r2"); err == nil {
		t.Fatal("write accepted after freeze")
	}
	after, _ := p.Export(ctx)
	if after.Count() != snap.Count() {
		t.Fatalf("source changed after the frozen snapshot: %d -> %d", snap.Count(), after.Count())
	}
}

// A retried create answers with the row as it is now, even after the row was
// updated; only different content under the same request_id is a conflict.
func testRetry(t *testing.T, ctx context.Context, api API, b Backend, a *Identity) {
	t.Helper()
	in := map[string]any{"title": "  重试 😀 "}
	r, err := api.Create(ctx, a, "todos", in, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Update(ctx, a, "todos", r.ID, map[string]any{"done": true, "title": "改过了"}); err != nil {
		t.Fatal(err)
	}
	again, err := api.Create(ctx, a, "todos", in, "r1")
	if err != nil {
		t.Fatalf("retry after update: %v", err)
	}
	if again.ID != r.ID || again.Fields["done"] != true || again.Fields["title"] != "改过了" {
		t.Errorf("retry returned %+v, want the current row %s", again, r.ID)
	}
	_, err = api.Create(ctx, a, "todos", map[string]any{"title": "other"}, "r1")
	if ae, ok := err.(*APIError); !ok || ae.Code != "request_conflict" {
		t.Errorf("different content under the same request_id: %v, want request_conflict", err)
	}
	snap, err := b.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := todoApp(t).Collection("todos")
	want := model.RequestHash(c, map[string]any{"title": "重试 😀", "done": false})
	if got := snap.Data["todos"][0].RequestHash; got != want {
		t.Errorf("stored request_hash %s, want %s (Go canonical form)", got, want)
	}
}

func TestRetryAfterUpdateSQLite(t *testing.T) {
	ctx := context.Background()
	d, err := OpenD1Local(todoApp(t), filepath.Join(t.TempDir(), "d1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Apply(ctx, StateOpen); err != nil {
		t.Fatal(err)
	}
	if err := d.ApplyMembers(ctx, MemberDiff{Invite: []string{"a@x.io"}}); err != nil {
		t.Fatal(err)
	}
	a := SimIdentity("cf", "a@x.io")
	if err := d.SignIn(ctx, a); err != nil {
		t.Fatal(err)
	}
	testRetry(t, ctx, d, d, a)
}

// On PostgreSQL the hash is computed by the database trigger, so this also
// checks that its canonical text matches Go's.
func TestRetryAfterUpdatePostgres(t *testing.T) {
	ctx, p := openPGTest(t)
	if err := p.ApplyMembers(ctx, MemberDiff{Invite: []string{"a@x.io"}}); err != nil {
		t.Fatal(err)
	}
	a := SimIdentity("aws", "a@x.io")
	if err := p.SignIn(ctx, a); err != nil {
		t.Fatal(err)
	}
	testRetry(t, ctx, p, p, a)
	err := p.AsUser(ctx, a, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO public.todos (title, request_id, request_hash) VALUES ('x', 'r9', repeat('0', 64))`)
		return err
	})
	if err == nil {
		t.Error("a client could set request_hash")
	}
}

func TestUpdateEmptyPatchAndDiffMembers(t *testing.T) {
	ctx := context.Background()
	d, err := OpenD1Local(todoApp(t), filepath.Join(t.TempDir(), "d1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Apply(ctx, StateOpen); err != nil {
		t.Fatal(err)
	}
	if err := d.ApplyMembers(ctx, MemberDiff{Invite: []string{"a@x.io"}}); err != nil {
		t.Fatal(err)
	}
	a := SimIdentity("cf", "a@x.io")
	if err := d.SignIn(ctx, a); err != nil {
		t.Fatal(err)
	}
	r, err := d.Create(ctx, a, "todos", map[string]any{"title": "hello"}, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Update(ctx, a, "todos", r.ID, map[string]any{}); apiCodeOf(err) != "invalid" {
		t.Fatalf("empty update got %v, want invalid", err)
	}
	diff, err := d.PlanMembers(ctx, []string{"", "  ", "A@X.IO", "b@x.io"})
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Invite) != 1 || diff.Invite[0] != "b@x.io" {
		t.Fatalf("unexpected diff: %+v", diff)
	}
}

// The sign-in state on PostgreSQL, through the role the entry connects as, on
// a database an earlier nshc deployed: it had app_private.otp and none of the
// tables for flows, limits and mail.
func TestPostgresSignInState(t *testing.T) {
	ctx, p := openPGTest(t)
	if _, err := p.pool.Exec(ctx, `DROP TABLE app_private.flows, app_private.limits, app_private.mail;
CREATE TABLE app_private.otp (email text PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if m, err := p.Mail(ctx); err != nil || m != (MailState{}) {
		t.Fatalf("mail of an older database: %+v (%v)", m, err)
	}
	if err := p.Apply(ctx, StateOpen); err != nil {
		t.Fatal(err)
	}
	role, err := p.SetEntryRole(ctx, "entry-pass")
	if err != nil {
		t.Fatal(err)
	}
	cfg := p.pool.Config().Copy()
	cfg.ConnConfig.User, cfg.ConnConfig.Password = role, "entry-pass"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	admin := cfg.Copy()
	admin.ConnConfig = p.pool.Config().ConnConfig
	t.Cleanup(func() {
		if c, err := pgx.ConnectConfig(context.Background(), admin.ConnConfig); err == nil {
			_, _ = c.Exec(context.Background(), `DROP OWNED BY `+pgx.Identifier{role}.Sanitize()+`; DROP ROLE `+pgx.Identifier{role}.Sanitize())
			c.Close(context.Background())
		}
	})
	defer pool.Close()
	entry := *p
	entry.pool = pool
	signInState(t, ctx, &entry, 1_800_000_000_000)
}
