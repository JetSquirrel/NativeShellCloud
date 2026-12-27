package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func find(t *testing.T, r Readiness, name string) Finding {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no finding %q in %+v", name, r.Checks)
	return Finding{}
}

// setupAWS is an aws command line whose account lacks the actions in denied
// and has the SES identities in verified. It records every call.
func setupAWS(t *testing.T, arn, denied, verified string) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
echo "$*" >> "` + dir + `/calls"
case "$1 $2" in
  "configure get") echo xx-test-1 ;;
  "sts get-caller-identity") echo '{"Account":"000000000000","Arn":"` + arn + `"}' ;;
  "ec2 describe-vpcs") echo '{"Vpcs":[{"VpcId":"vpc-1"}]}' ;;
  "iam simulate-principal-policy")
    [ -n "$NO_SIMULATE" ] && { echo "An error occurred (AccessDenied)" >&2; exit 254; }
    out=""; on=0
    for a in "$@"; do
      case "$a" in --action-names) on=1; continue ;; --*) on=0 ;; esac
      [ $on = 1 ] || continue
      d=allowed; case " ` + denied + ` " in *" $a "*) d=implicitDeny ;; esac
      out="$out{\"EvalActionName\":\"$a\",\"EvalDecision\":\"$d\"},"
    done
    echo "{\"EvaluationResults\":[${out%,}]}" ;;
  "sesv2 get-email-identity")
    case " ` + verified + ` " in *" $4 "*) echo '{"VerifiedForSendingStatus":true}' ;; *) echo "An error occurred (NotFoundException)" >&2; exit 254 ;; esac ;;
  "sesv2 get-account") echo '{"ProductionAccessEnabled":false}' ;;
  "rds describe-db-instances"|"dynamodb list-tables"|"lambda list-functions"|"iam list-roles") echo '{}' ;;
  *) echo "unexpected call: $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "aws"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// Every action a deploy makes is asked about before anything is made, and
// the ones the account lacks are named.
func TestAWSReadyNamesWhatIsMissing(t *testing.T) {
	dir := setupAWS(t, "arn:aws:sts::000000000000:assumed-role/Deployer/session", "iam:CreateRole iam:PassRole", "example.com")
	r := aws{}.Ready(context.Background(), mapCreds{KeyAWSRemote: "1", KeyMailFrom: "login@example.com"})

	if got := find(t, r, "IAM role of the function"); got.State != CheckMissing || !strings.Contains(got.Detail, "iam:CreateRole, iam:PassRole") {
		t.Errorf("IAM: %+v", got)
	}
	for _, ok := range []string{"Credentials", "Default VPC", "RDS database", "EC2 security group", "Lambda function", "CloudWatch log group", "Sign-in mail"} {
		if got := find(t, r, ok); got.State != CheckOK {
			t.Errorf("%s: %+v", ok, got)
		}
	}
	if got := find(t, r, "SES sandbox"); got.State != CheckNote {
		t.Errorf("sandbox: %+v", got)
	}
	if len(r.Missing(nil)) != 1 {
		t.Errorf("missing: %+v", r.Missing(nil))
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	// A session of a role is simulated as the role, on a resource named as nshc names its own.
	for _, want := range []string{"--policy-source-arn arn:aws:iam::000000000000:role/Deployer", "arn:aws:iam::000000000000:role/nshc-setup-check", "arn:aws:lambda:xx-test-1:000000000000:function:nshc-setup-check"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("calls lack %q:\n%s", want, calls)
		}
	}
	// Ready reads only.
	for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		f := strings.Fields(line)
		if v := f[1]; !strings.HasPrefix(v, "get") && !strings.HasPrefix(v, "describe") && !strings.HasPrefix(v, "simulate") && !strings.HasPrefix(v, "list") {
			t.Errorf("a call that is not a read: %s", line)
		}
	}
	// The policy to ask for holds every action, and narrows roles to nshc's names.
	for _, g := range awsActions {
		for _, a := range g.actions {
			if !strings.Contains(r.Fix, `"`+a+`"`) {
				t.Errorf("policy lacks %s", a)
			}
		}
	}
	if !strings.Contains(r.Fix, `"arn:aws:iam::000000000000:role/nshc-*"`) {
		t.Errorf("policy does not narrow roles:\n%s", r.Fix)
	}
}

