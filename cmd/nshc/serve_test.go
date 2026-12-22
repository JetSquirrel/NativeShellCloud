package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nshc/internal/migrate"
	"nshc/internal/project"
)

// A local Cloudflare target is served by its generated Worker under Node,
// with the site's files in front of it, and the Worker stops with the command.
func TestServeCloudflareTarget(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	dir := filepath.Join(t.TempDir(), "site")
	if err := project.InitSite(dir, "a@x.io"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	e.Yes, e.Out = true, io.Discard
	if err := e.Deploy(ctx, "cf"); err != nil {
		t.Fatal(err)
	}
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	done := make(chan error, 1)
	go func() { done <- cmdServe(ctx, dir, []string{"--addr", addr, "--dev-code", "123456"}) }()
	get := func(path string) (int, string) {
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.Get("http://" + addr + path)
		if err != nil {
			return 0, err.Error()
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if code, _ := get("/api/health"); code == 200 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("serve ended: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("serve did not answer")
		}
		time.Sleep(100 * time.Millisecond)
	}
	for path, want := range map[string]int{"/": 200, "/index.html": 307, "/nope": 404, "/api/todos": 401} {
		if code, body := get(path); code != want {
			t.Errorf("GET %s = %d, want %d (%s)", path, code, want, body)
		}
	}
	if _, body := get("/"); !strings.Contains(body, "<h1>site</h1>") {
		t.Errorf("home page: %s", body)
	}
	// The site's own 404 page, by way of the Worker.
	if _, body := get("/nope"); !strings.Contains(body, "Not found") {
		t.Errorf("404 page: %s", body)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop")
	}
}
