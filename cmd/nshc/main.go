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
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"nshc/internal/backend"
	"nshc/internal/migrate"
	"nshc/internal/model"
	"nshc/internal/project"
	"nshc/internal/provider"
)

const usage = `nshc — Native Shell Cloud CLI (local stand-ins unless NSHC_CF_REMOTE=1, NSHC_AWS_REMOTE=1 or NSHC_PG_URL is set)

Main path:
  nshc [deploy flags]                   in a project (a directory with cloud.ts): the same as nshc deploy
  nshc init [<dir>] [--owner <email>] [--endpoint <origin>]
                                        in a directory that holds an nsh app (nsh.json): add a backend to
                                        it. The app's source files are not written; .gitignore gets two
                                        lines. Anywhere else: unpack the Todo
                                        template (a real nsh app). <dir> defaults to the current directory,
                                        --owner to the email git commits with
  nshc init [<dir>] --site [--owner <email>] [--endpoint <origin>]
                                        start a static site instead: cloud.ts with site.static('site')
  nshc dev [--addr 127.0.0.1:8787] [--code <6 digits>] [--target cf|aws]
                                        the local loop: keep a stand-in of the project on this machine, up
                                        to date with cloud.ts, and serve its entry. It has its own data and
                                        touches neither the write end nor a cloud account.
                                        --watch records the requests it answers, and a check every 30s,
                                        into the GreptimeDB on this machine that GrepDash shows
                                        (--greptime <url>, default http://localhost:4000)
  nshc farm [--on headless,linux,windows,android,...] [--here] [-- <nsh test flags>]
                                        run the app's tests (nsh test) on each device. Every device gets
                                        the app's sources and a backend of its own next to it: the
                                        project's members, no records, gone after the run. Devices this
                                        machine has run here (headless, web, tui, and its own desktop).
                                        With NSHC_AWS_REMOTE=1, linux and windows run on a virtual machine
                                        each (EC2) and android on a phone of AWS Device Farm (--device
                                        <name>), in your account; --here keeps everything on this machine
  nshc watch [--url <origin>] [--every 30s] [--greptime <url>|off]
                                        is the app up? The backend answers and takes writes, refuses a
                                        caller without a session, and the home page opens. Once, or again
                                        and again from this machine, for testing. The results are kept in
                                        the GreptimeDB on this machine when there is one, for GrepDash
  nshc watch dashboard                  print the Watch dashboard to paste into GrepDash
  nshc watch enable [--every 5m] [--region <aws region>] [--email <address>] [--days <n>]
                                        the same checks from AWS CloudWatch, day and night, with a mail
                                        when they fail and when they recover. It costs money for as long
                                        as it is on: the region, what is kept there and the monthly cost
                                        are printed first, and nothing is made without a yes (--yes).
                                        --max-monthly <usd> refuses above that. Needs NSHC_AWS_REMOTE=1
  nshc watch status | disable           what it says and has cost; delete all of it
  nshc deploy [--target cf|aws|docker]  create or update the write end: the database, a grown model
                                        (new collections, new fields with a default), the site's files.
                                        A first deploy without --target takes the first of cf, aws,
                                        docker that can run what cloud.ts declares. On aws the
                                        collections are in DynamoDB, or in RDS PostgreSQL when
                                        cloud.ts needs it; aws/dynamodb and aws/postgres choose
  nshc deploy --preview [<label>] [--target cf|aws|docker]
                                        a preview: a target of its own, empty, that is never the write end
                                        and never gets the app's public address. One label is one preview:
                                        letters, digits and . _ / -. Without one, the git branch, or
                                        "preview" when there is none. nshc destroy <target> removes it
  nshc migrate --to aws|cf|docker
                                        move users, data and files; source stays writable until verified
  nshc deploy --package-origin https://updates.example.com
                                        also set up the package registry, which gives installed apps new
                                        code without a new install: a private R2 bucket and a Worker in
                                        your account, for all your apps. Writes updates.ts, with which
                                        the app asks for updates at that address
  nshc package push <dist> [--dry-run]  put a signed package into it, for nobody yet. nsh publish and nsh
                                        update-manifest make <dist>; no signing key comes near nshc
  nshc package list                     the builds it has, and the one that apps are given
  nshc deploy --package <build>         deploy the backend, then give that build to every installed app

Also:
  nshc check [--targets cf,aws]         compile cloud.ts and list missing capabilities
  nshc services [--markdown|--json]     what cloud.ts can declare (auth, collection, storage, site), and the
                                        product behind each on cf, aws and docker
  nshc gen [--endpoint <origin>]        write generated/ (D1 SQL, Worker, PG migration, client)
  nshc members add|remove|list [<email>] [--role member|owner]
  nshc migrate --to <kind> --dry-run    plan only
  nshc migrate --to <kind> --keep-sessions
                                        copy sessions too: members stay signed in after the switch
  nshc migrate --to <kind> --entry-cmd <cmd> --entry-check <origin> [--switch-cmd <cmd>]
                                        deploy the new entry and see it answer before writes stop;
                                        repoint the public address right after the switch
  nshc migrate --abort                  end an unfinished migration, reopen the source
  nshc setup [cf|aws|docker] [--policy] [--json]
                                        is this machine and the account ready for a real target? Only
                                        reads: credentials, each permission a deploy uses, the sender
                                        of sign-in mail. --policy prints what to ask an administrator for
  nshc status                           write end, targets, live write state, migrations
  nshc destroy <target> [--write-end]   delete a target: its database, files and entry. The write end only with
                                        --write-end, which takes the app down with its data
  nshc api --as <email> [--target <name>] <collection> list|add k=v..|set <id> k=v..|rm <id>
  nshc api --as <email> <storage> list|add <file>|get <id> [<path>]|rm <id>
  nshc api --as <email> signin          simulated host calls (first sign-in consumes an invite)
  nshc entry-role [--target <name>]     give the entry function of an AWS target a new database password
                                        (a role of that target alone), print its DSN
  nshc conformance <origin> [--email <member> --code <6 digits> | --token <token>] [--write]
                                        check a running entry against the protocol, over HTTP only
  nshc serve [--target <name>] [--addr 127.0.0.1:8787] [--dev-code <6 digits>] [--watch]
                                        run a target's entry locally: the entry function of an AWS target,
                                        or the generated Worker of a local Cloudflare target (needs Node)

cloud.ts declares the app: auth, collections with their fields, and optionally
storage({ maxSize: '20MB' }), files that only their owner reads, and
site: site.static('<dir>'), a directory of files served next to the API.

-C <dir>, before the command, runs in <dir>. gen, deploy, dev, migrate, members and watch enable take
--members-file <path> in place of cloud.members.json. deploy, migrate and destroy ask before they
create, move or delete; --yes answers for you, and without a terminal they stop unless it is given.
`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func extractDirFlag(args []string) (string, []string, error) {
	dir := "."
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		if a == "-C" {
			if i+1 >= len(args) {
				return "", nil, errors.New("flag -C requires a directory")
			}
			dir = args[i+1]
			i++
			continue
		}
		if val, ok := strings.CutPrefix(a, "-C="); ok {
			dir = val
			continue
		}
		out = append(out, a)
	}
	return dir, out, nil
}

