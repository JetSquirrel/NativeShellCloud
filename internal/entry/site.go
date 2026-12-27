package entry

import (
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

// Static site: what the entry serves outside /api. The rules are those of
// Cloudflare Workers static assets with default settings, so a site answers
// the same on both clouds (docs/protocol.md, "Site"):
//
//	/            index.html
//	/dir/        dir/index.html
//	/dir         307 to /dir/ when dir/index.html exists
//	/page        page.html
//	/page.html   307 to /page
//	/a/b.css     the file
//	anything else: the nearest 404.html up the tree with status 404
//
// Files and directories whose name starts with a dot are never served.

// Types the Go runtime does not know on a machine without /etc/mime.types,
// such as a Lambda.
var siteTypes = map[string]string{
	".ico": "image/x-icon", ".woff": "font/woff", ".woff2": "font/woff2", ".txt": "text/plain; charset=utf-8",
	".webmanifest": "application/manifest+json", ".map": "application/json", ".xml": "application/xml",
	// Not left to the host's table, which differs between a Mac and a container.
	".sh": "text/x-sh; charset=utf-8",
}

// ServeSiteFile answers r with a file of the site (or the redirect to its
// canonical address) and reports whether it did.
func ServeSiteFile(site fs.FS, w http.ResponseWriter, r *http.Request) bool {
	return serveSite(site, w, r)
}

// SiteHandler serves the site alone: a file, or else the nearest 404 page.
func SiteHandler(site fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveSite(site, w, r) || serveNotFound(site, w, r) {
			return
		}
		http.NotFound(w, r)
	})
}

func isFile(site fs.FS, name string) bool {
	st, err := fs.Stat(site, name)
	return err == nil && st.Mode().IsRegular()
}

// serveSite answers r from the site and reports whether it did. A request
// it does not answer has no file; the caller decides what a miss looks like.
func serveSite(site fs.FS, w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	p := path.Clean("/" + r.URL.Path)
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") {
			return false
		}
	}
	slash := strings.HasSuffix(r.URL.Path, "/")
	name := strings.TrimPrefix(p, "/")
	redirect := func(to string) bool {
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusTemporaryRedirect)
		return true
	}
	switch {
	case name == "":
		name = "index.html"
	case slash:
		name += "/index.html"
	case name == "index.html":
		return redirect("/")
	case strings.HasSuffix(name, "/index.html") && isFile(site, name):
		return redirect("/" + strings.TrimSuffix(name, "index.html"))
	case strings.HasSuffix(name, ".html") && isFile(site, name):
		return redirect("/" + strings.TrimSuffix(name, ".html"))
	case isFile(site, name):
	case isFile(site, name+".html"):
		name += ".html"
	case isFile(site, name+"/index.html"):
		return redirect(p + "/")
	default:
		return false
	}
	return sendFile(site, w, r, name, http.StatusOK)
}

func hasDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// serveNotFound answers with the nearest 404.html above the requested path,
// and reports whether there was one.
func serveNotFound(site fs.FS, w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	p := path.Clean("/" + r.URL.Path)
	dir := p
	if !strings.HasSuffix(r.URL.Path, "/") {
		dir = path.Dir(p)
	}
	for {
		if !hasDotSegment(dir) {
			name := strings.TrimPrefix(path.Join(dir, "404.html"), "/")
			if isFile(site, name) {
				return sendFile(site, w, r, name, http.StatusNotFound)
			}
		}
		if dir == "/" {
			return false
		}
		dir = path.Dir(dir)
	}
}

func sendFile(site fs.FS, w http.ResponseWriter, r *http.Request, name string, status int) bool {
	if !isFile(site, name) {
		return false
	}
	f, err := site.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	ext := strings.ToLower(path.Ext(name))
	ctype := siteTypes[ext]
	if ctype == "" {
		ctype = mime.TypeByExtension(ext)
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// A deploy replaces files under the same names, so every use is revalidated.
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	rs, seekable := f.(io.ReadSeeker)
	if status != http.StatusOK || !seekable {
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, f)
		}
		return true
	}
	var mod time.Time
	if st, err := f.Stat(); err == nil {
		mod = st.ModTime()
	}
	http.ServeContent(w, r, "", mod, rs) // Content-Type is already set, so the name is not used
	return true
}
