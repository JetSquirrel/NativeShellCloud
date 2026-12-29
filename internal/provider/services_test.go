package provider

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"nshc/internal/model"
)

// Every kind names the product behind every service, and every capability
// an adapter claims belongs to a service.
func TestEveryServiceHasAProductOnEveryKind(t *testing.T) {
	var caps, names []string
	for _, s := range model.Services {
		caps, names = append(caps, s.Caps...), append(names, s.Name)
	}
	for _, k := range Kinds() {
		set := registry[k].Caps()
		for _, n := range names {
			if set.Native[n] == "" {
				t.Errorf("%s does not say what %s is there", k, n)
			}
		}
		for n := range set.Native {
			if !slices.Contains(names, n) {
				t.Errorf("%s names a product for %q, which is not a service", k, n)
			}
		}
		for _, c := range set.Caps {
			if !slices.Contains(caps, c) {
				t.Errorf("%s claims %s, which belongs to no service", k, c)
			}
		}
	}
}

// The columns are clouds. DynamoDB is what a collection is on one of them.
func TestDatabasesAreNotPlatforms(t *testing.T) {
	if got := strings.Join(Platforms(), " "); got != "cf aws docker" {
		t.Errorf("platforms: %s", got)
	}
	for _, row := range Services() {
		for _, on := range row.On {
			want := 1
			if row.Name == "collection" && on.Platform == "aws" {
				want = 2
			}
			if len(on.Native) != want {
				t.Errorf("%s on %s: %v", row.Name, on.Platform, on.Native)
			}
		}
	}
}

func TestResolve(t *testing.T) {
	loose := testApp(t)
	strict, err := model.Parse("cloud.ts", `import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  notes: collection({ body: field.string().max(100) }).owner({ enforce: 'database' })
})
`)
	if err != nil {
		t.Fatal(err)
	}
	pg := mapCreds{KeyPGURL: "postgres://x"}
	for _, tc := range []struct {
		why, written, current string
		app                   *model.App
		creds                 mapCreds
		want                  string
	}{
		{"the cheapest that runs it", "aws", "", loose, nil, "aws/dynamodb"},
		{"cloud.ts asks the database to enforce ownership", "aws", "", strict, nil, "aws"},
		{"the operator named a PostgreSQL server", "aws", "", loose, pg, "aws"},
		{"a target on PostgreSQL stays there", "aws", "aws", loose, nil, "aws"},
		{"a target on DynamoDB stays there", "aws", "aws/dynamodb", loose, pg, "aws/dynamodb"},
		{"a target elsewhere says nothing", "aws", "cf", loose, nil, "aws/dynamodb"},
		{"written out", "aws/postgres", "aws/dynamodb", loose, nil, "aws"},
		{"written out", "aws/dynamodb", "aws", strict, pg, "aws/dynamodb"},
		{"one kind", "cf", "aws", loose, nil, "cf"},
		{"unknown", "dynamo", "", loose, nil, "dynamo"},
	} {
		if got := Resolve(tc.written, tc.current, tc.app, tc.creds); got != tc.want {
			t.Errorf("%s: --target %s on %q = %s, want %s", tc.why, tc.written, tc.current, got, tc.want)
		}
	}
	// What a person is shown for a kind names that kind when written back.
	for _, k := range Kinds() {
		if got := Resolve(Spelling(k), "", loose, nil); got != k {
			t.Errorf("%s is spelled %s, which means %s", k, Spelling(k), got)
		}
	}
}

func TestServicesDocumentsAreCurrent(t *testing.T) {
	// The website's services.json is in its own repository; here it only has to be written.
	if asJSON, err := ServicesJSON(); err != nil || !json.Valid([]byte(asJSON)) {
		t.Errorf("ServicesJSON: %v", err)
	}
	const path = "../../docs/services.md"
	got, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	} else if strings.ReplaceAll(string(got), "\r\n", "\n") != ServicesMarkdown() {
		t.Errorf("%s differs from the adapters' capability sets: run `make services`", path)
	}
}
