package swarm

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBuildOrderedTorrentRejectsEscapingPaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, files := range [][]string{
		{"../a"},
		{"/etc/passwd"},
		{"sub/../../a"},
		{"sub/../a"},
	} {
		if _, err := BuildOrderedTorrent(dir, "name", 16384, files); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("BuildOrderedTorrent(%q) error = %v, want ErrUnsafePath", files, err)
		}
	}
}

func TestBuildOrderedTorrentDoesNotFollowParentSymlinkOutside(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs extra privileges on Windows")
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildOrderedTorrent(dir, "name", 16384, []string{"sub/secret"}); err == nil {
		t.Fatal("BuildOrderedTorrent followed a symlink outside the source directory")
	}
}
