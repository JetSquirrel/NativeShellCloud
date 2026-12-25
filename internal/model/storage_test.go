package model

import (
	"strings"
	"testing"
)

func storageApp(t *testing.T, expr string) (*App, error) {
	t.Helper()
	return Parse("cloud.ts", `import { app, auth, collection, field, storage } from 'nsh-cloud'
export default app({ auth: auth.emailOTP(), photos: `+expr+` })
`)
}

func TestStorage(t *testing.T) {
	a, err := storageApp(t, `storage({ types: ['image/*', 'application/pdf'], maxSize: '20MB' }).owner()`)
	if err != nil {
		t.Fatal(err)
	}
	s := a.Storages()[0].Storage
	if s.MaxSize != 20_000_000 || len(s.Types) != 2 {
		t.Fatalf("%+v", s)
	}
	sum := strings.Repeat("a", 64)
	for _, tc := range []struct {
		typ  string
		size int64
		sum  string
		ok   bool
	}{
		{"image/png", 1, sum, true}, {"image/heic", 20_000_000, sum, true}, {"application/pdf", 5, sum, true},
		{"text/html", 5, sum, false}, {"imagex/png", 5, sum, false}, {"image/*", 5, sum, false}, {"image/png; x=1", 5, sum, false},
		{"image/png", 0, sum, false}, {"image/png", 20_000_001, sum, false}, {"image/png", 5, strings.ToUpper(sum), false},
	} {
		if err := s.Takes(tc.typ, tc.size, tc.sum); (err == nil) != tc.ok {
			t.Errorf("Takes(%s, %d) = %v", tc.typ, tc.size, err)
		}
	}
	// The sample every migration writes and removes is a valid create.
	c := a.Collection("photos")
	if _, err := NormalizeFields(c, c.Sample("nshc probe"), false); err != nil {
		t.Error(err)
	}
	if req := a.Required(); req[CapStorage] == "" {
		t.Errorf("required: %v", req)
	}

	for expr, want := range map[string]string{
		`storage({ types: ['image/*'] })`:                            "needs maxSize",
		`storage({ maxSize: '200MB' })`:                              "exceeds 100MB",
		`storage({ maxSize: 20 })`:                                   "is a string",
		`storage({ maxSize: '20 MB' })`:                              "whole number",
		`storage({ maxSize: '1MB', types: ['image'] })`:              "media type",
		`storage({ maxSize: '1MB', public: true })`:                  "unknown storage option",
		`storage({ maxSize: '1MB' }).owner({ enforce: 'database' })`: "takes no options",
		`storage({ maxSize: '1MB' }).publicRead()`:                   ".owner() and nothing else",
		`storage()`: "must be storage(",
	} {
		if _, err := storageApp(t, expr); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", expr, err, want)
		}
	}
}

// The limits are a setting of the entry; that a name holds files is the model.
func TestStorageLimitsAreNotTheModel(t *testing.T) {
	a, _ := storageApp(t, `storage({ maxSize: '1MB' })`)
	b, _ := storageApp(t, `storage({ maxSize: '2MB', types: ['image/*'] }).owner()`)
	c, _ := storageApp(t, `collection({ title: field.string().max(9) })`)
	if a.Digest() != b.Digest() {
		t.Error("changing a limit changed the digest")
	}
	if b.Storages()[0].Storage.MaxSize != 2_000_000 {
		t.Error("Digest changed the app")
	}
	if _, err := Evolution(a, c); err == nil || !strings.Contains(err.Error(), "between a collection and a storage") {
		t.Errorf("a storage became a collection: %v", err)
	}
	both, err := Parse("cloud.ts", `import { app, auth, collection, field, storage } from 'nsh-cloud'
export default app({ auth: auth.emailOTP(), photos: collection({ title: field.string().max(9) }), files: storage({ maxSize: '1MB' }) })
`)
	if err != nil {
		t.Fatal(err)
	}
	if ch, err := Evolution(c, both); err != nil || len(ch) != 1 || ch[0].Collection != "files" {
		t.Errorf("adding a storage to a deployed app: %v %v", ch, err)
	}
}
