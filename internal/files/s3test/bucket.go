// Package s3test is an S3 service for tests.
package s3test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"nshc/internal/files"
)

const (
	unsigned  = "UNSIGNED-PAYLOAD"
	hdrSHA    = "X-Amz-Checksum-Sha256"
	hdrDigest = "X-Amz-Content-Sha256"
)

func b64(hexSum string) string {
	b, _ := hex.DecodeString(hexSum)
	return base64.StdEncoding.EncodeToString(b)
}

func noDoubleEscape(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }

// New starts the service, with one empty bucket named bkt, and returns a
// store on it.
func New() (*files.S3, *Bucket, func()) {
	return Start("ap-east-1", aws.Credentials{AccessKeyID: "AKID", SecretAccessKey: "secret", SessionToken: "session-token"})
}

// Start is New in region, for the holder of c.
func Start(region string, c aws.Credentials) (*files.S3, *Bucket, func()) {
	b := &Bucket{creds: c, region: region, m: map[string][]byte{}, types: map[string]string{}, at: map[string]time.Time{}}
	at := time.Now()
	b.now = func() time.Time { return at }
	srv := httptest.NewServer(b)
	s := &files.S3{Endpoint: srv.URL + "/bkt", Region: region, Now: b.now,
		Creds: credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, c.SessionToken)}
	return s, b, srv.Close
}

// Bucket is an S3 service of one bucket. It signs every request again with
// the same key and refuses one whose signature differs, and holds a presigned
// request to the headers it was signed with.
type Bucket struct {
	// Unlisted makes a missing key answer 403, as S3 does to a signer that
	// may not list the bucket: the entry's role on AWS.
	Unlisted bool
	// Unconditional makes it ignore If-Match and If-None-Match, as some
	// services that speak the S3 API do.
	Unconditional bool
	// Fail, when set, is asked before each request is served, with its method
	// and key, and after it. A status other than 0 is the answer then: before,
	// the request does nothing; after, it was done and the answer got lost.
	Fail   func(method, key string, after bool) int
	region string
	creds  aws.Credentials
	now    func() time.Time
	mu     sync.Mutex
	m      map[string][]byte
	types  map[string]string
	at     map[string]time.Time
	ahead  time.Duration
	pages  int
}

// Pass lets time go by for the service.
func (b *Bucket) Pass(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ahead += d
}

// Get returns the object at key as it is stored, nil when there is none.
func (b *Bucket) Get(key string) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.m[key]
}

func etag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// Pages is how many pages of a list were read.
func (b *Bucket) Pages() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pages
}

func (b *Bucket) refuse(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
}

func (b *Bucket) signed(r *http.Request) bool {
	q := r.URL.Query()
	names, sig, pre := q.Get("X-Amz-SignedHeaders"), q.Get("X-Amz-Signature"), true
	if sig == "" {
		pre = false
		for _, f := range strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 "), ", ") {
			k, v, _ := strings.Cut(f, "=")
			switch k {
			case "SignedHeaders":
				names = v
			case "Signature":
				sig = v
			}
		}
	}
	u := *r.URL
	u.Scheme, u.Host = "http", r.Host
	// The time the request says it was signed at: a client may have a clock
	// of its own.
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil {
		at = b.now()
	}
	if pre {
		at, _ = time.Parse("20060102T150405Z", q.Get("X-Amz-Date"))
		for _, k := range []string{"X-Amz-Algorithm", "X-Amz-Credential", "X-Amz-Date", "X-Amz-SignedHeaders", "X-Amz-Signature", "X-Amz-Security-Token"} {
			q.Del(k)
		}
		u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
	}
	c, _ := http.NewRequest(r.Method, u.String(), nil)
	for _, n := range strings.Split(names, ";") {
		switch n {
		case "host":
		case "content-length":
			c.ContentLength = r.ContentLength
		default:
			if !strings.HasPrefix(n, "x-amz-date") && n != "x-amz-security-token" {
				c.Header.Set(n, r.Header.Get(n))
			}
		}
	}
	s := v4.NewSigner(noDoubleEscape, func(o *v4.SignerOptions) { o.DisableHeaderHoisting = true })
	if pre {
		addr, _, err := s.PresignHTTP(r.Context(), b.creds, c, unsigned, "s3", b.region, at)
		return err == nil && strings.Contains(addr, "X-Amz-Signature="+sig)
	}
	if err := s.SignHTTP(r.Context(), b.creds, c, r.Header.Get(hdrDigest), "s3", b.region, at); err != nil {
		return false
	}
	return strings.HasSuffix(c.Header.Get("Authorization"), "Signature="+sig)
}

func (b *Bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.signed(r) {
		b.refuse(w, 403, "SignatureDoesNotMatch")
		return
	}
	// The path is /<bucket>/<key>.
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	body, _ := io.ReadAll(r.Body)
	if b.Fail != nil {
		if code := b.Fail(r.Method, key, false); code != 0 {
			b.refuse(w, code, "InternalError")
			return
		}
		rec := httptest.NewRecorder()
		b.serve(rec, r, key, body)
		if code := b.Fail(r.Method, key, true); code != 0 {
			b.refuse(w, code, "InternalError")
			return
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		return
	}
	b.serve(w, r, key, body)
}

func (b *Bucket) serve(w http.ResponseWriter, r *http.Request, key string, body []byte) {
	have, ok := b.m[key]
	now := b.now().Add(b.ahead).UTC()
	w.Header().Set("Date", now.Format(http.TimeFormat))
	switch {
	case r.Method == "PUT":
		sum := sha256.Sum256(body)
		got := hex.EncodeToString(sum[:])
		if d := r.Header.Get(hdrDigest); d != "" && d != unsigned && d != got {
			b.refuse(w, 400, "XAmzContentSHA256Mismatch")
		} else if d := r.Header.Get(hdrSHA); d != "" && d != b64(got) {
			b.refuse(w, 400, "BadDigest")
		} else if ok && r.Header.Get("If-None-Match") == "*" && !b.Unconditional {
			b.refuse(w, 412, "PreconditionFailed")
		} else if m := r.Header.Get("If-Match"); m != "" && !ok && !b.Unconditional {
			b.refuse(w, 404, "NoSuchKey")
		} else if m != "" && m != etag(have) && !b.Unconditional {
			b.refuse(w, 412, "PreconditionFailed")
		} else {
			b.m[key], b.types[key], b.at[key] = body, r.Header.Get("Content-Type"), now
			w.Header().Set("ETag", etag(body))
		}
	case r.Method == "GET" && key == "":
		keys := []string{}
		for k := range b.m {
			if k > r.URL.Query().Get("continuation-token") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		b.pages++
		more := len(keys) > 1 // one a page
		if more {
			keys = keys[:1]
		}
		fmt.Fprintf(w, "<ListBucketResult><IsTruncated>%v</IsTruncated>", more)
		for _, k := range keys {
			fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", k, len(b.m[k]))
			if more {
				fmt.Fprintf(w, "<NextContinuationToken>%s</NextContinuationToken>", k)
			}
		}
		fmt.Fprint(w, "</ListBucketResult>")
	case r.Method == "DELETE":
		delete(b.m, key)
		w.WriteHeader(204)
	case !ok && b.Unlisted:
		b.refuse(w, 403, "AccessDenied")
	case !ok:
		b.refuse(w, 404, "NoSuchKey")
	default:
		w.Header().Set("Content-Type", b.types[key])
		w.Header().Set("Content-Disposition", r.URL.Query().Get("response-content-disposition"))
		w.Header().Set("ETag", etag(have))
		http.ServeContent(w, r, "", b.at[key], bytes.NewReader(have))
	}
}
