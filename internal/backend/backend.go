// Package backend holds the two targets: D1 (a local SQLite file, or a real
// database through internal/d1http) and PostgreSQL (postgres:16 in Docker, or
// the server NSHC_PG_URL names).
// Each exposes a privileged side (used only by migrate) and an API side
// (what an end user's host can reach).
package backend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"nshc/internal/model"
	"sort"
	"strings"
	"time"
)

// Identity is what the platform's auth layer asserts about a caller.
type Identity struct {
	Provider      string // "cf" or "aws"
	Subject       string
	Email         string
	EmailVerified bool
}

// OTPIdentity is the identity of someone who proved control of email with a
// one-time code. Both entries (the Cloudflare Worker and the AWS entry
// function) run their own sign-in, so the subject has the same form on both.
func OTPIdentity(provider, email string) *Identity {
	email = strings.ToLower(strings.TrimSpace(email))
	return &Identity{Provider: provider, Subject: "otp:" + email, Email: email, EmailVerified: true}
}

// SimIdentity is OTPIdentity for callers that skip the code (nshc api --as,
// tests, migration probes): it asserts the sign-in instead of performing it.
func SimIdentity(provider, email string) *Identity { return OTPIdentity(provider, email) }

// AuthStore keeps the sign-in state of one deployment for the entry: one-time
// codes and sessions, by hash only. Times are UTC milliseconds.
type AuthStore interface {
	// CanSignIn reports whether email belongs to an invited or active member.
	CanSignIn(ctx context.Context, email string) (bool, error)
	// Take counts one use of key and reports whether it is within max per
	// window ms. A use over the limit is not counted.
	Take(ctx context.Context, key string, now, window int64, max int) (bool, error)
	// Release forgets the uses of keys.
	Release(ctx context.Context, keys ...string) error
	// IssueCode stores a new code for a flow (one app asking for a code, by
	// the hash of its id), unless the flow got one less than gap ms ago.
	IssueCode(ctx context.Context, flow, email, codeHash string, now, ttl, gap int64) (bool, error)
	// UseCode counts an attempt in the flow and consumes its code when
	// codeHash matches.
	UseCode(ctx context.Context, flow, codeHash string, now int64, maxAttempts int) (bool, error)
	// RecordMail keeps what became of a mail with a code.
	RecordMail(ctx context.Context, ok bool, now int64) error
	CreateSession(ctx context.Context, tokenHash, email string, now, ttl int64) error
	SessionEmail(ctx context.Context, tokenHash string, now int64) (string, bool, error)
	DeleteSession(ctx context.Context, tokenHash string) error
}

// MailState is what became of the last mails with a sign-in code, in UTC ms;
// zero means never. Failing is when the first of the failures since the last
// success was.
type MailState struct {
	OK, Failed, Failing int64
}

// Session is one signed-in session as an entry keeps it: the hash of the
// token, never the token. Both entries hash the same way, so a session
// copied to another target is good there.
type Session struct {
	TokenHash string
	Email     string
	ExpiresAt int64 // UTC ms
	CreatedAt int64
}

// Record is the portable form of one row in every database.
type Record struct {
	ID        string `json:"id"`
	OwnerID   string `json:"owner_id"`
	RequestID string `json:"request_id"`
	// RequestHash is the digest of the create payload as first sent (model.RequestHash).
	RequestHash string         `json:"request_hash,omitempty"`
	Fields      map[string]any `json:"fields"`
	CreatedAt   int64          `json:"created_at"` // UTC ms
	UpdatedAt   int64          `json:"updated_at"`
}

// AppUser is an application user, independent of any cloud identity.
type AppUser struct {
	ID        string `json:"id"`
	Email     string `json:"email,omitempty"` // empty for probes
	Status    string `json:"status"`
	Probe     bool   `json:"probe"`
	CreatedAt int64  `json:"created_at"`
}

// IdentityRow maps a cloud identity to an app user.
type IdentityRow struct {
	Provider  string `json:"provider"`
	Subject   string `json:"subject"`
	AppUserID string `json:"app_user_id"`
	CreatedAt int64  `json:"created_at"`
}

// Snapshot is a full, canonical export. Everything is sorted by key.
type Snapshot struct {
	ModelDigest string              `json:"model_digest"`
	Users       []AppUser           `json:"users"`
	Identities  []IdentityRow       `json:"identities"`
	Data        map[string][]Record `json:"data"`
}

