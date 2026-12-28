package entry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"strings"
	"testing"
	"time"

	"nshc/internal/backend"
	"nshc/internal/model"
)

const todoTS = `import { app, auth, collection, field } from 'nsh-cloud'
export default app({
  auth: auth.emailOTP(),
  todos: collection({
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false)
  }).owner()
})
`

type res struct {
	status int
	body   map[string]any
}

// TestEntrySignIn checks the AWS entry against the same sign-in rules the
// generated Worker is tested for (internal/gen/testdata/worker_smoke.mjs).
func TestEntrySignIn(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	ctx := context.Background()
	url, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	app, err := model.Parse("cloud.ts", todoTS)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("nshc_entry_%d", time.Now().UnixNano())
	p, err := backend.OpenPGLocal(ctx, app, url, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		_ = backend.DropPGDatabase(context.Background(), url, name)
		_ = backend.DropPGRole(context.Background(), url, backend.EntryRoleName(name))
	})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.Apply(ctx, backend.StateOpen))
	must(p.ApplyMembers(ctx, backend.MemberDiff{Invite: []string{"d@x.io", "e@x.io"}}))
	must(p.ApplyMembers(ctx, backend.MemberDiff{Disable: []string{"e@x.io"}}))

	// The handler runs as the entry function does when deployed: with the
	// restricted entry role of this target, not the admin connection used above.
	role, err := p.SetEntryRole(ctx, "entry-test-pw")
	must(err)
	if role != name+"_entry" {
		t.Fatalf("entry role %q is not this target's own", role)
	}
	u, err := neturl.Parse(p.DSN)
	must(err)
	u.User = neturl.UserPassword(role, "entry-test-pw")
	ep, err := backend.OpenPG(ctx, app, u.String())
	must(err)
	t.Cleanup(func() { ep.Close() })
	var super, bypass bool
	must(ep.Pool().QueryRow(ctx, `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&super, &bypass))
	if super || bypass {
		t.Fatal("entry role must not be superuser or bypass RLS")
	}
	if _, err := ep.Pool().Exec(ctx, `SELECT * FROM public.todos`); err == nil {
		t.Fatal("entry role read a collection without becoming a request role")
	}
	if _, err := ep.Pool().Exec(ctx, `UPDATE app_private.app_users SET status = 'active'`); err == nil {
		t.Fatal("entry role changed membership")
	}

	now := time.Now().UnixMilli()
	from := "192.0.2.1:1234" // who asks
	var sent []string        // "to code"
	h, err := New(ep, Options{
		Now:  func() int64 { return now },
		Mail: func(_ context.Context, to, code string) error { sent = append(sent, to+" "+code); return nil },
	})
	must(err)
	call := func(method, path string, body any, token string) res {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			must(json.NewEncoder(&buf).Encode(body))
		}
		r := httptest.NewRequest(method, path, &buf)
		r.RemoteAddr = from
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		out := res{status: w.Code, body: map[string]any{}}
		_ = json.Unmarshal(w.Body.Bytes(), &out.body)
		return out
	}
	want := func(name string, ok bool, got any) {
		t.Helper()
		if !ok {
			t.Fatalf("%s: got %+v", name, got)
		}
	}
	J := func(kv ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}

	noMail, _ := New(ep, Options{})
	w := httptest.NewRecorder()
	noMail.ServeHTTP(w, httptest.NewRequest("POST", "/api/auth/start", bytes.NewBufferString(`{"email":"d@x.io"}`)))
	want("no mailer: 503 for everyone", w.Code == 503, w.Code)

	r := call("POST", "/api/auth/start", J("email", "nobody@x.io"), "")
	want("stranger gets the same answer and costs no mail", r.status == 200 && r.body["ok"] == true && len(sent) == 0, r)
	r = call("POST", "/api/auth/start", J("email", "e@x.io"), "")
	want("disabled member gets no mail", r.status == 200 && len(sent) == 0, r)
	r = call("POST", "/api/auth/start", J("email", " D@X.io "), "")
	want("member is mailed a code", r.status == 200 && len(sent) == 1 && sent[0][:7] == "d@x.io ", sent)
	code := sent[0][7:]
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	call("POST", "/api/auth/start", J("email", "d@x.io"), "")
	want("second code within a minute is not sent", len(sent) == 1, sent)
	r = call("POST", "/api/auth/verify", J("email", "d@x.io", "code", wrong), "")
	want("wrong code 401", r.status == 401 && r.body["error"] == "invalid_code", r)
	r = call("POST", "/api/auth/verify", J("email", "nobody@x.io", "code", code), "")
	want("code is bound to its email", r.status == 401, r)
	r = call("POST", "/api/auth/verify", J("email", "d@x.io", "code", code), "")
	tok, _ := r.body["token"].(string)
	want("right code returns a token", r.status == 200 && len(tok) == 43 && r.body["email"] == "d@x.io", r)
	r = call("POST", "/api/auth/verify", J("email", "d@x.io", "code", code), "")
	want("a code signs in once", r.status == 401, r)
	r = call("GET", "/api/auth/me", nil, tok)
	want("me", r.status == 200 && r.body["email"] == "d@x.io", r)
	r = call("GET", "/api/todos", nil, "")
	want("no token 401", r.status == 401, r)
	r = call("POST", "/api/todos", map[string]any{"request_id": "d1", "fields": J("title", " D 的待办 ")}, tok)
	want("token creates, title trimmed", r.status == 201 && r.body["title"] == "D 的待办", r)
	_, leaked := r.body["owner_id"]
	_, leaked2 := r.body["request_hash"]
	want("owner_id and request_hash are not exposed", !leaked && !leaked2, r)
	r = call("GET", "/api/todos", nil, tok)
	want("token lists its rows", r.status == 200 && len(r.body["items"].([]any)) == 1, r)
	for i := 2; i <= 101; i++ {
		if i == 101 {
			time.Sleep(5 * time.Millisecond) // records of one millisecond are ordered by id
		}
		_, err := p.API().Create(ctx, backend.OTPIdentity("aws", "d@x.io"), "todos", map[string]any{"title": fmt.Sprint("todo ", i)}, fmt.Sprint("d", i))
		must(err)
	}
	r = call("GET", "/api/todos", nil, tok)
	items := r.body["items"].([]any)
	next, _ := r.body["next"].(string)
	last := items[len(items)-1].(map[string]any)
	want("101 records: the first page has 100 and says there is more", len(items) == 100 && next == fmt.Sprintf("%.0f_%s", last["created_at"], last["id"]), next)
	r = call("GET", "/api/todos?after="+next, nil, tok)
	items = r.body["items"].([]any)
	want("next leads to the newest, and ends", len(items) == 1 && items[0].(map[string]any)["title"] == "todo 101" && r.body["next"] == nil, r)
	r = call("GET", "/api/todos?limit=101", nil, tok)
	want("a page that is just full is the last", len(r.body["items"].([]any)) == 101 && r.body["next"] == nil, r.body["next"])
	want("limit=-1 is 400", call("GET", "/api/todos?limit=-1", nil, tok).status == 400, nil)
	want("bad cursor is 400", call("GET", "/api/todos?after=junk", nil, tok).status == 400, nil)

	now += 61_000
	call("POST", "/api/auth/start", J("email", "d@x.io"), "")
	want("a new code after a minute", len(sent) == 2, sent)
	code = sent[1][7:]
	wrong = "000000"
	if code == wrong {
		wrong = "111111"
	}
	for i := 0; i < 5; i++ {
		call("POST", "/api/auth/verify", J("email", "d@x.io", "code", wrong), "")
	}
	r = call("POST", "/api/auth/verify", J("email", "d@x.io", "code", code), "")
	want("locked after 5 wrong guesses", r.status == 401, r)

	now += 61_000
	call("POST", "/api/auth/start", J("email", "d@x.io"), "")
	code = sent[2][7:]
	now += codeTTL + 1
	r = call("POST", "/api/auth/verify", J("email", "d@x.io", "code", code), "")
	want("expired code 401", r.status == 401, r)

	// Someone who knows the address cannot keep its owner out: not by guessing ...
	now += hour
	mine, theirs := "owner-0123456789abcdef", "other-0123456789abcdef"
	sent = nil
	call("POST", "/api/auth/start", J("email", "d@x.io", "flow", mine), "")
	from = "203.0.113.9:80"
	call("POST", "/api/auth/start", J("email", "d@x.io", "flow", theirs), "")
	want("each flow has its code", len(sent) == 2, sent)
	code = sent[0][7:]
	for range 6 {
		call("POST", "/api/auth/verify", J("email", "d@x.io", "code", "x", "flow", theirs), "")
		call("POST", "/api/auth/verify", J("email", "d@x.io", "code", "x"), "")
	}
	from = "192.0.2.1:1234"
	r = call("POST", "/api/auth/verify", J("email", "d@x.io", "code", code, "flow", mine), "")
	want("wrong guesses in other flows do not lock the code", r.status == 200, r)
	// ... and not by asking for codes.
	now += hour
	sent, from = nil, "203.0.113.9:80"
	for i := range 6 {
		r = call("POST", "/api/auth/start", J("email", "d@x.io", "flow", fmt.Sprint(theirs, i)), "")
	}
	want("5 codes an hour from one network, and the 6th says so", r.status == 429 && r.body["error"] == "rate_limited" && len(sent) == 5, r)
	for range 6 {
		r = call("POST", "/api/auth/start", J("email", "nobody@x.io"), "")
	}
	want("a stranger's address is refused after as many", r.status == 429 && len(sent) == 5, r)
	from = "192.0.2.1:1234"
	r = call("POST", "/api/auth/start", J("email", "d@x.io", "flow", mine), "")
	want("the owner still gets one", r.status == 200 && len(sent) == 6, r)
	r = call("POST", "/api/auth/start", J("email", "d@x.io", "flow", "short"), "")
	want("not a flow", r.status == 400, r)
	from = "127.0.0.1:1234" // a network that cannot be told: only the mailbox counts
	for i := range 20 {
		r = call("POST", "/api/auth/start", J("email", "d@x.io", "flow", fmt.Sprint("flow-0123456789abc-", i)), "")
	}
	want("at most 20 codes an hour for a mailbox", r.status == 429 && len(sent) == 20, len(sent))
	from = "192.0.2.1:1234"

	must(p.ApplyMembers(ctx, backend.MemberDiff{Disable: []string{"d@x.io"}}))
	r = call("GET", "/api/todos", nil, tok)
	want("disabled member 403 with a live token", r.status == 403 && r.body["error"] == "not_member", r)
	must(p.ApplyMembers(ctx, backend.MemberDiff{Reactivate: []string{"d@x.io"}}))
	want("signout", call("POST", "/api/auth/signout", nil, tok).status == 200, nil)
	want("token dead after signout", call("GET", "/api/todos", nil, tok).status == 401, nil)

	r = call("GET", "/api/health", nil, "")
	want("health reports the write state without a token", r.status == 200 && r.body["ok"] == true && r.body["write_state"] == "open" && len(r.body) == 3, r)
	health := func(h http.Handler) string {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/health", nil))
		return strings.TrimSpace(w.Body.String())
	}
	want("mail went out", strings.Contains(health(h), `"mail":{"state":"ok"}`), health(h))
	want("no mailer", strings.Contains(health(noMail), `"mail":{"state":"not_configured"}`), health(noMail))

	// A code request takes the same time for members and strangers, and a
	// mail that fails answers like any other request.
	now += 3_600_001
	mailed := 0
	h2, err := New(ep, Options{
		Now: func() int64 { return now },
		// The mail takes 200 ms of a 300 ms floor. An answer that added the two
		// would differ by 200 ms; a loaded machine moves one by tens of ms, so
		// the 120 ms allowed below tells the two apart.
		StartFloor: 300 * time.Millisecond,
		Mail: func(context.Context, string, string) error {
			mailed++
			time.Sleep(200 * time.Millisecond)
			return errors.New("mail down")
		},
	})
	must(err)
	timed := func(email string) (int, string, time.Duration) {
		var buf bytes.Buffer
		must(json.NewEncoder(&buf).Encode(J("email", email)))
		w, began := httptest.NewRecorder(), time.Now()
		h2.ServeHTTP(w, httptest.NewRequest("POST", "/api/auth/start", &buf))
		return w.Code, strings.TrimSpace(w.Body.String()), time.Since(began)
	}
	sc, sb, sd := timed("nobody@x.io")
	mc, mb, md := timed("d@x.io")
	diff := sd - md
	if diff < 0 {
		diff = -diff
	}
	want("member was mailed", mailed == 1, mailed)
	want("same answer for stranger and member with a failed mail", sc == 200 && mc == 200 && sb == mb, []any{sc, sb, mc, mb})
	want("health says mail fails, and since when", strings.Contains(health(h2), fmt.Sprintf(`"mail":{"since":%d,"state":"failing"}`, now)), health(h2))
	call("POST", "/api/auth/start", J("email", "d@x.io", "flow", mine), "")
	want("a mail that goes out ends it", strings.Contains(health(h2), `"mail":{"state":"ok"}`), health(h2))
	m, err := p.Mail(ctx)
	must(err)
	want("both times are kept for nshc status", m == backend.MailState{OK: now, Failed: now}, m)
	// Pages of other origins: the ones cloud.ts lists, and nobody else.
	h3, err := New(ep, Options{Now: func() int64 { return now }, Origins: []string{"https://app.example.com"}})
	must(err)
	cross := func(h http.Handler, method, path, origin string, preflight bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if preflight {
			r.Header.Set("Access-Control-Request-Method", "POST")
			r.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const allow = "Access-Control-Allow-Origin"
	cw := cross(h3, "OPTIONS", "/api/todos", "https://app.example.com", true)
	want("preflight from a listed origin", cw.Code == 204 && cw.Header().Get(allow) == "https://app.example.com" &&
		strings.Contains(cw.Header().Get("Access-Control-Allow-Headers"), "authorization") && strings.Contains(cw.Header().Get("Access-Control-Allow-Methods"), "PATCH") &&
		cw.Header().Get("Access-Control-Allow-Credentials") == "" && cw.Header().Get("Vary") == "Origin", []any{cw.Code, cw.Header()})
	cw = cross(h3, "GET", "/api/todos", "https://app.example.com", false)
	want("a listed origin may read the answer, and still needs a token", cw.Code == 401 && cw.Header().Get(allow) == "https://app.example.com", []any{cw.Code, cw.Header()})
	for _, o := range []string{"https://evil.example", "https://app.example.com.evil.example", "http://app.example.com", "http://localhost:5173", "null"} {
		cw = cross(h3, "OPTIONS", "/api/todos", o, true)
		g := cross(h3, "GET", "/api/health", o, false)
		want("no header for "+o, cw.Code != 204 && cw.Header().Get(allow) == "" && g.Code == 200 && g.Header().Get(allow) == "" && g.Header().Get("Vary") == "Origin", []any{cw.Code, cw.Header(), g.Header()})
	}
	cw = cross(h3, "GET", "/api/health", "", false)
	want("a request without an origin is answered as before", cw.Code == 200 && cw.Header().Get(allow) == "", cw.Header())
	cw = cross(h2, "OPTIONS", "/api/todos", "https://app.example.com", true)
	want("an app that lists no origins sends no such header", cw.Code != 204 && cw.Header().Get(allow) == "" && cw.Header().Get("Vary") == "", []any{cw.Code, cw.Header()})
	h4, err := New(ep, Options{Now: func() int64 { return now }, DevOrigins: true})
	must(err)
	cw = cross(h4, "OPTIONS", "/api/todos", "http://localhost:5173", true)
	want("a local run takes pages of this machine", cw.Code == 204 && cw.Header().Get(allow) == "http://localhost:5173", []any{cw.Code, cw.Header()})
	cw = cross(h4, "OPTIONS", "/api/todos", "http://localhost.evil.example", true)
	want("and only of this machine", cw.Code != 204 && cw.Header().Get(allow) == "", []any{cw.Code, cw.Header()})
	want("both wait for the floor", sd >= 295*time.Millisecond && md >= 295*time.Millisecond && diff < 120*time.Millisecond, []any{sd, md})
}