func main() {
	dir, args, err := extractDirFlag(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if len(args) == 1 && args[0] == "-C" {
		fmt.Fprintln(os.Stderr, "error: -C needs a directory")
		os.Exit(1)
	}
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Print(usage)
		return
	}
	args, hint := bare(dir, args)
	if len(args) == 0 {
		fmt.Print(hint, usage)
		return
	}
	ctx := context.Background()
	switch args[0] {
	case "init":
		err = cmdInit(dir, args[1:])
	case "dev":
		err = cmdDev(ctx, dir, args[1:])
	case "check":
		err = cmdCheck(dir, args[1:])
	case "services":
		err = cmdServices(args[1:])
	case "gen":
		err = cmdGen(dir, args[1:])
	case "deploy":
		err = cmdDeploy(ctx, dir, args[1:])
	case "migrate":
		err = cmdMigrate(ctx, dir, args[1:])
	case "members":
		err = cmdMembers(ctx, dir, args[1:])
	case "setup":
		err = cmdSetup(ctx, args[1:])
	case "status":
		err = cmdStatus(ctx, dir, args[1:])
	case "package":
		err = cmdPackage(ctx, dir, args[1:])
	case "destroy":
		err = cmdDestroy(ctx, dir, args[1:])
	case "api":
		err = cmdAPI(ctx, dir, args[1:])
		var ae *backend.APIError
		if errors.As(err, &ae) && ae.Code == "not_member" {
			err = fmt.Errorf("%w\nan address signs in once before it reads or writes: `nshc api --as <email> signin`. It has to be in %s, and deployed", err, project.MembersFile)
		}
	case "entry-role":
		err = cmdEntryRole(ctx, dir, args[1:])
	case "serve":
		err = cmdServe(ctx, dir, args[1:])
	case "farm":
		err = cmdFarm(ctx, dir, args[1:])
	case "watch":
		err = cmdWatch(ctx, dir, args[1:])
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

// bare decides what the command line means when it names no command: nothing
// at all, or flags only. In a project that is a deploy, flags and all. In an
// nsh app without a backend it is the usage text after a hint at the next
// step, and anywhere else the usage text. Other command lines pass through.
func bare(dir string, args []string) (run []string, hint string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args, ""
	}
	switch {
	case project.HasCloud(dir):
		return append([]string{"deploy"}, args...), ""
	case len(args) > 0:
		return args, "" // an unknown command, and main says so
	case project.IsNshApp(dir):
		return nil, "This nsh app has no backend yet (no cloud.ts). Add one with: nshc init\n\n"
	}
	return nil, ""
}

// parse lets flags appear after positional args (Go's flag stops at the first),
// while preserving `--` so arguments after it stay positional.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var tail []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, tail = args[:i], args[i+1:]
	}
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return append(pos, tail...), nil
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
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("--endpoint %q must be an origin such as https://todo.example.com", ep)
	}
	return u, nil
}

