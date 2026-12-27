package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// App is the compiled cloud.ts.
type App struct {
	Auth string `json:"auth"`
	// Signup is SignupOpen when anyone who receives mail at an address may
	// sign in with it, and empty when only members of the members file may.
	Signup      string       `json:"signup,omitempty"`
	Collections []Collection `json:"collections"`
	// Site is the static site the entry serves outside /api, if any.
	Site *Site `json:"site,omitempty"`
	// Origins are the web origins, other than the entry's own, whose pages
	// may call the API from a browser.
	Origins []string `json:"origins,omitempty"`
}

// SignupOpen is App.Signup of an app anyone may join.
const SignupOpen = "open"

// OpenSignup reports whether an address that is in no members file may sign
// in, and becomes a member by doing so.
func (a *App) OpenSignup() bool { return a.Signup == SignupOpen }

// Site is a directory of files the entry serves as they are.
type Site struct {
	Dir string `json:"dir"` // relative to the project, slash-separated
}

// Collection is one owner-scoped table.
type Collection struct {
	Name    string  `json:"name"`
	Access  string  `json:"access"`  // "owner"
	Enforce string  `json:"enforce"` // "app" (trusted API layer may enforce) or "database" (needs RLS)
	Fields  []Field `json:"fields"`
	// Storage is set when the records describe files (storage() in cloud.ts).
	Storage *Storage `json:"storage,omitempty"`
	Pos     Pos      `json:"-"`
}

// Field is a user-visible column. System columns are not listed here.
type Field struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // "string" | "boolean"
	Trim    bool   `json:"trim,omitempty"`
	Min     int    `json:"min,omitempty"`
	Max     int    `json:"max,omitempty"`
	Default *bool  `json:"default,omitempty"` // boolean only
	Pos     Pos    `json:"-"`
}

// SystemColumns exist on every collection and are never client-writable.
var SystemColumns = []string{"id", "owner_id", "request_id", "request_hash", "created_at", "updated_at"}

// ReservedCollections are API routes that a collection name would shadow.
var ReservedCollections = []string{"session", "auth", "health", "site"}

var identRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Digest is a stable hash of the data model, used to bind plans and history.
// The site is left out: its files are deployed, not migrated, and adding one
// to an app does not change what its databases hold. So are the origins:
// they are a setting of the entry, as are the limits of a storage: files that
// are already there stay when the limits change.
// So is who may join, which decides who gets a row, not what a row is.
func (a *App) Digest() string {
	data := *a
	data.Site = nil
	data.Origins = nil
	data.Signup = ""
	data.Collections = slices.Clone(a.Collections)
	for i := range data.Collections {
		if data.Collections[i].Storage != nil {
			data.Collections[i].Storage = &Storage{}
		}
	}
	b, _ := json.Marshal(&data)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Collection returns the named collection or nil.
func (a *App) Collection(name string) *Collection {
	for i := range a.Collections {
		if a.Collections[i].Name == name {
			return &a.Collections[i]
		}
	}
	return nil
}

// Field returns the named field or nil.
func (c *Collection) Field(name string) *Field {
	for i := range c.Fields {
		if c.Fields[i].Name == name {
			return &c.Fields[i]
		}
	}
	return nil
}

// LoadFile parses cloud.ts at path.
func LoadFile(path string) (*App, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, string(b))
}

// Parse compiles restricted cloud.ts source.
func Parse(file, src string) (*App, error) {
	toks, err := lex(file, src)
	if err != nil {
		return nil, err
	}
	p := &parser{file: file, toks: toks}
	root, err := p.parseFile()
	if err != nil {
		return nil, err
	}
	c := &compiler{file: file}
	return c.app(root)
}

type compiler struct{ file string }

func (c *compiler) errf(pos Pos, f string, a ...any) error {
	return &SyntaxError{File: c.file, Pos: pos, Msg: fmt.Sprintf(f, a...)}
}

func (c *compiler) app(n *node) (*App, error) {
	root, steps, ok := flatten(n)
	if !ok || root.name != "app" || len(steps) != 1 || steps[0].name != "" || len(steps[0].args) != 1 || steps[0].args[0].kind != nObject {
		return nil, c.errf(n.pos, "export default must be app({ ... })")
	}
	out := &App{}
	for _, pr := range steps[0].args[0].props {
		if pr.key == "auth" {
			a, signup, err := c.auth(pr.val)
			if err != nil {
				return nil, err
			}
			out.Auth, out.Signup = a, signup
			continue
		}
		if pr.key == "site" {
			s, err := c.site(pr.val)
			if err != nil {
				return nil, err
			}
			out.Site = s
			continue
		}
		if pr.key == "origins" {
			o, err := c.origins(pr.val)
			if err != nil {
				return nil, err
			}
			out.Origins = o
			continue
		}
		col, err := c.collection(pr.key, pr.pos, pr.val)
		if err != nil {
			return nil, err
		}
		out.Collections = append(out.Collections, *col)
	}
	if out.Auth == "" {
		return nil, c.errf(n.pos, "app() needs auth, e.g. auth: auth.emailOTP()")
	}
	if len(out.Collections) == 0 && out.Site == nil {
		return nil, c.errf(n.pos, "app() declares no collections and no site")
	}
	if out.Collections == nil {
		out.Collections = []Collection{}
	}
	return out, nil
}

