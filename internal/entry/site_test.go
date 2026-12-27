package entry

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// The rules are the ones Cloudflare applies to a Worker's static assets by
// default, so the same site answers the same on both clouds.
func TestSiteRules(t *testing.T) {
	site := fstest.MapFS{
		"index.html":        {Data: []byte("home")},
		"about.html":        {Data: []byte("about")},
		"zh-CN/index.html":  {Data: []byte("首页")},
		"assets/site.css":   {Data: []byte("body{}")},
		"assets/font.woff2": {Data: []byte{0, 1, 2}},
		"404.html":          {Data: []byte("lost")},
		"zh-CN/404.html":    {Data: []byte("找不到")},
		".env":              {Data: []byte("SECRET=1")},
		".git/config":       {Data: []byte("x")},
		".hidden/404.html":  {Data: []byte("secret-404")},
	}
	get := func(method, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, target, nil)
		if !serveSite(site, w, r) && !serveNotFound(site, w, r) {
			http.NotFound(w, r)
		}
		return w
	}
	for _, c := range []struct {
		target, body, ctype string
		status              int
		location            string
	}{
		{"/", "home", "text/html", 200, ""},
		{"/index.html", "", "", 307, "/"},
		{"/about", "about", "text/html", 200, ""},
		{"/about.html", "", "", 307, "/about"},
		{"/about?x=1", "about", "text/html", 200, ""},
		{"/zh-CN/", "首页", "text/html", 200, ""},
		{"/zh-CN", "", "", 307, "/zh-CN/"},
		{"/zh-CN?x=1", "", "", 307, "/zh-CN/?x=1"},
		{"/zh-CN/index.html", "", "", 307, "/zh-CN/"},
		{"/assets/site.css", "body{}", "text/css", 200, ""},
		{"/assets/font.woff2", "\x00\x01\x02", "font/woff2", 200, ""},
		{"/assets/../index.html", "", "", 307, "/"},
		{"/nope", "lost", "text/html", 404, ""},
		{"/assets/nope.css", "lost", "text/html", 404, ""},
		{"/zh-CN/nope", "找不到", "text/html", 404, ""},
		{"/.env", "lost", "text/html", 404, ""},
		{"/.git/config", "lost", "text/html", 404, ""},
		{"/.hidden/anything", "lost", "text/html", 404, ""},
		{"/assets/", "lost", "text/html", 404, ""}, // no directory listing
	} {
		w := get("GET", c.target)
		if w.Code != c.status || w.Body.String() != c.body && c.status != 307 || !strings.HasPrefix(w.Header().Get("Content-Type"), c.ctype) || w.Header().Get("Location") != c.location {
			t.Errorf("GET %s: %d %q type %q location %q; want %d %q %q %q", c.target, w.Code, w.Body.String(),
				w.Header().Get("Content-Type"), w.Header().Get("Location"), c.status, c.body, c.ctype, c.location)
		}
	}
	if w := get("HEAD", "/"); w.Code != 200 || w.Body.Len() != 0 {
		t.Errorf("HEAD /: %d with %d bytes", w.Code, w.Body.Len())
	}
	if w := get("POST", "/"); w.Code != 404 {
		t.Errorf("POST /: %d, want 404", w.Code)
	}
	if w := get("GET", "/"); w.Header().Get("Cache-Control") == "" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers of /: %v", w.Header())
	}
}
