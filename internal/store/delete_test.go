package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDeleteRemovesExactlyOneDatasetFolder(t *testing.T) {
	s := openTestStore(t)
	first := strings.Repeat("1", 40)
	second := strings.Repeat("2", 40)
	writeTestFile(t, filepath.Join(s.Root(), first, "sub", "file"), 10)
	writeTestFile(t, filepath.Join(s.Root(), second, "file"), 20)
	writeTestFile(t, filepath.Join(s.Root(), "unrelated"), 30)

	if err := s.DeleteDataset(first); err != nil {
		t.Fatalf("DeleteDataset: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), first)); !os.IsNotExist(err) {
		t.Fatalf("deleted dataset still exists, stat error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), second, "file")); err != nil {
		t.Fatalf("second dataset was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), "unrelated")); err != nil {
		t.Fatalf("unrelated file was touched: %v", err)
	}
	if err := s.DeleteDataset(first); err != nil {
		t.Fatalf("deleting an absent dataset should be idempotent: %v", err)
	}
}

func TestDeleteRefusesHostileIDs(t *testing.T) {
	s := openTestStore(t)
	held := strings.Repeat("2", 40)
	writeTestFile(t, filepath.Join(s.Root(), held, "file"), 20)

	absolute := filepath.Join(s.Root(), held)
	for _, id := range []string{
		"",
		"../x",
		absolute,
		strings.Repeat("A", 40),
		strings.Repeat("a", 20) + "/" + strings.Repeat("a", 19),
	} {
		if err := s.DeleteDataset(id); err == nil {
			t.Errorf("DeleteDataset(%q) succeeded, want refusal", id)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Root(), held, "file")); err != nil {
		t.Fatalf("hostile delete touched a dataset: %v", err)
	}
}

func TestDeleteDoesNotFollowLinksOutside(t *testing.T) {
	s := openTestStore(t)
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "keep")
	writeTestFile(t, outsideFile, 64)

	linkedDataset := strings.Repeat("3", 40)
	link := filepath.Join(s.Root(), linkedDataset)
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("cannot create symbolic links on this target: %v", err)
	}
	if err := s.DeleteDataset(linkedDataset); err == nil {
		t.Fatal("DeleteDataset followed a symbolic-link dataset path")
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("outside target was touched: %v", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("symbolic link itself should be left for the volunteer: %v", err)
	}
}

func TestDeleteRemovesLinkInsideDatasetNotItsTarget(t *testing.T) {
	s := openTestStore(t)
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "keep")
	writeTestFile(t, outsideFile, 64)

	id := strings.Repeat("4", 40)
	dataset := filepath.Join(s.Root(), id)
	if err := os.MkdirAll(dataset, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dataset, "linked-directory")); err != nil {
		t.Skipf("cannot create symbolic links on this target: %v", err)
	}
	if err := s.DeleteDataset(id); err != nil {
		t.Fatalf("DeleteDataset: %v", err)
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("delete followed a link inside the dataset: %v", err)
	}
}

func writeTestFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	contents := make([]byte, size)
	for i := range contents {
		contents[i] = byte(i % 251)
	}
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDiscardPartialKeepsTheDataset(t *testing.T) {
	s := openTestStore(t)
	id := strings.Repeat("a", 40)
	for _, dir := range []string{id, filepath.Join("partial", id)} {
		if err := os.MkdirAll(filepath.Join(s.Root(), dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // a second call finds nothing to remove
		if err := s.DiscardPartial(id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Root(), "partial", id)); !os.IsNotExist(err) {
		t.Errorf("the partial download is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), id)); err != nil {
		t.Errorf("the dataset folder is gone: %v", err)
	}
	if err := s.DiscardPartial("../" + id); err == nil {
		t.Error("accepted a path")
	}
}

// The erase of an eviction is recorded as complete only after it is flushed. A
// folder that cannot be opened cannot be flushed.
func TestDeleteFailsWhenItCannotBeFlushed(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folder permissions that hold")
	}
	s := openTestStore(t)
	id := strings.Repeat("a", 40)
	parent := filepath.Join(s.Root(), "partial")
	if err := os.MkdirAll(filepath.Join(parent, id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o300); err != nil { // its entries can still be removed
		t.Fatal(err)
	}
	defer os.Chmod(parent, 0o700)
	for range 2 { // the second call finds no folder, but it is not flushed yet
		if err := s.DiscardPartial(id); !errors.Is(err, os.ErrPermission) {
			t.Errorf("DiscardPartial = %v, want a failed flush", err)
		}
		if _, err := os.Lstat(filepath.Join(parent, id)); !os.IsNotExist(err) {
			t.Errorf("the folder is still there: %v", err)
		}
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.DiscardPartial(id); err != nil {
		t.Errorf("after the flush: %v", err)
	}
}
