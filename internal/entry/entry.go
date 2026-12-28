// Package entry is the HTTP entry of a target whose platform has no Worker:
// on AWS it runs as one function in front of the database. It speaks exactly
// the protocol of the generated Cloudflare Worker (generated/cf/worker.ts), so
// one client build, on any nsh target, works against either cloud.
//
// The entry signs people in (email one-time code -> opaque bearer token) and
// then runs each data request under the caller's identity. It adds no owner
// filter: on AWS the database's row-level security scopes the rows.
package entry

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"nshc/internal/backend"
	"nshc/internal/files"
	"nshc/internal/model"
)

// The same limits as the Worker.
const (
	codeTTL     = 10 * 60 * 1000
	sessionTTL  = 30 * 24 * 60 * 60 * 1000
	maxAttempts = 5
	resendGap   = 60 * 1000
	maxBody     = 64 << 10

	// How many codes may be asked for in an hour: by one network for one
	// mailbox, by everyone for one mailbox, and by one network in all. The
	// first is well below the second, so that one network cannot use up a
	// mailbox's codes. The last leaves room for an office that signs in on
	// the same morning; the Worker of an app with open sign-up has less.
	hour          = 60 * 60 * 1000
	hourly        = 5
	mailboxHourly = 20
	networkHourly = 100
)

// ErrRecipient is in the error of a mail that failed because of the address
// it was for: it says nothing about whether other mail goes out.
var ErrRecipient = errors.New("the address does not take mail")

// Mailer delivers a sign-in code.
type Mailer func(ctx context.Context, to, code string) error

// Options configure an entry.
type Options struct {
	// Mail sends codes. Nil means sign-in answers 503 mail_not_configured.
	Mail Mailer
	// DevCode, when set, is issued instead of a random code. Local runs and
	// tests only: anyone who knows it can sign in as any member.
	DevCode string
	// Now is the clock (UTC ms); nil means the system's.
	Now func() int64
	// StartFloor is the least time a request for a code takes to answer,
	// member or not. Zero (tests) answers at once. Deployed: DefaultStartFloor.
	StartFloor time.Duration
	// Site holds the files served outside /api; nil means there is no site.
	Site fs.FS
	// Origins are the other web origins whose pages may call /api from a
	// browser (the app's origins in cloud.ts).
	Origins []string
	// DevOrigins also lets any page served from this machine over http
	// call it. Local runs only.
	DevOrigins bool
	// Storages are the app's collections of files (model.App.Storages), and
	// Files is where their content is. Without Files they answer 503
	// storage_not_configured.
	Storages []*model.Collection
	Files    files.Store
	// ClientIPHeader names the header in which a proxy in front of this
	// entry says who called it. Set it only for a proxy that overwrites what
	// the caller sent. Empty: the address that connected.
	ClientIPHeader string
}

// DefaultStartFloor is longer than a code row and a mail usually take.
const DefaultStartFloor = 1500 * time.Millisecond

// Handler serves /api/... for one target.
type Handler struct {
	b     backend.Backend
	store backend.AuthStore
	o     Options
}

// New returns the entry for b. b must keep sign-in state (backend.AuthStore).
func New(b backend.Backend, o Options) (*Handler, error) {
	s, ok := b.(backend.AuthStore)
	if !ok {
		return nil, fmt.Errorf("target kind %s has no entry function: it is served by its generated Worker", b.Kind())
	}
	if o.Now == nil {
		o.Now = func() int64 { return time.Now().UnixMilli() }
	}
	return &Handler{b: b, store: s, o: o}, nil
}

