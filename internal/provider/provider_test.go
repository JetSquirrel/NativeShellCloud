package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/model"
	"nshc/internal/project"
)

type mapCreds map[string]string

func (m mapCreds) Lookup(_, key string) string { return m[key] }

func TestRegistryAndCheck(t *testing.T) {
	kinds := Kinds()
	if len(kinds) < 2 {
		t.Fatalf("expected at least cf and aws in Kinds(), got %v", kinds)
	}
	if _, err := Get("unknown-kind"); err == nil {
		t.Fatal("expected error for unknown kind")
	}
	app, err := model.Parse("cloud.ts", `import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  todos: collection({ title: field.string().min(1).max(100) }).owner()
})`)
	if err != nil {
		t.Fatal(err)
	}
	blockers, err := Check(app, []string{"cf", "aws"})
	if err != nil {
		t.Fatal(err)
	}
	if len(blockers) != 0 {
		t.Fatalf("expected no blockers, got %+v", blockers)
	}
}

func TestCFAllocateAndDestroyLocal(t *testing.T) {
	p, err := Get("cf")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s := &Project{Dir: dir, Slug: "todo", Creds: mapCreds{}}
	loc, err := p.Allocate(context.Background(), s, "cf-01")
	if err != nil {
		t.Fatal(err)
	}
	tgt := &project.Target{Name: "cf-01", Kind: "cf", Locator: loc}
	dbPath := filepath.Join(dir, loc)
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, []byte("sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.Destroy(context.Background(), s, tgt); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("expected local db to be removed, stat err=%v", err)
	}
}

func TestCFSwitchRouteConfirmSafety(t *testing.T) {
	deleted := []string{}
	attached := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/client/v4/zones":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []map[string]string{{"id": "z1"}}})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/client/v4/accounts/acct/workers/domains"):
			json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []any{}})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/client/v4/zones/z1/dns_records"):
			json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": []map[string]string{
					{"id": "r1", "type": "A", "content": "1.2.3.4"},
					{"id": "r2", "type": "AAAA", "content": "::1"},
				},
			})
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/client/v4/zones/z1/dns_records/"):
			deleted = append(deleted, filepath.Base(r.URL.Path))
			json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{}})
		case r.Method == "PUT" && r.URL.Path == "/client/v4/accounts/acct/workers/domains":
			attached = true
			json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{}})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 500)
		}
	}))
	defer srv.Close()

	p, _ := Get("cf")
	creds := mapCreds{KeyCFRemote: "1", KeyCFAccount: "acct", KeyCFToken: "tok", KeyCFAPI: srv.URL}
	tgt := &project.Target{Name: "cf-01", Kind: "cf", Locator: "d1:db-1"}

	// Declining confirmation must leave all DNS records intact.
	sDecline := &Project{
		Slug: "todo", Endpoint: "https://app.example.com", Creds: creds,
		Confirm: func(string) bool { return false },
	}
	if err := p.SwitchRoute(context.Background(), sDecline, tgt); err == nil {
		t.Fatal("expected SwitchRoute to fail when confirm declined")
	}
	if len(deleted) != 0 {
		t.Fatalf("expected 0 deleted records on decline, got %v", deleted)
	}

	// Accepting confirmation deletes all conflicting records and attaches domain.
	sAccept := &Project{
		Slug: "todo", Endpoint: "https://app.example.com", Creds: creds,
		Confirm: func(string) bool { return true },
	}
	if err := p.SwitchRoute(context.Background(), sAccept, tgt); err != nil {
		t.Fatalf("SwitchRoute: %v", err)
	}
	if len(deleted) != 2 || !attached {
		t.Fatalf("deleted=%v attached=%v, want 2 deleted and attached=true", deleted, attached)
	}
}

func TestWithEnvDeduplicates(t *testing.T) {
	env := withEnv([]string{"A=1", "CLOUDFLARE_API_TOKEN=old", "B=2"}, map[string]string{
		"CLOUDFLARE_API_TOKEN":  "new",
		"CLOUDFLARE_ACCOUNT_ID": "acct",
	})
	var tokens int
	for _, e := range env {
		if strings.HasPrefix(e, "CLOUDFLARE_API_TOKEN=") {
			tokens++
			if e != "CLOUDFLARE_API_TOKEN=new" {
				t.Fatalf("unexpected token entry: %s", e)
			}
		}
	}
	if tokens != 1 {
		t.Fatalf("expected 1 CLOUDFLARE_API_TOKEN entry, got %d (%v)", tokens, env)
	}
}
