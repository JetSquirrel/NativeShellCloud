package migrate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"nshc/internal/backend"
	"nshc/internal/files"
	"nshc/internal/model"
	"nshc/internal/project"
	"nshc/internal/provider"
)

// Files opens the files of a target, nil for one that has none.
func (e *Env) Files(ctx context.Context, t *project.Target) (files.Store, error) {
	return provider.OpenFiles(ctx, e.site(), t)
}

// filesUnreachable says why the app could not exchange files with a target
// of this kind, "" when it can. Another host than the entry is one its
// manifest has to list, and a build that is installed already keeps its own.
func (e *Env) filesUnreachable(kind string) string {
	host := provider.FilesHost(kind, e.Creds)
	if len(e.P.App.Storages()) == 0 || host == "" || project.Reaches(e.Dir, host) {
		return ""
	}
	return `nsh.json does not let the app reach S3, where it uploads and reads files on AWS: add "*.` + provider.S3Domain + `" to capabilities.network.hosts and ship that build`
}

// wantFiles lists the files a snapshot speaks of: those that are ready. One
// whose upload was never finished is a record without content, on the target
// as on the source.
func wantFiles(app *model.App, s *backend.Snapshot) (map[string]files.Info, int64) {
	out, total := map[string]files.Info{}, int64(0)
	for _, st := range app.Storages() {
		for _, r := range s.Data[st.Name] {
			if r.Fields["ready"] != true {
				continue
			}
			str := func(k string) string { v, _ := r.Fields[k].(string); return v }
			n, _ := strconv.ParseInt(str("size"), 10, 64)
			out[files.Key(st.Name, r.ID)] = files.Info{Name: str("name"), Type: str("type"), Size: n, SHA256: str("sha256")}
			total += n
		}
	}
	return out, total
}

// copyFiles brings to dst every file of want that it lacks, a few at a time,
// through this machine, and returns how many it copied. The content is
// compared with the size and SHA-256 its record names while it is written.
// gone says that a file missing from src is one deleted since want was made.
// compared holds the files this migration has compared already: they are not
// compared again, and those of this call are added. A file never changes under
// its key, so once is enough, and the write lock does not wait for it.
func copyFiles(ctx context.Context, src, dst files.Store, want, compared map[string]files.Info, gone bool) (int, error) {
	have, err := dst.List(ctx)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type job struct {
		key string
		in  files.Info
	}
	jobs := make(chan job)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var first error
	n := 0
	for range 4 {
		wg.Go(func() {
			for j := range jobs {
				size, there := have[j.key]
				there = there && size == j.in.Size && dst.Check(ctx, j.key, j.in) == nil
				var err error
				if !there {
					err = copyFile(ctx, src, dst, j.key, j.in)
				}
				if gone && errors.Is(err, files.ErrNotFound) {
					continue
				}
				mu.Lock()
				if err == nil {
					compared[j.key] = j.in
					if !there {
						n++
					}
				} else if first == nil {
					first = fmt.Errorf("file %s: %w", j.key, err)
					cancel()
				}
				mu.Unlock()
			}
		})
	}
	var todo []job
	for key, in := range want {
		if size, ok := have[key]; ok && size == in.Size && compared[key] == in {
			continue
		}
		todo = append(todo, job{key, in})
	}
	for _, j := range todo {
		select {
		case jobs <- j:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()
	if first == nil {
		first = ctx.Err()
	}
	return n, first
}

// copyFile tries three times: a long copy meets a dropped connection.
func copyFile(ctx context.Context, src, dst files.Store, key string, in files.Info) error {
	for try := 1; ; try++ {
		err := func() error {
			r, _, err := src.Open(ctx, key)
			if err != nil {
				return err
			}
			defer r.Close()
			if err := dst.Put(ctx, key, in, r); err != nil {
				if errors.Is(err, files.ErrExists) {
					if cerr := dst.Check(ctx, key, in); cerr == nil {
						return nil
					}
					return fmt.Errorf("existing file differs from its record: %w", files.ErrMismatch)
				}
				return err
			}
			return nil
		}()
		if err == nil || errors.Is(err, files.ErrNotFound) || errors.Is(err, files.ErrMismatch) || try == 3 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(try) * time.Second):
		}
	}
}

// settleFiles makes dst hold exactly want, now that the source is frozen:
// what the copy made before the freeze lacks is added, what was deleted since
// is removed, and every file is there with its size. A file is compared with
// its record once in a migration, which for most was before the freeze.
func settleFiles(ctx context.Context, src, dst files.Store, want, compared map[string]files.Info) (added int, err error) {
	if added, err = copyFiles(ctx, src, dst, want, compared, false); err != nil {
		return added, err
	}
	have, err := dst.List(ctx)
	if err != nil {
		return added, err
	}
	for key := range have {
		if _, ok := want[key]; !ok {
			if err := dst.Delete(ctx, key); err != nil {
				return added, err
			}
		}
	}
	for key, in := range want {
		if size, ok := have[key]; !ok || size != in.Size {
			return added, fmt.Errorf("file %s is not on the target as its record describes it", key)
		}
	}
	return added, nil
}

func bytesText(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1f KB", float64(n)/1e3)
	}
	return fmt.Sprintf("%d bytes", n)
}
