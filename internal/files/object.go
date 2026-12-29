package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrChanged: an object is not the version a conditional write was for.
var ErrChanged = errors.New("the object was changed by somebody else")

// Object is one version of a small object that is written again and again,
// unlike a file: a project's shared state, and its lock.
type Object struct {
	Body []byte
	ETag string
	// Age is how long ago it was written. Both times are the service's, so a
	// wrong clock on this machine does not count.
	Age time.Duration
}

// Read returns the object at key. ErrNotFound means that the bucket is there,
// can be read, and has no such key. A refusal is not taken for an absence,
// as Open takes it: whoever asks here would go on as if nothing was deployed.
func (s *S3) Read(ctx context.Context, key string) (*Object, error) {
	res, err := s.do(ctx, "GET", key, nil, nil, emptySHA, nil)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		err := answer(res)
		var se *S3Error
		if errors.As(err, &se) && se.Status == http.StatusNotFound && se.Code == "NoSuchKey" {
			return nil, ErrNotFound
		}
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	o := &Object{Body: b, ETag: strings.TrimPrefix(res.Header.Get("ETag"), "W/")}
	now, err1 := http.ParseTime(res.Header.Get("Date"))
	then, err2 := http.ParseTime(res.Header.Get("Last-Modified"))
	if err1 == nil && err2 == nil {
		o.Age = now.Sub(then)
	}
	return o, nil
}

// Write replaces the version etag of the object at key, or with etag "" makes
// an object that is not there yet, and returns the new version. When the
// object is another one by now, nothing is written: ErrChanged.
func (s *S3) Write(ctx context.Context, key string, body []byte, etag string) (string, error) {
	sum := sha256.Sum256(body)
	res, err := s.do(ctx, "PUT", key, nil, func(req *http.Request) {
		req.Header.Set("Content-Type", "application/json")
		if etag == "" {
			req.Header.Set("If-None-Match", "*")
		} else {
			req.Header.Set("If-Match", etag)
		}
	}, hex.EncodeToString(sum[:]), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	got := res.Header.Get("ETag")
	err = answer(res)
	var se *S3Error
	if errors.As(err, &se) && (se.Status == http.StatusPreconditionFailed || etag != "" && se.Status == http.StatusNotFound && se.Code == "NoSuchKey") {
		return "", ErrChanged
	}
	return got, err
}
