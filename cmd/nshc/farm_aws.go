package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"

	"nshc/internal/farm"
	"nshc/internal/migrate"
	"nshc/internal/provider"
)

// farmRunLimit is how long one device's run may take, start to finish. The
// machine turns itself off a little later whatever happens to this command.
const farmRunLimit = 40 * time.Minute

// farmAWS is the aws command line in one region, as the aws targets use it.
type farmAWS struct {
	region  string
	account string
}

func newFarmAWS(ctx context.Context, e *migrate.Env) (farmAWS, error) {
	if _, err := exec.LookPath("aws"); err != nil {
		return farmAWS{}, errors.New("NSHC_AWS_REMOTE=1 needs the aws command line (https://aws.amazon.com/cli/), configured with credentials")
	}
	region := e.Creds.Lookup("", provider.KeyAWSRegion)
	if region == "" {
		out, _ := exec.CommandContext(ctx, "aws", "configure", "get", "region").Output()
		region = strings.TrimSpace(string(out))
	}
	if region == "" {
		return farmAWS{}, errors.New("no AWS region: set NSHC_AWS_REGION, or a region in the aws CLI's configuration")
	}
	return farmAWS{region: region}, nil
}

// run calls `aws <args>` and decodes its JSON answer into out, if out is not nil.
func (a farmAWS) run(ctx context.Context, out any, args ...string) error {
	c := exec.CommandContext(ctx, "aws", append(args, "--region", a.region, "--output", "json", "--no-cli-pager")...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("aws %s %s: %s", args[0], args[1], msg)
	}
	if out == nil || stdout.Len() == 0 {
		return nil
	}
	return json.Unmarshal(stdout.Bytes(), out)
}

// bucket returns the bucket runs keep their files in, made on first use:
// private, and emptied of anything older than a day.
func (a *farmAWS) bucket(ctx context.Context) (string, error) {
	if a.account == "" {
		var id struct{ Account string }
		if err := a.run(ctx, &id, "sts", "get-caller-identity"); err != nil {
			return "", err
		}
		a.account = id.Account
	}
	name := "nshc-farm-" + a.account + "-" + a.region
	if a.run(ctx, nil, "s3api", "head-bucket", "--bucket", name, "--expected-bucket-owner", a.account) != nil {
		args := []string{"s3api", "create-bucket", "--bucket", name}
		if a.region != "us-east-1" {
			args = append(args, "--create-bucket-configuration", "LocationConstraint="+a.region)
		}
		if err := a.run(ctx, nil, args...); err != nil && !strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") {
			return "", err
		}
	}
	if err := a.run(ctx, nil, "s3api", "put-public-access-block", "--bucket", name, "--expected-bucket-owner", a.account, "--public-access-block-configuration",
		"BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true"); err != nil {
		return "", err
	}
	life := `{"Rules":[{"ID":"runs","Status":"Enabled","Filter":{"Prefix":""},"Expiration":{"Days":1},"AbortIncompleteMultipartUpload":{"DaysAfterInitiation":1}}]}`
	if err := a.run(ctx, nil, "s3api", "put-bucket-lifecycle-configuration", "--bucket", name, "--expected-bucket-owner", a.account, "--lifecycle-configuration", life); err != nil {
		return "", err
	}
	return name, nil
}

func (a farmAWS) put(ctx context.Context, bucket, key string, b []byte) error {
	f, err := os.CreateTemp("", "nshc-farm-put-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	_, werr := f.Write(b)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	args := []string{"s3api", "put-object", "--bucket", bucket, "--key", key, "--body", name}
	if a.account != "" {
		args = append(args, "--expected-bucket-owner", a.account)
	}
	return a.run(ctx, nil, args...)
}

// get reads an object from offset on; nothing there yet is (nil, nil).
func (a farmAWS) get(ctx context.Context, bucket, key string, offset int) ([]byte, error) {
	f, err := os.CreateTemp("", "nshc-farm-get-")
	if err != nil {
		return nil, err
	}
	name := f.Name()
	f.Close()
	defer os.Remove(name)
	args := []string{"s3api", "get-object", "--bucket", bucket, "--key", key}
	if a.account != "" {
		args = append(args, "--expected-bucket-owner", a.account)
	}
	if offset > 0 {
		args = append(args, "--range", fmt.Sprintf("bytes=%d-", offset))
	}
	if err := a.run(ctx, nil, append(args, name)...); err != nil {
		if strings.Contains(err.Error(), "NoSuchKey") || strings.Contains(err.Error(), "InvalidRange") {
			return nil, nil
		}
		return nil, err
	}
	return os.ReadFile(name)
}

// presign returns a URL that reads (GET) or writes (PUT) one object for an
// hour, for a machine that holds no credentials of the account.
func (a farmAWS) presign(ctx context.Context, method, bucket, key string) (string, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(a.region))
	if err != nil {
		return "", err
	}
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return "", err
	}
	suffix := "amazonaws.com"
	if strings.HasPrefix(a.region, "cn-") {
		suffix = "amazonaws.com.cn"
	}
	u := url.URL{Scheme: "https", Host: bucket + ".s3." + a.region + "." + suffix, Path: "/" + key, RawQuery: "X-Amz-Expires=3600"}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return "", err
	}
	signed, _, err := v4.NewSigner().PresignHTTP(ctx, creds, req, "UNSIGNED-PAYLOAD", "s3", a.region, time.Now())
	return signed, err
}