// gitEmail is the address git commits with in dir, or "".
func gitEmail(dir string) string {
	out, err := exec.Command("git", "-C", dir, "config", "user.email").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func cmdInit(base string, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	owner := fs.String("owner", "", "owner email (default: the email git commits with)")
	ep := fs.String("endpoint", "https://todo.example.com", "API origin the app talks to")
	site := fs.Bool("site", false, "start a static site instead of the Todo app")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("usage: nshc init [<dir>] [--owner <email>] [--site] [--endpoint <origin>]")
	}
	dir := base
	if len(pos) == 1 {
		dir = pos[0]
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(base, dir)
		}
	}
	u, err := checkEndpoint(*ep)
	if err != nil {
		return err
	}
	if *owner == "" {
		// The directory may not exist yet: ask git where the command runs.
		if *owner = gitEmail(base); *owner == "" {
			return errors.New("who owns the app? pass --owner <email> (git has no user.email to take it from)")
		}
		fmt.Printf("Owner       %s  (from git; --owner to choose)\n", *owner)
	}
	adopt := !*site && project.IsNshApp(dir)
	allowed := false
	switch {
	case *site:
		err = project.InitSite(dir, *owner)
	case adopt:
		allowed, err = project.Adopt(dir, *owner, u.Hostname())
	default:
		err = project.Init(dir, *owner, u.Hostname())
	}
	if err != nil {
		return err
	}
	st := &project.State{Endpoint: strings.TrimRight(*ep, "/")}
	if err := st.Save(dir); err != nil {
		return err
	}
	next := "nshc"
	if dir != "." {
		next = "cd " + dir + " && nshc"
	}
	switch {
	case *site:
		fmt.Printf("✓ Site project written to %s (local files only); the pages are in %s\n", dir, filepath.Join(dir, "site"))
	case adopt:
		fmt.Printf("✓ Backend added to the nsh app in %s: cloud.ts, %s, nshc.lock (local files only; the app's own files are untouched)\n", dir, project.MembersFile)
		fmt.Println("  cloud.ts starts with one collection, notes: replace it with what the app stores, then use it from the app:")
		fmt.Println("    import { auth, db } from \"./generated/cloud\"")
		if !allowed {
			fmt.Printf("  nsh.json does not let the app reach %s yet: add it to capabilities.network.hosts\n", u.Hostname())
		}
	default:
		fmt.Printf("✓ Todo template written to %s (local files only)\n", dir)
	}
	fmt.Printf("Next: %s dev      (run it on this machine)\n      %s          (deploy it)\n", next, next)
	return nil
}

