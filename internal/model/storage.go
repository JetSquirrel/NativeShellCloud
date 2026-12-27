package model

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Storage makes a collection a store of files. The collection holds one
// record per file (storageFields), so who owns a file, who may write, how a
// create is retried and how a migration compares both ends are decided by
// the same code as for records. The bytes are elsewhere, under the record's
// id (internal/files).
type Storage struct {
	// Types are the media types it takes ("image/png", "image/*"); empty: any.
	Types []string `json:"types,omitempty"`
	// MaxSize is the largest file it takes, in bytes.
	MaxSize int64 `json:"max_size,omitempty"`
}

// MaxFileSize bounds every storage: Cloudflare refuses a larger request body
// on its Free and Pro plans, and a file reaches R2 through the Worker.
const MaxFileSize = 100_000_000

// storageFields are the fields of the collection behind a storage. The size
// is a decimal string, since a collection has no numbers; the entries show
// it as one. ready turns true once the bytes are there and were checked.
func storageFields() []Field {
	no := false
	return []Field{
		{Name: "name", Type: "string", Trim: true, Min: 1, Max: 255},
		{Name: "type", Type: "string", Min: 3, Max: 127},
		{Name: "size", Type: "string", Min: 1, Max: 12},
		{Name: "sha256", Type: "string", Min: 64, Max: 64},
		{Name: "ready", Type: "boolean", Default: &no},
	}
}

// MediaTypePattern is what a file's type must match, in the entry function
// and in the generated Worker.
const MediaTypePattern = `^[a-z0-9][a-z0-9!#$&^_.+-]*/[a-z0-9][a-z0-9!#$&^_.+-]*$`

var (
	fileTypeRe  = regexp.MustCompile(MediaTypePattern)
	sizeRe      = regexp.MustCompile(`^([1-9][0-9]{0,8})(KB|MB)$`)
	mediaTypeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]*/([a-z0-9][a-z0-9!#$&^_.+-]*|\*)$`)
	sha256Re    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (c *compiler) storage(name string, pos Pos, steps []step) (*Collection, error) {
	usage := name + " must be storage({ maxSize: '20MB', types: ['image/*'] }); types may be left out"
	if steps[0].name != "" || !steps[0].call || len(steps[0].args) != 1 || steps[0].args[0].kind != nObject {
		return nil, c.errf(pos, "%s", usage)
	}
	st := &Storage{}
	for _, pr := range steps[0].args[0].props {
		switch pr.key {
		case "maxSize":
			if pr.val.kind != nString {
				return nil, c.errf(pr.pos, "maxSize is a string such as '20MB' or '500KB'")
			}
			m := sizeRe.FindStringSubmatch(pr.val.str)
			if m == nil {
				return nil, c.errf(pr.pos, "maxSize %q must be a whole number of KB or MB, such as '20MB'", pr.val.str)
			}
			n, _ := strconv.ParseInt(m[1], 10, 64)
			if n *= 1000; m[2] == "MB" {
				n *= 1000
			}
			if n > MaxFileSize {
				return nil, c.errf(pr.pos, "maxSize %s exceeds 100MB, the largest request Cloudflare takes on its Free and Pro plans", pr.val.str)
			}
			st.MaxSize = n
		case "types":
			if pr.val.kind != nArray || len(pr.val.args) == 0 {
				return nil, c.errf(pr.pos, "types is a list of media types, such as ['image/*', 'application/pdf']")
			}
			for _, a := range pr.val.args {
				if a.kind != nString || !mediaTypeRe.MatchString(a.str) {
					return nil, c.errf(a.pos, "a media type is a lowercase string such as 'image/png' or 'image/*'")
				}
				if slices.Contains(st.Types, a.str) {
					return nil, c.errf(a.pos, "media type %q is listed twice", a.str)
				}
				st.Types = append(st.Types, a.str)
			}
		default:
			return nil, c.errf(pr.pos, "unknown storage option %q; supported: maxSize, types", pr.key)
		}
	}
	if st.MaxSize == 0 {
		return nil, c.errf(pos, "storage %s needs maxSize, such as '20MB'", name)
	}
	for i, s := range steps[1:] {
		if !s.call || s.name != "owner" || i > 0 {
			return nil, c.errf(s.pos, "storage %s takes .owner() and nothing else", name)
		}
		if len(s.args) != 0 {
			return nil, c.errf(s.pos, "owner() of a storage takes no options: the files are not in the database, so the database cannot guard them")
		}
	}
	return &Collection{Name: name, Access: "owner", Enforce: "app", Fields: storageFields(), Storage: st, Pos: pos}, nil
}

// Storages lists the collections that hold files.
func (a *App) Storages() []*Collection {
	var out []*Collection
	for i := range a.Collections {
		if a.Collections[i].Storage != nil {
			out = append(out, &a.Collections[i])
		}
	}
	return out
}

// Takes says why the storage does not take a file, or nil.
func (s *Storage) Takes(mediaType string, size int64, sha256 string) error {
	if !fileTypeRe.MatchString(mediaType) {
		return &ValidationError{"type", "must be a media type in lowercase, such as image/png"}
	}
	if major, _, _ := strings.Cut(mediaType, "/"); len(s.Types) > 0 && !slices.Contains(s.Types, mediaType) && !slices.Contains(s.Types, major+"/*") {
		return &ValidationError{"type", "takes " + strings.Join(s.Types, ", ") + ", not " + mediaType}
	}
	if size < 1 || size > s.MaxSize {
		return &ValidationError{"size", fmt.Sprintf("must be 1 to %d bytes", s.MaxSize)}
	}
	if !sha256Re.MatchString(sha256) {
		return &ValidationError{"sha256", "must be 64 lowercase hexadecimal digits"}
	}
	return nil
}

// Sample is a valid create for the collection, with text in every string
// clamped to [Min, Max], for the checks that write a record to see it refused
// or removed.
func (c *Collection) Sample(text string) map[string]any {
	if c.Storage != nil {
		return map[string]any{"name": text, "type": "application/octet-stream", "size": "1", "sha256": strings.Repeat("0", 64)}
	}
	out := map[string]any{}
	for _, f := range c.Fields {
		if f.Type == "string" {
			s := text
			if f.Trim {
				s = strings.TrimSpace(s)
			}
			rs := []rune(s)
			if f.Max > 0 && len(rs) > f.Max {
				rs = rs[:f.Max]
			}
			s = string(rs)
			if f.Trim {
				s = strings.TrimSpace(s)
			}
			if n := len([]rune(s)); n < f.Min {
				s += strings.Repeat("a", f.Min-n)
			}
			out[f.Name] = s
		}
	}
	return out
}
