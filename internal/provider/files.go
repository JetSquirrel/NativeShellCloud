package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/credentials"

	"nshc/internal/files"
	"nshc/internal/project"
)

// Where the files of a target are (Target.Files) starts with one of these.
const (
	filesDir = "dir" // dir:<path>, relative to the project
	filesS3  = "s3"  // s3:<region>/<bucket>
	filesR2  = "r2"  // r2:<bucket>
)

// filesPolicy is the inline policy of a Lambda role that reaches its files.
const filesPolicy = "files-bucket"

// filesIner is an adapter whose targets keep files elsewhere than in a
// directory of this machine.
type filesIner interface{ filesIn(c Credentials) string }

// EnsureFiles makes the place for the files of the app's storages, if the
// app has any, and records it in t.Files. Each target has its own, private.
// Doing it again is harmless. t.Files is set before anything is made, so the
// caller can record it even when this fails.
func EnsureFiles(ctx context.Context, s *Project, t *project.Target) error {
	if len(s.App.Storages()) == 0 {
		return nil
	}
	p, err := Get(t.Kind)
	if err != nil {
		return err
	}
	kind := filesDir
	if f, ok := p.(filesIner); ok {
		kind = f.filesIn(s.Creds)
	}
	if t.Files != "" {
		kind, _, _ = strings.Cut(t.Files, ":") // where they are is where they stay
	}
	switch kind {
	case filesDir:
		if t.Files == "" {
			t.Files = filesDir + ":" + filepath.ToSlash(filepath.Join(".nshc", "files", t.Name))
		}
		_, err := files.NewDir(dirPlace(s, t.Files))
		return err
	case filesS3:
		return ensureS3(ctx, s, t)
	case filesR2:
		bucket := bucketName(s, t, "")
		if t.Files == "" {
			t.Files = filesR2 + ":" + bucket
		}
		bucket = strings.TrimPrefix(t.Files, filesR2+":")
		api, account := cf{}.api(s, t)
		var got struct{ Name string }
		if err := api.call(ctx, "GET", "/accounts/"+account+"/r2/buckets/"+bucket, nil, &got); err == nil {
			return nil
		} else if !gone(err) {
			return err
		}
		if err := api.call(ctx, "POST", "/accounts/"+account+"/r2/buckets", map[string]string{"name": bucket}, nil); err != nil {
			return err
		}
		s.Log("R2 bucket " + bucket + " created")
		return nil
	}
	return fmt.Errorf("%s: unknown place for files %q", t.Name, t.Files)
}

// S3Domain is where a client sends the files of an app on AWS, which its
// manifest has to let it reach (project.Reaches).
const S3Domain = "amazonaws.com"

// FilesHost is a host like the one clients exchange files with on a new
// target of this kind, "" when that is the entry itself.
func FilesHost(kind string, c Credentials) string {
	p, err := Get(kind)
	if err != nil {
		return ""
	}
	if f, ok := p.(filesIner); ok && f.filesIn(c) == filesS3 {
		return "bucket.s3.region." + S3Domain
	}
	return ""
}

func dirPlace(s *Project, place string) string {
	dir := filepath.FromSlash(strings.TrimPrefix(place, filesDir+":"))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(s.Dir, dir)
	}
	return dir
}

func s3Place(place string) (region, bucket string, ok bool) {
	rest, ok := strings.CutPrefix(place, filesS3+":")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, "/")
}

// bucketName is the bucket of one target. Names are at most 63 characters,
// and on S3 shared by all accounts of the world, so it ends in the account.
func bucketName(s *Project, t *project.Target, account string) string {
	name, end := functionName(s, t), ""
	if account != "" {
		end = "-" + account
	}
	if len(name)+len(end) > 63 {
		sum := sha256.Sum256([]byte(name))
		end = "-" + hex.EncodeToString(sum[:4]) + end
		name = strings.TrimRight(name[:63-len(end)], "-")
	}
	return name + end
}

func ensureS3(ctx context.Context, s *Project, t *project.Target) error {
	region, bucket, ok := s3Place(t.Files)
	if !ok {
		a, err := aws{}.cli(ctx, s, t.Name)
		if err != nil {
			return err
		}
		if r, _ := dynamoLocator(t.Locator); r != "" {
			a.region = r // beside the table
		}
		var who struct{ Account string }
		if err := a.run(ctx, &who, "sts", "get-caller-identity"); err != nil {
			return err
		}
		region, bucket = a.region, bucketName(s, t, who.Account)
		t.Files = filesS3 + ":" + region + "/" + bucket
	}
	a := awsCLI{region: region}
	create := []string{"s3api", "create-bucket", "--bucket", bucket}
	if region != "us-east-1" {
		create = append(create, "--create-bucket-configuration", "LocationConstraint="+region)
	}
	if err := a.run(ctx, nil, create...); err == nil {
		s.Log("S3 bucket " + bucket + " created in " + region)
	} else if !strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") {
		return err
	}
	if err := a.run(ctx, nil, "s3api", "put-public-access-block", "--bucket", bucket, "--public-access-block-configuration",
		"BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true"); err != nil {
		return err
	}
	// Pages of any origin may use the addresses the entry signs: the address
	// is the permission, and the origin adds nothing to it.
	cors, _ := json.Marshal(map[string]any{"CORSRules": []map[string]any{{
		"AllowedOrigins": []string{"*"}, "AllowedMethods": []string{"GET", "PUT"}, "AllowedHeaders": []string{"*"}, "MaxAgeSeconds": 600,
	}}})
	return a.run(ctx, nil, "s3api", "put-bucket-cors", "--bucket", bucket, "--cors-configuration", string(cors))
}

