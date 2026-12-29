// Package provider holds the adapters: one per kind of target (cf, aws, and
// later a hosted kind). Everything that depends on which cloud a target runs
// on goes through a Provider, so the migration protocol in internal/migrate
// names no cloud.
package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/model"
	"nshc/internal/project"
)

// Credentials answers what an adapter needs to reach a target: tokens,
// account ids, database URLs and the switches that turn real clouds on.
// target is the target's name, or "" before it has one; an implementation
// may answer differently per target (a hosted control plane hands out one
// short-lived credential per migration).
type Credentials interface {
	Lookup(target, key string) string
}

// Keys an adapter may ask for. EnvCredentials reads the environment
// variables of the same names.
const (
	KeyCFRemote      = "NSHC_CF_REMOTE"        // "1": cf targets are real D1 databases
	KeyCFToken       = "CLOUDFLARE_API_TOKEN"  // Cloudflare API token
	KeyCFAccount     = "CLOUDFLARE_ACCOUNT_ID" // Cloudflare account
	KeyCFAPI         = "NSHC_D1_API"           // API origin override (tests)
	KeyPGURL         = "NSHC_PG_URL"           // admin URL of the PostgreSQL server for aws/postgres and docker targets
	KeyMailFrom      = "NSHC_MAIL_FROM"        // sender of sign-in codes, on a domain the cloud may send from
	KeyAWSRemote     = "NSHC_AWS_REMOTE"       // "1": aws targets are in the account of the aws CLI: a database and a Lambda
	KeyAWSRegion     = "NSHC_AWS_REGION"       // their region; default: the aws CLI's own
	KeyMailRegion    = "NSHC_MAIL_REGION"      // region of the SES sender, when it is not the target's
	KeySMTPURL       = "NSHC_SMTP_URL"         // docker targets: where sign-in codes are sent, smtp[s]://user:password@host:port
	KeyClientIP      = "NSHC_CLIENT_IP_HEADER" // aws and docker targets behind a proxy: the header in which it names the caller, overwriting what the caller sent
	KeyDockerPublish = "NSHC_DOCKER_PUBLISH"   // docker targets: host address the entry is published at (default 127.0.0.1 and a free port)
	KeyDockerOrigin  = "NSHC_DOCKER_ORIGIN"    // docker targets: origin where that address is reached from here (default http://127.0.0.1:<port>)
)

// EnvCredentials takes every answer from the process environment, the same
// for all targets, except that under `go test` the switches that turn real
// clouds on read as unset.
type EnvCredentials struct{}

func (EnvCredentials) Lookup(_, key string) string {
	// A test never makes cloud resources because the shell that ran it had
	// a switch set: on 2026-12-23 a test run with NSHC_AWS_REMOTE=1 in its
	// environment created two RDS instances. Tests that want a real cloud
	// pass their own Credentials.
	if testing.Testing() && (key == KeyAWSRemote || key == KeyCFRemote) {
		return ""
	}
	return os.Getenv(key)
}

// Project is the project a Provider works on.
type Project struct {
	Dir   string // project directory
	Slug  string // the project's name in lowercase letters, digits and underscores
	App   *model.App
	Creds Credentials
	Log   func(string)
	// SiteDir is the absolute directory of the app's site, "" without one.
	SiteDir string
	// Endpoint is the app's public origin (https://todo.example.com), "" if
	// it has none. SwitchRoute points its hostname at a target's entry.
	Endpoint string
	// Confirm asks the operator before an adapter replaces something it did
	// not create, such as a DNS record. It answers no when nobody can be asked.
	Confirm func(question string) bool
}

// ErrNotBuiltIn is what DeployEntry and SwitchRoute return when the adapter
// leaves the step to the operator (--entry-cmd, --switch-cmd, or by hand).
var ErrNotBuiltIn = errors.New("not built into this adapter")

