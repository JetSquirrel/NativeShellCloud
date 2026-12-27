package main

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"nshc/internal/entry"
	"nshc/internal/migrate"
	"nshc/internal/project"
	"nshc/internal/watch"
)

//go:embed cf_serve.mjs
var cfServeScript string

// serveCF runs the generated Worker of a local Cloudflare target under Node,
// on the target's SQLite file, and listens on addr. A request for a file of
// the site is answered here and never reaches the Worker, as on Cloudflare;
// every other request goes to the Worker, which asks for the site's 404 page
// when it has nothing to say.
func serveCF(ctx context.Context, e *migrate.Env, dir string, t *project.Target, addr, devCode string, rec *watch.Local) error {
	if strings.HasPrefix(t.Locator, "d1:") {
		return fmt.Errorf("%s is a real D1 database; it is served by its deployed Worker at %s", t.Name, t.URL())
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return errors.New("serving a Cloudflare target locally runs its generated Worker under Node; install Node 24 or newer")
	}
	if _, err := migrate.Generate(dir, e.P); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "nshc-serve-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	script := filepath.Join(tmp, "cf_serve.mjs")
	if err := os.WriteFile(script, []byte(cfServeScript), 0o600); err != nil {
		return err
	}
	var site fs.FS
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "DEV_CODE", "SITE_ORIGIN", "FILES_DIR", "APP_NAME":
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "APP_NAME="+filepath.Base(dir))
	if s := e.P.App.Site; s != nil {
		site = os.DirFS(filepath.Join(dir, filepath.FromSlash(s.Dir)))
		// The Worker's ASSETS binding: files, and the 404 page for the rest.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		assets := &http.Server{Handler: entry.SiteHandler(site), ReadHeaderTimeout: 10 * time.Second}
		go assets.Serve(ln)
		defer assets.Close()
		env = append(env, "SITE_ORIGIN=http://"+ln.Addr().String())
	}
	if dir, ok := strings.CutPrefix(t.Files, "dir:"); ok {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(e.Dir, filepath.FromSlash(dir))
		}
		env = append(env, "FILES_DIR="+dir)
	}
	if devCode != "" {
		env = append(env, "DEV_CODE="+devCode)
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, node, "--no-warnings", script, filepath.Join(abs, "generated", "cf"), filepath.Join(abs, t.Locator), fmt.Sprint(port))
	cmd.Env = env
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "listening ") {
				close(ready)
				break
			}
		}
		for sc.Scan() {
		}
		exited <- cmd.Wait()
	}()
	stopWorker := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
		}
	}
	defer stopWorker()
	select {
	case <-ready:
	case err := <-exited:
		return fmt.Errorf("the Worker did not start under Node (it needs Node 24 or newer): %v", err)
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(20 * time.Second):
		return errors.New("the Worker did not start under Node within 20 seconds")
	}
	worker := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if site != nil && !strings.HasPrefix(r.URL.Path, "/api/") && entry.ServeSiteFile(site, w, r) {
			return
		}
		worker.ServeHTTP(w, r)
	})
	fmt.Printf("nshc serve: Worker of %s (%s) on http://%s/api/\n", t.Name, t.Kind, addr)
	srv := &http.Server{Addr: addr, Handler: rec.Handler(h), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		select {
		case <-ctx.Done():
		case <-exited:
		}
		srv.Close()
	}()
	err = srv.ListenAndServe()
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}
