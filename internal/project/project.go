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
	"syscall"

	"nshc/internal/model"
)

//go:embed template/*
var tmpl embed.FS

// SourceFiles are hashed for the "zero code change" check (RFC §01).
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
		files[out] = strings.NewReplacer("__NAME__", name, "__ID__", id, "__API_HOST__", apiHost).Replace(string(b))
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
	Status       string `json:"status"`          // preparing | active | retained | isolated | destroyed (the record stays, so the name is never reused)
	SourceDigest string `json:"source_digest"`
	ModelDigest  string `json:"model_digest"`
	// SiteDigest is the site the target's entry was last given
	// (Project.SiteDigest), "" for an app without one.
	SiteDigest string `json:"site_digest,omitempty"`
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
	if err := os.MkdirAll(filepath.Join(f.Dir, ".nshc"), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	tmp := statePath(f.Dir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, statePath(f.Dir))
}

// Lock creates <Dir>/.nshc/lock, which holds the owner's process id. A lock
// whose process is gone is taken over. It covers this machine only, and on
// Windows, where a process cannot be probed this way, every existing lock
// counts as abandoned.
func (f FileStore) Lock(what string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(f.Dir, ".nshc"), 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(f.Dir, ".nshc", "lock")
	for range 2 {
		fh, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(fh, "%d %s\n", os.Getpid(), what)
			if err := fh.Close(); err != nil {
				return nil, err
			}
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		b, _ := os.ReadFile(path)
		var pid int
		var held string
		_, _ = fmt.Sscanf(string(b), "%d %s", &pid, &held)
		if pid > 0 && pid != os.Getpid() && processAlive(pid) {
			return nil, fmt.Errorf("another nshc (process %d, %s) is changing this project; wait for it to finish", pid, held)
		}
		if pid == os.Getpid() {
			return nil, fmt.Errorf("this process already holds the project lock (%s)", held)
		}
		_ = os.Remove(path) // abandoned
	}
	return nil, fmt.Errorf("could not take %s", path)
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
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
