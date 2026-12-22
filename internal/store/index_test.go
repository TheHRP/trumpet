package store

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCurrentIndexPointerRoundTrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const address = "feed-A"
	first := "0123456789abcdef0123456789abcdef01234567"
	second := "89abcdef0123456789abcdef0123456789abcdef"

	if _, found, err := s.ReadCurrentIndex(address); err != nil || found {
		t.Fatalf("empty pointer: found=%v err=%v", found, err)
	}
	if err := s.WriteCurrentIndex(address, first); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.ReadCurrentIndex(address)
	if err != nil || !found || got != first {
		t.Fatalf("ReadCurrentIndex = %q, %v, %v; want %q", got, found, err, first)
	}
	if err := s.WriteCurrentIndex(address, second); err != nil {
		t.Fatal(err)
	}
	got, found, err = s.ReadCurrentIndex(address)
	if err != nil || !found || got != second {
		t.Fatalf("after replace = %q, %v, %v; want %q", got, found, err, second)
	}
	pointer, err := s.CurrentIndexPath(address)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pointer + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary pointer remains: %v", err)
	}
	if info, err := os.Stat(pointer); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("pointer is not a regular file: %v", err)
	}
}

func TestIndexVersionPathsStayInside(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	valid := "0123456789abcdef0123456789abcdef01234567"
	if _, err := s.IndexVersionDir("feed-A", valid); err != nil {
		t.Fatalf("valid version path: %v", err)
	}
	for _, bad := range []string{"../escape", "0123", "GG23456789abcdef0123456789abcdef01234567", "0123456789abcdef0123456789abcdef0123456g"} {
		if _, err := s.IndexVersionDir("feed-A", bad); err == nil {
			t.Fatalf("IndexVersionDir accepted %q", bad)
		}
	}
	if _, err := s.IndexVersionDir("../escape", valid); err == nil {
		t.Fatal("IndexVersionDir accepted an escaping feed address")
	}
	if err := s.WriteCurrentIndex("feed-A", "../escape"); err == nil {
		t.Fatal("WriteCurrentIndex accepted an escaping info hash")
	}
	if err := s.RemoveIndexVersion("feed-A", "../escape"); err == nil {
		t.Fatal("RemoveIndexVersion accepted an escaping info hash")
	}
}

func TestIndexRemovalRejectsSymlinkedVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs extra privileges on Windows")
	}
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	victim := filepath.Join(s.Root(), "victim")
	if err := os.MkdirAll(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "keep"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	indexDir := filepath.Join(s.Root(), "feeds", "feed-A", "index")
	if err := os.MkdirAll(indexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	infoHash := "0123456789abcdef0123456789abcdef01234567"
	if err := os.Symlink(victim, filepath.Join(indexDir, infoHash)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IndexVersionDir("feed-A", infoHash); err == nil {
		t.Fatal("IndexVersionDir accepted a symlink")
	}
	if err := s.RemoveIndexVersion("feed-A", infoHash); err == nil {
		t.Fatal("RemoveIndexVersion accepted a symlink")
	}
	if err := os.Symlink(victim, filepath.Join(indexDir, ".scratch-"+infoHash)); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveIndexScratch("feed-A", infoHash); err == nil {
		t.Fatal("RemoveIndexScratch accepted a symlink")
	}
	if _, err := os.Stat(filepath.Join(victim, "keep")); err != nil {
		t.Fatalf("symlink target was removed: %v", err)
	}
}