func cmdCheck(dir string, args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	targets := fs.String("targets", strings.Join(provider.Platforms(), ","), "comma-separated targets")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	app, err := model.LoadFile(filepath.Join(dir, "cloud.ts"))
	if err != nil {
		return err
	}
	fmt.Printf("✓ cloud.ts compiled · model %s · %d collection(s)\n", app.Digest()[:12], len(app.Collections))
	ts := strings.Split(*targets, ",")
	for i, t := range ts {
		ts[i] = provider.Resolve(t, "", app, provider.EnvCredentials{})
	}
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
			fmt.Printf("✓ %s: all required capabilities available\n", provider.Spelling(t))
		}
	}
	if len(app.Storages()) > 0 && !project.Reaches(dir, "bucket.s3.region."+provider.S3Domain) {
		// Before the first build is installed: a later one is what a move to
		// AWS would have to wait for.
		fmt.Printf("! on AWS the app sends files to S3 itself: add \"*.%s\" to capabilities.network.hosts in nsh.json, so that installed builds keep working after a move there\n", provider.S3Domain)
	}
	if len(bl) > 0 {
		return migrate.ErrBlocked
	}
	return nil
}

// cmdServices prints what cloud.ts can declare and which product is behind
// it on each platform. It needs no project.
func cmdServices(args []string) error {
	fs := flag.NewFlagSet("services", flag.ContinueOnError)
	md := fs.Bool("markdown", false, "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	switch {
	case *asJSON:
		out, err := provider.ServicesJSON()
		if err != nil {
			return err
		}
		fmt.Print(out)
	case *md:
		fmt.Print(provider.ServicesMarkdown())
	default:
		fmt.Print(provider.ServicesText())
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
	target := fs.String("target", "", "cf, aws or docker; aws/dynamodb or aws/postgres to choose the database")
	yes := fs.Bool("yes", false, "skip confirmations")
	entry := fs.String("entry", "", "origin of the deployed entry of the target this command creates")
	preview := fs.String("preview", "", "deploy a preview with this label, not the write end (default label: the git branch)")
	mf := fs.String("members-file", "", "")
	pkgOrigin := fs.String("package-origin", "", "set up the package registry at this address")
	pkgBuild := fs.Int64("package", 0, "then give this build of the registry to every installed app")
	pos, err := parse(fs, previewArgs(args))
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		// A label left behind by `--preview --yes pr-9` must not be dropped.
		return fmt.Errorf("nshc deploy takes no arguments, got %q; a preview's label goes right after --preview", pos[0])
	}
	asPreview := false
	fs.Visit(func(f *flag.Flag) { asPreview = asPreview || f.Name == "preview" })
	if asPreview && *preview == "" {
		// An unset variable in a script must not turn a preview into a
		// deploy of the write end.
		return errors.New("--preview was given an empty label; nothing was deployed")
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case given["package"] && *pkgBuild < 1:
		return errors.New("--package takes the number of a build, as `nshc package list` shows it; nothing was deployed")
	case given["package-origin"] && *pkgOrigin == "":
		return errors.New("--package-origin was given an empty address; nothing was deployed")
	case asPreview && (given["package"] || given["package-origin"]):
		return errors.New("a preview has no installed apps: --package and --package-origin go with a deploy of the write end; nothing was deployed")
	}
	pkg, err := planPackage(dir, *pkgOrigin, *pkgBuild, *yes)
	if err != nil {
		return err
	}
	if pkg != nil && !project.HasCloud(dir) {
		// An app whose backend is not nshc's, or that has none.
		if err := pkg.check(ctx, true, nil); err != nil {
			return err
		}
		return pkg.run(ctx, nil)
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
	if asPreview {
		if *preview == "@" {
			*preview = gitBranch(dir)
		}
		if *target == "" {
			if p := e.S.Preview(*preview); p != nil {
				*target = p.Kind
			} else if *target, err = defaultKind(e); err != nil {
				return err
			}
		} else {
			// The preview that is there, else the write end, says which
			// database a bare platform means.
			current := e.S.Preview(*preview)
			if current == nil {
				current = e.S.ActiveTarget()
			}
			*target = resolve(e, *target, current)
		}
		return e.DeployPreview(ctx, *target, *preview)
	}
	if *target == "" {
		if *target, err = defaultKind(e); err != nil {
			return err
		}
	} else {
		*target = resolve(e, *target, e.S.ActiveTarget())
	}
	if pkg != nil {
		prov, err := provider.Get(*target)
		if err != nil {
			return err
		}
		if err := pkg.check(ctx, prov.Real(e.Creds), e.P.App); err != nil {
			return err
		}
	}
	if err := e.Deploy(ctx, *target); err != nil {
		return err
	}
	return pkg.run(ctx, e.P.App)
}

// previewArgs lets --preview stand alone: where no label follows it, it is
// given "@", which cmdDeploy reads as "the git branch".
func previewArgs(args []string) []string {
	out := append([]string{}, args...)
	for i, a := range out {
		if (a == "--preview" || a == "-preview") && (i+1 == len(out) || strings.HasPrefix(out[i+1], "-")) {
			out[i] = "--preview=@"
		}
	}
	return out
}

// gitBranch is the branch checked out in dir, or "preview" when there is
// none to name: no repository, or a detached HEAD.
func gitBranch(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if b := strings.TrimSpace(string(out)); err == nil && b != "" && b != "HEAD" {
		return b
	}
	return "preview"
}

// resolve is the kind that written, the value of --target, means for a
// command that works on current (nil: on a new target).
func resolve(e *migrate.Env, written string, current *project.Target) string {
	kind := ""
	if current != nil {
		kind = current.Kind
	}
	return provider.Resolve(written, kind, e.P.App, e.Creds)
}

// defaultKind is the kind a command works on when none is named: the write
// end's, or for a project without one the first kind that can run what
// cloud.ts declares (provider.Default). It says which one it took and why
// it passed over the others.
func defaultKind(e *migrate.Env) (string, error) {
	if a := e.S.ActiveTarget(); a != nil {
		return a.Kind, nil
	}
	kind, passed, err := provider.Default(e.P.App)
	for _, b := range passed {
		fmt.Printf("· not %s\n", b)
	}
	if err != nil {
		return "", err
	}
	fmt.Printf("Kind        %s  (chosen from cloud.ts; --target %s to choose)\n", provider.Spelling(kind), strings.Join(provider.Platforms(), "|"))
	return kind, nil
}

// cmdDev is the local loop. It keeps a stand-in of the project on this
// machine, brings it up to date with cloud.ts the way deploy would, and
// serves its entry with a fixed sign-in code. The stand-in is a target of
// its own (migrate.DevLabel): the write end is neither opened nor changed,
// and a later `nshc deploy` to a real account starts from nothing.
func cmdDev(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("dev", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8787", "listen address (keep it on loopback)")
	code := fs.String("code", "123456", "the sign-in code every member gets")
	target := fs.String("target", "", "kind of the stand-in, when dev makes it")
	watched, greptime := watchFlags(fs)
	mf := fs.String("members-file", "", "")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return fmt.Errorf("nshc dev takes no arguments, got %q", pos[0])
	}
	more, err := watchArgs(*watched, *greptime)
	if err != nil {
		return err
	}
	e, err := migrate.NewEnv(dir, *mf)
	if err != nil {
		return err
	}
	kind := *target
	switch own, a := e.S.Preview(migrate.DevLabel), e.S.ActiveTarget(); {
	case kind != "" && own != nil:
		kind = resolve(e, kind, own)
	case kind != "":
		kind = resolve(e, kind, a)
	case own != nil:
		kind = own.Kind
	case a != nil && a.Kind == "docker":
		// The same entry on the same database engine, without a container.
		kind = "aws"
		fmt.Println("Kind        aws/postgres  (the write end is docker: the same entry and PostgreSQL, served by this command)")
	case a != nil:
		kind = a.Kind
	default:
		if kind, err = defaultKind(e); err != nil {
			return err
		}
	}
	if kind == "docker" {
		return errors.New("nshc dev does not make docker stand-ins: their entry is a container that deploy starts. --target aws/postgres serves the same entry on the same PostgreSQL")
	}
	// Deploy's transcript ends in the address of a deployed entry, which is
	// not where this command listens; dev says its own. Locally nothing is
	// lost by saying yes to everything deploy asks.
	e.Yes, e.Out = true, io.Discard
	if err := e.DeployDev(ctx, kind); err != nil {
		return fmt.Errorf("%w\nnshc dev runs on this machine only. Unset the variables that turn the real cloud on, or deploy with `nshc deploy`", err)
	}
	own := e.S.Preview(migrate.DevLabel)
	fmt.Printf("Local       %s  %s  · as cloud.ts declares it; its data is its own\n", own.Name, e.Label(kind))
	fmt.Printf("Members     %s\n", strings.Join(e.P.Members.Emails(), ", "))
	who := "every member"
	if e.P.App.OpenSignup() {
		who = "any address"
	}
	fmt.Printf("Sign-in     code %s, for %s\n", *code, who)
	fmt.Printf("Address     http://%s\n", *addr)
	return cmdServe(ctx, dir, append([]string{"--target", own.Name, "--addr", *addr, "--dev-code", *code}, more...))
}

func cmdMigrate(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	to := fs.String("to", "", "cf, aws or docker; aws/dynamodb or aws/postgres to choose the database")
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
	if a := e.S.ActiveTarget(); a != nil && *to == provider.Platform(a.Kind) && provider.Spelling(a.Kind) != *to {
		// Already on that platform: only another database there is a move.
		return fmt.Errorf("%s is already on %s, as %s; to change its database name the one to move to (%s)", a.Name, *to, provider.Spelling(a.Kind), strings.Join(provider.Written(), ", "))
	}
	*to = resolve(e, *to, nil)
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
	if len(pos) == 0 {
		return errors.New("usage: nshc members add|remove|list [<email>]")
	}
	switch pos[0] {
	case "list":
		m, err := project.LoadMembers(path)
		if err != nil {
			return err
		}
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
		unlock, err := project.FileStore{Dir: dir}.Lock("members")
		if err != nil {
			return err
		}
		defer unlock()
		// Read after taking the lock.
		m, err := project.LoadMembers(path)
		if errors.Is(err, os.ErrNotExist) && pos[0] == "add" {
			// The first member makes the file. It has to be an owner: the list
			// is not valid without one.
			m, err = &project.Members{Version: 1}, nil
		}
		if err != nil {
			return err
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
	tmp := path + ".tmp"
	if err := project.SaveMembers(tmp, m); err != nil {
		return err
	}
	if _, err := project.LoadMembers(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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

// mailLine says what became of the last sign-in mails of a target.
func mailLine(name string, m backend.MailState) string {
	at := func(ms int64) string {
		if ms == 0 {
			return "never"
		}
		return time.UnixMilli(ms).Format("2006-01-02 15:04:05")
	}
	line := fmt.Sprintf("Mail        %s · last sent %s · last failed %s", name, at(m.OK), at(m.Failed))
	if m.Failing != 0 {
		line += " · FAILING since " + at(m.Failing) + ": nobody can sign in"
	}
	return line
}

func cmdStatus(ctx context.Context, dir string, args []string) error {
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		return err
	}
	// First, whatever else there is: it is billed for as long as it is on.
	if w := e.S.Watch; w != nil {
		fmt.Printf("Watch       %s every %dm from AWS %s · up to $%.2f a month · `nshc watch status`\n", w.URL, w.Minutes, w.Region, w.Monthly)
	}
	if len(e.S.Targets) == 0 {
		fmt.Println("nothing deployed · run `nshc dev` to try it here, `nshc` to deploy it")
		return nil
	}
	if e.S.Active == "" {
		fmt.Println("Write end   none · run `nshc` to deploy one")
	} else {
		fmt.Printf("Write end   %s\n", e.S.Active)
	}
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
			line = fmt.Sprintf("%d files, changed since %s was deployed · run `nshc deploy --target %s`", files, a.Name, provider.Spelling(a.Kind))
		case a != nil:
			line = fmt.Sprintf("%d files · nshc has uploaded nothing for %s (`nshc serve` serves the directory as it is)", files, a.Name)
		}
		fmt.Printf("Site        %s · %s\n", s.Dir, line)
	}
	fmt.Println()
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "TARGET\tKIND\tSTATUS\tWRITE STATE\tRECORDS\tENTRY")
	var errs, mails []string
	for i := range e.S.Targets {
		t := &e.S.Targets[i]
		ws, n := "?", "?"
		if t.Status == "destroyed" {
			ws, n = "-", "-"
		} else if b, err := e.Open(ctx, t); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", t.Name, err))
		} else {
			if s, m, err := b.State(ctx); err != nil {
				errs = append(errs, fmt.Sprintf("%s state: %v", t.Name, err))
			} else {
				ws = s
				if m != "" {
					ws += " → " + m
				}
			}
			if m, err := b.Mail(ctx); err != nil {
				errs = append(errs, fmt.Sprintf("%s mail: %v", t.Name, err))
			} else if m != (backend.MailState{}) {
				mails = append(mails, mailLine(t.Name, m))
			}
			if s, err := b.Export(ctx); err != nil {
				errs = append(errs, fmt.Sprintf("%s export: %v", t.Name, err))
			} else {
				n = fmt.Sprint(s.Count())
			}
			b.Close()
		}
		status := t.Status
		if t.Status == "preview" && t.Preview == migrate.DevLabel {
			status = "dev stand-in"
		} else if t.Status == "preview" {
			// A preview costs what a target costs for as long as it exists.
			status = fmt.Sprintf("preview %s · %dd old", t.Preview, (time.Now().Unix()-t.Created)/86400)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, provider.Spelling(t.Kind), status, ws, n, t.URL())
	}
	w.Flush()
	for _, line := range mails {
		fmt.Println(line)
	}
	for _, msg := range errs {
		fmt.Fprintf(os.Stderr, "! %s\n", msg)
	}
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
			if rs == nil {
				rs = []backend.Record{} // an empty list is [], not null
			}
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
	if c.Storage != nil {
		store, err := e.Files(ctx, t)
		if err != nil {
			return err
		}
		if store == nil {
			return fmt.Errorf("%s was deployed before cloud.ts had a storage; run `nshc deploy` first", t.Name)
		}
		return apiFiles(ctx, api, store, id, c, op, pos[2:], *reqID, show)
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

// cmdSetup says whether this machine and the accounts behind its credentials
// are ready for real targets. It needs no project and changes nothing.
func cmdSetup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	policy := fs.Bool("policy", false, "print only what to ask an administrator for")
	asJSON := fs.Bool("json", false, "print the findings as JSON")
	var kinds []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		kinds, args = append(kinds, args[0]), args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("usage: nshc setup [cf|aws|aws/postgres|docker] [--policy] [--json]")
	}
	// With no kind named this is a survey of all of them, and a kind nobody
	// has credentials for is not a failure.
	named := len(kinds) > 0
	if !named {
		kinds = provider.Order()
	}
	creds := provider.EnvCredentials{}
	found := map[string]provider.Readiness{}
	missing := 0
	for i, k := range kinds {
		if named {
			k = provider.Resolve(k, "", nil, creds)
		}
		p, err := provider.Get(k)
		if err != nil {
			return err
		}
		pr, ok := p.(provider.Preparer)
		if !ok {
			continue
		}
		k = provider.Spelling(k)
		r := pr.Ready(ctx, creds)
		found[k] = r
		missing += len(r.Missing(nil))
		if *asJSON {
			continue
		}
		if *policy {
			if r.Fix != "" {
				fmt.Println(r.Fix)
			}
			continue
		}
		if i > 0 {
			fmt.Println()
		}
		head := k
		if r.Account != "" {
			head += "  " + r.Account
		}
		fmt.Println(head)
		open := false
		for _, c := range r.Checks {
			mark := map[string]string{provider.CheckOK: "✓", provider.CheckMissing: "✗", provider.CheckUnknown: "?", provider.CheckNote: "·"}[c.State]
			open = open || c.State == provider.CheckMissing || c.State == provider.CheckUnknown
			fmt.Printf("  %s %-26s %s\n", mark, c.Name, c.Detail)
		}
		if open && r.Fix != "" {
			fmt.Printf("\n  What a %s target needs, to hand to whoever grants access (`nshc setup %s --policy` prints only this):\n\n", k, k)
			for _, line := range strings.Split(r.Fix, "\n") {
				fmt.Println("  " + line)
			}
		}
	}
	if *asJSON {
		b, _ := json.MarshalIndent(found, "", "  ")
		fmt.Println(string(b))
	}
	if missing > 0 && named && !*policy {
		return fmt.Errorf("%d thing(s) missing; nothing was created or changed", missing)
	}
	return nil
}
