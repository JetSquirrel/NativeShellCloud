package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"

	"nshc/internal/files"
	"nshc/internal/files/s3test"
	"nshc/internal/model"
	"nshc/internal/project"
)

func storageApp(t *testing.T) *model.App {
	t.Helper()
	app, err := model.Parse("cloud.ts", `import { app, auth, storage } from 'nsh-cloud'
export default app({ auth: auth.emailOTP(), photos: storage({ maxSize: '1MB' }) })
`)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// A bucket in a Cloudflare account is made once through the API, written
// through R2's S3 API with what follows from the token, and emptied before it
// is deleted.
func TestR2Bucket(t *testing.T) {
	sum := sha256.Sum256([]byte("tok"))
	s3, _, stop := s3test.Start("auto", awssdk.Credentials{AccessKeyID: "token-id", SecretAccessKey: hex.EncodeToString(sum[:])})
	defer stop()
	old := r2Endpoint
	// The account is in R2's hostname, not in its path: it is dropped here.
	r2Endpoint = strings.TrimSuffix(s3.Endpoint, "/bkt") + "%.0s"
	defer func() { r2Endpoint = old }()

	made := false
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/client/v4")
		calls = append(calls, r.Method+" "+path)
		switch {
		case path == "/user/tokens/verify":
			fmt.Fprint(w, `{"success":true,"result":{"id":"token-id","status":"active"}}`)
		case r.Method == "GET" && !made:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"success":false,"errors":[{"code":10006,"message":"The specified bucket does not exist."}]}`)
		default:
			made = r.Method != "DELETE"
			fmt.Fprint(w, `{"success":true,"result":{}}`)
		}
	}))
	defer srv.Close()
	ctx, p, tg := context.Background(), cfProject(srv.URL), &project.Target{Name: "cf-02", Kind: "cf", Locator: "d1:x"}
	p.App = storageApp(t)
	for range 2 {
		if err := EnsureFiles(ctx, p, tg); err != nil {
			t.Fatal(err)
		}
	}
	if tg.Files != "r2:nshc-my-app-cf-02" || strings.Join(calls, ", ") != "GET /accounts/acct/r2/buckets/nshc-my-app-cf-02, POST /accounts/acct/r2/buckets, GET /accounts/acct/r2/buckets/nshc-my-app-cf-02" {
		t.Errorf("%s: %v", tg.Files, calls)
	}
	store, err := OpenFiles(ctx, p, tg)
	if err != nil {
		t.Fatal(err)
	}
	if err := ProveFiles(ctx, p, store, "00000000-0000-4000-8000-000000000001"); err != nil {
		t.Error(err)
	}
	if err := store.Put(ctx, "photos/00000000-0000-4000-8000-000000000002", files.Info{Name: "x", Type: "text/plain", Size: 3, SHA256: hex.EncodeToString(sum[:])}, strings.NewReader("tok")); err != nil {
		t.Error(err)
	}
	calls = nil
	if err := DropFiles(ctx, p, tg); err != nil {
		t.Error(err)
	}
	if all, _ := store.List(ctx); len(all) != 0 || calls[len(calls)-1] != "DELETE /accounts/acct/r2/buckets/nshc-my-app-cf-02" {
		t.Errorf("after the bucket was deleted: %v %v", all, calls)
	}
	p.Creds = mapCreds{}
	if _, err := OpenFiles(ctx, p, tg); err == nil || !strings.Contains(err.Error(), KeyCFRemote) {
		t.Errorf("a bucket in an account opened as a stand-in: %v", err)
	}
}

// Only a target in an AWS account sends the app to another host than its entry.
func TestFilesHost(t *testing.T) {
	remote := mapCreds{KeyAWSRemote: "1", KeyCFRemote: "1"}
	for kind, want := range map[string]bool{"cf": false, "docker": false, "aws": true, "aws/dynamodb": true} {
		if got := FilesHost(kind, remote) != ""; got != want {
			t.Errorf("%s: %v", kind, got)
		}
		if FilesHost(kind, mapCreds{}) != "" {
			t.Errorf("a stand-in of %s has a host of its own", kind)
		}
	}
}

func TestBucketName(t *testing.T) {
	s := &Project{Slug: "todo"}
	tg := &project.Target{Name: "aws-01"}
	if got := bucketName(s, tg, "123456789012"); got != "nshc-todo-aws-01-123456789012" {
		t.Error(got)
	}
	s.Slug = strings.Repeat("long_name_", 8)
	a, b := bucketName(s, tg, "123456789012"), bucketName(s, &project.Target{Name: "aws-02"}, "123456789012")
	if len(a) > 63 || a == b || !strings.HasSuffix(a, "-123456789012") {
		t.Errorf("%s (%d) %s", a, len(a), b)
	}
}

// What only an app with a storage needs stops only the deploy of one.
func TestMissingForStorage(t *testing.T) {
	var r Readiness
	r.addFor(model.CapStorage, "S3 bucket", CheckMissing, "not allowed")
	if len(r.Missing(nil)) != 0 || len(r.Missing(&model.App{Auth: "email_otp"})) != 0 || len(r.Missing(storageApp(t))) != 1 {
		t.Errorf("%+v", r)
	}
}
