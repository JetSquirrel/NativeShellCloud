package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nshc/internal/gen"
	"nshc/internal/project"
)

// workerName is the Worker of one target. Each target has its own, so the
// entry of a target under preparation never replaces the one in service.
func workerName(s *Project, t *project.Target) string {
	return strings.ReplaceAll("nshc-"+s.Slug+"-"+t.Name, "_", "-")
}

var workersDevRe = regexp.MustCompile(`https://[a-z0-9.-]+\.workers\.dev`)

// DeployEntry uploads the generated Worker, bound to the target's D1
// database, together with the app's site if it has one, and returns the
// Worker's workers.dev origin. It does not touch the app's public address.
// Stand-in targets have no Worker to deploy.
func (p cf) DeployEntry(ctx context.Context, s *Project, t *project.Target) (string, error) {
	db, ok := strings.CutPrefix(t.Locator, "d1:")
	if !ok {
		return "", ErrNotBuiltIn
	}
	name := workerName(s, t)
	work, err := os.MkdirTemp("", "nshc-worker-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	if err := os.WriteFile(filepath.Join(work, "worker.ts"), []byte(gen.Worker(s.App)), 0o644); err != nil {
		return "", err
	}
	conf := map[string]any{
		"name": name, "main": "worker.ts", "compatibility_date": "2026-12-01", "workers_dev": true,
		"d1_databases": []map[string]string{{"binding": "DB", "database_name": name, "database_id": db}},
	}
	vars := map[string]string{"APP_NAME": s.Slug}
	if from := s.Creds.Lookup(t.Name, KeyMailFrom); from != "" {
		vars["MAIL_FROM"] = from
		conf["send_email"] = []map[string]string{{"name": "EMAIL"}}
	}
	conf["vars"] = vars
	if bucket, ok := strings.CutPrefix(t.Files, filesR2+":"); ok {
		conf["r2_buckets"] = []map[string]string{{"binding": "FILES", "bucket_name": bucket}}
	}
	if s.SiteDir != "" {
		// Cloudflare would serve dot files too. The upload is a copy without
		// them, so both clouds serve the same set (project.SiteDigest).
		if err := os.CopyFS(filepath.Join(work, "site"), noDotFS{os.DirFS(s.SiteDir)}); err != nil {
			return "", fmt.Errorf("copy site: %w", err)
		}
		// Files are served without running the Worker; everything else, /api
		// included, reaches it. A miss gets the nearest 404.html.
		conf["assets"] = map[string]string{"directory": "site", "binding": "ASSETS", "not_found_handling": "404-page"}
	}
	cj, _ := json.MarshalIndent(conf, "", "  ")
	if err := os.WriteFile(filepath.Join(work, "wrangler.json"), cj, 0o644); err != nil {
		return "", err
	}
	c := exec.CommandContext(ctx, "npx", "--yes", "wrangler@4", "deploy", "--config", "wrangler.json")
	c.Dir = work
	c.Env = withEnv(os.Environ(), map[string]string{
		KeyCFToken:   s.Creds.Lookup(t.Name, KeyCFToken),
		KeyCFAccount: s.Creds.Lookup(t.Name, KeyCFAccount),
	})
	out, err := c.CombinedOutput()
	if err != nil {
		tail := strings.TrimSpace(string(out))
		if len(tail) > 1500 {
			tail = "…" + tail[len(tail)-1500:]
		}
		return "", fmt.Errorf("wrangler deploy %s: %v\n%s", name, err, tail)
	}
	origin := workersDevRe.FindString(string(out))
	if origin == "" {
		return "", fmt.Errorf("wrangler deployed %s but printed no workers.dev address", name)
	}
	s.Log("Worker " + name + " deployed")
	return origin, nil
}