// Sort puts every slice in canonical order.
func (s *Snapshot) Sort() {
	sort.Slice(s.Users, func(i, j int) bool { return s.Users[i].ID < s.Users[j].ID })
	sort.Slice(s.Identities, func(i, j int) bool {
		a, b := s.Identities[i], s.Identities[j]
		return a.Provider+"|"+a.Subject < b.Provider+"|"+b.Subject
	})
	for _, rs := range s.Data {
		sort.Slice(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	}
}

// Count returns the number of records across collections.
func (s *Snapshot) Count() int {
	n := 0
	for _, rs := range s.Data {
		n += len(rs)
	}
	return n
}

// APIError is what the host sees.
type APIError struct {
	Status   int    `json:"-"`
	Code     string `json:"error"`
	Detail   string `json:"detail,omitempty"`
	Location string `json:"location,omitempty"`
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("%d %s", e.Status, e.Code)
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	if e.Location != "" {
		s += " -> " + e.Location
	}
	return s
}

func apiErr(status int, code, detail string) *APIError {
	return &APIError{Status: status, Code: code, Detail: detail}
}

// Cursor is a place in the order of List: that of a record.
type Cursor struct {
	CreatedAt int64
	ID        string
}

// PageSize is the most records one List answers, oldest first.
const PageSize = 500

// API is the end-user surface: what a host can do with a session.
type API interface {
	SignIn(ctx context.Context, id *Identity) error
	// List returns the caller's oldest records, one page (PageSize) at most.
	List(ctx context.Context, id *Identity, coll string) ([]Record, error)
	// ListAfter is List from a cursor on, the record there not included.
	ListAfter(ctx context.Context, id *Identity, coll string, after Cursor) ([]Record, error)
	// Get returns one record of the caller's, or 404 not_found_or_forbidden.
	Get(ctx context.Context, id *Identity, coll, recID string) (Record, error)
	Create(ctx context.Context, id *Identity, coll string, fields map[string]any, requestID string) (Record, error)
	Update(ctx context.Context, id *Identity, coll, recID string, patch map[string]any) (Record, error)
	Delete(ctx context.Context, id *Identity, coll, recID string) error
}

// Write states: who may write, one row per database (docs/protocol.md).
const (
	StateOpen   = "open"
	StateFrozen = "frozen"
	StateImport = "import"
	StateProbe  = "probe"
	StateMoved  = "moved"
)

// MemberDiff is the result of syncing cloud.members.json to a target.
type MemberDiff struct {
	Invite, Reactivate, Disable []string
}

// Empty reports whether the diff changes nothing.
func (d MemberDiff) Empty() bool {
	return len(d.Invite)+len(d.Reactivate)+len(d.Disable) == 0
}

// Backend is the privileged side, used by deploy and migrate only.
type Backend interface {
	Kind() string
	Apply(ctx context.Context, writeState string) error
	// Evolve takes a database deployed with model old to this backend's
	// model. The caller has checked that the model only grew (model.Evolution).
	Evolve(ctx context.Context, old *model.App) error
	State(ctx context.Context) (state, movedTo string, err error)
	SetState(ctx context.Context, state, movedTo string) error
	Mail(ctx context.Context) (MailState, error)
	// ProveGate attempts a write as the API would and expects the gate to reject it.
	ProveGate(ctx context.Context) error
	Export(ctx context.Context) (*Snapshot, error)
	Import(ctx context.Context, s *Snapshot) error
	PlanMembers(ctx context.Context, emails []string) (MemberDiff, error)
	ApplyMembers(ctx context.Context, d MemberDiff) error
	AddProbe(ctx context.Context, id *Identity) error
	RemoveProbes(ctx context.Context) (rows int, err error)
	// Sessions returns the sessions that have not expired at now (UTC ms).
	Sessions(ctx context.Context, now int64) ([]Session, error)
	// AddSessions stores sessions; one that is already there is left alone.
	AddSessions(ctx context.Context, ss []Session) error
	API() API
	Close() error
}

// NewUUID returns a lowercase RFC 4122 v4 UUID.
func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// NowMS is UTC milliseconds.
func NowMS() int64 { return time.Now().UnixMilli() }

func lowerAll(in []string) map[string]bool {
	m := map[string]bool{}
	for _, e := range in {
		if s := strings.ToLower(strings.TrimSpace(e)); s != "" {
			m[s] = true
		}
	}
	return m
}

// diffMembers computes invites, reactivations and disables.
func diffMembers(want []string, users []AppUser) MemberDiff {
	w := lowerAll(want)
	var d MemberDiff
	have := map[string]AppUser{}
	for _, u := range users {
		if u.Email != "" && !u.Probe {
			have[u.Email] = u
		}
	}
	for e := range w {
		u, ok := have[e]
		switch {
		case !ok:
			d.Invite = append(d.Invite, e)
		case u.Status == "disabled":
			d.Reactivate = append(d.Reactivate, e)
		}
	}
	for e, u := range have {
		if !w[e] && u.Status != "disabled" {
			d.Disable = append(d.Disable, e)
		}
	}
	sort.Strings(d.Invite)
	sort.Strings(d.Reactivate)
	sort.Strings(d.Disable)
	return d
}
