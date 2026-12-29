// Package conformance checks a running entry against the entry protocol
// (docs/protocol.md) over HTTP alone. It knows nothing about what is behind
// the origin, so the same checks hold for the generated Worker, the entry
// function, and any third implementation.
//
// What it does to the entry depends on what it is given:
//
//   - nothing: anonymous requests only. Nothing is stored.
//   - a sign-in (email and code, or a token): reads as that member.
//   - Write: creates one record as that member, changes it and deletes it.
package conformance

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"nshc/internal/model"
)

// Options say which entry to check and how far to go.
type Options struct {
	Origin string // e.g. https://todo.example.com
	// Email of a member to sign in as. Code is then asked for the code that
	// member received, after the entry was asked to send one.
	Email string
	Code  func() (string, error)
	// Token of a member already signed in; used instead of Email. The token
	// is left signed in.
	Token string
	// Collection is the collection the data checks use; nil leaves them out.
	Collection *model.Collection
	// Storage is a storage of the app; nil leaves its checks out. With Write
	// a small file is uploaded, read and deleted.
	Storage *model.Collection
	// Site says the app has a static site, which the entry must serve.
	Site bool
	// Write allows the checks that create, change and delete a record.
	Write bool
	// StartFloor is the least time a code request must take; zero means the
	// protocol's 1500 ms.
	StartFloor time.Duration
	Client     *http.Client
}

// Result is one check.
type Result struct {
	Name    string
	OK      bool
	Skipped string // why the check did not run; OK is false
	Got     string // what the entry answered, when the check failed
}

// Failed counts the checks that ran and did not pass.
func Failed(rs []Result) int {
	n := 0
	for _, r := range rs {
		if !r.OK && r.Skipped == "" {
			n++
		}
	}
	return n
}

type answer struct {
	status int
	ctype  string
	body   map[string]any
	raw    string
	err    error
}

func (a answer) String() string {
	if a.err != nil {
		return a.err.Error()
	}
	raw := a.raw
	if len(raw) > 200 {
		raw = raw[:200] + "…"
	}
	return fmt.Sprintf("HTTP %d %s", a.status, strings.TrimSpace(raw))
}

func (a answer) is(status int, code string) bool {
	return a.err == nil && a.status == status && a.body["error"] == code
}

type run struct {
	ctx    context.Context
	o      Options
	client *http.Client
	out    []Result
}

