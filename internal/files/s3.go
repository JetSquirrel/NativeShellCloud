package files

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// S3 is a bucket behind the S3 API: Amazon's, or R2's for a migration, which
// reaches the files of a Worker from this machine. It is a handful of
// requests, signed with the SDK's signer. The bucket itself is made and
// deleted by the adapters.
type S3 struct {
	// Endpoint is the bucket's own origin and path, without a trailing
	// slash: https://<bucket>.s3.<region>.amazonaws.com for Amazon.
	Endpoint string
	Region   string // "auto" for R2
	Creds    aws.CredentialsProvider
	Client   *http.Client     // nil: one without a time limit; the context has it
	Now      func() time.Time // nil: the system's clock
}

// AmazonS3 is the bucket in region.
func AmazonS3(region, bucket string, creds aws.CredentialsProvider) *S3 {
	host := "amazonaws.com"
	if strings.HasPrefix(region, "cn-") {
		host = "amazonaws.com.cn"
	}
	return &S3{Endpoint: fmt.Sprintf("https://%s.s3.%s.%s", bucket, region, host), Region: region, Creds: creds}
}

const (
	unsigned  = "UNSIGNED-PAYLOAD"
	emptySHA  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	hdrSHA    = "X-Amz-Checksum-Sha256"
	hdrDigest = "X-Amz-Content-Sha256"
)

func (s *S3) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *S3) sign(ctx context.Context, req *http.Request, digest string) error {
	c, err := s.Creds.Retrieve(ctx)
	if err != nil {
		return fmt.Errorf("credentials for the files: %w", err)
	}
	req.Header.Set(hdrDigest, digest)
	return v4.NewSigner(noDoubleEscape).SignHTTP(ctx, c, req, digest, "s3", s.Region, s.now())
}

// S3 signs a path as it is sent, unlike the other services.
func noDoubleEscape(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }

func (s *S3) do(ctx context.Context, method, key string, q url.Values, set func(*http.Request), digest string, body io.Reader) (*http.Response, error) {
	addr := s.Endpoint + "/" + key
	if len(q) > 0 {
		addr += "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
	}
	req, err := http.NewRequestWithContext(ctx, method, addr, body)
	if err != nil {
		return nil, err
	}
	if set != nil {
		set(req)
	}
	if err := s.sign(ctx, req, digest); err != nil {
		return nil, err
	}
	c := s.Client
	if c == nil {
		c = http.DefaultClient
	}
	return c.Do(req)
}

// S3Error is an answer of the service that is not a success.
type S3Error struct {
	Status        int
	Method, Where string
	Code, Message string
}

func (e *S3Error) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d %s %s", e.Method, e.Where, e.Status, e.Code, e.Message)
}

func answer(res *http.Response) error {
	defer res.Body.Close()
	if res.StatusCode/100 == 2 {
		_, err := io.Copy(io.Discard, res.Body)
		return err
	}
	e := &S3Error{Status: res.StatusCode, Method: res.Request.Method, Where: res.Request.URL.Host + res.Request.URL.Path}
	var x struct{ Code, Message string }
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	_ = xml.Unmarshal(b, &x)
	e.Code, e.Message = x.Code, x.Message
	return e
}

func status(err error) int {
	var e *S3Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// Put signs the digest announced for the content, for the service to compare,
// and counts it here too: what R2 does with a digest it is given is not
// documented for this request.
func (s *S3) Put(ctx context.Context, key string, in Info, r io.Reader) error {
	if err := checkKey(key); err != nil {
		return err
	}
	sumB64, err := b64(in.SHA256)
	if err != nil {
		return ErrMismatch
	}
	sum := sha256.New()
	var body io.Reader = http.NoBody
	if in.Size > 0 {
		body = io.NopCloser(io.TeeReader(r, sum))
	}
	res, err := s.do(ctx, "PUT", key, nil, func(req *http.Request) {
		req.ContentLength = in.Size
		req.Header.Set("Content-Type", in.Type)
		req.Header.Set("If-None-Match", "*")
		req.Header.Set(hdrSHA, sumB64)
	}, in.SHA256, body)
	if err != nil {
		return err
	}
	err = answer(res)
	switch code := status(err); {
	case code == http.StatusPreconditionFailed:
		return ErrExists
	case code == http.StatusBadRequest && (strings.Contains(err.Error(), "SHA256") || strings.Contains(err.Error(), "BadDigest") || strings.Contains(err.Error(), "IncompleteBody")):
		return ErrMismatch
	case err == nil && hex.EncodeToString(sum.Sum(nil)) != in.SHA256:
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		return errors.Join(ErrMismatch, s.Delete(bg, key))
	}
	return err
}

func (s *S3) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := checkKey(key); err != nil {
		return nil, 0, err
	}
	res, err := s.do(ctx, "GET", key, nil, nil, emptySHA, nil)
	if err != nil {
		return nil, 0, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, 0, missing(answer(res))
	}
	return res.Body, res.ContentLength, nil
}

