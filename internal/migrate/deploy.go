package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nshc/internal/backend"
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
		"generated/cf/wrangler.jsonc":            gen.Wrangler(filepath.Base(absDir(dir)), filepath.Base(absDir(dir))+"-db", siteDirOf(p)),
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
func (e *Env) Deploy(ctx context.Context, kind string) error {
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
		return fmt.Errorf("target %s cannot run this app; nothing was created", kind)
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
	if active != nil && active.Kind != kind {
		return fmt.Errorf("the write end is %s (%s); move it with `nshc migrate --to %s`", active.Name, active.Kind, kind)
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
			return fmt.Errorf("%w\n%s keeps its model; nothing was changed", err, active.Name)
		}
	}

	if prov.Real(e.Creds) {
		e.printf("%s\n", prov.RealNote())
	} else {
		e.printf("LOCAL SIMULATION — no cloud account is used\n")
	}
	var t project.Target
	if active == nil {
		e.row("Target", "%s  %s  · new", e.S.NextName(prov.NamePrefix()), e.label(kind))
	} else {
		t = *active
		e.row("Target", "%s  %s  · update", t.Name, e.label(kind))
	}
	e.row("Allow", "%s", strings.Join(e.P.Members.Emails(), ", "))
	e.row("Access", "members only · owner-scoped records")
	if e.P.App.Site != nil {
		e.row("Site", "%s · %d files · sha256:%s · public", e.P.App.Site.Dir, siteFiles, siteDigest[:12])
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
	t.Status = "active"
	t.SourceDigest = digest
	t.ModelDigest = e.P.App.Digest()
	if active == nil {
		*e.S.Target(t.Name) = t
	} else {
		*active = t
	}
	e.S.Active = t.Name
	if err := e.save(); err != nil {
		return err
	}
	// The database is ready and recorded. Now the entry, if the adapter
	// deploys it; a failure from here on is repaired by running deploy again.
	t2 := e.S.Target(t.Name)
	origin, err := prov.DeployEntry(ctx, e.site(), t2)
	switch {
	case errors.Is(err, provider.ErrNotBuiltIn):
		e.row("Ready", "%s", t2.URL())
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
		e.row("Ready", "%s", t2.URL())
	default:
		return fmt.Errorf("%s answers at %s, but the public address was not pointed at it: %w", t2.Name, origin, err)
	}
	return nil
}
