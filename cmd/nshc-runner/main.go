// Command nshc-runner is the part of `nshc farm` that runs on the remote
// machine: it unpacks a bundle and runs its tests on one device there,
// against a backend it starts for the run. nshc carries it for the systems
// it sends runs to.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"nshc/internal/farm"
)

func main() {
	args, pass := os.Args[1:], []string(nil)
	if i := slices.Index(args, "--"); i >= 0 {
		args, pass = args[:i], args[i+1:]
	}
	fs := flag.NewFlagSet("nshc-runner", flag.ExitOnError)
	bundle := fs.String("bundle", "", "the bundle (zip) to run")
	dir := fs.String("dir", "", "where to unpack it (a new directory)")
	on := fs.String("on", "headless", "the device")
	code := fs.String("code", "123456", "the sign-in code every member gets")
	serial := fs.String("device", "", "the device nsh test takes with --device")
	headless := fs.Bool("headless", false, "show nothing on a screen")
	result := fs.String("result", "", "write the result here, as JSON")
	fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start := time.Now()
	err := func() error {
		if *bundle == "" || *dir == "" {
			return errors.New("--bundle and --dir are required")
		}
		b, err := os.ReadFile(*bundle)
		if err != nil {
			return err
		}
		if err := farm.Unpack(b, *dir); err != nil {
			return err
		}
		return farm.Run{Dir: *dir, Device: *on, Code: *code, Serial: *serial, Headless: *headless, Pass: pass,
			Stdout: os.Stdout, Stderr: os.Stderr}.Do(ctx)
	}()
	r := farm.Result{Device: *on, OK: err == nil, Seconds: time.Since(start).Seconds()}
	if err != nil {
		r.Note = err.Error()
		fmt.Fprintln(os.Stderr, "nshc-runner:", err)
	}
	if *result != "" {
		b, _ := json.Marshal(r)
		if werr := os.WriteFile(*result, b, 0o644); werr != nil {
			fmt.Fprintln(os.Stderr, "nshc-runner:", werr)
		}
	}
	if err != nil {
		os.Exit(1)
	}
}
