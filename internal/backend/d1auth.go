package backend

import (
	"context"
	"database/sql"
	"errors"

	"nshc/internal/model"
)

// D1Run is a SQLite file with the sign-in state kept by this process, so that
// the entry function serves it directly. It is what a test run's backend is:
// a deployed Cloudflare target keeps that state in its Worker's own
// statements, and is served by the Worker.
type D1Run struct{ *D1Local }

// OpenD1Run opens (or creates) the SQLite file at path for a test run.
func OpenD1Run(app *model.App, path string) (*D1Run, error) {
	d, err := OpenD1Local(app, path)
	if err != nil {
		return nil, err
	}
	return &D1Run{d}, nil
}

func (d *D1Run) CanSignIn(ctx context.Context, email string) (bool, error) {
	var ok bool
	if d.app.OpenSignup() {
		err := d.db.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM _nshc_app_users WHERE email = ? AND status = 'disabled' AND probe = 0)`, email).Scan(&ok)
		return ok, err
	}
	err := d.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM _nshc_app_users WHERE email = ? AND status IN ('invited', 'active') AND probe = 0)`, email).Scan(&ok)
	return ok, err
}

func (d *D1Run) IssueCode(ctx context.Context, email, codeHash string, now, ttl, gap int64, hourly int) (bool, error) {
	res, err := d.db.ExecContext(ctx, `INSERT INTO _nshc_otp AS o (email, code_hash, expires_at, attempts, sent_at, window_start, window_count)
VALUES (?1, ?2, ?3, 0, ?4, ?4, 1)
ON CONFLICT (email) DO UPDATE SET code_hash = ?2, expires_at = ?3, attempts = 0, sent_at = ?4,
  window_start = CASE WHEN ?4 - o.window_start >= 3600000 THEN ?4 ELSE o.window_start END,
  window_count = CASE WHEN ?4 - o.window_start >= 3600000 THEN 1 ELSE o.window_count + 1 END
WHERE ?4 - o.sent_at >= ?5 AND (?4 - o.window_start >= 3600000 OR o.window_count < ?6)`, email, codeHash, now+ttl, now, gap, hourly)
	return changed(res, err)
}

func (d *D1Run) UseCode(ctx context.Context, email, codeHash string, now int64, maxAttempts int) (bool, error) {
	// Count the attempt first, so parallel guesses cannot exceed the limit.
	res, err := d.db.ExecContext(ctx, `UPDATE _nshc_otp SET attempts = attempts + 1 WHERE email = ? AND expires_at > ? AND attempts < ?`, email, now, maxAttempts)
	if ok, err := changed(res, err); !ok {
		return false, err
	}
	// Deleting the matching row is the check: one code signs in once.
	res, err = d.db.ExecContext(ctx, `DELETE FROM _nshc_otp WHERE email = ? AND code_hash = ? AND expires_at > ?`, email, codeHash, now)
	return changed(res, err)
}

func (d *D1Run) CreateSession(ctx context.Context, tokenHash, email string, now, ttl int64) error {
	if _, err := d.db.ExecContext(ctx, `DELETE FROM _nshc_sessions WHERE expires_at <= ?`, now); err != nil {
		return err
	}
	_, err := d.db.ExecContext(ctx, `INSERT INTO _nshc_sessions (token_hash, email, expires_at, created_at) VALUES (?, ?, ?, ?)`, tokenHash, email, now+ttl, now)
	return err
}

func (d *D1Run) SessionEmail(ctx context.Context, tokenHash string, now int64) (string, bool, error) {
	var email string
	err := d.db.QueryRowContext(ctx, `SELECT email FROM _nshc_sessions WHERE token_hash = ? AND expires_at > ?`, tokenHash, now).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return email, err == nil, err
}

func (d *D1Run) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM _nshc_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
