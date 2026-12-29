package backend

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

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

// limitsKept is how long a count of requests is kept, in ms: longer than any
// window it is for.
const limitsKept = 24 * 60 * 60 * 1000

func normEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func (d *D1Run) CanSignIn(ctx context.Context, email string) (bool, error) {
	email = normEmail(email)
	if email == "" {
		return false, nil
	}
	var ok bool
	if d.app.OpenSignup() {
		// Check if already a member (disabled or active/invited).
		var status string
		err := d.db.QueryRowContext(ctx, `SELECT status FROM _nshc_app_users WHERE email = ? AND probe = 0`, email).Scan(&status)
		if err == nil {
			return status != "disabled", nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		// New stranger: only allow while the target is open for writes.
		state, _, err := d.State(ctx)
		return state == StateOpen, err
	}
	err := d.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM _nshc_app_users WHERE email = ? AND status IN ('invited', 'active') AND probe = 0)`, email).Scan(&ok)
	return ok, err
}

func (d *D1Run) Take(ctx context.Context, key string, now, window int64, max int) (bool, error) {
	if _, err := d.db.ExecContext(ctx, `DELETE FROM _nshc_limits WHERE window_start <= ?`, now-limitsKept); err != nil {
		return false, err
	}
	res, err := d.db.ExecContext(ctx, `INSERT INTO _nshc_limits AS l (key, window_start, count) VALUES (?1, ?2, 1)
ON CONFLICT (key) DO UPDATE SET
  count = CASE WHEN ?2 - l.window_start >= ?3 THEN 1 ELSE l.count + 1 END,
  window_start = CASE WHEN ?2 - l.window_start >= ?3 THEN ?2 ELSE l.window_start END
WHERE ?2 - l.window_start >= ?3 OR l.count < ?4`, key, now, window, max)
	return changed(res, err)
}

func (d *D1Run) Release(ctx context.Context, keys ...string) error {
	for _, k := range keys {
		if _, err := d.db.ExecContext(ctx, `DELETE FROM _nshc_limits WHERE key = ?`, k); err != nil {
			return err
		}
	}
	return nil
}

func (d *D1Run) IssueCode(ctx context.Context, flow, email, codeHash string, now, ttl, gap int64) (bool, error) {
	email = normEmail(email)
	if email == "" {
		return false, nil
	}
	if _, err := d.db.ExecContext(ctx, `DELETE FROM _nshc_flows WHERE expires_at <= ?`, now); err != nil {
		return false, err
	}
	res, err := d.db.ExecContext(ctx, `INSERT INTO _nshc_flows AS f (id, email, code_hash, expires_at, attempts, sent_at)
VALUES (?1, ?2, ?3, ?4, 0, ?5)
ON CONFLICT (id) DO UPDATE SET code_hash = ?3, expires_at = ?4, attempts = 0, sent_at = ?5
WHERE ?5 - f.sent_at >= ?6`, flow, email, codeHash, now+ttl, now, gap)
	return changed(res, err)
}

func (d *D1Run) UseCode(ctx context.Context, flow, codeHash string, now int64, maxAttempts int) (bool, error) {
	// Count the attempt first, so parallel guesses cannot exceed the limit.
	res, err := d.db.ExecContext(ctx, `UPDATE _nshc_flows SET attempts = attempts + 1 WHERE id = ? AND expires_at > ? AND attempts < ?`, flow, now, maxAttempts)
	if ok, err := changed(res, err); !ok {
		return false, err
	}
	// Deleting the matching row is the check: one code signs in once.
	res, err = d.db.ExecContext(ctx, `DELETE FROM _nshc_flows WHERE id = ? AND code_hash = ? AND expires_at > ?`, flow, codeHash, now)
	return changed(res, err)
}

func (d *D1Run) RecordMail(ctx context.Context, ok bool, now int64) error {
	const set = `INSERT INTO _nshc_meta (key, value) VALUES (?1, ?2) ON CONFLICT (key) DO `
	at := strconv.FormatInt(now, 10)
	if ok {
		if _, err := d.db.ExecContext(ctx, set+`UPDATE SET value = ?2`, "mail_ok_at", at); err != nil {
			return err
		}
		_, err := d.db.ExecContext(ctx, `DELETE FROM _nshc_meta WHERE key = 'mail_failing_since'`)
		return err
	}
	if _, err := d.db.ExecContext(ctx, set+`UPDATE SET value = ?2`, "mail_failed_at", at); err != nil {
		return err
	}
	_, err := d.db.ExecContext(ctx, set+`NOTHING`, "mail_failing_since", at)
	return err
}

func (d *D1Run) CreateSession(ctx context.Context, tokenHash, email string, now, ttl int64) error {
	email = normEmail(email)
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