var (
	emailRe  = regexp.MustCompile(`^[^\x00-\x20\x7f<>()[\]\\,;:"@]+@[^\x00-\x20\x7f<>()[\]\\,;:"@]+\.[^\x00-\x20\x7f<>()[\]\\,;:"@]+$`)
	bearerRe = regexp.MustCompile(`^Bearer ([A-Za-z0-9_-]{43})$`)
	codeRe   = regexp.MustCompile(`^[0-9]{6}$`)
	flowRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	tsRe     = regexp.MustCompile(`^[0-9]{1,16}$`)
	uuidRe   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func randomCode() (string, error) {
	var b [4]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		if n := binary.BigEndian.Uint32(b[:]); n < 4_294_000_000 { // no modulo bias
			return fmt.Sprintf("%06d", n%1_000_000), nil
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("content-type", "application/json")
	w.Header().Set("cache-control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func failErr(w http.ResponseWriter, err error) {
	var ae *backend.APIError
	if errors.As(err, &ae) {
		writeJSON(w, ae.Status, ae)
		return
	}
	fail(w, 500, "internal")
}

func body(r *http.Request, v any) bool {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	return err == nil && len(b) <= maxBody && json.Unmarshal(b, v) == nil
}

func (h *Handler) identity(r *http.Request) (*backend.Identity, string, error) {
	m := bearerRe.FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil {
		return nil, "", nil
	}
	email, ok, err := h.store.SessionEmail(r.Context(), sha(m[1]), h.o.Now())
	if err != nil || !ok {
		return nil, "", err
	}
	return backend.OTPIdentity(h.b.Kind(), email), m[1], nil
}

// network is what counts as one caller: an IPv4 address, or the /64 of an
// IPv6 address, which one home or phone has to itself. It is "" for an
// address of this machine or a private network: behind a container's port or
// a proxy on the same host that is everyone's.
func network(raw string) string {
	a, err := netip.ParseAddr(raw)
	if err != nil {
		ap, err := netip.ParseAddrPort(raw)
		if err != nil {
			return ""
		}
		a = ap.Addr()
	}
	a = a.Unmap().WithZone("")
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsUnspecified() {
		return ""
	}
	if a.Is4() {
		return a.String()
	}
	p, _ := a.Prefix(64)
	return p.String()
}

// caller is the network a request came from, "" when it cannot be told.
func (h *Handler) caller(r *http.Request) string {
	if h.o.ClientIPHeader != "" {
		// A proxy that adds to a list adds at its end.
		vs := strings.Split(r.Header.Get(h.o.ClientIPHeader), ",")
		v := strings.TrimSpace(vs[len(vs)-1])
		if n := network(v); n != "" {
			return n
		}
		// CloudFront writes an IPv6 address and its port without brackets.
		if i := strings.LastIndexByte(v, ':'); i > 0 {
			if n := network(v[:i]); n != "" {
				return n
			}
		}
	}
	return network(r.RemoteAddr)
}

// boxKeys are the counts of codes asked for email: by net, when it is known,
// and by everyone.
func boxKeys(net, email string) []string {
	box := sha(email)
	if net == "" {
		return []string{"box:" + box}
	}
	return []string{"box:" + sha(net) + ":" + box, "box:" + box}
}

// admit counts a request for a code against the limits. It runs before
// anything is looked up, the same for members and strangers, so a refusal
// does not tell the two apart.
func (h *Handler) admit(ctx context.Context, net, email string, now int64) (bool, error) {
	keys, most := boxKeys(net, email), []int{mailboxHourly}
	if net != "" {
		keys, most = append([]string{"net:" + sha(net)}, keys...), []int{networkHourly, hourly, mailboxHourly}
	}
	for i, k := range keys {
		if ok, err := h.store.Take(ctx, k, now, hour, most[i]); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// issue stores and mails a code if email may sign in, and returns the status
// to answer with. A mail that fails is logged and still answers 200: the
// caller must not learn from the answer that the address is a member.
func (h *Handler) issue(ctx context.Context, flow, email string, now int64) int {
	member, err := h.store.CanSignIn(ctx, email)
	if err != nil {
		return 500
	}
	if !member {
		return 200
	}
	code := h.o.DevCode
	if code == "" {
		if code, err = randomCode(); err != nil {
			return 500
		}
	}
	issued, err := h.store.IssueCode(ctx, flow, email, sha(email+":"+code), now, codeTTL, resendGap)
	if err != nil {
		return 500
	}
	if issued && h.o.Mail != nil {
		err := h.o.Mail(ctx, email, code)
		if err != nil {
			log.Printf("sign-in mail failed (%T)", err) // never the code or the address
		}
		if !errors.Is(err, ErrRecipient) {
			if err := h.store.RecordMail(ctx, err == nil, now); err != nil {
				log.Printf("mail state not recorded (%T)", err)
			}
		}
	}
	return 200
}

var loopbackOriginRe = regexp.MustCompile(`^http://(localhost|127\.0\.0\.1|\[::1\])(:[0-9]{1,5})?$`)

// crossOrigin lets a browser hand the answer to a page of a listed origin,
// and answers that page's preflight; it reports whether the request is
// answered. Nothing here is a credential: the page still needs a session
// token, which only its own origin's storage holds, and no cookie is read.
// An origin that is not listed gets no header, and its browser refuses.
func (h *Handler) crossOrigin(w http.ResponseWriter, r *http.Request) bool {
	if len(h.o.Origins) == 0 && !h.o.DevOrigins {
		return false
	}
	w.Header().Add("vary", "Origin")
	origin := r.Header.Get("Origin")
	if origin == "" || !(slices.Contains(h.o.Origins, origin) || h.o.DevOrigins && loopbackOriginRe.MatchString(origin)) {
		return false
	}
	w.Header().Set("access-control-allow-origin", origin)
	if r.Method != http.MethodOptions || r.Header.Get("Access-Control-Request-Method") == "" {
		return false
	}
	w.Header().Set("access-control-allow-methods", "GET, POST, PUT, PATCH, DELETE")
	w.Header().Set("access-control-allow-headers", "authorization, content-type")
	w.Header().Set("access-control-max-age", "600")
	w.WriteHeader(http.StatusNoContent)
	return true
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		h.page(w, r)
		return
	}
	if h.crossOrigin(w, r) {
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // api, <auth|session|collection>, [id]
	if len(parts) < 2 {
		fail(w, 404, "not_found")
		return
	}
	if r.URL.Path == "/api/health" {
		// Which database this entry is in front of, for nshc migrate: the entry
		// of a target being prepared must answer before the source is frozen.
		state, _, err := h.b.State(r.Context())
		if err != nil {
			fail(w, 500, "internal")
			return
		}
		mail, err := h.mail(r.Context())
		if err != nil {
			fail(w, 500, "internal")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "write_state": state, "mail": mail})
		return
	}
	// An end the app has left answers nothing else: members removed since are
	// not removed here, and its data is as old as the switch.
	if state, moved, err := h.b.State(r.Context()); err != nil {
		fail(w, 500, "internal")
		return
	} else if state == backend.StateMoved {
		failErr(w, &backend.APIError{Status: 409, Code: "moved", Location: moved})
		return
	}
	if parts[1] == "auth" {
		h.auth(w, r, strings.Join(parts[2:], "/"))
		return
	}
	st := h.storage(parts[1])
	if st != nil && len(parts) == 4 && parts[3] == "content" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		if h.o.Files == nil {
			fail(w, 503, "storage_not_configured")
			return
		}
		h.serveFile(w, r, files.Key(st.Name, parts[2])) // the address is the permission
		return
	}
	id, _, err := h.identity(r)
	if err != nil {
		fail(w, 500, "internal")
		return
	}
	if id == nil {
		fail(w, 401, "unauthenticated")
		return
	}
	if st != nil {
		if h.o.Files == nil {
			fail(w, 503, "storage_not_configured")
			return
		}
		if h.file(w, r, id, st, parts) {
			return
		}
	}
	h.data(w, r, id, parts)
}

// mail says whether codes can be mailed: start answers 200 when they cannot.
// It gives no time of the last mail: health is public, and a time that
// changes with every mail would tell whoever asks for a code whether the
// address is a member.
func (h *Handler) mail(ctx context.Context) (map[string]any, error) {
	if h.o.Mail == nil && h.o.DevCode == "" {
		return map[string]any{"state": "not_configured"}, nil
	}
	m, err := h.b.Mail(ctx)
	if err != nil {
		return nil, err
	}
	if m.Failing != 0 {
		return map[string]any{"state": "failing", "since": m.Failing}, nil
	}
	return map[string]any{"state": "ok"}, nil
}

func (h *Handler) auth(w http.ResponseWriter, r *http.Request, route string) {
	ctx, now := r.Context(), h.o.Now()
	if route == "me" && r.Method == http.MethodGet {
		id, _, err := h.identity(r)
		switch {
		case err != nil:
			fail(w, 500, "internal")
		case id == nil:
			fail(w, 401, "unauthenticated")
		default:
			writeJSON(w, 200, map[string]string{"email": id.Email})
		}
		return
	}
	if r.Method != http.MethodPost {
		fail(w, 405, "method_not_allowed")
		return
	}
	if route == "signout" {
		if m := bearerRe.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
			if err := h.store.DeleteSession(ctx, sha(m[1])); err != nil {
				fail(w, 500, "internal")
				return
			}
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	var in struct {
		Email any `json:"email"`
		Code  any `json:"code"`
		Flow  any `json:"flow"`
	}
	if !body(r, &in) {
		writeJSON(w, 400, map[string]string{"error": "invalid", "detail": "body must be an object"})
		return
	}
	es, _ := in.Email.(string)
	email := strings.ToLower(strings.TrimSpace(es))
	if len(email) > 254 || !emailRe.MatchString(email) {
		writeJSON(w, 400, map[string]string{"error": "invalid", "detail": "email required"})
		return
	}
	// The flow a client names, "" when it names none: one generated before
	// flows. All of those share one per mailbox.
	named, isText := in.Flow.(string)
	if in.Flow != nil && (!isText || !flowRe.MatchString(named)) {
		invalid(w, "flow must be 16 to 64 letters, digits, - or _")
		return
	}
	flow, net := sha(email+":"+named), h.caller(r)
	switch route {
	case "start":
		if h.o.Mail == nil && h.o.DevCode == "" {
			fail(w, 503, "mail_not_configured")
			return
		}
		if ok, err := h.admit(ctx, net, email, now); err != nil {
			fail(w, 500, "internal")
			return
		} else if !ok {
			fail(w, 429, "rate_limited")
			return
		}
		// The answer is the same whether or not the address is a member, so
		// this route cannot be used to list members. Only members cost a mail.
		// The answer is also held until StartFloor has passed: a member's
		// request writes a row and sends a mail, a stranger's does neither,
		// and the time taken would tell them apart.
		began := time.Now()
		status := h.issue(ctx, flow, email, now)
		if wait := h.o.StartFloor - time.Since(began); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
			}
		}
		if status != 200 {
			fail(w, status, "internal")
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case "verify":
		code, _ := in.Code.(string)
		code = strings.TrimSpace(code)
		ok := false
		if codeRe.MatchString(code) {
			var err error
			if ok, err = h.store.UseCode(ctx, flow, sha(email+":"+code), now, maxAttempts); err != nil {
				fail(w, 500, "internal")
				return
			}
		} else if _, err := h.store.UseCode(ctx, flow, "", now, maxAttempts); err != nil { // a malformed guess still counts
			fail(w, 500, "internal")
			return
		}
		if !ok {
			fail(w, 401, "invalid_code")
			return
		}
		if err := h.b.API().SignIn(ctx, backend.OTPIdentity(h.b.Kind(), email)); err != nil {
			failErr(w, err)
			return
		}
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			fail(w, 500, "internal")
			return
		}
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		if err := h.store.CreateSession(ctx, sha(token), email, now, sessionTTL); err != nil {
			fail(w, 500, "internal")
			return
		}
		// Whoever reads the mailbox is in: its count starts again.
		if err := h.store.Release(ctx, boxKeys(net, email)...); err != nil {
			log.Printf("sign-in limits not released (%T)", err)
		}
		writeJSON(w, 200, map[string]any{"token": token, "email": email, "expires_at": now + sessionTTL})
	default:
		fail(w, 404, "not_found")
	}
}

func (h *Handler) data(w http.ResponseWriter, r *http.Request, id *backend.Identity, parts []string) {
	ctx, api := r.Context(), h.b.API()
	if parts[1] == "session" && r.Method == http.MethodPost {
		if err := api.SignIn(ctx, id); err != nil {
			failErr(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	coll := parts[1]
	if len(parts) > 3 {
		fail(w, 404, "not_found")
		return
	}
	switch {
	case r.Method == http.MethodGet && len(parts) == 2:
		q := r.URL.Query()
		limit := 100
		if v, has := q["limit"]; has {
			n, err := strconv.Atoi(v[0])
			if err != nil || n < 1 {
				writeJSON(w, 400, map[string]string{"error": "invalid", "detail": "limit must be a positive integer"})
				return
			}
			limit = min(n, 500)
		}
		var from backend.Cursor
		if after := q.Get("after"); after != "" {
			ts, aid, ok := strings.Cut(after, "_")
			if !ok || !tsRe.MatchString(ts) || !uuidRe.MatchString(aid) {
				writeJSON(w, 400, map[string]string{"error": "invalid", "detail": "after must be <created_at>_<id>"})
				return
			}
			from.CreatedAt, _ = strconv.ParseInt(ts, 10, 64)
			from.ID = aid
		}
		// The backend returns the owner's rows in (created_at, id) order, a
		// page at a time. Files that are not ready are not listed and do not
		// count, so one answer may take more than one page.
		// One more than was asked for says whether the list goes on.
		items, next := []map[string]any{}, any(nil)
		var last backend.Cursor
	read:
		for more := true; more; {
			rs, err := api.ListAfter(ctx, id, coll, from)
			if err != nil {
				failErr(w, err)
				return
			}
			more = len(rs) == backend.PageSize
			for _, rec := range rs {
				from = backend.Cursor{CreatedAt: rec.CreatedAt, ID: rec.ID}
				isFile := h.storage(coll) != nil
				if isFile && rec.Fields["ready"] != true {
					continue
				}
				if len(items) == limit {
					next = fmt.Sprintf("%d_%s", last.CreatedAt, last.ID)
					break read
				}
				if last = from; isFile {
					items = append(items, publicFile(rec))
				} else {
					items = append(items, public(rec))
				}
			}
		}
		writeJSON(w, 200, map[string]any{"items": items, "next": next})
	case r.Method == http.MethodPost && len(parts) == 2:
		var in struct {
			RequestID any            `json:"request_id"`
			Fields    map[string]any `json:"fields"`
		}
		if !body(r, &in) {
			writeJSON(w, 400, map[string]string{"error": "invalid", "detail": "body must be an object"})
			return
		}
		rid, _ := in.RequestID.(string)
		if len(rid) < 1 || len(rid) > 64 {
			writeJSON(w, 400, map[string]string{"error": "invalid", "detail": "request_id required"})
			return
		}
		if in.Fields == nil {
			writeJSON(w, 400, map[string]string{"error": "invalid", "detail": "body must be an object"})
			return
		}
		rec, err := api.Create(ctx, id, coll, in.Fields, rid)
		if err != nil {
			failErr(w, err)
			return
		}
		writeJSON(w, 201, public(rec))
	case r.Method == http.MethodPatch && len(parts) == 3:
		var patch map[string]any
		if !body(r, &patch) {
			writeJSON(w, 400, map[string]string{"error": "invalid", "detail": "body must be an object"})
			return
		}
		rec, err := api.Update(ctx, id, coll, parts[2], patch)
		if err != nil {
			failErr(w, err)
			return
		}
		writeJSON(w, 200, public(rec))
	case r.Method == http.MethodDelete && len(parts) == 3:
		if err := api.Delete(ctx, id, coll, parts[2]); err != nil {
			failErr(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	default:
		fail(w, 405, "method_not_allowed")
	}
}

// page is what a browser sees outside /api/: the moved notice, a static site, or nothing.
func (h *Handler) page(w http.ResponseWriter, r *http.Request) {
	st, moved, err := h.b.State(r.Context())
	if err == nil && st == backend.StateMoved {
		m := html.EscapeString(moved)
		w.Header().Set("content-type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="5;url=%s"><p>已迁至 <a href="%s">%s</a>，5 秒后跳转。</p>`, m, m, m)
		return
	}
	if h.o.Site != nil && serveSite(h.o.Site, w, r) {
		return
	}
	if h.o.Site != nil && serveNotFound(h.o.Site, w, r) {
		return
	}
	http.NotFound(w, r)
}

// public is the client's view of a record: no owner_id, no request_hash.
func public(r backend.Record) map[string]any {
	m := map[string]any{"id": r.ID, "request_id": r.RequestID, "created_at": r.CreatedAt, "updated_at": r.UpdatedAt}
	for k, v := range r.Fields {
		m[k] = v
	}
	return m
}
