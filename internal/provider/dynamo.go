package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/model"
	"nshc/internal/project"
)

func init() { Register(dynamo{}) }

// KeyDDBEndpoint names a DynamoDB stand-in for aws/dynamodb targets that are
// not in an account. Default: the local nshc-ddb container.
const KeyDDBEndpoint = "NSHC_DDB_ENDPOINT"

// dynamoPolicy is the inline policy of an aws/dynamodb target's Lambda role.
const dynamoPolicy = "dynamo-table"

// dynamo is AWS with the collections in DynamoDB: one table billed by the
// request, behind the same Go entry function as with PostgreSQL (aws). There
// is no server to keep running, and it costs nothing while nobody uses it.
//
// What it gives up is row-level security. DynamoDB has none, so the entry
// scopes each caller to their own records, as the Worker does on Cloudflare;
// an app that asks the database to enforce ownership does not land here.
//
// By default the table is in the local nshc-ddb container. With
// NSHC_AWS_REMOTE=1 nshc makes the table and a Lambda per target in the
// account of the aws command line.
type dynamo struct{}

func (dynamo) Kind() string       { return backend.DynamoKind }
func (dynamo) NamePrefix() string { return "aws" }

// IdentityKind is the one of every target behind the Go entry function.
func (dynamo) IdentityKind() string { return "aws" }

func (dynamo) Caps() model.CapSet {
	return model.CapSet{
		Caps:   []string{model.CapEmailOTP, model.CapOwnerApp, model.CapString, model.CapBoolean, model.CapSite, model.CapStorage},
		Why:    map[string]string{model.CapOwnerRLS: "DynamoDB has no row-level security; the entry scopes rows, the table does not"},
		Native: map[string]string{"auth": "SES", "collection": "DynamoDB", "storage": "S3", "site": "Lambda package", "api": "Lambda"},
	}
}

func (dynamo) Real(c Credentials) bool { return c.Lookup("", KeyAWSRemote) == "1" }

func (p dynamo) filesIn(c Credentials) string { return aws{}.filesIn(c) }

func (p dynamo) Label(c Credentials) string {
	if p.Real(c) {
		return "DynamoDB + Lambda (AWS account)"
	}
	return "DynamoDB (local stand-in)"
}

func (dynamo) RealNote(Credentials) string {
	return "A DynamoDB table and a Lambda in the AWS account — nshc creates both. Both bill by the request and cost nothing idle. The entry, not the table, keeps each member to their own records"
}

// A target in an account is located by "<region>/<table>", so that it is
// found again whatever region this machine works in later; a stand-in by its
// table name alone.
func dynamoLocator(loc string) (region, table string) {
	if r, t, ok := strings.Cut(loc, "/"); ok {
		return r, t
	}
	return "", loc
}

func (p dynamo) Allocate(ctx context.Context, s *Project, name string) (string, error) {
	table := awsName("nshc", s.Slug, name)
	if !p.Real(s.Creds) {
		return table, nil
	}
	a, err := aws{}.cli(ctx, s, name)
	if err != nil {
		return "", err
	}
	return a.region + "/" + table, nil
}

// config is where t's table is reached from this process. A record made in
// an account is not opened as a stand-in, nor the other way round: the same
// table name would be another table.
func (p dynamo) config(ctx context.Context, s *Project, t *project.Target) (backend.DynamoConfig, error) {
	region, table := dynamoLocator(t.Locator)
	switch real := p.Real(s.Creds); {
	case region != "" && !real:
		return backend.DynamoConfig{}, fmt.Errorf("%s is a DynamoDB table in an AWS account (%s); set NSHC_AWS_REMOTE=1 to reach it", t.Name, t.Locator)
	case region == "" && real:
		return backend.DynamoConfig{}, fmt.Errorf("%s is a stand-in on this machine, and NSHC_AWS_REMOTE=1 is set; unset it to reach the stand-in", t.Name)
	case real:
		return backend.DynamoConfig{Table: table, Region: region}, nil
	}
	ep, err := backend.EnsureDynamoLocal(ctx, s.Creds.Lookup(t.Name, KeyDDBEndpoint), s.Log)
	return backend.DynamoConfig{Table: table, Endpoint: ep}, err
}

