package provider

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nshc/internal/backend"
	"nshc/internal/project"
)

// What nshc makes in an AWS account with NSHC_AWS_REMOTE=1, through the aws
// CLI and the credentials it is configured with:
//
//   - one RDS PostgreSQL instance per project (nshc-<project>), with a
//     security group, unless NSHC_PG_URL names a server;
//   - per target: a database on it, a Lambda with a public function URL
//     (nshc-<project>-<target>) and the Lambda's IAM role of the same name.
//
// The app's public hostname is not handled here: a function URL takes no
// custom domain, and the CloudFront distribution, certificate and DNS record
// that give it one are the operator's (SwitchRoute answers ErrNotBuiltIn).

// entryBin holds the entry function built for Linux, gzipped, one file per
// architecture, put there by `make build`.
//
//go:embed entrybin
var entryBin embed.FS

// entryBinary returns the entry function for Linux on arch (arm64, amd64).
func entryBinary(arch string) ([]byte, error) {
	f, err := entryBin.Open("entrybin/entry-" + arch + ".gz")
	if err != nil {
		return nil, fmt.Errorf("this nshc carries no entry function for linux/%s; build it with `make build`", arch)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

const rdsCAURL = "https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem"

func awsPartition(region string) string {
	switch {
	case strings.HasPrefix(region, "cn-"):
		return "aws-cn"
	case strings.HasPrefix(region, "us-gov-"):
		return "aws-us-gov"
	default:
		return "aws"
	}
}

func lambdaLogsPolicyARN(region string) string {
	return "arn:" + awsPartition(region) + ":iam::aws:policy/service-role/AWSLambdaBasicExecutionRole"
}

func awsName(parts ...string) string {
	raw := strings.ReplaceAll(strings.Join(parts, "-"), "_", "-")
	var b strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '-' && !prevDash:
			b.WriteByte('-')
			prevDash = true
		}
	}
	name := strings.Trim(b.String(), "-")
	if name == "" {
		name = "nshc"
	}
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return strings.TrimRight(name[:54], "-") + "-" + hex.EncodeToString(sum[:4])
}

// instanceName is the project's RDS instance, and with "-pg" its security group.
func instanceName(s *Project) string { return awsName("nshc", s.Slug) }

// functionName is the Lambda of one target, and its IAM role. Each target
// has its own, so the entry of a target under preparation never replaces
// the one in service.
func functionName(s *Project, t *project.Target) string { return awsName("nshc", s.Slug, t.Name) }

// awsCLI runs the aws command line in one region.
type awsCLI struct{ region string }

type awsError struct{ msg string }

func (e *awsError) Error() string { return e.msg }

// awsGone says whether err is the CLI reporting that the thing is not there.
func awsGone(err error) bool {
	var ae *awsError
	if !errors.As(err, &ae) {
		return false
	}
	for _, code := range []string{"ResourceNotFoundException", "NoSuchEntity", "DBInstanceNotFound", "InvalidGroup.NotFound", "NoSuchBucket"} {
		if strings.Contains(ae.msg, code) {
			return true
		}
	}
	return false
}

func (p aws) cli(ctx context.Context, s *Project, target string) (awsCLI, error) {
	if _, err := exec.LookPath("aws"); err != nil {
		return awsCLI{}, errors.New("NSHC_AWS_REMOTE=1 needs the aws command line (https://aws.amazon.com/cli/), configured with credentials")
	}
	region := s.Creds.Lookup(target, KeyAWSRegion)
	if region == "" {
		out, _ := exec.CommandContext(ctx, "aws", "configure", "get", "region").Output()
		region = strings.TrimSpace(string(out))
	}
	if region == "" {
		return awsCLI{}, errors.New("no AWS region: set NSHC_AWS_REGION, or a region in the aws CLI's configuration")
	}
	return awsCLI{region: region}, nil
}

// run calls `aws <args>` and decodes its JSON answer into out, if out is not nil.
func (a awsCLI) run(ctx context.Context, out any, args ...string) error {
	c := exec.CommandContext(ctx, "aws", append(args, "--region", a.region, "--output", "json", "--no-cli-pager")...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		cmd := strings.Join(args[:min(len(args), 2)], " ")
		return &awsError{msg: fmt.Sprintf("aws %s: %s", cmd, msg)}
	}
	if out == nil || stdout.Len() == 0 {
		return nil
	}
	return json.Unmarshal(stdout.Bytes(), out)
}

