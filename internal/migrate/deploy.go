package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nshc/internal/backend"
	"nshc/internal/files"
	"nshc/internal/gen"
	"nshc/internal/model"
	"nshc/internal/project"
	"nshc/internal/provider"
)

// Generate writes generated/ artifacts for both targets and the client.
func Generate(dir string, p *project.Project) ([]string, error) {
	st, err := project.LoadState(dir)
	if err != nil {
		return nil, err
	}
	files := map[string]string{
		"generated/cloud.ts":                     gen.Client(p.App, st.Endpoint),
		"generated/nsh-cloud.d.ts":               gen.Decls,
		"generated/model.json":                   mustJSON(p.App),
		"generated/cf/schema.sql":                gen.D1Schema(p.App, "open"),
		"generated/cf/worker.ts":                 gen.Worker(p.App),
		"generated/cf/wrangler.jsonc":            gen.Wrangler(filepath.Base(absDir(dir)), filepath.Base(absDir(dir))+"-db", siteDirOf(p), len(p.App.Storages()) > 0),
		"generated/aws/migrations/0001_init.sql": gen.PGMigration(p.App, "open"),
	}
	var out []string
	for f, c := range files {
		path := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(c), 0o644); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	// Immutable model history (committed): one file per model digest.
	hist := filepath.Join(dir, "cloud", "history", p.App.Digest()[:16]+".json")
	if _, err := os.Stat(hist); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(hist), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(hist, []byte(mustJSON(p.App)), 0o644); err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(dir, hist)
		if err != nil {
			rel = hist
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out, nil
}

// loadHistory reads the model with the given digest from cloud/history.
func loadHistory(dir, digest string) (*model.App, error) {
	if len(digest) < 16 {
		return nil, fmt.Errorf("no model digest on record")
	}
	b, err := os.ReadFile(filepath.Join(dir, "cloud", "history", digest[:16]+".json"))
	if err != nil {
		return nil, fmt.Errorf("%w (cloud/history is part of the project and belongs in version control)", err)
	}
	var app model.App
	if err := json.Unmarshal(b, &app); err != nil {
		return nil, err
	}
	if app.Digest() != digest {
		return nil, fmt.Errorf("cloud/history/%s.json does not hash to the digest on record", digest[:16])
	}
	return &app, nil
}

func siteDirOf(p *project.Project) string {
	if p.App.Site == nil {
		return ""
	}
	return p.App.Site.Dir
}

func absDir(d string) string {
	a, err := filepath.Abs(d)
	if err != nil {
		return d
	}
	return a
}

// Deploy creates or updates the active target of the given kind.
func (e *Env) Deploy(ctx context.Context, kind string) error { return e.deploy(ctx, kind, "") }

// DeployPreview creates or updates the preview target labelled label: a
// target with its own database and entry that is never the write end. It
// starts empty, takes the members of the members file, and neither the
// app's public address nor a migration ever points at it. One label names
// one preview; deploying it again updates that one.
func (e *Env) DeployPreview(ctx context.Context, kind, label string) error {
	if !previewLabel.MatchString(label) {
		return fmt.Errorf("preview label %q: use letters, digits and . _ / -, at most 64, starting with a letter or digit", label)
	}
	return e.deploy(ctx, kind, label)
}

// DevLabel is the label of the preview that `nshc dev` keeps: the project's
// stand-in on this machine. No label a person can give collides with it.
const DevLabel = "@dev"

// DeployDev creates or updates the dev stand-in. It is a preview, so the
// write end's database and record are not opened, and it is refused when
// targets of this kind are resources in a cloud account here.
func (e *Env) DeployDev(ctx context.Context, kind string) error {
	prov, err := provider.Get(kind)
	if err != nil {
		return err
	}
	if prov.Real(e.Creds) {
		return fmt.Errorf("the dev stand-in is local, and %s targets are real here: %s", kind, prov.Label(e.Creds))
	}
	return e.deploy(ctx, kind, DevLabel)
}

var previewLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$`)

// deploy is Deploy for preview == "" and DeployPreview otherwise. In the
// body, active is the target being created or updated: the write end, or
// the preview with that label.
func (e *Env) deploy(ctx context.Context, kind, preview string) error {
	prov, err := provider.Get(kind)
	if err != nil {
		return err
	}
	unlock, err := e.lock("deploy")
	if err != nil {
		return err
	}
	defer unlock()
	if blockers, err := provider.Check(e.P.App, []string{kind}); err != nil {
		return err
	} else if len(blockers) > 0 {
		for _, b := range blockers {
			e.printf("✗ %s\n", b)
		}
		return fmt.Errorf("target %s cannot run this app; nothing was created", provider.Spelling(kind))
	}
	digest, err := project.SourceDigest(e.Dir)
	if err != nil {
		return err
	}
	siteDigest, siteFiles, err := e.P.SiteDigest()
	if err != nil {
		return err
	}
	active := e.S.ActiveTarget()
	if preview == "" {
		if m := e.S.OpenMigration(); m != nil {
			return fmt.Errorf("unfinished migration %s (%s -> %s, phase %s); run `nshc migrate --abort` first", m.ID, m.From, m.To, m.Phase)
		}
	}
	if preview != "" {
		active = e.S.Preview(preview)
		if active != nil && active.Kind != kind {
			return fmt.Errorf("preview %s is %s (%s); use another label, or `nshc destroy %s` and deploy it again", preview, active.Name, provider.Spelling(active.Kind), active.Name)
		}
	} else if active != nil && active.Kind != kind {
		return fmt.Errorf("the write end is %s (%s); move it with `nshc migrate --to %s`", active.Name, provider.Spelling(active.Kind), provider.Spelling(kind))
	}
	// A record made as a stand-in names a file or a local database, and one
	// made in an account names resources there. Run where the other is in
	// reach, this command would update the wrong one under the right name.
	if active != nil && active.Where != "" {
		switch real := prov.Real(e.Creds); {
		case active.Where == "local" && real:
			return fmt.Errorf("%s is a stand-in on this machine, and here %s targets are real (%s). A stand-in does not become a real target: destroy it (`nshc destroy %s`, with --write-end if it is the write end) and deploy again, or run without the switch", active.Name, kind, prov.Label(e.Creds), active.Name)
		case active.Where == "cloud" && !real:
			return fmt.Errorf("%s was made in a cloud account, and here %s targets are stand-ins (%s). Set what the target was deployed with (docs/real-cloud.md); nothing was changed", active.Name, kind, prov.Label(e.Creds))
		}
	}
	// A changed model may only add to the deployed one. What the target runs
	// is in the committed history, under the digest recorded at its deploy.
	var oldModel *model.App
	var changes []model.Change
	if active != nil && active.ModelDigest != e.P.App.Digest() {
		if oldModel, err = loadHistory(e.Dir, active.ModelDigest); err != nil {
			return fmt.Errorf("cloud.ts changed since %s was deployed, and the model it runs cannot be read: %w", active.Name, err)
		}
		if changes, err = model.Evolution(oldModel, e.P.App); err != nil {
			if preview != "" {
				return fmt.Errorf("%w\n%s keeps its model; nothing was changed. A preview holds no data worth keeping: `nshc destroy %s`, then deploy it again", err, active.Name, active.Name)
			}
			return fmt.Errorf("%w\n%s keeps its model; nothing was changed", err, active.Name)
		}
	}

	if prov.Real(e.Creds) {
		e.printf("%s\n", prov.RealNote(e.Creds))
		// Before the first thing is made in an account, see that the rest
		// can be made too: a database that took minutes is a poor place to
		// learn that the function after it is not allowed.
		if pr, ok := prov.(provider.Preparer); ok && active == nil {
			if miss := pr.Ready(ctx, e.Creds).Missing(e.P.App); len(miss) > 0 {
				for _, m := range miss {
					e.printf("✗ %s: %s\n", m.Name, m.Detail)
				}
				return fmt.Errorf("the account is not ready for a %s target; `nshc setup %s` says what to ask for. Nothing was created", provider.Spelling(kind), provider.Spelling(kind))
			}
		}
	} else {
		e.printf("LOCAL SIMULATION — no cloud account is used\n")
	}
	var t project.Target
	what := ""
	switch preview {
	case "":
	case DevLabel:
		what = " dev stand-in"
	default:
		what = " preview " + preview
	}
	if active == nil {
		e.row("Target", "%s  %s  · new%s", e.S.NextName(prov.NamePrefix()), e.label(kind), what)
	} else {
		t = *active
		e.row("Target", "%s  %s  · update%s", t.Name, e.label(kind), what)
	}
	if preview != "" {
		if w := e.S.ActiveTarget(); w != nil {
			e.row("Write end", "%s  · not touched", w.Name)
		}
	}
	if e.P.App.OpenSignup() {
		e.row("Allow", "anyone who receives mail at an address (signup: 'open') · %s invited", strings.Join(e.P.Members.Emails(), ", "))
		e.row("Access", "signed-in people only · owner-scoped records")
	} else {
		e.row("Allow", "%s", strings.Join(e.P.Members.Emails(), ", "))
		e.row("Access", "members only · owner-scoped records")
	}
	if e.P.App.Site != nil {
		e.row("Site", "%s · %d files · sha256:%s · public", e.P.App.Site.Dir, siteFiles, siteDigest[:12])
	}
	if o := e.P.App.Origins; len(o) > 0 {
		e.row("Origins", "%s · their pages may call the API from a browser", strings.Join(o, ", "))
	}
	for _, c := range changes {
		e.row("Model", "%s", c)
	}
	if active == nil && !e.confirm("Continue?") {
		return fmt.Errorf("cancelled; nothing was created")
	}
	if len(changes) > 0 && !e.confirm("Add these to "+active.Name+"? An addition cannot be taken back.") {
		return fmt.Errorf("cancelled; nothing was changed")
	}
	if _, err := Generate(e.Dir, e.P); err != nil {
		return err
	}
	if active == nil {
		if t, err = e.NewTarget(ctx, kind); err != nil {
			return err
		}
		e.S.Targets = append(e.S.Targets, t)
		if err := e.save(); err != nil {
			return err
		}
	} else if e.Entry != "" {
		t.Entry = e.Entry
	}
	b, err := e.Open(ctx, &t)
	if err != nil {
		return err
	}
	defer b.Close()
	if oldModel != nil {
		if err := b.Evolve(ctx, oldModel); err != nil {
			return fmt.Errorf("the model of %s was not changed: %w", t.Name, err)
		}
		// Persist the new model digest immediately so a later failure does not
		// re-run non-idempotent ALTER TABLE statements on the next deploy.
		t.ModelDigest = e.P.App.Digest()
		if cur := e.S.Target(t.Name); cur != nil {
			cur.ModelDigest = t.ModelDigest
			if err := e.save(); err != nil {
				return err
			}
		}
		e.printf("✓ Model updated · %d addition(s); existing rows have the defaults\n", len(changes))
	}
	if err := b.Apply(ctx, backend.StateOpen); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	e.printf("✓ Schema applied · write gate open\n")
	if err := e.SyncMembers(ctx, b); err != nil {
		return err
	}
	e.printf("✓ Members synced from %s\n", filepath.Base(e.MembersPath))
	if len(e.P.App.Collections) > 0 {
		if _, err := b.API().List(ctx, nil, e.P.App.Collections[0].Name); err == nil {
			return fmt.Errorf("anonymous list succeeded; refusing to mark %s ready", t.Name)
		}
	} else if err := b.API().SignIn(ctx, nil); err == nil {
		return fmt.Errorf("anonymous sign-in succeeded; refusing to mark %s ready", t.Name)
	}
	e.printf("✓ Anonymous access rejected\n")
	if len(e.P.App.Storages()) > 0 {
		prevFiles := t.Files
		err := provider.EnsureFiles(ctx, e.site(), &t)
		if t.Files != prevFiles {
			if cur := e.S.Target(t.Name); cur != nil {
				cur.Files = t.Files
				_ = e.save()
			}
		}
		if err == nil {
			var store files.Store
			if store, err = e.Files(ctx, &t); err == nil {
				err = provider.ProveFiles(ctx, e.site(), store, backend.NewUUID())
			}
		}
		if err != nil {
			return fmt.Errorf("a place for the files of %s: %w", t.Name, err)
		}
		e.printf("✓ Files kept in %s\n", t.Files)
		if why := e.filesUnreachable(kind); why != "" {
			e.printf("! %s\n", why)
		}
	}
	t.Status = "active"
	if preview != "" {
		t.Status, t.Preview = "preview", preview
		if t.Created == 0 {
			t.Created = time.Now().Unix()
		}
	}
	t.SourceDigest = digest
	t.ModelDigest = e.P.App.Digest()
	if active == nil {
		*e.S.Target(t.Name) = t
	} else {
		*active = t
	}
	if preview == "" {
		e.S.Active = t.Name
	}
	if err := e.save(); err != nil {
		return err
	}
	// The database is ready and recorded. Now the entry, if the adapter
	// deploys it; a failure from here on is repaired by running deploy again.
	t2 := e.S.Target(t.Name)
	origin, err := prov.DeployEntry(ctx, e.site(), t2)
	switch {
	case errors.Is(err, provider.ErrNotBuiltIn):
		e.ready(t2)
		return nil
	case err != nil:
		return fmt.Errorf("%s is ready, but its entry was not deployed: %w", t2.Name, err)
	}
	if e.Entry == "" {
		t2.Entry = origin
	}
	t2.SiteDigest = siteDigest
	if err := e.save(); err != nil {
		return err
	}
	e.printf("✓ Entry deployed · %s\n", origin)
	if err := awaitEntry(ctx, origin, backend.StateOpen, 0); err != nil {
		return err
	}
	e.printf("✓ Entry answers for %s\n", t2.Name)
	// An entry without a sender cannot sign anyone in, and says so only to
	// whoever asks it for a code.
	if e.Creds.Lookup(t2.Name, provider.KeyMailFrom) == "" {
		how := "Set NSHC_MAIL_FROM (docs/real-cloud.md) and deploy again"
		if kind == "docker" || !prov.Real(e.Creds) {
			how += fmt.Sprintf("; until then `nshc serve --target %s --dev-code 123456` signs members in on this machine, on the same database", t2.Name)
		}
		e.row("Sign-in", "no mail is set up: this entry answers 503 mail_not_configured to a request for a code. %s", how)
	}
	if preview != "" {
		// The app's public address stays with the write end.
		e.ready(t2)
		return nil
	}
	switch err := prov.SwitchRoute(ctx, e.site(), t2); {
	case err == nil:
		// A hostname that has just been attached answers with errors from
		// some locations for a while (seen: HTTP 500, code 1104, for under a
		// minute). Ready means it answers steadily.
		if err := awaitEntry(ctx, e.S.Endpoint, backend.StateOpen, 0); err != nil {
			return err
		}
		e.row("Ready", "%s", e.S.Endpoint)
	case errors.Is(err, provider.ErrNotBuiltIn):
		e.ready(t2)
	default:
		return fmt.Errorf("%s answers at %s, but the public address was not pointed at it: %w", t2.Name, origin, err)
	}
	return nil
}

// ready prints where the target answers. A stand-in has no address until
// its entry is run here: the row says how, not a URL nothing listens at.
func (e *Env) ready(t *project.Target) {
	if t.Entry != "" {
		e.row("Ready", "%s", t.URL())
		return
	}
	serve := "nshc serve"
	if t.Name != e.S.Active {
		serve += " --target " + t.Name
	}
	e.row("Ready", "%s · on this machine. `%s` runs its entry at http://127.0.0.1:8787", t.Name, serve)
}
