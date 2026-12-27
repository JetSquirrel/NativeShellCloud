package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"nshc/internal/migrate"
	"nshc/internal/watch"
)

const greptimeUsage = "the GreptimeDB that GrepDash shows, with ?db=<name> for a database other than public"

// devEvery is how often `nshc dev --watch` checks the app it serves.
const devEvery = 30 * time.Second

// openLocal is the GreptimeDB on this machine to record into. Without an
// address the usual one is tried, and needed says whether its absence is an
// error or only means that nothing is recorded (nil).
func openLocal(ctx context.Context, e *migrate.Env, given string, needed bool) (*watch.Local, error) {
	if given == "off" {
		return nil, nil
	}
	raw := given
	if raw == "" {
		raw = watch.DefaultGreptime
	}
	var names []string
	for _, c := range e.P.App.Collections {
		names = append(names, c.Name)
	}
	l, err := watch.OpenLocal(ctx, raw, e.Slug(), names, func(s string) { fmt.Fprintln(os.Stderr, "! "+s) })
	switch {
	case err == nil:
		fmt.Printf("Recorded    %s  · GrepDash shows it; `nshc watch dashboard` prints its dashboard\n", l)
		return l, nil
	case given != "" || needed:
		return nil, fmt.Errorf("%w\nGrepDash can start one: Settings, GreptimeDB on this computer", err)
	}
	fmt.Printf("Recorded    nowhere: no GreptimeDB answers at %s\n", watch.DefaultGreptime)
	return nil, nil
}

// watchServed checks the app served at origin until ctx ends.
func watchServed(ctx context.Context, l *watch.Local, origin string, site bool) {
	// The listener opens right after this starts.
	next := time.After(2 * time.Second)
	for {
		select {
		case <-ctx.Done():
			return
		case <-next:
		}
		at := time.Now()
		r, err := watch.Probe(ctx, origin, site)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "! the app is not checked: %v\n", err)
			return
		}
		l.Record(ctx, origin, at, r)
		next = time.After(devEvery)
	}
}

// watchFlags are the ones dev and serve share.
func watchFlags(fs *flag.FlagSet) (on *bool, greptime *string) {
	return fs.Bool("watch", false, "record requests and checks into the GreptimeDB on this machine, for GrepDash"),
		fs.String("greptime", "", greptimeUsage)
}

// watchArgs hands dev's flags on to serve.
func watchArgs(on bool, greptime string) ([]string, error) {
	if !on {
		if greptime != "" {
			return nil, errors.New("--greptime goes with --watch")
		}
		return nil, nil
	}
	if greptime == "off" {
		return nil, errors.New("--watch records into a GreptimeDB; leave it out instead of --greptime off")
	}
	args := []string{"--watch"}
	if greptime != "" {
		args = append(args, "--greptime", greptime)
	}
	return args, nil
}
