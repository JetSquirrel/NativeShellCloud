package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nshc/internal/model"
)

// States of a Finding.
const (
	CheckOK      = "ok"      // seen to be there
	CheckMissing = "missing" // seen not to be there: a deploy would fail on it
	CheckUnknown = "unknown" // could not be found out without changing something
	CheckNote    = "note"    // not a requirement; worth knowing
)

// Finding is one thing a kind of target needs from this machine or the account.
type Finding struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// For is the capability that needs it (model.CapStorage), "" when every
	// app does.
	For string `json:"for,omitempty"`
}

// Readiness is what a Preparer found.
type Readiness struct {
	// Account says whose credentials were looked at, "" when none were.
	Account string    `json:"account,omitempty"`
	Checks  []Finding `json:"checks"`
	// Fix is what to hand whoever grants access: an IAM policy, a list of
	// token permissions. "" when the kind has nothing of the sort.
	Fix string `json:"fix,omitempty"`
}

// Missing lists the checks a deploy of app would fail on; nil: of any app.
func (r Readiness) Missing(app *model.App) []Finding {
	var out []Finding
	for _, c := range r.Checks {
		if c.For != "" && (app == nil || app.Required()[c.For] == "") {
			continue
		}
		if c.State == CheckMissing {
			out = append(out, c)
		}
	}
	return out
}

// addFor is add for what only an app with the capability needs.
func (r *Readiness) addFor(capability, name, state, detail string, args ...any) {
	r.add(name, state, detail, args...)
	r.Checks[len(r.Checks)-1].For = capability
}

func (r *Readiness) add(name, state, detail string, args ...any) {
	// One line a finding: errors of other programs come in several.
	r.Checks = append(r.Checks, Finding{Name: name, State: state, Detail: strings.Join(strings.Fields(fmt.Sprintf(detail, args...)), " ")})
}

// Preparer is a kind that can say, before anything is made, whether this
// machine and the account behind c are ready for it. Ready only reads: it
// creates, changes and sends nothing.
type Preparer interface {
	Ready(ctx context.Context, c Credentials) Readiness
}

// ---- AWS ------------------------------------------------------------------

// awsGroup is the IAM actions deploying, updating and destroying an AWS
// target makes on one service. res is the name of a resource of the kind
// nshc makes, for the simulation and the policy; "" where the service does
// not scope by name.
type awsGroup struct {
	name    string
	res     string
	actions []string
	forCap  string // the capability that needs it, "" when every app does
}

// awsActions is what a target with PostgreSQL needs.
var awsActions = append([]awsGroup{
	{"RDS database", "", []string{"rds:CreateDBInstance", "rds:DescribeDBInstances", "rds:DeleteDBInstance", "rds:AddTagsToResource"}, ""},
	{"EC2 security group", "", []string{"ec2:DescribeVpcs", "ec2:DescribeSecurityGroups", "ec2:CreateSecurityGroup", "ec2:AuthorizeSecurityGroupIngress", "ec2:DeleteSecurityGroup"}, ""},
}, awsEntryActions...)

// dynamoActions is what a target with DynamoDB needs.
var dynamoActions = append([]awsGroup{
	{"DynamoDB table", "arn:%s:dynamodb:*:%s:table/nshc-*", []string{"dynamodb:CreateTable", "dynamodb:DescribeTable", "dynamodb:UpdateTimeToLive", "dynamodb:DeleteTable", "dynamodb:GetItem", "dynamodb:Query", "dynamodb:PutItem", "dynamodb:UpdateItem", "dynamodb:DeleteItem", "dynamodb:ConditionCheckItem", "dynamodb:BatchWriteItem"}, ""},
}, awsEntryActions...)

