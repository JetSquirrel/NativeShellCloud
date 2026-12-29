package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"nshc/internal/project"
)

// The checks tell an app that is up from each way of not being up.
func TestProbe(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	for _, tc := range []struct {
		name, state string
		me, home    int
		site, ok    bool
		mail, want  string
	}{
		{"up", "open", 401, 200, true, true, `{"state":"ok"}`, ""},
		{"an entry that says nothing of mail", "open", 401, 200, true, true, "", ""},
		{"no mail set up", "open", 401, 200, true, true, `{"state":"not_configured"}`, ""},
		{"mail fails", "open", 401, 200, true, false, `{"state":"failing","since":1798416000000}`, "sign-in codes are mailed: mail has failed since 2026-12-28T00:00:00.000Z"},
		{"no site to look at", "open", 401, 404, false, true, "", ""},
		{"writes refused", "frozen", 401, 200, true, false, "", "write state frozen"},
		{"anyone is let in", "open", 200, 200, true, false, "", "want 401"},
		{"home page gone", "open", 401, 404, true, false, "", "GET / answered HTTP 404"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Header.Get("Authorization") != "" {
					t.Errorf("the checks sent %s %s with a credential or a body", r.Method, r.URL)
				}
				switch r.URL.Path {
				case "/api/health":
					health := fmt.Sprintf(`{"ok":true,"write_state":%q`, tc.state)
					if tc.mail != "" {
						health += `,"mail":` + tc.mail
					}
					fmt.Fprint(w, health+"}")
				case "/api/auth/me":
					w.WriteHeader(tc.me)
					fmt.Fprint(w, `{"error":"unauthenticated"}`)
				default:
					w.Header().Set("content-type", "text/html; charset=utf-8")
					w.WriteHeader(tc.home)
					fmt.Fprint(w, "<p>hello")
				}
			}))
			defer srv.Close()
			r, err := Probe(context.Background(), srv.URL, tc.site)
			if err != nil {
				t.Fatal(err)
			}
			if r.OK != tc.ok || !strings.Contains(r.Problems(), tc.want) {
				t.Fatalf("ok %v, problems %q", r.OK, r.Problems())
			}
		})
	}
	r, err := Probe(context.Background(), "http://127.0.0.1:1", false)
	if err != nil || r.OK || !strings.Contains(r.Problems(), "no answer") {
		t.Fatalf("nothing listening: %+v %v", r, err)
	}
}

// As a canary, the script passes by returning and fails by throwing.
func TestHandler(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	c := exec.Command(node, "-e", `require("./index.js").handler().then(() => console.log("passed"), (e) => console.log("failed: " + e.message))`)
	c.Env = append(os.Environ(), "NSHC_WATCH_URL=http://127.0.0.1:1")
	out, err := c.Output()
	if err != nil || !strings.Contains(string(out), "failed: the backend answers") {
		t.Fatalf("%s %v", out, err)
	}
}

func TestPublicAndRate(t *testing.T) {
	for _, bad := range []string{"http://todo.example.org", "https://localhost", "https://LOCALHOST.", "https://127.0.0.1:8787", "https://10.0.0.4", "https://100.64.0.1", "https://224.0.0.1", "https://[::1]", "https://mac.local", "https://MAC.LOCAL.", "https://intranet"} {
		if Public(bad) == nil {
			t.Errorf("%s passed as public", bad)
		}
	}
	if err := Public("https://todo.example.org"); err != nil {
		t.Error(err)
	}
	for d, want := range map[time.Duration]string{time.Minute: "rate(1 minute)", 5 * time.Minute: "rate(5 minutes)", time.Hour: "rate(1 hour)", 0: "", 90 * time.Second: "", 2 * time.Hour: ""} {
		if got, err := Rate(d); got != want || (err == nil) != (want != "") {
			t.Errorf("Rate(%s) = %q, %v", d, got, err)
		}
	}
}

func TestName(t *testing.T) {
	seen := map[string]bool{}
	for _, slug := range []string{"todo", "my_todo", "a_very_long_project_name_one", "a_very_long_project_name_two", "_", "待办"} {
		n := Name(slug)
		if len(n) > 21 || seen[n] || strings.HasSuffix(n, "-") || strings.Contains(n, "--") {
			t.Errorf("Name(%q) = %q", slug, n)
		}
		seen[n] = true
	}
	w := &project.Watch{Name: Name("a_very_long_project_name_one"), Account: "000000000000", Region: "ap-southeast-1"}
	if b := bucket(w); len(b) > 63 {
		t.Errorf("bucket name %s has %d characters", b, len(b))
	}
}

