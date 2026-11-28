package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)

func TestMarkAndSeenPersist(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Seen("capture", "gmail:1") {
		t.Fatal("empty store has an entry")
	}
	if err := s.Mark("capture", "gmail:1", "delivered", t0); err != nil {
		t.Fatal(err)
	}
	if !s.Seen("capture", "gmail:1") || s.Seen("research", "gmail:1") {
		t.Fatal("seen is not per route")
	}
	s2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if !s2.Seen("capture", "gmail:1") {
		t.Fatal("not persisted")
	}
	info, _ := os.Stat(p)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode %v", info.Mode().Perm())
	}
}

func TestPrune(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "state.json"))
	_ = s.Mark("capture", "old", "delivered", t0.Add(-40*24*time.Hour))
	_ = s.Mark("capture", "new", "delivered", t0)
	n, err := s.Prune(30*24*time.Hour, t0)
	if err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
	if s.Seen("capture", "old") || !s.Seen("capture", "new") {
		t.Fatal("prune removed the wrong entry")
	}
}

func TestCorruptFileIsAnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	_ = os.WriteFile(p, []byte("{not json"), 0o600)
	if _, err := Open(p); err == nil {
		t.Fatal("corrupt state accepted (it would re-deliver everything)")
	}
}

func TestMissingDirIsCreated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nested", "dir", "state.json")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Mark("capture", "x", "adopted", t0); err != nil {
		t.Fatal(err)
	}
}

func TestCount(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "state.json"))
	_ = s.Mark("a", "1", "delivered", t0)
	_ = s.Mark("b", "1", "adopted", t0)
	if s.Count() != 2 {
		t.Fatalf("count %d", s.Count())
	}
}
