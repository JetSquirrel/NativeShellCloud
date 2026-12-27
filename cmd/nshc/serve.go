package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"nshc/internal/entry"
	"nshc/internal/migrate"
	"nshc/internal/watch"
)

// cmdServe runs a target's entry locally: the entry function of an AWS
// target, or the generated Worker of a local Cloudflare target under Node.
// Both speak the same protocol, so the same app build works against either.
func cmdServe(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8787", "listen address (keep it on loopback)")
	target := fs.String("target", "", "target name (default: the active one)")
	dev := fs.String("dev-code", "", "issue this 6-digit code instead of mailing a random one (local runs only)")
	watched, greptime := watchFlags(fs)
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return fmt.Errorf("nshc serve takes no arguments, got %q", pos[0])
	}
	// An interrupt ends the listener and, with it, what it started.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		return err
	}
	t := e.S.ActiveTarget()
	if *target != "" {
		t = e.S.Target(*target)
	}
	if t == nil {
		return errors.New("no such target; run `nshc status`")
	}
	if t.Status == "destroyed" {
		return fmt.Errorf("%s was destroyed", t.Name)
	}
	if *dev != "" {
		if !regexp.MustCompile(`^[0-9]{6}$`).MatchString(*dev) {
			return errors.New("--dev-code must be 6 digits")
		}
		fmt.Fprintf(os.Stderr, "warning: every sign-in code is %s; never expose this listener\n", *dev)
	}
	if _, err := watchArgs(*watched, *greptime); err != nil {
		return err
	}
	var rec *watch.Local
	if *watched {
		if rec, err = openLocal(ctx, e, *greptime, true); err != nil {
			return err
		}
		defer rec.Close()
		// Ensure cancel() runs before rec.Close() on return (LIFO defer).
		defer cancel()
		probeAddr := *addr
		if host, port, err := net.SplitHostPort(*addr); err == nil {
			switch host {
			case "", "0.0.0.0":
				probeAddr = net.JoinHostPort("127.0.0.1", port)
			case "::":
				probeAddr = net.JoinHostPort("::1", port)
			}
		}
		go watchServed(ctx, rec, "http://"+probeAddr, e.P.App.Site != nil)
	}
	if t.Kind == "cf" {
		return serveCF(ctx, e, dir, t, *addr, *dev, rec)
	}
	b, err := e.Open(ctx, t)
	if err != nil {
		return err
	}
	defer b.Close()
	// A web build under `nsh dev` is a page of another port of this machine.
	o := entry.Options{DevCode: *dev, StartFloor: entry.DefaultStartFloor, Origins: e.P.App.Origins, DevOrigins: true}
	if o.Storages = e.P.App.Storages(); len(o.Storages) > 0 {
		store, err := e.Files(ctx, t)
		if err != nil {
			return err
		}
		if store == nil {
			return fmt.Errorf("%s was deployed before cloud.ts had a storage; run `nshc deploy` first", t.Name)
		}
		o.Files = store
	}
	if *dev == "" {
		// No mail service locally: the code is printed where the operator sees it.
		o.Mail = func(_ context.Context, to, code string) error {
			fmt.Fprintf(os.Stderr, "sign-in code for %s: %s\n", to, code)
			return nil
		}
	}
	if s := e.P.App.Site; s != nil {
		o.Site = os.DirFS(filepath.Join(dir, filepath.FromSlash(s.Dir)))
	}
	h, err := entry.New(b, o)
	if err != nil {
		return err
	}
	fmt.Printf("nshc serve: entry of %s (%s) on http://%s/api/\n", t.Name, t.Kind, *addr)
	srv := &http.Server{Addr: *addr, Handler: rec.Handler(h), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