// withEnv returns base with any keys in overrides replaced (without duplicates).
func withEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, e := range base {
		k, _, ok := strings.Cut(e, "=")
		if ok {
			if _, over := overrides[k]; over {
				continue
			}
		}
		out = append(out, e)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

// noDotFS hides files and directories whose name starts with a dot.
type noDotFS struct{ fs.FS }

func (n noDotFS) ReadDir(name string) ([]fs.DirEntry, error) {
	all, err := fs.ReadDir(n.FS, name)
	if err != nil {
		return nil, err
	}
	var out []fs.DirEntry
	for _, e := range all {
		if !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e)
		}
	}
	return out, nil
}

type cfError struct {
	status int
	msg    string
}

func (e *cfError) Error() string { return e.msg }

// gone says whether err means the thing asked for does not exist.
func gone(err error) bool {
	var ce *cfError
	return errors.As(err, &ce) && ce.status == http.StatusNotFound
}

func (p cf) api(s *Project, t *project.Target) (cfAPI, string) {
	return cfAPI{origin: p.config(s.Creds, t.Name, "").Origin(), token: s.Creds.Lookup(t.Name, KeyCFToken)}, s.Creds.Lookup(t.Name, KeyCFAccount)
}

func (p cf) Resources(_ context.Context, s *Project, t *project.Target) ([]string, error) {
	db, real := strings.CutPrefix(t.Locator, "d1:")
	if !real {
		return []string{"the local database file " + filepath.Join(s.Dir, t.Locator)}, nil
	}
	return []string{
		"D1 database " + db + " in the Cloudflare account",
		"Worker " + workerName(s, t) + ", if nshc deployed it",
		"kept: a Worker deployed for it under another name (scripts/cf-worker-deploy.sh)",
	}, nil
}

