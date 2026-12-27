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

// aws is AWS with the collections in PostgreSQL (--target aws/postgres): a
// database with row-level security behind the Go entry
// function. By default the server is the local nshc-pg container. With
// NSHC_PG_URL it is the operator's server. With NSHC_AWS_REMOTE=1 nshc makes
// the cloud resources itself (aws_deploy.go): an RDS instance for the
// project, unless NSHC_PG_URL names a server, and a Lambda per target.
type aws struct{}

func (aws) Kind() string         { return "aws" }
func (aws) NamePrefix() string   { return "aws" }
func (aws) IdentityKind() string { return "aws" }

func (aws) Caps() model.CapSet {
	return model.CapSet{
		Caps:   []string{model.CapEmailOTP, model.CapOwnerApp, model.CapOwnerRLS, model.CapString, model.CapBoolean, model.CapSite, model.CapStorage},
		Native: map[string]string{"auth": "SES", "collection": "RDS PostgreSQL", "storage": "S3", "site": "Lambda package", "api": "Lambda"},
	}
}

func (aws) remote(c Credentials) bool { return c.Lookup("", KeyAWSRemote) == "1" }

func (p aws) filesIn(c Credentials) string {
	if p.remote(c) {
		return filesS3
	}
	return filesDir
}

func (p aws) Real(c Credentials) bool { return p.remote(c) || c.Lookup("", KeyPGURL) != "" }

func (p aws) Label(c Credentials) string {
	switch {
	case p.remote(c) && c.Lookup("", KeyPGURL) == "":
		return "RDS PostgreSQL + Lambda (AWS account)"
	case p.remote(c):
		return "PostgreSQL (NSHC_PG_URL) + Lambda (AWS account)"
	case p.Real(c):
		return "PostgreSQL (NSHC_PG_URL)"
	}
	return "PostgreSQL (local postgres:16 stand-in)"
}

func (p aws) RealNote(c Credentials) string {
	switch {
	case p.remote(c) && c.Lookup("", KeyPGURL) == "":
		return "An RDS PostgreSQL instance and a Lambda in the AWS account — nshc creates both. The instance bills by the hour and accepts connections from the internet (password and TLS only): not for production"
	case p.remote(c):
		return "PostgreSQL from NSHC_PG_URL and a Lambda in the AWS account — nshc deploys the Lambda; the server must be reachable from it"
	}
	return "PostgreSQL from NSHC_PG_URL — the entry function is deployed separately (scripts/aws-entry-deploy.sh), or by nshc with NSHC_AWS_REMOTE=1"
}

func (p aws) Allocate(ctx context.Context, s *Project, name string) (string, error) {
	if p.remote(s.Creds) && s.Creds.Lookup(name, KeyPGURL) == "" {
		if _, err := p.server(ctx, s, name, true); err != nil {
			return "", err
		}
	}
	return "nshc_" + s.Slug + "_" + strings.ReplaceAll(name, "-", "_"), nil
}

// adminURL is the privileged URL of the server a target's database is on.
func (p aws) adminURL(ctx context.Context, s *Project, target string) (string, error) {
	given := s.Creds.Lookup(target, KeyPGURL)
	if given == "" && p.remote(s.Creds) {
		var err error
		if given, err = p.server(ctx, s, target, false); err != nil {
			return "", err
		}
	}
	return backend.EnsurePG(ctx, given, s.Log)
}

func (p aws) Open(ctx context.Context, s *Project, t *project.Target) (backend.Backend, error) {
	url, err := p.adminURL(ctx, s, t.Name)
	if err != nil {
		return nil, err
	}
	return backend.OpenPGLocal(ctx, s.App, url, t.Locator)
}

func (aws) PlanBlockers(int) []string { return nil }

func (p aws) Resources(ctx context.Context, s *Project, t *project.Target) ([]string, error) {
	where := "the local nshc-pg container"
	switch {
	case s.Creds.Lookup(t.Name, KeyPGURL) != "":
		where = "the server of NSHC_PG_URL"
	case p.remote(s.Creds):
		where = "RDS instance " + instanceName(s)
	}
	out := []string{
		fmt.Sprintf("PostgreSQL database %s on %s", t.Locator, where),
		fmt.Sprintf("its entry role %s, if there is one", backend.EntryRoleName(t.Locator)),
	}
	if !p.remote(s.Creds) {
		return append(out, "kept: an entry function deployed for it (nshc did not create it; scripts/aws-entry-deploy.sh did)"), nil
	}
	fn := functionName(s, t)
	out = append(out, "Lambda "+fn+" with its function URL, log group and IAM role "+fn)
	if s.Creds.Lookup(t.Name, KeyPGURL) == "" {
		out = append(out, fmt.Sprintf("RDS instance %s and security group %s, without a final snapshot, if %s is the last database of this project on it", instanceName(s), instanceName(s)+"-pg", t.Locator))
	}
	return out, nil
}

func (p aws) Destroy(ctx context.Context, s *Project, t *project.Target) error {
	if p.remote(s.Creds) {
		if err := p.destroyEntry(ctx, s, t); err != nil {
			return err
		}
	}
	url, err := p.adminURL(ctx, s, t.Name)
	if err != nil {
		// If a previous destroy already deleted the RDS instance and removed
		// aws-pg.url (e.g. before DropFiles failed), confirm the instance is
		// gone so retries stay idempotent.
		if p.remote(s.Creds) && s.Creds.Lookup(t.Name, KeyPGURL) == "" {
			if a, cerr := p.cli(ctx, s, t.Name); cerr == nil {
				if derr := a.run(ctx, nil, "rds", "describe-db-instances", "--db-instance-identifier", instanceName(s)); awsGone(derr) {
					return nil
				}
			}
		}
		return err
	}
	if err := backend.DropPGDatabase(ctx, url, t.Locator); err != nil {
		return err
	}
	// The role's grants lived in the database, so it can go now.
	if err := backend.DropPGRole(ctx, url, backend.EntryRoleName(t.Locator)); err != nil {
		return err
	}
	if p.remote(s.Creds) && s.Creds.Lookup(t.Name, KeyPGURL) == "" {
		return p.destroyServerIfEmpty(ctx, s, t, url)
	}
	return nil
}

func (aws) SwitchRoute(context.Context, *Project, *project.Target) error { return ErrNotBuiltIn }
