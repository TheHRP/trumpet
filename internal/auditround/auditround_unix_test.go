//go:build !windows

package auditround

import (
	"errors"
	"io"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestFIFOInPlaceOfAFileDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "file"), 0o600); err != nil {
		t.Skip(err)
	}
	root, err := OpenFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	done := make(chan error, 1)
	go func() { done <- copyFilePart(io.Discard, root, "file", 0, 1) }()
	select {
	case err := <-done:
		if !errors.Is(err, swarm.ErrPieceMismatch) {
			t.Errorf("got %v, want ErrPieceMismatch", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reading a FIFO blocks")
	}
}
