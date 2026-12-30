// Package migrate implements deploy and the migration protocol against the
// backends: Plan, Prepare, Freeze, Copy, Verify, Switch, Retain. At most one
// end takes writes at any time. The write state in each database decides, not
// the local record of it, and once the target may have taken writes the source
// is never reopened. It names no cloud: what differs between kinds of target
// is behind internal/provider.
package migrate

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/project"
	"nshc/internal/provider"
)

// Env carries everything a command needs.
type Env struct {
	Dir         string
	MembersPath string
	P           *project.Project
	S           *project.State
	// Store is where S is kept and where the project's change lock lives.
	Store project.StateStore
	// Creds answers the adapters' questions about accounts and secrets.
	Creds provider.Credentials
	Out   io.Writer
	In    *bufio.Reader
	Yes   bool // skip confirmations
	// Entry is the origin of the deployed entry (Worker or function) of the
	// target this command creates. Empty for local stand-ins.
	Entry string
}

// NewEnv loads the project in dir.
func NewEnv(dir, membersPath string) (*Env, error) {
	p, err := project.Load(dir, membersPath)
	if err != nil {
		return nil, err
	}
	store := project.FileStore{Dir: dir}
	s, err := store.Load()
	if err != nil {
		return nil, err
	}
	if membersPath == "" {
		membersPath = filepath.Join(dir, project.MembersFile)
	}
	return &Env{Dir: dir, MembersPath: membersPath, P: p, S: s, Store: store, Creds: provider.EnvCredentials{},
		Out: os.Stdout, In: bufio.NewReader(os.Stdin)}, nil
}

func (e *Env) printf(f string, a ...any) { fmt.Fprintf(e.Out, f, a...) }

// row prints an aligned "Label  value" line.
func (e *Env) row(label, f string, a ...any) {
	e.printf("%-12s %s\n", label, fmt.Sprintf(f, a...))
}

func (e *Env) confirm(q string) bool {
	if e.Yes {
		e.printf("%s [y/N] y (--yes)\n", q)
		return true
	}
	e.printf("%s [y/N] ", q)
	line, _ := e.In.ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y")
}

// Confirm asks the operator; Yes answers for them, and nobody there is a no.
func (e *Env) Confirm(q string) bool { return e.confirm(q) }

// Slug is the project's name as the names of cloud resources carry it.
func (e *Env) Slug() string { return e.site().Slug }

// save writes S to the store.
func (e *Env) save() error { return e.Store.Save(e.S) }

// lock takes the project's change lock and reads the state again, so the
// command works on what the last holder left, not on what NewEnv saw.
func (e *Env) lock(what string) (func(), error) {
	unlock, err := e.Store.Lock(what)
	if err != nil {
		return nil, err
	}
	s, err := e.Store.Load()
	if err != nil {
		unlock()
		return nil, err
	}
	e.S = s
	return unlock, nil
}

var nonWord = regexp.MustCompile(`[^a-z0-9]+`)

// site describes the project to an adapter.
func (e *Env) site() *provider.Project {
	abs, _ := filepath.Abs(e.Dir)
	siteDir := e.P.SiteDir()
	if siteDir != "" {
		siteDir, _ = filepath.Abs(siteDir)
	}
	slug := strings.Trim(nonWord.ReplaceAllString(strings.ToLower(filepath.Base(abs)), "_"), "_")
	if slug == "" {
		slug = "app"
	}
	return &provider.Project{
		SiteDir: siteDir, Endpoint: e.S.Endpoint, Confirm: e.confirm,
		Dir:   e.Dir,
		Slug:  slug,
		App:   e.P.App,
		Creds: e.Creds,
		Log:   func(s string) { e.printf("· %s\n", s) },
	}
}

// Open connects to a target's database through its adapter.
func (e *Env) Open(ctx context.Context, t *project.Target) (backend.Backend, error) {
	if t.Status == "destroyed" {
		return nil, fmt.Errorf("%s was destroyed", t.Name)
	}
	p, err := provider.Get(t.Kind)
	if err != nil {
		return nil, err
	}
	if t.Where != "" {
		switch real := p.Real(e.Creds); {
		case t.Where == "local" && real:
			return nil, fmt.Errorf("%s is a stand-in on this machine, and here %s targets are real (%s)", t.Name, t.Kind, p.Label(e.Creds))
		case t.Where == "cloud" && !real:
			return nil, fmt.Errorf("%s was made in a cloud account, and here %s targets are stand-ins (%s); set what it was deployed with (docs/real-cloud.md)", t.Name, t.Kind, p.Label(e.Creds))
		}
	}
	return p.Open(ctx, e.site(), t)
}

// NewTarget allocates a target record (not yet saved). The adapter creates
// whatever the record's locator has to name, such as a D1 database.
func (e *Env) NewTarget(ctx context.Context, kind string) (project.Target, error) {
	p, err := provider.Get(kind)
	if err != nil {
		return project.Target{}, err
	}
	name := e.S.NextName(p.NamePrefix())
	loc, err := p.Allocate(ctx, e.site(), name)
	if err != nil {
		return project.Target{}, err
	}
	where := "local"
	if p.Real(e.Creds) {
		where = "cloud"
	}
	return project.Target{Name: name, Kind: kind, Locator: loc, Entry: e.Entry, Status: "preparing", ModelDigest: e.P.App.Digest(), Where: where}, nil
}

// Label says what a target kind really is in this process: a stand-in or a
// real database.
func (e *Env) Label(kind string) string { return e.label(kind) }

func (e *Env) label(kind string) string {
	p, err := provider.Get(kind)
	if err != nil {
		return kind
	}
	return p.Label(e.Creds)
}

// SyncMembers diffs cloud.members.json against b and applies it.
// Disabling anyone needs a separate confirmation.
func (e *Env) SyncMembers(ctx context.Context, b backend.Backend) error {
	d, err := b.PlanMembers(ctx, e.P.Members.Emails())
	if err != nil {
		return err
	}
	if d.Empty() {
		return nil
	}
	for _, x := range d.Invite {
		e.row("Invite", "%s", x)
	}
	for _, x := range d.Reactivate {
		e.row("Reactivate", "%s", x)
	}
	for _, x := range d.Disable {
		e.row("Disable", "%s  (loses access immediately)", x)
	}
	if len(d.Disable) > 0 && !e.confirm("Disable the members above?") {
		return fmt.Errorf("member sync cancelled; nothing changed")
	}
	return b.ApplyMembers(ctx, d)
}
