// Package project loads an nshc project directory and its local state.
package project

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"nshc/internal/model"
)

//go:embed template/*
var tmpl embed.FS

// SourceFiles are hashed to show that a migration changes no source file.
var SourceFiles = []string{"App.tsx", "cloud.ts", "nsh.json", "tsconfig.json", "nshc.lock"}

// MembersFile is the committed access-control list.
const MembersFile = "cloud.members.json"

// Member is one allowed person.
type Member struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

// Members is cloud.members.json.
type Members struct {
	Version int      `json:"version"`
	Members []Member `json:"members"`
}

// Emails returns lowercased emails.
func (m *Members) Emails() []string {
	var out []string
	for _, x := range m.Members {
		out = append(out, strings.ToLower(x.Email))
	}
	return out
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// Project is a loaded project directory.
type Project struct {
	Dir     string
	App     *model.App
	Members *Members
}

// Init writes the Todo template into dir. It refuses to overwrite files.
func Init(dir, owner, apiHost string) error {
	if !emailRe.MatchString(owner) {
		return fmt.Errorf("--owner %q is not an email address", owner)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := filepath.Base(dir)
	if abs, err := filepath.Abs(dir); err == nil {
		name = filepath.Base(abs)
	}
	files := map[string]string{}
	entries, _ := tmpl.ReadDir("template")
	for _, e := range entries {
		b, _ := tmpl.ReadFile("template/" + e.Name())
		out := e.Name()
		if out == "gitignore" {
			out = ".gitignore"
		}
		id := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				return r
			}
			return -1
		}, strings.ToLower(name))
		if id == "" || (id[0] >= '0' && id[0] <= '9') {
			id = "app" + id
		}
		jsonStr := func(s string) string {
			jb, _ := json.Marshal(s)
			return string(jb[1 : len(jb)-1])
		}
		if out == "nsh.json" {
			files[out] = strings.NewReplacer("__NAME__", jsonStr(name), "__ID__", jsonStr(id), "__API_HOST__", jsonStr(apiHost)).Replace(string(b))
		} else {
			files[out] = strings.NewReplacer("__NAME__", name, "__ID__", id, "__API_HOST__", apiHost).Replace(string(b))
		}
	}
	mb, _ := json.MarshalIndent(Members{Version: 1, Members: []Member{{Email: strings.ToLower(owner), Role: "owner"}}}, "", "  ")
	files[MembersFile] = string(mb) + "\n"
	var clash []string
	for f := range files {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			clash = append(clash, f)
		}
	}
	if len(clash) > 0 {
		sort.Strings(clash)
		return fmt.Errorf("refusing to overwrite existing files: %s", strings.Join(clash, ", "))
	}
	for f, c := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// IsNshApp says whether dir holds an nsh app: it has an nsh.json.
func IsNshApp(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "nsh.json"))
	return err == nil && st.Mode().IsRegular()
}

// HasCloud says whether dir is an nshc project: it has a cloud.ts.
func HasCloud(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "cloud.ts"))
	return err == nil && st.Mode().IsRegular()
}

