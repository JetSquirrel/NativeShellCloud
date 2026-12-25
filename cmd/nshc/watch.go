package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"nshc/internal/migrate"
	"nshc/internal/project"
	"nshc/internal/provider"
	"nshc/internal/watch"
)

// cmdWatch looks at the app from outside. By itself it runs the checks on
// this machine; enable has CloudWatch run the same ones.
func cmdWatch(ctx context.Context, dir string, args []string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) > 0 {
		switch args[0] {
		case "enable":
			return watchEnable(ctx, dir, args[1:])
		case "status":
			return watchStatus(ctx, dir, args[1:])
		case "disable":
			return watchDisable(ctx, dir, args[1:])
		case "dashboard":
			if len(args) > 1 {
				return errors.New("usage: nshc watch dashboard")
			}
			fmt.Print(watch.Dashboard)
			return nil
		}
	}
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	raw := fs.String("url", "", "the app's origin (default: its public address, or the entry of `nshc serve`)")
	every := fs.Duration("every", 0, "check again and again, this far apart; at least 5s")
	greptime := fs.String("greptime", "", greptimeUsage+"; off records nothing (default: "+watch.DefaultGreptime+", when one answers there)")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return fmt.Errorf("unknown nshc watch %q; it takes enable, status, disable, dashboard, or flags only", pos[0])
	}
	if *every != 0 && *every < 5*time.Second {
		return errors.New("--every takes 5s or more")
	}
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		return err
	}
	origin, err := watchOrigin(e, *raw)
	if err != nil {
		return err
	}
	rec, err := openLocal(ctx, e, *greptime, false)
	if err != nil {
		return err
	}
	defer rec.Close()
	return watchHere(ctx, rec, origin, e.P.App.Site != nil, *every)
}

// watchOrigin is the address to look at: the one given, the app's public
// address, the write end's own, or the entry `nshc serve` runs here.
func watchOrigin(e *migrate.Env, given string) (string, error) {
	if given != "" {
		return watch.Origin(given)
	}
	// `nshc init` writes an address of example.com until there is a real one.
	if ep := e.S.Endpoint; ep != "" && !strings.HasSuffix(ep, "example.com") {
		return watch.Origin(ep)
	}
	if t := e.S.ActiveTarget(); t != nil && t.Entry != "" {
		return watch.Origin(t.Entry)
	}
	return "http://127.0.0.1:8787", nil
}

func watchHere(ctx context.Context, rec *watch.Local, origin string, site bool, every time.Duration) error {
	fmt.Printf("Watch       %s\n", origin)
	at := time.Now()
	r, err := watch.Probe(ctx, origin, site)
	if err != nil {
		return err
	}
	rec.Record(ctx, origin, at, r)
	for _, c := range r.Checks {
		if c.OK {
			fmt.Printf("✓ %s  %d ms\n", c.Name, c.MS)
		} else {
			fmt.Printf("✗ %s\n    %s\n", c.Name, c.Got)
		}
	}
	if every == 0 {
		if !r.OK {
			return fmt.Errorf("%s is not up", origin)
		}
		return nil
	}
	fmt.Printf("\nAgain every %s; only changes are printed. Ctrl-C ends it\n", every)
	up, since, runs, failed := r.OK, time.Now(), 1, 0
	if !up {
		failed++
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			fmt.Printf("\n%d runs, %d failed\n", runs, failed)
			return nil
		case <-tick.C:
		}
		at := time.Now()
		r, err := watch.Probe(ctx, origin, site)
		if ctx.Err() != nil {
			continue
		}
		if err != nil {
			return err
		}
		rec.Record(ctx, origin, at, r)
		runs++
		if !r.OK {
			failed++
		}
		if r.OK != up {
			now := time.Now()
			if r.OK {
				fmt.Printf("%s  ✓ RECOVERED after %s\n", now.Format("15:04:05"), now.Sub(since).Round(time.Second))
			} else {
				fmt.Printf("%s  ✗ DOWN  %s\n", now.Format("15:04:05"), r.Problems())
			}
			up, since = r.OK, now
		}
	}
}

func watchCloud(region string) (watch.Cloud, error) {
	run, err := provider.AWSRunner(region)
	return watch.Cloud{Run: run, Log: func(s string) { fmt.Printf("· %s\n", s) }, Poll: 3 * time.Second, Settle: 10 * time.Second}, err
}

