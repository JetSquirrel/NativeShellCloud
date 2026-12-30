package migrate

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nshc/internal/backend"
	"nshc/internal/entry"
	"nshc/internal/project"
)

// TestNshAppAcrossClouds is a round trip driven by the real client: one nsh app,
// generated once with one endpoint, used before and after each migration.
// Cloudflare ends are the generated Worker (in Node, on the SQLite file nshc
// deployed); the AWS end is the entry function on PostgreSQL with RLS. Only
// what listens on the endpoint changes, as a DNS switch would do.
func TestNshAppAcrossClouds(t *testing.T) {
	nsh, err := exec.LookPath("nsh")
	if err != nil {
		t.Skip("nsh not installed")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	addr := fmt.Sprintf("127.0.0.1:%d", port)

	dir := filepath.Join(t.TempDir(), "cross")
	must(project.Init(dir, "a@example.com", "127.0.0.1"))
	must((&project.State{Endpoint: "http://" + addr}).Save(dir))
	mf := filepath.Join(dir, project.MembersFile)
	m, err := project.LoadMembers(mf)
	must(err)
	m.Members = append(m.Members, project.Member{Email: "b@example.com", Role: "member"})
	must(project.SaveMembers(mf, m))
	t.Cleanup(func() {
		for _, tg := range newEnv(t, dir).S.Targets {
			if tg.Kind == "aws" {
				_ = backend.DropPGDatabase(context.Background(), admin, tg.Locator)
			}
		}
	})
	must(newEnv(t, dir).Deploy(ctx, "cf"))
	digest, err := project.SourceDigest(dir)
	must(err)
	client, err := os.ReadFile(filepath.Join(dir, "generated", "cloud.ts"))
	must(err)

	server, _ := filepath.Abs("../gen/testdata/dev_server.mjs")
	// worker serves a Cloudflare target with the generated Worker.
	worker := func(target string) func() {
		tg := newEnv(t, dir).S.Target(target)
		srv := exec.Command(node, "--no-warnings", server, filepath.Join(dir, "generated", "cf"), fmt.Sprint(port))
		srv.Env = append(os.Environ(), "TEST_CODE=424242", "D1_FILE="+filepath.Join(dir, tg.Locator))
		stdout, err := srv.StdoutPipe()
		must(err)
		srv.Stderr = os.Stderr
		must(srv.Start())
		ready := make(chan bool, 1)
		go func() { ready <- bufio.NewScanner(stdout).Scan() }()
		select {
		case ok := <-ready:
			if !ok {
				t.Fatal("worker server exited before listening")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("worker server did not start")
		}
		return func() { srv.Process.Kill(); srv.Wait() }
	}
	// awsEntry serves an AWS target with the entry function.
	awsEntry := func(target string) func() {
		e := newEnv(t, dir)
		b, err := e.Open(ctx, e.S.Target(target))
		must(err)
		h, err := entry.New(b, entry.Options{DevCode: "424242"})
		must(err)
		ln, err := net.Listen("tcp", addr)
		must(err)
		srv := &http.Server{Handler: h}
		go srv.Serve(ln)
		return func() { srv.Close(); b.Close() }
	}
	phase := func(file string) {
		t.Helper()
		spec, err := os.ReadFile(filepath.Join("testdata", file))
		must(err)
		must(os.WriteFile(filepath.Join(dir, file), spec, 0o644))
		c := exec.Command(nsh, "test", file)
		c.Dir = dir
		out, err := c.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "1 passed, 0 failed") {
			t.Fatalf("%s: %v\n%s", file, err, out)
		}
		t.Logf("%s: passed", file)
	}

	stop := worker("cf-01")
	phase("phase1_cf.test.tsx")
	stop()

	must(newEnv(t, dir).Migrate(ctx, Options{To: "aws"}))
	stop = awsEntry("aws-01")
	phase("phase2_aws.test.tsx")
	stop()
	stop = worker("cf-01")
	phase("phase2_old_cf.test.tsx")
	stop()

	must(newEnv(t, dir).Migrate(ctx, Options{To: "cf"}))
	stop = worker("cf-02")
	phase("phase3_cf.test.tsx")
	stop()

	// The app was never rebuilt or regenerated differently along the way.
	after, err := project.SourceDigest(dir)
	must(err)
	if after != digest {
		t.Fatal("business source changed during the round trip")
	}
	now, err := os.ReadFile(filepath.Join(dir, "generated", "cloud.ts"))
	must(err)
	if string(now) != string(client) {
		t.Fatal("generated client changed during the round trip")
	}
}
