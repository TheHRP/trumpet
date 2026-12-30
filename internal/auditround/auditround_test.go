package auditround

import (
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestLinkedFolderIsNotOpened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFolder(link); !errors.Is(err, store.ErrOutside) {
		t.Errorf("got %v, want ErrOutside", err)
	}
}

func TestFileInPlaceOfAFolderIsDamage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ab"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := OpenFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := copyFilePart(io.Discard, root, "ab/file", 0, 1); !errors.Is(err, swarm.ErrPieceMismatch) {
		t.Errorf("got %v, want ErrPieceMismatch", err)
	}
}

func TestLastBlocksAreForgottenOneAtATime(t *testing.T) {
	var runner Runner
	for port := range maxLastBlocks + 1 {
		runner.remember(auditedPeer{peer: netip.AddrPortFrom(netip.MustParseAddr("45.33.2.1"), uint16(port))}, audit.Block{})
	}
	if got := len(runner.lastBlock); got != maxLastBlocks {
		t.Errorf("%d blocks remembered, want %d", got, maxLastBlocks)
	}
}
