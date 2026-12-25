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

// An aws/dynamodb target in an account is a table and a Lambda whose role reaches
// that table and nothing else. The record keeps the region it was made in.
func TestDynamoDeployEntry(t *testing.T) {
	if _, err := entryBinary("arm64"); err != nil {
		t.Skip("nshc was built without the entry function (make build)")
	}
	ctx := context.Background()
	dir := fakeAWS(t)
	p := dynamo{}
	s := &Project{Dir: t.TempDir(), Slug: "ddbtest", App: testApp(t), Log: func(string) {}, Creds: mapCreds{KeyAWSRemote: "1"}}
	loc, err := p.Allocate(ctx, s, "aws-01")
	if err != nil || loc != "xx-test-1/nshc-ddbtest-aws-01" {
		t.Fatalf("locator = %q (%v)", loc, err)
	}
	tg := &project.Target{Name: "aws-01", Kind: "aws/dynamodb", Locator: loc}
	// The machine works in another region now; the target stays where it is.
	s.Creds = mapCreds{KeyAWSRemote: "1", KeyAWSRegion: "yy-other-2"}
	origin, err := p.DeployEntry(ctx, s, tg)
	if err != nil || origin != "https://abc.lambda-url.test" {
		t.Fatalf("origin = %q (%v)", origin, err)
	}
	env, _ := os.ReadFile(filepath.Join(dir, "env.json"))
	if !strings.Contains(string(env), `"NSHC_DYNAMO_TABLE":"nshc-ddbtest-aws-01"`) || strings.Contains(string(env), "NSHC_DATABASE_URL") {
		t.Errorf("the function's environment: %s", env)
	}
	policy, _ := os.ReadFile(filepath.Join(dir, "policy-"+dynamoPolicy))
	if !strings.Contains(string(policy), "arn:aws:dynamodb:xx-test-1:123456789012:table/nshc-ddbtest-aws-01") {
		t.Errorf("the role's policy does not name the table in its region: %s", policy)
	}
	for _, never := range []string{"DeleteTable", "Scan", "dynamodb:*", `"Resource":"*"`, "BatchWriteItem"} {
		if strings.Contains(string(policy), never) {
			t.Errorf("the role's policy allows %s: %s", never, policy)
		}
	}
	zr, err := zip.OpenReader(filepath.Join(dir, "entry.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != "bootstrap" {
		t.Errorf("package holds %d files", len(zr.File))
	}
	zr.Close()
}

// A record is opened as what it was made as: never a table of the same name
// on the other side of the switch.
func TestDynamoRecordAndSwitchMustAgree(t *testing.T) {
	ctx := context.Background()
	dir := fakeAWS(t)
	p := dynamo{}
	s := &Project{Dir: t.TempDir(), Slug: "x", App: testApp(t), Log: func(string) {}, Creds: mapCreds{}}
	cloud := &project.Target{Name: "aws-01", Kind: "aws/dynamodb", Locator: "xx-test-1/nshc-x-aws-01"}
	local := &project.Target{Name: "aws-02", Kind: "aws/dynamodb", Locator: "nshc-x-aws-02"}
	if _, err := p.Open(ctx, s, cloud); err == nil || !strings.Contains(err.Error(), "NSHC_AWS_REMOTE=1") {
		t.Errorf("a table in an account, opened without the switch: %v", err)
	}
	if err := p.Destroy(ctx, s, cloud); err == nil {
		t.Error("a table in an account was destroyed without the switch")
	}
	if _, err := p.DeployEntry(ctx, s, local); err != ErrNotBuiltIn {
		t.Errorf("DeployEntry without the switch: %v, want ErrNotBuiltIn", err)
	}
	s.Creds = mapCreds{KeyAWSRemote: "1"}
	if _, err := p.Open(ctx, s, local); err == nil || !strings.Contains(err.Error(), "stand-in") {
		t.Errorf("a stand-in, opened with the switch: %v", err)
	}
	if _, err := p.DeployEntry(ctx, s, local); err == nil {
		t.Error("a stand-in was given a Lambda")
	}
	if _, err := os.Stat(filepath.Join(dir, "calls")); err == nil {
		t.Error("the aws command line was called")
	}
}

// An app that asks the database to enforce ownership does not land on a
// table that cannot.
func TestDynamoRefusesDatabaseEnforcedOwnership(t *testing.T) {
	app, err := model.Parse("cloud.ts", `import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  notes: collection({ body: field.string().max(100) }).owner({ enforce: 'database' })
})
`)
	if err != nil {
		t.Fatal(err)
	}
	bl, err := Check(app, []string{"aws/dynamodb"})
	if err != nil || len(bl) != 1 || bl[0].Cap != model.CapOwnerRLS || !strings.Contains(bl[0].Why, "row-level security") {
		t.Errorf("blockers = %+v (%v)", bl, err)
	}
	if kind, _, err := Default(app); err != nil || kind != "aws" {
		t.Errorf("default kind = %q (%v), want aws", kind, err)
	}
	if kind, _, err := Default(testApp(t)); err != nil || kind != "cf" {
		t.Errorf("default kind of an app-enforced model = %q (%v), want cf", kind, err)
	}
}
