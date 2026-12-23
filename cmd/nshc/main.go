// Command nshc is the Native Shell Cloud CLI (POC). Targets are local stand-ins by
// default: SQLite for Cloudflare D1, PostgreSQL 16 in Docker for the AWS
// database. NSHC_CF_REMOTE=1 and NSHC_PG_URL switch them to a real D1 and a
// real PostgreSQL (docs/real-cloud.md).
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"nshc/internal/backend"
	"nshc/internal/migrate"
	"nshc/internal/model"
	"nshc/internal/project"
	"nshc/internal/provider"
)

const usage = `nshc — Native Shell Cloud CLI (local stand-ins unless NSHC_CF_REMOTE=1, NSHC_AWS_REMOTE=1 or NSHC_PG_URL is set)

Main path:
  nshc init <dir> --owner <email> [--endpoint <origin>]
                                        unpack the Todo template (a real nsh app)
  nshc init <dir> --owner <email> --site [--endpoint <origin>]
                                        start a static site instead: cloud.ts with site.static('site')
  nshc deploy --target cf|aws|docker    create or update the write end: the database, a grown model
                                        (new collections, new fields with a default), the site's files
  nshc migrate --to aws|cf|docker
                                        move users and data; source stays writable until verified

Also:
  nshc check [--targets cf,aws]         compile cloud.ts and list missing capabilities
  nshc gen [--endpoint <origin>]        write generated/ (D1 SQL, Worker, PG migration, client)
  nshc members add|remove|list [<email>] [--role member|owner]
  nshc migrate --to <kind> --dry-run    plan only
  nshc migrate --to <kind> --keep-sessions
                                        copy sessions too: members stay signed in after the switch
  nshc migrate --to <kind> --entry-cmd <cmd> --entry-check <origin> [--switch-cmd <cmd>]
                                        deploy the new entry and see it answer before writes stop;
                                        repoint the public address right after the switch
  nshc migrate --abort                  end an unfinished migration, reopen the source
  nshc status                           write end, targets, live write state, migrations
  nshc destroy <target> [--write-end]   delete a target: its database and entry. The write end only with
                                        --write-end, which takes the app down with its data
  nshc api --as <email> [--target <name>] <collection> list|add k=v..|set <id> k=v..|rm <id>
  nshc api --as <email> signin          simulated host calls (first sign-in consumes an invite)
  nshc entry-role [--target <name>]     give the entry function of an AWS target a new database password
                                        (a role of that target alone), print its DSN
  nshc conformance <origin> [--email <member> --code <6 digits> | --token <token>] [--write]
                                        check a running entry against the protocol, over HTTP only
  nshc serve [--target <name>] [--addr 127.0.0.1:8787] [--dev-code <6 digits>]
                                        run a target's entry locally: the entry function of an AWS target,
                                        or the generated Worker of a local Cloudflare target (needs Node)

cloud.ts declares the app: auth, collections with their fields, and optionally
site: site.static('<dir>'), a directory of files served next to the API.

Global: -C <dir> runs in <dir>. --members-file <path> overrides cloud.members.json.
`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	args := os.Args[1:]
	dir := "."
	for len(args) >= 2 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(usage)
		return
	}
	ctx := context.Background()
	var err error
	switch args[0] {
	case "init":
		err = cmdInit(args[1:])
	case "check":
		err = cmdCheck(dir, args[1:])
	case "gen":
		err = cmdGen(dir, args[1:])
	case "deploy":
		err = cmdDeploy(ctx, dir, args[1:])
	case "migrate":
		err = cmdMigrate(ctx, dir, args[1:])
	case "members":
		err = cmdMembers(ctx, dir, args[1:])
	case "status":
		err = cmdStatus(ctx, dir, args[1:])
	case "destroy":
		err = cmdDestroy(ctx, dir, args[1:])
	case "api":
		err = cmdAPI(ctx, dir, args[1:])
	case "entry-role":
		err = cmdEntryRole(ctx, dir, args[1:])
	case "serve":
		err = cmdServe(ctx, dir, args[1:])
	case "conformance":
		err = cmdConformance(ctx, dir, args[1:])
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
	}
	if err != nil {
		if !errors.Is(err, migrate.ErrBlocked) && !errors.Is(err, migrate.ErrRolledBack) {
			fmt.Fprintln(os.Stderr, "error:", err)
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

// parse lets flags appear after positional args (Go's flag stops at the first).
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// cmdEntryRole sets a fresh password on the entry function's database role for
// an AWS target and prints the DSN the function connects with.
func cmdEntryRole(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("entry-role", flag.ContinueOnError)
	target := fs.String("target", "", "target name (default: the active one)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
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
	b, err := e.Open(ctx, t)
	if err != nil {
		return err
	}
	defer b.Close()
	pg, ok := b.(*backend.PGLocal)
	if !ok {
		return fmt.Errorf("%s (%s) has no entry database role; entry-role is for targets on PostgreSQL", t.Name, t.Kind)
	}
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	pw := hex.EncodeToString(raw[:])
	role, err := pg.SetEntryRole(ctx, pw)
	if err != nil {
		return err
	}
	u, err := url.Parse(pg.DSN)
	if err != nil {
		return err
	}
	u.User = url.UserPassword(role, pw)
	fmt.Println(u.String())
	return nil
}

func checkEndpoint(ep string) (*url.URL, error) {
	u, err := url.Parse(ep)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" {
		return nil, fmt.Errorf("--endpoint %q must be an origin such as https://todo.example.com", ep)
	}
	return u, nil
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	owner := fs.String("owner", "", "owner email (required)")
	ep := fs.String("endpoint", "https://todo.example.com", "API origin the app talks to")
	site := fs.Bool("site", false, "start a static site instead of the Todo app")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *owner == "" {
		return errors.New("usage: nshc init <dir> --owner <email> [--site] [--endpoint <origin>]")
	}
	u, err := checkEndpoint(*ep)
	if err != nil {
		return err
	}
	if *site {
		err = project.InitSite(pos[0], *owner)
	} else {
		err = project.Init(pos[0], *owner, u.Hostname())
	}
	if err != nil {
		return err
	}
	st := &project.State{Endpoint: strings.TrimRight(*ep, "/")}
	if err := st.Save(pos[0]); err != nil {
		return err
	}
	if *site {
		fmt.Printf("✓ Site project written to %s (local files only); the pages are in %s/site\n", pos[0], pos[0])
	} else {
		fmt.Printf("✓ Todo template written to %s (local files only)\n", pos[0])
	}
	fmt.Printf("Next: cd %s && nshc deploy --target cf\n", pos[0])
	return nil
}

func cmdCheck(dir string, args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	targets := fs.String("targets", strings.Join(provider.Kinds(), ","), "comma-separated target kinds")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	app, err := model.LoadFile(filepath.Join(dir, "cloud.ts"))
	if err != nil {
		return err
	}
	fmt.Printf("✓ cloud.ts compiled · model %s · %d collection(s)\n", app.Digest()[:12], len(app.Collections))
	ts := strings.Split(*targets, ",")
	bl, err := provider.Check(app, ts)
	if err != nil {
		return err
	}
	bad := map[string]bool{}
	for _, b := range bl {
		fmt.Printf("✗ %s\n", b)
		bad[b.Target] = true
	}
	for _, t := range ts {
		if !bad[t] {
			fmt.Printf("✓ %s: all required capabilities available\n", t)
		}
	}
	if len(bl) > 0 {
		return migrate.ErrBlocked
	}
	return nil
}

func cmdGen(dir string, args []string) error {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	mf := fs.String("members-file", "", "")
	ep := fs.String("endpoint", "\x00", "API origin compiled into generated/cloud.ts")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	p, err := project.Load(dir, *mf)
	if err != nil {
		return err
	}
	if *ep != "\x00" {
		if *ep != "" {
			if _, err := checkEndpoint(*ep); err != nil {
				return err
			}
		}
		st, err := project.LoadState(dir)
		if err != nil {
			return err
		}
		st.Endpoint = strings.TrimRight(*ep, "/")
		if err := st.Save(dir); err != nil {
			return err
		}
	}
	files, err := migrate.Generate(dir, p)
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, f := range files {
		fmt.Println("✓", f)
	}
	return nil
}

func cmdDeploy(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	target := fs.String("target", "", "cf or aws")
	yes := fs.Bool("yes", false, "skip confirmations")
	entry := fs.String("entry", "", "origin of the deployed entry of the target this command creates")
	mf := fs.String("members-file", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := migrate.NewEnv(dir, *mf)
	if err != nil {
		return err
	}
	if *entry != "" {
		if _, err := checkEndpoint(*entry); err != nil {
			return err
		}
		e.Entry = strings.TrimRight(*entry, "/")
	}
	if *target == "" {
		if a := e.S.ActiveTarget(); a != nil {
			*target = a.Kind
		} else {
			return errors.New("first deploy needs --target cf or --target aws")
		}
	}
	e.Yes = *yes
	return e.Deploy(ctx, *target)
}

func cmdMigrate(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	to := fs.String("to", "", "cf, aws or docker")
	var links multi
	fs.Var(&links, "link", "no longer needed: every active member moves with the mailbox they sign in with")
	dry := fs.Bool("dry-run", false, "plan only")
	yes := fs.Bool("yes", false, "skip confirmations")
	drop := fs.Bool("simulate-drop", false, "withhold one record during copy to demonstrate the verify gate")
	abort := fs.Bool("abort", false, "end an unfinished migration")
	entryCmd := fs.String("entry-cmd", "", "shell command that deploys the target's entry; runs before writes are frozen")
	entryCheck := fs.String("entry-check", "", "origin where the target's entry answers directly; must report the new database before writes are frozen")
	switchCmd := fs.String("switch-cmd", "", "shell command run right after the switch, to repoint the public address")
	entry := fs.String("entry", "", "origin of the deployed entry of the target this command creates")
	keep := fs.Bool("keep-sessions", false, "copy unexpired sessions to the target, so members stay signed in")
	mf := fs.String("members-file", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := migrate.NewEnv(dir, *mf)
	if err != nil {
		return err
	}
	if *entry != "" {
		if _, err := checkEndpoint(*entry); err != nil {
			return err
		}
		e.Entry = strings.TrimRight(*entry, "/")
	}
	e.Yes = *yes
	if *abort {
		return e.Abort(ctx)
	}
	if len(links) > 0 {
		fmt.Fprintln(os.Stderr, "note: --link is no longer needed and is ignored")
	}
	if *to == "" {
		return errors.New("usage: nshc migrate --to aws|cf|docker")
	}
	return e.Migrate(ctx, migrate.Options{To: *to, DryRun: *dry, SimulateDrop: *drop, EntryCmd: *entryCmd, EntryCheck: *entryCheck, SwitchCmd: *switchCmd, KeepSessions: *keep})
}

func cmdMembers(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("members", flag.ContinueOnError)
	role := fs.String("role", "member", "member or owner")
	mf := fs.String("members-file", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	path := *mf
	if path == "" {
		path = filepath.Join(dir, project.MembersFile)
	}
	m, err := project.LoadMembers(path)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: nshc members add|remove|list [<email>]")
	}
	switch pos[0] {
	case "list":
		e, err := migrate.NewEnv(dir, *mf)
		if err != nil {
			return err
		}
		live := map[string]string{}
		if t := e.S.ActiveTarget(); t != nil {
			b, err := e.Open(ctx, t)
			if err == nil {
				defer b.Close()
				if s, err := b.Export(ctx); err == nil {
					for _, u := range s.Users {
						if u.Email != "" {
							live[u.Email] = u.Status + " on " + t.Name
						}
					}
				}
			}
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "EMAIL\tROLE\tLIVE")
		for _, x := range m.Members {
			l := live[strings.ToLower(x.Email)]
			if l == "" {
				l = "not synced"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", x.Email, x.Role, l)
		}
		return w.Flush()
	case "add", "remove":
		if len(pos) != 2 {
			return fmt.Errorf("usage: nshc members %s <email>", pos[0])
		}
		email := strings.ToLower(pos[1])
		idx := -1
		for i, x := range m.Members {
			if strings.ToLower(x.Email) == email {
				idx = i
			}
		}
		if pos[0] == "add" {
			if idx >= 0 {
				return fmt.Errorf("%s is already a member", email)
			}
			m.Members = append(m.Members, project.Member{Email: email, Role: *role})
		} else {
			if idx < 0 {
				return fmt.Errorf("%s is not a member", email)
			}
			m.Members = append(m.Members[:idx], m.Members[idx+1:]...)
		}
		if err := saveValidated(path, m); err != nil {
			return err
		}
		fmt.Printf("✓ %s %s in %s · run `nshc deploy` to sync the write end\n", email, map[string]string{"add": "added", "remove": "removed"}[pos[0]], filepath.Base(path))
		return nil
	}
	return fmt.Errorf("unknown members action %q", pos[0])
}

func saveValidated(path string, m *project.Members) error {
	tmp := path + ".check"
	if err := project.SaveMembers(tmp, m); err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err := project.LoadMembers(tmp); err != nil {
		return err
	}
	return project.SaveMembers(path, m)
}

func cmdDestroy(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("destroy", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "skip the confirmation")
	writeEnd := fs.Bool("write-end", false, "delete the write end itself: takes the app down, with its data")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: nshc destroy <target> [--write-end] [--yes]")
	}
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		return err
	}
	e.Yes = *yes
	return e.Destroy(ctx, pos[0], *writeEnd)
}

func cmdStatus(ctx context.Context, dir string, args []string) error {
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		return err
	}
	if len(e.S.Targets) == 0 {
		fmt.Println("nothing deployed · run `nshc deploy --target cf`")
		return nil
	}
	fmt.Printf("Write end   %s\n", e.S.Active)
	if e.S.Endpoint != "" {
		fmt.Printf("Endpoint    %s\n", e.S.Endpoint)
	}
	if s := e.P.App.Site; s != nil {
		line := "not deployed yet"
		digest, files, err := e.P.SiteDigest()
		a := e.S.ActiveTarget()
		switch {
		case err != nil:
			line = err.Error()
		case a != nil && a.SiteDigest == digest:
			line = fmt.Sprintf("%d files, as deployed on %s", files, a.Name)
		case a != nil && a.SiteDigest != "":
			line = fmt.Sprintf("%d files, changed since %s was deployed · run `nshc deploy --target %s`", files, a.Name, a.Kind)
		case a != nil:
			line = fmt.Sprintf("%d files · nshc has uploaded nothing for %s (`nshc serve` serves the directory as it is)", files, a.Name)
		}
		fmt.Printf("Site        %s · %s\n", s.Dir, line)
	}
	fmt.Println()
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "TARGET\tKIND\tSTATUS\tWRITE STATE\tRECORDS\tENTRY")
	for i := range e.S.Targets {
		t := &e.S.Targets[i]
		ws, n := "?", "?"
		if t.Status == "destroyed" {
			ws, n = "-", "-"
		} else if b, err := e.Open(ctx, t); err == nil {
			if s, m, err := b.State(ctx); err == nil {
				ws = s
				if m != "" {
					ws += " → " + m
				}
			}
			if s, err := b.Export(ctx); err == nil {
				n = fmt.Sprint(s.Count())
			}
			b.Close()
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, t.Kind, t.Status, ws, n, t.URL())
	}
	w.Flush()
	if len(e.S.Migrations) > 0 {
		fmt.Println()
		w = tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "MIGRATION\tFROM\tTO\tPHASE\tRECORDS\tERROR")
		for _, m := range e.S.Migrations {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n", m.ID, m.From, m.To, m.Phase, m.Records, m.Error)
		}
		w.Flush()
	}
	return nil
}

func randomRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "cli-" + hex.EncodeToString(b[:])
}

func cmdAPI(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("api", flag.ContinueOnError)
	as := fs.String("as", "", "member email (simulated sign-in); empty = anonymous")
	tname := fs.String("target", "", "target name (default: write end)")
	asJSON := fs.Bool("json", false, "print JSON")
	reqID := fs.String("request-id", "", "request id for add (default random)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		return err
	}
	t := e.S.ActiveTarget()
	if *tname != "" {
		t = e.S.Target(*tname)
	}
	if t == nil {
		return errors.New("no such target; run `nshc status`")
	}
	b, err := e.Open(ctx, t)
	if err != nil {
		return err
	}
	defer b.Close()
	var id *backend.Identity
	if *as != "" {
		id = backend.SimIdentity(b.Kind(), *as)
	}
	api := b.API()
	if len(pos) == 1 && pos[0] == "signin" {
		if err := api.SignIn(ctx, id); err != nil {
			return err
		}
		fmt.Printf("✓ %s signed in on %s\n", *as, t.Name)
		return nil
	}
	if len(pos) < 2 {
		return errors.New("usage: nshc api --as <email> <collection> list|add|set|rm ...")
	}
	coll, op := pos[0], pos[1]
	c := e.P.App.Collection(coll)
	if c == nil {
		return fmt.Errorf("unknown collection %q", coll)
	}
	kv := func(items []string) (map[string]any, error) {
		out := map[string]any{}
		for _, it := range items {
			k, v, ok := strings.Cut(it, "=")
			if !ok {
				return nil, fmt.Errorf("expected key=value, got %q", it)
			}
			if f := c.Field(k); f != nil && f.Type == "boolean" {
				out[k] = v == "true"
				if v != "true" && v != "false" {
					return nil, fmt.Errorf("%s must be true or false", k)
				}
				continue
			}
			out[k] = v
		}
		return out, nil
	}
	show := func(rs []backend.Record) error {
		if *asJSON {
			b, _ := json.MarshalIndent(rs, "", "  ")
			fmt.Println(string(b))
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		hdr := []string{"ID"}
		for _, f := range c.Fields {
			hdr = append(hdr, strings.ToUpper(f.Name))
		}
		fmt.Fprintln(w, strings.Join(hdr, "\t"))
		for _, r := range rs {
			row := []string{r.ID}
			for _, f := range c.Fields {
				row = append(row, fmt.Sprint(r.Fields[f.Name]))
			}
			fmt.Fprintln(w, strings.Join(row, "\t"))
		}
		return w.Flush()
	}
	switch op {
	case "list":
		rs, err := api.List(ctx, id, coll)
		if err != nil {
			return err
		}
		return show(rs)
	case "add":
		fields, err := kv(pos[2:])
		if err != nil {
			return err
		}
		rid := *reqID
		if rid == "" {
			rid = randomRequestID()
		}
		r, err := api.Create(ctx, id, coll, fields, rid)
		if err != nil {
			return err
		}
		return show([]backend.Record{r})
	case "set":
		if len(pos) < 4 {
			return errors.New("usage: ... set <id> key=value...")
		}
		fields, err := kv(pos[3:])
		if err != nil {
			return err
		}
		r, err := api.Update(ctx, id, coll, pos[2], fields)
		if err != nil {
			return err
		}
		return show([]backend.Record{r})
	case "rm":
		if len(pos) != 3 {
			return errors.New("usage: ... rm <id>")
		}
		if err := api.Delete(ctx, id, coll, pos[2]); err != nil {
			return err
		}
		fmt.Println("✓ deleted", pos[2])
		return nil
	}
	return fmt.Errorf("unknown op %q", op)
}
