package watch

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"nshc/internal/project"
)

// What Enable makes, all in one region and all named after the canary:
//
//   - a CloudWatch Synthetics canary, with the Lambda function AWS makes for it;
//   - the function's IAM role: it writes its artifacts, logs and metrics;
//   - its log group and a private bucket for artifacts, both emptied after KeepDays;
//   - an SNS topic with one mail address, and the alarm that writes to it.
//
// Disable deletes every one of them.

// Runner calls `aws <args>` in the watch's region (provider.AWSRunner).
type Runner func(ctx context.Context, out any, args ...string) error

// Cloud makes and removes watches with one aws command line.
type Cloud struct {
	Run Runner
	Log func(string)
	// Poll is the wait between two looks at something that takes a while, and
	// Settle how long a new IAM role takes to be known; tests shorten both.
	Poll, Settle time.Duration
}

var nameRe = regexp.MustCompile(`[^a-z0-9]+`)

// Name is the canary's name for a project: at most 21 characters, so that
// the name AWS gives the function ("cwsyn-<name>-<uuid>") is not cut short.
func Name(slug string) string {
	s := strings.Trim(nameRe.ReplaceAllString(strings.ToLower(slug), "-"), "-")
	if len(s) > 16 || s == "" {
		h := sha256.Sum256([]byte(slug))
		s = strings.Trim(s[:min(9, len(s))], "-") + "-" + hex.EncodeToString(h[:3])
		s = strings.TrimPrefix(s, "-")
	}
	return "nshc-" + s
}

func resource(name string) string    { return "nshc-watch-" + strings.TrimPrefix(name, "nshc-") }
func bucket(w *project.Watch) string { return resource(w.Name) + "-" + w.Account + "-" + w.Region }
func has(err error, codes ...string) bool {
	for _, c := range codes {
		if err != nil && strings.Contains(err.Error(), c) {
			return true
		}
	}
	return false
}

// gone says whether err is AWS reporting that the thing is not there.
func gone(err error) bool {
	return has(err, "ResourceNotFoundException", "NoSuchEntity", "NoSuchBucket", "(NotFound)", "(404)")
}

// Account is the account the credentials belong to.
func (c Cloud) Account(ctx context.Context) (string, error) {
	var id struct{ Account string }
	err := c.Run(ctx, &id, "sts", "get-caller-identity")
	return id.Account, err
}

type canary struct {
	Canary struct {
		EngineArn string
		Status    struct{ State, StateReason string }
		Tags      map[string]string
	}
}

// Find returns the address a canary of that name watches, and whether there
// is one at all.
func (c Cloud) Find(ctx context.Context, name string) (url string, found bool, err error) {
	var got canary
	if err := c.Run(ctx, &got, "synthetics", "get-canary", "--name", name); gone(err) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	return got.Canary.Tags["nshc-url"], true, nil
}

var runtimeRe = regexp.MustCompile(`^syn-nodejs-([0-9]+)\.([0-9]+)$`)

// runtime is the newest Node.js runtime without a browser that AWS still
// takes. A name written down here would stop working in a year or two.
func (c Cloud) runtime(ctx context.Context) (string, error) {
	var got struct {
		RuntimeVersions []struct {
			VersionName     string
			DeprecationDate any
		}
	}
	if err := c.Run(ctx, &got, "synthetics", "describe-runtime-versions"); err != nil {
		return "", err
	}
	best, name := -1, ""
	for _, v := range got.RuntimeVersions {
		m := runtimeRe.FindStringSubmatch(v.VersionName)
		if m == nil || v.DeprecationDate != nil {
			continue
		}
		var major, minor int
		fmt.Sscan(m[1], &major)
		fmt.Sscan(m[2], &minor)
		if n := major*1000 + minor; n > best {
			best, name = n, v.VersionName
		}
	}
	if name == "" {
		return "", errors.New("CloudWatch Synthetics offers no syn-nodejs runtime in this region; choose another with --region")
	}
	return name, nil
}

// ErrTaken is Enable's answer when the role's name is in use. Nothing was
// made, and Disable must not follow: it would delete what someone else uses.
var ErrTaken = errors.New("nothing was made")

// Enable makes the watch w. Before the first thing is made the caller has
// saved w, so that Disable can clean up whatever became of this call, unless
// it is ErrTaken.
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