func (c *compiler) site(n *node) (*Site, error) {
	root, steps, ok := flatten(n)
	if !ok || root.name != "site" || len(steps) != 1 || steps[0].name != "static" || !steps[0].call ||
		len(steps[0].args) != 1 || steps[0].args[0].kind != nString {
		return nil, c.errf(n.pos, "site must be site.static('<directory>')")
	}
	dir := steps[0].args[0].str
	if dir == "" || strings.HasPrefix(dir, "/") || strings.ContainsAny(dir, `\:`) || path.Clean(dir) != dir || dir == "." || dir == ".." || strings.HasPrefix(dir, "../") {
		return nil, c.errf(steps[0].args[0].pos, "site directory %q must be a plain path inside the project, such as 'dist'", dir)
	}
	return &Site{Dir: dir}, nil
}

// MaxOrigins bounds the list: an entry compares each request against it.
const MaxOrigins = 20

func (c *compiler) origins(n *node) ([]string, error) {
	if n.kind != nArray {
		return nil, c.errf(n.pos, "origins must be a list of web origins, such as ['https://app.example.com']")
	}
	if len(n.args) > MaxOrigins {
		return nil, c.errf(n.pos, "origins lists %d entries; at most %d", len(n.args), MaxOrigins)
	}
	var out []string
	seen := map[string]bool{}
	for _, a := range n.args {
		if a.kind != nString {
			return nil, c.errf(a.pos, "an origin is a string, such as 'https://app.example.com'")
		}
		if err := CheckOrigin(a.str); err != nil {
			return nil, c.errf(a.pos, "origin %q: %v", a.str, err)
		}
		if seen[a.str] {
			return nil, c.errf(a.pos, "origin %q is listed twice", a.str)
		}
		seen[a.str] = true
		out = append(out, a.str)
	}
	return out, nil
}

// CheckOrigin says why s is not an origin as a browser sends it in the
// Origin header: scheme, host and a port that is not the scheme's default,
// in lowercase, with nothing after. Plain http is for this machine only.
func CheckOrigin(s string) error {
	if strings.Contains(s, "*") {
		return errors.New("no wildcards: name each origin, so that a page you do not run cannot call the API from its visitors' browsers")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("write it as https://host or https://host:port")
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(s, "?") || strings.HasSuffix(s, "#") {
		return errors.New("an origin is scheme, host and port only: nothing after the host, not even a /")
	}
	if s != strings.ToLower(s) {
		return errors.New("write it in lowercase, as a browser sends it")
	}
	if u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return errors.New("write it as https://host or https://host:port")
	}
	if p := u.Port(); (u.Scheme == "https" && p == "443") || (u.Scheme == "http" && p == "80") {
		return fmt.Errorf("leave out :%s: a browser does not send the default port", p)
	}
	if h := u.Hostname(); u.Scheme == "http" && h != "localhost" && h != "127.0.0.1" && h != "::1" {
		return errors.New("plain http is allowed for localhost only; use https")
	}
	return nil
}

func (c *compiler) auth(n *node) (method, signup string, err error) {
	root, steps, ok := flatten(n)
	if !ok || root.name != "auth" || len(steps) != 1 || !steps[0].call || len(steps[0].args) > 1 {
		return "", "", c.errf(n.pos, "auth must be auth.emailOTP() or auth.emailOTP({ signup: 'open' })")
	}
	if steps[0].name != "emailOTP" {
		return "", "", c.errf(steps[0].pos, "unknown auth method %q; supported: emailOTP", steps[0].name)
	}
	if len(steps[0].args) == 1 {
		opts := steps[0].args[0]
		if opts.kind != nObject {
			return "", "", c.errf(opts.pos, "emailOTP() options must be an object literal")
		}
		for _, op := range opts.props {
			if op.key != "signup" || op.val.kind != nString || (op.val.str != "members" && op.val.str != SignupOpen) {
				return "", "", c.errf(op.pos, "emailOTP() accepts only { signup: 'members' | 'open' }")
			}
			if op.val.str == SignupOpen {
				signup = SignupOpen
			} else {
				signup = ""
			}
		}
	}
	return "email_otp", signup, nil
}

