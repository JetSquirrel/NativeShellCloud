// Package d1http is a database/sql driver for a real Cloudflare D1 database,
// reached through the REST API (.../d1/database/<id>/raw). It lets the code
// written for the local SQLite stand-in run on D1 unchanged.
//
// Open takes a Config: account, database id, token and, for tests, another
// API origin. Where those come from is the caller's business.
//
// D1 has no interactive transactions, so a transaction here is a batch:
//
//   - Exec inside a transaction is recorded and sent when Commit is called,
//     as one batch, which D1 runs atomically. An error of any statement
//     therefore surfaces at Commit, and RowsAffected of a recorded statement
//     is known only after Commit.
//   - Query inside a transaction runs at once and does not see the recorded
//     statements.
//
// Behaviour checked against the real service on 2026-12-22: numbered
// placeholders (?1), number and null parameters, atomic batches, and trigger
// RAISE messages in errors[].message. Booleans arrive as the text "true", so
// they are sent as 0/1. Integers beyond 2^53 lose precision on the service.
package d1http

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Config says which database to reach and with what. The caller decides
// where the token comes from; this package reads no environment.
type Config struct {
	Account  string
	Database string // database id
	Token    string
	API      string // API origin; empty means https://api.cloudflare.com
}

// Origin is the API origin requests go to.
func (c Config) Origin() string {
	if c.API == "" {
		return "https://api.cloudflare.com"
	}
	return strings.TrimRight(c.API, "/")
}

// Open returns a database/sql handle on the D1 database of c.
func Open(c Config) (*sql.DB, error) {
	if c.Account == "" || c.Database == "" {
		return nil, errors.New("d1http: account and database id are required")
	}
	if c.Token == "" {
		return nil, errors.New("d1http: no API token (CLOUDFLARE_API_TOKEN)")
	}
	return sql.OpenDB(connector{c}), nil
}

type connector struct{ c Config }

var defaultHTTPClient = &http.Client{Timeout: 60 * time.Second}

func (k connector) Driver() driver.Driver { return drv{} }
func (k connector) Connect(context.Context) (driver.Conn, error) {
	return &conn{
		url:   k.c.Origin() + "/client/v4/accounts/" + url.PathEscape(k.c.Account) + "/d1/database/" + url.PathEscape(k.c.Database) + "/raw",
		token: k.c.Token,
		http:  defaultHTTPClient,
	}, nil
}

type drv struct{}

func (drv) Open(string) (driver.Conn, error) {
	return nil, errors.New("d1http: open with d1http.Open")
}

type stmt struct {
	SQL    string `json:"sql"`
	Params []any  `json:"params,omitempty"`
}

type conn struct {
	url, token string
	http       *http.Client
	inTx       bool
	txCtx      context.Context
	pending    []stmt
	results    []*result
}

// result is filled when its statement has run (for a recorded statement:
// at Commit).
type result struct {
	changes, lastID int64
}

func (r *result) LastInsertId() (int64, error) { return r.lastID, nil }
func (r *result) RowsAffected() (int64, error) { return r.changes, nil }

type set struct {
	Results struct {
		Columns []string            `json:"columns"`
		Rows    [][]json.RawMessage `json:"rows"`
	} `json:"results"`
	Meta struct {
		Changes   int64 `json:"changes"`
		LastRowID int64 `json:"last_row_id"`
	} `json:"meta"`
}

func (c *conn) send(ctx context.Context, body any) ([]set, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.url, bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("d1http: %w", err)
	}
	defer res.Body.Close()
	const maxResp = 64 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResp+1))
	if err != nil {
		return nil, fmt.Errorf("d1http: %w", err)
	}
	if len(raw) > maxResp {
		return nil, fmt.Errorf("d1http: response exceeds %d bytes", maxResp)
	}
	var out struct {
		Success bool `json:"success"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Result []set `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("d1http: HTTP %d, not JSON", res.StatusCode)
	}
	if !out.Success {
		msg := fmt.Sprintf("HTTP %d", res.StatusCode)
		if len(out.Errors) > 0 {
			msg = out.Errors[0].Message
		}
		return nil, errors.New("d1http: " + msg)
	}
	return out.Result, nil
}

func params(args []driver.NamedValue) ([]any, error) {
	out := make([]any, len(args))
	for i, a := range args {
		switch v := a.Value.(type) {
		case nil, int64, float64, string:
			out[i] = v
		case bool:
			if v {
				out[i] = 1
			} else {
				out[i] = 0
			}
		case []byte:
			out[i] = string(v)
		default:
			return nil, fmt.Errorf("d1http: unsupported parameter type %T", a.Value)
		}
	}
	return out, nil
}