// awsEntryActions is what the Lambda in front of either needs.
var awsEntryActions = []awsGroup{
	{"Lambda function", "arn:%s:lambda:*:%s:function:nshc-*", []string{"lambda:GetFunction", "lambda:GetFunctionConfiguration", "lambda:CreateFunction", "lambda:UpdateFunctionCode", "lambda:UpdateFunctionConfiguration", "lambda:GetFunctionUrlConfig", "lambda:CreateFunctionUrlConfig", "lambda:AddPermission", "lambda:DeleteFunction"}, ""},
	{"IAM role of the function", "arn:%s:iam::%s:role/nshc-*", []string{"iam:GetRole", "iam:CreateRole", "iam:PassRole", "iam:AttachRolePolicy", "iam:PutRolePolicy", "iam:DetachRolePolicy", "iam:DeleteRolePolicy", "iam:DeleteRole"}, ""},
	{"CloudWatch log group", "arn:%s:logs:*:%s:log-group:/aws/lambda/nshc-*", []string{"logs:DeleteLogGroup"}, ""},
	// A bucket's name holds no account: %.0s leaves it out.
	{"S3 bucket", "arn:%s:s3:::nshc-*%.0s", []string{"s3:CreateBucket", "s3:PutBucketCORS", "s3:PutBucketPublicAccessBlock", "s3:ListBucket", "s3:DeleteBucket"}, model.CapStorage},
	{"S3 objects", "arn:%s:s3:::nshc-*/*%.0s", []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"}, model.CapStorage},
}

// awsPolicy is the least an identity needs to deploy and destroy targets
// that need groups. Resources are narrowed to nshc's names where the service allows it.
func awsPolicy(groups []awsGroup, partition, account string) string {
	type stmt struct {
		Sid      string
		Effect   string
		Action   []string
		Resource any
	}
	var st []stmt
	for i, g := range groups {
		var res any = "*"
		if g.res != "" {
			r := fmt.Sprintf(g.res, partition, account)
			res = r
			if strings.Contains(r, ":log-group:") {
				res = []string{r, r + ":*"}
			}
			if strings.Contains(r, ":table/") {
				res = []string{r, r + "/index/*"}
			}
		}
		st = append(st, stmt{Sid: fmt.Sprintf("Nshc%d", i+1), Effect: "Allow", Action: g.actions, Resource: res})
	}
	b, _ := json.MarshalIndent(struct {
		Version   string
		Statement []stmt
	}{"2012-10-17", st}, "", "  ")
	return string(b)
}

func (p aws) Ready(ctx context.Context, c Credentials) Readiness {
	if c.Lookup("", KeyPGURL) != "" {
		if !p.remote(c) {
			var r Readiness
			pgReady(ctx, c, &r)
			r.add("Entry function", CheckNote, "not deployed by nshc with %s alone: pass --entry-cmd, or set %s=1", KeyPGURL, KeyAWSRemote)
			return r
		}
		r := awsReady(ctx, c, awsEntryActions, false)
		pgReady(ctx, c, &r)
		return r
	}
	return awsReady(ctx, c, awsActions, true)
}

func (dynamo) Ready(ctx context.Context, c Credentials) Readiness {
	return awsReady(ctx, c, dynamoActions, false)
}

// awsReady looks at the account behind the aws command line: whether it may
// do what groups lists, and, for a database instance, has a network for it.
func awsReady(ctx context.Context, c Credentials, groups []awsGroup, vpc bool) Readiness {
	var r Readiness
	p := aws{}
	if !p.remote(c) {
		r.add(KeyAWSRemote, CheckNote, "not set: aws targets are local stand-ins. The account is checked below all the same")
	}
	a, err := p.cli(ctx, &Project{Creds: c}, "")
	if err != nil {
		r.add("aws command line", CheckMissing, "%s", strings.TrimPrefix(err.Error(), KeyAWSRemote+"=1 needs "))
		return r
	}
	var who struct{ Account, Arn string }
	if err := a.run(ctx, &who, "sts", "get-caller-identity"); err != nil {
		r.add("Credentials", CheckMissing, "%v", err)
		return r
	}
	r.Account = who.Arn + " · " + a.region
	r.add("Credentials", CheckOK, "account %s, region %s", who.Account, a.region)
	partition := "aws"
	if f := strings.SplitN(who.Arn, ":", 3); len(f) == 3 {
		partition = f[1]
	}
	r.Fix = awsPolicy(groups, partition, who.Account)

	if vpc {
		var vpcs struct{ Vpcs []struct{ VpcId string } }
		switch err := a.run(ctx, &vpcs, "ec2", "describe-vpcs", "--filters", "Name=is-default,Values=true"); {
		case err != nil:
			r.add("Default VPC", CheckUnknown, "%v", err)
		case len(vpcs.Vpcs) == 0:
			r.add("Default VPC", CheckMissing, "region %s has none to put the database in", a.region)
		default:
			r.add("Default VPC", CheckOK, "%s", vpcs.Vpcs[0].VpcId)
		}
	}

	// The root user is not simulated: it may do everything.
	principal := who.Arn
	if strings.HasSuffix(principal, ":root") {
		r.add("Permissions", CheckOK, "the root user may do everything; a narrower identity is safer")
	} else {
		// A session of a role is simulated as the role.
		if i := strings.Index(principal, ":assumed-role/"); i >= 0 {
			name, _, _ := strings.Cut(principal[i+len(":assumed-role/"):], "/")
			principal = fmt.Sprintf("arn:%s:iam::%s:role/%s", partition, who.Account, name)
		}
		blind := false
		for _, g := range groups {
			args := append([]string{"iam", "simulate-principal-policy", "--policy-source-arn", principal, "--action-names"}, g.actions...)
			if g.res != "" {
				args = append(args, "--resource-arns", strings.Replace(strings.Replace(fmt.Sprintf(g.res, partition, who.Account), "nshc-*", "nshc-setup-check", 1), ":*:", ":"+a.region+":", 1))
			}
			var out struct {
				EvaluationResults []struct{ EvalActionName, EvalDecision string }
			}
			if err := a.run(ctx, &out, args...); err != nil {
				blind = true
				break
			}
			var denied []string
			for _, e := range out.EvaluationResults {
				if e.EvalDecision != "allowed" {
					denied = append(denied, e.EvalActionName)
				}
			}
			if len(denied) > 0 {
				if g.forCap != "" {
					r.addFor(g.forCap, g.name, CheckMissing, "only an app with storage() needs it; not allowed: %s", strings.Join(denied, ", "))
					continue
				}
				r.add(g.name, CheckMissing, "not allowed: %s", strings.Join(denied, ", "))
			} else {
				r.add(g.name, CheckOK, "%d of %d actions allowed", len(g.actions), len(g.actions))
			}
		}
		if blind {
			// Without iam:SimulatePrincipalPolicy only reading can be tried.
			r.add("Permissions", CheckUnknown, "this identity may not simulate its own policies (iam:SimulatePrincipalPolicy), so only reading was tried; creating is proved by the first deploy")
			data := []string{"DynamoDB table", "dynamodb", "list-tables", "--max-items", "1"}
			if vpc {
				data = []string{"RDS database", "rds", "describe-db-instances", "--max-items", "1"}
			}
			for _, probe := range [][]string{
				data,
				{"Lambda function", "lambda", "list-functions", "--max-items", "1"},
				{"IAM role of the function", "iam", "list-roles", "--max-items", "1"},
			} {
				if err := a.run(ctx, nil, probe[1:]...); err != nil {
					r.add(probe[0], CheckMissing, "cannot even read: %v", err)
				} else {
					r.add(probe[0], CheckUnknown, "reading works")
				}
			}
		}
	}

	from := c.Lookup("", KeyMailFrom)
	if from == "" {
		r.add("Sign-in mail", CheckNote, "%s is not set: the entry cannot mail sign-in codes", KeyMailFrom)
		return r
	}
	m := a
	if mr := c.Lookup("", KeyMailRegion); mr != "" {
		m.region = mr
	}
	_, domain, _ := strings.Cut(from, "@")
	verified, last := false, error(nil)
	for _, id := range []string{domain, from} {
		var got struct{ VerifiedForSendingStatus bool }
		if last = m.run(ctx, &got, "sesv2", "get-email-identity", "--email-identity", id); last == nil && got.VerifiedForSendingStatus {
			verified = true
			break
		}
	}
	switch {
	case verified:
		r.add("Sign-in mail", CheckOK, "SES in %s may send as %s", m.region, from)
	case last != nil && !awsGone(last) && !strings.Contains(last.Error(), "NotFound"):
		r.add("Sign-in mail", CheckUnknown, "SES in %s did not answer (%s names the region of the sender when it is another): %v", m.region, KeyMailRegion, last)
	default:
		r.add("Sign-in mail", CheckMissing, "neither %s nor %s is a verified SES identity in %s", domain, from, m.region)
	}
	var acct struct{ ProductionAccessEnabled bool }
	if err := m.run(ctx, &acct, "sesv2", "get-account"); err == nil && !acct.ProductionAccessEnabled {
		r.add("SES sandbox", CheckNote, "SES in %s is in the sandbox: codes reach verified addresses only", m.region)
	}
	return r
}

// ---- Cloudflare -----------------------------------------------------------

const cfFix = `A Cloudflare API token (https://dash.cloudflare.com/profile/api-tokens) with:
  Account · D1 · Edit
  Account · Workers Scripts · Edit
  Account · Workers R2 Storage · Edit   only for an app with storage()
  Zone · DNS · Edit     only for an app with a fixed hostname, on that hostname's zone
Set CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID, and NSHC_CF_REMOTE=1 to use them.`

func (p cf) Ready(ctx context.Context, c Credentials) Readiness {
	r := Readiness{Fix: cfFix}
	if !p.Real(c) {
		r.add(KeyCFRemote, CheckNote, "not set: cf targets are local stand-ins. The account is checked below all the same")
	}
	token, account := c.Lookup("", KeyCFToken), c.Lookup("", KeyCFAccount)
	if token == "" || account == "" {
		r.add("Credentials", CheckMissing, "%s and %s must both be set", KeyCFToken, KeyCFAccount)
		return r
	}
	api := cfAPI{origin: p.config(c, "", "").Origin(), token: token}
	escAcct := url.PathEscape(account)
	var tok struct{ Status string }
	err := api.call(ctx, "GET", "/user/tokens/verify", nil, &tok)
	if err != nil {
		// A token that belongs to the account, not to a user, is verified there.
		err = api.call(ctx, "GET", "/accounts/"+escAcct+"/tokens/verify", nil, &tok)
	}
	if err != nil || tok.Status != "active" {
		detail := "status " + tok.Status
		if err != nil {
			detail = err.Error()
		}
		r.add("Credentials", CheckMissing, "the token is not accepted: %s", detail)
		return r
	}
	r.Account = "account " + account
	r.add("Credentials", CheckOK, "the token is active")
	for _, probe := range [][2]string{
		{"D1", "/accounts/" + escAcct + "/d1/database?per_page=1"},
		{"Workers", "/accounts/" + escAcct + "/workers/scripts"},
	} {
		if err := api.call(ctx, "GET", probe[1], nil, nil); err != nil {
			r.add(probe[0], CheckMissing, "cannot read: %v", err)
		} else {
			r.add(probe[0], CheckUnknown, "reading works. Cloudflare has no dry run, so Edit is proved by the first deploy")
		}
	}
	if err := api.call(ctx, "GET", "/accounts/"+escAcct+"/r2/buckets?per_page=1", nil, nil); err != nil {
		r.addFor(model.CapStorage, "R2", CheckMissing, "only an app with storage() needs it; cannot read: %v", err)
	} else {
		r.addFor(model.CapStorage, "R2", CheckUnknown, "reading works")
	}
	var sub struct{ Subdomain string }
	if err := api.call(ctx, "GET", "/accounts/"+escAcct+"/workers/subdomain", nil, &sub); err == nil && sub.Subdomain != "" {
		r.add("workers.dev address", CheckOK, "%s.workers.dev", sub.Subdomain)
	} else {
		r.add("workers.dev address", CheckUnknown, "the account's workers.dev subdomain could not be read; an entry without a fixed hostname is reached there")
	}
	if from := c.Lookup("", KeyMailFrom); from == "" {
		r.add("Sign-in mail", CheckNote, "%s is not set: the entry cannot mail sign-in codes", KeyMailFrom)
	} else {
		_, domain, _ := strings.Cut(from, "@")
		r.add("Sign-in mail", CheckUnknown, "whether %s is set up for Cloudflare Email Service is not checked here: `npx wrangler email sending list`", domain)
	}
	return r
}

// ---- Docker ---------------------------------------------------------------

func (docker) Ready(ctx context.Context, c Credentials) Readiness {
	var r Readiness
	if _, err := exec.LookPath("docker"); err != nil {
		r.add("docker command", CheckMissing, "not on PATH")
		return r
	}
	if v, err := dockerRun(ctx, "info", "--format", "{{.ServerVersion}} {{.Architecture}}"); err != nil {
		r.add("Docker daemon", CheckMissing, "not answering: %v", err)
	} else {
		r.add("Docker daemon", CheckOK, "%s", strings.TrimSpace(v))
	}
	if c.Lookup("", KeyPGURL) == "" {
		r.add(KeyPGURL, CheckNote, "not set: a docker target uses a PostgreSQL container on this machine")
	} else {
		pgReady(ctx, c, &r)
	}
	from := c.Lookup("", KeyMailFrom)
	if from == "" {
		r.add("Sign-in mail", CheckNote, "%s is not set: the entry cannot mail sign-in codes", KeyMailFrom)
		return r
	}
	u, err := url.Parse(c.Lookup("", KeySMTPURL))
	if err != nil || u.Host == "" || (u.Scheme != "smtp" && u.Scheme != "smtps") {
		r.add("Sign-in mail", CheckMissing, "%s is set, so %s must be smtp[s]://user:password@host:port", KeyMailFrom, KeySMTPURL)
		return r
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), map[string]string{"smtp": "587", "smtps": "465"}[u.Scheme])
	}
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", host)
	if err != nil {
		r.add("Sign-in mail", CheckMissing, "%s does not accept connections from here: %v", host, err)
		return r
	}
	conn.Close()
	r.add("Sign-in mail", CheckUnknown, "%s accepts connections from here; signing in and sending were not tried, and the container may reach it differently", host)
	return r
}

