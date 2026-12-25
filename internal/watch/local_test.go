package watch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// What is recorded says how the app does, and nothing of who used it.
func TestLocalRecords(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got[r.URL.Path] += string(b)
		if name := r.Header.Get("x-greptime-db-name") + r.URL.Query().Get("db"); r.URL.Path != "/health" && name != "mine" {
			t.Errorf("%s wrote into database %q", r.URL.Path, name)
		}
	}))
	defer db.Close()
	l, err := OpenLocal(context.Background(), db.URL+"/?db=mine", "todo", []string{"todos"}, func(s string) { t.Error(s) })
	if err != nil {
		t.Fatal(err)
	}
	app := l.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/todos":
			io.WriteString(w, "[]") // no WriteHeader: 200
		case "/api/todos/private-id":
			w.WriteHeader(500)
		case "/api/broken":
			panic(http.ErrAbortHandler)
		default:
			w.WriteHeader(404)
		}
	}))
	ask := func(method, target, agent string) {
		defer func() { recover() }()
		r := httptest.NewRequest(method, target, strings.NewReader("private-body"))
		r.Header.Set("authorization", "Bearer private-token")
		r.Header.Set("user-agent", agent)
		app.ServeHTTP(httptest.NewRecorder(), r)
	}
	ask("GET", "/api/todos?email=private-query", "app")
	ask("PATCH", "/api/todos/private-id", "app")
	ask("GET", "/private-page", "app")
	ask("GET", "/api/broken", "app")
	ask("DELETE", "/api/todos", userAgent) // a check is not traffic
	ask("OPTIONS", "/api/todos", "app")
	l.Record(context.Background(), "http://127.0.0.1:8787", time.UnixMilli(1700000000000), Result{Checks: []Check{{Name: "home, page", MS: 7, Got: `no "answer"`}}})
	l.Close()
	l.Close()

	if want := `nshc_watch,app=todo,origin=http://127.0.0.1:8787,check_name=home\,\ page ok=0i,ms=7i,got="no \"answer\"" 1700000000000` + "\n"; got["/v1/influxdb/write"] != want {
		t.Errorf("checks:\n%s\nwant\n%s", got["/v1/influxdb/write"], want)
	}
	for _, path := range []string{"/v1/otlp/v1/traces", "/v1/otlp/v1/logs"} {
		for _, want := range []string{"GET /api/todos", "PATCH /api/todos/{id}", "GET /*", "GET /api/*"} {
			if !strings.Contains(got[path], want) {
				t.Errorf("%s lacks %q", path, want)
			}
		}
		for _, no := range []string{"private", "DELETE", "OPTIONS"} {
			if strings.Contains(got[path], no) {
				t.Errorf("%s holds %q", path, no)
			}
		}
	}
	for _, want := range []string{"GET /api/todos 200", "PATCH /api/todos/{id} 500", "GET /* 404", "GET /api/* 500"} {
		if !strings.Contains(got["/v1/otlp/v1/logs"], want) {
			t.Errorf("logs lack %q", want)
		}
	}
}

// Without a database the app is served all the same.
func TestLocalAbsent(t *testing.T) {
	if _, err := OpenLocal(context.Background(), "http://127.0.0.1:1", "todo", nil, nil); err == nil {
		t.Error("connected to nothing")
	}
	if _, err := OpenLocal(context.Background(), "localhost:4000", "todo", nil, nil); err == nil {
		t.Error("took an address without a scheme")
	}
	var l *Local
	w := httptest.NewRecorder()
	l.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	l.Record(context.Background(), "", time.Now(), Result{})
	l.Close()
	if w.Code != 204 {
		t.Errorf("HTTP %d", w.Code)
	}
}