// Provider is the adapter of one kind of target.
type Provider interface {
	// Kind is the value of Target.Kind: a platform, or a platform and a
	// database on it (see Resolve for what --target takes).
	Kind() string
	// NamePrefix starts the names of this kind's targets (prefix-NN).
	NamePrefix() string
	// IdentityKind names the identity namespace of this kind's databases
	// (Identity.Provider, backend.Kind). Two kinds on the same underlying
	// cloud share it, so a move between them needs no new identities.
	IdentityKind() string
	// Caps is what the adapter has passed contract tests for.
	Caps() model.CapSet
	// Real says whether targets of this kind are, with these credentials,
	// resources in a cloud account, as opposed to local stand-ins.
	Real(c Credentials) bool
	// Label names what a target of this kind is in this process.
	Label(c Credentials) string
	// RealNote is the line printed before a deploy to a real account.
	RealNote(c Credentials) string
	// Allocate creates what a new target named name needs before it can be
	// opened, and returns its locator.
	Allocate(ctx context.Context, s *Project, name string) (locator string, err error)
	// Open connects to a target's database with the privileged role.
	Open(ctx context.Context, s *Project, t *project.Target) (backend.Backend, error)
	// PlanBlockers lists reasons this kind cannot take a snapshot of the
	// given size.
	PlanBlockers(snapshotBytes int) []string
	// DeployEntry deploys the target's entry and returns the origin where
	// it answers directly, or ErrNotBuiltIn.
	DeployEntry(ctx context.Context, s *Project, t *project.Target) (origin string, err error)
	// SwitchRoute points the app's public address at the target's entry, or
	// returns ErrNotBuiltIn.
	SwitchRoute(ctx context.Context, s *Project, t *project.Target) error
	// Resources names, one per line, what Destroy would delete, and after
	// "kept: " what belongs to the target but is the operator's to remove.
	Resources(ctx context.Context, s *Project, t *project.Target) ([]string, error)
	// Destroy deletes the target's database and what the adapter deployed
	// for it. Something already gone is not an error. It refuses while the
	// target's entry still serves the app's public address.
	Destroy(ctx context.Context, s *Project, t *project.Target) error
}

var registry = map[string]Provider{}

// Register adds an adapter. It is called from init functions.
func Register(p Provider) {
	if _, dup := registry[p.Kind()]; dup {
		panic("provider: " + p.Kind() + " registered twice")
	}
	registry[p.Kind()] = p
}

// Kinds lists the registered kinds, sorted.
func Kinds() []string {
	var out []string
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Get returns the adapter of kind.
func Get(kind string) (Provider, error) {
	if p, ok := registry[kind]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("unknown target kind %q (known: %s)", kind, strings.Join(Written(), ", "))
}

// Check lists what app needs that the given kinds cannot do.
func Check(app *model.App, kinds []string) ([]model.Blocker, error) {
	for _, k := range kinds {
		if _, err := Get(k); err != nil {
			return nil, err
		}
	}
	return app.Check(kinds, func(kind string) (model.CapSet, bool) {
		p, ok := registry[kind]
		if !ok {
			return model.CapSet{}, false
		}
		return p.Caps(), true
	})
}

// preferred is the order a first deploy without --target tries the kinds in:
// the cheapest to run first. Kinds registered beyond these follow, sorted.
var preferred = []string{"cf", backend.DynamoKind, kindPostgres, "docker"}

// Order lists the registered kinds in order of preference, then the rest,
// sorted.
func Order() []string {
	var order []string
	for _, k := range preferred {
		if _, ok := registry[k]; ok {
			order = append(order, k)
		}
	}
	for _, k := range Kinds() {
		if !slices.Contains(order, k) {
			order = append(order, k)
		}
	}
	return order
}

// Default picks the kind for a first deploy that names none: the first, in
// order of preference, that can run everything app declares. So cloud.ts
// decides: an app that asks the database to enforce ownership does not land
// on a kind without row-level security. passed lists the kinds it skipped,
// with the reason for each.
func Default(app *model.App) (kind string, passed []model.Blocker, err error) {
	for _, k := range Order() {
		bl, err := Check(app, []string{k})
		if err != nil {
			return "", nil, err
		}
		if len(bl) == 0 {
			return k, passed, nil
		}
		passed = append(passed, bl...)
	}
	return "", passed, errors.New("no kind of target can run everything cloud.ts declares; `nshc check` lists what is missing")
}

// AnyReal says whether any registered kind is a real cloud with c.
func AnyReal(c Credentials) bool {
	for _, p := range registry {
		if p.Real(c) {
			return true
		}
	}
	return false
}
