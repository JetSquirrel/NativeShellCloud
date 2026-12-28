package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"nshc/internal/gen"
	"nshc/internal/model"
)

// DefaultPGURL is the local PostgreSQL 16 container nshc starts on demand.
const DefaultPGURL = "postgres://postgres:nshc@127.0.0.1:55432/postgres?sslmode=disable"

// PGLocal simulates one AWS target: Amplify's PostgreSQL with the generated
// migration, plus a PostgREST-like API that relies on RLS alone (it never
// adds an owner filter of its own).
type PGLocal struct {
	app  *model.App
	pool *pgxpool.Pool
	DSN  string
}

// EnsurePG returns a reachable admin URL. A non-empty given is a server of
// the operator's and must answer. With none, the local nshc-pg container is
// used, and started if needed.
func EnsurePG(ctx context.Context, given string, log func(string)) (string, error) {
	if given != "" {
		// A remote server over TLS takes longer to answer than the container.
		if err := pingPG(ctx, given, 20*time.Second); err != nil {
			return "", fmt.Errorf("NSHC_PG_URL is set but not reachable: %w", err)
		}
		return given, nil
	}
	u := DefaultPGURL
	if pingPG(ctx, u, 2*time.Second) == nil {
		return u, nil
	}
	log("starting local PostgreSQL 16 (docker container nshc-pg on :55432)")
	if exec.CommandContext(ctx, "docker", "start", "nshc-pg").Run() != nil {
		out, err := exec.CommandContext(ctx, "docker", "run", "-d", "--name", "nshc-pg", "-e", "POSTGRES_PASSWORD=nshc",
			"-p", "127.0.0.1:55432:5432", "postgres:16").CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("docker run postgres:16: %v: %s", err, out)
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if pingPG(ctx, u, 2*time.Second) == nil {
			return u, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return "", errors.New("local PostgreSQL did not become ready in 60s")
}

func pingPG(ctx context.Context, u string, timeout time.Duration) error {
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := pgx.Connect(c, u)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	return conn.Ping(c)
}

// OpenPGLocal connects to (creating if needed) database dbName on the admin server.
func OpenPGLocal(ctx context.Context, app *model.App, adminURL, dbName string) (*PGLocal, error) {
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return nil, err
	}
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, dbName).Scan(&exists); err != nil {
		admin.Close(ctx)
		return nil, err
	}
	if !exists {
		if _, err := admin.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{dbName}.Sanitize()); err != nil {
			admin.Close(ctx)
			return nil, err
		}
	}
	admin.Close(ctx)
	pu, err := url.Parse(adminURL)
	if err != nil {
		return nil, err
	}
	pu.Path = "/" + dbName
	pool, err := pgxpool.New(ctx, pu.String())
	if err != nil {
		return nil, err
	}
	return &PGLocal{app: app, pool: pool, DSN: pu.String()}, nil
}

// OpenPG connects to an existing target database with the given DSN and
// creates nothing. The entry function uses it with its own restricted role.
func OpenPG(ctx context.Context, app *model.App, dsn string) (*PGLocal, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &PGLocal{app: app, pool: pool, DSN: dsn}, nil
}

// EntryRoleName is the login role of the entry of the target in database db.
// Each target has its own, so giving one entry a new password, or dropping
// it, leaves the entries of other targets on the same server alone.
func EntryRoleName(db string) string {
	if name := db + "_entry"; len(name) <= 63 { // PostgreSQL identifier limit
		return name
	}
	sum := sha256.Sum256([]byte(db))
	return "nshc_entry_" + hex.EncodeToString(sum[:8])
}