// pgReady checks the PostgreSQL server of NSHC_PG_URL: that it answers, and
// that the role may create the databases and roles targets are made of.
func pgReady(ctx context.Context, c Credentials, r *Readiness) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, c.Lookup("", KeyPGURL))
	if err != nil {
		msg := err.Error()
		if u, perr := url.Parse(c.Lookup("", KeyPGURL)); perr == nil && u.User != nil {
			if pw, ok := u.User.Password(); ok && pw != "" {
				msg = strings.ReplaceAll(msg, pw, "***")
			}
		}
		r.add("PostgreSQL", CheckMissing, "%s does not let this machine in: %s", KeyPGURL, msg)
		return
	}
	defer conn.Close(ctx)
	var version, user string
	var db, role bool
	err = conn.QueryRow(ctx, `select current_setting('server_version'), current_user, rolcreatedb or rolsuper, rolcreaterole or rolsuper from pg_roles where rolname = current_user`).Scan(&version, &user, &db, &role)
	if err != nil {
		r.add("PostgreSQL", CheckUnknown, "connected, but the role's rights could not be read: %v", err)
		return
	}
	var lacks []string
	if !db {
		lacks = append(lacks, "CREATEDB")
	}
	if !role {
		lacks = append(lacks, "CREATEROLE")
	}
	sort.Strings(lacks)
	if len(lacks) > 0 {
		r.add("PostgreSQL", CheckMissing, "version %s, but role %s lacks %s", version, user, strings.Join(lacks, " and "))
		return
	}
	r.add("PostgreSQL", CheckOK, "version %s, role %s may create databases and roles", version, user)
}
