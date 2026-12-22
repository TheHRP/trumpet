package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiskUseCountsLogicalFileSizes(t *testing.T) {
	s := openTestStore(t)
	first := strings.Repeat("5", 40)
	second := strings.Repeat("6", 40)

	writeTestFile(t, filepath.Join(s.Root(), first, "manifest"), 100)
	writeTestFile(t, filepath.Join(s.Root(), first, "ab", "file"), 250)
	writeTestFile(t, filepath.Join(s.Root(), second, "manifest"), 7)
	writeTestFile(t, filepath.Join(s.Root(), "feeds", "feed", "state"), 11)
	writeTestFile(t, filepath.Join(s.Root(), "unknown"), 5)

	usage, err := s.DiskUsage()
	if err != nil {
		t.Fatalf("DiskUsage: %v", err)
	}
	if got, want := usage.Datasets[first], int64(350); got != want {
		t.Errorf("dataset %s bytes = %d, want %d", first, got, want)
	}
	if got, want := usage.Datasets[second], int64(7); got != want {
		t.Errorf("dataset %s bytes = %d, want %d", second, got, want)
	}
	if len(usage.Datasets) != 2 {
		t.Errorf("Datasets has %d entries, want 2: %v", len(usage.Datasets), usage.Datasets)
	}
	wantTotal := int64(len(MarkerContents)) + 350 + 7 + 11 + 5 // lock is empty
	if usage.Total != wantTotal {
		t.Errorf("total bytes = %d, want %d", usage.Total, wantTotal)
	}

	bytes, err := s.DatasetDiskUse(first)
	if err != nil {
		t.Fatalf("DatasetDiskUse: %v", err)
	}
	if bytes != 350 {
		t.Errorf("DatasetDiskUse = %d, want 350", bytes)
	}
	if bytes, err := s.DatasetDiskUse(strings.Repeat("7", 40)); err != nil || bytes != 0 {
		t.Errorf("DatasetDiskUse(absent) = %d, %v; want 0, nil", bytes, err)
	}
}

func TestDiskUseDoesNotFollowSymlinks(t *testing.T) {
	s := openTestStore(t)
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "large"), 1<<20)

	id := strings.Repeat("8", 40)
	dataset := filepath.Join(s.Root(), id)
	if err := os.MkdirAll(dataset, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dataset, "outside-link")); err != nil {
		t.Skipf("cannot create symbolic links on this target: %v", err)
	}
	usage, err := s.DiskUsage()
	if err != nil {
		t.Fatal(err)
	}
	if usage.Total >= 1<<20 {
		t.Fatalf("disk use followed a symbolic link: total = %d", usage.Total)
	}
}