// watchRegion is the region the operator works in, and where that was said.
// It is never chosen for them: it decides where the data is kept.
func watchRegion(ctx context.Context, e *migrate.Env, given string) (region, from string, err error) {
	if given != "" {
		return given, "--region", nil
	}
	if r := e.Creds.Lookup("", provider.KeyAWSRegion); r != "" {
		return r, provider.KeyAWSRegion, nil
	}
	out, _ := exec.CommandContext(ctx, "aws", "configure", "get", "region").Output()
	if r := strings.TrimSpace(string(out)); r != "" {
		return r, "the aws command line's configuration", nil
	}
	return "", "", errors.New("which AWS region? pass --region: it is where the results and the mail address are kept")
}

var regionRe = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
var watchMailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// watchMail is who gets the alerts: the address given, or the first owner.
func watchMail(e *migrate.Env, given string) (string, error) {
	for _, m := range e.P.Members.Members {
		if given == "" && m.Role == "owner" {
			given = m.Email
		}
	}
	if !watchMailRe.MatchString(given) {
		return "", fmt.Errorf("--email %q is not a mail address", given)
	}
	if strings.HasSuffix(strings.ToLower(given), "@example.com") {
		return "", fmt.Errorf("%s is a placeholder nobody reads; pass --email, or --members-file as for deploy", given)
	}
	return given, nil
}