// Reaches says whether the nsh app in dir may call host: its manifest lists
// it, by name or by a pattern (capabilities.network.hosts), or has a rule of
// its own that names the domain (network.http). A directory without a
// manifest holds no app to limit.
func Reaches(dir, host string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "nsh.json"))
	if err != nil {
		return true
	}
	var m struct {
		Capabilities struct {
			Network struct {
				Hosts []string        `json:"hosts"`
				HTTP  json.RawMessage `json:"http"`
			} `json:"network"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return true // not this check's to report
	}
	host = strings.ToLower(host)
	for _, h := range m.Capabilities.Network.Hosts {
		h = strings.ToLower(h)
		if h == "*" || h == host || strings.HasPrefix(h, "*.") && strings.HasSuffix(host, h[1:]) {
			return true
		}
	}
	labels := strings.Split(host, ".")
	return len(labels) > 1 && strings.Contains(string(m.Capabilities.Network.HTTP), strings.Join(labels[len(labels)-2:], "."))
}

// Adopt gives an nsh app that already exists in dir a backend: it writes
// cloud.ts, the members file and nshc.lock, and adds nshc's directories to
// .gitignore. It writes none of the app's own files (App.tsx, nsh.json,
// tsconfig.json) and refuses to overwrite the ones it does write.
//
// allowed says whether nsh.json already lets the app reach apiHost
// (capabilities.network.hosts); the app's manifest is the developer's to edit.
func Adopt(dir, owner, apiHost string) (allowed bool, err error) {
	if !emailRe.MatchString(owner) {
		return false, fmt.Errorf("--owner %q is not an email address", owner)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "nsh.json"))
	if err != nil {
		return false, err
	}
	var manifest struct {
		Capabilities struct {
			Network struct {
				Hosts []string `json:"hosts"`
			} `json:"network"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return false, fmt.Errorf("nsh.json: %w", err)
	}
	for _, h := range manifest.Capabilities.Network.Hosts {
		allowed = allowed || strings.EqualFold(h, apiHost)
	}
	lock, err := tmpl.ReadFile("template/nshc.lock")
	if err != nil {
		return false, err
	}
	mb, _ := json.MarshalIndent(Members{Version: 1, Members: []Member{{Email: strings.ToLower(owner), Role: "owner"}}}, "", "  ")
	files := map[string]string{
		// A starter, not the app's model: the developer replaces the
		// collection before the first deploy, while nothing holds it yet.
		"cloud.ts": "import { app, auth, collection, field } from 'nsh-cloud'\n\n" +
			"// Members sign in with a code sent to their mailbox. Each collection is one\n" +
			"// kind of record, and .owner() lets a member see only their own. `notes` is\n" +
			"// a starter: replace it with what the app stores before the first deploy.\n" +
			"export default app({\n  auth: auth.emailOTP(),\n" +
			"  notes: collection({\n    text: field.string().max(2000),\n    pinned: field.boolean(false)\n  }).owner()\n})\n",
		"nshc.lock": string(lock),
		MembersFile: string(mb) + "\n",
	}
	var clash []string
	for f := range files {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			clash = append(clash, f)
		}
	}
	if len(clash) > 0 {
		sort.Strings(clash)
		return false, fmt.Errorf("refusing to overwrite existing files: %s", strings.Join(clash, ", "))
	}
	for f, c := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
			return false, err
		}
	}
	// .gitignore is the developer's file: lines are added, none changed.
	ignore := filepath.Join(dir, ".gitignore")
	have, err := os.ReadFile(ignore)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	listed := map[string]bool{}
	for _, l := range strings.Split(string(have), "\n") {
		listed[strings.TrimSuffix(strings.TrimSpace(l), "/")] = true
	}
	add := ""
	for _, l := range []string{"generated/", ".nshc/"} {
		if !listed[strings.TrimSuffix(l, "/")] {
			add += l + "\n"
		}
	}
	if add != "" {
		if len(have) > 0 && !strings.HasSuffix(string(have), "\n") {
			add = "\n" + add
		}
		if err := os.WriteFile(ignore, append(have, add...), 0o644); err != nil {
			return false, err
		}
	}
	return allowed, nil
}

