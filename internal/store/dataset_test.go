package store

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type torrentFile struct {
	path   string
	length int64
}

func datasetTorrent(files ...torrentFile) (string, []byte) {
	text := func(s string) string { return fmt.Sprintf("%d:%s", len(s), s) }
	list := ""
	for _, file := range files {
		path := ""
		for _, part := range strings.Split(file.path, "/") {
			path += text(part)
		}
		list += fmt.Sprintf("d6:lengthi%de4:pathl%see", file.length, path)
	}
	info := "d5:filesl" + list + "e4:name11:data-00000112:piece lengthi1048576e6:pieces" + text(strings.Repeat("x", 20)) + "e"
	hash := sha1.Sum([]byte(info))
	return hex.EncodeToString(hash[:]), []byte("d4:info" + info + "e")
}

func TestDatasetTorrentCache(t *testing.T) {
	s := openTestStore(t)
	id, metadata := datasetTorrent(torrentFile{"a", 3}, torrentFile{"d/b", 4})
	if _, err := s.LoadDatasetTorrent(id); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing torrent gives %v", err)
	}
	if err := s.SaveDatasetTorrent(id, metadata); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadDatasetTorrent(id); err != nil || string(got) != string(metadata) {
		t.Errorf("loaded %q, %v", got, err)
	}
	if size, err := CheckDatasetTorrent(id, metadata); size != 7 || err != nil {
		t.Errorf("size = %d, %v; want 7", size, err)
	}
	if err := s.SaveDatasetTorrent(strings.Repeat("ab", 20), metadata); err == nil {
		t.Error("a torrent with another info hash was saved")
	}
	for name, files := range map[string][]torrentFile{
		"unsafe path":    {{"../a", 1}},
		"duplicate path": {{"a", 1}, {"a", 1}},
		"same but case":  {{"a", 1}, {"A", 1}},
		"file as folder": {{"a", 1}, {"A/b", 1}},
		"huge metadata":  {{strings.Repeat("a", maxDatasetTorrentBytes), 1}},
		"huge total":     {{"a", 1 << 62}, {"b", 1 << 62}},
	} {
		if id, metadata := datasetTorrent(files...); s.SaveDatasetTorrent(id, metadata) == nil {
			t.Errorf("%s: a bad torrent was saved", name)
		}
	}
}

func TestActivatePartial(t *testing.T) {
	s := openTestStore(t)
	id := strings.Repeat("ab", 20)
	partial, err := s.PartialDir(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ActivatePartial(id); err == nil {
		t.Error("a missing partial download was activated")
	}
	if err := s.SyncDataset(id); err == nil {
		t.Error("a missing dataset folder was flushed")
	}
	write := func() {
		t.Helper()
		if err := errors.Join(os.MkdirAll(partial, 0o700), os.WriteFile(filepath.Join(partial, "a"), []byte("data"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if usage, err := s.DiskUsage(); err != nil || usage.Partials[id] != 4 || len(usage.Datasets) != 0 {
		t.Errorf("disk use before = %+v, %v", usage, err)
	}
	if err := s.ActivatePartial(id); err != nil {
		t.Fatal(err)
	}
	if usage, err := s.DiskUsage(); err != nil || usage.Datasets[id] != 4 || len(usage.Partials) != 0 {
		t.Errorf("disk use after = %+v, %v", usage, err)
	}
	if err := s.SyncDataset(id); err != nil {
		t.Errorf("SyncDataset: %v", err)
	}
	write()
	if err := s.ActivatePartial(id); err == nil {
		t.Error("an existing dataset folder was replaced")
	}
	if _, err := os.Stat(filepath.Join(partial, "a")); err != nil {
		t.Errorf("the refused partial download is gone: %v", err)
	}
}

// A running download renames files while the disk is measured.
func TestDiskUsageWhileFilesAreRenamed(t *testing.T) {
	s := openTestStore(t)
	partial, err := s.PartialDir(strings.Repeat("ab", 20))
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(partial, "a")
	if err := errors.Join(os.MkdirAll(partial, 0o700), os.WriteFile(name, []byte("data"), 0o600)); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				_ = os.Rename(name, name+".part")
				_ = os.Rename(name+".part", name)
			}
		}
	}()
	for range 200 {
		if _, err := s.DiskUsage(); err != nil {
			t.Errorf("DiskUsage: %v", err)
			break
		}
	}
	close(stop)
	<-done
}
