package migrate

import (
	"testing"

	"nshc/internal/backend"
)

// Whoever is signed in stays signed in across a migration: the unexpired
// sessions of the source are on the target when it opens, in both
// directions, and an expired one is left behind.
func TestSessionsMoveWithTheData(t *testing.T) {
	ctx, dir := setup(t)
	now := backend.NowMS()
	live := backend.Session{TokenHash: "aa11", Email: "a@x.io", ExpiresAt: now + 3600_000, CreatedAt: now - 1000}
	dead := backend.Session{TokenHash: "bb22", Email: "a@x.io", ExpiresAt: now - 1, CreatedAt: now - 5000}

	open := func(target string) backend.Backend {
		t.Helper()
		e := newEnv(t, dir)
		b, err := e.Open(ctx, e.S.Target(target))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { b.Close() })
		return b
	}
	sessions := func(target string) []backend.Session {
		t.Helper()
		ss, err := open(target).Sessions(ctx, backend.NowMS())
		if err != nil {
			t.Fatal(err)
		}
		return ss
	}
	if err := open("cf-01").AddSessions(ctx, []backend.Session{live, dead}); err != nil {
		t.Fatal(err)
	}

	if err := newEnv(t, dir).Migrate(ctx, Options{To: "aws", KeepSessions: true}); err != nil {
		t.Fatalf("migrate to aws: %v", err)
	}
	if got := sessions("aws-01"); len(got) != 1 || got[0] != live {
		t.Fatalf("sessions on aws-01 = %+v, want only %+v", got, live)
	}
	// The entry on the new end accepts the token the old end issued.
	auth := open("aws-01").(backend.AuthStore)
	if email, ok, err := auth.SessionEmail(ctx, live.TokenHash, backend.NowMS()); err != nil || !ok || email != "a@x.io" {
		t.Fatalf("session on aws-01: %q %v %v", email, ok, err)
	}
	if _, ok, _ := auth.SessionEmail(ctx, dead.TokenHash, backend.NowMS()); ok {
		t.Fatal("an expired session came along")
	}

	// A sign-in on the new end goes back with the data too.
	if err := auth.CreateSession(ctx, "cc33", "a@x.io", backend.NowMS(), 3600_000); err != nil {
		t.Fatal(err)
	}
	if err := newEnv(t, dir).Migrate(ctx, Options{To: "cf", KeepSessions: true}); err != nil {
		t.Fatalf("migrate back to cf: %v", err)
	}
	got := sessions("cf-02")
	if len(got) != 2 || got[0] != live || got[1].TokenHash != "cc33" {
		t.Fatalf("sessions on cf-02 = %+v", got)
	}

	// Without the option nothing is copied (RFC §05).
	if err := newEnv(t, dir).Migrate(ctx, Options{To: "aws"}); err != nil {
		t.Fatalf("migrate without the option: %v", err)
	}
	if got := sessions("aws-02"); len(got) != 0 {
		t.Fatalf("sessions copied without --keep-sessions: %+v", got)
	}
}
