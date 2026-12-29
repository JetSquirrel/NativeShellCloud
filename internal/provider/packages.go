package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"

	"nshc/internal/files"
)

// Packages is the package registry of an account (internal/packages): an R2
// bucket, and the Worker in front of it. Every app of the account shares it,
// and it belongs to no target, so a migration of a backend does not touch it.
type Packages struct {
	name    string // of both
	account string
	api     cfAPI
}

// OpenPackages reaches them in the Cloudflare account of c.
func OpenPackages(name string, c Credentials) (*Packages, error) {
	if !(cf{}).Real(c) {
		return nil, fmt.Errorf("this makes an R2 bucket and a Worker in a Cloudflare account; set %s=1 to allow it", KeyCFRemote)
	}
	token, account := c.Lookup("", KeyCFToken), c.Lookup("", KeyCFAccount)
	if token == "" || account == "" {
		return nil, fmt.Errorf("%s and %s must both be set", KeyCFToken, KeyCFAccount)
	}
	return &Packages{name: name, account: account,
		api: cfAPI{origin: cf{}.config(c, "", "").Origin(), token: token}}, nil
}

func (u *Packages) path(rest string) string { return "/accounts/" + url.PathEscape(u.account) + rest }

// Bucket opens the bucket, nil when there is none.
func (u *Packages) Bucket(ctx context.Context) (*files.S3, error) {
	if err := u.api.call(ctx, "GET", u.path("/r2/buckets/"+u.name), nil, nil); gone(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	creds, err := r2Creds(ctx, u.api, u.account)
	if err != nil {
		return nil, err
	}
	return &files.S3{Endpoint: fmt.Sprintf(r2Endpoint, u.account) + "/" + u.name, Region: "auto", Creds: creds}, nil
}

// MakeBucket makes the bucket. It is private: only the Worker reads it. A
// Worker of the same name that is there before the bucket is not ours.
func (u *Packages) MakeBucket(ctx context.Context) (*files.S3, error) {
	if err := u.api.call(ctx, "GET", u.path("/workers/scripts/"+u.name+"/settings"), nil, nil); err == nil {
		return nil, fmt.Errorf("there is a Worker %s that nshc did not make; it was left alone", u.name)
	} else if !gone(err) {
		return nil, err
	}
	if err := u.api.call(ctx, "POST", u.path("/r2/buckets"), map[string]string{"name": u.name}, nil); err != nil {
		return nil, err
	}
	return u.Bucket(ctx)
}

// PutWorker uploads the module script, bound to the bucket as FILES.
func (u *Packages) PutWorker(ctx context.Context, script []byte) error {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	meta, _ := json.Marshal(map[string]any{
		"main_module": "worker.mjs", "compatibility_date": "2026-12-01",
		"bindings": []map[string]string{{"type": "r2_bucket", "name": "FILES", "bucket_name": u.name}},
	})
	for _, part := range []struct {
		head string
		typ  string
		data []byte
	}{
		{`form-data; name="metadata"`, "application/json", meta},
		{`form-data; name="worker.mjs"; filename="worker.mjs"`, "application/javascript+module", script},
	} {
		p, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {part.head}, "Content-Type": {part.typ}})
		if err != nil {
			return err
		}
		if _, err := p.Write(part.data); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	path := u.path("/workers/scripts/" + u.name)
	req, err := http.NewRequestWithContext(ctx, "PUT", u.api.origin+"/client/v4"+path, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+u.api.token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	res, err := cfHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var env struct {
		Success bool
		Errors  []struct{ Message string }
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&env); err != nil || !env.Success {
		msg := fmt.Sprintf("HTTP %d", res.StatusCode)
		if len(env.Errors) > 0 {
			msg = env.Errors[0].Message
		}
		return errors.New("cloudflare PUT " + path + ": " + msg)
	}
	return nil
}

// Attach makes host the address of the Worker. A hostname that is in use is
// refused, whoever says yes: one that another Worker answers at, such as the
// app's own, and one with DNS records.
func (u *Packages) Attach(ctx context.Context, host string) error {
	return attachDomain(ctx, u.api, u.account, host, u.name, false, nil)
}
