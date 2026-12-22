package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"
)

// TrimSet is exactly the set removed by ECMAScript String.prototype.trim:
// WhiteSpace (TAB, VT, FF, SP, NBSP, ZWNBSP, Zs) plus LineTerminator
// (LF, CR, LS, PS). U+0085 is deliberately absent, as in JS.
// Generators turn this list into SQLite trim(x, char(...)) and
// PostgreSQL btrim(x, chr(...)||...) so all three ends agree.
var TrimSet = []rune{
	0x0009, 0x000A, 0x000B, 0x000C, 0x000D, 0x0020, 0x00A0, 0x1680,
	0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007,
	0x2008, 0x2009, 0x200A, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000,
	0xFEFF,
}

var trimCutset = string(TrimSet)

// NormalizeString applies the field's normalization (trim only; no NFC).
func NormalizeString(f *Field, s string) string {
	if f.Trim {
		return strings.Trim(s, trimCutset)
	}
	return s
}

// CodePoints counts Unicode code points, matching SQLite length() on TEXT,
// PostgreSQL char_length() and JS [...s].length.
func CodePoints(s string) int { return utf8.RuneCountInString(s) }

// RequestHash is the digest of a normalized create payload. It is stored with
// the row and never changes, so a retried create is checked against what was
// first sent, not against the row's current values. The canonical text is one
// line per field in model order: "name:s:<code points>:<value>\n" for strings
// and "name:b:true|false\n" for booleans. A field at its default (a boolean's
// declared default, the empty string) has no line, so a field added to the
// model later leaves the hash of every earlier request as it was, and an
// entry that does not know the field yet computes the same hash as one that
// does. The Worker (JS) and the PostgreSQL trigger build the same text, so
// hashes survive a migration.
func RequestHash(c *Collection, fields map[string]any) string {
	var b strings.Builder
	for _, f := range c.Fields {
		switch v := fields[f.Name].(type) {
		case bool:
			if v == (f.Default != nil && *f.Default) {
				continue
			}
			fmt.Fprintf(&b, "%s:b:%t\n", f.Name, v)
		case string:
			if v == "" {
				continue
			}
			fmt.Fprintf(&b, "%s:s:%d:%s\n", f.Name, CodePoints(v), v)
		}
	}
	h := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(h[:])
}

// ValidationError is returned for client input that violates the model.
type ValidationError struct{ Field, Msg string }

func (e *ValidationError) Error() string { return e.Field + ": " + e.Msg }

// NormalizeFields validates and normalizes a create (partial=false) or
// update (partial=true) payload. Unknown or system fields are rejected.
func NormalizeFields(c *Collection, in map[string]any, partial bool) (map[string]any, error) {
	out := map[string]any{}
	for k, v := range in {
		f := c.Field(k)
		if f == nil {
			return nil, &ValidationError{k, "unknown or read-only field"}
		}
		switch f.Type {
		case "string":
			s, ok := v.(string)
			if !ok {
				return nil, &ValidationError{k, "must be a string"}
			}
			if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
				return nil, &ValidationError{k, "invalid text"}
			}
			s = NormalizeString(f, s)
			n := CodePoints(s)
			if n < f.Min || n > f.Max {
				return nil, &ValidationError{k, fmt.Sprintf("length %d outside [%d, %d] code points", n, f.Min, f.Max)}
			}
			out[k] = s
		case "boolean":
			b, ok := v.(bool)
			if !ok {
				return nil, &ValidationError{k, "must be true or false"}
			}
			out[k] = b
		}
	}
	if !partial {
		for i := range c.Fields {
			f := &c.Fields[i]
			if _, ok := out[f.Name]; ok {
				continue
			}
			if f.Type == "boolean" {
				out[f.Name] = *f.Default
				continue
			}
			if f.Min == 0 {
				out[f.Name] = "" // a string that may be empty defaults to empty
				continue
			}
			return nil, &ValidationError{f.Name, "required"}
		}
	}
	if partial && len(out) == 0 {
		return nil, &ValidationError{"", "empty update"}
	}
	return out, nil
}
