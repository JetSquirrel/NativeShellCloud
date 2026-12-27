package provider

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

var (
	fakeAWSBinOnce sync.Once
	fakeAWSBinDir  string
	fakeAWSBinErr  error
)

// TestMain intercepts invocations when this test binary is copied onto PATH
// as a fake `aws` executable, keeping AWS CLI unit tests 100% pure Go and
// cross-platform (Linux, macOS, Windows) with no shell dependency.
func TestMain(m *testing.M) {
	if mode := os.Getenv("NSHC_FAKE_AWS_MODE"); mode != "" {
		os.Exit(runFakeAWS(mode, os.Args[1:]))
	}
	code := m.Run()
	if fakeAWSBinDir != "" {
		_ = os.RemoveAll(fakeAWSBinDir)
	}
	os.Exit(code)
}

func ensureFakeAWSBin() (string, error) {
	fakeAWSBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "nshc-fake-aws-")
		if err != nil {
			fakeAWSBinErr = err
			return
		}
		exe, err := os.Executable()
		if err != nil {
			fakeAWSBinErr = err
			return
		}
		name := "aws"
		if runtime.GOOS == "windows" {
			name = "aws.exe"
		}
		dst := filepath.Join(dir, name)
		src, err := os.Open(exe)
		if err != nil {
			fakeAWSBinErr = err
			return
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			src.Close()
			fakeAWSBinErr = err
			return
		}
		_, cerr := io.Copy(out, src)
		src.Close()
		werr := out.Close()
		if cerr != nil {
			fakeAWSBinErr = cerr
			return
		}
		if werr != nil {
			fakeAWSBinErr = werr
			return
		}
		fakeAWSBinDir = dir
	})
	return fakeAWSBinDir, fakeAWSBinErr
}

// installFakeAWS puts a copy of the current test binary as `aws` (or `aws.exe`
// on Windows) first on PATH and configures per-test state in a fresh TempDir.
func installFakeAWS(t *testing.T, mode string, env map[string]string) string {
	t.Helper()
	binDir, err := ensureFakeAWSBin()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("NSHC_FAKE_AWS_MODE", mode)
	t.Setenv("NSHC_FAKE_AWS_DIR", dir)
	for k, v := range env {
		t.Setenv(k, v)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func runFakeAWS(mode string, args []string) int {
	dir := os.Getenv("NSHC_FAKE_AWS_DIR")
	sub := ""
	if len(args) >= 2 {
		sub = args[0] + " " + args[1]
	}
	appendCall := func(line string) {
		f, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err == nil {
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
	switch mode {
	case "setup":
		appendCall(strings.Join(args, " "))
		switch sub {
		case "configure get":
			fmt.Println("xx-test-1")
		case "sts get-caller-identity":
			fmt.Printf(`{"Account":"000000000000","Arn":%q}`+"\n", os.Getenv("NSHC_FAKE_AWS_ARN"))
		case "ec2 describe-vpcs":
			fmt.Println(`{"Vpcs":[{"VpcId":"vpc-1"}]}`)
		case "iam simulate-principal-policy":
			if os.Getenv("NO_SIMULATE") != "" {
				fmt.Fprintln(os.Stderr, "An error occurred (AccessDenied)")
				return 254
			}
			denied := strings.Fields(os.Getenv("NSHC_FAKE_AWS_DENIED"))
			var evals []string
			on := false
			for _, a := range args {
				if a == "--action-names" {
					on = true
					continue
				}
				if strings.HasPrefix(a, "--") {
					on = false
				}
				if !on {
					continue
				}
				dec := "allowed"
				if slices.Contains(denied, a) {
					dec = "implicitDeny"
				}
				evals = append(evals, fmt.Sprintf(`{"EvalActionName":%q,"EvalDecision":%q}`, a, dec))
			}
			fmt.Printf(`{"EvaluationResults":[%s]}`+"\n", strings.Join(evals, ","))
		case "sesv2 get-email-identity":
			verified := strings.Fields(os.Getenv("NSHC_FAKE_AWS_VERIFIED"))
			id := ""
			if len(args) >= 4 {
				id = args[3]
			}
			if slices.Contains(verified, id) {
				fmt.Println(`{"VerifiedForSendingStatus":true}`)
			} else {
				fmt.Fprintln(os.Stderr, "An error occurred (NotFoundException)")
				return 254
			}
		case "sesv2 get-account":
			fmt.Println(`{"ProductionAccessEnabled":false}`)
		case "rds describe-db-instances", "dynamodb list-tables", "lambda list-functions", "iam list-roles":
			fmt.Println(`{}`)
		default:
			fmt.Fprintf(os.Stderr, "unexpected call: %s\n", strings.Join(args, " "))
			return 1
		}
		return 0

	case "deploy":
		appendCall(sub)
		fileExists := func(name string) bool {
			_, err := os.Stat(filepath.Join(dir, name))
			return err == nil
		}
		touch := func(name string) {
			_ = os.WriteFile(filepath.Join(dir, name), nil, 0o644)
		}
		copyFile := func(src, dst string) {
			if b, err := os.ReadFile(src); err == nil {
				_ = os.WriteFile(dst, b, 0o644)
			}
		}
		switch sub {
		case "configure get":
			fmt.Println("xx-test-1")
		case "sts get-caller-identity":
			fmt.Println(`{"Account":"123456789012"}`)
		case "iam put-role-policy":
			var name, doc string
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--policy-name" {
					name = args[i+1]
				} else if args[i] == "--policy-document" {
					doc = args[i+1]
				}
			}
			if name != "" {
				_ = os.WriteFile(filepath.Join(dir, "policy-"+name), []byte(doc), 0o644)
			}
		case "iam get-role":
			if !fileExists("role") {
				fmt.Fprintln(os.Stderr, "An error occurred (NoSuchEntity)")
				return 254
			}
			fmt.Println(`{"Role":{"Arn":"arn:role"}}`)
		case "iam create-role":
			touch("role")
			fmt.Println(`{"Role":{"Arn":"arn:role"}}`)
		case "lambda get-function":
			if !fileExists("fn") {
				fmt.Fprintln(os.Stderr, "An error occurred (ResourceNotFoundException)")
				return 254
			}
		case "lambda create-function", "lambda update-function-code":
			touch("fn")
			for _, a := range args {
				if p, ok := strings.CutPrefix(a, "fileb://"); ok {
					copyFile(p, filepath.Join(dir, "entry.zip"))
				} else if p, ok := strings.CutPrefix(a, "file://"); ok {
					copyFile(p, filepath.Join(dir, "env.json"))
				}
			}
		case "lambda update-function-configuration":
			for _, a := range args {
				if p, ok := strings.CutPrefix(a, "file://"); ok {
					copyFile(p, filepath.Join(dir, "env.json"))
				}
			}
		case "lambda get-function-url-config":
			if !fileExists("url") {
				fmt.Fprintln(os.Stderr, "An error occurred (ResourceNotFoundException)")
				return 254
			}
			fmt.Println(`{"FunctionUrl":"https://abc.lambda-url.test/"}`)
		case "lambda create-function-url-config":
			touch("url")
			fmt.Println(`{"FunctionUrl":"https://abc.lambda-url.test/"}`)
		case "lambda add-permission":
			key := ""
			if len(args) >= 4 {
				key = args[3]
			}
			if fileExists("perm-" + key) {
				fmt.Fprintln(os.Stderr, "An error occurred (ResourceConflictException)")
				return 254
			}
			touch("perm-" + key)
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "unknown fake aws mode %q\n", mode)
	return 1
}
