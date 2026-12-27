package conformance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"

	"nshc/internal/model"
)

type blob struct {
	status int
	head   http.Header
	body   []byte
	err    error
}

func (b blob) String() string {
	if b.err != nil {
		return b.err.Error()
	}
	return fmt.Sprintf("HTTP %d %s, %d bytes", b.status, b.head.Get("Content-Type"), len(b.body))
}

// raw sends bytes to an address the entry gave, which may be on the entry
// (own, relative) or on the cloud's file service.
func (r *run) raw(method, addr string, body []byte, headers map[string]string) blob {
	if strings.HasPrefix(addr, "/") {
		addr = strings.TrimRight(r.o.Origin, "/") + addr
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.ctx, method, addr, rd)
	if err != nil {
		return blob{err: err}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := r.client.Do(req)
	if err != nil {
		return blob{err: err}
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return blob{status: res.StatusCode, head: res.Header, body: b, err: err}
}

// files uploads one small file as the member, reads it and deletes it.
func (r *run) files(c *model.Collection, token string) {
	path := "/api/" + c.Name
	content := []byte("nshc conformance " + random(8))
	if int64(len(content)) > c.Storage.MaxSize {
		content = content[:c.Storage.MaxSize]
	}
	sum := sha256.Sum256(content)
	typ := "application/octet-stream"
	if len(c.Storage.Types) > 0 {
		typ = strings.Replace(c.Storage.Types[0], "/*", "/x-nshc", 1)
	}
	name := "conformance é'()" + random(2) + ".bin"
	with := func(change map[string]any) map[string]any {
		f := map[string]any{"name": name, "type": typ, "size": len(content), "sha256": hex.EncodeToString(sum[:])}
		for k, v := range change {
			f[k] = v
		}
		return map[string]any{"request_id": "conformance-" + random(8), "fields": f}
	}
	refused := []map[string]any{
		{"size": 0}, {"size": c.Storage.MaxSize + 1}, {"size": 1.5}, {"size": "12"}, {"sha256": "abc"},
		{"type": "Not A Type"}, {"name": ""}, {"ready": true}, {"owner_id": "x"},
	}
	if len(c.Storage.Types) > 0 {
		refused = append(refused, map[string]any{"type": "x-nshc-other/none"})
	}
	bad := answer{}
	for _, f := range refused {
		if bad = r.call("POST", path, with(f), token); !bad.is(400, "invalid") {
			bad.raw = fmt.Sprintf("%v: %s", f, bad.raw)
			break
		}
	}
	r.check("a file the storage does not take is 400 invalid", bad.is(400, "invalid"), bad)

	made := with(nil)
	a := r.call("POST", path, made, token)
	id, _ := a.body["id"].(string)
	up, _ := a.body["upload"].(map[string]any)
	addr, _ := up["url"].(string)
	_, owner := a.body["owner_id"]
	_, ready := a.body["ready"]
	if !r.check("create of a file answers 201 with its description and where to upload it",
		a.err == nil && a.status == 201 && uuidRe.MatchString(id) && a.body["size"] == float64(len(content)) && addr != "" && !owner && !ready, a) {
		return
	}
	removed := false
	defer func() {
		if !removed {
			r.call("DELETE", path+"/"+id, nil, token)
		}
	}()
	listed := func() (bool, answer) {
		a := r.call("GET", path+"?limit=500", nil, token)
		items, _ := a.body["items"].([]any)
		for _, it := range items {
			if m, _ := it.(map[string]any); m["id"] == id {
				return true, a
			}
		}
		return false, a
	}
	in, a := listed()
	r.check("a file is not listed before its content is there", a.status == 200 && !in, a)
	a = r.call("GET", path+"/"+id+"/url", nil, token)
	r.check("and has no address to read", a.is(404, "not_found_or_forbidden"), a)
	a = r.call("POST", path+"/"+id+"/ready", nil, token)
	r.check("ready before the upload is 409 not_uploaded", a.is(409, "not_uploaded"), a)

	headers := map[string]string{}
	given, _ := up["headers"].(map[string]any)
	for k, v := range given {
		headers[k] = fmt.Sprint(v)
	}
	own := strings.HasPrefix(addr, "/")
	if own {
		b := r.raw("PUT", addr, content, headers)
		r.check("an upload to the entry without a token is 401", b.err == nil && b.status == 401, b)
		headers["Authorization"] = "Bearer " + token
	}
	other := bytes.Repeat([]byte("x"), len(content))
	b := r.raw("PUT", addr, other, headers)
	r.check("content other than announced is refused", b.err == nil && b.status >= 400 && b.status < 500, b)
	b = r.raw("PUT", addr, append(bytes.Clone(content), 'x'), headers)
	r.check("content longer than announced is refused", b.err == nil && b.status >= 400 && b.status < 500, b)
	b = r.raw("PUT", addr, content, headers)
	r.check("the announced content is taken", b.err == nil && b.status/100 == 2, b)
	a = r.call("POST", path+"/"+id+"/ready", nil, token)
	if !r.check("ready answers 200 with the file", a.err == nil && a.status == 200 && a.body["id"] == id && a.body["size"] == float64(len(content)), a) {
		return
	}
	a = r.call("POST", path+"/"+id+"/ready", nil, token)
	r.check("ready again is 200", a.err == nil && a.status == 200 && a.body["id"] == id, a)
	in, a = listed()
	r.check("the file is listed", a.status == 200 && in, a)
	a = r.call("POST", path, made, token)
	r.check("the same create again returns the file and no upload", a.status == 201 && a.body["id"] == id && a.body["upload"] == nil, a)
	a = r.call("PATCH", path+"/"+id, map[string]any{"name": "other"}, token)
	r.check("a file cannot be changed", a.is(405, "method_not_allowed"), a)

	a = r.call("GET", path+"/"+id+"/url", nil, token)
	read, _ := a.body["url"].(string)
	exp, _ := a.body["expires_at"].(float64)
	if !r.check("url answers {url, expires_at}", a.err == nil && a.status == 200 && read != "" && exp > 0, a) {
		return
	}
	b = r.raw("GET", read, nil, nil)
	r.check("the address reads the content without a token, with its type and name",
		b.err == nil && b.status == 200 && bytes.Equal(b.body, content) && b.head.Get("Content-Type") == typ &&
			strings.Contains(b.head.Get("Content-Disposition"), "filename*=UTF-8''conformance%20%C3%A9%27%28%29"), fmt.Sprint(b, b.head))
	if own {
		r.check("content on the entry's own origin cannot run as a page",
			strings.Contains(b.head.Get("Content-Security-Policy"), "sandbox") && b.head.Get("X-Content-Type-Options") == "nosniff", b.head)
	}
	b = r.raw("GET", read, nil, map[string]string{"Range": "bytes=2-5"})
	r.check("a range answers 206 with that part", b.err == nil && b.status == 206 && bytes.Equal(b.body, content[2:6]), b)
	b = r.raw("GET", read, nil, map[string]string{"Range": "bytes=-3"})
	r.check("a range from the end answers 206 with that part", b.err == nil && b.status == 206 && bytes.Equal(b.body, content[len(content)-3:]), b)
	b = r.raw("GET", strings.Replace(read, id, "00000000-0000-4000-8000-000000000000", 1), nil, nil)
	r.check("an address changed to name another file is 403", b.err == nil && b.status == 403, b)

	a = r.call("DELETE", path+"/"+id, nil, token)
	removed = r.check("delete of a file answers 200 {ok}", a.err == nil && a.status == 200 && a.body["ok"] == true, a)
	b = r.raw("GET", read, nil, nil)
	// S3 answers 403 for what is not there to a signer that may not list the
	// bucket, and the entry may not.
	r.check("its content is gone from an address given before", b.err == nil && (b.status == 404 || !own && b.status == 403), b)
}
