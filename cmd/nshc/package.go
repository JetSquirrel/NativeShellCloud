package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nshc/internal/model"
	"nshc/internal/packages"
	"nshc/internal/project"
	"nshc/internal/provider"
)

const packageUsage = "usage: nshc package push <dist> [--dry-run] | nshc package list"

// openRegistry reaches the package registry as the app of c uses it.
func openRegistry(app *packages.App, c *packages.Config, yes bool) (*packages.Registry, error) {
	in := bufio.NewReader(os.Stdin)
	confirm := func(q string) bool {
		if yes {
			fmt.Printf("%s [y/N] y (--yes)\n", q)
			return true
		}
		fmt.Printf("%s [y/N] ", q)
		line, _ := in.ReadString('\n')
		return strings.EqualFold(strings.TrimSpace(line), "y")
	}
	cloud, err := provider.OpenPackages(packages.Name, provider.EnvCredentials{})
	if err != nil {
		return nil, err
	}
	return &packages.Registry{App: app, Config: c, Cloud: cloud, Confirm: confirm, Out: os.Stdout, HTTP: http.DefaultClient, Wait: 5 * time.Minute}, nil
}

// cmdPackage keeps an app's signed packages. Apps are given one by
// `nshc deploy --package`.
func cmdPackage(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("package", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "push: check the package, and upload nothing")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	push := len(pos) == 2 && pos[0] == "push"
	if !push && (len(pos) != 1 || pos[0] != "list" || *dry) {
		return errors.New(packageUsage)
	}
	app, err := packages.LoadApp(dir)
	if err != nil {
		return err
	}
	c, err := packages.LoadConfig(dir, app)
	if err != nil {
		return err
	}
	if !push {
		r, err := openRegistry(app, c, false)
		if err != nil {
			return err
		}
		x, err := r.List(ctx)
		if err != nil {
			return err
		}
		printPackages(c, x)
		return nil
	}

	if err := app.Takes(); err != nil {
		return err
	}
	if err := packages.CheckClient(dir, c); err != nil {
		return err
	}
	var backend *model.App
	if project.HasCloud(dir) {
		// Not project.Load: where packages are pushed there need be no
		// member list.
		if backend, err = model.LoadFile(filepath.Join(dir, "cloud.ts")); err != nil {
			return err
		}
	}
	dist := pos[1]
	if !filepath.IsAbs(dist) {
		dist = filepath.Join(dir, dist)
	}
	b, err := packages.Read(ctx, app, dist, packages.NshVerify)
	if err != nil {
		return err
	}
	fmt.Printf("✓ Build %d  %s · signed for the apps that nsh.json describes\n", b.Number, b.Version)
	if *dry {
		fmt.Println("dry run: nothing was uploaded")
		return nil
	}
	r, err := openRegistry(app, c, false)
	if err != nil {
		return err
	}
	if err := r.Push(ctx, b, backend); err != nil {
		return err
	}
	fmt.Printf("Next: nshc deploy --package %d gives it to every installed app\n", b.Number)
	return nil
}

func printPackages(c *packages.Config, x *packages.Index) {
	fmt.Printf("%s · %s\n", x.App, c.Origin)
	if len(x.Builds) == 0 {
		fmt.Println("no packages yet; nshc package push <dist> adds one")
		return
	}
	day := func(t int64) string { return time.Unix(t, 0).Format("2006-01-02 15:04") }
	for i := len(x.Builds) - 1; i >= 0; i-- {
		r := x.Builds[i]
		what := "not released"
		switch {
		case r.Number == x.Current:
			what = "released " + day(r.Released) + " · apps get this one"
		case r.Released != 0 && r.Number > x.Current:
			what = "released " + day(r.Released) + " · stopped"
		case r.Released != 0:
			what = "released " + day(r.Released)
		}
		fmt.Printf("build %-5d %-10s pushed %s · nsh %s or newer · %s\n", r.Number, r.Version, day(r.Pushed), r.MinRuntime, what)
	}
}

// packageStep is the part of `nshc deploy` that is about the installed apps:
// setting up the package registry, or releasing a build from it.
type packageStep struct {
	dir   string
	reg   *packages.Registry
	init  bool
	build int64 // 0: none
}

// planPackage checks all that can be known before the backend is touched.
// It returns nil when neither flag was given.
func planPackage(dir, origin string, build int64, yes bool) (*packageStep, error) {
	if origin == "" && build == 0 {
		return nil, nil
	}
	app, err := packages.LoadApp(dir)
	if err != nil {
		return nil, err
	}
	var c *packages.Config
	if origin != "" {
		c, err = packages.NewConfig(dir, app, strings.TrimRight(origin, "/"))
	} else {
		c, err = packages.LoadConfig(dir, app)
	}
	if err != nil {
		return nil, err
	}
	reg, err := openRegistry(app, c, yes)
	if err != nil {
		return nil, err
	}
	return &packageStep{dir: dir, reg: reg, init: origin != "", build: build}, nil
}

// check looks at the build before the backend is deployed. real says whether
// installed apps can reach that backend; have is its model, nil without one.
func (s *packageStep) check(ctx context.Context, real bool, have *model.App) error {
	if s == nil || s.build == 0 {
		return nil
	}
	if !real {
		return errors.New("the backend here is a stand-in on this machine, which installed apps do not reach; nothing was deployed")
	}
	return s.reg.Check(ctx, s.build, have)
}

// run does the step, once the backend is deployed.
func (s *packageStep) run(ctx context.Context, have *model.App) error {
	if s == nil {
		return nil
	}
	if s.init {
		if err := s.reg.Init(ctx); err != nil {
			return err
		}
		wrote, err := s.reg.Config.Save(s.dir)
		if err != nil {
			return err
		}
		if len(wrote) > 0 {
			fmt.Printf("✓ %s written · commit them, and call getUpdate() of %s once the app is up\n", strings.Join(wrote, " and "), packages.ClientFile)
			fmt.Println("Updates reach only the apps that were built with it.")
		}
		if err := s.reg.App.Takes(); err != nil {
			fmt.Printf("! %v\n", err)
		}
	}
	if s.build != 0 {
		return s.reg.Release(ctx, s.build, have)
	}
	return nil
}