// With DynamoDB nothing is asked about a database instance or its network.
func TestDynamoReady(t *testing.T) {
	dir := setupAWS(t, "arn:aws:iam::000000000000:user/dev", "dynamodb:CreateTable", "")
	r := dynamo{}.Ready(context.Background(), mapCreds{KeyAWSRemote: "1"})
	if got := find(t, r, "DynamoDB table"); got.State != CheckMissing || !strings.Contains(got.Detail, "dynamodb:CreateTable") {
		t.Errorf("table: %+v", got)
	}
	if len(r.Missing(nil)) != 1 {
		t.Errorf("missing: %+v", r.Missing(nil))
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if s := string(calls) + r.Fix; strings.Contains(s, "rds:") || strings.Contains(s, "ec2") {
		t.Errorf("RDS or EC2 was asked about:\n%s", s)
	}
	if !strings.Contains(r.Fix, `"arn:aws:dynamodb:*:000000000000:table/nshc-*/index/*"`) {
		t.Errorf("policy:\n%s", r.Fix)
	}
}

// An identity that may not simulate its policies is not called ready or
// unready: what could be read is said, the rest is left open.
func TestAWSReadyWithoutSimulation(t *testing.T) {
	setupAWS(t, "arn:aws:iam::000000000000:user/dev", "", "")
	t.Setenv("NO_SIMULATE", "1")
	r := aws{}.Ready(context.Background(), mapCreds{KeyAWSRemote: "1", KeyMailFrom: "login@example.com"})
	if got := find(t, r, "Permissions"); got.State != CheckUnknown {
		t.Errorf("permissions: %+v", got)
	}
	if got := find(t, r, "RDS database"); got.State != CheckUnknown {
		t.Errorf("rds: %+v", got)
	}
	if got := find(t, r, "Sign-in mail"); got.State != CheckMissing {
		t.Errorf("mail: %+v", got)
	}
}

func TestCFReady(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch {
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(401)
			w.Write([]byte(`{"success":false,"errors":[{"code":1000,"message":"Invalid API Token"}]}`))
		case r.URL.Path == "/client/v4/user/tokens/verify":
			// The token belongs to the account: the user's endpoint does not know it.
			w.WriteHeader(401)
			w.Write([]byte(`{"success":false,"errors":[{"code":1000,"message":"Invalid API Token"}]}`))
		case r.URL.Path == "/client/v4/accounts/acct/tokens/verify":
			w.Write([]byte(`{"success":true,"result":{"status":"active"}}`))
		case r.URL.Path == "/client/v4/accounts/acct/workers/scripts":
			w.WriteHeader(403)
			w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`))
		case r.URL.Path == "/client/v4/accounts/acct/workers/subdomain":
			w.Write([]byte(`{"success":true,"result":{"subdomain":"me"}}`))
		default:
			w.Write([]byte(`{"success":true,"result":[]}`))
		}
	}))
	defer srv.Close()

	r := cf{}.Ready(context.Background(), mapCreds{KeyCFRemote: "1", KeyCFToken: "tok", KeyCFAccount: "acct", KeyCFAPI: srv.URL})
	if got := find(t, r, "Credentials"); got.State != CheckOK {
		t.Errorf("credentials: %+v", got)
	}
	if got := find(t, r, "D1"); got.State != CheckUnknown {
		t.Errorf("d1 can be read, and writing is not known: %+v", got)
	}
	if got := find(t, r, "Workers"); got.State != CheckMissing {
		t.Errorf("workers: %+v", got)
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "GET ") {
			t.Errorf("a call that is not a read: %s", p)
		}
	}

	r = cf{}.Ready(context.Background(), mapCreds{KeyCFRemote: "1", KeyCFToken: "wrong", KeyCFAccount: "acct", KeyCFAPI: srv.URL})
	if got := find(t, r, "Credentials"); got.State != CheckMissing {
		t.Errorf("a wrong token: %+v", got)
	}
	r = cf{}.Ready(context.Background(), mapCreds{})
	if got := find(t, r, "Credentials"); got.State != CheckMissing {
		t.Errorf("no token: %+v", got)
	}
}

// A password in NSHC_PG_URL never reaches the findings.
func TestPGReadyHidesThePassword(t *testing.T) {
	var r Readiness
	pgReady(context.Background(), mapCreds{KeyPGURL: "postgres://u:hunter2secret@127.0.0.1:1/x"}, &r)
	got := find(t, r, "PostgreSQL")
	if got.State != CheckMissing || strings.Contains(got.Detail, "hunter2secret") || strings.Contains(got.Detail, "\n") {
		t.Errorf("%+v", got)
	}
}
