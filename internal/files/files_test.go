package files_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials"

	. "nshc/internal/files"
	"nshc/internal/files/s3test"
)

func info(content string) Info {
	sum := sha256.Sum256([]byte(content))
	return Info{Name: "a b.txt", Type: "text/plain", Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}
}

const (
	k1 = "photos/00000000-0000-4000-8000-000000000001"
	k2 = "photos/00000000-0000-4000-8000-000000000002"
)

// contract is what every store does.
func contract(t *testing.T, s Store) {
	t.Helper()
	ctx, in := context.Background(), info("hello")
	put := func(key, content string, in Info) error { return s.Put(ctx, key, in, strings.NewReader(content)) }
	if err := s.Check(ctx, k1, in); !errors.Is(err, ErrNotFound) {
		t.Errorf("check before put: %v", err)
	}
	if _, _, err := s.Open(ctx, k1); !errors.Is(err, ErrNotFound) {
		t.Errorf("open before put: %v", err)
	}
	if err := put(k1, "jello", in); !errors.Is(err, ErrMismatch) {
		t.Errorf("other content: %v", err)
	}
	if err := s.Check(ctx, k1, in); !errors.Is(err, ErrNotFound) {
		t.Errorf("content that did not match was kept: %v", err)
	}
	if err := put(k1, "hello", in); err != nil {
		t.Fatal(err)
	}
	if err := put(k1, "hello", in); !errors.Is(err, ErrExists) {
		t.Errorf("second put: %v", err)
	}
	if err := s.Check(ctx, k1, in); err != nil {
		t.Error(err)
	}
	if err := s.Check(ctx, k1, info("hello!")); !errors.Is(err, ErrMismatch) {
		t.Errorf("check of another size: %v", err)
	}
	r, n, err := s.Open(ctx, k1)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	r.Close()
	if string(b) != "hello" || n != 5 {
		t.Errorf("read %q, %d", b, n)
	}
	if err := put(k2, "second", info("second")); err != nil {
		t.Fatal(err)
	}
	if all, err := s.List(ctx); err != nil || len(all) != 2 || all[k1] != 5 || all[k2] != 6 {
		t.Errorf("list: %v %v", all, err)
	}
	for range 2 {
		if err := s.Delete(ctx, k1); err != nil {
			t.Errorf("delete: %v", err)
		}
	}
	if all, _ := s.List(ctx); len(all) != 1 {
		t.Errorf("after delete: %v", all)
	}
	for _, key := range []string{"../x", "photos/../../etc/passwd", "photos", "photos/x", ".secret", k1 + "/x"} {
		if err := put(key, "hello", in); err == nil {
			t.Errorf("key %q was taken", key)
		}
	}
}

func TestDir(t *testing.T) {
	root := t.TempDir()
	d, err := NewDir(root)
	if err != nil {
		t.Fatal(err)
	}
	contract(t, d)
	if left, _ := filepath.Glob(filepath.Join(root, ".put-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}

	now := time.UnixMilli(1_800_000_000_000)
	in := Info{Name: "x&y\n.png", Type: "image/png"}
	q, err := d.Ticket(k2, in, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	q, _ = url.ParseQuery(q.Encode())
	again, _ := NewDir(root) // the entry was started again
	if !again.Admits(k2, q, now) {
		t.Error("a ticket was refused")
	}
	if d.Admits(k2, q, now.Add(time.Minute)) || d.Admits(k1, q, now) {
		t.Error("a ticket outlived its time, or opened another file")
	}
	for k, v := range map[string]string{"e": "1900000000000", "t": "text/html", "n": "z", "s": strings.Repeat("0", 64)} {
		c, _ := url.ParseQuery(q.Encode())
		c.Set(k, v)
		if d.Admits(k2, c, now) {
			t.Errorf("a ticket with another %s was taken", k)
		}
	}
	// Moving a newline prefix from name into media type must not preserve the HMAC.
	shifted, _ := url.ParseQuery(q.Encode())
	shifted.Set("t", "image/png\nx&y")
	shifted.Set("n", ".png")
	if d.Admits(k2, shifted, now) {
		t.Error("a ticket with newline shifted from name to type was taken")
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(filepath.Join(root, ".secret")); st.Mode().Perm() != 0o600 {
			t.Errorf("the secret is readable to others: %v", st.Mode())
		}
	}
}

func TestS3(t *testing.T) {
	s, b, stop := s3test.New()
	defer stop()
	contract(t, s)
	if b.Pages() < 3 {
		t.Errorf("the list was read in %d pages; the test wants several", b.Pages())
	}
}

// What a client does with the addresses: it has nothing but the address and
// the headers that came with it.
func TestS3Addresses(t *testing.T) {
	s, _, stop := s3test.New()
	defer stop()
	addresses(t, s)
}

// The same against a service somebody else wrote, whose signatures are not
// checked with the SDK that made them: NSHC_S3_ENDPOINT=http://host/<empty
// bucket>, with the keys in the usual AWS variables.
func TestS3Service(t *testing.T) {
	at := os.Getenv("NSHC_S3_ENDPOINT")
	if at == "" {
		t.Skip("NSHC_S3_ENDPOINT not set")
	}
	s := &S3{Endpoint: at, Region: "us-east-1",
		Creds: credentials.NewStaticCredentialsProvider(os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), "")}
	t.Cleanup(func() {
		all, _ := s.List(context.Background())
		for k := range all {
			_ = s.Delete(context.Background(), k)
		}
	})
	contract(t, s)
	addresses(t, s)
}

func addresses(t *testing.T, s *S3) {
	t.Helper()
	ctx, in := context.Background(), info("hello")
	addr, headers, err := s.SignPut(ctx, k1, in, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for k := range headers {
		if k == "host" || k == "content-length" || k == "authorization" {
			t.Errorf("a browser cannot send %s", k)
		}
	}
	send := func(addr, body string, headers map[string]string) int {
		req, _ := http.NewRequest("PUT", addr, bytes.NewReader([]byte(body)))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	with := func(k, v string) map[string]string {
		c := map[string]string{}
		for a, b := range headers {
			c[a] = b
		}
		if c[k] = v; v == "" {
			delete(c, k)
		}
		return c
	}
	raw := sha256.Sum256([]byte("jello"))
	for name, got := range map[string]int{
		"longer content":        send(addr, "hello!", headers),
		"other content":         send(addr, "jello", headers),
		"another checksum":      send(addr, "jello", with("x-amz-checksum-sha256", base64.StdEncoding.EncodeToString(raw[:]))),
		"another type":          send(addr, "hello", with("content-type", "text/html")),
		"permission to replace": send(addr, "hello", with("if-none-match", "")),
		"another key":           send(strings.Replace(addr, k1, k2, 1), "hello", headers),
	} {
		if got < 400 {
			t.Errorf("%s was taken: %d", name, got)
		}
	}
	if got := send(addr, "hello", headers); got != 200 {
		t.Errorf("the upload: %d", got)
	}
	if got := send(addr, "hello", headers); got != 412 {
		t.Errorf("the address again: %d", got)
	}
	read, err := s.SignGet(ctx, k1, in, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(read)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); string(b) != "hello" || res.Header.Get("Content-Disposition") != "inline; filename*=UTF-8''a%20b.txt" {
		t.Errorf("read %q %v", b, res.Header)
	}
}
