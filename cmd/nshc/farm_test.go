package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Where a device runs: on this machine unless the account is switched on,
// and then only the devices this machine does not have go elsewhere.
func TestFarmPlace(t *testing.T) {
	for _, d := range []string{"headless", "web", "tui", "macos", "ios", "linux", "windows", "android"} {
		if got := farmPlace(d, false); got != "here" {
			t.Errorf("%s without the switch runs %s", d, got)
		}
	}
	want := map[string]string{"headless": "here", "web": "here", "tui": "here", "ios": "here", "android": "devicefarm", "linux": "ec2", "windows": "ec2"}
	want[runtime.GOOS] = "here"
	for d, w := range want {
		if got := farmPlace(d, true); got != w {
			t.Errorf("%s with the switch runs %s, want %s", d, got, w)
		}
	}
}

// What a remote machine is given to run: the same runner arguments in each
// system's quoting, a time limit of its own, and nothing that is a credential.
func TestFarmScripts(t *testing.T) {
	job := farmJob{device: "linux", code: "123456", headless: true, pass: []string{"--filter", "it's a test"}, nsh: "0.11.0"}
	urls := map[string]string{"bundle.zip": "https://b.example/bundle?X=1&Y=2", "runner": "https://b.example/runner?X=1", "log.txt": "https://b.example/log?X=1", "result.json": "https://b.example/result?X=1"}
	linux := farmLinuxScript(job, urls)
	for _, part := range []string{"shutdown -h +48", "https://github.com/longbridge/nsh/releases/download/v0.11.0/nsh-linux-x86_64.tar.gz", "sha256sum -c nsh-linux-x86_64.tar.gz.sha256", `'--on' 'linux' '--code' '123456' '--headless' '--' '--filter' 'it'\''s a test'`,
		"'https://b.example/bundle?X=1&Y=2'", "timeout 40m ./runner", "shutdown -h now"} {
		if !strings.Contains(linux, part) {
			t.Errorf("the Linux script lacks %q:\n%s", part, linux)
		}
	}
	if strings.Contains(linux, "install.sh") {
		t.Errorf("the Linux script should download and verify the release directly, not pipe install.sh:\n%s", linux)
	}
	job.device = "windows"
	windows := farmWindowsScript(job, urls)
	wantArgs, _ := json.Marshal([]string{"--bundle", `C:\nshc\bundle.zip`, "--dir", `C:\nshc\app`, "--result", `C:\nshc\result.json`, "--on", "windows", "--code", "123456", "--headless", "--", "--filter", "it's a test"})
	wantB64 := base64.StdEncoding.EncodeToString(wantArgs)
	for _, part := range []string{"shutdown /s /t 2880", "https://github.com/longbridge/nsh/releases/download/v0.11.0/nsh-windows-x86_64.zip", "Get-FileHash -Algorithm SHA256", wantB64,
		"'https://b.example/bundle?X=1&Y=2'", "WaitForExit(2400000)", "shutdown /s /t 0 /f", "Set-LocalUser"} {
		if !strings.Contains(windows, part) {
			t.Errorf("the Windows script lacks %q:\n%s", part, windows)
		}
	}
	if strings.Contains(windows, "install.ps1") {
		t.Errorf("the Windows script should download and verify the release directly, not invoke install.ps1:\n%s", windows)
	}
	// Here-string breakouts and cmd.exe metacharacters in pass-through args are base64-encoded, never interpolated.
	evilJob := job
	evilJob.pass = []string{"foo\n'@; calc.exe & %OS%"}
	evilWin := farmWindowsScript(evilJob, urls)
	if strings.Contains(evilWin, "calc.exe") || strings.Contains(evilWin, "cmd.exe") {
		t.Errorf("Windows script interpolated untrusted args:\n%s", evilWin)
	}
	job.device = "android"
	host := farmDeviceFarmHost(job)
	for _, part := range []string{`'--on' 'android' '--code' '123456' '--' '--filter' 'it'\''s a test'`, nobleBaseSum, patchelfSum, cmdlineToolsSum, "sha256sum -c nsh-linux-x86_64.tar.gz.sha256"} {
		if !strings.Contains(host, part) {
			t.Errorf("the Device Farm host script lacks %q:\n%s", part, host)
		}
	}
	if strings.Contains(host, "--headless") || strings.Contains(host, "install.sh") {
		t.Errorf("the Device Farm host script:\n%s", host)
	}
	for name, script := range map[string]string{"linux": linux, "windows": windows, "android": host, "spec": farmDeviceFarmSpec(job)} {
		for _, bad := range []string{"AWS_SECRET", "AWS_ACCESS_KEY", "aws_session_token"} {
			if strings.Contains(script, bad) {
				t.Errorf("the %s script names %s", name, bad)
			}
		}
	}
}

func TestFarmArguments(t *testing.T) {
	dir := t.TempDir()
	for args, want := range map[string]string{
		"--on fridge":   "not a device",
		"--on ,":        "names no device",
		"--code abc":    "6 digits",
		"extra":         "takes no arguments",
		"--on headless": "no nsh.json",
	} {
		err := cmdFarm(context.Background(), dir, strings.Fields(args))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("nshc farm %s: %v, want %q", args, err, want)
		}
	}
}

func TestResolveNshVersion(t *testing.T) {
	root := t.TempDir()
	// Stop upward search at .git so host filesystem never leaks in.
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "apps", "todo")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".nsh_version"), []byte("# pinned for CI\nv0.12.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v, src, err := resolveNshVersion(context.Background(), sub)
	if err != nil || v != "0.12.3" || src != ".nsh_version" {
		t.Fatalf("parent .nsh_version: got (%q, %q, %v), want (0.12.3, .nsh_version, nil)", v, src, err)
	}
	if err := os.WriteFile(filepath.Join(sub, ".nsh_version"), []byte("0.13.0-rc.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v, src, err = resolveNshVersion(context.Background(), sub)
	if err != nil || v != "0.13.0-rc.1" || src != ".nsh_version" {
		t.Fatalf("local .nsh_version: got (%q, %q, %v), want (0.13.0-rc.1, .nsh_version, nil)", v, src, err)
	}
	if err := os.WriteFile(filepath.Join(sub, ".nsh_version"), []byte("0.13.0; rm -rf /\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resolveNshVersion(context.Background(), sub); err == nil {
		t.Fatal("invalid .nsh_version was accepted")
	}
}
