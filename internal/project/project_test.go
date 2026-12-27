package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileStoreLock(t *testing.T) {
	dir := t.TempDir()
	s := FileStore{Dir: dir}
	if !processAlive(os.Getpid()) {
		t.Fatal("processAlive(os.Getpid()) = false, want true")
	}
	unlock, err := s.Lock("deploy")
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	if _, err := s.Lock("migrate"); err == nil || !strings.Contains(err.Error(), "already holds") {
		t.Fatalf("second Lock in same process: %v", err)
	}
	unlock()
	unlock2, err := s.Lock("migrate")
	if err != nil {
		t.Fatalf("Lock after unlock: %v", err)
	}
	unlock2()
}

func TestNextNameNeverReusesANumber(t *testing.T) {
	s := &State{}
	if got := s.NextName("cf"); got != "cf-01" {
		t.Fatalf("first name = %s", got)
	}
	s.Targets = []Target{{Name: "cf-01"}, {Name: "aws-07"}, {Name: "cf-03", Status: "destroyed"}, {Name: "cf-x"}, {Name: "nsh-cf-09"}}
	for prefix, want := range map[string]string{"cf": "cf-04", "aws": "aws-08", "nsh-cf": "nsh-cf-10", "gcp": "gcp-01"} {
		if got := s.NextName(prefix); got != want {
			t.Errorf("NextName(%s) = %s, want %s", prefix, got, want)
		}
	}
}

func TestStateRoundTripAndLock(t *testing.T) {
	dir := t.TempDir()
	fs := FileStore{Dir: dir}
	s, err := fs.Load()
	if err != nil || len(s.Targets) != 0 {
		t.Fatalf("empty state: %v %v", s, err)
	}
	s.Active = "cf-01"
	s.Targets = []Target{{Name: "cf-01", Kind: "cf", Status: "active"}}
	if err := fs.Save(s); err != nil {
		t.Fatal(err)
	}
	if got, err := fs.Load(); err != nil || got.ActiveTarget() == nil || got.ActiveTarget().Kind != "cf" {
		t.Fatalf("reload: %v %v", got, err)
	}
	unlock, err := fs.Lock("deploy")
	if err != nil {
		t.Fatal(err)
	}
	// This process holds it and is alive: a second taker is refused.
	if _, err := fs.Lock("migrate"); err == nil {
		t.Fatal("the lock was taken twice")
	}
	unlock()
	unlock2, err := fs.Lock("migrate")
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	unlock2()
	// A lock left by a process that no longer exists is taken over.
	if err := os.WriteFile(filepath.Join(dir, ".nshc", "lock"), []byte("999999999 deploy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock3, err := fs.Lock("deploy")
	if err != nil {
		t.Fatalf("abandoned lock: %v", err)
	}
	unlock3()
}

func TestInitSiteAndSiteDigest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "My Site")
	if err := InitSite(dir, "not-an-email"); err == nil {
		t.Fatal("a bad owner address was accepted")
	}
	if err := InitSite(dir, "Owner@Example.com"); err != nil {
		t.Fatal(err)
	}
	if err := InitSite(dir, "owner@example.com"); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("second init: %v", err)
	}
	p, err := Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.App.Site == nil || p.App.Site.Dir != "site" || len(p.App.Collections) != 0 {
		t.Fatalf("model: %+v", p.App)
	}
	if len(p.Members.Members) != 1 || p.Members.Members[0].Email != "owner@example.com" {
		t.Fatalf("members: %+v", p.Members)
	}
	d1, n, err := p.SiteDigest()
	if err != nil || n != 2 {
		t.Fatalf("digest: %d files, %v", n, err)
	}
	// Dot files are never served, so they are not part of the site.
	if err := os.WriteFile(filepath.Join(dir, "site", ".secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d, n, _ := p.SiteDigest(); d != d1 || n != 2 {
		t.Fatalf("a dot file changed the digest (%d files)", n)
	}
	if err := os.WriteFile(filepath.Join(dir, "site", "a.css"), []byte("b{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d, n, _ := p.SiteDigest(); d == d1 || n != 3 {
		t.Fatalf("a new file did not change the digest (%d files)", n)
	}
	if err := os.Remove(filepath.Join(dir, "site", "index.html")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.SiteDigest(); err == nil {
		t.Fatal("a site without index.html has a digest")
	}
}