// SetEntryRole creates or updates the entry function's login role of this
// database (gen.PGEntryRole) with the given password, and returns the role's
// name. Privileged side only.
func (p *PGLocal) SetEntryRole(ctx context.Context, password string) (string, error) {
	if strings.ContainsRune(password, '\x00') {
		return "", errors.New("entry role password must not contain NUL bytes")
	}
	var db string
	if err := p.pool.QueryRow(ctx, `SELECT current_database()`).Scan(&db); err != nil {
		return "", err
	}
	role := EntryRoleName(db)
	lit := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL standard_conforming_strings = on`); err != nil {
		return "", err
	}
	// The role is granted these tables, which an earlier nshc did not make.
	if _, err := tx.Exec(ctx, gen.PGSignIn); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, strings.NewReplacer(
		"__PASSWORD__", lit(password), "__DB__", pgx.Identifier{db}.Sanitize(),
		"__ROLE_NAME__", lit(role), "__ROLE__", pgx.Identifier{role}.Sanitize(),
	).Replace(gen.PGEntryRole)); err != nil {
		return "", err
	}
	return role, tx.Commit(ctx)
}

// DropPGDatabase removes a local target database (tests and cleanup).
func DropPGDatabase(ctx context.Context, adminURL, dbName string) error {
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return err
	}
	defer admin.Close(ctx)
	_, err = admin.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{dbName}.Sanitize()+` WITH (FORCE)`)
	return err
}

// DropPGRole removes an entry role (tests and cleanup). The role's database
// must be gone already, since its grants live there.
func DropPGRole(ctx context.Context, adminURL, role string) error {
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return err
	}
	defer admin.Close(ctx)
	_, err = admin.Exec(ctx, `DROP ROLE IF EXISTS `+pgx.Identifier{role}.Sanitize())
	return err
}

func (p *PGLocal) Kind() string        { return "aws" }
func (p *PGLocal) API() API            { return p }
func (p *PGLocal) Pool() *pgxpool.Pool { return p.pool }
func (p *PGLocal) Close() error        { p.pool.Close(); return nil }

func (p *PGLocal) Apply(ctx context.Context, writeState string) error {
	if _, err := p.pool.Exec(ctx, gen.PGPlatformShim); err != nil {
		return fmt.Errorf("platform shim: %w", err)
	}
	var applied bool
	if err := p.pool.QueryRow(ctx, `SELECT to_regclass('app_private.meta') IS NOT NULL`).Scan(&applied); err != nil {
		return err
	}
	if applied {
		if _, err := p.pool.Exec(ctx, gen.PGSignIn); err != nil {
			return err
		}
		// A database of this very model gets its request-hash functions again:
		// they are the one part of the schema whose text nshc has changed.
		var digest string
		if err := p.pool.QueryRow(ctx, `SELECT value FROM app_private.meta WHERE key = 'model_digest'`).Scan(&digest); err != nil {
			return err
		}
		if digest == p.app.Digest() && len(p.app.Collections) > 0 {
			_, err := p.pool.Exec(ctx, gen.PGHashFunctions(p.app))
			return err
		}
		return nil
	}
	_, err := p.pool.Exec(ctx, gen.PGMigration(p.app, writeState))
	return err
}

func (p *PGLocal) Evolve(ctx context.Context, old *model.App) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, gen.PGEvolve(old, p.app)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PGLocal) State(ctx context.Context) (string, string, error) {
	var s, m string
	err := p.pool.QueryRow(ctx, `SELECT (SELECT value FROM app_private.meta WHERE key = 'write_state'), (SELECT value FROM app_private.meta WHERE key = 'moved_to')`).Scan(&s, &m)
	return s, m, err
}

func (p *PGLocal) Mail(ctx context.Context) (MailState, error) {
	var m MailState
	at := func(kind string) string {
		return `coalesce((SELECT at FROM app_private.mail WHERE kind = '` + kind + `'), 0)`
	}
	err := p.pool.QueryRow(ctx, `SELECT `+at("ok")+`, `+at("failed")+`, `+at("failing")).Scan(&m.OK, &m.Failed, &m.Failing)
	if code(err) == "42P01" { // deployed by an nshc that kept no such record
		return MailState{}, nil
	}
	return m, err
}

// SetState changes the write gate. The UPDATE waits for in-flight writers
// (they hold a share lock on the row, see guard_write_state), so once it
// returns no earlier write can still commit. It gives up after 15 s.
func (p *PGLocal) SetState(ctx context.Context, state, movedTo string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '15s'`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, setStateSQL, state, movedTo); err != nil {
		if code(err) == "55P03" {
			return errors.New("a write transaction stayed open for 15s; the write state was not changed")
		}
		return err
	}
	return tx.Commit(ctx)
}

