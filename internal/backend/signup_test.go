package backend

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"nshc/internal/model"
)

// Whoever signed up is a member without being in the members file. Deploy
// must not take that for a removal, until the app stops being open.
func TestOpenSignupMembers(t *testing.T) {
	ctx := context.Background()
	open := func(auth, file string) *D1Run {
		t.Helper()
		app, err := model.Parse("cloud.ts", `import { app, auth, collection, field } from 'nsh-cloud'
export default app({ auth: `+auth+`, todos: collection({ title: field.string().max(200) }).owner() })`)
		if err != nil {
			t.Fatal(err)
		}
		d, err := OpenD1Run(app, file)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		if err := d.Apply(ctx, StateOpen); err != nil {
			t.Fatal(err)
		}
		return d
	}
	file := filepath.Join(t.TempDir(), "open.sqlite")
	const player = "player@example.com"
	id := &Identity{Provider: "cf", Subject: "otp:" + player, Email: player}

	closed := open("auth.emailOTP()", file)
	if err := closed.SignIn(ctx, id); err == nil {
		t.Fatal("a stranger signed in to a members-only app")
	}
	closed.Close()

	// The same database, opened to everyone by a later deploy.
	d := open("auth.emailOTP({ signup: 'open' })", file)
	if err := d.ApplyMembers(ctx, MemberDiff{Invite: []string{"owner@example.com"}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.CanSignIn(ctx, player); err != nil || !ok {
		t.Fatalf("a stranger may ask for a code: %v %v", ok, err)
	}
	for range 2 { // the second is an ordinary sign-in
		if err := d.SignIn(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	diff, err := d.PlanMembers(ctx, []string{"owner@example.com", "friend@example.com"})
	if err != nil || len(diff.Disable) != 0 || !slices.Equal(diff.Invite, []string{"friend@example.com"}) {
		t.Fatalf("diff of an open app: %+v %v", diff, err)
	}
	d.Close()

	again := open("auth.emailOTP()", file)
	diff, err = again.PlanMembers(ctx, []string{"owner@example.com"})
	if err != nil || !slices.Equal(diff.Disable, []string{player}) {
		t.Fatalf("diff once it is members-only again: %+v %v", diff, err)
	}
	if err := again.ApplyMembers(ctx, diff); err != nil {
		t.Fatal(err)
	}
	reopened := open("auth.emailOTP({ signup: 'open' })", file)
	if ok, err := reopened.CanSignIn(ctx, player); err != nil || ok {
		t.Fatalf("a disabled member stays out of an open app: %v %v", ok, err)
	}
}