func (r *run) call(method, path string, body any, token string) answer {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(r.ctx, method, strings.TrimRight(r.o.Origin, "/")+path, rd)
	if err != nil {
		return answer{err: err}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := r.client.Do(req)
	if err != nil {
		return answer{err: err}
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	a := answer{status: res.StatusCode, ctype: res.Header.Get("Content-Type"), raw: string(raw), body: map[string]any{}}
	_ = json.Unmarshal(raw, &a.body)
	return a
}

func (r *run) check(name string, ok bool, got any) bool {
	res := Result{Name: name, OK: ok}
	if !ok {
		res.Got = fmt.Sprint(got)
	}
	r.out = append(r.out, res)
	return ok
}

func (r *run) skip(why string, names ...string) {
	for _, n := range names {
		r.out = append(r.out, Result{Name: n, Skipped: why})
	}
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var (
	uuidRe  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	states  = map[string]bool{"open": true, "frozen": true, "import": true, "probe": true, "moved": true}
)

// sample returns fields the collection accepts, a second set that differs
// from it, and a set it must refuse (nil when the model has no rule to break).
func sample(c *model.Collection) (ok, other, bad map[string]any) {
	ok, other = map[string]any{}, map[string]any{}
	tag := random(4)
	changed := false
	for _, f := range c.Fields {
		switch f.Type {
		case "boolean":
			ok[f.Name], other[f.Name] = false, false
			if !changed {
				other[f.Name], changed = true, true
			}
			if bad == nil {
				bad = map[string]any{f.Name: "neither true nor false"}
			}
		default:
			fit := func(s string) string {
				for len(s) < f.Min {
					s += "x"
				}
				if f.Max > 0 && len(s) > f.Max {
					s = s[:f.Max]
				}
				return s
			}
			ok[f.Name], other[f.Name] = fit("nshc conformance "+tag), fit("nshc conformance "+tag)
			if !changed && (f.Max == 0 || f.Max >= 2) {
				other[f.Name], changed = fit("changed "+tag), true
			}
			if f.Max > 0 {
				bad = map[string]any{f.Name: strings.Repeat("x", f.Max+1)}
			} else if bad == nil {
				bad = map[string]any{f.Name: 12345}
			}
		}
	}
	if !changed {
		other = nil
	}
	if bad != nil {
		for k, v := range ok {
			if _, set := bad[k]; !set {
				bad[k] = v
			}
		}
	}
	return ok, other, bad
}

// mailOK reports whether m is what health may say of mail: its state, since
// when it fails, and nothing that changes with every mail, which would tell
// whoever asks for a code whether the address is a member.
func mailOK(m map[string]any) bool {
	switch m["state"] {
	case "ok", "not_configured":
		return len(m) == 1
	case "failing":
		since, _ := m["since"].(float64)
		return len(m) == 2 && since > 0
	}
	return false
}

// moved checks an end the app has left: whatever is asked, the answer is
// where the app went. Nothing else is left to check there.
func (r *run) moved() {
	gone := func(name, method, path string, body any) {
		a := r.call(method, path, body, r.o.Token)
		loc, _ := a.body["location"].(string)
		r.check(name+" while moved is 409 moved", a.is(409, "moved") && loc != "", a)
	}
	who := "conformance-" + random(6) + "@nshc.invalid"
	gone("me", "GET", "/api/auth/me", nil)
	gone("a code request", "POST", "/api/auth/start", map[string]string{"email": who})
	gone("a sign-in", "POST", "/api/auth/verify", map[string]string{"email": who, "code": "000000"})
	if c := r.o.Collection; c != nil {
		gone("a read", "GET", "/api/"+c.Name, nil)
		gone("a write", "POST", "/api/"+c.Name, map[string]any{"request_id": "conformance-" + random(8), "fields": map[string]any{}})
	}
	r.skip("the app has moved away from this entry", "everything else")
}

// Run performs the checks and returns one Result each, in order.
func Run(ctx context.Context, o Options) []Result {
	r := &run{ctx: ctx, o: o, client: o.Client}
	if r.client == nil {
		r.client = &http.Client{Timeout: 30 * time.Second}
	}
	floor := o.StartFloor
	if floor == 0 {
		floor = 1500 * time.Millisecond
	}

	// ---------- anonymous ----------
	a := r.call("GET", "/api/health", nil, "")
	state, _ := a.body["write_state"].(string)
	health, _ := a.body["mail"].(map[string]any)
	if !r.check("health answers {ok, write_state, mail} without a token", a.err == nil && a.status == 200 && a.body["ok"] == true && states[state] && len(a.body) == 3 && mailOK(health), a) {
		if a.err != nil {
			r.skip("the entry did not answer", "everything else")
			return r.out
		}
	}
	if state == "moved" {
		r.moved()
		return r.out
	}
	a = r.call("GET", "/api/auth/me", nil, "")
	r.check("no token is 401 unauthenticated", a.is(401, "unauthenticated"), a)
	a = r.call("GET", "/api/auth/me", nil, random(16))
	r.check("an unknown token is 401 unauthenticated", a.is(401, "unauthenticated"), a)
	a = r.call("POST", "/api/auth/signout", nil, random(16))
	r.check("signing out an unknown token is 200", a.err == nil && a.status == 200 && a.body["ok"] == true, a)
	stranger := "conformance-" + random(6) + "@nshc.invalid"
	a = r.call("POST", "/api/auth/verify", map[string]string{"email": stranger, "code": "000000"}, "")
	r.check("a code nobody was sent is 401 invalid_code", a.is(401, "invalid_code"), a)
	began := time.Now()
	a = r.call("POST", "/api/auth/start", map[string]string{"email": stranger}, "")
	took := time.Since(began)
	mail := true
	if a.is(503, "mail_not_configured") {
		mail = false
		r.skip("the entry has no mail sender (503 mail_not_configured)",
			"a code request by a stranger answers 200 {ok}", "a code request is held for the floor")
	} else {
		r.check("a code request by a stranger answers 200 {ok} and nothing else", a.err == nil && a.status == 200 && a.body["ok"] == true && len(a.body) == 1, a)
		r.check(fmt.Sprintf("a code request is held for at least %s", floor), took >= floor-20*time.Millisecond, took.Round(time.Millisecond))
	}
	if o.Site {
		a = r.call("GET", "/", nil, "")
		r.check("the site's home page is served as HTML", a.err == nil && a.status == 200 && strings.HasPrefix(a.ctype, "text/html"), a)
		a = r.call("GET", "/no-such-page-"+random(4), nil, "")
		r.check("a page the site does not have is 404", a.err == nil && a.status == 404, a)
		a = r.call("GET", "/.env", nil, "")
		r.check("a dot file is never served", a.err == nil && a.status == 404, a)
	}
	if c := o.Collection; c != nil {
		a = r.call("GET", "/api/"+c.Name, nil, "")
		r.check("a collection without a token is 401 unauthenticated", a.is(401, "unauthenticated"), a)
		a = r.call("POST", "/api/"+c.Name, map[string]any{"request_id": "anon", "fields": map[string]any{}}, "")
		r.check("creating without a token is 401 unauthenticated", a.is(401, "unauthenticated"), a)
		ghost := "00000000-0000-4000-8000-000000000000"
		a = r.call("PATCH", "/api/"+c.Name+"/"+ghost, map[string]any{}, "")
		r.check("updating without a token is 401 unauthenticated", a.is(401, "unauthenticated"), a)
		a = r.call("DELETE", "/api/"+c.Name+"/"+ghost, nil, "")
		r.check("deleting without a token is 401 unauthenticated", a.is(401, "unauthenticated"), a)
	}

	// ---------- sign-in ----------
	token, ours := o.Token, false
	switch {
	case token != "":
	case o.Email == "":
		r.skip("no sign-in given (--email or --token)", "sign-in, reads and writes as a member")
		return r.out
	case !mail:
		r.skip("the entry has no mail sender", "sign-in, reads and writes as a member")
		return r.out
	default:
		flow := "conformance-" + random(16)
		verify := func(flow, code string) answer {
			return r.call("POST", "/api/auth/verify", map[string]string{"email": o.Email, "code": code, "flow": flow}, "")
		}
		a = r.call("POST", "/api/auth/start", map[string]string{"email": o.Email, "flow": "short"}, "")
		r.check("a flow that is not 16 to 64 characters is 400 invalid", a.is(400, "invalid"), a)
		a = r.call("POST", "/api/auth/start", map[string]string{"email": o.Email, "flow": flow}, "")
		if !r.check("a code request by a member answers the same as a stranger's", a.err == nil && a.status == 200 && a.body["ok"] == true && len(a.body) == 1, a) {
			return r.out
		}
		code, err := o.Code()
		if err != nil {
			r.skip("no code was given: "+err.Error(), "sign-in, reads and writes as a member")
			return r.out
		}
		code = strings.TrimSpace(code)
		wrong := "000000"
		if code == wrong {
			wrong = "111111"
		}
		a = verify(flow, wrong)
		r.check("a wrong code is 401 invalid_code", a.is(401, "invalid_code"), a)
		a = verify("conformance-"+random(16), code)
		r.check("the right code in another flow is 401 invalid_code", a.is(401, "invalid_code"), a)
		for range 5 {
			verify("conformance-"+random(16), wrong)
		}
		// Were guesses counted by mailbox, these would have used the code up.
		a = verify(flow, code)
		token, _ = a.body["token"].(string)
		exp, _ := a.body["expires_at"].(float64)
		days := time.Until(time.UnixMilli(int64(exp))).Hours() / 24
		if !r.check("the right code returns a 43-character token that lives 30 days",
			a.err == nil && a.status == 200 && tokenRe.MatchString(token) && a.body["email"] == strings.ToLower(o.Email) && days > 29.9 && days < 30.1, a) {
			return r.out
		}
		ours = true
		a = verify(flow, code)
		r.check("a code signs in once", a.is(401, "invalid_code"), a)
	}
	a = r.call("GET", "/api/auth/me", nil, token)
	email, _ := a.body["email"].(string)
	if !r.check("me names the member", a.err == nil && a.status == 200 && email != "" && (o.Email == "" || email == strings.ToLower(o.Email)), a) {
		return r.out
	}
	a = r.call("POST", "/api/session", nil, token)
	r.check("session answers 200 {ok}", a.err == nil && a.status == 200 && a.body["ok"] == true, a)
	a = r.call("GET", "/api/no_such_collection_"+random(3), nil, token)
	r.check("an unknown collection is 404 not_found", a.is(404, "not_found"), a)

	// ---------- data ----------
	if c := o.Collection; c == nil {
		r.skip("no collection given", "reads and writes on a collection")
	} else {
		r.data(c, token, state)
	}
	if c := o.Storage; c != nil {
		switch {
		case !o.Write:
			r.skip("writes not allowed (--write)", "upload, read and delete a file")
		case state != "open":
			r.skip("the write state is "+state, "upload, read and delete a file")
		default:
			r.files(c, token)
		}
	}

	if ours {
		a = r.call("POST", "/api/auth/signout", nil, token)
		r.check("signout answers 200 {ok}", a.err == nil && a.status == 200 && a.body["ok"] == true, a)
		a = r.call("GET", "/api/auth/me", nil, token)
		r.check("the token is dead after signout", a.is(401, "unauthenticated"), a)
	}
	return r.out
}

func (r *run) data(c *model.Collection, token, state string) {
	path := "/api/" + c.Name
	a := r.call("GET", path, nil, token)
	_, isList := a.body["items"].([]any)
	next, hasNext := a.body["next"]
	_, isText := next.(string)
	r.check("list answers 200 {items, next}", a.err == nil && a.status == 200 && isList && hasNext && (next == nil || isText), a)
	a = r.call("GET", path+"?limit=-1", nil, token)
	r.check("limit=-1 is 400 invalid", a.is(400, "invalid"), a)
	a = r.call("GET", path+"?after=junk", nil, token)
	r.check("a malformed cursor is 400 invalid", a.is(400, "invalid"), a)

	if !r.o.Write {
		r.skip("writes not allowed (--write)", "create, retry, conflict, update, delete")
		return
	}
	fields, other, bad := sample(c)
	rid := "conformance-" + random(8)
	a = r.call("POST", path, map[string]any{"request_id": rid, "fields": fields}, token)
	if state != "open" {
		r.check(fmt.Sprintf("a write while %s is 409 frozen", state), a.is(409, "frozen"), a)
		r.skip("the write state is "+state, "create, retry, conflict, update, delete")
		return
	}
	id, _ := a.body["id"].(string)
	created, _ := a.body["created_at"].(float64)
	_, owner := a.body["owner_id"]
	_, hash := a.body["request_hash"]
	if !r.check("create answers 201 with id, created_at and updated_at, and no owner or request hash",
		a.err == nil && a.status == 201 && uuidRe.MatchString(id) && created > 0 && a.body["updated_at"] != nil && !owner && !hash, a) {
		return
	}
	// From here on a record of ours exists: remove it whatever fails.
	removed := false
	defer func() {
		if !removed {
			r.call("DELETE", path+"/"+id, nil, token)
		}
	}()
	a = r.call("POST", path, map[string]any{"request_id": rid, "fields": fields}, token)
	r.check("the same request_id again returns the same record", a.err == nil && a.status/100 == 2 && a.body["id"] == id, a)
	if other != nil {
		a = r.call("POST", path, map[string]any{"request_id": rid, "fields": other}, token)
		r.check("the same request_id with other content is 409 request_conflict", a.is(409, "request_conflict"), a)
	} else {
		r.skip("the model leaves no second value to send", "the same request_id with other content is 409 request_conflict")
	}
	a = r.call("POST", path, map[string]any{"fields": fields}, token)
	r.check("create without request_id is 400 invalid", a.is(400, "invalid"), a)
	if bad != nil {
		a = r.call("POST", path, map[string]any{"request_id": "conformance-" + random(8), "fields": bad}, token)
		r.check("a field that breaks the model is 400 invalid", a.is(400, "invalid"), a)
	}
	has := func(a answer) bool {
		items, _ := a.body["items"].([]any)
		for _, it := range items {
			if m, _ := it.(map[string]any); m["id"] == id {
				return true
			}
		}
		return false
	}
	a = r.call("GET", path+"?limit=500", nil, token)
	if items, _ := a.body["items"].([]any); len(items) == 500 && !has(a) {
		r.skip("the member has more than 500 records", "list shows the new record")
	} else {
		r.check("list shows the new record", a.err == nil && a.status == 200 && has(a), a)
	}
	a = r.call("GET", path+"?limit=1", nil, token)
	one, _ := a.body["items"].([]any)
	r.check("limit=1 returns one record", a.err == nil && a.status == 200 && len(one) == 1, a)
	// The record just made is the member's newest: next has to lead to it, and
	// end there. A member with very many records is not read to the end.
	at, seen := "", false
	for range 40 {
		a = r.call("GET", path+"?limit=500"+at, nil, token)
		seen = seen || has(a)
		next, _ := a.body["next"].(string)
		if at = "&after=" + next; next == "" {
			break
		}
	}
	if a.body["next"] != nil {
		r.skip("the member has more than 20,000 records", "following next reaches every record")
	} else {
		r.check("following next reaches every record", a.err == nil && a.status == 200 && seen, a)
	}
	a = r.call("GET", fmt.Sprintf("%s?limit=500&after=%d_%s", path, int64(created), id), nil, token)
	r.check("a cursor at the record leaves it out", a.err == nil && a.status == 200 && !has(a), a)
	if other != nil {
		a = r.call("PATCH", path+"/"+id, other, token)
		same := a.err == nil && a.status == 200 && a.body["id"] == id
		for k, v := range other {
			same = same && a.body[k] == v
		}
		r.check("update takes a flat field object and returns the record", same, a)
	}
	a = r.call("PATCH", path+"/"+id, map[string]any{}, token)
	r.check("update with no fields is 400 invalid", a.is(400, "invalid"), a)
	ghost := "00000000-0000-4000-8000-" + random(6)
	a = r.call("PATCH", path+"/"+ghost, fields, token)
	r.check("update of a record that is not the member's is 404 not_found_or_forbidden", a.is(404, "not_found_or_forbidden"), a)
	a = r.call("DELETE", path+"/"+id, nil, token)
	removed = r.check("delete answers 200 {ok}", a.err == nil && a.status == 200 && a.body["ok"] == true, a)
	a = r.call("DELETE", path+"/"+id, nil, token)
	r.check("delete again is 404 not_found_or_forbidden", a.is(404, "not_found_or_forbidden"), a)
}