func (c *conn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	p, err := params(args)
	if err != nil {
		return nil, err
	}
	r := &result{}
	if c.inTx {
		c.pending = append(c.pending, stmt{q, p})
		c.results = append(c.results, r)
		return r, nil
	}
	sets, err := c.send(ctx, stmt{q, p})
	if err != nil {
		return nil, err
	}
	for _, s := range sets { // a multi-statement string answers one set each
		r.changes += s.Meta.Changes
		r.lastID = s.Meta.LastRowID
	}
	return r, nil
}

func (c *conn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	p, err := params(args)
	if err != nil {
		return nil, err
	}
	sets, err := c.send(ctx, stmt{q, p})
	if err != nil {
		return nil, err
	}
	if len(sets) == 0 {
		return &rows{}, nil
	}
	last := sets[len(sets)-1]
	return &rows{cols: last.Results.Columns, data: last.Results.Rows}, nil
}

func (c *conn) Prepare(q string) (driver.Stmt, error) { return &prepared{c, q}, nil }
func (c *conn) Close() error                          { return nil }
func (c *conn) Begin() (driver.Tx, error)             { return c.BeginTx(context.Background(), driver.TxOptions{}) }

func (c *conn) BeginTx(ctx context.Context, _ driver.TxOptions) (driver.Tx, error) {
	if c.inTx {
		return nil, errors.New("d1http: nested transaction")
	}
	c.inTx, c.txCtx, c.pending, c.results = true, ctx, nil, nil
	return c, nil
}

func (c *conn) Commit() error {
	pending, results, ctx := c.pending, c.results, c.txCtx
	c.inTx, c.txCtx, c.pending, c.results = false, nil, nil, nil
	if len(pending) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sets, err := c.send(ctx, map[string]any{"batch": pending})
	if err != nil {
		return err
	}
	switch {
	case len(sets) == len(results):
		for i, s := range sets {
			results[i].changes, results[i].lastID = s.Meta.Changes, s.Meta.LastRowID
		}
	case len(results) == 1:
		for _, s := range sets {
			results[0].changes += s.Meta.Changes
			results[0].lastID = s.Meta.LastRowID
		}
	}
	return nil
}

func (c *conn) Rollback() error {
	c.inTx, c.txCtx, c.pending, c.results = false, nil, nil, nil
	return nil
}

type prepared struct {
	c *conn
	q string
}

func (p *prepared) Close() error  { return nil }
func (p *prepared) NumInput() int { return -1 }
func (p *prepared) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("d1http: use ExecContext")
}
func (p *prepared) Query([]driver.Value) (driver.Rows, error) {
	return nil, errors.New("d1http: use QueryContext")
}
func (p *prepared) ExecContext(ctx context.Context, a []driver.NamedValue) (driver.Result, error) {
	return p.c.ExecContext(ctx, p.q, a)
}
func (p *prepared) QueryContext(ctx context.Context, a []driver.NamedValue) (driver.Rows, error) {
	return p.c.QueryContext(ctx, p.q, a)
}

type rows struct {
	cols []string
	data [][]json.RawMessage
	i    int
}

func (r *rows) Columns() []string { return r.cols }
func (r *rows) Close() error      { return nil }
func (r *rows) Next(dest []driver.Value) error {
	if r.i >= len(r.data) {
		return io.EOF
	}
	row := r.data[r.i]
	r.i++
	for i := range dest {
		if i >= len(row) {
			dest[i] = nil
			continue
		}
		v, err := value(row[i])
		if err != nil {
			return err
		}
		dest[i] = v
	}
	return nil
}

// value turns one JSON cell into what the SQLite driver would return:
// int64 for integers, float64 for other numbers, string, or nil.
func value(raw json.RawMessage) (driver.Value, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, fmt.Errorf("d1http: cell: %w", err)
	}
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string:
		return t, nil
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n, nil
		}
		f, err := t.Float64()
		return f, err
	case bool:
		if t {
			return int64(1), nil
		}
		return int64(0), nil
	}
	return string(raw), nil // blobs and anything else: as the service wrote it
}

// CreateDatabase creates a D1 database in the account of c and returns its
// id. c.Database is not used.
func CreateDatabase(ctx context.Context, c Config, name string) (string, error) {
	if c.Token == "" || c.Account == "" {
		return "", errors.New("d1http: CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID must be set")
	}
	body, _ := json.Marshal(map[string]string{"name": name})
	req, err := http.NewRequestWithContext(ctx, "POST", c.Origin()+"/client/v4/accounts/"+url.PathEscape(c.Account)+"/d1/database", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := defaultHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("d1http: %w", err)
	}
	defer res.Body.Close()
	var out struct {
		Success bool `json:"success"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Result struct {
			UUID string `json:"uuid"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&out); err != nil || !out.Success || out.Result.UUID == "" {
		msg := fmt.Sprintf("HTTP %d", res.StatusCode)
		if len(out.Errors) > 0 {
			msg = out.Errors[0].Message
		}
		return "", fmt.Errorf("d1http: create database %s: %s", name, msg)
	}
	return out.Result.UUID, nil
}
