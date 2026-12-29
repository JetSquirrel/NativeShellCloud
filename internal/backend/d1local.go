package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // SQLite is D1's engine (pure Go, no CGO required)

	"nshc/internal/d1http"
	"nshc/internal/gen"
	"nshc/internal/model"
)

// D1Local simulates one Cloudflare target: a D1 database (SQLite file) and
// the generated Worker's API logic, running the same SQL strings.
type D1Local struct {
	app    *model.App
	db     *sql.DB
	remote bool
}

// OpenD1Local opens (or creates) the SQLite file at path.
func OpenD1Local(app *model.App, path string) (*D1Local, error) {
	esc := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(filepath.ToSlash(path))
	dsn := "file:" + esc + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &D1Local{app: app, db: db}, nil
}

// OpenD1Remote opens a real D1 database through the REST API. Transactions
// are batches there: see package d1http for what that changes.
func OpenD1Remote(app *model.App, c d1http.Config) (*D1Local, error) {
	db, err := d1http.Open(c)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // a transaction's recorded statements live on the connection
	return &D1Local{app: app, db: db, remote: true}, nil
}

func (d *D1Local) Kind() string { return "cf" }
func (d *D1Local) Close() error { return d.db.Close() }
func (d *D1Local) API() API     { return d }
func (d *D1Local) DB() *sql.DB  { return d.db }

func (d *D1Local) Apply(ctx context.Context, writeState string) error {
	_, err := d.db.ExecContext(ctx, gen.D1Schema(d.app, writeState))
	return err
}

func (d *D1Local) Evolve(ctx context.Context, old *model.App) error {
	// New collections first: the schema creates what is missing and leaves
	// the rest, the write state included, as it is.
	if _, err := d.db.ExecContext(ctx, gen.D1Schema(d.app, StateOpen)); err != nil {
		return err
	}
	tx, err := d.db.BeginTx(ctx, nil) // one batch on D1: all of it or none
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range gen.D1Evolve(old, d.app) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *D1Local) State(ctx context.Context) (string, string, error) {
	var s, m string
	err := d.db.QueryRowContext(ctx, gen.CFCommon().WriteState).Scan(&s, &m)
	return s, m, err
}

// Mail reads what the Worker recorded (recordMail in worker.ts).
func (d *D1Local) Mail(ctx context.Context) (MailState, error) {
	var m MailState
	at := func(key string) string {
		return `coalesce((SELECT CAST(value AS INTEGER) FROM _nshc_meta WHERE key = '` + key + `'), 0)`
	}
	err := d.db.QueryRowContext(ctx, `SELECT `+at("mail_ok_at")+`, `+at("mail_failed_at")+`, `+at("mail_failing_since")).Scan(&m.OK, &m.Failed, &m.Failing)
	return m, err
}

func (d *D1Local) SetState(ctx context.Context, state, movedTo string) error {
	_, err := d.db.ExecContext(ctx, `UPDATE _nshc_meta SET value = CASE key WHEN 'write_state' THEN ?1 ELSE ?2 END WHERE key IN ('write_state', 'moved_to')`, state, movedTo)
	return err
}

func (d *D1Local) ProveGate(ctx context.Context) error {
	for _, c := range d.app.Collections {
		if err := d.proveGate(ctx, c.Name); err != nil {
			return err
		}
	}
	return nil
}

// proveGate attempts a real row (SQLite triggers are row-level; BEFORE
// triggers run ahead of constraint checks) and never leaves it behind. The
// row is attempted twice in one transaction: if the gate is open, the second
// attempt fails on the primary key, so the transaction cannot commit either
// way. On real D1 the statements run at Commit, so the gate's error may
// surface there instead of at the first statement.
func (d *D1Local) proveGate(ctx context.Context, coll string) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ins := fmt.Sprintf(`INSERT INTO %q (id) VALUES ('nshc-gate-probe')`, coll)
	_, err = tx.ExecContext(ctx, ins)
	if err == nil {
		_, err = tx.ExecContext(ctx, ins)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err == nil || !strings.Contains(err.Error(), "nshc: writes frozen") {
		return fmt.Errorf("write gate on %s did not reject a write (err=%v)", coll, err)
	}
	return nil
}

