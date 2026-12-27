package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/entry"
	"nshc/internal/project"
)

// TestMoveMoreThanAPage moves a member who has more records than one List
// answers, to each database and back.
func TestMoveMoreThanAPage(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"aws/dynamodb", "aws"} {
		t.Run(filepath.Base(kind), func(t *testing.T) {
			if os.Getenv("NSHC_SKIP_PG") != "" {
				t.Skip("NSHC_SKIP_PG set")
			}
			if kind == "aws/dynamodb" {
				if os.Getenv("NSHC_SKIP_DDB") != "" {
					t.Skip("NSHC_SKIP_DDB set")
				}
				if _, err := backend.EnsureDynamoLocal(ctx, os.Getenv("NSHC_DDB_ENDPOINT"), func(s string) { t.Log(s) }); err != nil {
					t.Skipf("no DynamoDB stand-in: %v", err)
				}
			} else {
				if _, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) }); err != nil {
					t.Skipf("no PostgreSQL: %v", err)
				}
			}
			dir := filepath.Join(t.TempDir(), "page"+filepath.Base(kind))
			if err := project.Init(dir, "a@x.io", "todo.example.com"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				e := newEnv(t, dir)
				if e.S.OpenMigration() != nil {
					_ = e.Abort(ctx)
					e = newEnv(t, dir)
				}
				for _, tg := range e.S.Targets {
					if tg.Kind != "cf" && tg.Status != "destroyed" {
						if err := newEnv(t, dir).Destroy(ctx, tg.Name, tg.Name == e.S.Active); err != nil {
							t.Errorf("destroy %s: %v", tg.Name, err)
						}
					}
				}
			})
			if err := newEnv(t, dir).Deploy(ctx, "cf"); err != nil {
				t.Fatal(err)
			}
			e := newEnv(t, dir)
			b, err := e.Open(ctx, e.S.ActiveTarget())
			if err != nil {
				t.Fatal(err)
			}
			A := backend.SimIdentity("cf", "a@x.io")
			if err := b.API().SignIn(ctx, A); err != nil {
				t.Fatal(err)
			}
			for i := range backend.PageSize + 1 {
				if _, err := b.API().Create(ctx, A, "todos", map[string]any{"title": fmt.Sprint("t", i)}, fmt.Sprint("r", i)); err != nil {
					t.Fatal(err)
				}
			}
			b.Close()
			if err := newEnv(t, dir).Migrate(ctx, Options{To: kind}); err != nil {
				ms := newEnv(t, dir).S.Migrations
				t.Fatalf("to %s: %v (%s)", kind, err, ms[len(ms)-1].Error)
			}
			pages(t, newEnv(t, dir))
			if err := newEnv(t, dir).Migrate(ctx, Options{To: "cf"}); err != nil {
				t.Fatalf("back to cf: %v", err)
			}
		})
	}
}

// pages reads all of the member's records over HTTP, some at a time.
func pages(t *testing.T, e *Env) {
	t.Helper()
	ctx := context.Background()
	b, err := e.Open(ctx, e.S.ActiveTarget())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	token := strings.Repeat("a", 43)
	sum := sha256.Sum256([]byte(token))
	now := backend.NowMS()
	if err := b.AddSessions(ctx, []backend.Session{{TokenHash: hex.EncodeToString(sum[:]), Email: "a@x.io", ExpiresAt: now + 60_000, CreatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	h, err := entry.New(b, entry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{500, 200} {
		seen, after := map[string]bool{}, ""
		for {
			r := httptest.NewRequest("GET", fmt.Sprintf("/api/todos?limit=%d&after=%s", limit, after), nil)
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var got struct {
				Items []struct {
					ID        string `json:"id"`
					CreatedAt int64  `json:"created_at"`
				} `json:"items"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			for _, it := range got.Items {
				if seen[it.ID] {
					t.Fatalf("%s listed twice", it.ID)
				}
				seen[it.ID] = true
				after = fmt.Sprintf("%d_%s", it.CreatedAt, it.ID)
			}
			if len(got.Items) < limit {
				break
			}
		}
		if len(seen) != backend.PageSize+1 {
			t.Errorf("limit %d: read %d records, want %d", limit, len(seen), backend.PageSize+1)
		}
	}
}
