package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildOrderedTorrentRejectsSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "inside.txt"), []byte("inside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "sub")); err != nil {
		t.Skipf("cannot create symbolic links on this target: %v", err)
	}

	torrent, err := BuildOrderedTorrent(context.Background(), root, "collection-000001", 16<<10, []string{
		"inside.txt",
		"sub/secret.txt",
	})
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("BuildOrderedTorrent error = %v, want ErrUnsafePath", err)
	}
	if torrent.Metadata != nil {
		t.Fatal("BuildOrderedTorrent returned metadata for a symlinked parent path")
	}
}