func (d *D1Local) Export(ctx context.Context) (*Snapshot, error) {
	s := &Snapshot{Data: map[string][]Record{}}
	if err := d.db.QueryRowContext(ctx, `SELECT value FROM _nshc_meta WHERE key = 'model_digest'`).Scan(&s.ModelDigest); err != nil {
		return nil, err
	}
	users, err := d.users(ctx)
	if err != nil {
		return nil, err
	}
	s.Users = users
	if err := d.exportIdentities(ctx, s); err != nil {
		return nil, err
	}
	for ci := range d.app.Collections {
		if err := d.exportCollection(ctx, &d.app.Collections[ci], s); err != nil {
			return nil, err
		}
	}
	s.Sort()
	return s, nil
}

func (d *D1Local) exportIdentities(ctx context.Context, s *Snapshot) error {
	rows, err := d.db.QueryContext(ctx, `SELECT provider, subject, app_user_id, created_at FROM _nshc_identities ORDER BY provider, subject`)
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

func (d *D1Local) exportCollection(ctx context.Context, c *model.Collection, s *Snapshot) error {
	cols := []string{"id", "owner_id", "request_id", "request_hash", "created_at", "updated_at"}
	for _, f := range c.Fields {
		cols = append(cols, `"`+f.Name+`"`)
	}
	rows, err := d.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM %q ORDER BY id`, strings.Join(cols, ", "), c.Name))
	if err != nil {
		return err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scanD1(c, rows, true)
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

type scanner interface{ Scan(...any) error }

// scanD1 reads id, owner_id, request_id, request_hash, created_at, updated_at,
// fields... when withOwner, else the API column order: id, fields...,
// request_id, created_at, updated_at, then any extra destinations.
func scanD1(c *model.Collection, sc scanner, withOwner bool, extra ...any) (Record, error) {
	r := Record{Fields: map[string]any{}}
	vals := make([]any, len(c.Fields))
	ptrs := make([]any, len(c.Fields))
	for i := range vals {
		ptrs[i] = &vals[i]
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
		switch f.Type {
		case "boolean":
			n, _ := vals[i].(int64)
			r.Fields[f.Name] = n == 1
		default:
			switch v := vals[i].(type) {
			case string:
				r.Fields[f.Name] = v
			case []byte:
				r.Fields[f.Name] = string(v)
			}
		}
	}
	return r, nil
}

func (d *D1Local) Import(ctx context.Context, s *Snapshot) error {
	const remoteBatch = 200
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM _nshc_app_users`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errors.New("import target is not empty")
	}
	inBatch := 0
	exec := func(query string, args ...any) error {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
		inBatch++
		if d.remote && inBatch >= remoteBatch {
			if err := tx.Commit(); err != nil {
				tx = nil
				return err
			}
			tx, err = d.db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			inBatch = 0
		}
		return nil
	}
	for _, u := range s.Users {
		var email any
		if u.Email != "" {
			email = u.Email
		}
		if err := exec(`INSERT INTO _nshc_app_users (id, email, status, probe, created_at) VALUES (?1, ?2, ?3, ?4, ?5)`, u.ID, email, u.Status, u.Probe, u.CreatedAt); err != nil {
			return fmt.Errorf("user %s: %w", u.ID, err)
		}
	}
	for _, i := range s.Identities {
		if err := exec(`INSERT INTO _nshc_identities (provider, subject, app_user_id, created_at) VALUES (?1, ?2, ?3, ?4)`, i.Provider, i.Subject, i.AppUserID, i.CreatedAt); err != nil {
			return fmt.Errorf("identity %s/%s: %w", i.Provider, i.Subject, err)
		}
	}
	for ci := range d.app.Collections {
		c := &d.app.Collections[ci]
		cols := []string{"id", "owner_id", "request_id", "request_hash", "created_at", "updated_at"}
		ph := []string{"?", "?", "?", "?", "?", "?"}
		for _, f := range c.Fields {
			cols = append(cols, `"`+f.Name+`"`)
			ph = append(ph, "?")
		}
		stmt := fmt.Sprintf(`INSERT INTO %q (%s) VALUES (%s)`, c.Name, strings.Join(cols, ", "), strings.Join(ph, ", "))
		for _, r := range s.Data[c.Name] {
			args := []any{r.ID, r.OwnerID, r.RequestID, r.RequestHash, r.CreatedAt, r.UpdatedAt}
			for _, f := range c.Fields {
				v := r.Fields[f.Name]
				if b, ok := v.(bool); ok {
					if b {
						v = 1
					} else {
						v = 0
					}
				}
				args = append(args, v)
			}
			if err := exec(stmt, args...); err != nil {
				return fmt.Errorf("%s %s: %w", c.Name, r.ID, err)
			}
		}
	}
	err = tx.Commit()
	tx = nil
	return err
}

