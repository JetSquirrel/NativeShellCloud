package migrate

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nshc/internal/project"
)

// TestNshTodoApp runs the template as a real nsh app against the generated
// Worker: nsh check, then nsh test, whose steps sign in with an email code and
// add, toggle and delete a todo over HTTP. Headless by default; set
// NSHC_E2E_TARGETS (e.g. "macos,tui,web,ios") to repeat it on real hosts.
func TestNshTodoApp(t *testing.T) {
	nsh, err := exec.LookPath("nsh")
	if err != nil {
		t.Skip("nsh not installed")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	dir := filepath.Join(t.TempDir(), "todo")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(project.Init(dir, "a@example.com", "127.0.0.1"))
	must((&project.State{Endpoint: fmt.Sprintf("http://127.0.0.1:%d", port)}).Save(dir))
	p, err := project.Load(dir, "")
	must(err)
	_, err = Generate(dir, p)
	must(err)
	spec, err := os.ReadFile("testdata/App.test.tsx")
	must(err)
	must(os.WriteFile(filepath.Join(dir, "App.test.tsx"), spec, 0o644))

	chk := exec.Command(nsh, "check")
	chk.Dir = dir
	if out, err := chk.CombinedOutput(); err != nil {
		t.Fatalf("nsh check: %v\n%s", err, out)
	}

	server, _ := filepath.Abs("../gen/testdata/dev_server.mjs")
	run := func(target string) {
		// A fresh server per run: each starts from invited members and no rows.
		srv := exec.Command(node, "--no-warnings", server, filepath.Join(dir, "generated", "cf"), fmt.Sprint(port), "a@example.com", "b@example.com")
		srv.Env = append(os.Environ(), "TEST_CODE=424242")
		if target == "web" {
			srv.Env = append(srv.Env, "TEST_CORS=1")
		}
		stdout, err := srv.StdoutPipe()
		must(err)
		srv.Stderr = os.Stderr
		must(srv.Start())
		defer func() { srv.Process.Kill(); srv.Wait() }()
		ready := make(chan bool, 1)
		go func() { ready <- bufio.NewScanner(stdout).Scan() }()
		select {
		case ok := <-ready:
			if !ok {
				t.Fatal("test server exited before listening")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("test server did not start")
		}
		args := []string{"test"}
		if target != "headless" {
			args = append(args, "--target", target)
		}
		c := exec.Command(nsh, args...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "3 passed, 0 failed") {
			t.Fatalf("nsh test (%s): %v\n%s", target, err, out)
		}
		t.Logf("%s: 3 passed", target)
	}
	targets := []string{"headless"}
	if v := os.Getenv("NSHC_E2E_TARGETS"); v != "" {
		targets = append(targets, strings.Split(v, ",")...)
	}
	for _, target := range targets {
		run(target)
	}
}
