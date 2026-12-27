package d1http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenValidation(t *testing.T) {
	if _, err := Open(Config{}); err == nil {
		t.Fatal("expected error for missing account/database")
	}
	if _, err := Open(Config{Account: "a", Database: "d"}); err == nil {
		t.Fatal("expected error for missing token")
	}
}

func TestTxContextAndBatchAlignment(t *testing.T) {
	var seenBatch int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/client/v4/accounts/acct/d1/database/db/raw" {
			http.Error(w, "bad path", 404)
			return
		}
		var in struct {
			Batch []stmt `json:"batch"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		seenBatch = len(in.Batch)
		json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"result": []map[string]any{
				{"meta": map[string]any{"changes": 2, "last_row_id": 10}},
				{"meta": map[string]any{"changes": 3, "last_row_id": 20}},
			},
		})
	}))
	defer srv.Close()

	db, err := Open(Config{Account: "acct", Database: "db", Token: "tok", API: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Normal batch commit aligns results.
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r1, err := tx.Exec("INSERT INTO t VALUES (1)")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := tx.Exec("INSERT INTO t VALUES (2)")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if seenBatch != 2 {
		t.Fatalf("seenBatch = %d, want 2", seenBatch)
	}
	if n, _ := r1.RowsAffected(); n != 2 {
		t.Fatalf("r1.RowsAffected = %d, want 2", n)
	}
	if id, _ := r2.LastInsertId(); id != 20 {
		t.Fatalf("r2.LastInsertId = %d, want 20", id)
	}

	// Cancelled BeginTx context aborts Commit.
	ctx, cancel := context.WithCancel(context.Background())
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx2.Exec("INSERT INTO t VALUES (3)"); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := tx2.Commit(); err == nil {
		t.Fatal("expected Commit to fail with cancelled context")
	}
}

func TestCreateDatabaseAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/client/v4/accounts/acct/d1/database" {
			json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result":  map[string]any{"uuid": "db-uuid-123"},
			})
			return
		}
		w.WriteHeader(502)
		w.Write([]byte("bad gateway"))
	}))
	defer srv.Close()

	id, err := CreateDatabase(context.Background(), Config{Account: "acct", Token: "tok", API: srv.URL}, "my-db")
	if err != nil || id != "db-uuid-123" {
		t.Fatalf("CreateDatabase = %q, %v", id, err)
	}

	db, err := Open(Config{Account: "acct", Database: "db", Token: "tok", API: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec("SELECT 1")
	if err == nil || !strings.Contains(err.Error(), "HTTP 502, not JSON") {
		t.Fatalf("got err=%v, want HTTP 502, not JSON", err)
	}
}
