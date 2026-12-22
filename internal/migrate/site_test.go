package migrate

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/entry"
	"nshc/internal/project"
)

// A project that is nothing but a site: no nsh app, no collections. It is
// deployed, served by the entry, and moved between the two clouds and back.
func TestSiteOnlyProject(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(t.TempDir(), "site")
	must(os.MkdirAll(filepath.Join(dir, "dist", "zh-CN"), 0o755))
	write := func(name, text string) { must(os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644)) }
	write("cloud.ts", "import { app, auth, site } from 'nsh-cloud'\nexport default app({ auth: auth.emailOTP(), site: site.static('dist') })\n")
	write(project.MembersFile, `{"version":1,"members":[{"email":"a@x.io","role":"owner"}]}`+"\n")

	// Without the built site nothing is created.
	if err := newEnv(t, dir).Deploy(ctx, "cf"); err == nil || !strings.Contains(err.Error(), "index.html") {
		t.Fatalf("deploy without a built site: %v", err)
	}
	if s, _ := project.LoadState(dir); len(s.Targets) != 0 {
		t.Fatalf("targets after a refused deploy: %v", s.Targets)
	}
	write("dist/index.html", "<h1>home</h1>")
	write("dist/zh-CN/index.html", "<h1>首页</h1>")
	t.Cleanup(func() {
		for _, tg := range newEnv(t, dir).S.Targets {
			if tg.Kind == "aws" {
				_ = backend.DropPGDatabase(context.Background(), admin, tg.Locator)
			}
		}
	})
	must(newEnv(t, dir).Deploy(ctx, "cf"))
	must(newEnv(t, dir).Migrate(ctx, Options{To: "aws"}))

	// The entry of the AWS target serves the site and still speaks /api.
	e := newEnv(t, dir)
	if e.S.Active != "aws-01" {
		t.Fatalf("active = %s", e.S.Active)
	}
	b, err := e.Open(ctx, e.S.ActiveTarget())
	must(err)
	h, err := entry.New(b, entry.Options{Site: os.DirFS(e.P.SiteDir())})
	must(err)
	srv := httptest.NewServer(h)
	get := func(path string) (int, string) {
		res, err := srv.Client().Get(srv.URL + path)
		must(err)
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	for path, want := range map[string]string{"/": "<h1>home</h1>", "/zh-CN/": "<h1>首页</h1>", "/zh-CN": "<h1>首页</h1>", "/api/health": `"write_state":"open"`} {
		if code, body := get(path); code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("GET %s: %d %q", path, code, body)
		}
	}
	if code, _ := get("/missing"); code != http.StatusNotFound {
		t.Errorf("GET /missing: %d", code)
	}
	srv.Close()
	b.Close()

	must(newEnv(t, dir).Migrate(ctx, Options{To: "cf"}))
	if e := newEnv(t, dir); e.S.Active != "cf-02" || e.S.Target("aws-01").Status != "retained" {
		t.Fatalf("after the way back: active %s", e.S.Active)
	}
}