// OpenFiles opens the files of a target with this machine's own access, nil
// for a target that has none.
func OpenFiles(ctx context.Context, s *Project, t *project.Target) (files.Store, error) {
	kind, rest, _ := strings.Cut(t.Files, ":")
	switch kind {
	case "":
		return nil, nil
	case filesDir:
		return files.NewDir(dirPlace(s, t.Files))
	case filesS3:
		if !(aws{}).remote(s.Creds) {
			return nil, fmt.Errorf("the files of %s are in an AWS account (%s); set NSHC_AWS_REMOTE=1 to reach them", t.Name, rest)
		}
		return files.At(ctx, t.Files)
	case filesR2:
		if !(cf{}).Real(s.Creds) {
			return nil, fmt.Errorf("the files of %s are in a Cloudflare account (R2 bucket %s); set NSHC_CF_REMOTE=1 to reach them", t.Name, rest)
		}
		return openR2(ctx, s, t, rest)
	}
	return nil, fmt.Errorf("%s: unknown place for files %q", t.Name, t.Files)
}

// openR2 reaches a bucket through R2's S3 API, with what Cloudflare derives
// from an API token for it: the token's id, and the SHA-256 of the token
// (https://developers.cloudflare.com/r2/api/tokens/).
func openR2(ctx context.Context, s *Project, t *project.Target, bucket string) (files.Store, error) {
	api, account := cf{}.api(s, t)
	var tok struct{ ID string }
	if err := api.call(ctx, "GET", "/user/tokens/verify", nil, &tok); err != nil {
		if err2 := api.call(ctx, "GET", "/accounts/"+account+"/tokens/verify", nil, &tok); err2 != nil {
			return nil, errors.Join(err, err2)
		}
	}
	sum := sha256.Sum256([]byte(api.token))
	return &files.S3{
		Endpoint: fmt.Sprintf(r2Endpoint, account) + "/" + bucket, Region: "auto",
		Creds: credentials.NewStaticCredentialsProvider(tok.ID, hex.EncodeToString(sum[:]), ""),
	}, nil
}

var r2Endpoint = "https://%s.r2.cloudflarestorage.com" // tests point it elsewhere

// FilesResource names what DropFiles deletes, "" when there is nothing.
func FilesResource(s *Project, t *project.Target) string {
	kind, rest, _ := strings.Cut(t.Files, ":")
	switch kind {
	case "":
		return ""
	case filesDir:
		return "the directory " + dirPlace(s, t.Files) + ", with every file in it"
	case filesS3:
		region, bucket, _ := strings.Cut(rest, "/")
		return fmt.Sprintf("S3 bucket %s in %s, with every file in it", bucket, region)
	}
	return fmt.Sprintf("R2 bucket %s, with every file in it", rest)
}

// DropFiles deletes the files of a target and what held them. Something
// already gone is not an error. The entry goes first (Provider.Destroy).
func DropFiles(ctx context.Context, s *Project, t *project.Target) error {
	switch kind, rest, _ := strings.Cut(t.Files, ":"); kind {
	case "":
		return nil
	case filesDir:
		return os.RemoveAll(dirPlace(s, t.Files))
	case filesS3:
		region, bucket, _ := strings.Cut(rest, "/")
		if _, err := (aws{}).cli(ctx, s, t.Name); err != nil {
			return err
		}
		if err := (awsCLI{region: region}).run(ctx, nil, "s3", "rb", "s3://"+bucket, "--force"); err != nil && !awsGone(err) {
			return err
		}
		s.Log("S3 bucket " + bucket + " deleted")
		return nil
	case filesR2:
		store, err := OpenFiles(ctx, s, t)
		if err != nil {
			return err
		}
		all, err := store.List(ctx)
		var se *files.S3Error
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		for key := range all {
			if err := store.Delete(ctx, key); err != nil {
				return err
			}
		}
		api, account := cf{}.api(s, t)
		if err := api.call(ctx, "DELETE", "/accounts/"+url.PathEscape(account)+"/r2/buckets/"+url.PathEscape(rest), nil, nil); err != nil && !gone(err) {
			return err
		}
		s.Log("R2 bucket " + rest + " deleted")
		return nil
	}
	return fmt.Errorf("%s: unknown place for files %q", t.Name, t.Files)
}

// ProveFiles writes a file, reads it back and deletes it, under the name of
// the app's first storage and an id of no record.
func ProveFiles(ctx context.Context, s *Project, store files.Store, id string) error {
	st := s.App.Storages()
	if len(st) == 0 {
		return nil
	}
	body := []byte("nshc probe")
	sum := sha256.Sum256(body)
	in := files.Info{Name: "probe", Type: "text/plain", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}
	key := files.Key(st[0].Name, id)
	if err := store.Put(ctx, key, in, bytes.NewReader(body)); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	if err := store.Check(ctx, key, in); err != nil {
		return errors.Join(fmt.Errorf("read back: %w", err), store.Delete(ctx, key))
	}
	return store.Delete(ctx, key)
}