func farmRunID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

var (
	nshVersionRe       = regexp.MustCompile(`\b(\d+\.\d+\.\d+)\b`)
	nshStrictVersionRe = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)
)

// resolveNshVersion picks the nsh version remote farm hosts install:
//  1. `.nsh_version` in dir or an ancestor (up to the repository root), if present;
//  2. the version of `nsh` installed on this machine;
//  3. "" (latest release) when neither is available.
func resolveNshVersion(ctx context.Context, dir string) (version, source string, err error) {
	if path, ok := findNshVersionFile(dir); ok {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", "", err
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			s := strings.TrimSpace(line)
			if s == "" || strings.HasPrefix(s, "#") {
				continue
			}
			s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
			if !nshStrictVersionRe.MatchString(s) {
				return "", "", fmt.Errorf("%s: %q is not a valid nsh version (expected e.g. 0.11.0 or v0.11.0)", path, strings.TrimSpace(line))
			}
			return s, ".nsh_version", nil
		}
		return "", "", fmt.Errorf("%s contains no version", path)
	}
	if v := nshVersion(ctx); v != "" {
		return v, "local nsh", nil
	}
	return "", "", nil
}

func findNshVersionFile(dir string) (string, bool) {
	cur, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	for {
		p := filepath.Join(cur, ".nsh_version")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		cur = parent
	}
}

func nshReleaseURL(version, asset string) string {
	if version != "" {
		return "https://github.com/longbridge/nsh/releases/download/v" + version + "/" + asset
	}
	return "https://github.com/longbridge/nsh/releases/latest/download/" + asset
}

// nshVersion is the version of the nsh on this machine, which remote
// machines install too; "" when there is none here.
func nshVersion(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "nsh", "--version").Output()
	if err != nil {
		return ""
	}
	return nshVersionRe.FindString(string(out))
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// farmEC2 runs a job on a virtual machine made for it: it installs nsh,
// fetches the bundle and the runner, runs, sends back its log and result,
// and turns itself off, which deletes it. It holds no credentials: what it
// reads and writes are four addresses that work for an hour.
func farmEC2(ctx context.Context, e *migrate.Env, job farmJob) error {
	a, err := newFarmAWS(ctx, e)
	if err != nil {
		return err
	}
	goos := job.device
	runner, err := farm.Runner(goos, "amd64")
	if err != nil {
		return err
	}
	bucket, err := a.bucket(ctx)
	if err != nil {
		return err
	}
	prefix := "runs/" + farmRunID() + "-" + job.device + "/"
	if err := a.put(ctx, bucket, prefix+"bundle.zip", job.bundle); err != nil {
		return err
	}
	if err := a.put(ctx, bucket, prefix+"runner", runner); err != nil {
		return err
	}
	urls := map[string]string{}
	for name, method := range map[string]string{"bundle.zip": "GET", "runner": "GET", "log.txt": "PUT", "result.json": "PUT"} {
		if urls[name], err = a.presign(ctx, method, bucket, prefix+name); err != nil {
			return err
		}
	}
	image, userData := "/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id", farmLinuxScript(job, urls)
	if goos == "windows" {
		image, userData = "/aws/service/ami-windows-latest/Windows_Server-2022-English-Full-Base", farmWindowsScript(job, urls)
	}
	var param struct{ Parameter struct{ Value string } }
	if err := a.run(ctx, &param, "ssm", "get-parameter", "--name", image); err != nil {
		return err
	}
	ud, err := os.CreateTemp("", "nshc-farm-userdata-")
	if err != nil {
		return err
	}
	udName := ud.Name()
	defer os.Remove(udName)
	_, werr := ud.WriteString(userData)
	cerr := ud.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	name := "nshc-farm-" + strings.TrimSuffix(strings.TrimPrefix(prefix, "runs/"), "/")
	var made struct{ Instances []struct{ InstanceId string } }
	if err := a.run(ctx, &made, "ec2", "run-instances", "--image-id", param.Parameter.Value, "--instance-type", "t3.large",
		"--count", "1", "--instance-initiated-shutdown-behavior", "terminate", "--user-data", "file://"+udName,
		"--metadata-options", "HttpTokens=required",
		"--block-device-mappings", `[{"DeviceName":"/dev/sda1","Ebs":{"VolumeSize":40,"VolumeType":"gp3","DeleteOnTermination":true}}]`,
		"--tag-specifications", `ResourceType=instance,Tags=[{Key=Name,Value=`+name+`},{Key=nshc-farm,Value=run}]`); err != nil {
		return err
	}
	if len(made.Instances) != 1 {
		return errors.New("aws ec2 run-instances made no machine")
	}
	id := made.Instances[0].InstanceId
	fmt.Printf("Machine     %s  %s  t3.large  %s  · turns itself off and is deleted when the run ends\n", id, map[bool]string{true: "Windows Server 2022", false: "Ubuntu 24.04"}[goos == "windows"], a.region)
	// Not ctx: an interrupted run still deletes the machine it made.
	defer func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := a.run(bg, nil, "ec2", "terminate-instances", "--instance-ids", id); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %s was not deleted: %v\n  delete it: aws ec2 terminate-instances --instance-ids %s --region %s\n", id, err, id, a.region)
		}
	}()

	deadline, shown := time.Now().Add(farmRunLimit+10*time.Minute), 0
	tail := func() {
		if b, _ := a.get(ctx, bucket, prefix+"log.txt", shown); len(b) > 0 {
			os.Stdout.Write(b)
			shown += len(b)
		}
	}
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
		b, err := a.get(ctx, bucket, prefix+"result.json", 0)
		if err != nil {
			return err
		}
		tail()
		if b == nil {
			continue
		}
		var r farm.Result
		if err := json.Unmarshal(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), &r); err != nil {
			return fmt.Errorf("the machine's result: %w", err)
		}
		if !r.OK {
			return errors.New(r.Note)
		}
		return nil
	}
	return fmt.Errorf("no result from %s after %s", id, farmRunLimit+10*time.Minute)
}