func (p cf) Destroy(ctx context.Context, s *Project, t *project.Target) error {
	db, real := strings.CutPrefix(t.Locator, "d1:")
	if !real {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(filepath.Join(s.Dir, t.Locator) + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	api, account := p.api(s, t)
	escAcct := url.PathEscape(account)
	name := workerName(s, t)
	var domains []struct {
		Hostname string `json:"hostname"`
	}
	if err := api.call(ctx, "GET", "/accounts/"+escAcct+"/workers/domains?service="+url.QueryEscape(name), nil, &domains); err != nil {
		return err
	}
	if len(domains) > 0 {
		return fmt.Errorf("Worker %s still serves %s; point that address elsewhere first", name, domains[0].Hostname)
	}
	// The Worker first: it is bound to the database.
	if err := api.call(ctx, "DELETE", "/accounts/"+escAcct+"/workers/scripts/"+url.PathEscape(name), nil, nil); err != nil && !gone(err) {
		return err
	}
	if err := api.call(ctx, "DELETE", "/accounts/"+escAcct+"/d1/database/"+url.PathEscape(db), nil, nil); err != nil && !gone(err) {
		return err
	}
	return nil
}

var cfHTTPClient = &http.Client{Timeout: 60 * time.Second}

type cfAPI struct {
	origin, token string
}

func (a cfAPI) call(ctx context.Context, method, path string, body, result any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.origin+"/client/v4"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := cfHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var env struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&env); err != nil || !env.Success {
		msg := fmt.Sprintf("HTTP %d", res.StatusCode)
		if len(env.Errors) > 0 {
			msg = fmt.Sprintf("%s (code %d)", env.Errors[0].Message, env.Errors[0].Code)
		}
		return &cfError{status: res.StatusCode, msg: fmt.Sprintf("cloudflare %s %s: %s", method, path, msg)}
	}
	if result != nil {
		return json.Unmarshal(env.Result, result)
	}
	return nil
}

// SwitchRoute makes the app's public hostname a custom domain of the
// target's Worker. A hostname that is already a custom domain of another
// Worker moves over in one call. A DNS record somebody else put there (the
// address of the other cloud, after a migration back) has to go first:
// Cloudflare does not attach a custom domain over one. The operator is
// asked before it is deleted, and between the two calls the hostname does
// not resolve to an entry.
func (p cf) SwitchRoute(ctx context.Context, s *Project, t *project.Target) error {
	if _, ok := strings.CutPrefix(t.Locator, "d1:"); !ok {
		return ErrNotBuiltIn
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.HasSuffix(u.Hostname(), ".workers.dev") {
		return ErrNotBuiltIn // no public address of the operator's to point
	}
	api, account := p.api(s, t)
	return attachDomain(ctx, api, account, u.Hostname(), workerName(s, t), true, s.Confirm)
}

// attachDomain makes host a custom domain of the Worker name. One that is
// another Worker's moves over with takeOver, and is left alone without.
func attachDomain(ctx context.Context, api cfAPI, account, host, name string, takeOver bool, confirm func(string) bool) error {
	// The zone is the longest suffix of the hostname the account has.
	var zoneID string
	labels := strings.Split(host, ".")
	for i := 0; i < len(labels)-1 && zoneID == ""; i++ {
		var zones []struct {
			ID string `json:"id"`
		}
		if err := api.call(ctx, "GET", "/zones?name="+url.QueryEscape(strings.Join(labels[i:], ".")), nil, &zones); err != nil {
			return err
		}
		if len(zones) == 1 {
			zoneID = zones[0].ID
		}
	}
	if zoneID == "" {
		return fmt.Errorf("no zone for %s in this Cloudflare account", host)
	}
	var domains []struct {
		Hostname string `json:"hostname"`
		Service  string `json:"service"`
	}
	if err := api.call(ctx, "GET", "/accounts/"+account+"/workers/domains?hostname="+url.QueryEscape(host), nil, &domains); err != nil {
		return err
	}
	attached := false
	for _, d := range domains {
		if d.Hostname == host {
			if d.Service == name {
				return nil // already there
			}
			if !takeOver {
				return fmt.Errorf("%s is the address of Worker %s; it was left alone. Choose a hostname of its own", host, d.Service)
			}
			attached = true
		}
	}
	if !attached {
		var recs []struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if err := api.call(ctx, "GET", "/zones/"+zoneID+"/dns_records?name="+url.QueryEscape(host), nil, &recs); err != nil {
			return err
		}
		var conflicts []struct {
			ID      string
			Type    string
			Content string
		}
		for _, r := range recs {
			if r.Type == "CNAME" || r.Type == "A" || r.Type == "AAAA" {
				conflicts = append(conflicts, struct {
					ID      string
					Type    string
					Content string
				}{r.ID, r.Type, r.Content})
			}
		}
		if len(conflicts) > 0 {
			var question string
			if len(conflicts) == 1 {
				r := conflicts[0]
				question = fmt.Sprintf("%s has a %s record pointing to %s. Delete it and point %s at Worker %s?", host, r.Type, r.Content, host, name)
			} else {
				var parts []string
				for _, r := range conflicts {
					parts = append(parts, r.Type+" -> "+r.Content)
				}
				question = fmt.Sprintf("%s has %d DNS records (%s). Delete them and point %s at Worker %s?", host, len(conflicts), strings.Join(parts, ", "), host, name)
			}
			if confirm == nil || !confirm(question) {
				r := conflicts[0]
				return fmt.Errorf("%s still has a %s record pointing to %s; it was left alone", host, r.Type, r.Content)
			}
			for _, r := range conflicts {
				if err := api.call(ctx, "DELETE", "/zones/"+zoneID+"/dns_records/"+r.ID, nil, nil); err != nil {
					return err
				}
			}
		}
	}
	err := api.call(ctx, "PUT", "/accounts/"+account+"/workers/domains", map[string]any{
		"hostname": host, "service": name, "zone_id": zoneID, "environment": "production", "override_existing_origin": true,
	}, nil)
	if err != nil {
		return errors.Join(err, fmt.Errorf("%s is not attached to Worker %s", host, name))
	}
	return nil
}
