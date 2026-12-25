package provider

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/model"
	"nshc/internal/project"
)

// fakeAWS puts a stand-in for the aws command line first on PATH. It
// records each call, keeps a copy of the Lambda package, and answers what
// DeployEntry reads. Nothing exists until it is created.
func fakeAWS(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/sh
d="` + dir + `"
echo "$1 $2" >> "$d/calls"
case "$1 $2" in
  "configure get") echo xx-test-1 ;;
  "sts get-caller-identity") echo '{"Account":"123456789012"}' ;;
  "iam put-role-policy")
    prev=""; for a in "$@"; do
      [ "$prev" = "--policy-name" ] && n="$a"; [ "$prev" = "--policy-document" ] && doc="$a"; prev="$a"
    done; printf '%s' "$doc" > "$d/policy-$n" ;;
  "iam get-role") [ -f "$d/role" ] || { echo "An error occurred (NoSuchEntity)" >&2; exit 254; }; echo '{"Role":{"Arn":"arn:role"}}' ;;
  "iam create-role") touch "$d/role"; echo '{"Role":{"Arn":"arn:role"}}' ;;
  "lambda get-function") [ -f "$d/fn" ] || { echo "An error occurred (ResourceNotFoundException)" >&2; exit 254; } ;;
  "lambda create-function"|"lambda update-function-code")
    touch "$d/fn"
    for a in "$@"; do case "$a" in fileb://*) cp "${a#fileb://}" "$d/entry.zip" ;; file://*) cp "${a#file://}" "$d/env.json" ;; esac; done ;;
  "lambda update-function-configuration")
    for a in "$@"; do case "$a" in file://*) cp "${a#file://}" "$d/env.json" ;; esac; done ;;
  "lambda get-function-url-config") [ -f "$d/url" ] || { echo "An error occurred (ResourceNotFoundException)" >&2; exit 254; }; echo '{"FunctionUrl":"https://abc.lambda-url.test/"}' ;;
  "lambda create-function-url-config") touch "$d/url"; echo '{"FunctionUrl":"https://abc.lambda-url.test/"}' ;;
  "lambda add-permission") [ ! -f "$d/perm-$4" ] || { echo "An error occurred (ResourceConflictException)" >&2; exit 254; }; touch "$d/perm-$4" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "aws"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// The entry of an AWS target is a Lambda that nshc packages and deploys:
