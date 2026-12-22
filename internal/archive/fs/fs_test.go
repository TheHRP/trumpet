package archivefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveRefusesEscapes(t *testing.T) {
	root := t.TempDir()
	dir, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, name := range []string{"", ".", "..", "../escape", filepath.Join("sub", "..", "..", "escape")} {
		if _, err := dir.Resolve(name); !errors.Is(err, ErrOutside) {
			t.Errorf("Resolve(%q) error = %v, want ErrOutside", name, err)
		}
	}
	if _, err := dir.Resolve("child"); err != nil {
		t.Errorf("Resolve(child): %v", err)
	}
}

func TestDestructiveMethodsStayInside(t *testing.T) {
	root := t.TempDir()
	dir, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "child", "file"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dir.Rename("child", "renamed"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := dir.RemoveAll("renamed"); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "renamed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("renamed directory still exists")
	}
	if err := dir.RemoveAll("missing"); err != nil {
		t.Fatalf("RemoveAll(missing): %v", err)
	}
}
