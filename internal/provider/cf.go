package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/d1http"
	"nshc/internal/model"
	"nshc/internal/project"
)

func init() { Register(cf{}) }

// cf is Cloudflare: a D1 database behind the generated Worker. By default
// the database is a local SQLite file. Real D1 takes an explicit switch
// besides the credentials, so a shell that merely has a Cloudflare token
// never creates cloud resources.
type cf struct{}

func (cf) Kind() string         { return "cf" }
func (cf) NamePrefix() string   { return "cf" }
func (cf) IdentityKind() string { return "cf" }

func (cf) Caps() model.CapSet {
	return model.CapSet{
		Caps: []string{model.CapEmailOTP, model.CapSignup, model.CapOwnerApp, model.CapString, model.CapBoolean, model.CapSite, model.CapStorage},
		Why: map[string]string{
			model.CapOwnerRLS: "D1 has no row-level security; isolation on CF is enforced by the generated Worker only",
		},
		Native: map[string]string{"auth": "Email Service", "collection": "D1", "storage": "R2", "site": "Workers static assets", "api": "Worker"},
	}
}

func (cf) Real(c Credentials) bool { return c.Lookup("", KeyCFRemote) == "1" }

func (p cf) filesIn(c Credentials) string {
	if p.Real(c) {
		return filesR2
	}
	return filesDir
}

func (p cf) Label(c Credentials) string {
	if p.Real(c) {
		return "D1 (Cloudflare account)"
	}
	return "D1 (local SQLite stand-in)"
}

func (cf) RealNote(Credentials) string {
	return "D1 and the Worker in the Cloudflare account — nshc deploys both, and attaches the project's endpoint as a custom domain"
}

func (cf) config(c Credentials, target, database string) d1http.Config {
	return d1http.Config{
		Account:  c.Lookup(target, KeyCFAccount),
		Database: database,
		Token:    c.Lookup(target, KeyCFToken),
		API:      c.Lookup(target, KeyCFAPI),
	}
}

func (p cf) Allocate(ctx context.Context, s *Project, name string) (string, error) {
	if !p.Real(s.Creds) {
		return filepath.Join(".nshc", name+".sqlite"), nil
	}
	db := strings.ReplaceAll("nshc_"+s.Slug+"_"+strings.ReplaceAll(name, "-", "_"), "_", "-")
	id, err := d1http.CreateDatabase(ctx, p.config(s.Creds, name, ""), db)
	if err != nil {
		return "", err
	}
	return "d1:" + id, nil
}

func (p cf) Open(_ context.Context, s *Project, t *project.Target) (backend.Backend, error) {
	if id, ok := strings.CutPrefix(t.Locator, "d1:"); ok {
		return backend.OpenD1Remote(s.App, p.config(s.Creds, t.Name, id))
	}
	if err := os.MkdirAll(filepath.Join(s.Dir, ".nshc"), 0o755); err != nil {
		return nil, err
	}
	return backend.OpenD1Local(s.App, filepath.Join(s.Dir, t.Locator))
}

func (cf) PlanBlockers(snapshotBytes int) []string {
	if snapshotBytes > 500<<20 {
		return []string{"snapshot exceeds the D1 Free 500 MB limit"}
	}
	return nil
}
