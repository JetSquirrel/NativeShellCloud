package project

import (
	"os"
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