func farmRunnerArgs(job farmJob) []string {
	args := []string{"--on", job.device, "--code", job.code}
	if job.headless {
		args = append(args, "--headless")
	}
	if len(job.pass) > 0 {
		args = append(append(args, "--"), job.pass...)
	}
	return args
}

func farmLinuxScript(job farmJob, urls map[string]string) string {
	var args []string
	for _, a := range farmRunnerArgs(job) {
		args = append(args, shQuote(a))
	}
	nshURL := nshReleaseURL(job.nsh, "nsh-linux-x86_64.tar.gz")
	return `#!/bin/bash
shutdown -h +` + fmt.Sprint(int(farmRunLimit.Minutes())+8) + `
LOG=/var/log/nshc-farm.log
RESULT=/root/result.json
put() { curl -sS -o /dev/null -T "$1" "$2"; }
( while sleep 10; do put $LOG ` + shQuote(urls["log.txt"]) + `; done ) &
LOGPID=$!
(
  set -e
  export HOME=/root DEBIAN_FRONTEND=noninteractive
  echo "nshc farm: packages"
  apt-get update -qq
  apt-get install -y -qq curl ca-certificates xvfb libgtk-4-1 libwebkitgtk-6.0-4 gstreamer1.0-plugins-base >/dev/null
  echo "nshc farm: nsh"
  NSH_URL=` + shQuote(nshURL) + `
  curl -fsSL -o /tmp/nsh-linux-x86_64.tar.gz "$NSH_URL"
  curl -fsSL -o /tmp/nsh-linux-x86_64.tar.gz.sha256 "$NSH_URL.sha256"
  (cd /tmp && sha256sum -c nsh-linux-x86_64.tar.gz.sha256 >/dev/null)
  rm -rf /root/.nsh /tmp/nsh-extract && mkdir -p /root/.local/bin /tmp/nsh-extract
  tar -xzf /tmp/nsh-linux-x86_64.tar.gz -C /tmp/nsh-extract
  mv /tmp/nsh-extract/nsh /root/.nsh
  ln -sf /root/.nsh/bin/nsh /root/.local/bin/nsh
  export PATH=/root/.local/bin:$PATH
  nsh --version
  cd /root
  curl -fsS -o runner ` + shQuote(urls["runner"]) + `
  curl -fsS -o bundle.zip ` + shQuote(urls["bundle.zip"]) + `
  chmod +x runner
  echo "nshc farm: run"
  set +e
  timeout ` + fmt.Sprint(int(farmRunLimit.Minutes())) + `m ./runner --bundle bundle.zip --dir /root/app --result $RESULT ` + strings.Join(args, " ") + `
  echo "nshc farm: runner exit $?"
) > $LOG 2>&1
kill $LOGPID 2>/dev/null || true
wait $LOGPID 2>/dev/null || true
[ -f $RESULT ] || echo '{"device":"` + job.device + `","ok":false,"note":"the machine did not get as far as a result; its log is above"}' > $RESULT
put $LOG ` + shQuote(urls["log.txt"]) + `
put $RESULT ` + shQuote(urls["result.json"]) + `
shutdown -h now
`
}