func (d *D1Local) Sessions(ctx context.Context, now int64) ([]Session, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT token_hash, email, expires_at, created_at FROM _nshc_sessions WHERE expires_at > ?1 ORDER BY token_hash`, now)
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

func (d *D1Local) AddSessions(ctx context.Context, ss []Session) error {
	if len(ss) == 0 {
		return nil
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range ss {
		if _, err := tx.ExecContext(ctx, `INSERT INTO _nshc_sessions (token_hash, email, expires_at, created_at) VALUES (?1, ?2, ?3, ?4) ON CONFLICT (token_hash) DO NOTHING`, s.TokenHash, s.Email, s.ExpiresAt, s.CreatedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *D1Local) users(ctx context.Context) ([]AppUser, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT id, coalesce(email, ''), status, probe, created_at FROM _nshc_app_users ORDER BY id`)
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

func (d *D1Local) PlanMembers(ctx context.Context, emails []string) (MemberDiff, error) {
	us, err := d.users(ctx)
	if err != nil {
		return MemberDiff{}, err
	}
	diff := diffMembers(emails, us)
	if d.app.OpenSignup() {
		// Whoever signed up is a member without being in the file, so the
		// file says who is invited and not who has to go.
		diff.Disable = nil
	}
	return diff, nil
}

func (d *D1Local) ApplyMembers(ctx context.Context, m MemberDiff) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range m.Invite {
		if _, err := tx.ExecContext(ctx, `INSERT INTO _nshc_app_users (id, email, status, probe, created_at) VALUES (?, ?, 'invited', 0, ?)`, NewUUID(), e, NowMS()); err != nil {
			return err
		}
	}
	for _, e := range m.Reactivate {
		if _, err := tx.ExecContext(ctx, `UPDATE _nshc_app_users SET status = CASE WHEN EXISTS (SELECT 1 FROM _nshc_identities i WHERE i.app_user_id = _nshc_app_users.id) THEN 'active' ELSE 'invited' END WHERE email = ?`, e); err != nil {
			return err
		}
	}
	for _, e := range m.Disable {
		if _, err := tx.ExecContext(ctx, `UPDATE _nshc_app_users SET status = 'disabled' WHERE email = ?`, e); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *D1Local) AddProbe(ctx context.Context, id *Identity) error {
	uid := NewUUID()
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO _nshc_app_users (id, email, status, probe, created_at) VALUES (?, NULL, 'active', 1, ?)`, uid, NowMS()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO _nshc_identities VALUES ('cf', ?, ?, ?)`, id.Subject, uid, NowMS()); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *D1Local) RemoveProbes(ctx context.Context) (int, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var results []sql.Result
	for _, c := range d.app.Collections {
		res, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %q WHERE owner_id IN (SELECT id FROM _nshc_app_users WHERE probe = 1)`, c.Name))
		if err != nil {
			return 0, err
		}
		results = append(results, res)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM _nshc_app_users WHERE probe = 1`); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	total := 0
	for _, res := range results { // on real D1 the counts exist only after Commit
		n, _ := res.RowsAffected()
		total += int(n)
	}
	return total, nil
}