// The estimate comes from the price list of the region, never from its free
// tier, and falls back to the highest prices known.
func TestPrices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/ap-east-1/") {
			http.NotFound(w, r)
			return
		}
		products, terms := map[string]any{}, map[string]any{}
		for i, p := range [][2]string{{"APE1-CW:Canary-runs", "0.0022"}, {"Global-CW:Canary-runs", "9"}, {"APE1-CW:AlarmMonitorUsage", "0.10"},
			{"APE1-CW:HighResAlarmMonitorUsage", "7"}, {"APE1-CW:MetricMonitorUsage", "0.30"}, {"APE1-DataProcessing-Bytes", "0.80"}} {
			sku := fmt.Sprint("S", i)
			products[sku] = map[string]any{"attributes": map[string]string{"usagetype": p[0]}}
			terms[sku] = map[string]any{"t": map[string]any{"priceDimensions": map[string]any{
				"a": map[string]any{"beginRange": "0", "pricePerUnit": map[string]string{"USD": p[1]}},
				"b": map[string]any{"beginRange": "10000", "pricePerUnit": map[string]string{"USD": "99"}}}}}
		}
		json.NewEncoder(w).Encode(map[string]any{"products": products, "terms": map[string]any{"OnDemand": terms}})
	}))
	defer srv.Close()
	p := ReadPrices(context.Background(), srv.URL, "ap-east-1")
	if (p != Prices{Run: 0.0022, Alarm: 0.10, Metric: 0.30, LogGB: 0.80, Listed: true}) {
		t.Fatalf("%+v", p)
	}
	e := EstimateMonth(p, 5*time.Minute)
	if e.Runs != 8928 || math.Abs(e.Canary-19.64) > 0.01 || e.Total() < e.Canary+e.Lambda {
		t.Fatalf("%+v", e)
	}
	if one := EstimateMonth(p, time.Minute); one.Total() < 4*e.Total() {
		t.Errorf("every minute costs %.2f, every five %.2f", one.Total(), e.Total())
	}
	if p := ReadPrices(context.Background(), srv.URL, "xx-none-1"); p != dearest {
		t.Errorf("no list: %+v", p)
	}
}

const uuid = "01234567-89ab-cdef-0123-456789abcdef"

// account is an AWS account that remembers what is in it. fail names a call
// ("synthetics start-canary") that is refused.
type account struct {
	t     *testing.T
	id    string
	fail  string
	has   map[string]bool
	state string
	calls []string
	input map[string]any // of create-canary
}

func (a *account) run(_ context.Context, out any, args ...string) error {
	call := args[0] + " " + args[1]
	a.calls = append(a.calls, strings.Join(args, " "))
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 {
			return args[i+1]
		}
		return ""
	}
	if call == a.fail {
		return errors.New("aws " + call + ": An error occurred (AccessDenied)")
	}
	answer := func(s string) error {
		if out == nil {
			return nil
		}
		return json.Unmarshal([]byte(s), out)
	}
	drop := func(key, code string) error {
		if !a.has[key] {
			return errors.New("An error occurred (" + code + ")")
		}
		delete(a.has, key)
		return nil
	}
	switch call {
	case "sts get-caller-identity":
		return answer(`{"Account":"` + a.id + `"}`)
	case "synthetics describe-runtime-versions":
		return answer(`{"RuntimeVersions":[{"VersionName":"syn-nodejs-5.5"},{"VersionName":"syn-nodejs-5.10"},{"VersionName":"syn-nodejs-6.0","DeprecationDate":"2026-01-01"},{"VersionName":"syn-nodejs-puppeteer-19.1"}]}`)
	case "s3api create-bucket":
		a.has["bucket "+flag("--bucket")] = true
	case "s3api put-public-access-block", "s3api put-bucket-lifecycle-configuration", "iam put-role-policy", "logs put-retention-policy", "sns subscribe":
	case "iam create-role":
		a.has["role "+flag("--role-name")] = true
		return answer(`{"Role":{"Arn":"arn:aws:iam::000000000000:role/r"}}`)
	case "sns create-topic":
		arn := "arn:aws:sns:ap-east-1:" + a.id + ":" + flag("--name")
		a.has["topic "+arn] = true
		return answer(`{"TopicArn":"` + arn + `"}`)
	case "synthetics create-canary":
		b, err := os.ReadFile(strings.TrimPrefix(flag("--cli-input-json"), "file://"))
		if err != nil {
			a.t.Fatal(err)
		}
		if err := json.Unmarshal(b, &a.input); err != nil {
			a.t.Fatal(err)
		}
		a.has["canary"], a.state = true, "READY"
	case "synthetics get-canary":
		if !a.has["canary"] {
			return errors.New("An error occurred (ResourceNotFoundException)")
		}
		return answer(`{"Canary":{"EngineArn":"arn:aws:lambda:ap-east-1:0:function:cwsyn-nshc-todo-` + uuid + `:1","Status":{"State":"` + a.state + `"}}}`)
	case "synthetics start-canary":
		a.state = "RUNNING"
	case "synthetics stop-canary":
		a.state = "STOPPED"
	case "synthetics delete-canary":
		if a.state == "RUNNING" {
			return errors.New("An error occurred (ConflictException)")
		}
		return drop("canary", "ResourceNotFoundException")
	case "logs create-log-group":
		a.has["logs "+flag("--log-group-name")] = true
	case "logs describe-log-groups":
		var gs []string
		for k := range a.has {
			if g, ok := strings.CutPrefix(k, "logs "); ok && strings.HasPrefix(g, flag("--log-group-name-prefix")) {
				gs = append(gs, `{"LogGroupName":"`+g+`"}`)
			}
		}
		return answer(`{"logGroups":[` + strings.Join(gs, ",") + `]}`)
	case "logs delete-log-group":
		return drop("logs "+flag("--log-group-name"), "ResourceNotFoundException")
	case "cloudwatch put-metric-alarm":
		a.has["alarm "+flag("--alarm-name")] = true
	case "cloudwatch delete-alarms":
		delete(a.has, "alarm "+flag("--alarm-names"))
	case "iam delete-role-policy":
		if !a.has["role "+flag("--role-name")] {
			return errors.New("An error occurred (NoSuchEntity)")
		}
	case "iam delete-role":
		return drop("role "+flag("--role-name"), "NoSuchEntity")
	case "sns delete-topic":
		delete(a.has, "topic "+flag("--topic-arn"))
	case "s3 rb":
		return drop("bucket "+strings.TrimPrefix(args[2], "s3://"), "NoSuchBucket")
	default:
		a.t.Errorf("unexpected call: aws %s", strings.Join(args, " "))
	}
	return nil
}