func (p dynamo) open(ctx context.Context, s *Project, t *project.Target) (*backend.Dynamo, error) {
	cfg, err := p.config(ctx, s, t)
	if err != nil {
		return nil, err
	}
	return backend.OpenDynamo(ctx, s.App, cfg)
}

func (p dynamo) Open(ctx context.Context, s *Project, t *project.Target) (backend.Backend, error) {
	return p.open(ctx, s, t)
}

func (dynamo) PlanBlockers(int) []string { return nil }

// DeployEntry creates or updates the target's Lambda: the entry function,
// the app's site, and a role that may read and write this one table.
func (p dynamo) DeployEntry(ctx context.Context, s *Project, t *project.Target) (string, error) {
	if !p.Real(s.Creds) {
		return "", ErrNotBuiltIn
	}
	region, table := dynamoLocator(t.Locator)
	if region == "" {
		return "", fmt.Errorf("%s is a stand-in on this machine; it has no Lambda", t.Name)
	}
	boot, err := entryBinary("arm64")
	if err != nil {
		return "", err
	}
	if _, err := (aws{}).cli(ctx, s, t.Name); err != nil {
		return "", err
	}
	a := awsCLI{region: region}
	var who struct{ Account string }
	if err := a.run(ctx, &who, "sts", "get-caller-identity"); err != nil {
		return "", err
	}
	partition := "aws"
	if strings.HasPrefix(region, "cn-") {
		partition = "aws-cn"
	}
	arn := fmt.Sprintf("arn:%s:dynamodb:%s:%s:table/%s", partition, region, who.Account, table)
	// What the entry does and no more: it cannot delete the table, read
	// another, or scan this one.
	policy, _ := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Effect": "Allow",
			"Action": []string{"dynamodb:GetItem", "dynamodb:Query", "dynamodb:PutItem", "dynamodb:UpdateItem",
				"dynamodb:DeleteItem", "dynamodb:ConditionCheckItem"},
			"Resource": []string{arn, arn + "/index/*"},
		}},
	})
	return a.deployLambda(ctx, s, t, boot, map[string]string{"NSHC_DYNAMO_TABLE": table}, nil,
		map[string]string{dynamoPolicy: string(policy)})
}

func (dynamo) SwitchRoute(context.Context, *Project, *project.Target) error { return ErrNotBuiltIn }

func (p dynamo) Resources(ctx context.Context, s *Project, t *project.Target) ([]string, error) {
	region, table := dynamoLocator(t.Locator)
	if region == "" {
		return []string{fmt.Sprintf("DynamoDB table %s in the local stand-in", table)}, nil
	}
	fn := functionName(s, t)
	return []string{
		fmt.Sprintf("DynamoDB table %s in %s, with every record in it", table, region),
		"Lambda " + fn + " with its function URL, log group and IAM role " + fn,
	}, nil
}

func (p dynamo) Destroy(ctx context.Context, s *Project, t *project.Target) error {
	b, err := p.open(ctx, s, t)
	if err != nil {
		return err
	}
	if region, _ := dynamoLocator(t.Locator); region != "" {
		if _, err := (aws{}).cli(ctx, s, t.Name); err != nil {
			return err
		}
		// In the target's own region, whichever one this machine works in now.
		if err := (aws{}).destroyEntryIn(ctx, awsCLI{region: region}, s, t); err != nil {
			return err
		}
	}
	if err := b.Drop(ctx); err != nil {
		return errors.Join(fmt.Errorf("DynamoDB table of %s was not deleted", t.Name), err)
	}
	return nil
}