// ---- API: mirrors generated/cf/worker.ts handleApi ----

type cfUser struct {
	id     string
	status string
	probe  int
}

func (d *D1Local) resolve(ctx context.Context, id *Identity) (*cfUser, error) {
	if id == nil || id.Provider != "cf" {
		return nil, apiErr(401, "unauthenticated", "")
	}
	q := gen.CFCommon()
	var u cfUser
	err := d.db.QueryRowContext(ctx, q.ResolveIdentity, id.Subject).Scan(&u.id, &u.status, &u.probe)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

func (d *D1Local) member(ctx context.Context, id *Identity) (*cfUser, error) {
	u, err := d.resolve(ctx, id)
	if err != nil {
		return nil, err
	}
	if u == nil || u.status != "active" {
		return nil, apiErr(403, "not_member", "")
	}
	return u, nil
}

func (d *D1Local) gate(ctx context.Context, u *cfUser) error {
	s, m, err := d.State(ctx)
	if err != nil {
		return err
	}
	switch {
	case s == StateOpen, s == StateProbe && u.probe == 1:
		return nil
	case s == StateMoved:
		return &APIError{Status: 409, Code: "moved", Location: m}
	}
	return apiErr(409, "frozen", "")
}

func (d *D1Local) SignIn(ctx context.Context, id *Identity) error {
	u, err := d.resolve(ctx, id)
	if err != nil {
		return err
	}
	if u == nil {
		if err := d.gate(ctx, &cfUser{}); err != nil {
			return err
		}
		email := strings.ToLower(strings.TrimSpace(id.Email))
		if !id.EmailVerified || email == "" {
			return apiErr(403, "forbidden", "")
		}
		q := gen.CFCommon()
		tx, err := d.db.BeginTx(ctx, nil) // D1 batch() is atomic
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if d.app.OpenSignup() {
			if _, err := tx.ExecContext(ctx, q.SignUp, NewUUID(), email, NowMS()); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, q.BindIdentity, id.Subject, email, NowMS()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, q.ActivateBound, id.Subject); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if u, err = d.resolve(ctx, id); err != nil {
			return err
		}
		if u == nil {
			return apiErr(403, "link_required", "no invite for this email, or the member already has an identity; use the link flow")
		}
	}
	if u.status != "active" {
		return apiErr(403, "not_member", "")
	}
	return nil
}

func (d *D1Local) coll(name string) (*model.Collection, error) {
	c := d.app.Collection(name)
	if c == nil {
		return nil, apiErr(404, "not_found", "unknown collection")
	}
	return c, nil
}

func (d *D1Local) List(ctx context.Context, id *Identity, coll string) ([]Record, error) {
	return d.ListAfter(ctx, id, coll, Cursor{})
}

func (d *D1Local) ListAfter(ctx context.Context, id *Identity, coll string, after Cursor) ([]Record, error) {
	c, err := d.coll(coll)
	if err != nil {
		return nil, err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return nil, err
	}
	rows, err := d.db.QueryContext(ctx, gen.CFQueries(c).ListAfter, u.id, after.CreatedAt, after.ID, PageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scanD1(c, rows, false)
		if err != nil {
			return nil, err
		}
		r.OwnerID = u.id
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *D1Local) Get(ctx context.Context, id *Identity, coll, recID string) (Record, error) {
	c, err := d.coll(coll)
	if err != nil {
		return Record{}, err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return Record{}, err
	}
	r, err := scanD1(c, d.db.QueryRowContext(ctx, gen.CFQueries(c).ByID, u.id, recID), false)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, apiErr(404, "not_found_or_forbidden", "")
	}
	r.OwnerID = u.id
	return r, err
}

func (d *D1Local) Create(ctx context.Context, id *Identity, coll string, in map[string]any, requestID string) (Record, error) {
	c, err := d.coll(coll)
	if err != nil {
		return Record{}, err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if err := d.gate(ctx, u); err != nil {
		return Record{}, err
	}
	if len(requestID) < 1 || len(requestID) > 64 {
		return Record{}, apiErr(400, "invalid", "request_id required")
	}
	fields, err := model.NormalizeFields(c, in, false)
	if err != nil {
		return Record{}, apiErr(400, "invalid", err.Error())
	}
	q := gen.CFQueries(c)
	args := []any{NewUUID(), u.id}
	for _, f := range c.Fields {
		args = append(args, d1Value(fields[f.Name]))
	}
	hash := model.RequestHash(c, fields)
	args = append(args, requestID, NowMS(), hash)
	if _, err := d.db.ExecContext(ctx, q.InsertIgnore, args...); err != nil {
		return Record{}, d.d1Err(ctx, err)
	}
	// A retry returns the row as it is now; it conflicts only if the first
	// request with this id carried different content.
	var stored string
	r, err := scanD1(c, d.db.QueryRowContext(ctx, q.ByRequest, u.id, requestID), false, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, apiErr(404, "not_found_or_forbidden", "")
	}
	if err != nil {
		return Record{}, err
	}
	if stored != hash {
		return Record{}, apiErr(409, "request_conflict", "request_id reused with different content")
	}
	r.OwnerID = u.id
	return r, nil
}

func d1Value(v any) any {
	if b, ok := v.(bool); ok {
		if b {
			return 1
		}
		return 0
	}
	return v
}

func (d *D1Local) d1Err(ctx context.Context, err error) error {
	if err != nil && strings.Contains(err.Error(), "nshc: writes frozen") {
		if s, m, serr := d.State(ctx); serr == nil && s == StateMoved {
			return &APIError{Status: 409, Code: "moved", Location: m}
		}
		return apiErr(409, "frozen", "")
	}
	if err != nil && strings.Contains(err.Error(), "CHECK constraint failed") {
		return apiErr(400, "invalid", "rejected by database constraint")
	}
	return err
}

func (d *D1Local) Update(ctx context.Context, id *Identity, coll, recID string, in map[string]any) (Record, error) {
	c, err := d.coll(coll)
	if err != nil {
		return Record{}, err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if err := d.gate(ctx, u); err != nil {
		return Record{}, err
	}
	patch, err := model.NormalizeFields(c, in, true)
	if err != nil {
		return Record{}, apiErr(400, "invalid", err.Error())
	}
	var names []string
	for _, f := range c.Fields { // stable order, whitelisted names only
		if _, ok := patch[f.Name]; ok {
			names = append(names, f.Name)
		}
	}
	if len(names) == 0 {
		return Record{}, apiErr(400, "invalid", "no fields to update")
	}
	var args []any
	for _, n := range names {
		args = append(args, d1Value(patch[n]))
	}
	args = append(args, NowMS(), recID, u.id)
	res, err := d.db.ExecContext(ctx, gen.CFUpdate(c, names), args...)
	if err != nil {
		return Record{}, d.d1Err(ctx, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Record{}, apiErr(404, "not_found_or_forbidden", "")
	}
	r, err := scanD1(c, d.db.QueryRowContext(ctx, gen.CFQueries(c).ByID, u.id, recID), false)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, apiErr(404, "not_found_or_forbidden", "")
	}
	r.OwnerID = u.id
	return r, err
}

func (d *D1Local) Delete(ctx context.Context, id *Identity, coll, recID string) error {
	c, err := d.coll(coll)
	if err != nil {
		return err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return err
	}
	if err := d.gate(ctx, u); err != nil {
		return err
	}
	res, err := d.db.ExecContext(ctx, gen.CFQueries(c).Delete, recID, u.id)
	if err != nil {
		return d.d1Err(ctx, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apiErr(404, "not_found_or_forbidden", "")
	}
	return nil
}