func watchEnable(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("watch enable", flag.ContinueOnError)
	raw := fs.String("url", "", "the app's public origin")
	every := fs.Duration("every", watch.DefaultEvery, "how often to check: whole minutes, 1m to 1h")
	reg := fs.String("region", "", "the AWS region to check from")
	mail := fs.String("email", "", "who gets the mail (default: the first owner in "+project.MembersFile+")")
	days := fs.Int("days", 0, "stop by itself after so many days (default: runs until disabled)")
	limit := fs.Float64("max-monthly", 0, "refuse when the estimate passes this many USD a month")
	mf := fs.String("members-file", "", "")
	yes := fs.Bool("yes", false, "skip the confirmation")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return fmt.Errorf("nshc watch enable takes no arguments, got %q", pos[0])
	}
	rate, err := watch.Rate(*every)
	if err != nil {
		return err
	}
	if *days < 0 || *days > 365 {
		return errors.New("--days takes 1 to 365")
	}
	e, err := migrate.NewEnv(dir, *mf)
	if err != nil {
		return err
	}
	e.Yes = *yes
	unlock, err := e.Store.Lock("watch")
	if err != nil {
		return err
	}
	defer unlock()
	if e.S, err = e.Store.Load(); err != nil {
		return err
	}
	if w := e.S.Watch; w != nil {
		return fmt.Errorf("%s is already watched from AWS %s, every %dm (%s); `nshc watch disable` first", w.URL, w.Region, w.Minutes, w.Status)
	}
	if e.Creds.Lookup("", provider.KeyAWSRemote) != "1" {
		return fmt.Errorf("this makes resources that cost money in an AWS account; set %s=1 to allow it. `nshc watch` alone checks from this machine, for free", provider.KeyAWSRemote)
	}
	origin, err := watchOrigin(e, *raw)
	if err != nil {
		return err
	}
	if err := watch.Public(origin); err != nil {
		return fmt.Errorf("%w; give it with --url", err)
	}
	if *mail, err = watchMail(e, *mail); err != nil {
		return err
	}
	region, from, err := watchRegion(ctx, e, *reg)
	if err != nil {
		return err
	}
	if !regionRe.MatchString(region) {
		return fmt.Errorf("%q is not an AWS region such as ap-east-1", region)
	}

	// What is already failing, or is the wrong address, is not worth paying for.
	site := e.P.App.Site != nil
	r, err := watch.Probe(ctx, origin, site)
	if err != nil {
		return err
	}
	if !r.OK {
		return fmt.Errorf("%s does not pass the checks from here, so nothing was made: %s", origin, r.Problems())
	}
	c, err := watchCloud(region)
	if err != nil {
		return err
	}
	account, err := c.Account(ctx)
	if err != nil {
		return err
	}
	name := watch.Name(e.Slug())
	if url, found, err := c.Find(ctx, name); err != nil {
		return err
	} else if found {
		return fmt.Errorf("account %s already has a canary %s in %s, watching %q, that this project has no record of. If it is this app's, `nshc watch disable --region %s` deletes it", account, name, region, url, region)
	}

	prices := watch.ReadPrices(ctx, watch.PriceList, region)
	est := watch.EstimateMonth(prices, *every)
	fmt.Printf("Watch       %s  %s, %d checks a run\n", origin, rate, len(r.Checks))
	fmt.Printf("Account     AWS %s\n", account)
	fmt.Printf("Region      %s  (from %s)\n", region, from)
	fmt.Printf("Kept there  the app's address, %d days of results and logs, and %s. No data of the app's users\n", watch.KeepDays, *mail)
	fmt.Printf("Mail        %s, after two failed runs in a row (about %d minutes) and on recovery\n", *mail, 2*int(every.Minutes()))
	fmt.Printf("Makes       a CloudWatch Synthetics canary %s with its Lambda, role, logs and bucket, an alarm, a mail topic\n", name)
	fmt.Printf("Requests    up to %d a month to the app, billed by the cloud it runs on\n", est.Runs*len(r.Checks))
	fmt.Printf("Cost        up to about $%.2f a month: %d runs at $%.4f = $%.2f, Lambda $%.2f, logs and storage $%.2f, metrics and alarm $%.2f\n",
		est.Total(), est.Runs, prices.Run, est.Canary, est.Lambda, est.Logs, est.Alerts)
	if prices.Listed {
		fmt.Println("            an estimate from AWS's price list of today, before tax and free tiers. More visitors do not change it")
	} else {
		fmt.Println("            AWS's price list could not be read: this uses the highest prices known, of 2026-12-24")
	}
	if region != watch.CompareRegion {
		if o := watch.ReadPrices(ctx, watch.PriceList, watch.CompareRegion); o.Listed {
			fmt.Printf("Compare     $%.2f in %s; $%.2f here with --every %s. The region decides where the data above is kept: choose it by your rules, not by the price\n",
				watch.EstimateMonth(o, *every).Total(), watch.CompareRegion, watch.EstimateMonth(prices, min(3**every, time.Hour)).Total(), short(min(3**every, time.Hour)))
		}
	}
	if *days > 0 {
		fmt.Printf("Ends        by itself after %d days; the alarm and the rest stay until `nshc watch disable`\n", *days)
	} else {
		fmt.Println("Ends        never by itself: it is billed until `nshc watch disable`")
	}
	if *limit > 0 && est.Total() > *limit {
		return fmt.Errorf("that is over --max-monthly %.2f; nothing was made", *limit)
	}
	if !e.Confirm("Make it?") {
		return errors.New("nothing was made; --yes goes ahead")
	}

	now := time.Now().Unix()
	w := &project.Watch{Name: name, URL: origin, Email: *mail, Account: account, Region: region,
		Minutes: int(*every / time.Minute), Monthly: est.Total(), Created: now, Status: "creating"}
	if *days > 0 {
		w.Until = now + int64(*days)*86400
	}
	if err := watchMake(ctx, e, c, w, site); err != nil {
		return err
	}
	fmt.Printf("✓ watched every %s from AWS %s\n", short(*every), region)
	fmt.Printf("Next: open the mail AWS just sent to %s and confirm it. Until then no alert is delivered\n", *mail)
	return nil
}

// watchMake makes w and keeps its record, or leaves neither behind.
func watchMake(ctx context.Context, e *migrate.Env, c watch.Cloud, w *project.Watch, site bool) error {
	// The record comes first, so that nothing is ever made without one.
	e.S.Watch = w
	if err := e.Store.Save(e.S); err != nil {
		return err
	}
	err := c.Enable(ctx, w, site)
	if err == nil {
		w.Status = "on"
		return e.Store.Save(e.S)
	}
	if !errors.Is(err, watch.ErrTaken) {
		fmt.Fprintf(os.Stderr, "it did not work out; deleting what was made\n")
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Minute)
		defer cancel()
		if derr := c.Disable(bg, w); derr != nil {
			return fmt.Errorf("%w\nand cleaning up failed: %v\nsomething may still be there and be billed: run `nshc watch disable`", err, derr)
		}
	}
	e.S.Watch = nil
	return errors.Join(err, e.Store.Save(e.S))
}

