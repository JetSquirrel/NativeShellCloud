package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"nshc/internal/farm"
	"nshc/internal/migrate"
	"nshc/internal/project"
	"nshc/internal/provider"
)

// farmJob is what every place a device runs in is given.
type farmJob struct {
	bundle   []byte
	device   string
	code     string
	headless bool
	pass     []string
	nsh      string // the nsh version this machine has, e.g. "0.12.0"; "" if unknown
}

// cmdFarm runs the app's own tests (`nsh test`) on each device named. Every
// device gets the same bundle of the app's sources and a backend of its own,
// started next to it for the run. Devices this machine has run here; with
// NSHC_AWS_REMOTE=1, Linux and Windows run on virtual machines and Android on
// a phone of AWS Device Farm, all in the account the aws command line uses.
func cmdFarm(ctx context.Context, dir string, args []string) error {
	var pass []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, pass = args[:i], args[i+1:]
	}
	fs := flag.NewFlagSet("farm", flag.ContinueOnError)
	on := fs.String("on", "headless", "devices, comma separated")
	code := fs.String("code", "123456", "the sign-in code every member gets")
	here := fs.Bool("here", false, "run every device on this machine")
	show := fs.Bool("show", false, "let the apps show on this machine's screen")
	phone := fs.String("device", "", "the phone of the device farm, by name")
	mf := fs.String("members-file", "", "")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return fmt.Errorf("nshc farm takes no arguments, got %q; what follows `--` goes to nsh test", pos[0])
	}
	var devices []string
	for d := range strings.SplitSeq(*on, ",") {
		d = strings.TrimSpace(d)
		switch {
		case d == "":
		case !slices.Contains(farm.Devices, d):
			return fmt.Errorf("--on %s: not a device nsh test runs on; choose from %s", d, strings.Join(farm.Devices, ", "))
		case !slices.Contains(devices, d):
			devices = append(devices, d)
		}
	}
	if len(devices) == 0 {
		return errors.New("--on names no device")
	}
	if !regexp.MustCompile(`^[0-9]{6}$`).MatchString(*code) {
		return errors.New("--code must be 6 digits")
	}
	if !project.IsNshApp(dir) {
		return errors.New("nshc farm runs the tests of an nsh app, and this directory has no nsh.json")
	}
	e, err := migrate.NewEnv(dir, *mf)
	if err != nil {
		return err
	}
	remote := !*here && e.Creds.Lookup("", provider.KeyAWSRemote) == "1"
	places := map[string]string{}
	for _, d := range devices {
		places[d] = farmPlace(d, remote)
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	nshVer, nshFrom, err := resolveNshVersion(ctx, dir)
	if err != nil {
		return err
	}
	bundle, err := farm.Pack(ctx, dir, e.MembersPath)
	if err != nil {
		return err
	}
	fmt.Printf("Bundle      %d KB of the app's sources, the same for every device\n", (len(bundle)+1023)/1024)
	fmt.Printf("Backend     one for each device, next to it: the members of the project, no records, gone after the run\n")
	fmt.Printf("Sign-in     code %s, for every member\n", *code)
	if nshVer != "" && nshFrom == ".nsh_version" {
		fmt.Printf("nsh         v%s (from .nsh_version)\n", nshVer)
	}
	for _, d := range devices {
		fmt.Printf("Device      %-9s %s\n", d, farmPlaceLabel(places[d]))
	}

	var results []farm.Result
	for _, d := range devices {
		if ctx.Err() != nil {
			break
		}
		fmt.Printf("\n── %s ──\n", d)
		job := farmJob{bundle: bundle, device: d, code: *code, headless: !*show, pass: pass, nsh: nshVer}
		start := time.Now()
		var err error
		switch places[d] {
		case "ec2":
			err = farmEC2(ctx, e, job)
		case "devicefarm":
			err = farmDeviceFarm(ctx, e, job, *phone)
		default:
			err = farmHere(ctx, job)
		}
		r := farm.Result{Device: d, OK: err == nil, Seconds: time.Since(start).Seconds()}
		if err != nil {
			r.Note = err.Error()
		}
		results = append(results, r)
	}
	fmt.Println()
	failed := 0
	for _, r := range results {
		took := time.Duration(r.Seconds * float64(time.Second)).Round(time.Second)
		if r.OK {
			fmt.Printf("✓ %-9s passed  %-6s %s\n", r.Device, took, farmPlaceLabel(places[r.Device]))
			continue
		}
		failed++
		fmt.Printf("✗ %-9s failed  %-6s %s  · %s\n", r.Device, took, farmPlaceLabel(places[r.Device]), strings.ReplaceAll(r.Note, "\n", "\n    "))
	}
	if n := len(devices) - len(results); n > 0 {
		return fmt.Errorf("interrupted: %d of %d devices did not run", n, len(devices))
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d devices failed", failed, len(results))
	}
	return nil
}

// farmPlace says where a device runs: "here", "ec2" or "devicefarm".
func farmPlace(device string, remote bool) string {
	if !remote {
		return "here"
	}
	switch device {
	case "linux", "windows":
		if device != runtime.GOOS {
			return "ec2"
		}
	case "android":
		return "devicefarm"
	}
	return "here"
}

func farmPlaceLabel(place string) string {
	switch place {
	case "ec2":
		return "a virtual machine (AWS EC2), deleted after"
	case "devicefarm":
		return "a phone of AWS Device Farm"
	}
	return "this machine"
}

// farmHere runs a job on this machine, in a copy of the bundle.
func farmHere(ctx context.Context, job farmJob) error {
	tmp, err := os.MkdirTemp("", "nshc-farm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := farm.Unpack(job.bundle, tmp); err != nil {
		return err
	}
	return farm.Run{Dir: tmp, Device: job.device, Code: job.code, Headless: job.headless, Pass: job.pass,
		Stdout: os.Stdout, Stderr: os.Stderr}.Do(ctx)
}
