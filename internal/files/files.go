// Package files keeps the bytes of an app's storages (storage() in
// cloud.ts). What describes a file, and who owns it, is a record in the
// app's database; here is only its content, under "<storage>/<record id>".
// A file is written once and never changed, which is what lets a migration
// copy files while the app is still in use.
package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// Info is what is known of a file before its bytes arrive.
type Info struct {
	Name   string // shown to whoever downloads it
	Type   string // media type
	Size   int64
	SHA256 string // lowercase hexadecimal
}

var (
	// ErrNotFound: no file has the key.
	ErrNotFound = errors.New("no such file")
	// ErrExists: a file has the key already. It was checked when it was
	// written, and is left as it is.
	ErrExists = errors.New("the file is already there")
	// ErrMismatch: the bytes are not the ones announced.
	ErrMismatch = errors.New("the content does not match its size and SHA-256")
)

// Store is where the files of one target are.
type Store interface {
	// Put stores what r holds under key, checked against in. Nothing is
	// stored when it does not match.
	Put(ctx context.Context, key string, in Info, r io.Reader) error
	// Open returns the content of key and its size.
	Open(ctx context.Context, key string) (io.ReadCloser, int64, error)
	// Check says whether key holds what in describes: nil, ErrNotFound or
	// ErrMismatch.
	Check(ctx context.Context, key string, in Info) error
	// Delete removes key. One that is not there is not an error.
	Delete(ctx context.Context, key string) error
	// List returns the size of every file, by key.
	List(ctx context.Context) (map[string]int64, error)
}

// Signer is a Store that clients reach themselves, by addresses that carry
// their own permission. The entry in front of any other store passes the
// bytes on.
type Signer interface {
	// SignPut returns the address that takes the content of key, once, and
	// the headers that must go with it.
	SignPut(ctx context.Context, key string, in Info, ttl time.Duration) (url string, headers map[string]string, err error)
	// SignGet returns the address the content is read at.
	SignGet(ctx context.Context, key string, in Info, ttl time.Duration) (url string, err error)
}

var keyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}/[0-9a-f-]{36}$`)

var winReserved = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// Key is where the file of a record is.
func Key(storage, recordID string) string { return storage + "/" + recordID }

func checkKey(key string) error {
	if !keyRe.MatchString(key) {
		return fmt.Errorf("%q is not the key of a file", key)
	}
	dir, _, _ := strings.Cut(key, "/")
	if winReserved[dir] {
		return fmt.Errorf("%q uses a reserved device name", key)
	}
	return nil
}

// Disposition is the Content-Disposition of a file: shown in place where it
// can be, saved under its own name.
func Disposition(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) { // RFC 5987 attr-char, the rest percent-encoded
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return "inline; filename*=UTF-8''" + b.String()
}
