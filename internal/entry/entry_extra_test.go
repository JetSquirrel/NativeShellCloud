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
func (s *stubBackend) Mail(context.Context) (backend.MailState, error) {
	return backend.MailState{}, nil
}
func (s *stubBackend) Take(context.Context, string, int64, int64, int) (bool, error) {
	return true, nil
}
func (s *stubBackend) Release(context.Context, ...string) error { return nil }
func (s *stubBackend) IssueCode(context.Context, string, string, string, int64, int64, int64) (bool, error) {
	return true, nil
}
func (s *stubBackend) UseCode(context.Context, string, string, int64, int) (bool, error) {
	return true, nil
}
func (s *stubBackend) RecordMail(context.Context, bool, int64) error                     { return nil }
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

	// An end the app has left answers nothing but its health, token or not:
	// not reads, not sign-in, not a file by its address.
	h.o.Storages = []*model.Collection{{Name: "photos", Storage: &model.Storage{}}}
	for _, route := range []string{"GET /api/todos", "GET /api/auth/me", "POST /api/auth/start", "POST /api/auth/verify", "POST /api/auth/signout",
		"POST /api/session", "PATCH /api/todos/1", "GET /api/photos/1/content", "GET /api/photos/1/url"} {
		method, path, _ := strings.Cut(route, " ")
		for _, token := range []string{"", "Bearer " + strings.Repeat("a", 43)} {
			r := httptest.NewRequest(method, path, strings.NewReader(`{"email":"a@x.io","code":"123456"}`))
			r.Header.Set("Authorization", token)
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != 409 || !strings.Contains(rec.Body.String(), `"error":"moved"`) || !strings.Contains(rec.Body.String(), `"location":"https://new.example"`) {
				t.Errorf("%s when moved: %d %q", route, rec.Code, rec.Body.String())
			}
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"write_state":"moved"`) || !strings.Contains(rec.Body.String(), `"mail":{"state":"not_configured"}`) {
		t.Errorf("health when moved: %d %q", rec.Code, rec.Body.String())
	}
	h.o.Storages, b.state = nil, backend.StateOpen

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

func TestCaller(t *testing.T) {
	for _, tc := range []struct{ header, value, remote, want string }{
		{"", "", "203.0.113.7:4711", "203.0.113.7"},
		{"", "", "203.0.113.7", "203.0.113.7"}, // Lambda gives no port
		{"", "", "[2001:db8:1:2:aaaa::1]:4711", "2001:db8:1:2::/64"},
		{"", "", "[::ffff:203.0.113.7]:4711", "203.0.113.7"},
		{"", "", "127.0.0.1:4711", ""},
		{"", "", "172.17.0.1:4711", ""}, // a container's port: everyone comes from here
		{"", "198.51.100.1", "203.0.113.7:4711", "203.0.113.7"},
		{"CloudFront-Viewer-Address", "198.51.100.1:46532", "203.0.113.7", "198.51.100.1"},
		{"CloudFront-Viewer-Address", "2001:db8:1:2:3:4:5:6:46532", "203.0.113.7", "2001:db8:1:2::/64"},
		{"X-Forwarded-For", "192.0.2.9, 198.51.100.1", "10.0.0.2:80", "198.51.100.1"},
		{"X-Forwarded-For", "", "203.0.113.7:80", "203.0.113.7"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		if tc.value != "" {
			r.Header.Set("CloudFront-Viewer-Address", tc.value)
			r.Header.Set("X-Forwarded-For", tc.value)
		}
		if got := (&Handler{o: Options{ClientIPHeader: tc.header}}).caller(r); got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
	}
}
