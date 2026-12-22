package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"nshc/internal/d1http"
)

// fakeD1 answers the D1 REST "raw" endpoint from a SQLite file, with the
// behaviour measured on the real service: a batch is one transaction, a
// failed statement answers 400 with the SQLite message, and results come as
// columns and rows.
func fakeD1(t *testing.T) *httptest.Server {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "fake.sqlite"))+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	type stmt struct {
		SQL    string `json:"sql"`
		Params []any  `json:"params"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(msg string) {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]any{{"code": 7500, "message": msg}}, "result": []any{}})
		}
		if r.Header.Get("Authorization") != "Bearer test-token" || !strings.HasSuffix(r.URL.Path, "/d1/database/db-1/raw") {
			fail("bad request " + r.URL.Path)
			return
		}
		var in struct {
			stmt
			Batch []stmt `json:"batch"`
		}
		d := json.NewDecoder(r.Body)
		d.UseNumber()
		if err := d.Decode(&in); err != nil {
			fail(err.Error())
			return
		}
		stmts := in.Batch
		if stmts == nil {
			stmts = []stmt{in.stmt}
		}
		tx, err := db.Begin()
		if err != nil {
			fail(err.Error())
			return
		}
		defer tx.Rollback()
		var out []map[string]any
		for _, s := range stmts {
			args := make([]any, len(s.Params))
			for i, p := range s.Params {
				if n, ok := p.(json.Number); ok {
					if v, err := n.Int64(); err == nil {
						p = v
					} else {
						p, _ = n.Float64()
					}
				}
				args[i] = p
			}
			cols, rows := []string{}, [][]any{}
			var changes int64
			if up := strings.ToUpper(strings.TrimSpace(s.SQL)); strings.HasPrefix(up, "SELECT") {
				rs, err := tx.Query(s.SQL, args...)
				if err != nil {
					fail(err.Error())
					return
				}
				cols, _ = rs.Columns()
				for rs.Next() {
					vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
					for i := range vals {
						ptrs[i] = &vals[i]
					}
					if err := rs.Scan(ptrs...); err != nil {
						fail(err.Error())
						return
					}
					for i, v := range vals {
						if b, ok := v.([]byte); ok {
							vals[i] = string(b)
						}
					}
					rows = append(rows, vals)
				}
				rs.Close()
			} else {
				res, err := tx.Exec(s.SQL, args...)
				if err != nil {
					fail(err.Error())
					return
				}
				changes, _ = res.RowsAffected()
			}
			out = append(out, map[string]any{"success": true, "meta": map[string]any{"changes": changes}, "results": map[string]any{"columns": cols, "rows": rows}})
		}
		if err := tx.Commit(); err != nil {
			fail(err.Error())
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": out})
	}))
	t.Cleanup(func() { srv.Close(); db.Close() })
	return srv
}

// The same calls on the SQLite stand-in and through the REST driver must
// leave the same data and give the same answers, including the parts that
// use transactions (batches on D1).
func TestD1RemoteMatchesLocal(t *testing.T) {
	ctx := context.Background()
	app := todoApp(t)
	local, err := OpenD1Local(app, filepath.Join(t.TempDir(), "d1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	remote, err := OpenD1Remote(app, d1http.Config{Account: "acct", Database: "db-1", Token: "test-token", API: fakeD1(t).URL})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	type outcome struct {
		Titles    []string
		Done      []any
		Codes     []string
		Probes    int
		Users     int
		State     string
		MovedTo   string
		GateOpen  bool
		GateShut  bool
		ImportErr bool
	}
	run := func(d *D1Local) outcome {
		var o outcome
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(d.Apply(ctx, StateOpen))
		must(d.ApplyMembers(ctx, MemberDiff{Invite: []string{"a@x.io", "b@x.io"}}))
		a, b := SimIdentity("cf", "a@x.io"), SimIdentity("cf", "b@x.io")
		must(d.SignIn(ctx, a))
		must(d.SignIn(ctx, b))
		r1, err := d.Create(ctx, a, "todos", map[string]any{"title": "  第一条 😀 "}, "r1")
		must(err)
		_, err = d.Create(ctx, a, "todos", map[string]any{"title": "第二条"}, "r2")
		must(err)
		_, err = d.Create(ctx, b, "todos", map[string]any{"title": "B 的"}, "r3")
		must(err)
		_, err = d.Update(ctx, a, "todos", r1.ID, map[string]any{"done": true})
		must(err)
		_, err = d.Update(ctx, b, "todos", r1.ID, map[string]any{"done": false})
		o.Codes = append(o.Codes, apiCodeOf(err))
		o.Codes = append(o.Codes, apiCodeOf(d.Delete(ctx, b, "todos", r1.ID)))
		_, err = d.Create(ctx, a, "todos", map[string]any{"title": "   "}, "r4")
		o.Codes = append(o.Codes, apiCodeOf(err))
		_, err = d.Create(ctx, a, "todos", map[string]any{"title": "other"}, "r1")
		o.Codes = append(o.Codes, apiCodeOf(err))

		o.GateOpen = d.ProveGate(ctx) != nil // open: the proof must fail and leave no row
		must(d.AddProbe(ctx, &Identity{Provider: "cf", Subject: "probe:1", Email: ""}))
		must(d.SetState(ctx, StateFrozen, ""))
		o.GateShut = d.ProveGate(ctx) == nil
		_, err = d.Create(ctx, a, "todos", map[string]any{"title": "冻结时"}, "r5")
		o.Codes = append(o.Codes, apiCodeOf(err))
		must(d.SetState(ctx, StateMoved, "https://next.example"))
		o.State, o.MovedTo, err = d.State(ctx)
		must(err)
		must(d.SetState(ctx, StateOpen, ""))
		n, err := d.RemoveProbes(ctx)
		must(err)
		o.Probes = n
		snap, err := d.Export(ctx)
		must(err)
		o.Users = len(snap.Users)
		for _, r := range snap.Data["todos"] {
			o.Titles = append(o.Titles, r.Fields["title"].(string))
			o.Done = append(o.Done, r.Fields["done"])
		}
		o.ImportErr = d.Import(ctx, snap) != nil // not empty: refused
		return o
	}
	want, got := run(local), run(remote)
	// Row order follows random ids, so compare as sets.
	sortOutcome := func(o *outcome) {
		for i := range o.Titles {
			for j := i + 1; j < len(o.Titles); j++ {
				if o.Titles[j] < o.Titles[i] {
					o.Titles[i], o.Titles[j] = o.Titles[j], o.Titles[i]
					o.Done[i], o.Done[j] = o.Done[j], o.Done[i]
				}
			}
		}
	}
	sortOutcome(&want)
	sortOutcome(&got)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("remote differs from local:\n local %+v\nremote %+v", want, got)
	}
	if len(want.Titles) != 3 || !want.GateOpen || !want.GateShut || !want.ImportErr || want.State != StateMoved {
		t.Fatalf("unexpected baseline: %+v", want)
	}
	t.Logf("%+v", got)
}