// farmWindowsScript is what a Windows machine starts with. A window needs a
// desktop, and what a machine runs at start has none: so it signs
// Administrator in by itself, with a password made there and known to
// nobody, and restarts. The run is the first thing that session does. The
// time limit is set after the restart: Windows refuses to restart while a
// shutdown is scheduled.
func farmWindowsScript(job farmJob, urls map[string]string) string {
	runnerArgs := append([]string{"--bundle", `C:\nshc\bundle.zip`, "--dir", `C:\nshc\app`, "--result", `C:\nshc\result.json`}, farmRunnerArgs(job)...)
	argsJSON, _ := json.Marshal(runnerArgs)
	argsB64 := base64.StdEncoding.EncodeToString(argsJSON)
	nshURL := nshReleaseURL(job.nsh, "nsh-windows-x86_64.zip")
	limit := int(farmRunLimit.Minutes())
	return `<powershell>
New-Item -ItemType Directory -Force C:\nshc | Out-Null
@'
$ProgressPreference = 'SilentlyContinue'
$log = 'C:\nshc\log.txt'
$result = 'C:\nshc\result.json'
$logUrl = ` + psQuote(urls["log.txt"]) + `
function Say($text) { Add-Content -Encoding ascii -Path $log -Value $text }
function Put($file, $url) { curl.exe -sS -o NUL -T $file $url }
Set-Content C:\nshc\started 1
Say 'nshc farm: nsh'
$sender = Start-Job -ArgumentList $log, $logUrl -ScriptBlock { param($log, $url) while ($true) { Start-Sleep 10; curl.exe -sS -o NUL -T $log $url } }
try {
  $nshUrl = ` + psQuote(nshURL) + `
  $nshZip = 'C:\nshc\nsh-windows-x86_64.zip'
  $nshSum = 'C:\nshc\nsh-windows-x86_64.zip.sha256'
  curl.exe -fsSL -o $nshZip $nshUrl
  curl.exe -fsSL -o $nshSum "$nshUrl.sha256"
  $expected = ((Get-Content -Raw $nshSum).Trim() -split '\s+')[0].ToLower()
  $actual = (Get-FileHash -Algorithm SHA256 -Path $nshZip).Hash.ToLower()
  if ($actual -ne $expected) { throw "nsh checksum mismatch: got $actual want $expected" }
  if (Test-Path 'C:\nshc\nsh-dist') { Remove-Item -Recurse -Force 'C:\nshc\nsh-dist' }
  Expand-Archive -Path $nshZip -DestinationPath 'C:\nshc\nsh-dist' -Force
} catch { Say "$_" }
$env:Path = "C:\nshc\nsh-dist\nsh\bin;$env:Path"
& nsh --version *>> $log
curl.exe -fsS -o C:\nshc\runner.exe ` + psQuote(urls["runner"]) + `
curl.exe -fsS -o C:\nshc\bundle.zip ` + psQuote(urls["bundle.zip"]) + `
Say 'nshc farm: run'
$runnerArgs = @([System.Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('` + argsB64 + `')) | ConvertFrom-Json)
$quoted = ($runnerArgs | ForEach-Object { '"' + ([string]$_ -replace '(\\*)"', '$1$1\"' -replace '(\\+)$', '$1$1') + '"' }) -join ' '
$outLog = 'C:\nshc\runner.out.txt'
$errLog = 'C:\nshc\runner.err.txt'
$run = Start-Process -FilePath 'C:\nshc\runner.exe' -PassThru -WindowStyle Hidden -RedirectStandardOutput $outLog -RedirectStandardError $errLog -ArgumentList $quoted
if (-not $run.WaitForExit(` + fmt.Sprint(limit*60*1000) + `)) { taskkill /f /t /pid $run.Id | Out-Null; Say 'nshc farm: the run passed its time limit and was stopped' }
if (Test-Path $outLog) { Get-Content -Raw $outLog | Add-Content -Encoding utf8 -Path $log }
if (Test-Path $errLog) { Get-Content -Raw $errLog | Add-Content -Encoding utf8 -Path $log }
Say "nshc farm: runner exit $($run.ExitCode)"
Stop-Job $sender
if (-not (Test-Path $result)) { [IO.File]::WriteAllText($result, '{"device":"` + job.device + `","ok":false,"note":"the machine did not get as far as a result; its log is above"}') }
Put $log $logUrl
Put $result ` + psQuote(urls["result.json"]) + `
shutdown /s /t 0 /f
'@ | Set-Content -Encoding ascii C:\nshc\run.ps1
$pw = 'Nshc-' + [guid]::NewGuid().ToString('N') + '!A1'
Set-LocalUser -Name Administrator -Password (ConvertTo-SecureString $pw -AsPlainText -Force)
$wl = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon'
Set-ItemProperty $wl AutoAdminLogon '1'
Set-ItemProperty $wl DefaultUserName 'Administrator'
Set-ItemProperty $wl DefaultDomainName $env:COMPUTERNAME
Set-ItemProperty $wl DefaultPassword $pw
Set-Content -Encoding ascii C:\nshc\log.txt 'nshc farm: signing in to a desktop session'
$Error | ForEach-Object { Add-Content -Encoding ascii C:\nshc\log.txt "setup: $_" }
curl.exe -sS -o NUL -T C:\nshc\log.txt ` + psQuote(urls["log.txt"]) + `
@'
shutdown /s /t ` + fmt.Sprint((limit+8)*60) + `
Start-Sleep 120
if (Test-Path C:\nshc\started) { exit }
$d = 'C:\nshc\log.txt'
Add-Content -Encoding ascii $d 'nshc farm: no desktop session ran the script after two minutes'
Add-Content -Encoding ascii $d ((quser 2>&1 | Out-String))
$w = Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon'
Add-Content -Encoding ascii $d "AutoAdminLogon=$($w.AutoAdminLogon) user=$($w.DefaultUserName) domain=$($w.DefaultDomainName) hasPassword=$([bool]$w.DefaultPassword) count=$($w.AutoLogonCount)"
$e = $null; [void][System.Management.Automation.Language.Parser]::ParseFile('C:\nshc\run.ps1', [ref]$null, [ref]$e)
Add-Content -Encoding ascii $d "parse errors: $($e.Count) $($e | Select-Object -First 3 | Out-String)"
Add-Content -Encoding ascii $d ((Get-WinEvent -FilterHashtable @{LogName='Security'; Id=4625,4624} -MaxEvents 12 -ErrorAction SilentlyContinue | ForEach-Object { "$($_.Id) $($_.TimeCreated) type=$($_.Properties[8].Value)/$($_.Properties[10].Value) user=$($_.Properties[5].Value) status=$($_.Properties[7].Value)" } | Out-String))
curl.exe -sS -o NUL -T $d ` + psQuote(urls["log.txt"]) + `
'@ | Set-Content -Encoding ascii C:\nshc\watch.ps1
schtasks /create /tn nshc-watch /sc onstart /ru SYSTEM /tr "powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\nshc\watch.ps1" /f | Out-Null
Set-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Run' nshc 'powershell.exe -NoProfile -ExecutionPolicy Bypass -WindowStyle Hidden -File C:\nshc\run.ps1'
Restart-Computer -Force
# A machine that did not restart has no desktop to run on: it ends here.
Start-Sleep 180
shutdown /s /f /t 0
</powershell>
`
}

