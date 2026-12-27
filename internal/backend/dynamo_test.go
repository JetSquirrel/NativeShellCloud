package backend

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// dynamoOrSkip returns the endpoint of a DynamoDB stand-in: the one of
// NSHC_DDB_ENDPOINT, or the local nshc-ddb container.
func dynamoOrSkip(t *testing.T) string {
	t.Helper()
	if os.Getenv("NSHC_SKIP_PG") != "" || os.Getenv("NSHC_SKIP_DDB") != "" {
		t.Skip("NSHC_SKIP_PG or NSHC_SKIP_DDB set")
	}
	ep, err := EnsureDynamoLocal(context.Background(), os.Getenv("NSHC_DDB_ENDPOINT"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no DynamoDB stand-in: %v", err)
	}
	return ep
}

func freshDynamo(t *testing.T, writeState string) (context.Context, *Dynamo) {
	t.Helper()
	ctx := context.Background()
	table := fmt.Sprintf("nshc-test-%d-%s", time.Now().UnixNano(), NewUUID()[:8])
	d, err := OpenDynamo(ctx, todoApp(t), DynamoConfig{Table: table, Endpoint: dynamoOrSkip(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	if err := d.Apply(ctx, writeState); err != nil {
		t.Fatal(err)
	}
	return ctx, d
}

func dynamoMembers(t *testing.T, ctx context.Context, d *Dynamo, emails ...string) []*Identity {
	t.Helper()
	if err := d.ApplyMembers(ctx, MemberDiff{Invite: emails}); err != nil {
		t.Fatal(err)
	}
	var out []*Identity
	for _, e := range emails {
		id := SimIdentity(dynamoIdentity, e)
		if err := d.SignIn(ctx, id); err != nil {
			t.Fatalf("sign in %s: %v", e, err)
		}
		out = append(out, id)
	}
	return out
}

func TestRetryAfterUpdateDynamo(t *testing.T) {
	ctx, d := freshDynamo(t, StateOpen)
	testRetry(t, ctx, d, d, dynamoMembers(t, ctx, d, "a@x.io")[0])
}

// The table has no row-level security, so what keeps one member out of
// another's records is this code alone. Every way in is tried.
func TestDynamoOwnerIsolation(t *testing.T) {
	ctx, d := freshDynamo(t, StateOpen)
	ids := dynamoMembers(t, ctx, d, "a@x.io", "b@x.io")
	a, b := ids[0], ids[1]
	ra, err := d.Create(ctx, a, "todos", map[string]any{"title": "A's"}, "a1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Create(ctx, b, "todos", map[string]any{"title": "B's"}, "a1"); err != nil {
		t.Fatalf("the same request id under another owner: %v", err)
	}
	if rs, err := d.List(ctx, b, "todos"); err != nil || len(rs) != 1 || rs[0].Fields["title"] != "B's" {
		t.Errorf("B lists %v (%v), want only B's", rs, err)
	}
	if _, err := d.Update(ctx, b, "todos", ra.ID, map[string]any{"done": true}); apiCodeOf(err) != "not_found_or_forbidden" {
		t.Errorf("B updates A's record: %v", err)
	}
	if err := d.Delete(ctx, b, "todos", ra.ID); apiCodeOf(err) != "not_found_or_forbidden" {
		t.Errorf("B deletes A's record: %v", err)
	}
	if rs, err := d.List(ctx, a, "todos"); err != nil || len(rs) != 1 || rs[0].Fields["done"] != false || rs[0].ID != ra.ID {
		t.Errorf("A's record after B's attempts: %v (%v)", rs, err)
	}
	for name, id := range map[string]*Identity{
		"anonymous":        nil,
		"another provider": SimIdentity("cf", "a@x.io"),
	} {
		if _, err := d.List(ctx, id, "todos"); apiCodeOf(err) != "unauthenticated" {
			t.Errorf("%s lists: %v, want unauthenticated", name, err)
		}
		if _, err := d.Create(ctx, id, "todos", map[string]any{"title": "x"}, "z"); apiCodeOf(err) != "unauthenticated" {
			t.Errorf("%s creates: %v, want unauthenticated", name, err)
		}
	}
	stranger := SimIdentity(dynamoIdentity, "nobody@x.io")
	if err := d.SignIn(ctx, stranger); apiCodeOf(err) != "link_required" {
		t.Errorf("a stranger signs in: %v, want link_required", err)
	}
	if _, err := d.List(ctx, stranger, "todos"); apiCodeOf(err) != "not_member" {
		t.Errorf("a stranger lists: %v, want not_member", err)
	}
	// Removal takes effect at once, for reads and for writes.
	if err := d.ApplyMembers(ctx, MemberDiff{Disable: []string{"b@x.io"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.List(ctx, b, "todos"); apiCodeOf(err) != "not_member" {
		t.Errorf("a removed member lists: %v, want not_member", err)
	}
	if err := d.SignIn(ctx, b); apiCodeOf(err) != "not_member" {
		t.Errorf("a removed member signs in: %v, want not_member", err)
	}
	// Back in the file, the member is active again with the same records.
	if err := d.ApplyMembers(ctx, MemberDiff{Reactivate: []string{"b@x.io"}}); err != nil {
		t.Fatal(err)
	}
	if rs, err := d.List(ctx, b, "todos"); err != nil || len(rs) != 1 {
		t.Errorf("a member who came back lists %v (%v)", rs, err)
	}
}

// A mailbox opens an invited account once, and never one that has an identity.
func TestDynamoFirstBind(t *testing.T) {
	ctx, d := freshDynamo(t, StateOpen)
	a := dynamoMembers(t, ctx, d, "a@x.io")[0]
	if err := d.SignIn(ctx, a); err != nil {
		t.Errorf("second sign-in: %v", err)
	}
	other := &Identity{Provider: dynamoIdentity, Subject: "other:a@x.io", Email: "a@x.io", EmailVerified: true}
	if err := d.SignIn(ctx, other); apiCodeOf(err) != "link_required" {
		t.Errorf("a second identity for a bound member: %v, want link_required", err)
	}
	if err := d.ApplyMembers(ctx, MemberDiff{Invite: []string{"c@x.io"}}); err != nil {
		t.Fatal(err)
	}
	unverified := &Identity{Provider: dynamoIdentity, Subject: "otp:c@x.io", Email: "c@x.io"}
	if err := d.SignIn(ctx, unverified); apiCodeOf(err) != "forbidden" {
		t.Errorf("an unverified address: %v, want forbidden", err)
	}
	// An invite is not taken while writes are closed.
	if err := d.SetState(ctx, StateFrozen, ""); err != nil {
		t.Fatal(err)
	}
	if err := d.SignIn(ctx, SimIdentity(dynamoIdentity, "c@x.io")); apiCodeOf(err) != "frozen" {
		t.Errorf("first sign-in while frozen: %v, want frozen", err)
	}
	if err := d.SignIn(ctx, a); err != nil {
		t.Errorf("a bound member signs in while frozen: %v", err)
	}
}

func TestDynamoWriteGate(t *testing.T) {
	ctx, d := freshDynamo(t, StateOpen)
	a := dynamoMembers(t, ctx, d, "a@x.io")[0]
	r, err := d.Create(ctx, a, "todos", map[string]any{"title": "before"}, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.ProveGate(ctx); err == nil {
		t.Error("ProveGate passed while the gate is open")
	}
	if _, err := d.get(ctx, "gate", "probe"); err != nil {
		t.Fatal(err)
	} else if it, _ := d.get(ctx, "gate", "probe"); it != nil {
		t.Error("ProveGate left its item behind")
	}
	writes := func(want string) {
		t.Helper()
		if _, err := d.Create(ctx, a, "todos", map[string]any{"title": "x"}, "r-"+want); apiCodeOf(err) != want {
			t.Errorf("create: %v, want %s", err, want)
		}
		if _, err := d.Update(ctx, a, "todos", r.ID, map[string]any{"done": true}); apiCodeOf(err) != want {
			t.Errorf("update: %v, want %s", err, want)
		}
		if err := d.Delete(ctx, a, "todos", r.ID); apiCodeOf(err) != want {
			t.Errorf("delete: %v, want %s", err, want)
		}
		if rs, err := d.List(ctx, a, "todos"); err != nil || len(rs) != 1 || rs[0].Fields["done"] != false {
			t.Errorf("reads while %s: %v (%v)", want, rs, err)
		}
	}
	for _, state := range []string{StateFrozen, StateImport, StateProbe} {
		if err := d.SetState(ctx, state, ""); err != nil {
			t.Fatal(err)
		}
		if err := d.ProveGate(ctx); err != nil {
			t.Errorf("ProveGate in %s: %v", state, err)
		}
		writes("frozen")
	}
	// In probe, the probe users write and nobody else.
	p := SimIdentity(dynamoIdentity, "probe-1@nshc.invalid")
	if err := d.AddProbe(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Create(ctx, p, "todos", map[string]any{"title": "probe"}, "p1"); err != nil {
		t.Errorf("probe user writes in probe: %v", err)
	}
	if n, err := d.RemoveProbes(ctx); err != nil || n != 1 {
		t.Errorf("RemoveProbes = %d, %v; want 1", n, err)
	}
	if _, err := d.List(ctx, p, "todos"); apiCodeOf(err) != "not_member" {
		t.Errorf("a removed probe lists: %v", err)
	}
	if err := d.SetState(ctx, StateMoved, "https://new.example.com"); err != nil {
		t.Fatal(err)
	}
	writes("moved")
	_, err = d.Create(ctx, a, "todos", map[string]any{"title": "x"}, "r-loc")
	if ae, ok := err.(*APIError); !ok || ae.Location != "https://new.example.com" {
		t.Errorf("moved answers %v, want the new location", err)
	}
	// The transaction itself refuses, not only the read before it.
	codes, err := d.transact(ctx, d.gateCheck(false))
	if err == nil || !refused(codes, 0) {
		t.Errorf("gate check in a transaction while moved: %v %v", codes, err)
	}
}

func TestDynamoOrderDeleteAndDefaults(t *testing.T) {
	ctx, d := freshDynamo(t, StateOpen)
	a := dynamoMembers(t, ctx, d, "a@x.io")[0]
	var ids []string
	for i := range 5 {
		r, err := d.Create(ctx, a, "todos", map[string]any{"title": fmt.Sprint("t", i)}, fmt.Sprint("r", i))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	rs, err := d.List(ctx, a, "todos")
	if err != nil || len(rs) != 5 {
		t.Fatalf("list: %v (%v)", rs, err)
	}
	for i := 1; i < len(rs); i++ {
		p, q := rs[i-1], rs[i]
		if p.CreatedAt > q.CreatedAt || (p.CreatedAt == q.CreatedAt && p.ID >= q.ID) {
			t.Errorf("not in (created_at, id) order: %d/%s before %d/%s", p.CreatedAt, p.ID, q.CreatedAt, q.ID)
		}
	}
	// A deleted record leaves no tombstone: its request id makes a new one.
	if err := d.Delete(ctx, a, "todos", ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete(ctx, a, "todos", ids[0]); apiCodeOf(err) != "not_found_or_forbidden" {
		t.Errorf("second delete: %v", err)
	}
	again, err := d.Create(ctx, a, "todos", map[string]any{"title": "other content"}, "r0")
	if err != nil || again.ID == ids[0] {
		t.Errorf("request id of a deleted record: %+v (%v), want a new record", again, err)
	}
	for _, bad := range []string{"", "nope", ids[1] + "x"} {
		if _, err := d.Update(ctx, a, "todos", bad, map[string]any{"done": true}); apiCodeOf(err) != "not_found_or_forbidden" {
			t.Errorf("update of id %q: %v", bad, err)
		}
	}
	if _, err := d.Create(ctx, a, "todos", map[string]any{"title": "   "}, "blank"); apiCodeOf(err) != "invalid" {
		t.Errorf("blank title: %v, want invalid", err)
	}
	if _, err := d.Update(ctx, a, "todos", ids[1], map[string]any{"owner_id": "x"}); apiCodeOf(err) != "invalid" {
		t.Errorf("a system field in a patch: %v, want invalid", err)
	}
	// A record written before a field existed reads as that field's default.
	c := d.app.Collection("todos")
	it, err := d.get(ctx, recPK("todos", rs[1].OwnerID), ids[1])
	if err != nil || it == nil {
		t.Fatal(err)
	}
	delete(it, "f_done")
	if got := d.itemRec(c, it).Fields["done"]; got != false {
		t.Errorf("a record without the field reads done=%v, want the default false", got)
	}
}

func TestDynamoExportImport(t *testing.T) {
	ctx, src := freshDynamo(t, StateOpen)
	ids := dynamoMembers(t, ctx, src, "a@x.io", "b@x.io")
	if err := src.ApplyMembers(ctx, MemberDiff{Invite: []string{"later@x.io"}}); err != nil {
		t.Fatal(err)
	}
	for i := range 30 { // more than one batch of 25
		if _, err := src.Create(ctx, ids[i%2], "todos", map[string]any{"title": fmt.Sprint("标题 😀 ", i), "done": i%3 == 0}, fmt.Sprint("r", i)); err != nil {
			t.Fatal(err)
		}
	}
	want, err := src.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want.Count() != 30 || len(want.Users) != 3 || len(want.Identities) != 2 || want.ModelDigest != todoApp(t).Digest() {
		t.Fatalf("export: %d records, %d users, %d identities", want.Count(), len(want.Users), len(want.Identities))
	}
	_, dst := freshDynamo(t, StateImport)
	if err := dst.Import(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := dst.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Error("the import does not export as the source did")
	}
	if err := dst.Import(ctx, want); err == nil {
		t.Error("a second import into the same target was accepted")
	}
	// The request ids came along: a retry on the new target finds its record.
	if err := dst.SetState(ctx, StateOpen, ""); err != nil {
		t.Fatal(err)
	}
	again, err := dst.Create(ctx, ids[1], "todos", map[string]any{"title": "标题 😀 1", "done": false}, "r1")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range want.Data["todos"] {
		found = found || r.ID == again.ID
	}
	if !found {
		t.Error("a retried request made a second record after the import")
	}
	if d, err := dst.PlanMembers(ctx, []string{"a@x.io", "b@x.io", "later@x.io"}); err != nil || !d.Empty() {
		t.Errorf("members after import: %+v (%v)", d, err)
	}
}

func TestDynamoSignInState(t *testing.T) {
	ctx, d := freshDynamo(t, StateOpen)
	if err := d.ApplyMembers(ctx, MemberDiff{Invite: []string{"a@x.io"}}); err != nil {
		t.Fatal(err)
	}
	for email, want := range map[string]bool{"a@x.io": true, "nobody@x.io": false} {
		if ok, err := d.CanSignIn(ctx, email); err != nil || ok != want {
			t.Errorf("CanSignIn(%s) = %v, %v", email, ok, err)
		}
	}
	const minute, ttl = int64(60_000), int64(600_000)
	now := int64(1_800_000_000_000)
	issue := func(at int64, code string) bool {
		t.Helper()
		ok, err := d.IssueCode(ctx, "a@x.io", code, at, ttl, minute, 5)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !issue(now, "h1") {
		t.Fatal("first code was not issued")
	}
	if issue(now+minute-1, "h2") {
		t.Error("a second code within the minute")
	}
	// Five wrong guesses use the code up, the right one included.
	for i := range 5 {
		if ok, err := d.UseCode(ctx, "a@x.io", "wrong", now+1, 5); err != nil || ok {
			t.Errorf("wrong guess %d: %v, %v", i, ok, err)
		}
	}
	if ok, _ := d.UseCode(ctx, "a@x.io", "h1", now+2, 5); ok {
		t.Error("the code worked after five wrong guesses")
	}
	for i := int64(1); i <= 4; i++ {
		if !issue(now+i*minute, fmt.Sprint("h", i+1)) {
			t.Errorf("code %d of the hour was not issued", i+1)
		}
	}
	if issue(now+5*minute, "h6") {
		t.Error("a sixth code within the hour")
	}
	at := now + 4*minute
	if ok, _ := d.UseCode(ctx, "a@x.io", "h5", at+ttl, 5); ok {
		t.Error("an expired code worked")
	}
	if ok, err := d.UseCode(ctx, "a@x.io", "h5", at+1, 5); err != nil || !ok {
		t.Errorf("the right code: %v, %v", ok, err)
	}
	if ok, _ := d.UseCode(ctx, "a@x.io", "h5", at+2, 5); ok {
		t.Error("the code worked twice")
	}
	if !issue(now+61*minute, "h7") {
		t.Error("no code in the next hour")
	}

	if err := d.CreateSession(ctx, "tok", "a@x.io", now, ttl); err != nil {
		t.Fatal(err)
	}
	if email, ok, err := d.SessionEmail(ctx, "tok", now+1); err != nil || !ok || email != "a@x.io" {
		t.Errorf("session: %q %v %v", email, ok, err)
	}
	if _, ok, _ := d.SessionEmail(ctx, "tok", now+ttl); ok {
		t.Error("an expired session was accepted")
	}
	if ss, err := d.Sessions(ctx, now+1); err != nil || len(ss) != 1 || ss[0].TokenHash != "tok" || ss[0].ExpiresAt != now+ttl {
		t.Errorf("Sessions: %+v (%v)", ss, err)
	}
	// A copied session that is already there is left alone.
	if err := d.AddSessions(ctx, []Session{{TokenHash: "tok", Email: "other@x.io", ExpiresAt: now + 1, CreatedAt: now}, {TokenHash: "tok2", Email: "a@x.io", ExpiresAt: now + ttl, CreatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if email, _, _ := d.SessionEmail(ctx, "tok", now+1); email != "a@x.io" {
		t.Errorf("AddSessions replaced a session: %q", email)
	}
	if _, ok, _ := d.SessionEmail(ctx, "tok2", now+1); !ok {
		t.Error("AddSessions did not add the new session")
	}
	if err := d.DeleteSession(ctx, "tok"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := d.SessionEmail(ctx, "tok", now+1); ok {
		t.Error("a deleted session was accepted")
	}
}

func TestDynamoApplyKeepsStateAndEvolveRecordsModel(t *testing.T) {
	ctx, d := freshDynamo(t, StateImport)
	if err := d.Apply(ctx, StateOpen); err != nil {
		t.Fatal(err)
	}
	if s, _, err := d.State(ctx); err != nil || s != StateImport {
		t.Errorf("a second Apply changed the write state to %q (%v)", s, err)
	}
	if err := d.Evolve(ctx, d.app); err != nil {
		t.Fatal(err)
	}
	snap, err := d.Export(ctx)
	if err != nil || snap.ModelDigest != d.app.Digest() {
		t.Errorf("model digest after Evolve: %v", err)
	}
	if err := d.Drop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.Drop(ctx); err != nil {
		t.Errorf("dropping a table that is gone: %v", err)
	}
}

// A table written before members had email items gets them with the next
// deploy, so the members it has can still sign in.
func TestDynamoIndexesOldMembers(t *testing.T) {
	ctx, d := freshDynamo(t, StateOpen)
	old := []AppUser{
		{ID: NewUUID(), Email: "invited@x.io", Status: "invited", CreatedAt: 1},
		{ID: NewUUID(), Email: "active@x.io", Status: "active", CreatedAt: 1},
		{ID: NewUUID(), Email: "disabled@x.io", Status: "disabled", CreatedAt: 1},
		{ID: NewUUID(), Email: "probe@x.io", Status: "active", Probe: true, CreatedAt: 1},
	}
	var reqs []types.WriteRequest
	for _, u := range old {
		reqs = append(reqs, put(userItem(u)))
	}
	if err := d.batch(ctx, reqs); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second deploy finds them there
		if err := d.Apply(ctx, StateOpen); err != nil {
			t.Fatal(err)
		}
	}
	for email, want := range map[string]bool{"invited@x.io": true, "active@x.io": true, "disabled@x.io": false, "probe@x.io": false, "stranger@x.io": false} {
		if ok, err := d.CanSignIn(ctx, email); err != nil || ok != want {
			t.Errorf("%s may sign in: %v %v, want %v", email, ok, err, want)
		}
	}
	if err := d.SignIn(ctx, SimIdentity(dynamoIdentity, "invited@x.io")); err != nil {
		t.Errorf("first sign-in of an old invitation: %v", err)
	}
	if err := d.ApplyMembers(ctx, MemberDiff{Reactivate: []string{"disabled@x.io"}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.CanSignIn(ctx, "disabled@x.io"); err != nil || !ok {
		t.Errorf("a member let in again: %v %v", ok, err)
	}
	its, err := d.query(ctx, pkEmail, "", 0)
	if err != nil || len(its) != 3 {
		t.Errorf("%d email items, want 3 (%v)", len(its), err)
	}
}