// AWSRunner is the aws command line in one region, for what nshc makes in an
// account that is not a target. Its first result calls `aws <args>` and
// decodes the JSON answer into out, if out is not nil.
func AWSRunner(region string) (func(ctx context.Context, out any, args ...string) error, error) {
	if _, err := exec.LookPath("aws"); err != nil {
		return nil, errors.New("this needs the aws command line (https://aws.amazon.com/cli/), configured with credentials")
	}
	return awsCLI{region: region}.run, nil
}

func secret() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// stateFile is a private file of the project's state directory.
func stateFile(s *Project, name string) (string, error) {
	dir, err := filepath.Abs(filepath.Join(s.Dir, ".nshc"))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), os.MkdirAll(dir, 0o700)
}

// entryPassword returns a persistent per-target entry role password stored
// under .nshc/ so redeploys do not revoke the live entry's database password
// before the new deployment is active.
func entryPassword(s *Project, target string) (string, error) {
	path, err := stateFile(s, "entry-"+target+".pw")
	if err != nil {
		return "", err
	}
	if b, err := os.ReadFile(path); err == nil {
		if pw := strings.TrimSpace(string(b)); len(pw) >= 32 {
			return pw, nil
		}
	}
	pw, err := secret()
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(pw+"\n"), 0o600); err != nil {
		return "", err
	}
	return pw, nil
}

var rdsHTTPClient = &http.Client{Timeout: 30 * time.Second}