func (c Cloud) Enable(ctx context.Context, w *project.Watch, site bool) error {
	rate, err := Rate(time.Duration(w.Minutes) * time.Minute)
	if err != nil {
		return err
	}
	runtime, err := c.runtime(ctx)
	if err != nil {
		return err
	}
	res, bkt := resource(w.Name), bucket(w)
	partition := awsPartition(w.Region)

	// The role first: its name is the one thing here that another region can
	// have taken, and AWS refuses a second one.
	const trust = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"lambda.amazonaws.com"},"Action":"sts:AssumeRole"}]}`
	var role struct{ Role struct{ Arn string } }
	if err := c.Run(ctx, &role, "iam", "create-role", "--role-name", res, "--assume-role-policy-document", trust); has(err, "EntityAlreadyExists") {
		return fmt.Errorf("%w: account %s already has an IAM role %s. Roles are shared by all regions, so this app may be watched from another one: `nshc watch disable --region <that region>` ends it there", ErrTaken, w.Account, res)
	} else if err != nil {
		return err
	}
	if err := c.Run(ctx, nil, "iam", "put-role-policy", "--role-name", res, "--policy-name", "canary", "--policy-document", rolePolicy(partition, w)); err != nil {
		return err
	}

	args := []string{"s3api", "create-bucket", "--bucket", bkt}
	if w.Region != "us-east-1" {
		args = append(args, "--create-bucket-configuration", "LocationConstraint="+w.Region)
	}
	if err := c.Run(ctx, nil, args...); err != nil && !has(err, "BucketAlreadyOwnedByYou") {
		return err
	}
	if err := c.Run(ctx, nil, "s3api", "put-public-access-block", "--bucket", bkt, "--public-access-block-configuration",
		"BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true"); err != nil {
		return err
	}
	life := fmt.Sprintf(`{"Rules":[{"ID":"nshc","Status":"Enabled","Filter":{"Prefix":""},"Expiration":{"Days":%d},"AbortIncompleteMultipartUpload":{"DaysAfterInitiation":1}}]}`, KeepDays)
	if err := c.Run(ctx, nil, "s3api", "put-bucket-lifecycle-configuration", "--bucket", bkt, "--lifecycle-configuration", life); err != nil {
		return err
	}

	var topic struct{ TopicArn string }
	if err := c.Run(ctx, &topic, "sns", "create-topic", "--name", res); err != nil {
		return err
	}
	if err := c.Run(ctx, nil, "sns", "subscribe", "--topic-arn", topic.TopicArn, "--protocol", "email", "--notification-endpoint", w.Email); err != nil {
		return err
	}
	c.Log("bucket, role and mail topic made; the canary takes a minute")

	if err := wait(ctx, c.Settle); err != nil {
		return err
	}
	file, err := canaryInput(w, runtime, rate, role.Role.Arn, site)
	if err != nil {
		return err
	}
	defer os.Remove(file)
	if err := c.Run(ctx, nil, "synthetics", "create-canary", "--cli-input-json", "file://"+file); err != nil {
		return err
	}
	made, err := c.state(ctx, w.Name, "READY")
	if err != nil {
		return err
	}
	// Before the first run, or the function makes the group itself and its
	// logs are kept, and billed, for good.
	group, err := logGroup(made)
	if err != nil {
		return err
	}
	if err := c.Run(ctx, nil, "logs", "create-log-group", "--log-group-name", group); err != nil && !has(err, "ResourceAlreadyExistsException") {
		return err
	}
	if err := c.Run(ctx, nil, "logs", "put-retention-policy", "--log-group-name", group, "--retention-in-days", fmt.Sprint(KeepDays)); err != nil {
		return err
	}
	if err := c.Run(ctx, nil, "cloudwatch", "put-metric-alarm", "--alarm-name", res,
		"--alarm-description", w.URL+" failed two checks in a row (nshc watch)",
		"--namespace", "CloudWatchSynthetics", "--metric-name", "SuccessPercent", "--dimensions", "Name=CanaryName,Value="+w.Name,
		"--statistic", "Average", "--period", fmt.Sprint(w.Minutes*60), "--evaluation-periods", "2", "--datapoints-to-alarm", "2",
		"--threshold", "100", "--comparison-operator", "LessThanThreshold", "--treat-missing-data", "missing",
		"--alarm-actions", topic.TopicArn, "--ok-actions", topic.TopicArn); err != nil {
		return err
	}
	return c.Run(ctx, nil, "synthetics", "start-canary", "--name", w.Name)
}

func rolePolicy(partition string, w *project.Watch) string {
	type stmt struct {
		Effect    string
		Action    []string
		Resource  string
		Condition any `json:",omitempty"`
	}
	b, _ := json.Marshal(struct {
		Version   string
		Statement []stmt
	}{"2012-10-17", []stmt{
		{"Allow", []string{"s3:PutObject", "s3:GetObject"}, "arn:" + partition + ":s3:::" + bucket(w) + "/*", nil},
		{"Allow", []string{"s3:GetBucketLocation"}, "arn:" + partition + ":s3:::" + bucket(w), nil},
		{"Allow", []string{"s3:ListAllMyBuckets"}, "*", nil},
		{"Allow", []string{"logs:CreateLogStream", "logs:PutLogEvents", "logs:CreateLogGroup"},
			fmt.Sprintf("arn:%s:logs:%s:%s:log-group:/aws/lambda/cwsyn-%s-*", partition, w.Region, w.Account, w.Name), nil},
		{"Allow", []string{"cloudwatch:PutMetricData"}, "*", map[string]any{"StringEquals": map[string]string{"cloudwatch:namespace": "CloudWatchSynthetics"}}},
	}})
	return string(b)
}

// canaryInput writes the arguments of create-canary to a file.
func canaryInput(w *project.Watch, runtime, rate, role string, site bool) (string, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("index.js")
	if err != nil {
		return "", err
	}
	if _, err := f.Write(script); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	schedule := map[string]any{"Expression": rate, "RetryConfig": map[string]int{"MaxRetries": 0}}
	if w.Until > 0 {
		schedule["DurationInSeconds"] = w.Until - w.Created
	}
	in, _ := json.Marshal(map[string]any{
		"Name":               w.Name,
		"Code":               map[string]string{"ZipFile": base64.StdEncoding.EncodeToString(buf.Bytes()), "Handler": "index.handler"},
		"ArtifactS3Location": "s3://" + bucket(w) + "/runs",
		"ExecutionRoleArn":   role,
		"RuntimeVersion":     runtime,
		"Schedule":           schedule,
		"RunConfig": map[string]any{
			"TimeoutInSeconds": TimeoutSeconds, "MemoryInMB": MemoryMB, "ActiveTracing": false,
			"EnvironmentVariables": map[string]string{"NSHC_WATCH_URL": w.URL, "NSHC_WATCH_SITE": siteFlag(site)},
		},
		"SuccessRetentionPeriodInDays": KeepDays,
		"FailureRetentionPeriodInDays": KeepDays,
		"ProvisionedResourceCleanup":   "AUTOMATIC",
		"Tags":                         map[string]string{"nshc-watch": w.Name, "nshc-url": w.URL},
	})
	tmp, err := os.CreateTemp("", "nshc-canary-*.json")
	if err != nil {
		return "", err
	}
	defer tmp.Close()
	_, err = tmp.Write(in)
	return tmp.Name(), err
}

func logGroup(c canary) (string, error) {
	// arn:aws:lambda:<region>:<account>:function:<name>[:<version>]
	p := strings.Split(c.Canary.EngineArn, ":")
	if len(p) < 7 || p[6] == "" {
		return "", fmt.Errorf("the canary has no function (%q)", c.Canary.EngineArn)
	}
	return "/aws/lambda/" + p[6], nil
}

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// state waits until the canary is in one of the states.
func (c Cloud) state(ctx context.Context, name string, want ...string) (canary, error) {
	var got canary
	for range 100 {
		got = canary{}
		if err := c.Run(ctx, &got, "synthetics", "get-canary", "--name", name); err != nil {
			return got, err
		}
		s := got.Canary.Status
		for _, w := range want {
			if s.State == w {
				return got, nil
			}
		}
		if s.State == "ERROR" {
			return got, fmt.Errorf("canary %s: %s", name, s.StateReason)
		}
		if err := wait(ctx, c.Poll); err != nil {
			return got, err
		}
	}
	return got, fmt.Errorf("canary %s is still %s, want %s", name, got.Canary.Status.State, strings.Join(want, " or "))
}

// Disable deletes everything Enable makes for w, whatever is there of it.
// Doing it again after a failure goes on where it stopped.
func (c Cloud) Disable(ctx context.Context, w *project.Watch) error {
	// In another account nothing would be found, and nothing deleted.
	if account, err := c.Account(ctx); err != nil {
		return err
	} else if account != w.Account {
		return fmt.Errorf("the watch is in AWS account %s and these credentials are of %s; nothing was deleted", w.Account, account)
	}
	res := resource(w.Name)
	// The alarm first: deleting the canary is not an outage.
	if err := c.Run(ctx, nil, "cloudwatch", "delete-alarms", "--alarm-names", res); err != nil && !gone(err) {
		return err
	}

	// The canary next: it is what costs. While it is being made it can be
	// neither stopped nor deleted.
	var got canary
	err := c.Run(ctx, &got, "synthetics", "get-canary", "--name", w.Name)
	if err != nil && !gone(err) {
		return err
	}
	if err == nil {
		settled := []string{"READY", "RUNNING", "STOPPED", "ERROR"}
		if got, err = c.state(ctx, w.Name, settled...); err != nil && !gone(err) {
			return err
		}
		if err == nil {
			if got.Canary.Status.State == "RUNNING" {
				if err := c.Run(ctx, nil, "synthetics", "stop-canary", "--name", w.Name); err != nil && !gone(err) {
					return err
				}
				if _, err := c.state(ctx, w.Name, "STOPPED", "READY", "ERROR"); err != nil && !gone(err) {
					return err
				}
			}
			if err := c.Run(ctx, nil, "synthetics", "delete-canary", "--name", w.Name, "--delete-lambda"); err != nil && !gone(err) {
				return err
			}
			for i := 0; ; i++ {
				if _, found, err := c.Find(ctx, w.Name); err != nil {
					return err
				} else if !found {
					break
				}
				if i == 100 {
					return fmt.Errorf("canary %s is still being deleted; run the command again in a minute", w.Name)
				}
				if err := wait(ctx, c.Poll); err != nil {
					return err
				}
			}
		}
		c.Log("canary " + w.Name + " deleted")
	}

	var groups struct {
		LogGroups []struct{ LogGroupName string }
	}
	if err := c.Run(ctx, &groups, "logs", "describe-log-groups", "--log-group-name-prefix", "/aws/lambda/cwsyn-"+w.Name+"-"); err != nil {
		return err
	}
	for _, g := range groups.LogGroups {
		// The rest of the name is AWS's UUID: "nshc-a" must not take the
		// logs of a canary called "nshc-a-b".
		if !uuidRe.MatchString(strings.TrimPrefix(g.LogGroupName, "/aws/lambda/cwsyn-"+w.Name+"-")) {
			continue
		}
		if err := c.Run(ctx, nil, "logs", "delete-log-group", "--log-group-name", g.LogGroupName); err != nil && !gone(err) {
			return err
		}
	}
	partition := awsPartition(w.Region)
	for _, args := range [][]string{
		{"iam", "delete-role-policy", "--role-name", res, "--policy-name", "canary"},
		{"iam", "delete-role", "--role-name", res},
		{"sns", "delete-topic", "--topic-arn", fmt.Sprintf("arn:%s:sns:%s:%s:%s", partition, w.Region, w.Account, res)},
		{"s3", "rb", "s3://" + bucket(w), "--force"},
	} {
		if err := c.Run(ctx, nil, args...); err != nil && !gone(err) {
			return err
		}
	}
	c.Log("alarm, mail topic, logs, role and bucket deleted")
	return nil
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Status is what AWS says about a watch now.
type Status struct {
	State   string // of the canary: RUNNING, STOPPED, ...
	Alarm   string // OK, ALARM, INSUFFICIENT_DATA; "" when there is none
	Pending bool   // the mail address has not been confirmed
	Runs    []Run  // the last ones, newest first
}

// Run is one run of the canary.
type Run struct {
	At     string
	OK     bool
	Reason string
}

// Status asks for it. It only reads.
func (c Cloud) Status(ctx context.Context, w *project.Watch) (Status, error) {
	var s Status
	var got canary
	if err := c.Run(ctx, &got, "synthetics", "get-canary", "--name", w.Name); err != nil {
		return s, err
	}
	s.State = got.Canary.Status.State
	var runs struct {
		CanaryRuns []struct {
			Status   struct{ State, StateReason string }
			Timeline struct{ Started string }
		}
	}
	if err := c.Run(ctx, &runs, "synthetics", "get-canary-runs", "--name", w.Name, "--max-results", "5"); err != nil {
		return s, err
	}
	for _, r := range runs.CanaryRuns {
		if r.Status.State != "RUNNING" {
			reason, _, _ := strings.Cut(r.Status.StateReason, "\n") // a stack trace follows
			s.Runs = append(s.Runs, Run{At: r.Timeline.Started, OK: r.Status.State == "PASSED", Reason: reason})
		}
	}
	sort.SliceStable(s.Runs, func(i, j int) bool { return s.Runs[i].At > s.Runs[j].At })
	var alarms struct{ MetricAlarms []struct{ StateValue string } }
	if err := c.Run(ctx, &alarms, "cloudwatch", "describe-alarms", "--alarm-names", resource(w.Name)); err != nil {
		return s, err
	}
	if len(alarms.MetricAlarms) > 0 {
		s.Alarm = alarms.MetricAlarms[0].StateValue
	}
	partition := awsPartition(w.Region)
	var subs struct {
		Subscriptions []struct{ SubscriptionArn string }
	}
	if err := c.Run(ctx, &subs, "sns", "list-subscriptions-by-topic", "--topic-arn", fmt.Sprintf("arn:%s:sns:%s:%s:%s", partition, w.Region, w.Account, resource(w.Name))); err != nil {
		return s, err
	}
	s.Pending = true
	for _, x := range subs.Subscriptions {
		s.Pending = s.Pending && !strings.HasPrefix(x.SubscriptionArn, "arn:")
	}
	return s, nil
}