// InitSite writes a project that is a static site and nothing else: sign-in
// is declared, because every app has it, but there are no collections.
func InitSite(dir, owner string) error {
	if !emailRe.MatchString(owner) {
		return fmt.Errorf("--owner %q is not an email address", owner)
	}
	name := filepath.Base(dir)
	if abs, err := filepath.Abs(dir); err == nil {
		name = filepath.Base(abs)
	}
	title := html.EscapeString(name)
	mb, _ := json.MarshalIndent(Members{Version: 1, Members: []Member{{Email: strings.ToLower(owner), Role: "owner"}}}, "", "  ")
	files := map[string]string{
		"cloud.ts": "import { app, auth, site } from 'nsh-cloud'\n\n" +
			"// The files in site/ are served as they are. Add collections here when the\n" +
			"// site needs data: collection({ ... }).owner()\n" +
			"export default app({\n  auth: auth.emailOTP(),\n  site: site.static('site')\n})\n",
		MembersFile:       string(mb) + "\n",
		".gitignore":      "generated/\n.nshc/\n",
		"site/index.html": "<!doctype html>\n<html lang=\"en\">\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>" + title + "</title>\n<h1>" + title + "</h1>\n<p>Edit <code>site/index.html</code>, then run <code>nshc deploy</code> again.</p>\n</html>\n",
		"site/404.html":   "<!doctype html>\n<html lang=\"en\">\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>Not found</title>\n<h1>Not found</h1>\n<p><a href=\"/\">Home</a></p>\n</html>\n",
	}
	var clash []string
	for f := range files {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			clash = append(clash, f)
		}
	}
	if len(clash) > 0 {
		sort.Strings(clash)
		return fmt.Errorf("refusing to overwrite existing files: %s", strings.Join(clash, ", "))
	}
	for f, c := range files {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Load reads cloud.ts and the members file. membersPath may be empty.
func Load(dir, membersPath string) (*Project, error) {
	app, err := model.LoadFile(filepath.Join(dir, "cloud.ts"))
	if err != nil {
		return nil, err
	}
	if membersPath == "" {
		membersPath = filepath.Join(dir, MembersFile)
	}
	m, err := LoadMembers(membersPath)
	if err != nil {
		return nil, err
	}
	return &Project{Dir: dir, App: app, Members: m}, nil
}

// LoadMembers reads and validates a members file.
func LoadMembers(path string) (*Members, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: the member list. `nshc members add <email> --role owner` creates it", err)
	}
	if err != nil {
		return nil, err
	}
	var m Members
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if m.Version != 1 {
		return nil, fmt.Errorf("%s: unsupported version %d", path, m.Version)
	}
	seen := map[string]bool{}
	owners := 0
	for _, x := range m.Members {
		e := strings.ToLower(x.Email)
		if !emailRe.MatchString(e) {
			return nil, fmt.Errorf("%s: %q is not an email", path, x.Email)
		}
		if seen[e] {
			return nil, fmt.Errorf("%s: duplicate member %s", path, e)
		}
		seen[e] = true
		switch x.Role {
		case "owner":
			owners++
		case "member":
		default:
			return nil, fmt.Errorf("%s: role %q must be owner or member", path, x.Role)
		}
	}
	if owners == 0 {
		return nil, fmt.Errorf("%s: needs at least one owner", path)
	}
	return &m, nil
}

