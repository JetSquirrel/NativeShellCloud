package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"nshc/internal/files"
	"nshc/internal/project"
	"nshc/internal/provider"
)

// An app that may not call S3 is told before anything is made.
func TestFilesUnreachable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "album")
	if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
		t.Fatal(err)
	}
	cloud := "import { app, auth, storage } from 'nsh-cloud'\nexport default app({ auth: auth.emailOTP(), photos: storage({ maxSize: '1MB' }) })\n"
	if err := os.WriteFile(filepath.Join(dir, "cloud.ts"), []byte(cloud), 0o644); err != nil {
		t.Fatal(err)
	}
	for hosts, ok := range map[string]bool{
		`"todo.example.com"`: false, `"amazonaws.com"`: false, `"*.amazonaws.com"`: true, `"*.S3.region.amazonaws.com"`: true, `"*"`: true, `"*.notamazonaws.com"`: false,
	} {
		if err := os.WriteFile(filepath.Join(dir, "nsh.json"), []byte(`{"capabilities":{"network":{"hosts":[`+hosts+`]}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		e := newEnv(t, dir)
		if e.filesUnreachable("aws/dynamodb") != "" {
			t.Error("a stand-in asks for S3")
		}
		e.Creds = testCreds{provider.KeyAWSRemote: "1"}
		if why := e.filesUnreachable("aws/dynamodb"); (why == "") != ok {
			t.Errorf("hosts %s: %q", hosts, why)
		}
	}
}

// checked counts the comparisons a store is asked for.
type checked struct {
	files.Store
	n atomic.Int32
}

func (c *checked) Check(ctx context.Context, key string, in files.Info) error {
	c.n.Add(1)
	return c.Store.Check(ctx, key, in)
}

// What changes on the source between the two copies is caught up with after
// the freeze: files added are copied, files deleted go, and content that is
// not what its record says stops the migration.
func TestFilesSettle(t *testing.T) {
	ctx := context.Background()
	src, err := files.NewDir(filepath.Join(t.TempDir(), "src"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := files.NewDir(filepath.Join(t.TempDir(), "dst"))
	if err != nil {
		t.Fatal(err)
	}
	dst := &checked{Store: dir}
	want, compared := map[string]files.Info{}, map[string]files.Info{}
	key := func(i int) string { return fmt.Sprintf("photos/00000000-0000-4000-8000-%012d", i) }
	add := func(i int) {
		body := fmt.Sprint("file ", i)
		sum := sha256.Sum256([]byte(body))
		in := files.Info{Name: "f", Type: "text/plain", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}
		if err := src.Put(ctx, key(i), in, strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		want[key(i)] = in
	}
	for i := range 20 {
		add(i)
	}
	// One is deleted after the list was made and before it is copied.
	if err := src.Delete(ctx, key(3)); err != nil {
		t.Fatal(err)
	}
	if n, err := copyFiles(ctx, src, dst, want, compared, true); err != nil || n != 19 {
		t.Fatalf("first copy: %d %v", n, err)
	}
	delete(want, key(3))
	// Then one is deleted and two are added, and the source freezes.
	_ = src.Delete(ctx, key(5))
	delete(want, key(5))
	add(20)
	add(21)
	if n, err := settleFiles(ctx, src, dst, want, compared); err != nil || n != 2 {
		t.Fatalf("second copy: %d %v", n, err)
	}
	// Writes are stopped meanwhile: nothing is compared a second time.
	if n := dst.n.Load(); n != 0 {
		t.Errorf("%d files compared again after the freeze", n)
	}
	// Another migration to the same place knows nothing of them yet.
	if n, err := copyFiles(ctx, src, dst, want, map[string]files.Info{}, true); err != nil || n != 0 || int(dst.n.Load()) != len(want) {
		t.Errorf("files that were there: %d copied, %d compared, want 0 and %d (%v)", n, dst.n.Load(), len(want), err)
	}
	have, _ := dst.List(ctx)
	if len(have) != 20 {
		t.Errorf("%d files on the target, want 20", len(have))
	}
	for k := range want {
		r, _, err := dst.Open(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != want[k].SHA256 {
			t.Errorf("%s differs", k)
		}
	}

	// A record whose file is missing, and a file that changed on the disk.
	lost := map[string]files.Info{key(3): want[key(4)]}
	if _, err := settleFiles(ctx, src, dst, lost, map[string]files.Info{}); !errors.Is(err, files.ErrNotFound) {
		t.Errorf("a missing file: %v", err)
	}
	add(30)
	root := filepath.Join(t.TempDir(), "other")
	other, _ := files.NewDir(root)
	_ = other.Put(ctx, key(30), want[key(30)], strings.NewReader("file 30"))
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(key(30))), []byte("file 3x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := settleFiles(ctx, other, dst, map[string]files.Info{key(30): want[key(30)]}, map[string]files.Info{}); !errors.Is(err, files.ErrMismatch) {
		t.Errorf("a corrupted file: %v", err)
	}
}
