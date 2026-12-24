package backend

import (
	"context"
	"path/filepath"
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

	const minute, hour = int64(60_000), int64(3_600_000)
	now := int64(1_000_000_000)
	ok, err = d.IssueCode(ctx, "a@example.com", "h1", now, 10*minute, minute, 3)
	is("first code", ok, err, true)
	ok, err = d.IssueCode(ctx, "a@example.com", "h2", now+1000, 10*minute, minute, 3)
	is("a second code inside the gap", ok, err, false)
	ok, err = d.IssueCode(ctx, "a@example.com", "h2", now+minute, 10*minute, minute, 3)
	is("a second code after the gap", ok, err, true)
	ok, err = d.IssueCode(ctx, "a@example.com", "h3", now+2*minute, 10*minute, minute, 3)
	is("third code of the hour", ok, err, true)
	ok, err = d.IssueCode(ctx, "a@example.com", "h4", now+3*minute, 10*minute, minute, 3)
	is("a fourth code in the hour", ok, err, false)
	ok, err = d.IssueCode(ctx, "a@example.com", "h4", now+hour, 10*minute, minute, 3)
	is("a code in the next hour", ok, err, true)

	at := now + hour + 1
	ok, err = d.UseCode(ctx, "a@example.com", "h1", at, 3)
	is("an old code", ok, err, false)
	ok, err = d.UseCode(ctx, "a@example.com", "h4", at, 3)
	is("the current code", ok, err, true)
	ok, err = d.UseCode(ctx, "a@example.com", "h4", at, 3)
	is("the same code again", ok, err, false)

	ok, err = d.IssueCode(ctx, "a@example.com", "h5", now+2*hour, 10*minute, minute, 3)
	is("another code", ok, err, true)
	for range 3 {
		ok, err = d.UseCode(ctx, "a@example.com", "wrong", now+2*hour+1, 3)
		is("a wrong guess", ok, err, false)
	}
	ok, err = d.UseCode(ctx, "a@example.com", "h5", now+2*hour+2, 3)
	is("the right code after three wrong guesses", ok, err, false)
	ok, err = d.IssueCode(ctx, "a@example.com", "h6", now+3*hour, minute, minute, 3)
	is("a short-lived code", ok, err, true)
	ok, err = d.UseCode(ctx, "a@example.com", "h6", now+3*hour+minute, 3)
	is("a code past its time", ok, err, false)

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