// SaveMembers writes the members file.
func SaveMembers(path string, m *Members) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// SourceDigest hashes the business source files byte for byte. cloud.ts must
// exist. A project that is only a site has none of the others; a file that
// is absent is hashed as absent, so removing one still changes the digest.
func SourceDigest(dir string) (string, error) {
	h := sha256.New()
	for _, f := range SourceFiles {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if errors.Is(err, os.ErrNotExist) && f != "cloud.ts" {
			fmt.Fprintf(h, "%s\x00absent\x00", f)
			continue
		}
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", f, len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SiteDir is where the files of the app's site are, or "" without a site.
func (p *Project) SiteDir() string {
	if p.App.Site == nil {
		return ""
	}
	return filepath.Join(p.Dir, filepath.FromSlash(p.App.Site.Dir))
}

// SiteDigest hashes the site's files, names and bytes, and counts them. It
// skips what the entries never serve: names that start with a dot. A site
// must have an index.html.
func (p *Project) SiteDigest() (digest string, files int, err error) {
	root := p.SiteDir()
	if root == "" {
		return "", 0, nil
	}
	if st, err := os.Stat(filepath.Join(root, "index.html")); err != nil || !st.Mode().IsRegular() {
		return "", 0, fmt.Errorf("site directory %s has no index.html; build the site first", root)
	}
	h := sha256.New()
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") && path != root {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			if d.IsDir() {
				return nil
			}
			return fmt.Errorf("site file %s is not a regular file", path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		fmt.Fprintf(h, "%s\x00%d\x00", filepath.ToSlash(rel), len(b))
		h.Write(b)
		files++
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), files, nil
}

// ---- local state (.nshc/state.json; not committed) ----

// Target is one provisioned environment.
type Target struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`            // the adapter that runs it (internal/provider), e.g. cf, aws; never read from Name
	Locator      string `json:"locator"`         // sqlite path, "d1:<database id>", or postgres database
	Entry        string `json:"entry,omitempty"` // the deployed entry's origin, when there is one
	Status       string `json:"status"`          // preparing | active | preview | retained | isolated | destroyed (the record stays, so the name is never reused)
	SourceDigest string `json:"source_digest"`
	ModelDigest  string `json:"model_digest"`
	// SiteDigest is the site the target's entry was last given
	// (Project.SiteDigest), "" for an app without one.
	SiteDigest string `json:"site_digest,omitempty"`
	// Files is where the content of the app's storages is, "" for an app
	// without one: "dir:<path>", "s3:<region>/<bucket>" or "r2:<bucket>".
	Files string `json:"files,omitempty"`
	// Preview is the label of a preview target (status preview), and
	// Created when it was first deployed, in Unix seconds.
	Preview string `json:"preview,omitempty"`
	Created int64  `json:"created,omitempty"`
	// Where says what the target was made as: "local", a stand-in on this
	// machine, or "cloud", resources in an account. Which of the two a
	// command would reach depends on the environment it runs in, so deploy
	// compares. "" on records written before this was kept.
	Where string `json:"where,omitempty"`
}

// URL is the simulated entry for a target (served by `nshc serve`).
func (t Target) URL() string {
	if t.Entry != "" {
		return t.Entry
	}
	return "http://127.0.0.1:8787/t/" + t.Name + "/"
}

// Migration is one migrate run.
type Migration struct {
	ID       string            `json:"id"`
	From     string            `json:"from"`
	To       string            `json:"to"`
	Phase    string            `json:"phase"`
	Records  int               `json:"records"`
	Links    map[string]string `json:"links,omitempty"` // email -> target subject
	Error    string            `json:"error,omitempty"`
	Started  int64             `json:"started"`
	Finished int64             `json:"finished,omitempty"`
}

// State is .nshc/state.json.
type State struct {
	Active string `json:"active"`
	// Endpoint is the API origin compiled into generated/cloud.ts, e.g.
	// https://todo.example.com. Empty means same origin (web builds only).
	Endpoint   string      `json:"endpoint,omitempty"`
	Targets    []Target    `json:"targets"`
	Migrations []Migration `json:"migrations"`
	// Watch is what `nshc watch enable` made in an AWS account, nil when
	// nothing of it is left. It costs money for as long as it is there.
	Watch *Watch `json:"watch,omitempty"`
}

// Watch is the app's uptime check in the cloud (internal/watch).
type Watch struct {
	Name    string  `json:"name"` // of the canary; the rest is named after it
	URL     string  `json:"url"`
	Email   string  `json:"email"`
	Account string  `json:"account"`
	Region  string  `json:"region"`
	Minutes int     `json:"minutes"`         // between two runs
	Monthly float64 `json:"monthly"`         // the estimate it was made with, in USD
	Created int64   `json:"created"`         // Unix seconds
	Until   int64   `json:"until,omitempty"` // when it stops by itself, 0 for never
	// Status is "creating" from before the first thing is made, then "on",
	// and "removing" from before the first thing is deleted.
	Status string `json:"status"`
}

// StateStore keeps a project's State and the lock that lets one command at
// a time change it. FileStore keeps both on this machine; a hosted control
// plane would keep them where every operator of the project sees them.
type StateStore interface {
	Load() (*State, error)
	Save(*State) error
	// Lock takes the project's change lock for the command named what, or
	// says who holds it. The returned function gives the lock back.
	Lock(what string) (unlock func(), err error)
}

// FileStore is the StateStore in <Dir>/.nshc (not committed).
type FileStore struct{ Dir string }

func statePath(dir string) string { return filepath.Join(dir, ".nshc", "state.json") }

// Load returns the state, or an empty one.
func (f FileStore) Load() (*State, error) {
	b, err := os.ReadFile(statePath(f.Dir))
	if errors.Is(err, os.ErrNotExist) {
		return &State{}, nil
	}
	if err != nil {
		return nil, err
	}
	var s State
	return &s, json.Unmarshal(b, &s)
}

// Save writes the state atomically.
func (f FileStore) Save(s *State) error {
	if err := os.MkdirAll(filepath.Join(f.Dir, ".nshc"), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	tmp := statePath(f.Dir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, statePath(f.Dir))
}

var (
	heldLocksMu sync.Mutex
	heldLocks   = map[string]string{}
)

// Lock takes an OS-level exclusive lock on <Dir>/.nshc/lock and records the
// owner's process id and action. The kernel releases the lock automatically if
// the holder exits or crashes, avoiding PID-file unlink races.
func (f FileStore) Lock(what string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(f.Dir, ".nshc"), 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(f.Dir, ".nshc", "lock")
	key, err := filepath.Abs(path)
	if err != nil {
		key = filepath.Clean(path)
	}
	heldLocksMu.Lock()
	if held, ok := heldLocks[key]; ok {
		heldLocksMu.Unlock()
		return nil, fmt.Errorf("this process already holds the project lock (%s)", held)
	}
	heldLocks[key] = what
	heldLocksMu.Unlock()
	releaseKey := func() {
		heldLocksMu.Lock()
		delete(heldLocks, key)
		heldLocksMu.Unlock()
	}

	fh, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		releaseKey()
		return nil, err
	}
	locked, err := tryLockFile(fh)
	if err != nil {
		_ = fh.Close()
		releaseKey()
		return nil, err
	}
	if !locked {
		b, _ := os.ReadFile(path)
		_ = fh.Close()
		releaseKey()
		var pid int
		var held string
		_, _ = fmt.Sscanf(string(b), "%d %s", &pid, &held)
		if pid > 0 {
			return nil, fmt.Errorf("another nshc (process %d, %s) is changing this project; wait for it to finish", pid, held)
		}
		return nil, fmt.Errorf("another nshc is changing this project; wait for it to finish")
	}
	// Also honor an existing live PID recorded without an OS lock (e.g. from an older nshc).
	if b, rerr := os.ReadFile(path); rerr == nil && len(b) > 0 {
		var pid int
		var held string
		_, _ = fmt.Sscanf(string(b), "%d %s", &pid, &held)
		if pid > 0 && pid != os.Getpid() && processAlive(pid) {
			unlockFile(fh)
			_ = fh.Close()
			releaseKey()
			return nil, fmt.Errorf("another nshc (process %d, %s) is changing this project; wait for it to finish", pid, held)
		}
	}
	if err := fh.Truncate(0); err == nil {
		_, _ = fh.Seek(0, 0)
		_, _ = fmt.Fprintf(fh, "%d %s\n", os.Getpid(), what)
		_ = fh.Sync()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = fh.Truncate(0)
			unlockFile(fh)
			_ = fh.Close()
			releaseKey()
		})
	}, nil
}

// LoadState reads the state kept in dir's FileStore.
func LoadState(dir string) (*State, error) { return FileStore{dir}.Load() }

// Save writes the state to dir's FileStore.
func (s *State) Save(dir string) error { return FileStore{dir}.Save(s) }

// Target returns the named target or nil.
func (s *State) Target(name string) *Target {
	for i := range s.Targets {
		if s.Targets[i].Name == name {
			return &s.Targets[i]
		}
	}
	return nil
}

// Preview returns the preview target with that label, or nil. A destroyed
// one no longer holds its label.
func (s *State) Preview(label string) *Target {
	for i := range s.Targets {
		if s.Targets[i].Status == "preview" && s.Targets[i].Preview == label {
			return &s.Targets[i]
		}
	}
	return nil
}

// ActiveTarget returns the current write end or nil.
func (s *State) ActiveTarget() *Target { return s.Target(s.Active) }

// NextName returns prefix-NN with the lowest number above every name of
// that form in use, so a name is never given twice. The prefix is the
// adapter's choice; nothing reads a target's kind back out of its name.
func (s *State) NextName(prefix string) string {
	n := 0
	for _, t := range s.Targets {
		var k int
		if rest, ok := strings.CutPrefix(t.Name, prefix+"-"); ok {
			if _, err := fmt.Sscanf(rest, "%d", &k); err == nil && fmt.Sprintf("%02d", k) == rest && k > n {
				n = k
			}
		}
	}
	return fmt.Sprintf("%s-%02d", prefix, n+1)
}

// OpenMigration returns the last migration that has not finished.
func (s *State) OpenMigration() *Migration {
	for i := len(s.Migrations) - 1; i >= 0; i-- {
		m := &s.Migrations[i]
		if m.Phase != "done" && m.Phase != "aborted" {
			return m
		}
	}
	return nil
}
