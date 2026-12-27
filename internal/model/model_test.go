package model

import (
	"fmt"
	"strings"
	"testing"
)

const todoTS = `import { app, auth, collection, field } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),
  todos: collection({
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false)
  }).owner()
})
`

func TestParseTodo(t *testing.T) {
	a, err := Parse("cloud.ts", todoTS)
	if err != nil {
		t.Fatal(err)
	}
	c := a.Collection("todos")
	if a.Auth != "email_otp" || c == nil || c.Enforce != "app" || len(c.Fields) != 2 {
		t.Fatalf("unexpected IR: %+v", a)
	}
	ti := c.Field("title")
	if !ti.Trim || ti.Min != 1 || ti.Max != 200 || ti.Type != "string" {
		t.Fatalf("title: %+v", ti)
	}
	if d := c.Field("done"); d.Type != "boolean" || *d.Default {
		t.Fatalf("done: %+v", d)
	}
}

func TestParseRejectsCode(t *testing.T) {
	cases := map[string]string{
		"arrow function":   strings.Replace(todoTS, "field.boolean(false)", "(() => true)", 1),
		"other import":     strings.Replace(todoTS, "'nsh-cloud'", "'fs'", 1),
		"unknown ident":    strings.Replace(todoTS, "field.boolean(false)", "process.env", 1),
		"template literal": strings.Replace(todoTS, "max(200)", "max(`200`)", 1),
		"system column":    strings.Replace(todoTS, "done:", "owner_id:", 1),
		"unbounded string": strings.Replace(todoTS, ".min(1).max(200)", "", 1),
		"reserved policy":  strings.Replace(todoTS, ".owner()", ".publicRead()", 1),
		"windows drive":    strings.Replace(todoTS, "todos:", "site: site.static('C:/Windows'),\n  todos:", 1),
		"second statement": todoTS + "\nconsole.log(1)\n",
	}
	for name, src := range cases {
		if _, err := Parse("cloud.ts", src); err == nil {
			t.Errorf("%s: accepted", name)
		} else if !strings.HasPrefix(err.Error(), "cloud.ts:") {
			t.Errorf("%s: error lacks position: %v", name, err)
		}
	}
}

