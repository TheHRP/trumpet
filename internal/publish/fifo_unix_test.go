//go:build !windows

package publish

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
)

func TestTOOT38SeedOnlyDoesNotBlockOnFIFOCache(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(t.Context(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(work, rootItemFileName)
	if err := os.Remove(rootPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(rootPath, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		online, err := OpenOnline(OnlineOptions{
			WorkDir:     work,
			FeedKeyPath: id.keyPath,
		})
		if err != nil {
			done <- err
			return
		}
		defer online.Close()
		// prepareRootItem is the step of Start that reads root.item. This
		// machine holds the hint key, so it replaces the FIFO.
		done <- online.prepareRootItem()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("seed-only blocked on a FIFO root.item")
	}
	if _, err := feed.LoadItem(rootPath); err != nil {
		t.Fatalf("root.item was not rebuilt: %v", err)
	}
}

func TestTOOT38RepairDoesNotReplaceUnreadableState(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	workPath := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(t.Context(), id.options(source, workPath)); err != nil {
		t.Fatal(err)
	}
	work, err := OpenWorkDir(workPath, false)
	if err != nil {
		t.Fatal(err)
	}
	statePath := work.Path(PublishStateFile)
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(statePath, 0o600); err != nil {
		t.Fatal(err)
	}
	run := &publishRun{
		ctx:     context.Background(),
		work:    work,
		root:    id.root,
		feedKey: id.feed,
		address: mustAddress(t, id),
		stderr:  &bytes.Buffer{},
	}
	if err := run.repairMetadata(); err == nil {
		t.Fatal("repairMetadata accepted an unreadable publish-state")
	}
	info, err := os.Lstat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatal("repairMetadata replaced the unreadable state file")
	}
}

func TestTOOT38IndexTorrentFIFODoesNotBlock(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(t.Context(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	torrentPath := filepath.Join(work, "index.torrent")
	if err := os.Remove(torrentPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(torrentPath, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		online, err := OpenOnline(OnlineOptions{
			WorkDir:     work,
			FeedKeyPath: id.keyPath,
		})
		if online != nil {
			online.Close()
		}
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("OpenOnline blocked on a FIFO index.torrent")
	}
}

func TestTOOT38StateReadErrorsAreNotCacheMisses(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	workPath := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(t.Context(), id.options(source, workPath)); err != nil {
		t.Fatal(err)
	}
	work, err := OpenWorkDir(workPath, false)
	if err != nil {
		t.Fatal(err)
	}
	statePath := work.Path(PublishStateFile)
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(statePath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lastRecordForFeed(work, id.feed.PublicKeyText(), id.root.RootHash()); err == nil {
		t.Fatal("lastRecordForFeed treated an unreadable state as a cache miss")
	}
	if _, err := nextRecordIndex(work, id.feed.PublicKeyText(), id.root.RootHash()); err == nil {
		t.Fatal("nextRecordIndex treated an unreadable state as a cache miss")
	}
	if _, err := nextRecordSequence(work, id.feed.PublicKeyText(), id.root.RootHash(), ""); err == nil {
		t.Fatal("nextRecordSequence treated an unreadable state as a cache miss")
	}
}