// rdsCA returns the path of the RDS certificate bundle, fetched once. The
// connection to the instance is verified against it, on this machine and in
// the Lambda.
func rdsCA(ctx context.Context, s *Project) (string, error) {
	path, err := stateFile(s, "rds-ca.pem")
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(path); err == nil && st.Size() > 0 {
		return path, nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", rdsCAURL, nil)
	if err != nil {
		return "", err
	}
	res, err := rdsHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch the RDS certificate bundle: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil || res.StatusCode != 200 || !bytes.Contains(b, []byte("BEGIN CERTIFICATE")) {
		return "", fmt.Errorf("fetch the RDS certificate bundle from %s: HTTP %d (%v)", rdsCAURL, res.StatusCode, err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return path, nil
}

// server returns the admin URL of the project's RDS instance. The URL, with
// the master password, is kept in .nshc/aws-pg.url on this machine. With
// create, an instance that does not exist is made, which takes minutes.
func (p aws) server(ctx context.Context, s *Project, target string, create bool) (string, error) {
	urlFile, err := stateFile(s, "aws-pg.url")
	if err != nil {
		return "", err
	}
	if b, err := os.ReadFile(urlFile); err == nil && len(bytes.TrimSpace(b)) > 0 {
		return strings.TrimSpace(string(b)), nil
	}
	name := instanceName(s)
	if !create {
		return "", fmt.Errorf("%s has no admin URL of RDS instance %s (it is written when nshc creates the instance, on that machine only); set NSHC_PG_URL to reach the server", urlFile, name)
	}
	a, err := p.cli(ctx, s, target)
	if err != nil {
		return "", err
	}
	ca, err := rdsCA(ctx, s)
	if err != nil {
		return "", err
	}
	type instances struct {
		DBInstances []struct {
			DBInstanceStatus string
			Endpoint         struct {
				Address string
				Port    int
			}
		}
	}
	// The password is on disk before the instance exists, so a run that
	// dies while waiting can be picked up by the next one.
	pendingFile, _ := stateFile(s, "aws-pg.pending")
	var found instances
	err = a.run(ctx, &found, "rds", "describe-db-instances", "--db-instance-identifier", name)
	pw, _ := os.ReadFile(pendingFile)
	switch {
	case err == nil && len(pw) == 0:
		return "", fmt.Errorf("RDS instance %s exists in %s, but its master password is not on this machine; set NSHC_PG_URL to its admin URL", name, a.region)
	case err != nil && !awsGone(err):
		return "", err
	case err != nil:
		sg, err := a.securityGroup(ctx, name+"-pg")
		if err != nil {
			return "", err
		}
		fresh, err := secret()
		if err != nil {
			return "", err
		}
		pw = []byte(fresh)
		if err := os.WriteFile(pendingFile, pw, 0o600); err != nil {
			return "", err
		}
		// The password travels in a private file, not on the command line.
		in, _ := json.Marshal(map[string]any{
			"DBInstanceIdentifier": name, "Engine": "postgres", "EngineVersion": "16",
			"DBInstanceClass": "db.t4g.micro", "AllocatedStorage": 20, "StorageType": "gp3", "StorageEncrypted": true,
			"MasterUsername": "nshc", "MasterUserPassword": fresh, "PubliclyAccessible": true,
			"VpcSecurityGroupIds": []string{sg}, "BackupRetentionPeriod": 0, "MultiAZ": false,
			"Tags": []map[string]string{{"Key": "nshc-project", "Value": s.Slug}},
		})
		inFile, _ := stateFile(s, "aws-pg.create.json")
		if err := os.WriteFile(inFile, in, 0o600); err != nil {
			return "", err
		}
		defer os.Remove(inFile)
		err = a.run(ctx, nil, "rds", "create-db-instance", "--cli-input-json", "file://"+inFile)
		if err != nil {
			os.Remove(pendingFile)
			return "", err
		}
		s.Log(fmt.Sprintf("RDS instance %s is being created in %s (db.t4g.micro, 20 GB); this takes 5 to 10 minutes", name, a.region))
	default:
		s.Log(fmt.Sprintf("RDS instance %s was started by an earlier run; waiting for it", name))
	}
	// One `rds wait` gives up after 30 minutes; a new instance needs far less.
	if err := a.run(ctx, nil, "rds", "wait", "db-instance-available", "--db-instance-identifier", name); err != nil {
		return "", fmt.Errorf("%w\nrun the command again to keep waiting", err)
	}
	if err := a.run(ctx, &found, "rds", "describe-db-instances", "--db-instance-identifier", name); err != nil {
		return "", err
	}
	if len(found.DBInstances) != 1 || found.DBInstances[0].Endpoint.Address == "" {
		return "", fmt.Errorf("RDS instance %s is available but reports no endpoint", name)
	}
	ep := found.DBInstances[0].Endpoint
	u := url.URL{
		Scheme: "postgres", User: url.UserPassword("nshc", string(pw)), Host: fmt.Sprintf("%s:%d", ep.Address, ep.Port), Path: "/postgres",
		RawQuery: url.Values{"sslmode": {"verify-full"}, "sslrootcert": {ca}}.Encode(),
	}
	if err := os.WriteFile(urlFile, []byte(u.String()+"\n"), 0o600); err != nil {
		return "", err
	}
	os.Remove(pendingFile)
	s.Log("RDS instance " + name + " is available; its admin URL is in " + urlFile)
	return u.String(), nil
}

// securityGroup returns the id of the group named name in the default VPC,
// created if needed. It lets PostgreSQL in from anywhere: a Lambda outside
// a VPC has no fixed address to allow instead.
func (a awsCLI) securityGroup(ctx context.Context, name string) (string, error) {
	var vpcs struct{ Vpcs []struct{ VpcId string } }
	if err := a.run(ctx, &vpcs, "ec2", "describe-vpcs", "--filters", "Name=is-default,Values=true"); err != nil {
		return "", err
	}
	if len(vpcs.Vpcs) == 0 {
		return "", fmt.Errorf("region %s has no default VPC to put the database in", a.region)
	}
	vpcID := vpcs.Vpcs[0].VpcId
	id, err := a.groupID(ctx, name, vpcID)
	if err != nil {
		return "", err
	}
	if id == "" {
		var made struct{ GroupId string }
		if err := a.run(ctx, &made, "ec2", "create-security-group", "--group-name", name, "--vpc-id", vpcID,
			"--description", "PostgreSQL of an nshc project, open to the internet"); err != nil {
			return "", err
		}
		id = made.GroupId
	}
	if err := a.run(ctx, nil, "ec2", "authorize-security-group-ingress", "--group-id", id,
		"--protocol", "tcp", "--port", "5432", "--cidr", "0.0.0.0/0"); err != nil && !strings.Contains(err.Error(), "InvalidPermission.Duplicate") {
		return "", err
	}
	return id, nil
}

func (a awsCLI) groupID(ctx context.Context, name, vpcID string) (string, error) {
	filters := []string{"Name=group-name,Values=" + name}
	if vpcID != "" {
		filters = append(filters, "Name=vpc-id,Values="+vpcID)
	}
	var groups struct{ SecurityGroups []struct{ GroupId string } }
	if err := a.run(ctx, &groups, append([]string{"ec2", "describe-security-groups", "--filters"}, filters...)...); err != nil {
		return "", err
	}
	if len(groups.SecurityGroups) == 0 {
		return "", nil
	}
	return groups.SecurityGroups[0].GroupId, nil
}

// DeployEntry packages the entry function with the app's site, gives it a
// database role of its own with a new password, and creates or updates the
// target's Lambda. It returns the function URL's origin.
func (p aws) DeployEntry(ctx context.Context, s *Project, t *project.Target) (string, error) {
	if !p.remote(s.Creds) {
		return "", ErrNotBuiltIn
	}
	boot, err := entryBinary("arm64")
	if err != nil {
		return "", err
	}
	a, err := p.cli(ctx, s, t.Name)
	if err != nil {
		return "", err
	}
	admin, err := p.adminURL(ctx, s, t.Name)
	if err != nil {
		return "", err
	}
	pw, err := entryPassword(s, t.Name)
	if err != nil {
		return "", err
	}
	b, err := backend.OpenPGLocal(ctx, s.App, admin, t.Locator)
	if err != nil {
		return "", err
	}
	role, err := b.SetEntryRole(ctx, pw)
	b.Close()
	if err != nil {
		return "", fmt.Errorf("entry role: %w", err)
	}
	dsn, err := url.Parse(admin)
	if err != nil {
		return "", err
	}
	dsn.User, dsn.Path = url.UserPassword(role, pw), "/"+t.Locator

	vars, files := map[string]string{}, map[string][]byte{}
	// The function verifies the server against the bundle it carries.
	if q := dsn.Query(); q.Get("sslrootcert") != "" {
		ca, err := os.ReadFile(q.Get("sslrootcert"))
		if err != nil {
			return "", fmt.Errorf("the CA bundle of the database URL: %w", err)
		}
		files["rds-ca.pem"] = ca
		q.Set("sslrootcert", "/var/task/rds-ca.pem")
		dsn.RawQuery = q.Encode()
	}
	vars["NSHC_DATABASE_URL"] = dsn.String()
	return a.deployLambda(ctx, s, t, boot, vars, files, nil)
}

// deployLambda packages the entry function boot with files and the app's
// site, and creates or updates the target's Lambda with vars in its
// environment, next to the model and the mail settings. policies are inline
// policies of the function's role, by name, written on every deploy. It
// returns the function URL's origin.
func (a awsCLI) deployLambda(ctx context.Context, s *Project, t *project.Target, boot []byte, vars map[string]string, files map[string][]byte, policies map[string]string) (string, error) {
	var pkg bytes.Buffer
	zw := zip.NewWriter(&pkg)
	add := func(name string, mode fs.FileMode, data []byte) error {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(mode)
		w, err := zw.CreateHeader(h)
		if err == nil {
			_, err = w.Write(data)
		}
		return err
	}
	if err := add("bootstrap", 0o755, boot); err != nil {
		return "", err
	}
	for name, data := range files {
		if err := add(name, 0o644, data); err != nil {
			return "", err
		}
	}
	model, _ := json.Marshal(s.App)
	vars["NSHC_MODEL"], vars["NSHC_APP_NAME"] = string(model), s.Slug
	if t.Files != "" {
		vars["NSHC_FILES"] = t.Files
	}
	if s.SiteDir != "" {
		// Without dot files, so both clouds serve the same set (project.SiteDigest).
		site := noDotFS{os.DirFS(s.SiteDir)}
		err := fs.WalkDir(site, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := fs.ReadFile(site, path)
			if err != nil {
				return err
			}
			return add("site/"+path, 0o644, data)
		})
		if err != nil {
			return "", fmt.Errorf("package site: %w", err)
		}
		vars["NSHC_SITE_DIR"] = "/var/task/site"
	}
	if h := s.Creds.Lookup(t.Name, KeyClientIP); h != "" {
		vars["NSHC_CLIENT_IP_HEADER"] = h
	}
	if from := s.Creds.Lookup(t.Name, KeyMailFrom); from != "" {
		vars["NSHC_MAIL_FROM"], vars["NSHC_MAIL_REGION"] = from, s.Creds.Lookup(t.Name, KeyMailRegion)
		if vars["NSHC_MAIL_REGION"] == "" {
			vars["NSHC_MAIL_REGION"] = a.region
		}
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	// The package and the environment, which holds the database password,
	// reach the CLI as private files.
	work, err := os.MkdirTemp("", "nshc-lambda-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	zipFile, envFile := filepath.Join(work, "entry.zip"), filepath.Join(work, "env.json")
	env, _ := json.Marshal(map[string]any{"Variables": vars})
	if err := os.WriteFile(zipFile, pkg.Bytes(), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(envFile, env, 0o600); err != nil {
		return "", err
	}

	name := functionName(s, t)
	if region, bucket, ok := s3Place(t.Files); ok {
		partition := awsPartition(region)
		// Its own files, one at a time: it can neither list nor empty the bucket.
		doc, _ := json.Marshal(map[string]any{
			"Version": "2012-10-17",
			"Statement": []map[string]any{{
				"Effect": "Allow", "Action": []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"},
				"Resource": fmt.Sprintf("arn:%s:s3:::%s/*", partition, bucket),
			}},
		})
		if policies == nil {
			policies = map[string]string{}
		}
		policies[filesPolicy] = string(doc)
	}
	roleARN, fresh, err := a.entryRole(ctx, name)
	if err != nil {
		return "", err
	}
	for policy, doc := range policies {
		if err := a.run(ctx, nil, "iam", "put-role-policy", "--role-name", name, "--policy-name", policy, "--policy-document", doc); err != nil {
			return "", err
		}
	}
	err = a.run(ctx, nil, "lambda", "get-function", "--function-name", name)
	switch {
	case awsGone(err):
		create := []string{"lambda", "create-function", "--function-name", name, "--runtime", "provided.al2023",
			"--architectures", "arm64", "--handler", "bootstrap", "--role", roleARN, "--zip-file", "fileb://" + zipFile,
			"--timeout", "20", "--memory-size", "256", "--environment", "file://" + envFile}
		// A role made a moment ago cannot be assumed yet.
		for try := 0; ; try++ {
			if err = a.run(ctx, nil, create...); err == nil || !fresh || try == 12 || !strings.Contains(err.Error(), "assume") {
				break
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(5 * time.Second):
			}
		}
		if err != nil {
			return "", err
		}
		if err := a.run(ctx, nil, "lambda", "wait", "function-active-v2", "--function-name", name); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	default:
		if err := a.run(ctx, nil, "lambda", "update-function-code", "--function-name", name, "--zip-file", "fileb://"+zipFile); err != nil {
			return "", err
		}
		if err := a.run(ctx, nil, "lambda", "wait", "function-updated-v2", "--function-name", name); err != nil {
			return "", err
		}
		if err := a.run(ctx, nil, "lambda", "update-function-configuration", "--function-name", name, "--environment", "file://"+envFile); err != nil {
			return "", err
		}
		if err := a.run(ctx, nil, "lambda", "wait", "function-updated-v2", "--function-name", name); err != nil {
			return "", err
		}
	}
	origin, err := a.functionURL(ctx, name)
	if err != nil {
		return "", err
	}
	s.Log(fmt.Sprintf("Lambda %s deployed in %s", name, a.region))
	return origin, nil
}

// entryRole returns the ARN of the Lambda's IAM role, created if needed:
// it may write its logs and send mail, and nothing else.
func (a awsCLI) entryRole(ctx context.Context, name string) (arn string, fresh bool, err error) {
	var got struct{ Role struct{ Arn string } }
	err = a.run(ctx, &got, "iam", "get-role", "--role-name", name)
	if awsGone(err) {
		const trust = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"lambda.amazonaws.com"},"Action":"sts:AssumeRole"}]}`
		if err := a.run(ctx, &got, "iam", "create-role", "--role-name", name, "--assume-role-policy-document", trust); err != nil {
			return "", false, err
		}
		fresh = true
	} else if err != nil {
		return "", false, err
	}
	if err := a.run(ctx, nil, "iam", "attach-role-policy", "--role-name", name, "--policy-arn", lambdaLogsPolicyARN(a.region)); err != nil {
		return "", fresh, err
	}
	const mail = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"ses:SendEmail","Resource":"*"}]}`
	return got.Role.Arn, fresh, a.run(ctx, nil, "iam", "put-role-policy", "--role-name", name, "--policy-name", "ses-send", "--policy-document", mail)
}

// functionURL returns the origin of the Lambda's public function URL,
// created if needed.
func (a awsCLI) functionURL(ctx context.Context, name string) (string, error) {
	var conf struct{ FunctionUrl string }
	err := a.run(ctx, &conf, "lambda", "get-function-url-config", "--function-name", name)
	if awsGone(err) {
		err = a.run(ctx, &conf, "lambda", "create-function-url-config", "--function-name", name, "--auth-type", "NONE")
	}
	if err != nil {
		return "", err
	}
	// A public function URL needs both permissions; with only the first it
	// answers 403. One that is already there is not an error.
	for _, perm := range [][]string{
		{"--statement-id", "url-public", "--action", "lambda:InvokeFunctionUrl", "--function-url-auth-type", "NONE"},
		{"--statement-id", "url-invoke", "--action", "lambda:InvokeFunction", "--invoked-via-function-url"},
	} {
		args := append([]string{"lambda", "add-permission", "--function-name", name, "--principal", "*"}, perm...)
		if err := a.run(ctx, nil, args...); err != nil && !strings.Contains(err.Error(), "ResourceConflictException") {
			return "", err
		}
	}
	return strings.TrimRight(conf.FunctionUrl, "/"), nil
}

// destroyEntry deletes the target's Lambda, its logs and its IAM role.
func (p aws) destroyEntry(ctx context.Context, s *Project, t *project.Target) error {
	a, err := p.cli(ctx, s, t.Name)
	if err != nil {
		return err
	}
	return p.destroyEntryIn(ctx, a, s, t)
}

// destroyEntryIn is destroyEntry in the region of a.
func (aws) destroyEntryIn(ctx context.Context, a awsCLI, s *Project, t *project.Target) error {
	name := functionName(s, t)
	for _, args := range [][]string{
		{"lambda", "delete-function", "--function-name", name},
		{"logs", "delete-log-group", "--log-group-name", "/aws/lambda/" + name},
		{"iam", "detach-role-policy", "--role-name", name, "--policy-arn", lambdaLogsPolicyARN(a.region)},
		{"iam", "delete-role-policy", "--role-name", name, "--policy-name", "ses-send"},
		{"iam", "delete-role-policy", "--role-name", name, "--policy-name", dynamoPolicy},
		{"iam", "delete-role-policy", "--role-name", name, "--policy-name", filesPolicy},
		{"iam", "delete-role", "--role-name", name},
	} {
		if err := a.run(ctx, nil, args...); err != nil && !awsGone(err) {
			return err
		}
	}
	if pwFile, err := stateFile(s, "entry-"+t.Name+".pw"); err == nil {
		_ = os.Remove(pwFile)
	}
	s.Log("Lambda " + name + ", its logs and its role deleted")
	return nil
}

// destroyServerIfEmpty deletes the project's RDS instance and security
// group once no database of the project is left on it.
func (p aws) destroyServerIfEmpty(ctx context.Context, s *Project, t *project.Target, admin string) error {
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return err
	}
	var left int
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s.Slug)
	err = conn.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname LIKE $1 ESCAPE '\'`, `nshc\_`+esc+`\_aws\_%`).Scan(&left)
	conn.Close(ctx)
	if err != nil {
		return err
	}
	name := instanceName(s)
	if left > 0 {
		s.Log(fmt.Sprintf("RDS instance %s kept: %d other database(s) of this project are on it", name, left))
		return nil
	}
	a, err := p.cli(ctx, s, t.Name)
	if err != nil {
		return err
	}
	err = a.run(ctx, nil, "rds", "delete-db-instance", "--db-instance-identifier", name, "--skip-final-snapshot", "--delete-automated-backups")
	if err != nil && !awsGone(err) {
		return err
	}
	s.Log("RDS instance " + name + " is being deleted; this takes a few minutes")
	if err := a.run(ctx, nil, "rds", "wait", "db-instance-deleted", "--db-instance-identifier", name); err != nil {
		return err
	}
	if id, err := a.groupID(ctx, name+"-pg", ""); err != nil {
		return err
	} else if id != "" {
		if err := a.run(ctx, nil, "ec2", "delete-security-group", "--group-id", id); err != nil && !awsGone(err) {
			return err
		}
	}
	if f, err := stateFile(s, "aws-pg.url"); err == nil {
		os.Remove(f)
	}
	s.Log("RDS instance " + name + " and its security group deleted")
	return nil
}