func fixture(t *testing.T) (*account, Cloud, *project.Watch) {
	a := &account{t: t, id: "000000000000", has: map[string]bool{}}
	return a, Cloud{Run: a.run, Log: func(string) {}}, &project.Watch{Name: "nshc-todo", URL: "https://todo.example.org",
		Email: "a@x.io", Account: a.id, Region: "ap-east-1", Minutes: 5, Created: 1000}
}

// What is made is what the estimate was for, and disable leaves nothing.
func TestEnableThenDisable(t *testing.T) {
	ctx := context.Background()
	a, c, w := fixture(t)
	w.Until = w.Created + 30*86400
	// Someone else's canary, whose name begins with ours.
	other := "logs /aws/lambda/cwsyn-nshc-todo-two-" + uuid
	a.has[other] = true
	if err := c.Enable(ctx, w, true); err != nil {
		t.Fatal(err)
	}
	if a.state != "RUNNING" || len(a.has) != 7 {
		t.Fatalf("state %s, made %v", a.state, a.has)
	}
	run, sched := a.input["RunConfig"].(map[string]any), a.input["Schedule"].(map[string]any)
	if run["TimeoutInSeconds"] != float64(TimeoutSeconds) || run["MemoryInMB"] != float64(MemoryMB) || run["ActiveTracing"] != false {
		t.Errorf("run config %v", run)
	}
	if sched["Expression"] != "rate(5 minutes)" || sched["DurationInSeconds"] != float64(30*86400) || sched["RetryConfig"].(map[string]any)["MaxRetries"] != 0.0 {
		t.Errorf("schedule %v", sched)
	}
	if a.input["RuntimeVersion"] != "syn-nodejs-5.10" {
		t.Errorf("runtime %v", a.input["RuntimeVersion"])
	}
	at := func(part string) int {
		return slices.IndexFunc(a.calls, func(s string) bool { return strings.HasPrefix(s, part) })
	}
	if r := at("logs put-retention-policy"); r < 0 || r > at("synthetics start-canary") {
		t.Error("the canary started before its logs had an end")
	}
	if at("s3api put-bucket-lifecycle-configuration") < 0 {
		t.Error("results are kept for good")
	}
	if err := c.Disable(ctx, w); err != nil {
		t.Fatal(err)
	}
	if len(a.has) != 1 || !a.has[other] {
		t.Errorf("left behind, or not ours: %v", a.has)
	}
	if err := c.Disable(ctx, w); err != nil {
		t.Errorf("a second time: %v", err)
	}
}

// Whichever step fails, disable then removes all that was made before it.
func TestNothingIsLeftAfterAFailure(t *testing.T) {
	a, c, w := fixture(t)
	if err := c.Enable(context.Background(), w, false); err != nil {
		t.Fatal(err)
	}
	steps := map[string]bool{}
	for _, s := range a.calls {
		f := strings.Fields(s)
		steps[f[0]+" "+f[1]] = true
	}
	for step := range steps {
		if step == "synthetics get-canary" {
			continue // disable needs it too
		}
		a, c, w := fixture(t)
		a.fail = step
		if err := c.Enable(context.Background(), w, false); err == nil {
			t.Errorf("%s was refused and enable said nothing", step)
		}
		a.fail = ""
		if err := c.Disable(context.Background(), w); err != nil || len(a.has) > 0 {
			t.Errorf("after %s failed: %v, left %v", step, err, a.has)
		}
	}
}

// With other credentials everything looks gone. That is not "deleted".
func TestDisableInAnotherAccount(t *testing.T) {
	a, c, w := fixture(t)
	if err := c.Enable(context.Background(), w, false); err != nil {
		t.Fatal(err)
	}
	a.id = "111111111111"
	if err := c.Disable(context.Background(), w); err == nil || !strings.Contains(err.Error(), "nothing was deleted") {
		t.Fatalf("%v", err)
	}
	if !a.has["canary"] {
		t.Error("the canary was deleted")
	}
}