// created the first time, updated in place the second, with the site in the
// package and a database role of the target's own in its environment.
func TestAWSDeployEntry(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG is set")
	}
	if _, err := entryBinary("arm64"); err != nil {
		t.Skip("nshc was built without the entry function (make build)")
	}
	ctx := context.Background()
	dir := fakeAWS(t)
	proj := t.TempDir()
	site := filepath.Join(proj, "dist")
	os.MkdirAll(filepath.Join(site, ".git"), 0o755)
	os.WriteFile(filepath.Join(site, "index.html"), []byte("<h1>hi</h1>"), 0o644)
	os.WriteFile(filepath.Join(site, ".env"), []byte("SECRET=1"), 0o644)
	os.WriteFile(filepath.Join(site, ".git", "config"), []byte("x"), 0o644)

	p := aws{}
	app := testApp(t)
	// The database is the local stand-in server; only the Lambda is "remote".
	s := &Project{Dir: proj, Slug: "awstest", App: app, SiteDir: site, Log: func(string) {},
		Creds: mapCreds{KeyAWSRemote: "1", KeyPGURL: os.Getenv("NSHC_PG_URL"), KeyMailFrom: "login@example.com"}}
	if s.Creds.Lookup("", KeyPGURL) == "" {
		s.Creds = mapCreds{KeyAWSRemote: "1", KeyPGURL: "postgres://postgres:nshc@127.0.0.1:55432/postgres", KeyMailFrom: "login@example.com"}
	}
	tg := &project.Target{Name: "aws-01", Kind: "aws", Locator: "nshc_awstest_aws_01", Status: "active"}
	b, err := p.Open(ctx, s, tg)
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	if err := b.Apply(ctx, "open"); err != nil {
		t.Fatal(err)
	}
	b.Close()
	t.Cleanup(func() {
		s.Creds = mapCreds{KeyPGURL: s.Creds.Lookup("", KeyPGURL)}
		p.Destroy(ctx, s, tg)
	})

	origin, err := p.DeployEntry(ctx, s, tg)
	if err != nil {
		t.Fatal(err)
	}
	if origin != "https://abc.lambda-url.test" {
		t.Errorf("origin = %q", origin)
	}
	calls := func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
	for _, want := range []string{"iam create-role", "lambda create-function", "lambda create-function-url-config", "lambda add-permission"} {
		if !strings.Contains(calls(), want) {
			t.Errorf("first deploy made no %q call:\n%s", want, calls())
		}
	}
	zr, err := zip.OpenReader(filepath.Join(dir, "entry.zip"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.Name == "bootstrap" && f.Mode()&0o111 == 0 {
			t.Error("bootstrap is not executable in the package")
		}
	}
	zr.Close()
	if got := strings.Join(names, " "); got != "bootstrap site/index.html" {
		t.Errorf("package holds %q; dot files of the site must stay out", got)
	}
	env, _ := os.ReadFile(filepath.Join(dir, "env.json"))
	for _, want := range []string{"nshc_awstest_aws_01_entry", "/nshc_awstest_aws_01", "NSHC_SITE_DIR", `"NSHC_MAIL_REGION":"xx-test-1"`} {
		if !strings.Contains(string(env), want) {
			t.Errorf("the function's environment lacks %q", want)
		}
	}
	if strings.Contains(string(env), "postgres:") && strings.Contains(string(env), "postgres:nshc@") {
		t.Error("the function was given the admin password")
	}

	os.Remove(filepath.Join(dir, "calls"))
	if _, err := p.DeployEntry(ctx, s, tg); err != nil {
		t.Fatal(err)
	}
	if c := calls(); !strings.Contains(c, "lambda update-function-code") || strings.Contains(c, "create-function\n") || strings.Contains(c, "create-role") {
		t.Errorf("second deploy did not update in place:\n%s", c)
	}
}

// Without NSHC_AWS_REMOTE the adapter deploys no entry and touches no cloud.
func TestAWSDeployEntryNeedsTheSwitch(t *testing.T) {
	dir := fakeAWS(t)
	s := &Project{Dir: t.TempDir(), Slug: "x", Creds: mapCreds{}, Log: func(string) {}}
	if _, err := (aws{}).DeployEntry(context.Background(), s, &project.Target{Name: "aws-01"}); err != ErrNotBuiltIn {
		t.Errorf("err = %v, want ErrNotBuiltIn", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "calls")); err == nil {
		t.Error("the aws command line was called")
	}
}

func testApp(t *testing.T) *model.App {
	t.Helper()
	app, err := model.Parse("cloud.ts", `import { app, auth, collection, field, site } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  site: site.static('dist'),
  todos: collection({ title: field.string().trim().min(1).max(120) }).owner()
})
`)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// A shell with the cloud switches set must not turn a test run into real
// cloud resources.
func TestEnvSwitchesAreOffUnderTest(t *testing.T) {
	t.Setenv(KeyAWSRemote, "1")
	t.Setenv(KeyCFRemote, "1")
	t.Setenv(KeyPGURL, "postgres://x")
	c := EnvCredentials{}
	if c.Lookup("", KeyAWSRemote) != "" || c.Lookup("", KeyCFRemote) != "" {
		t.Error("a cloud switch from the environment is on in a test")
	}
	if c.Lookup("", KeyPGURL) != "postgres://x" {
		t.Error("other keys must still come from the environment")
	}
}