// deviceFarmRegion is the one region AWS Device Farm keeps its phones in.
const deviceFarmRegion = "us-west-2"

type dfUpload struct {
	Upload struct{ Arn, Url, Status, Metadata, Message string }
}

// upload sends one file to a Device Farm project and waits until the service
// has accepted it.
func (a farmAWS) upload(ctx context.Context, project, name, kind string, body []byte) (string, error) {
	var up dfUpload
	if err := a.run(ctx, &up, "devicefarm", "create-upload", "--project-arn", project, "--name", name, "--type", kind, "--content-type", "application/octet-stream"); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", up.Upload.Url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		return "", fmt.Errorf("upload of %s: %s", name, res.Status)
	}
	for range 60 {
		var got dfUpload
		if err := a.run(ctx, &got, "devicefarm", "get-upload", "--arn", up.Upload.Arn); err != nil {
			return "", err
		}
		switch got.Upload.Status {
		case "SUCCEEDED":
			return up.Upload.Arn, nil
		case "FAILED":
			return "", fmt.Errorf("Device Farm did not accept %s: %s %s", name, got.Upload.Message, got.Upload.Metadata)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return "", fmt.Errorf("Device Farm was still looking at %s after 3 minutes", name)
}

type dfDevice struct {
	Arn, Name, Os, Availability, Manufacturer string
}

// phone picks the device: the one whose name contains want, or, without
// one, the newest Android among the phones the farm keeps most of.
func (a farmAWS) phone(ctx context.Context, want string) (dfDevice, error) {
	var out struct{ Devices []dfDevice }
	if err := a.run(ctx, &out, "devicefarm", "list-devices", "--filters",
		`[{"attribute":"PLATFORM","operator":"EQUALS","values":["ANDROID"]},{"attribute":"FLEET_TYPE","operator":"EQUALS","values":["PUBLIC"]},{"attribute":"FORM_FACTOR","operator":"EQUALS","values":["PHONE"]}]`); err != nil {
		return dfDevice{}, err
	}
	major := func(d dfDevice) int { n, _ := strconv.Atoi(strings.SplitN(d.Os, ".", 2)[0]); return n }
	var fit []dfDevice
	for _, d := range out.Devices {
		switch {
		case want != "" && strings.Contains(strings.ToLower(d.Name), strings.ToLower(want)):
			fit = append(fit, d)
		case want == "" && d.Availability == "HIGHLY_AVAILABLE" && major(d) >= 9:
			fit = append(fit, d)
		}
	}
	if len(fit) == 0 {
		if want != "" {
			return dfDevice{}, fmt.Errorf("Device Farm has no Android phone named like %q; list them: aws devicefarm list-devices --region %s", want, a.region)
		}
		return dfDevice{}, errors.New("Device Farm lists no Android phone as highly available; name one with --device")
	}
	slices.SortStableFunc(fit, func(x, y dfDevice) int { return major(y) - major(x) })
	return fit[0], nil
}

// farmDeviceFarm runs a job on a phone of AWS Device Farm. The phone has a
// host next to it, a Linux machine with adb to the phone: the run installs
// nsh there, starts the backend there, and `nsh test --target android`
// drives the phone from it. The phone reaches the backend through adb.
func farmDeviceFarm(ctx context.Context, e *migrate.Env, job farmJob, want string) error {
	if _, err := exec.LookPath("aws"); err != nil {
		return errors.New("NSHC_AWS_REMOTE=1 needs the aws command line (https://aws.amazon.com/cli/), configured with credentials")
	}
	a := farmAWS{region: deviceFarmRegion}
	runner, err := farm.Runner("linux", "amd64")
	if err != nil {
		return err
	}
	var projects struct{ Projects []struct{ Arn, Name string } }
	if err := a.run(ctx, &projects, "devicefarm", "list-projects"); err != nil {
		return err
	}
	project := ""
	for _, p := range projects.Projects {
		if p.Name == "nshc-farm" {
			project = p.Arn
		}
	}
	if project == "" {
		var made struct{ Project struct{ Arn string } }
		if err := a.run(ctx, &made, "devicefarm", "create-project", "--name", "nshc-farm"); err != nil {
			return err
		}
		project = made.Project.Arn
	}
	dev, err := a.phone(ctx, want)
	if err != nil {
		return err
	}
	fmt.Printf("Phone       %s  Android %s  %s  · metered by the minute\n", dev.Name, dev.Os, a.region)

	// The test package: Device Farm takes it as tests of a kind it knows, and
	// the test spec, not that kind, says what runs.
	var pkg bytes.Buffer
	zw := zip.NewWriter(&pkg)
	for name, body := range map[string][]byte{
		"bundle.zip": job.bundle, "runner": runner, "requirements.txt": []byte("pytest\n"),
		"host.sh":            []byte(farmDeviceFarmHost(job)),
		"tests/test_nshc.py": []byte("def test_nshc():\n    pass\n"),
	} {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0o755)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := w.Write(body); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	id := farmRunID()
	pkgArn, err := a.upload(ctx, project, "nshc-"+id+".zip", "APPIUM_WEB_PYTHON_TEST_PACKAGE", pkg.Bytes())
	if err != nil {
		return err
	}
	specArn, err := a.upload(ctx, project, "nshc-"+id+".yml", "APPIUM_WEB_PYTHON_TEST_SPEC", []byte(farmDeviceFarmSpec(job)))
	if err != nil {
		return err
	}
	sel, _ := json.Marshal(map[string]any{"filters": []map[string]any{{"attribute": "ARN", "operator": "IN", "values": []string{dev.Arn}}}, "maxDevices": 1})
	var run struct {
		Run struct{ Arn, Status, Result, Message string }
	}
	if err := a.run(ctx, &run, "devicefarm", "schedule-run", "--project-arn", project, "--name", "nshc-"+id,
		"--device-selection-configuration", string(sel),
		"--test", "type=APPIUM_WEB_PYTHON,testPackageArn="+pkgArn+",testSpecArn="+specArn,
		"--execution-configuration", fmt.Sprintf("jobTimeoutMinutes=%d,videoCapture=false", int(farmRunLimit.Minutes()))); err != nil {
		return err
	}
	arn := run.Run.Arn
	stopped := false
	defer func() {
		if !stopped {
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if err := a.run(bg, nil, "devicefarm", "stop-run", "--arn", arn); err != nil {
				fmt.Fprintf(os.Stderr, "warning: Device Farm run %s was not stopped: %v\n  stop it: aws devicefarm stop-run --arn %s --region %s\n", arn, err, arn, a.region)
			}
		}
	}()
	last := ""
	for deadline := time.Now().Add(farmRunLimit + 20*time.Minute); time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(15 * time.Second):
		}
		if err := a.run(ctx, &run, "devicefarm", "get-run", "--arn", arn); err != nil {
			return err
		}
		if run.Run.Status != last {
			last = run.Run.Status
			fmt.Printf("Run         %s\n", strings.ToLower(last))
		}
		if last == "COMPLETED" {
			break
		}
	}
	if last != "COMPLETED" {
		return fmt.Errorf("the run did not complete in %s", farmRunLimit+20*time.Minute)
	}
	stopped = true

	// What the host wrote: its output, and the runner's result among the
	// files it kept.
	var arts struct {
		Artifacts []struct{ Name, Type, Extension, Url string }
	}
	if err := a.run(ctx, &arts, "devicefarm", "list-artifacts", "--arn", arn, "--type", "FILE"); err != nil {
		return err
	}
	fetch := func(u string) []byte {
		res, err := http.Get(u)
		if err != nil {
			return nil
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return b
	}
	var result *farm.Result
	for _, art := range arts.Artifacts {
		switch art.Type {
		case "TESTSPEC_OUTPUT":
			os.Stdout.Write(fetch(art.Url))
		case "CUSTOMER_ARTIFACT":
			b := fetch(art.Url)
			zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				continue
			}
			for _, f := range zr.File {
				if strings.HasSuffix(f.Name, "nshc-result.json") {
					if r, err := f.Open(); err == nil {
						var got farm.Result
						if json.NewDecoder(r).Decode(&got) == nil {
							result = &got
						}
						r.Close()
					}
				}
			}
		}
	}
	switch {
	case result == nil:
		return fmt.Errorf("the host did not get as far as a result (Device Farm: %s %s); its output is above", strings.ToLower(run.Run.Result), run.Run.Message)
	case !result.OK:
		return errors.New(result.Note)
	}
	return nil
}