// missing reads a refusal as an absence: S3 answers 403 AccessDenied for a key
// that is not there to whoever may not list the bucket, and the entry may not.
func missing(err error) error {
	if code := status(err); code == http.StatusNotFound {
		return ErrNotFound
	}
	var se *S3Error
	if errors.As(err, &se) && se.Status == http.StatusForbidden && se.Code == "AccessDenied" {
		return ErrNotFound
	}
	return err
}

func (s *S3) Check(ctx context.Context, key string, in Info) error {
	if err := checkKey(key); err != nil {
		return err
	}
	wantB64, err := b64(in.SHA256)
	if err != nil {
		return ErrMismatch
	}
	res, err := s.do(ctx, "HEAD", key, nil, func(r *http.Request) { r.Header.Set("X-Amz-Checksum-Mode", "ENABLED") }, emptySHA, nil)
	if err != nil {
		return err
	}
	if err := answer(res); err != nil {
		if status(err) == http.StatusForbidden {
			return ErrNotFound
		}
		return missing(err)
	}
	if res.ContentLength != in.Size {
		return ErrMismatch
	}
	// Absent on R2, which has compared the digest when it took the file.
	if sum := res.Header.Get(hdrSHA); sum != "" && sum != wantB64 {
		return ErrMismatch
	}
	return nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	res, err := s.do(ctx, "DELETE", key, nil, nil, emptySHA, nil)
	if err != nil {
		return err
	}
	if err := missing(answer(res)); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

func (s *S3) List(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	q := url.Values{"list-type": {"2"}}
	for {
		res, err := s.do(ctx, "GET", "", q, nil, emptySHA, nil)
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusOK {
			return nil, answer(res)
		}
		var page struct {
			IsTruncated           bool
			NextContinuationToken string
			Contents              []struct {
				Key  string
				Size int64
			}
		}
		err = xml.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&page)
		res.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("list the files: %w", err)
		}
		for _, o := range page.Contents {
			out[o.Key] = o.Size
		}
		if !page.IsTruncated {
			return out, nil
		}
		if page.NextContinuationToken == "" {
			return nil, errors.New("list the files: a page that is not the last names no next one")
		}
		q.Set("continuation-token", page.NextContinuationToken)
	}
}

func b64(hexSum string) (string, error) {
	if len(hexSum) != 64 {
		return "", fmt.Errorf("sha256 must be 64 hex chars")
	}
	b, err := hex.DecodeString(hexSum)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func (s *S3) presign(ctx context.Context, method, key string, q url.Values, set http.Header, size int64, ttl time.Duration) (string, map[string]string, error) {
	if err := checkKey(key); err != nil {
		return "", nil, err
	}
	secs := int(ttl.Seconds())
	if secs < 1 || secs > 604800 {
		return "", nil, fmt.Errorf("presign ttl %s out of range [1s, 7d]", ttl)
	}
	c, err := s.Creds.Retrieve(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("credentials for the files: %w", err)
	}
	q.Set("X-Amz-Expires", strconv.Itoa(secs))
	req, err := http.NewRequest(method, s.Endpoint+"/"+key+"?"+strings.ReplaceAll(q.Encode(), "+", "%20"), nil)
	if err != nil {
		return "", nil, err
	}
	for k := range set {
		req.Header.Set(k, set.Get(k))
	}
	if size > 0 {
		req.ContentLength = size
	}
	// The headers stay headers. The signer would move x-amz-* ones into the
	// address, and whether a checksum counts there is not documented.
	addr, _, err := v4.NewSigner(noDoubleEscape, func(o *v4.SignerOptions) { o.DisableHeaderHoisting = true }).
		PresignHTTP(ctx, c, req, unsigned, "s3", s.Region, s.now())
	if err != nil {
		return "", nil, err
	}
	give := map[string]string{}
	for k := range set {
		give[strings.ToLower(k)] = set.Get(k)
	}
	return addr, give, nil
}

// SignPut signs the size, the type and the digest, and that the key is free:
// the address takes this one file, and never replaces it.
func (s *S3) SignPut(ctx context.Context, key string, in Info, ttl time.Duration) (string, map[string]string, error) {
	sumB64, err := b64(in.SHA256)
	if err != nil {
		return "", nil, err
	}
	h := http.Header{}
	h.Set("Content-Type", in.Type)
	h.Set("If-None-Match", "*")
	h.Set(hdrSHA, sumB64)
	return s.presign(ctx, "PUT", key, url.Values{}, h, in.Size, ttl)
}

func (s *S3) SignGet(ctx context.Context, key string, in Info, ttl time.Duration) (string, error) {
	addr, _, err := s.presign(ctx, "GET", key, url.Values{"response-content-disposition": {Disposition(in.Name)}}, http.Header{}, 0, ttl)
	return addr, err
}
