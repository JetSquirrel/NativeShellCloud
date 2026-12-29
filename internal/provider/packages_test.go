package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type packagesCreds map[string]string

func (c packagesCreds) Lookup(_, key string) string { return c[key] }

func TestPackages(t *testing.T) {
	ctx := context.Background()
	var calls []string
	bucket, worker, domainOf := false, false, ""
	var upload string
	records := []any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/client/v4")
		calls = append(calls, r.Method+" "+path)
		ok := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": v}) }
		missing := func() {
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": 1, "message": "not found"}}})
		}
		switch {
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(403)
		case r.Method == "GET" && path == "/accounts/acc/r2/buckets/n" && !bucket,
			r.Method == "GET" && path == "/accounts/acc/workers/scripts/n/settings" && !worker:
			missing()
		case r.Method == "POST" && path == "/accounts/acc/r2/buckets":
			bucket = true
			ok(nil)
		case r.Method == "PUT" && path == "/accounts/acc/workers/scripts/n":
			b, _ := io.ReadAll(r.Body)
			upload, worker = r.Header.Get("Content-Type")+"\n"+string(b), true
			ok(nil)
		case path == "/user/tokens/verify":
			ok(map[string]string{"id": "tid"})
		case path == "/zones":
			if r.URL.Query().Get("name") == "example.com" {
				ok([]any{map[string]string{"id": "z"}})
			} else {
				ok([]any{})
			}
		case r.Method == "GET" && path == "/accounts/acc/workers/domains":
			if domainOf == "" {
				ok([]any{})
			} else {
				ok([]any{map[string]string{"hostname": "u.example.com", "service": domainOf}})
			}
		case path == "/zones/z/dns_records":
			ok(records)
		default:
			ok(nil)
		}
	}))
	defer srv.Close()
	c := packagesCreds{KeyCFToken: "tok", KeyCFAccount: "acc", KeyCFAPI: srv.URL}
	if _, err := OpenPackages("n", c); err == nil || !strings.Contains(err.Error(), KeyCFRemote) {
		t.Fatalf("without the switch: %v", err)
	}
	c[KeyCFRemote] = "1"
	u, err := OpenPackages("n", c)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := u.Bucket(ctx); b != nil || err != nil {
		t.Fatalf("no bucket yet: %v %v", b, err)
	}
	worker = true
	if _, err := u.MakeBucket(ctx); err == nil || bucket {
		t.Fatal("took over a Worker that is not ours")
	}
	worker = false
	b, err := u.MakeBucket(ctx)
	if err != nil || b.Endpoint != "https://acc.r2.cloudflarestorage.com/n" || b.Region != "auto" {
		t.Fatalf("bucket: %+v %v", b, err)
	}
	if err := u.PutWorker(ctx, []byte("export default {}")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"multipart/form-data", `"main_module":"worker.mjs"`, `"bucket_name":"n"`, "application/javascript+module", "export default {}"} {
		if !strings.Contains(upload, want) {
			t.Errorf("the upload lacks %s", want)
		}
	}
	calls = nil
	if err := u.Attach(ctx, "u.example.com"); err != nil || !strings.Contains(strings.Join(calls, "\n"), "PUT /accounts/acc/workers/domains") {
		t.Fatalf("attach: %v %v", err, calls)
	}
	// A hostname that leads somewhere already keeps its records.
	records, calls = []any{map[string]string{"id": "r1", "type": "A", "name": "u.example.com", "content": "192.0.2.1"}}, nil
	if err := u.Attach(ctx, "u.example.com"); err == nil || !strings.Contains(err.Error(), "left alone") {
		t.Fatalf("took a hostname with DNS records: %v", err)
	}
	if s := strings.Join(calls, "\n"); strings.Contains(s, "PUT") || strings.Contains(s, "DELETE") {
		t.Fatal(s)
	}
	records = []any{}
	// The address of the app's backend, given by mistake.
	domainOf, calls = "nshc-notes-cf-01", nil
	if err := u.Attach(ctx, "u.example.com"); err == nil || !strings.Contains(err.Error(), "left alone") {
		t.Fatalf("took the address of another Worker: %v", err)
	}
	if s := strings.Join(calls, "\n"); strings.Contains(s, "PUT") || strings.Contains(s, "DELETE") {
		t.Fatal(s)
	}
}
