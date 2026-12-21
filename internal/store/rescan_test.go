package store

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestRescanKeepsVouchedDatasetAndDetectsDamage(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	files := map[string]int64{
		"manifest":                      10,
		"aa/" + strings.Repeat("b", 64): 20,
	}
	id := testDatasetID(files)
	writeDatasetFiles(t, s, id, files)
	writeDatasetTorrent(t, s, id, files)

	state := NewState()
	if err := state.SetDataset(DatasetState{ID: id, Bytes: 30, Complete: true, LastCheck: time.Unix(123, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(state); err != nil {
		t.Fatal(err)
	}
	scanned, err := s.Rescan(now)
	if err != nil {
		t.Fatalf("Rescan: %v", err)
	}
	dataset, ok := scanned.Dataset(id)
	if !ok || !dataset.Complete || !dataset.LastCheck.Equal(time.Unix(123, 0)) {
		t.Fatalf("vouched dataset = %+v, %v", dataset, ok)
	}
	if scanned.Report.Rebuilt || scanned.Report.Changed {
		t.Fatalf("unchanged state was rebuilt or changed: %+v", scanned.Report)
	}

	// A missing file makes the cache's voucher insufficient; rescan does not
	// pretend it checked pieces.
	if err := os.Remove(filepath.Join(s.Root(), id, "manifest")); err != nil {
		t.Fatal(err)
	}
	scanned, err = s.Rescan(now)
	if err != nil {
		t.Fatal(err)
	}
	dataset, _ = scanned.Dataset(id)
	if dataset.Complete || dataset.LastCheck.Unix() != 0 {
		t.Fatalf("damaged dataset remained complete: %+v", dataset)
	}
}

func TestRescanMissingStateRebuildsSameDatasetIDsUnverified(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	firstFiles := map[string]int64{"manifest": 5}
	secondFiles := map[string]int64{"manifest": 6}
	first := testDatasetID(firstFiles)
	second := testDatasetID(secondFiles)
	writeDatasetFiles(t, s, first, firstFiles)
	writeDatasetTorrent(t, s, first, firstFiles)
	writeDatasetFiles(t, s, second, secondFiles)

	state := NewState()
	for _, id := range []string{first, second} {
		if err := state.SetDataset(DatasetState{ID: id, Bytes: 5, Complete: true, LastCheck: time.Unix(99, 0)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveState(state); err != nil {
		t.Fatal(err)
	}
	statePath, _ := s.StatePath()
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}

	scanned, err := s.Rescan(now)
	if err != nil {
		t.Fatalf("Rescan after state deletion: %v", err)
	}
	if scanned.Report.Status != StateMissing || !scanned.Report.Rebuilt {
		t.Fatalf("rescan report = %+v", scanned.Report)
	}
	datasets := scanned.Datasets()
	if len(datasets) != 2 {
		t.Fatalf("rebuilt dataset list = %+v", datasets)
	}
	for _, dataset := range datasets {
		if dataset.Complete || dataset.LastCheck.Unix() != 0 {
			t.Errorf("state-loss rescan trusted a piece check: %+v", dataset)
		}
	}
	reloaded, err := s.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Datasets(); len(got) != 2 {
		t.Fatalf("persisted rebuilt state = %+v", got)
	}
}

func TestCorruptStateIsRebuiltAsAWhole(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	files := map[string]int64{"manifest": 7}
	id := testDatasetID(files)
	writeDatasetFiles(t, s, id, files)

	state := NewState()
	if err := state.SetDataset(DatasetState{ID: id, Bytes: 7, Complete: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(state); err != nil {
		t.Fatal(err)
	}
	statePath, _ := s.StatePath()
	file, err := os.OpenFile(statePath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("this is not a record\n"); err != nil {
		t.Fatal(err)
	}
	file.Close()

	loaded, err := s.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Report.Status != StateCorrupt {
		t.Fatalf("corrupt state status = %v", loaded.Report.Status)
	}
	if len(loaded.Datasets()) != 0 {
		t.Fatal("corrupt state was trusted in part")
	}

	scanned, err := s.Rescan(now)
	if err != nil {
		t.Fatal(err)
	}
	if scanned.Report.Status != StateCorrupt || !scanned.Report.Rebuilt {
		t.Fatalf("rescan report = %+v", scanned.Report)
	}
	dataset, ok := scanned.Dataset(id)
	if !ok || dataset.Complete {
		t.Fatalf("dataset after corrupt-state rebuild = %+v, %v", dataset, ok)
	}
	reloaded, err := s.LoadState()
	if err != nil || reloaded.Report.Status != StateOK {
		t.Fatalf("rebuilt state is not readable: status %v, err %v", reloaded.Report.Status, err)
	}
}

func TestRescanIgnoresUnknownAndSymlinkDatasets(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	validFiles := map[string]int64{"manifest": 1}
	valid := testDatasetID(validFiles)
	writeDatasetFiles(t, s, valid, validFiles)
	writeTestFile(t, filepath.Join(s.Root(), "not-a-dataset", "file"), 10)

	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "manifest"), 1)
	link := filepath.Join(s.Root(), strings.Repeat("5", 40))
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("cannot create symbolic links: %v", err)
	}

	state, err := s.Rescan(now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := state.Dataset(valid); !ok {
		t.Fatal("valid dataset folder missing")
	}
	if _, ok := state.Dataset(strings.Repeat("5", 40)); ok {
		t.Fatal("symbolic-link dataset was followed")
	}
	if _, ok := state.Dataset("not-a-dataset"); ok {
		t.Fatal("malformed dataset name was recorded")
	}
}

func writeDatasetFiles(t *testing.T, s *Store, id string, files map[string]int64) {
	t.Helper()
	for name, size := range files {
		writeTestFile(t, filepath.Join(s.Root(), id, filepath.FromSlash(name)), int(size))
	}
}

func testDatasetID(files map[string]int64) string {
	digest := sha1.Sum(testInfoBytes(files))
	return hex.EncodeToString(digest[:])
}

func writeDatasetTorrent(t *testing.T, s *Store, id string, files map[string]int64) {
	t.Helper()
	info := testInfoBytes(files)
	if got := testDatasetID(files); got != id {
		t.Fatalf("test torrent info hash = %s, want dataset ID %s", got, id)
	}
	path, err := s.TorrentPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	top := append([]byte("d4:info"), info...)
	top = append(top, 'e')
	if err := os.WriteFile(path, top, 0o600); err != nil {
		t.Fatal(err)
	}
}

// testInfoBytes builds a small canonical BEP 3 info dictionary. It keeps the
// store tests independent of the BitTorrent library, which must remain
// behind internal/swarm.
func testInfoBytes(files map[string]int64) []byte {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var fileList []byte
	fileList = append(fileList, 'l')
	for _, path := range paths {
		fileList = append(fileList, 'd')
		fileList = append(fileList, testBencodeString("length")...)
		fileList = append(fileList, testBencodeInt(files[path])...)
		fileList = append(fileList, testBencodeString("path")...)
		fileList = append(fileList, 'l')
		for _, element := range strings.Split(path, "/") {
			fileList = append(fileList, testBencodeString(element)...)
		}
		fileList = append(fileList, 'e')
		fileList = append(fileList, 'e')
	}
	fileList = append(fileList, 'e')

	var info []byte
	info = append(info, 'd')
	info = append(info, testBencodeString("files")...)
	info = append(info, fileList...)
	info = append(info, testBencodeString("name")...)
	info = append(info, testBencodeString("test-dataset")...)
	info = append(info, testBencodeString("piece length")...)
	info = append(info, testBencodeInt(4<<20)...)
	info = append(info, testBencodeString("pieces")...)
	info = append(info, testBencodeString(strings.Repeat("\x00", 20))...)
	info = append(info, 'e')
	return info
}

func testBencodeString(value string) []byte {
	return []byte(fmt.Sprintf("%d:%s", len(value), value))
}

func testBencodeInt(value int64) []byte {
	return []byte(fmt.Sprintf("i%de", value))
}
