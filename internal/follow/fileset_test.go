package follow

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestVerifyIndexFileSetChecksNamesAndLengths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	torrent, err := swarm.BuildOrderedTorrent(dir, "name", 16384, []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("hell"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyIndexFileSet(dir, torrent.Metadata); err == nil {
		t.Fatal("truncated file passed the size check")
	}
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyIndexFileSet(dir, torrent.Metadata); err == nil {
		t.Fatal("extra file passed the file-set check")
	}
}
