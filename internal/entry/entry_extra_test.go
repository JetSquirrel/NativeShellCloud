package entry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"nshc/internal/backend"
	"nshc/internal/model"
)

type stubBackend struct {
	state string
	moved string
}

func (s *stubBackend) Kind() string                                   { return "aws" }
func (s *stubBackend) Apply(context.Context, string) error            { return nil }
func (s *stubBackend) Evolve(context.Context, *model.App) error       { return nil }
func (s *stubBackend) State(context.Context) (string, string, error)  { return s.state, s.moved, nil }
func (s *stubBackend) SetState(context.Context, string, string) error { return nil }
func (s *stubBackend) ProveGate(context.Context) error                { return nil }
func (s *stubBackend) PlanMembers(context.Context, []string) (backend.MemberDiff, error) {
	return backend.MemberDiff{}, nil
}
func (s *stubBackend) ApplyMembers(context.Context, backend.MemberDiff) error { return nil }
func (s *stubBackend) AddProbe(context.Context, *backend.Identity) error      { return nil }
func (s *stubBackend) RemoveProbes(context.Context) (int, error)              { return 0, nil }
func (s *stubBackend) Export(context.Context) (*backend.Snapshot, error) {
	return &backend.Snapshot{}, nil
}
func (s *stubBackend) Import(context.Context, *backend.Snapshot) error { return nil }
func (s *stubBackend) API() backend.API                                { return nil }
func (s *stubBackend) Close() error                                    { return nil }
func (s *stubBackend) CanSignIn(context.Context, string) (bool, error) { return true, nil }
func (s *stubBackend) IssueCode(context.Context, string, string, int64, int64, int64, int) (bool, error) {
	return true, nil
}
func (s *stubBackend) UseCode(context.Context, string, string, int64, int) (bool, error) {
	return true, nil
}
func (s *stubBackend) CreateSession(context.Context, string, string, int64, int64) error { return nil }
func (s *stubBackend) SessionEmail(context.Context, string, int64) (string, bool, error) {
	return "a@x.io", true, nil
}
func (s *stubBackend) DeleteSession(context.Context, string) error                { return nil }
func (s *stubBackend) Sessions(context.Context, int64) ([]backend.Session, error) { return nil, nil }
func (s *stubBackend) AddSessions(context.Context, []backend.Session) error       { return nil }

func TestEntryParityAndValidation(t *testing.T) {
	b := &stubBackend{state: backend.StateMoved, moved: "https://new.example"}
	site := fstest.MapFS{"index.html": {Data: []byte("<h1>old</h1>")}}
	h, err := New(b, Options{Site: site})
	if err != nil {
		t.Fatal(err)
	}

	// Moved state takes precedence over static site on /.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https://new.example") {
		t.Fatalf("GET / when moved: %d %q", rec.Code, rec.Body.String())
	}

	// /api/health/ with trailing slash is not the unauthenticated health endpoint.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/health/: got %d, want 401", rec.Code)
	}

	authedReq := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 43))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// 4-segment path returns 404.
	if w := authedReq(http.MethodGet, "/api/todos/123/extra", ""); w.Code != http.StatusNotFound {
		t.Fatalf("GET /api/todos/123/extra: got %d, want 404", w.Code)
	}

	// POST with invalid JSON or null fields returns 400.
	if w := authedReq(http.MethodPost, "/api/todos", "{bad"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "body must be an object") {
		t.Fatalf("POST bad json: %d %q", w.Code, w.Body.String())
	}
	if w := authedReq(http.MethodPost, "/api/todos", `{"request_id":"r1","fields":null}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "body must be an object") {
		t.Fatalf("POST null fields: %d %q", w.Code, w.Body.String())
	}
}
