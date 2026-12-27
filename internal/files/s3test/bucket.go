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
	b := &Bucket{creds: c, region: region, m: map[string][]byte{}, types: map[string]string{}}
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
	region   string
	creds    aws.Credentials
	now      func() time.Time
	mu       sync.Mutex
	m        map[string][]byte
	types    map[string]string
	pages    int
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
	at := b.now()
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
	// The key is <storage>/<id>; whatever is before it is the bucket.
	key := ""
	if f := strings.Split(r.URL.Path, "/"); f[len(f)-1] != "" {
		key = strings.Join(f[len(f)-2:], "/")
	}
	body, _ := io.ReadAll(r.Body)
	have, ok := b.m[key]
	switch {
	case r.Method == "PUT":
		sum := sha256.Sum256(body)
		got := hex.EncodeToString(sum[:])
		if d := r.Header.Get(hdrDigest); d != "" && d != unsigned && d != got {
			b.refuse(w, 400, "XAmzContentSHA256Mismatch")
		} else if d := r.Header.Get(hdrSHA); d != "" && d != b64(got) {
			b.refuse(w, 400, "BadDigest")
		} else if ok && r.Header.Get("If-None-Match") == "*" {
			b.refuse(w, 412, "PreconditionFailed")
		} else {
			b.m[key], b.types[key] = body, r.Header.Get("Content-Type")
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
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(have))
	}
}