func (c *compiler) collection(name string, pos Pos, n *node) (*Collection, error) {
	if !identRe.MatchString(name) {
		return nil, c.errf(pos, "collection name %q must match %s", name, identRe)
	}
	for _, r := range ReservedCollections {
		if name == r {
			return nil, c.errf(pos, "collection name %q is reserved: /api/%s is a built-in route", name, name)
		}
	}
	root, steps, ok := flatten(n)
	if ok && root.name == "storage" && len(steps) > 0 {
		return c.storage(name, pos, steps)
	}
	if !ok || root.name != "collection" || len(steps) == 0 || steps[0].name != "" || len(steps[0].args) != 1 || steps[0].args[0].kind != nObject {
		return nil, c.errf(n.pos, "%s must be collection({ ...fields }) or storage({ ... })", name)
	}
	col := &Collection{Name: name, Access: "owner", Enforce: "app", Pos: pos}
	for _, pr := range steps[0].args[0].props {
		f, err := c.field(pr.key, pr.pos, pr.val)
		if err != nil {
			return nil, err
		}
		col.Fields = append(col.Fields, *f)
	}
	if len(col.Fields) == 0 {
		return nil, c.errf(pos, "collection %s has no fields", name)
	}
	accessSet := false
	for _, s := range steps[1:] {
		if !s.call {
			return nil, c.errf(s.pos, "expected a call, found .%s", s.name)
		}
		switch s.name {
		case "owner":
			if accessSet {
				return nil, c.errf(s.pos, "access declared twice")
			}
			accessSet = true
			if len(s.args) > 1 {
				return nil, c.errf(s.pos, "owner() takes at most one options object")
			}
			if len(s.args) == 1 {
				if s.args[0].kind != nObject {
					return nil, c.errf(s.args[0].pos, "owner() options must be an object literal")
				}
				for _, op := range s.args[0].props {
					if op.key != "enforce" || op.val.kind != nString || (op.val.str != "app" && op.val.str != "database") {
						return nil, c.errf(op.pos, "owner() accepts only { enforce: 'app' | 'database' }")
					}
					col.Enforce = op.val.str
				}
			}
		case "publicRead", "authenticated", "serverOnly":
			return nil, c.errf(s.pos, "access policy %q is reserved and not implemented; only owner() is available", s.name)
		default:
			return nil, c.errf(s.pos, "unknown collection option %q", s.name)
		}
	}
	return col, nil
}

func (c *compiler) field(name string, pos Pos, n *node) (*Field, error) {
	if !identRe.MatchString(name) {
		return nil, c.errf(pos, "field name %q must match %s", name, identRe)
	}
	for _, s := range SystemColumns {
		if name == s {
			return nil, c.errf(pos, "field name %q is a system column", name)
		}
	}
	root, steps, ok := flatten(n)
	if !ok || root.name != "field" || len(steps) == 0 || !steps[0].call {
		return nil, c.errf(n.pos, "field %s must be field.string() or field.boolean()", name)
	}
	f := &Field{Name: name, Pos: pos}
	first := steps[0]
	switch first.name {
	case "string":
		if len(first.args) != 0 {
			return nil, c.errf(first.pos, "field.string() takes no arguments")
		}
		f.Type = "string"
		f.Min = 0
	case "boolean":
		f.Type = "boolean"
		def := false
		if len(first.args) > 1 || (len(first.args) == 1 && first.args[0].kind != nBool) {
			return nil, c.errf(first.pos, "field.boolean(default) takes one boolean literal")
		}
		if len(first.args) == 1 {
			def = first.args[0].b
		}
		f.Default = &def
	default:
		return nil, c.errf(first.pos, "unknown field type %q; supported: string, boolean", first.name)
	}
	for _, s := range steps[1:] {
		if !s.call {
			return nil, c.errf(s.pos, "expected a call, found .%s", s.name)
		}
		if f.Type != "string" {
			return nil, c.errf(s.pos, "%s() is not valid on %s fields", s.name, f.Type)
		}
		intArg := func() (int, error) {
			if len(s.args) != 1 || s.args[0].kind != nNumber {
				return 0, c.errf(s.pos, "%s() takes one integer literal", s.name)
			}
			return s.args[0].num, nil
		}
		switch s.name {
		case "trim":
			if len(s.args) != 0 {
				return nil, c.errf(s.pos, "trim() takes no arguments")
			}
			f.Trim = true
		case "min":
			v, err := intArg()
			if err != nil {
				return nil, err
			}
			f.Min = v
		case "max":
			v, err := intArg()
			if err != nil {
				return nil, err
			}
			f.Max = v
		default:
			return nil, c.errf(s.pos, "unknown string option %q", s.name)
		}
	}
	if f.Type == "string" {
		if f.Max == 0 {
			return nil, c.errf(pos, "string field %s needs .max(n); unbounded text is not portable", name)
		}
		if f.Max > 10000 {
			return nil, c.errf(pos, "string field %s: max %d exceeds 10000", name, f.Max)
		}
		if f.Min > f.Max {
			return nil, c.errf(pos, "string field %s: min > max", name)
		}
	}
	return f, nil
}
