package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/project"
)

type mapCreds map[string]string

func (m mapCreds) Lookup(_, key string) string { return m[key] }

// fakeCF answers the three Cloudflare calls Destroy makes and records them.
func fakeCF(t *testing.T, domains string, missing bool) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %s: no token", r.Method, r.URL.Path)
		}
		calls = append(calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/client/v4/accounts/acct"))
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/workers/domains"):
			if r.URL.Query().Get("service") != "nshc-my-app-cf-02" {
				t.Errorf("domains asked for service %q", r.URL.Query().Get("service"))
			}
			w.Write([]byte(`{"success":true,"result":` + domains + `}`))
		case r.Method == "DELETE" && missing:
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"errors":[{"code":10007,"message":"not found"}]}`))
		case r.Method == "DELETE":
			w.Write([]byte(`{"success":true,"result":null}`))
		default:
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func cfProject(api string) *Project {
	return &Project{Slug: "my_app", Creds: mapCreds{KeyCFRemote: "1", KeyCFToken: "tok", KeyCFAccount: "acct", KeyCFAPI: api}, Log: func(string) {}}
}

func TestCFDestroyReal(t *testing.T) {
	p, err := Get("cf")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tg := &project.Target{Name: "cf-02", Kind: "cf", Locator: "d1:db-1"}

	// The Worker first (it is bound to the database), then the database.
	srv, calls := fakeCF(t, `[]`, false)
	if err := p.Destroy(ctx, cfProject(srv.URL), tg); err != nil {
		t.Fatal(err)
	}
	want := "GET /workers/domains, DELETE /workers/scripts/nshc-my-app-cf-02, DELETE /d1/database/db-1"
	if got := strings.Join(*calls, ", "); got != want {
		t.Fatalf("calls:\n got %s\nwant %s", got, want)
	}

	// What is already gone is not an error.
	srv, calls = fakeCF(t, `[]`, true)
	if err := p.Destroy(ctx, cfProject(srv.URL), tg); err != nil {
		t.Fatalf("destroy of what is gone: %v", err)
	}
	if len(*calls) != 3 {
		t.Fatalf("calls: %v", *calls)
	}

	// A Worker that still serves an address is left alone, database included.
	srv, calls = fakeCF(t, `[{"hostname":"app.example.com"}]`, false)
	err = p.Destroy(ctx, cfProject(srv.URL), tg)
	if err == nil || !strings.Contains(err.Error(), "app.example.com") {
		t.Fatalf("destroy with a domain attached: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("something was deleted: %v", *calls)
	}
}

func TestCFDestroyLocalAndResources(t *testing.T) {
	p, _ := Get("cf")
	ctx := context.Background()
	dir := t.TempDir()
	s := &Project{Dir: dir, Slug: "app", Creds: mapCreds{}, Log: func(string) {}}
	tg := &project.Target{Name: "cf-01", Kind: "cf", Locator: ".nshc/cf-01.sqlite"}
	if err := os.MkdirAll(filepath.Join(dir, ".nshc"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.WriteFile(filepath.Join(dir, tg.Locator)+suffix, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(dir, ".nshc", "cf-02.sqlite")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := p.Resources(ctx, s, tg)
	if err != nil || len(res) != 1 || !strings.Contains(res[0], "cf-01.sqlite") {
		t.Fatalf("resources: %v %v", res, err)
	}
	if err := p.Destroy(ctx, s, tg); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(filepath.Join(dir, ".nshc"))
	if len(left) != 1 || left[0].Name() != "cf-02.sqlite" {
		t.Fatalf("left behind: %v", left)
	}
	if err := p.Destroy(ctx, s, tg); err != nil {
		t.Fatalf("second destroy: %v", err)
	}
	// A real target names its database and Worker, and what it leaves.
	res, _ = p.Resources(ctx, s, &project.Target{Name: "cf-03", Locator: "d1:abc"})
	if len(res) != 3 || !strings.Contains(res[0], "abc") || !strings.Contains(res[1], "nshc-app-cf-03") || !strings.HasPrefix(res[2], "kept: ") {
		t.Fatalf("resources of a real target: %v", res)
	}
}

func TestRegistry(t *testing.T) {
	for _, k := range []string{"cf", "aws"} {
		p, err := Get(k)
		if err != nil || p.Kind() != k {
			t.Fatalf("Get(%s): %v", k, err)
		}
	}
	if _, err := Get("gcp"); err == nil {
		t.Fatal("an unknown kind was found")
	}
	if AnyReal(mapCreds{}) {
		t.Fatal("no credentials, yet something is real")
	}
	if !AnyReal(mapCreds{KeyCFRemote: "1"}) {
		t.Fatal("NSHC_CF_REMOTE=1 is not real")
	}
}
