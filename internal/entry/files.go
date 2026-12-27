package entry

import (
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"nshc/internal/backend"
	"nshc/internal/files"
	"nshc/internal/model"
)

// urlTTL is how long an address to upload to or read from works.
const urlTTL = 15 * time.Minute

func (h *Handler) storage(name string) *model.Collection {
	for _, c := range h.o.Storages {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (h *Handler) clock() time.Time { return time.UnixMilli(h.o.Now()) }

func invalid(w http.ResponseWriter, detail string) {
	writeJSON(w, 400, map[string]string{"error": "invalid", "detail": detail})
}

func fileInfo(r backend.Record) files.Info {
	str := func(k string) string { s, _ := r.Fields[k].(string); return s }
	n, _ := strconv.ParseInt(str("size"), 10, 64)
	return files.Info{Name: str("name"), Type: str("type"), Size: n, SHA256: str("sha256")}
}

// publicFile is the client's view of a file.
func publicFile(r backend.Record) map[string]any {
	in := fileInfo(r)
	return map[string]any{"id": r.ID, "name": in.Name, "type": in.Type, "size": in.Size, "sha256": in.SHA256,
		"request_id": r.RequestID, "created_at": r.CreatedAt, "updated_at": r.UpdatedAt}
}

// fileFields turns what a client says of a file into the fields of its
// record, or says why the storage does not take it.
func fileFields(st *model.Storage, in map[string]any) (map[string]any, error) {
	for k := range in {
		switch k {
		case "name", "type", "size", "sha256":
		default:
			return nil, fmt.Errorf("%s: unknown or read-only field", k)
		}
	}
	typ, _ := in["type"].(string)
	sum, _ := in["sha256"].(string)
	size, _ := in["size"].(float64)
	if size != math.Trunc(size) || math.Abs(size) > 1<<53 {
		size = 0 // refused below
	}
	if err := st.Takes(typ, int64(size), sum); err != nil {
		return nil, err
	}
	return map[string]any{"name": in["name"], "type": typ, "size": strconv.FormatInt(int64(size), 10), "sha256": sum}, nil
}

// file answers what a storage has beyond a collection, and reports whether
// it did; the rest is left to the collection's routes.
func (h *Handler) file(w http.ResponseWriter, r *http.Request, id *backend.Identity, st *model.Collection, parts []string) bool {
	ctx, api, store := r.Context(), h.b.API(), h.o.Files
	switch {
	case r.Method == http.MethodPost && len(parts) == 2:
		var in struct {
			RequestID any            `json:"request_id"`
			Fields    map[string]any `json:"fields"`
		}
		if !body(r, &in) || in.Fields == nil {
			invalid(w, "body must be an object")
			return true
		}
		rid, _ := in.RequestID.(string)
		if len(rid) < 1 || len(rid) > 64 {
			invalid(w, "request_id required")
			return true
		}
		fields, err := fileFields(st.Storage, in.Fields)
		if err != nil {
			invalid(w, err.Error())
			return true
		}
		rec, err := api.Create(ctx, id, st.Name, fields, rid)
		if err != nil {
			failErr(w, err)
			return true
		}
		out := publicFile(rec)
		if rec.Fields["ready"] != true {
			key, info := files.Key(st.Name, rec.ID), fileInfo(rec)
			to, headers := "/api/"+key+"/content", map[string]string{"content-type": info.Type}
			if s, ok := store.(files.Signer); ok {
				if to, headers, err = s.SignPut(ctx, key, info, urlTTL); err != nil {
					h.broken(w, err)
					return true
				}
			}
			out["upload"] = map[string]any{"url": to, "method": "PUT", "headers": headers}
		}
		writeJSON(w, 201, out)
		return true
	case r.Method == http.MethodPatch:
		fail(w, 405, "method_not_allowed") // a file does not change
		return true
	case r.Method == http.MethodDelete && len(parts) == 3:
		// The record first: a file without one is out of reach, a record
		// without its file would be a broken entry in the list.
		if err := api.Delete(ctx, id, st.Name, parts[2]); err != nil {
			failErr(w, err)
		} else if err := store.Delete(ctx, files.Key(st.Name, parts[2])); err != nil {
			h.broken(w, err)
		} else {
			writeJSON(w, 200, map[string]bool{"ok": true})
		}
		return true
	case len(parts) != 4:
		return false
	}

	rec, err := api.Get(ctx, id, st.Name, parts[2])
	if err != nil {
		failErr(w, err)
		return true
	}
	key, info, ready := files.Key(st.Name, rec.ID), fileInfo(rec), rec.Fields["ready"] == true
	switch route := r.Method + " " + parts[3]; route {
	case "GET url":
		if !ready {
			fail(w, 404, "not_found_or_forbidden")
			return true
		}
		until := h.clock().Add(urlTTL)
		var to string
		switch s := store.(type) {
		case files.Signer:
			to, err = s.SignGet(ctx, key, info, urlTTL)
		case ticketer:
			var q url.Values
			q, err = s.Ticket(key, info, until)
			to = "/api/" + key + "/content?" + q.Encode()
		default:
			err = fmt.Errorf("%T gives no addresses", store)
		}
		if err != nil {
			h.broken(w, err)
			return true
		}
		writeJSON(w, 200, map[string]any{"url": to, "expires_at": until.UnixMilli()})
	case "PUT content":
		if _, direct := store.(files.Signer); direct {
			fail(w, 405, "method_not_allowed") // the address of the create takes it
			return true
		}
		// The bytes have no write gate of their own.
		state, moved, err := h.b.State(ctx)
		switch {
		case err != nil:
			h.broken(w, err)
			return true
		case state == backend.StateMoved:
			writeJSON(w, 409, &backend.APIError{Status: 409, Code: "moved", Location: moved})
			return true
		case state != backend.StateOpen:
			fail(w, 409, "frozen")
			return true
		}
		if !ready {
			err := files.ErrMismatch
			if r.ContentLength == info.Size {
				err = store.Put(ctx, key, info, r.Body)
			}
			if errors.Is(err, files.ErrMismatch) {
				invalid(w, "the content does not match the size and sha256 given for it")
				return true
			}
			if err != nil && !errors.Is(err, files.ErrExists) {
				h.broken(w, err)
				return true
			}
			// Deleted while its content was on the way: nothing would ever
			// remove it.
			if _, err := api.Get(ctx, id, st.Name, rec.ID); err != nil {
				_ = store.Delete(ctx, key)
				failErr(w, err)
				return true
			}
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case "POST ready":
		state, moved, err := h.b.State(ctx)
		switch {
		case err != nil:
			h.broken(w, err)
			return true
		case state == backend.StateMoved:
			writeJSON(w, 409, &backend.APIError{Status: 409, Code: "moved", Location: moved})
			return true
		case state != backend.StateOpen && state != backend.StateProbe:
			fail(w, 409, "frozen")
			return true
		}
		if ready {
			if state == backend.StateProbe {
				if _, err = api.Update(ctx, id, st.Name, rec.ID, map[string]any{"ready": true}); err != nil {
					failErr(w, err)
					return true
				}
			}
			writeJSON(w, 200, publicFile(rec))
			return true
		}
		err = store.Check(ctx, key, info)
		if errors.Is(err, files.ErrNotFound) || errors.Is(err, files.ErrMismatch) {
			fail(w, 409, "not_uploaded")
			return true
		}
		if err != nil {
			h.broken(w, err)
			return true
		}
		if rec, err = api.Update(ctx, id, st.Name, rec.ID, map[string]any{"ready": true}); err != nil {
			failErr(w, err)
			return true
		}
		writeJSON(w, 200, publicFile(rec))
	default:
		fail(w, 405, "method_not_allowed")
	}
	return true
}

func (h *Handler) broken(w http.ResponseWriter, err error) {
	log.Printf("files: %v", err)
	fail(w, 500, "internal")
}

// ticketer is a store whose files this entry serves itself.
type ticketer interface {
	Ticket(key string, in files.Info, until time.Time) (url.Values, error)
	Admits(key string, q url.Values, now time.Time) bool
}

// serveFile answers a read address. The address is the permission: it was
// given to the owner, names one file and runs out.
func (h *Handler) serveFile(w http.ResponseWriter, r *http.Request, key string) {
	t, ok := h.o.Files.(ticketer)
	q := r.URL.Query()
	if !ok || !t.Admits(key, q, h.clock()) {
		fail(w, 403, "forbidden")
		return
	}
	f, _, err := h.o.Files.Open(r.Context(), key)
	if errors.Is(err, files.ErrNotFound) {
		fail(w, 404, "not_found_or_forbidden")
		return
	}
	if err != nil {
		h.broken(w, err)
		return
	}
	defer f.Close()
	seek, ok := f.(io.ReadSeeker)
	if !ok {
		h.broken(w, fmt.Errorf("%T cannot seek", f))
		return
	}
	hd := w.Header()
	hd.Set("content-type", q.Get("t"))
	hd.Set("content-disposition", files.Disposition(q.Get("n")))
	hd.Set("cache-control", "private, max-age=600")
	hd.Set("x-content-type-options", "nosniff")
	// The file came from a member and shares the app's origin: a page or an
	// SVG among them must not run there. A browser's PDF viewer cannot work so.
	if q.Get("t") != "application/pdf" {
		hd.Set("content-security-policy", "sandbox; default-src 'none'")
	}
	http.ServeContent(w, r, "", time.Time{}, seek)
}
