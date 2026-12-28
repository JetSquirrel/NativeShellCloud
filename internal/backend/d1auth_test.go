package backend

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"nshc/internal/model"
)

// The sign-in state of a test run's backend keeps the rules the other
// backends keep: who may sign in, how often a code is sent, how many guesses
// a code takes, and that a code and a session each end.
func TestD1RunAuthStore(t *testing.T) {
	ctx := context.Background()
	app, err := model.Parse("cloud.ts", `import { app, auth, collection, field } from 'nsh-cloud'
export default app({ auth: auth.emailOTP(), todos: collection({ title: field.string().max(200) }).owner() })`)
	if err != nil {
		t.Fatal(err)
	}
	d, err := OpenD1Run(app, filepath.Join(t.TempDir(), "run.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(d.Apply(ctx, StateOpen))
	diff, err := d.PlanMembers(ctx, []string{"a@example.com"})
	must(err)
	must(d.ApplyMembers(ctx, diff))
	var _ AuthStore = d

	is := func(what string, got bool, err error, want bool) {
		t.Helper()
		must(err)
		if got != want {
			t.Fatalf("%s: got %v, want %v", what, got, want)
		}
	}
	ok, err := d.CanSignIn(ctx, "a@example.com")
	is("a member may sign in", ok, err, true)
	ok, err = d.CanSignIn(ctx, "stranger@example.com")
	is("a stranger may not", ok, err, false)

	now := int64(1_800_000_000_000)
	signInState(t, ctx, d, now)
	const hour = int64(3_600_000)
	must(d.CreateSession(ctx, "t1", "a@example.com", now, hour))
	email, ok, err := d.SessionEmail(ctx, "t1", now+1)
	is("a session", ok && email == "a@example.com", err, true)
	_, ok, err = d.SessionEmail(ctx, "t1", now+hour)
	is("a session past its time", ok, err, false)
	_, ok, err = d.SessionEmail(ctx, "nope", now)
	is("no such session", ok, err, false)
	must(d.DeleteSession(ctx, "t1"))
	_, ok, err = d.SessionEmail(ctx, "t1", now+1)
	is("a session signed out of", ok, err, false)
}

// signInState holds an AuthStore to the rules every backend keeps for codes,
// for the limits on asking for them, and for what became of the mail.
func signInState(t *testing.T, ctx context.Context, b interface {
	Backend
	AuthStore
}, now int64) {
	t.Helper()
	is := func(what string, want bool) func(bool, error) {
		return func(got bool, err error) {
			t.Helper()
			if err != nil || got != want {
				t.Errorf("%s: got %v (%v), want %v", what, got, err, want)
			}
		}
	}
	const minute, hour, ttl = int64(60_000), int64(3_600_000), int64(600_000)
	const a, other = "a@example.com", "f-other"
	is("first code", true)(b.IssueCode(ctx, "f1", a, "h1", now, ttl, minute))
	is("a second code within the minute", false)(b.IssueCode(ctx, "f1", a, "h2", now+minute-1, ttl, minute))
	is("another flow is not held back by it", true)(b.IssueCode(ctx, other, a, "h3", now+1, ttl, minute))
	for range 6 {
		is("a wrong guess", false)(b.UseCode(ctx, other, "wrong", now+2, 5))
	}
	is("the right code after five wrong guesses", false)(b.UseCode(ctx, other, "h3", now+3, 5))
	is("a code in another flow", false)(b.UseCode(ctx, other, "h1", now+3, 5))
	is("a flow nobody opened", false)(b.UseCode(ctx, "f-none", "h1", now+3, 5))
	is("the code of the first flow, all the same", true)(b.UseCode(ctx, "f1", "h1", now+3, 5))
	is("a code twice", false)(b.UseCode(ctx, "f1", "h1", now+4, 5))
	is("a new code after a minute", true)(b.IssueCode(ctx, other, a, "h4", now+1+minute, ttl, minute))
	is("the replaced code", false)(b.UseCode(ctx, other, "h3", now+minute+2, 5))
	is("the new one: its guesses start again", true)(b.UseCode(ctx, other, "h4", now+minute+3, 5))
	is("a code to let expire", true)(b.IssueCode(ctx, "f2", a, "h5", now, ttl, minute))
	is("a code past its time", false)(b.UseCode(ctx, "f2", "h5", now+ttl, 5))

	for i := range int64(3) {
		is("within the limit", true)(b.Take(ctx, "k", now+i, hour, 3))
	}
	is("over the limit", false)(b.Take(ctx, "k", now+hour-1, hour, 3))
	is("another key", true)(b.Take(ctx, "k2", now+hour-1, hour, 3))
	is("the next window", true)(b.Take(ctx, "k", now+hour, hour, 1))
	is("which counts from one", false)(b.Take(ctx, "k", now+hour+1, hour, 1))
	if err := b.Release(ctx, "k", "k-none"); err != nil {
		t.Error(err)
	}
	is("a released key", true)(b.Take(ctx, "k", now+hour+2, hour, 1))
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for range 12 {
		wg.Go(func() {
			if ok, err := b.Take(ctx, "k-race", now, hour, 4); err != nil {
				t.Error(err)
			} else if ok {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if n := admitted.Load(); n != 4 {
		t.Errorf("%d of 12 requests at once were admitted, want 4", n)
	}

	mail := func(what string, want MailState) {
		t.Helper()
		if got, err := b.Mail(ctx); err != nil || got != want {
			t.Errorf("mail, %s: %+v (%v), want %+v", what, got, err, want)
		}
	}
	mail("before any", MailState{})
	for i, ok := range []bool{true, false, false} {
		if err := b.RecordMail(ctx, ok, now+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	mail("failing", MailState{OK: now, Failed: now + 2, Failing: now + 1})
	if err := b.RecordMail(ctx, true, now+3); err != nil {
		t.Fatal(err)
	}
	mail("working again", MailState{OK: now + 3, Failed: now + 2})
}