// The Ubuntu 24.04 base files a Device Farm host borrows its C library from
// when its own is older than nsh needs, and the tool that points nsh at it.
const (
	nobleBaseURL = "https://cdimage.ubuntu.com/ubuntu-base/releases/24.04/release/ubuntu-base-24.04.3-base-amd64.tar.gz"
	nobleBaseSum = "6bc2cde3930ad088b3bb46fa45279e96d25bc3810f209850ecbe4722711874f9"
	patchelfURL  = "https://github.com/NixOS/patchelf/releases/download/0.18.0/patchelf-0.18.0-x86_64.tar.gz"
	patchelfSum  = "ce84f2447fb7a8679e58bc54a20dc2b01b37b5802e12c57eece772a6f14bf3f0"
	// Google's command line tools, for the one Android platform a host may lack.
	cmdlineToolsURL = "https://dl.google.com/android/repository/commandlinetools-linux-11076708_latest.zip"
	cmdlineToolsSum = "2d2d50857e4eb553af5a6dc3ad507a17adf43d115264b1afc116f95c92e5e258"
)

// farmDeviceFarmSpec is the test spec: two steps of the script the package
// carries.
func farmDeviceFarmSpec(job farmJob) string {
	return `version: 0.1
android_test_host: amazon_linux_2023
phases:
  install:
    commands:
      - devicefarm-cli use java 17
      - bash $DEVICEFARM_TEST_PACKAGE_PATH/host.sh setup
  test:
    commands:
      - bash $DEVICEFARM_TEST_PACKAGE_PATH/host.sh run
artifacts:
  - $DEVICEFARM_LOG_DIR
`
}