func TestCheckDatabaseEnforcementBlocksCF(t *testing.T) {
	a, err := Parse("cloud.ts", strings.Replace(todoTS, ".owner()", ".owner({ enforce: 'database' })", 1))
	if err != nil {
		t.Fatal(err)
	}
	bl, err := a.Check([]string{"cf", "aws"}, func(kind string) (CapSet, bool) {
		set, ok := map[string]CapSet{
			"cf":  {Caps: []string{CapEmailOTP, CapOwnerApp, CapString, CapBoolean}},
			"aws": {Caps: []string{CapEmailOTP, CapOwnerApp, CapOwnerRLS, CapString, CapBoolean}},
		}[kind]
		return set, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bl) != 1 || bl[0].Target != "cf" || bl[0].Cap != CapOwnerRLS {
		t.Fatalf("blockers: %v", bl)
	}
}

func TestNormalizeMatchesJSTrim(t *testing.T) {
	f := &Field{Name: "title", Type: "string", Trim: true, Min: 1, Max: 200}
	cases := map[string]string{
		"\u3000全角空格\u3000": "全角空格",
		"\t\n x \r\n":      "x",
		"\u00a0nbsp\ufeff": "nbsp",
		"\u0085nel\u0085":  "\u0085nel\u0085", // JS trim keeps U+0085
		"a\u3000b":         "a\u3000b",
	}
	for in, want := range cases {
		if got := NormalizeString(f, in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	c := &Collection{Fields: []Field{*f}}
	if _, err := NormalizeFields(c, map[string]any{"title": strings.Repeat("😀", 200)}, false); err != nil {
		t.Errorf("200 emoji must be accepted (code points, not UTF-16): %v", err)
	}
	if _, err := NormalizeFields(c, map[string]any{"title": strings.Repeat("😀", 201)}, false); err == nil {
		t.Error("201 emoji accepted")
	}
	if _, err := NormalizeFields(c, map[string]any{"title": " \u3000\t"}, false); err == nil {
		t.Error("whitespace-only accepted")
	}
}

func TestSignup(t *testing.T) {
	parse := func(auth string) (*App, error) {
		return Parse("cloud.ts", strings.Replace(todoTS, "auth.emailOTP()", auth, 1))
	}
	members, err := parse("auth.emailOTP()")
	if err != nil {
		t.Fatal(err)
	}
	same, err := parse("auth.emailOTP({ signup: 'members' })")
	if err != nil || same.OpenSignup() || members.OpenSignup() {
		t.Fatalf("members is the default: %v", err)
	}
	open, err := parse("auth.emailOTP({ signup: 'open' })")
	if err != nil || !open.OpenSignup() {
		t.Fatalf("signup open: %v", err)
	}
	if open.Digest() != members.Digest() {
		t.Error("who may join is not part of the data model: the digest must not change")
	}
	if _, ok := members.Required()[CapSignup]; ok {
		t.Error("a members-only app must not ask for the sign-up capability")
	}
	bl, err := open.Check([]string{"no"}, func(string) (CapSet, bool) {
		return CapSet{Caps: []string{CapEmailOTP, CapOwnerApp, CapString, CapBoolean}}, true
	})
	if err != nil || len(bl) != 1 || bl[0].Cap != CapSignup {
		t.Errorf("blockers: %v %v", bl, err)
	}
	for _, bad := range []string{"auth.emailOTP({ signup: 'everyone' })", "auth.emailOTP({ signup: true })", "auth.emailOTP({ open: 'open' })", "auth.emailOTP('open')", "auth.emailOTP({}, {})"} {
		if _, err := parse(bad); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

func TestReservedCollectionName(t *testing.T) {
	src := "import { app, auth, collection, field } from 'nsh-cloud'\nexport default app({ auth: auth.emailOTP(), session: collection({ title: field.string().max(10) }).owner() })\n"
	_, err := Parse("cloud.ts", src)
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("collection named session: %v, want a reserved-name error", err)
	}
}

// The Worker test checks the JS implementation against this same value.
func TestRequestHashCanonicalForm(t *testing.T) {
	no := false
	c := &Collection{Fields: []Field{{Name: "title", Type: "string"}, {Name: "done", Type: "boolean", Default: &no}}}
	got := RequestHash(c, map[string]any{"title": "发布第一个 NSH 应用", "done": false})
	// sha256("title:s:12:发布第一个 NSH 应用\n"): done is at its default and has no line.
	const want = "c842764c524871c5d9bbffd663020d3da4d34dd31ea9a54fea38ea70836e1940"
	if got != want {
		t.Fatalf("RequestHash = %s", got)
	}
	// sha256("title:s:12:发布第一个 NSH 应用\ndone:b:true\n")
	if got := RequestHash(c, map[string]any{"title": "发布第一个 NSH 应用", "done": true}); got != "457dae3704cc70f5e1954b5d7fc5deb66b19fc2d4d179e1bb51e1f688622ee5d" {
		t.Fatalf("RequestHash with done = %s", got)
	}
	// A field added later, left at its default, changes no hash.
	grown := &Collection{Fields: append(append([]Field{}, c.Fields...), Field{Name: "note", Type: "string", Max: 100}, Field{Name: "starred", Type: "boolean", Default: &no})}
	if got := RequestHash(grown, map[string]any{"title": "发布第一个 NSH 应用", "done": false, "note": "", "starred": false}); got != want {
		t.Fatalf("RequestHash after the model grew = %s", got)
	}
}

func TestSite(t *testing.T) {
	siteOnly := `import { app, auth, site } from 'nsh-cloud'
export default app({ auth: auth.emailOTP(), site: site.static('dist') })
`
	a, err := Parse("cloud.ts", siteOnly)
	if err != nil || a.Site == nil || a.Site.Dir != "dist" || len(a.Collections) != 0 {
		t.Fatalf("site-only app: %+v %v", a, err)
	}
	if a.Required()[CapSite] == "" {
		t.Error("a site does not require hosting.static")
	}
	// Adding a site to an app leaves its data model, and so its digest, alone.
	plain, err := Parse("cloud.ts", todoTS)
	if err != nil {
		t.Fatal(err)
	}
	with, err := Parse("cloud.ts", strings.Replace(strings.Replace(todoTS, "import { app,", "import { site, app,", 1), "auth: auth.emailOTP(),", "auth: auth.emailOTP(),\n  site: site.static('web/dist'),", 1))
	if err != nil || with.Site == nil || with.Digest() != plain.Digest() {
		t.Fatalf("app with a site: %+v %v", with, err)
	}
	for _, dir := range []string{"", "/etc", "../up", "a/../b", "a/", ".", "a\\b"} {
		src := strings.Replace(siteOnly, "'dist'", "'"+dir+"'", 1)
		if _, err := Parse("cloud.ts", src); err == nil {
			t.Errorf("site directory %q accepted", dir)
		}
	}
	if _, err := Parse("cloud.ts", "import { app, auth } from 'nsh-cloud'\nexport default app({ auth: auth.emailOTP() })\n"); err == nil {
		t.Error("an app with neither collections nor a site was accepted")
	}
}

func TestEvolutionRejectsFieldReorder(t *testing.T) {
	old, err := Parse("cloud.ts", todoTS)
	if err != nil {
		t.Fatal(err)
	}
	reordered := `import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  todos: collection({
    done: field.boolean(false),
    title: field.string().trim().min(1).max(200)
  }).owner()
})
`
	next, err := Parse("cloud.ts", reordered)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Evolution(old, next); err == nil || !strings.Contains(err.Error(), "reordered") {
		t.Fatalf("expected reorder error, got %v", err)
	}
}

func TestOrigins(t *testing.T) {
	with := func(list string) string {
		return strings.Replace(todoTS, "auth: auth.emailOTP(),", "auth: auth.emailOTP(),\n  origins: "+list+",", 1)
	}
	plain, err := Parse("cloud.ts", todoTS)
	if err != nil {
		t.Fatal(err)
	}
	a, err := Parse("cloud.ts", with("['https://app.example.com', 'http://localhost:5173', 'https://b.example.com:8443',]"))
	if err != nil || len(a.Origins) != 3 || a.Origins[1] != "http://localhost:5173" {
		t.Fatalf("app with origins: %+v %v", a, err)
	}
	// Who may call the entry is a setting of the entry, not of the data.
	if a.Digest() != plain.Digest() {
		t.Error("origins changed the model digest")
	}
	if e, err := Parse("cloud.ts", with("[]")); err != nil || len(e.Origins) != 0 {
		t.Errorf("empty list: %+v %v", e, err)
	}
	for _, list := range []string{
		"'https://app.example.com'",          // not a list
		"['*']", "['https://*.example.com']", // wildcards
		"['https://app.example.com/']",               // a path
		"['https://app.example.com/app']",            //
		"['https://app.example.com?x=1']",            //
		"['app.example.com']",                        // no scheme
		"['ftp://app.example.com']",                  //
		"['https://App.example.com']",                // not as a browser sends it
		"['https://app.example.com:443']",            // default port
		"['http://localhost:80']",                    //
		"['http://app.example.com']",                 // plain http off this machine
		"['https://u:p@app.example.com']",            //
		"['https://a.example', 'https://a.example']", // twice
		"[1]", "[field.string()]",
	} {
		if _, err := Parse("cloud.ts", with(list)); err == nil {
			t.Errorf("origins: %s accepted", list)
		}
	}
	many := make([]string, MaxOrigins+1)
	for i := range many {
		many[i] = fmt.Sprintf("'https://a%d.example'", i)
	}
	if _, err := Parse("cloud.ts", with("["+strings.Join(many, ", ")+"]")); err == nil {
		t.Errorf("%d origins accepted", len(many))
	}
}
