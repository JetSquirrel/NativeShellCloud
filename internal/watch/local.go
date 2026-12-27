package watch

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Watch on this machine: the checks, and the requests a local backend
// answers, go into a GreptimeDB here, and GrepDash shows them. Requests are
// OpenTelemetry spans and logs, so GrepDash's Traces and Logs pages read them
// as they are; Dashboard is the page that puts all of it together.

// DefaultGreptime is where GrepDash looks for, and starts, a GreptimeDB.
const DefaultGreptime = "http://localhost:4000"

// ChecksTable holds one row per check of each run.
const ChecksTable = "nshc_watch"

// userAgent is what index.js sends: its requests are checks, not traffic.
const userAgent = "nshc-watch"

// scope marks the spans and logs written here among those of other programs.
const scope = "nshc"

// Dashboard is the Watch dashboard, in GrepDash's HCL.
//
//go:embed dashboard.hcl
var Dashboard string

// Local writes into a GreptimeDB. A nil *Local records nothing.
type Local struct {
	base        *url.URL
	db, app     string
	collections map[string]bool
	warn        func(string)
	warned      sync.Once

	requests chan request
	stop     chan struct{}
	stopped  chan struct{}
	closing  sync.Once
}

type request struct {
	at            time.Time
	took          time.Duration
	method, route string
	status        int
	trace         [16]byte
	span          [8]byte
}

// OpenLocal connects to the GreptimeDB at raw, an address that may name a
// database (?db=name; public without one). app names the service, and
// collections are the ones its routes may name.
func OpenLocal(ctx context.Context, raw, app string, collections []string, warn func(string)) (*Local, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("--greptime takes an address such as %s", DefaultGreptime)
	}
	l := &Local{db: u.Query().Get("db"), app: app, collections: map[string]bool{}, warn: warn,
		requests: make(chan request, 4096), stop: make(chan struct{}), stopped: make(chan struct{})}
	if l.db == "" {
		l.db = "public"
	}
	u.RawQuery, u.Fragment, u.Path = "", "", strings.TrimRight(u.Path, "/")
	l.base = u
	for _, c := range collections {
		l.collections[c] = true
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := l.send(ctx, "GET", "/health", nil, nil); err != nil {
		return nil, fmt.Errorf("no GreptimeDB answers at %s: %w", u.Redacted(), err)
	}
	go l.run()
	return l, nil
}

// String is the address, without a password.
func (l *Local) String() string { return l.base.Redacted() + "  database " + l.db }

// Close writes what is still held, and ends the writer.
func (l *Local) Close() {
	if l == nil {
		return
	}
	l.closing.Do(func() { close(l.stop) })
	<-l.stopped
}

// Record writes one run of the checks against origin.
func (l *Local) Record(ctx context.Context, origin string, at time.Time, r Result) {
	if l == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	l.failed(l.send(ctx, "POST", "/v1/influxdb/write?precision=ms&db="+url.QueryEscape(l.db), nil, []byte(checkLines(l.app, origin, at, r))))
}