// farmDeviceFarmHost is what the host next to the phone runs.
func farmDeviceFarmHost(job farmJob) string {
	var args []string
	for _, a := range farmRunnerArgs(job) {
		if a != "--headless" { // a phone has its own screen
			args = append(args, shQuote(a))
		}
	}
	nshURL := nshReleaseURL(job.nsh, "nsh-linux-x86_64.tar.gz")
	return `#!/bin/bash
set -e
B=$HOME/.nshc-bin
R=$HOME/.nshc-noble
LD=$R/usr/lib/x86_64-linux-gnu
SDK=$HOME/.nshc-sdk
export PATH=$B:$HOME/.local/bin:$PATH

# Point every program nsh installed at the borrowed C library.
repoint() {
  [ -x $B/patchelf ] || return 0
  find $HOME/.nsh -type f -perm -u+x | while read -r f; do
    if $B/patchelf --print-interpreter "$f" >/dev/null 2>&1; then
      $B/patchelf --set-interpreter $LD/ld-linux-x86-64.so.2 --force-rpath --set-rpath $LD "$f"
    fi
  done
}

case "$1" in
setup)
  mkdir -p $B $R $HOME/.local/bin
  NSH_URL=` + shQuote(nshURL) + `
  curl -fsSL -o /tmp/nsh-linux-x86_64.tar.gz "$NSH_URL"
  curl -fsSL -o /tmp/nsh-linux-x86_64.tar.gz.sha256 "$NSH_URL.sha256"
  (cd /tmp && sha256sum -c nsh-linux-x86_64.tar.gz.sha256 >/dev/null)
  rm -rf $HOME/.nsh /tmp/nsh-extract && mkdir -p /tmp/nsh-extract
  tar -xzf /tmp/nsh-linux-x86_64.tar.gz -C /tmp/nsh-extract
  mv /tmp/nsh-extract/nsh $HOME/.nsh
  ln -sf $HOME/.nsh/bin/nsh $HOME/.local/bin/nsh
  if ! nsh --version >/dev/null 2>&1; then
    echo "nshc farm: this host's C library ($(ldd --version | head -1)) is older than nsh needs; borrowing Ubuntu 24.04's"
    curl -fsSL -o /tmp/noble.tgz ` + nobleBaseURL + `
    echo "` + nobleBaseSum + `  /tmp/noble.tgz" | sha256sum -c - >/dev/null
    tar -xzf /tmp/noble.tgz -C $R 2>/dev/null || true
    curl -fsSL -o /tmp/patchelf.tgz ` + patchelfURL + `
    echo "` + patchelfSum + `  /tmp/patchelf.tgz" | sha256sum -c - >/dev/null
    tar -xzf /tmp/patchelf.tgz -C $B --strip-components=2 ./bin/patchelf
    repoint
  fi
  nsh --version
  nsh component add android
  repoint
  # nsh builds its development host against one Android platform. A host
  # that lacks it gets an SDK of its own: the host's tools, and that platform.
  if [ ! -f "$ANDROID_HOME/platforms/android-36/android.jar" ]; then
    echo "nshc farm: adding the Android platform nsh builds against"
    mkdir -p $SDK
    for d in "$ANDROID_HOME"/*; do [ "$(basename "$d")" = platforms ] || ln -sfn "$d" $SDK/; done
    mkdir -p $SDK/platforms
    for d in "$ANDROID_HOME"/platforms/*; do [ -e "$d" ] && ln -sfn "$d" $SDK/platforms/; done
    curl -fsSL -o /tmp/cmdline.zip ` + cmdlineToolsURL + `
    echo "` + cmdlineToolsSum + `  /tmp/cmdline.zip" | sha256sum -c - >/dev/null
    rm -rf /tmp/cmdline && mkdir -p /tmp/cmdline && (cd /tmp/cmdline && unzip -q /tmp/cmdline.zip)
    yes | /tmp/cmdline/cmdline-tools/bin/sdkmanager --sdk_root=$SDK "platforms;android-36" >/dev/null
    ls $SDK $SDK/platforms $SDK/build-tools 2>/dev/null | tr '\n' ' '; echo
  fi
  ;;
run)
  if [ -d $SDK ]; then export ANDROID_HOME=$SDK ANDROID_SDK_ROOT=$SDK; fi
  cp $DEVICEFARM_TEST_PACKAGE_PATH/runner $HOME/nshc-runner
  chmod +x $HOME/nshc-runner
  $HOME/nshc-runner --bundle $DEVICEFARM_TEST_PACKAGE_PATH/bundle.zip --dir $HOME/nshc-app --device $DEVICEFARM_DEVICE_UDID --result $DEVICEFARM_LOG_DIR/nshc-result.json ` + strings.Join(args, " ") + `
  ;;
esac
`
}
