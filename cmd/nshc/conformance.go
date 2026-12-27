package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nshc/internal/conformance"
	"nshc/internal/model"
)

// cmdConformance checks a running entry against the protocol over HTTP. It
// uses no adapter and no database connection, so it says the same about a
// Worker, the entry function, or an entry somebody else wrote.
func cmdConformance(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("conformance", flag.ContinueOnError)
	email := fs.String("email", "", "member to sign in as; the entry sends that mailbox a code")
	code := fs.String("code", "", "the code, when it is known in advance (an entry run with --dev-code); otherwise it is asked for")
	token := fs.String("token", "", "token of a signed-in member, instead of --email")
	coll := fs.String("collection", "", "collection for the data checks (default: the first one in cloud.ts)")
	write := fs.Bool("write", false, "also create, change and delete one record as that member")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: nshc conformance <origin> [--email <member> [--code <6 digits>] | --token <token>] [--write]")
	}
	u, err := checkEndpoint(pos[0])
	if err != nil {
		return err
	}
	o := conformance.Options{Origin: u.Scheme + "://" + u.Host, Email: *email, Token: *token, Write: *write}
	o.Code = func() (string, error) {
		if *code != "" {
			return *code, nil
		}
		fmt.Fprintf(os.Stderr, "code sent to %s: ", *email)
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(line) == "" {
			return "", errors.Join(errors.New("empty"), err)
		}
		return strings.TrimSpace(line), nil
	}
	// The collection and what its fields accept come from cloud.ts. Without
	// a project the sign-in checks still run.
	if app, err := model.LoadFile(filepath.Join(dir, "cloud.ts")); err == nil {
		o.Site = app.Site != nil
		for i := range app.Collections {
			if c := &app.Collections[i]; c.Storage != nil {
				if o.Storage == nil {
					o.Storage = c
				}
			} else if o.Collection == nil {
				o.Collection = c
			}
		}
		if *coll != "" {
			c := app.Collection(*coll)
			switch {
			case c == nil:
				return fmt.Errorf("unknown collection %q", *coll)
			case c.Storage != nil:
				o.Collection, o.Storage = nil, c
			default:
				o.Collection, o.Storage = c, nil
			}
		}
	} else if *coll != "" || *write {
		return fmt.Errorf("the data checks need the app's cloud.ts (run with -C <project>): %w", err)
	}
	if *write {
		fmt.Printf("writes allowed: one record is created, changed and deleted on %s, and one small file if the app has a storage\n", o.Origin)
	}
	rs := conformance.Run(ctx, o)
	passed, skipped := 0, 0
	for _, r := range rs {
		switch {
		case r.OK:
			passed++
			fmt.Printf("✓ %s\n", r.Name)
		case r.Skipped != "":
			skipped++
			fmt.Printf("– %s  (not run: %s)\n", r.Name, r.Skipped)
		default:
			fmt.Printf("✗ %s\n    got: %s\n", r.Name, r.Got)
		}
	}
	failed := conformance.Failed(rs)
	fmt.Printf("\n%d passed, %d failed, %d not run\n", passed, failed, skipped)
	if failed > 0 {
		return fmt.Errorf("%s does not follow the entry protocol", o.Origin)
	}
	return nil
}
