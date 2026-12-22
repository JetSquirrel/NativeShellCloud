package provider

import (
	"context"
	"fmt"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/model"
	"nshc/internal/project"
)

func init() { Register(aws{}) }

// aws is a PostgreSQL database with row-level security behind the Go entry
// function. By default the server is the local nshc-pg container; with
// NSHC_PG_URL it is the operator's server.
type aws struct{}

func (aws) Kind() string         { return "aws" }
func (aws) NamePrefix() string   { return "aws" }
func (aws) IdentityKind() string { return "aws" }

func (aws) Caps() model.CapSet {
	return model.CapSet{Caps: []string{model.CapEmailOTP, model.CapOwnerApp, model.CapOwnerRLS, model.CapString, model.CapBoolean, model.CapSite}}
}

func (aws) Real(c Credentials) bool { return c.Lookup("", KeyPGURL) != "" }

func (p aws) Label(c Credentials) string {
	if p.Real(c) {
		return "PostgreSQL (NSHC_PG_URL)"
	}
	return "PostgreSQL (local postgres:16 stand-in)"
}

func (aws) RealNote() string {
	return "PostgreSQL from NSHC_PG_URL — the entry function is deployed separately (scripts/aws-entry-deploy.sh)"
}

func (aws) Allocate(_ context.Context, s *Project, name string) (string, error) {
	return "nshc_" + s.Slug + "_" + strings.ReplaceAll(name, "-", "_"), nil
}

func (aws) Open(ctx context.Context, s *Project, t *project.Target) (backend.Backend, error) {
	url, err := backend.EnsurePG(ctx, s.Creds.Lookup(t.Name, KeyPGURL), s.Log)
	if err != nil {
		return nil, err
	}
	return backend.OpenPGLocal(ctx, s.App, url, t.Locator)
}

func (aws) PlanBlockers(int) []string { return nil }

func (aws) Resources(_ context.Context, s *Project, t *project.Target) ([]string, error) {
	where := "the local nshc-pg container"
	if s.Creds.Lookup(t.Name, KeyPGURL) != "" {
		where = "the server of NSHC_PG_URL"
	}
	return []string{
		fmt.Sprintf("PostgreSQL database %s on %s", t.Locator, where),
		fmt.Sprintf("its entry role %s, if there is one", backend.EntryRoleName(t.Locator)),
		"kept: an entry function deployed for it (nshc did not create it; scripts/aws-entry-deploy.sh did)",
	}, nil
}

func (aws) Destroy(ctx context.Context, s *Project, t *project.Target) error {
	url, err := backend.EnsurePG(ctx, s.Creds.Lookup(t.Name, KeyPGURL), s.Log)
	if err != nil {
		return err
	}
	if err := backend.DropPGDatabase(ctx, url, t.Locator); err != nil {
		return err
	}
	// The role's grants lived in the database, so it can go now.
	return backend.DropPGRole(ctx, url, backend.EntryRoleName(t.Locator))
}

func (aws) DeployEntry(context.Context, *Project, *project.Target) (string, error) {
	return "", ErrNotBuiltIn
}

func (aws) SwitchRoute(context.Context, *Project, *project.Target) error { return ErrNotBuiltIn }