// checkLines is a run in InfluxDB's line protocol.
func checkLines(app, origin string, at time.Time, r Result) string {
	tag := strings.NewReplacer(`\`, `\\`, ",", `\,`, "=", `\=`, " ", `\ `, "\r", "", "\n", `\ `)
	str := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", " ")
	if app == "" {
		app = "app"
	}
	if origin == "" {
		origin = "unknown"
	}
	var b strings.Builder
	for _, c := range r.Checks {
		ok := 0
		if c.OK {
			ok = 1
		}
		fmt.Fprintf(&b, "%s,app=%s,origin=%s,check_name=%s ok=%di,ms=%di,got=\"%s\" %d\n",
			ChecksTable, tag.Replace(app), tag.Replace(origin), tag.Replace(c.Name), ok, c.MS, str.Replace(c.Got), at.UnixMilli())
	}
	return b.String()
}

// Handler records what next answers: method, route, status and time. Paths,
// parameters, headers, addresses, bodies and who asked are not recorded.
func (l *Local) Handler(next http.Handler) http.Handler {
	if l == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions || r.UserAgent() == userAgent {
			next.ServeHTTP(w, r)
			return
		}
		q := request{at: time.Now(), method: method(r.Method), route: l.route(r.URL.Path)}
		rand.Read(q.trace[:])
		rand.Read(q.span[:])
		s := &statusWriter{ResponseWriter: w}
		defer func() {
			q.took, q.status = time.Since(q.at), s.status
			p := recover()
			switch {
			case p != nil:
				q.status = 500
			case q.status == 0:
				q.status = 200
			}
			select {
			case l.requests <- q:
			default: // the database is too slow; the app is not held up for it
			}
			if p != nil {
				panic(p)
			}
		}()
		next.ServeHTTP(s, r)
	})
}

func method(m string) string {
	switch m {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE":
		return m
	}
	return "_OTHER"
}

// route is the path with what callers fill in taken out.
func (l *Local) route(path string) string {
	if path == "/" {
		return path
	}
	p := strings.Split(strings.Trim(path, "/"), "/")
	if p[0] != "api" {
		return "/*"
	}
	switch {
	case len(p) == 2 && p[1] == "health":
		return "/api/health"
	case len(p) == 3 && p[1] == "auth":
		switch p[2] {
		case "me", "start", "verify", "signout":
			return "/api/auth/" + p[2]
		}
	case len(p) == 2 && l.collections[p[1]]:
		return "/api/" + p[1]
	case len(p) == 3 && l.collections[p[1]]:
		return "/api/" + p[1] + "/{id}"
	}
	return "/api/*"
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController flush through it.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// run writes the requests in batches, about a second behind.
func (l *Local) run() {
	defer close(l.stopped)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var held []request
	flush := func() {
		if len(held) > 0 {
			l.write(held)
			held = held[:0]
		}
	}
	for {
		select {
		case q := <-l.requests:
			if held = append(held, q); len(held) >= 500 {
				flush()
			}
		case <-tick.C:
			flush()
		case <-l.stop:
			for {
				select {
				case q := <-l.requests:
					held = append(held, q)
				default:
					flush()
					return
				}
			}
		}
	}
}

func (l *Local) write(qs []request) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := map[string]string{"content-type": "application/x-protobuf", "x-greptime-db-name": l.db}
	l.failed(l.send(ctx, "POST", "/v1/otlp/v1/logs", h, encode(l.app, qs, logRecord)))
	h["x-greptime-pipeline-name"] = "greptime_trace_v1"
	l.failed(l.send(ctx, "POST", "/v1/otlp/v1/traces", h, encode(l.app, qs, span)))
}

// failed says once that the database does not take what is written.
func (l *Local) failed(err error) {
	if err != nil && l.warn != nil {
		l.warned.Do(func() { l.warn(fmt.Sprintf("GreptimeDB did not take a record, and some may be missing: %v", err)) })
	}
}

func (l *Local) send(ctx context.Context, method, path string, header map[string]string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(l.base.String(), "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 300))
	_, _ = io.Copy(io.Discard, res.Body)
	if res.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// OTLP in protobuf, the only form GreptimeDB takes: a few messages, written
// by hand rather than with a dependency for them. The numbers are the fields'
// in opentelemetry-proto.

type pb []byte

func (p pb) uint(field int, v uint64) pb {
	return binary.AppendUvarint(binary.AppendUvarint(p, uint64(field)<<3), v)
}
func (p pb) time(field int, t time.Time) pb {
	return binary.LittleEndian.AppendUint64(binary.AppendUvarint(p, uint64(field)<<3|1), uint64(t.UnixNano()))
}
func (p pb) bytes(field int, b []byte) pb {
	return append(binary.AppendUvarint(binary.AppendUvarint(p, uint64(field)<<3|2), uint64(len(b))), b...)
}
func (p pb) text(field int, s string) pb { return p.bytes(field, []byte(s)) }
func (p pb) attr(field int, key, value string) pb {
	return p.bytes(field, pb{}.text(1, key).bytes(2, pb{}.text(1, value)))
}
func (p pb) attrInt(field int, key string, value int) pb {
	return p.bytes(field, pb{}.text(1, key).bytes(2, pb{}.uint(3, uint64(value))))
}
func (p pb) attrs(field int, q request) pb {
	return p.attr(field, "http.request.method", q.method).attr(field, "http.route", q.route).attrInt(field, "http.response.status_code", q.status)
}

// encode is an export request of traces or of logs: the two nest alike.
func encode(app string, qs []request, item func(request) pb) []byte {
	in := pb{}.bytes(1, pb{}.text(1, scope))
	for _, q := range qs {
		in = in.bytes(2, item(q))
	}
	return pb{}.bytes(1, pb{}.bytes(1, pb{}.attr(1, "service.name", app)).bytes(2, in))
}

func span(q request) pb {
	const server, statusError = 2, 2
	p := pb{}.bytes(1, q.trace[:]).bytes(2, q.span[:]).text(5, q.method+" "+q.route).uint(6, server).
		time(7, q.at).time(8, q.at.Add(q.took)).attrs(9, q)
	var status pb // unset: OpenTelemetry leaves a server's 4xx to the caller
	if q.status >= 500 {
		status = status.uint(3, statusError)
	}
	return p.bytes(15, status)
}

func logRecord(q request) pb {
	severity, name := uint64(9), "INFO"
	switch {
	case q.status >= 500:
		severity, name = 17, "ERROR"
	case q.status >= 400:
		severity, name = 13, "WARN"
	}
	end := q.at.Add(q.took)
	return pb{}.time(1, end).uint(2, severity).text(3, name).
		bytes(5, pb{}.text(1, fmt.Sprintf("%s %s %d %d ms", q.method, q.route, q.status, q.took.Milliseconds()))).
		attrs(6, q).bytes(9, q.trace[:]).bytes(10, q.span[:]).time(11, end)
}