// short writes 5m0s as 5m.
func short(d time.Duration) string {
	if d == time.Hour {
		return "1h"
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}

func watchStatus(ctx context.Context, dir string, args []string) error {
	if len(args) > 0 {
		return errors.New("usage: nshc watch status")
	}
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		return err
	}
	w := e.S.Watch
	if w == nil {
		fmt.Println("not watched from the cloud, and nothing of it is billed · `nshc watch enable` prints what it would cost")
		return nil
	}
	until := time.Now().Unix()
	if w.Until > 0 {
		until = min(until, w.Until)
	}
	fmt.Printf("Watch       %s every %dm from AWS %s, account %s\n", w.URL, w.Minutes, w.Region, w.Account)
	fmt.Printf("Cost        up to $%.2f a month; up to about $%.2f since %s by that estimate (the bill itself is in the AWS console)\n",
		w.Monthly, w.Monthly*float64(until-w.Created)/(31*86400), time.Unix(w.Created, 0).Format("2006-01-02"))
	if w.Status != "on" {
		fmt.Printf("! %s was interrupted; `nshc watch disable` deletes what there is\n", map[string]string{"creating": "making it", "removing": "deleting it"}[w.Status])
	}
	c, err := watchCloud(w.Region)
	if err != nil {
		return err
	}
	s, err := c.Status(ctx, w)
	if err != nil {
		return err
	}
	fmt.Printf("Canary      %s  %s\n", w.Name, s.State)
	fmt.Printf("Alarm       %s\n", map[string]string{"OK": "OK", "ALARM": "ALARM: the app is failing its checks", "INSUFFICIENT_DATA": "no data yet", "": "none"}[s.Alarm])
	if s.Pending {
		fmt.Printf("! %s has not confirmed AWS's mail: no alert is delivered until then\n", w.Email)
	}
	for _, r := range s.Runs {
		if r.OK {
			fmt.Printf("  ✓ %s\n", r.At)
		} else {
			fmt.Printf("  ✗ %s  %s\n", r.At, r.Reason)
		}
	}
	return nil
}

func watchDisable(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("watch disable", flag.ContinueOnError)
	region := fs.String("region", "", "delete a watch this project has no record of, in that region")
	yes := fs.Bool("yes", false, "skip the confirmation")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return fmt.Errorf("nshc watch disable takes no arguments, got %q", pos[0])
	}
	e, err := migrate.NewEnv(dir, "")
	if err != nil {
		return err
	}
	e.Yes = *yes
	unlock, err := e.Store.Lock("watch")
	if err != nil {
		return err
	}
	defer unlock()
	if e.S, err = e.Store.Load(); err != nil {
		return err
	}
	w := e.S.Watch
	switch {
	case w != nil && *region != "" && *region != w.Region:
		return fmt.Errorf("the watch on record is in %s; disable that one first, without --region", w.Region)
	case w == nil && *region == "":
		fmt.Println("not watched from the cloud; nothing to delete")
		return nil
	case w == nil && !regionRe.MatchString(*region):
		return fmt.Errorf("%q is not an AWS region such as ap-east-1", *region)
	}
	at := *region
	if w != nil {
		at = w.Region
	}
	c, err := watchCloud(at)
	if err != nil {
		return err
	}
	if w == nil {
		account, err := c.Account(ctx)
		if err != nil {
			return err
		}
		name := watch.Name(e.Slug())
		url, found, err := c.Find(ctx, name)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("account %s has no canary %s in %s; nothing was deleted", account, name, at)
		}
		w = &project.Watch{Name: name, URL: url, Account: account, Region: at}
	}
	fmt.Printf("Delete      canary %s in AWS %s, account %s, watching %q; its alarm, mail topic, logs, role and results\n", w.Name, w.Region, w.Account, w.URL)
	if !e.Confirm("Delete it?") {
		return errors.New("nothing was deleted; --yes goes ahead")
	}
	if e.S.Watch != nil {
		w.Status = "removing"
		if err := e.Store.Save(e.S); err != nil {
			return err
		}
	}
	if err := c.Disable(ctx, w); err != nil {
		return fmt.Errorf("%w\nnot all of it is deleted, and it may still be billed: run the command again", err)
	}
	e.S.Watch = nil
	if err := e.Store.Save(e.S); err != nil {
		return err
	}
	fmt.Println("✓ no longer watched from the cloud; nothing of it is left to be billed")
	return nil
}
