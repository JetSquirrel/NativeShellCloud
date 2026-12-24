package files

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Dir keeps files in a directory: the storage of a docker target, and the
// stand-in for R2 and S3 on this machine. The generated Worker under
// `nshc serve` uses the same layout (cmd/nshc/r2_local.mjs).
type Dir struct{ root string }

// NewDir returns the store in root, which is made if it is not there.
func NewDir(root string) (*Dir, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return &Dir{root: root}, nil
}

func (d *Dir) path(key string) (string, error) {
	if err := checkKey(key); err != nil {
		return "", err
	}
	return filepath.Join(d.root, filepath.FromSlash(key)), nil
}

func (d *Dir) Put(ctx context.Context, key string, in Info, r io.Reader) error {
	path, err := d.path(key)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return ErrExists
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Written beside its place and linked into it when it is whole, so that
	// nobody reads half a file and the first of two writers wins.
	tmp, err := os.CreateTemp(d.root, ".put-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, sum), io.LimitReader(r, in.Size+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != in.Size || hex.EncodeToString(sum.Sum(nil)) != in.SHA256 {
		return ErrMismatch
	}
	if err := os.Link(tmp.Name(), path); errors.Is(err, fs.ErrExist) {
		return ErrExists
	} else if err != nil {
		// A file system without links: the rename is as whole, and the
		// content is the same whoever wins.
		return os.Rename(tmp.Name(), path)
	}
	return nil
}

func (d *Dir) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	path, err := d.path(key)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

func (d *Dir) Check(ctx context.Context, key string, in Info) error {
	f, size, err := d.Open(ctx, key)
	if err != nil {
		return err
	}
	f.Close()
	if size != in.Size { // the digest was checked when it was written
		return ErrMismatch
	}
	return nil
}

func (d *Dir) Delete(ctx context.Context, key string) error {
	path, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (d *Dir) List(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	err := filepath.WalkDir(d.root, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(d.root, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if checkKey(key) != nil {
			return nil // the secret, or a write that is under way
		}
		st, err := e.Info()
		if err == nil {
			out[key] = st.Size()
		}
		return err
	})
	return out, err
}

// secret signs the addresses the entry hands out for its own files. It is
// kept beside them, so an address outlives a restart of the entry.
func (d *Dir) secret() ([]byte, error) {
	path := filepath.Join(d.root, ".secret")
	if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
		return b, nil
	}
	var fresh [32]byte
	if _, err := rand.Read(fresh[:]); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		b, err := os.ReadFile(path)
		if err == nil && len(b) != 32 {
			err = fmt.Errorf("%s is not a secret nshc wrote", path)
		}
		return b, err
	}
	if err != nil {
		return nil, err
	}
	_, err = f.Write(fresh[:])
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return fresh[:], err
}

func (d *Dir) mac(key string, until int64, mediaType, name string) (string, error) {
	s, err := d.secret()
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, s)
	fmt.Fprintf(m, "%s\n%d\n%s\n%s", key, until, mediaType, name) // the name is last: it may hold anything
	return hex.EncodeToString(m.Sum(nil)), nil
}

// Ticket is the query that lets whoever has it read key until then. It
// carries the file's type and name, so the reader needs no database.
func (d *Dir) Ticket(key string, in Info, until time.Time) (url.Values, error) {
	ms := until.UnixMilli()
	sig, err := d.mac(key, ms, in.Type, in.Name)
	return url.Values{"e": {strconv.FormatInt(ms, 10)}, "t": {in.Type}, "n": {in.Name}, "s": {sig}}, err
}

// Admits says whether q is a ticket for key that has not run out.
func (d *Dir) Admits(key string, q url.Values, now time.Time) bool {
	until, err := strconv.ParseInt(q.Get("e"), 10, 64)
	if err != nil || until <= now.UnixMilli() {
		return false
	}
	want, err := d.mac(key, until, q.Get("t"), q.Get("n"))
	return err == nil && hmac.Equal([]byte(want), []byte(q.Get("s")))
}
