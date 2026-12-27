package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/files"
	"nshc/internal/model"
)

// apiFiles is `nshc api` on a storage: the steps of an upload, made here
// against the target's database and files instead of through its entry.
func apiFiles(ctx context.Context, api backend.API, store files.Store, id *backend.Identity, c *model.Collection, op string, args []string, rid string, show func([]backend.Record) error) error {
	usage := errors.New("usage: nshc api --as <email> <storage> list | add <file> | get <id> [<path>] | rm <id>")
	switch {
	case op == "list" && len(args) == 0:
		rs, err := api.List(ctx, id, c.Name)
		if err != nil {
			return err
		}
		var ready []backend.Record
		for _, r := range rs {
			if r.Fields["ready"] == true {
				ready = append(ready, r)
			}
		}
		return show(ready)
	case op == "add" && len(args) == 1:
		f, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer f.Close()
		sum := sha256.New()
		size, err := io.Copy(sum, f)
		if err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		typ := mime.TypeByExtension(strings.ToLower(filepath.Ext(args[0])))
		if typ == "" {
			head := make([]byte, 512)
			n, _ := f.ReadAt(head, 0)
			typ = http.DetectContentType(head[:n])
		}
		typ, _, _ = strings.Cut(typ, ";")
		in := files.Info{Name: filepath.Base(args[0]), Type: typ, Size: size, SHA256: hex.EncodeToString(sum.Sum(nil))}
		if err := c.Storage.Takes(in.Type, in.Size, in.SHA256); err != nil {
			return err
		}
		if rid == "" {
			rid = randomRequestID()
		}
		r, err := api.Create(ctx, id, c.Name, map[string]any{"name": in.Name, "type": in.Type, "size": strconv.FormatInt(in.Size, 10), "sha256": in.SHA256}, rid)
		if err != nil {
			return err
		}
		if r.Fields["ready"] != true {
			if err := store.Put(ctx, files.Key(c.Name, r.ID), in, f); err != nil && !errors.Is(err, files.ErrExists) {
				return errors.Join(err, api.Delete(ctx, id, c.Name, r.ID))
			}
			if r, err = api.Update(ctx, id, c.Name, r.ID, map[string]any{"ready": true}); err != nil {
				return err
			}
		}
		return show([]backend.Record{r})
	case op == "get" && (len(args) == 1 || len(args) == 2):
		r, err := api.Get(ctx, id, c.Name, args[0])
		if err != nil {
			return err
		}
		src, _, err := store.Open(ctx, files.Key(c.Name, r.ID))
		if err != nil {
			return err
		}
		defer src.Close()
		name, _ := r.Fields["name"].(string)
		// The name came from a client: only its last part, in this directory.
		path := filepath.Base(filepath.FromSlash(strings.ReplaceAll(name, `\`, "/")))
		if len(args) == 2 {
			path = args[1]
		}
		dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		n, err := io.Copy(dst, src)
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		fmt.Printf("✓ %s · %d bytes\n", path, n)
		return nil
	case op == "rm" && len(args) == 1:
		if err := api.Delete(ctx, id, c.Name, args[0]); err != nil {
			return err
		}
		if err := store.Delete(ctx, files.Key(c.Name, args[0])); err != nil {
			return err
		}
		fmt.Println("✓ deleted", args[0])
		return nil
	}
	return usage
}