const setStateSQL = `UPDATE app_private.meta SET value = CASE key WHEN 'write_state' THEN $1 ELSE $2 END WHERE key IN ('write_state', 'moved_to')`

func (p *PGLocal) ProveGate(ctx context.Context) error {
	for _, c := range p.app.Collections {
		_, err := p.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM public.%q WHERE false`, c.Name))
		if code(err) != "55000" {
			return fmt.Errorf("write gate on %s did not reject a write (err=%v)", c.Name, err)
		}
	}
	return nil
}

const msExpr = `floor(extract(epoch FROM %s) * 1000)::bigint`

func ms(col string) string { return fmt.Sprintf(msExpr, col) }

func (p *PGLocal) Export(ctx context.Context) (*Snapshot, error) {
	s := &Snapshot{Data: map[string][]Record{}}
	if err := p.pool.QueryRow(ctx, `SELECT value FROM app_private.meta WHERE key = 'model_digest'`).Scan(&s.ModelDigest); err != nil {
		return nil, err
	}
	users, err := p.users(ctx)
	if err != nil {
		return nil, err
	}
	s.Users = users
	if err := p.exportIdentities(ctx, s); err != nil {
		return nil, err
	}
	for ci := range p.app.Collections {
		if err := p.exportCollection(ctx, &p.app.Collections[ci], s); err != nil {
			return nil, err
		}
	}
	s.Sort()
	return s, nil
}

func (p *PGLocal) users(ctx context.Context) ([]AppUser, error) {
	rows, err := p.pool.Query(ctx, `SELECT id::text, coalesce(email, ''), status, probe, `+ms("created_at")+` FROM app_private.app_users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppUser
	for rows.Next() {
		var u AppUser
		if err := rows.Scan(&u.ID, &u.Email, &u.Status, &u.Probe, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (p *PGLocal) exportIdentities(ctx context.Context, s *Snapshot) error {
	rows, err := p.pool.Query(ctx, `SELECT provider, subject, app_user_id::text, `+ms("created_at")+` FROM app_private.identities ORDER BY provider, subject`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var i IdentityRow
		if err := rows.Scan(&i.Provider, &i.Subject, &i.AppUserID, &i.CreatedAt); err != nil {
			return err
		}
		s.Identities = append(s.Identities, i)
	}
	return rows.Err()
}

func (p *PGLocal) exportCollection(ctx context.Context, c *model.Collection, s *Snapshot) error {
	cols := []string{"id::text", "owner_id::text", "request_id", "request_hash", ms("created_at"), ms("updated_at")}
	for _, f := range c.Fields {
		cols = append(cols, `"`+f.Name+`"`)
	}
	rows, err := p.pool.Query(ctx, fmt.Sprintf(`SELECT %s FROM public.%q ORDER BY id`, strings.Join(cols, ", "), c.Name))
	if err != nil {
		return err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scanPG(c, rows, true)
		if err != nil {
			return err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.Data[c.Name] = out
	return nil
}

func scanPG(c *model.Collection, sc pgx.Row, withOwner bool, extra ...any) (Record, error) {
	r := Record{Fields: map[string]any{}}
	vals := make([]any, len(c.Fields))
	ptrs := make([]any, len(c.Fields))
	for i, f := range c.Fields {
		if f.Type == "boolean" {
			var b bool
			ptrs[i] = &b
		} else {
			var s string
			ptrs[i] = &s
		}
	}
	var dest []any
	if withOwner {
		dest = append([]any{&r.ID, &r.OwnerID, &r.RequestID, &r.RequestHash, &r.CreatedAt, &r.UpdatedAt}, ptrs...)
	} else {
		dest = append([]any{&r.ID}, ptrs...)
		dest = append(dest, &r.RequestID, &r.CreatedAt, &r.UpdatedAt)
		dest = append(dest, extra...)
	}
	if err := sc.Scan(dest...); err != nil {
		return r, err
	}
	for i, f := range c.Fields {
		switch v := ptrs[i].(type) {
		case *bool:
			vals[i] = *v
		case *string:
			vals[i] = *v
		}
		r.Fields[f.Name] = vals[i]
	}
	return r, nil
}

const msToTS = `('epoch'::timestamptz + %s * interval '1 millisecond')`

func (p *PGLocal) Import(ctx context.Context, s *Snapshot) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_private.app_users`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errors.New("import target is not empty")
	}
	for _, u := range s.Users {
		var email any
		if u.Email != "" {
			email = u.Email
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app_private.app_users VALUES ($1, $2, $3, $4, `+fmt.Sprintf(msToTS, "$5::bigint")+`)`, u.ID, email, u.Status, u.Probe, u.CreatedAt); err != nil {
			return fmt.Errorf("user %s: %w", u.ID, err)
		}
	}
	for _, i := range s.Identities {
		if _, err := tx.Exec(ctx, `INSERT INTO app_private.identities VALUES ($1, $2, $3, `+fmt.Sprintf(msToTS, "$4::bigint")+`)`, i.Provider, i.Subject, i.AppUserID, i.CreatedAt); err != nil {
			return fmt.Errorf("identity %s/%s: %w", i.Provider, i.Subject, err)
		}
	}
	for ci := range p.app.Collections {
		c := &p.app.Collections[ci]
		cols := []string{"id", "owner_id", "request_id", "request_hash", "created_at", "updated_at"}
		ph := []string{"$1", "$2", "$3", "$4", fmt.Sprintf(msToTS, "$5::bigint"), fmt.Sprintf(msToTS, "$6::bigint")}
		for i, f := range c.Fields {
			cols = append(cols, `"`+f.Name+`"`)
			ph = append(ph, fmt.Sprintf("$%d", i+7))
		}
		stmt := fmt.Sprintf(`INSERT INTO public.%q (%s) VALUES (%s)`, c.Name, strings.Join(cols, ", "), strings.Join(ph, ", "))
		for _, r := range s.Data[c.Name] {
			args := []any{r.ID, r.OwnerID, r.RequestID, r.RequestHash, r.CreatedAt, r.UpdatedAt}
			for _, f := range c.Fields {
				args = append(args, r.Fields[f.Name])
			}
			if _, err := tx.Exec(ctx, stmt, args...); err != nil {
				return fmt.Errorf("%s %s: %w", c.Name, r.ID, err)
			}
		}
	}
	return tx.Commit(ctx)
}

func (p *PGLocal) Sessions(ctx context.Context, now int64) ([]Session, error) {
	rows, err := p.pool.Query(ctx, `SELECT token_hash, email, expires_at, created_at FROM app_private.sessions WHERE expires_at > $1 ORDER BY token_hash`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.TokenHash, &s.Email, &s.ExpiresAt, &s.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (p *PGLocal) AddSessions(ctx context.Context, ss []Session) error {
	if len(ss) == 0 {
		return nil
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, s := range ss {
		if _, err := tx.Exec(ctx, `INSERT INTO app_private.sessions (token_hash, email, expires_at, created_at) VALUES ($1, $2, $3, $4) ON CONFLICT (token_hash) DO NOTHING`, s.TokenHash, s.Email, s.ExpiresAt, s.CreatedAt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (p *PGLocal) PlanMembers(ctx context.Context, emails []string) (MemberDiff, error) {
	us, err := p.users(ctx)
	if err != nil {
		return MemberDiff{}, err
	}
	return diffMembers(emails, us), nil
}

func (p *PGLocal) ApplyMembers(ctx context.Context, m MemberDiff) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, e := range m.Invite {
		if _, err := tx.Exec(ctx, `INSERT INTO app_private.app_users VALUES ($1, $2, 'invited', false, date_trunc('milliseconds', clock_timestamp()))`, NewUUID(), e); err != nil {
			return err
		}
	}
	for _, e := range m.Reactivate {
		if _, err := tx.Exec(ctx, `UPDATE app_private.app_users u SET status = CASE WHEN EXISTS (SELECT 1 FROM app_private.identities i WHERE i.app_user_id = u.id) THEN 'active' ELSE 'invited' END WHERE email = $1`, e); err != nil {
			return err
		}
	}
	for _, e := range m.Disable {
		if _, err := tx.Exec(ctx, `UPDATE app_private.app_users SET status = 'disabled' WHERE email = $1`, e); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (p *PGLocal) AddProbe(ctx context.Context, id *Identity) error {
	uid := NewUUID()
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO app_private.app_users VALUES ($1, NULL, 'active', true, now())`, uid); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO app_private.identities VALUES ('aws', $1, $2, now())`, id.Subject, uid); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PGLocal) RemoveProbes(ctx context.Context) (int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	total := 0
	for _, c := range p.app.Collections {
		tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM public.%q WHERE owner_id IN (SELECT id FROM app_private.app_users WHERE probe)`, c.Name))
		if err != nil {
			return 0, err
		}
		total += int(tag.RowsAffected())
	}
	if _, err := tx.Exec(ctx, `DELETE FROM app_private.app_users WHERE probe`); err != nil {
		return 0, err
	}
	return total, tx.Commit(ctx)
}

// ---- API: PostgREST-like. Role + JWT claims per request; RLS decides. ----

func code(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// AsUser runs fn in a transaction with the request role and claims set the
// way PostgREST does. id == nil means anonymous.
func (p *PGLocal) AsUser(ctx context.Context, id *Identity, fn func(pgx.Tx) error) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	role, claims := "anon", "{}"
	if id != nil {
		if id.Provider != "aws" {
			return apiErr(401, "unauthenticated", "identity from another provider")
		}
		role = "authenticated"
		b, _ := json.Marshal(map[string]any{"sub": id.Subject, "email": id.Email, "email_verified": id.EmailVerified, "role": role})
		claims = string(b)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('request.jwt.claims', $1, true)`, claims); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+role); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PGLocal) mapErr(ctx context.Context, id *Identity, err error) error {
	var ae *APIError
	if err == nil || errors.As(err, &ae) {
		return err
	}
	switch code(err) {
	case "42501":
		if id == nil {
			return apiErr(401, "unauthenticated", "")
		}
		msg := err.Error()
		if strings.Contains(msg, "link_required") {
			return apiErr(403, "link_required", "no invite for this email, or the member already has an identity; use the link flow")
		}
		if strings.Contains(msg, "not_member") {
			return apiErr(403, "not_member", "")
		}
		return apiErr(403, "forbidden", "")
	case "55000":
		s, m := p.entryStatus(ctx)
		if s == StateMoved {
			return &APIError{Status: 409, Code: "moved", Location: m}
		}
		return apiErr(409, "frozen", "")
	case "23514":
		return apiErr(400, "invalid", "rejected by database constraint")
	case "22P02":
		return apiErr(404, "not_found_or_forbidden", "")
	}
	return err
}

func (p *PGLocal) cols(c *model.Collection) string {
	cols := []string{"id::text"}
	for _, f := range c.Fields {
		cols = append(cols, `"`+f.Name+`"`)
	}
	cols = append(cols, "request_id", ms("created_at"), ms("updated_at"))
	return strings.Join(cols, ", ")
}

// entryStatus reads write_state and moved_to via app_private.entry_status(),
// which is granted to anon so it works for both the privileged role and the
// restricted entry role.
func (p *PGLocal) entryStatus(ctx context.Context) (string, string) {
	var st map[string]string
	if err := p.AsUser(ctx, nil, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT app_private.entry_status()`).Scan(&st)
	}); err == nil {
		return st["write_state"], st["moved_to"]
	}
	s, m, _ := p.State(ctx)
	return s, m
}

// preWrite is the host's courtesy check so callers get 409 frozen/moved
// rather than a bare RLS denial. RLS and the gate trigger still enforce.
func (p *PGLocal) preWrite(ctx context.Context, tx pgx.Tx) error {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT app_private.write_allowed()`).Scan(&ok); err != nil {
		return err
	}
	if ok {
		return nil
	}
	var st map[string]string
	if err := tx.QueryRow(ctx, `SELECT app_private.entry_status()`).Scan(&st); err != nil {
		return err
	}
	if st["write_state"] == StateMoved {
		return &APIError{Status: 409, Code: "moved", Location: st["moved_to"]}
	}
	if st["write_state"] == StateOpen {
		return apiErr(403, "not_member", "")
	}
	return apiErr(409, "frozen", "")
}

func (p *PGLocal) memberCheck(ctx context.Context, tx pgx.Tx) error {
	var uid *string
	if err := tx.QueryRow(ctx, `SELECT app_private.current_app_user()::text`).Scan(&uid); err != nil {
		return err
	}
	if uid == nil {
		return apiErr(403, "not_member", "")
	}
	return nil
}

func (p *PGLocal) SignIn(ctx context.Context, id *Identity) error {
	if id == nil {
		return apiErr(401, "unauthenticated", "")
	}
	return p.mapErr(ctx, id, p.AsUser(ctx, id, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT app_private.claim_invite()`)
		return err
	}))
}

func (p *PGLocal) coll(name string) (*model.Collection, error) {
	c := p.app.Collection(name)
	if c == nil {
		return nil, apiErr(404, "not_found", "unknown collection")
	}
	return c, nil
}

func (p *PGLocal) List(ctx context.Context, id *Identity, coll string) ([]Record, error) {
	return p.ListAfter(ctx, id, coll, Cursor{})
}

func (p *PGLocal) ListAfter(ctx context.Context, id *Identity, coll string, after Cursor) ([]Record, error) {
	c, err := p.coll(coll)
	if err != nil {
		return nil, err
	}
	var out []Record
	err = p.AsUser(ctx, id, func(tx pgx.Tx) error {
		if id != nil {
			if err := p.memberCheck(ctx, tx); err != nil {
				return err
			}
		}
		// No owner filter here on purpose: RLS is the only thing scoping rows.
		where, args := "", []any{}
		if after != (Cursor{}) {
			where, args = "WHERE (created_at, id) > ($1, $2::uuid)", []any{time.UnixMilli(after.CreatedAt), after.ID}
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT %s FROM public.%q %s ORDER BY created_at, id LIMIT %d`, p.cols(c), c.Name, where, PageSize), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanPG(c, rows, false)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, p.mapErr(ctx, id, err)
}

func (p *PGLocal) Get(ctx context.Context, id *Identity, coll, recID string) (Record, error) {
	c, err := p.coll(coll)
	if err != nil {
		return Record{}, err
	}
	var r Record
	err = p.AsUser(ctx, id, func(tx pgx.Tx) error {
		if id != nil {
			if err := p.memberCheck(ctx, tx); err != nil {
				return err
			}
		}
		var err error
		r, err = scanPG(c, tx.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM public.%q WHERE id = $1`, p.cols(c), c.Name), recID), false)
		if errors.Is(err, pgx.ErrNoRows) {
			return apiErr(404, "not_found_or_forbidden", "")
		}
		return err
	})
	return r, p.mapErr(ctx, id, err)
}

func (p *PGLocal) Create(ctx context.Context, id *Identity, coll string, in map[string]any, requestID string) (Record, error) {
	c, err := p.coll(coll)
	if err != nil {
		return Record{}, err
	}
	if len(requestID) < 1 || len(requestID) > 64 {
		return Record{}, apiErr(400, "invalid", "request_id required")
	}
	fields, err := model.NormalizeFields(c, in, false)
	if err != nil {
		return Record{}, apiErr(400, "invalid", err.Error())
	}
	var r Record
	err = p.AsUser(ctx, id, func(tx pgx.Tx) error {
		if id != nil {
			if err := p.memberCheck(ctx, tx); err != nil {
				return err
			}
			if err := p.preWrite(ctx, tx); err != nil {
				return err
			}
		}
		cols := []string{}
		ph := []string{}
		args := []any{}
		for i, f := range c.Fields {
			cols = append(cols, `"`+f.Name+`"`)
			ph = append(ph, fmt.Sprintf("$%d", i+1))
			args = append(args, fields[f.Name])
		}
		cols = append(cols, "request_id")
		ph = append(ph, fmt.Sprintf("$%d", len(args)+1))
		args = append(args, requestID)
		if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO public.%q (%s) VALUES (%s) ON CONFLICT (owner_id, request_id) DO NOTHING`,
			c.Name, strings.Join(cols, ", "), strings.Join(ph, ", ")), args...); err != nil {
			return err
		}
		// A retry returns the row as it is now; it conflicts only if the first
		// request with this id carried different content. The stored hash was
		// computed by the database trigger, or on Cloudflare before a migration.
		var stored string
		var err error
		r, err = scanPG(c, tx.QueryRow(ctx, fmt.Sprintf(`SELECT %s, request_hash FROM public.%q WHERE request_id = $1`, p.cols(c), c.Name), requestID), false, &stored)
		if err != nil {
			return err
		}
		if stored != model.RequestHash(c, fields) {
			return apiErr(409, "request_conflict", "request_id reused with different content")
		}
		return nil
	})
	return r, p.mapErr(ctx, id, err)
}

func (p *PGLocal) Update(ctx context.Context, id *Identity, coll, recID string, in map[string]any) (Record, error) {
	c, err := p.coll(coll)
	if err != nil {
		return Record{}, err
	}
	patch, err := model.NormalizeFields(c, in, true)
	if err != nil {
		return Record{}, apiErr(400, "invalid", err.Error())
	}
	var r Record
	err = p.AsUser(ctx, id, func(tx pgx.Tx) error {
		if id != nil {
			if err := p.memberCheck(ctx, tx); err != nil {
				return err
			}
			if err := p.preWrite(ctx, tx); err != nil {
				return err
			}
		}
		var sets []string
		var args []any
		for _, f := range c.Fields {
			if v, ok := patch[f.Name]; ok {
				args = append(args, v)
				sets = append(sets, fmt.Sprintf(`"%s" = $%d`, f.Name, len(args)))
			}
		}
		if len(sets) == 0 {
			return apiErr(400, "invalid", "no fields to update")
		}
		args = append(args, recID)
		row := tx.QueryRow(ctx, fmt.Sprintf(`UPDATE public.%q SET %s WHERE id = $%d RETURNING %s`, c.Name, strings.Join(sets, ", "), len(args), p.cols(c)), args...)
		var err error
		r, err = scanPG(c, row, false)
		if errors.Is(err, pgx.ErrNoRows) {
			return apiErr(404, "not_found_or_forbidden", "")
		}
		return err
	})
	return r, p.mapErr(ctx, id, err)
}

func (p *PGLocal) Delete(ctx context.Context, id *Identity, coll, recID string) error {
	c, err := p.coll(coll)
	if err != nil {
		return err
	}
	err = p.AsUser(ctx, id, func(tx pgx.Tx) error {
		if id != nil {
			if err := p.memberCheck(ctx, tx); err != nil {
				return err
			}
			if err := p.preWrite(ctx, tx); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM public.%q WHERE id = $1`, c.Name), recID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apiErr(404, "not_found_or_forbidden", "")
		}
		return nil
	})
	return p.mapErr(ctx, id, err)
}

// ---- AuthStore: sign-in state for the entry function ----
// The entry reaches these tables with its own privileged connection; the
// request roles (anon, authenticated) have no grant on them.

func (p *PGLocal) CanSignIn(ctx context.Context, email string) (bool, error) {
	var ok bool
	err := p.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_private.app_users WHERE email = $1 AND status IN ('invited', 'active') AND NOT probe)`, email).Scan(&ok)
	return ok, err
}

func (p *PGLocal) Take(ctx context.Context, key string, now, window int64, max int) (bool, error) {
	if _, err := p.pool.Exec(ctx, `DELETE FROM app_private.limits WHERE window_start <= $1`, now-limitsKept); err != nil {
		return false, err
	}
	tag, err := p.pool.Exec(ctx, `INSERT INTO app_private.limits AS l (key, window_start, count) VALUES ($1, $2::bigint, 1)
ON CONFLICT (key) DO UPDATE SET
  count = CASE WHEN $2::bigint - l.window_start >= $3::bigint THEN 1 ELSE l.count + 1 END,
  window_start = CASE WHEN $2::bigint - l.window_start >= $3::bigint THEN $2::bigint ELSE l.window_start END
WHERE $2::bigint - l.window_start >= $3::bigint OR l.count < $4::integer`, key, now, window, max)
	return err == nil && tag.RowsAffected() == 1, err
}

func (p *PGLocal) Release(ctx context.Context, keys ...string) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM app_private.limits WHERE key = ANY($1)`, keys)
	return err
}

func (p *PGLocal) IssueCode(ctx context.Context, flow, email, codeHash string, now, ttl, gap int64) (bool, error) {
	if _, err := p.pool.Exec(ctx, `DELETE FROM app_private.flows WHERE expires_at <= $1`, now); err != nil {
		return false, err
	}
	tag, err := p.pool.Exec(ctx, `INSERT INTO app_private.flows AS f (id, email, code_hash, expires_at, attempts, sent_at)
VALUES ($1, $2, $3, $4::bigint, 0, $5::bigint)
ON CONFLICT (id) DO UPDATE SET code_hash = $3, expires_at = $4::bigint, attempts = 0, sent_at = $5::bigint
WHERE $5::bigint - f.sent_at >= $6::bigint`, flow, email, codeHash, now+ttl, now, gap)
	return err == nil && tag.RowsAffected() == 1, err
}

func (p *PGLocal) UseCode(ctx context.Context, flow, codeHash string, now int64, maxAttempts int) (bool, error) {
	// Count the attempt first, so parallel guesses cannot exceed the limit.
	tag, err := p.pool.Exec(ctx, `UPDATE app_private.flows SET attempts = attempts + 1 WHERE id = $1 AND expires_at > $2 AND attempts < $3`, flow, now, maxAttempts)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	// Deleting the matching row is the check: one code signs in once.
	tag, err = p.pool.Exec(ctx, `DELETE FROM app_private.flows WHERE id = $1 AND code_hash = $2 AND expires_at > $3`, flow, codeHash, now)
	return err == nil && tag.RowsAffected() == 1, err
}

func (p *PGLocal) RecordMail(ctx context.Context, ok bool, now int64) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	kind, then, args := "ok", `DELETE FROM app_private.mail WHERE kind = 'failing'`, []any{}
	if !ok {
		kind, then, args = "failed", `INSERT INTO app_private.mail (kind, at) VALUES ('failing', $1) ON CONFLICT (kind) DO NOTHING`, []any{now}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO app_private.mail (kind, at) VALUES ($1, $2) ON CONFLICT (kind) DO UPDATE SET at = $2`, kind, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, then, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PGLocal) CreateSession(ctx context.Context, tokenHash, email string, now, ttl int64) error {
	if _, err := p.pool.Exec(ctx, `DELETE FROM app_private.sessions WHERE expires_at <= $1`, now); err != nil {
		return err
	}
	_, err := p.pool.Exec(ctx, `INSERT INTO app_private.sessions (token_hash, email, expires_at, created_at) VALUES ($1, $2, $3, $4)`, tokenHash, email, now+ttl, now)
	return err
}

func (p *PGLocal) SessionEmail(ctx context.Context, tokenHash string, now int64) (string, bool, error) {
	var email string
	err := p.pool.QueryRow(ctx, `SELECT email FROM app_private.sessions WHERE token_hash = $1 AND expires_at > $2`, tokenHash, now).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return email, err == nil, err
}

func (p *PGLocal) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM app_private.sessions WHERE token_hash = $1`, tokenHash)
	return err
}
