package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const testIndexInfoHash = "0123456789abcdef0123456789abcdef01234567"

func TestIndexVersionPathsAreConfined(t *testing.T) {
	s := openTestStore(t)
	const feed = "feed-A"

	version, err := s.IndexVersionDir(feed, testIndexInfoHash)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root(), "feeds", feed, "index", testIndexInfoHash); version != want {
		t.Fatalf("IndexVersionDir = %q, want %q", version, want)
	}
	sidecar, err := s.IndexVersionTorrentPath(feed, testIndexInfoHash)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root(), "feeds", feed, "index", testIndexInfoHash+".torrent"); sidecar != want {
		t.Fatalf("IndexVersionTorrentPath = %q, want %q", sidecar, want)
	}
	pointer, err := s.CurrentIndexPath(feed)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root(), "feeds", feed, "index", CurrentIndexName); pointer != want {
		t.Fatalf("CurrentIndexPath = %q, want %q", pointer, want)
	}

	badHashes := []string{
		"",
		"../escape",
		"0123",
		strings.Repeat("A", 40),
		strings.Repeat("g", 40),
		testIndexInfoHash + "0",
	}
	for _, bad := range badHashes {
		if _, err := s.IndexVersionDir(feed, bad); err == nil {
			t.Fatalf("IndexVersionDir accepted %q", bad)
		}
		if _, err := s.IndexVersionTorrentPath(feed, bad); err == nil {
			t.Fatalf("IndexVersionTorrentPath accepted %q", bad)
		}
		if err := s.WriteCurrentIndex(feed, bad); err == nil {
			t.Fatalf("WriteCurrentIndex accepted %q", bad)
		}
		if err := s.RemoveIndexVersion(feed, bad); err == nil {
			t.Fatalf("RemoveIndexVersion accepted %q", bad)
		}
	}
	for _, feed := range []string{"", ".", "..", "../escape", "a/b", `a\b`} {
		if _, err := s.IndexVersionDir(feed, testIndexInfoHash); err == nil {
			t.Fatalf("IndexVersionDir accepted feed %q", feed)
		}
		if _, err := s.CurrentIndexPath(feed); err == nil {
			t.Fatalf("CurrentIndexPath accepted feed %q", feed)
		}
	}
}

func TestIndexVersionCleanupPreservesUnknownFiles(t *testing.T) {
	s := openTestStore(t)
	const feed = "feed-A"
	indexArea := filepath.Join(s.Root(), "feeds", feed, "index")
	keepVersion := "89abcdef0123456789abcdef0123456789abcdef"

	for _, dir := range []string{
		filepath.Join(indexArea, testIndexInfoHash),
		filepath.Join(indexArea, keepVersion),
		filepath.Join(indexArea, "unknown-directory"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	unknownFile := filepath.Join(indexArea, "unknown-file")
	if err := os.WriteFile(unknownFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	unknownInside := filepath.Join(indexArea, "unknown-directory", "keep")
	if err := os.WriteFile(unknownInside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexArea, testIndexInfoHash, "payload"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndexVersionTorrent(feed, testIndexInfoHash, []byte("metadata")); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteCurrentIndex(feed, keepVersion); err != nil {
		t.Fatal(err)
	}

	names, err := s.IndexVersionNames(feed)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{testIndexInfoHash, keepVersion, "unknown-directory"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("IndexVersionNames = %v, missing %q", names, want)
		}
	}

	if err := s.RemoveIndexVersion(feed, testIndexInfoHash); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(indexArea, testIndexInfoHash)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("version directory still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(indexArea, testIndexInfoHash+".torrent")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("version metadata still exists: %v", err)
	}
	for _, keep := range []string{
		unknownFile,
		unknownInside,
		filepath.Join(indexArea, keepVersion),
		filepath.Join(indexArea, CurrentIndexName),
	} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("cleanup removed %s: %v", keep, err)
		}
	}
	// The pointer still names the untouched version.
	got, found, err := s.ReadCurrentIndex(feed)
	if err != nil || !found || got != keepVersion {
		t.Fatalf("ReadCurrentIndex = %q, %v, %v; want %q", got, found, err, keepVersion)
	}
}

func TestIndexVersionRemovalRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs extra privileges on Windows")
	}
	s := openTestStore(t)
	const feed = "feed-A"
	victim := filepath.Join(s.Root(), "victim")
	if err := os.MkdirAll(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(victim, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	indexArea := filepath.Join(s.Root(), "feeds", feed, "index")
	if err := os.MkdirAll(indexArea, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(indexArea, testIndexInfoHash)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IndexVersionDir(feed, testIndexInfoHash); err == nil {
		t.Fatal("IndexVersionDir accepted a symlink")
	}
	if err := s.RemoveIndexVersion(feed, testIndexInfoHash); err == nil {
		t.Fatal("RemoveIndexVersion accepted a symlink")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("symlink target was removed: %v", err)
	}
}

func TestCurrentIndexPointerRoundTripAndCrashSafety(t *testing.T) {
	s := openTestStore(t)
	const feed = "feed-A"
	first := testIndexInfoHash
	second := "89abcdef0123456789abcdef0123456789abcdef"

	if _, found, err := s.ReadCurrentIndex(feed); err != nil || found {
		t.Fatalf("empty pointer: found=%v err=%v", found, err)
	}
	if err := s.WriteCurrentIndex(feed, first); err != nil {
		t.Fatal(err)
	}
	pointer, err := s.CurrentIndexPath(feed)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(pointer)
	if err != nil {
		t.Fatal(err)
	}
	if want := currentIndexHeader + "\n" + first + "\n"; string(contents) != want {
		t.Fatalf("pointer = %q, want %q", contents, want)
	}
	if _, err := os.Stat(pointer + ".tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temporary pointer remains: %v", err)
	}

	// A crash can leave the temporary file behind. The reader must use the
	// last complete pointer, not the temporary one.
	if err := os.WriteFile(filepath.Join(filepath.Dir(pointer), CurrentIndexTempName), []byte(currentIndexHeader+"\n"+second+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.ReadCurrentIndex(feed)
	if err != nil || !found || got != first {
		t.Fatalf("ReadCurrentIndex with temp = %q, %v, %v; want %q", got, found, err, first)
	}

	if err := s.WriteCurrentIndex(feed, second); err != nil {
		t.Fatal(err)
	}
	got, found, err = s.ReadCurrentIndex(feed)
	if err != nil || !found || got != second {
		t.Fatalf("after replace = %q, %v, %v; want %q", got, found, err, second)
	}
	if _, err := os.Stat(pointer + ".tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temporary pointer survived replacement: %v", err)
	}

	// Invalid writes leave the old pointer intact.
	if err := s.WriteCurrentIndex(feed, "../escape"); err == nil {
		t.Fatal("WriteCurrentIndex accepted an invalid info hash")
	}
	got, found, err = s.ReadCurrentIndex(feed)
	if err != nil || !found || got != second {
		t.Fatalf("invalid write changed pointer: %q, %v, %v", got, found, err)
	}

	// A malformed pointer is an error and is never repaired or replaced
	// implicitly.
	malformed := []byte(currentIndexHeader + "\nnot-an-info-hash\n")
	if err := os.WriteFile(pointer, malformed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadCurrentIndex(feed); err == nil {
		t.Fatal("ReadCurrentIndex accepted a malformed pointer")
	}
	after, err := os.ReadFile(pointer)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(malformed) {
		t.Fatal("ReadCurrentIndex modified a malformed pointer")
	}
}

func TestIndexVersionTorrentSidecar(t *testing.T) {
	s := openTestStore(t)
	const feed = "feed-A"
	first := []byte("first metadata")
	second := []byte("second metadata")

	if err := s.SaveIndexVersionTorrent(feed, testIndexInfoHash, first); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadIndexVersionTorrent(feed, testIndexInfoHash)
	if err != nil || string(got) != string(first) {
		t.Fatalf("LoadIndexVersionTorrent = %q, %v; want %q", got, err, first)
	}
	if err := s.SaveIndexVersionTorrent(feed, testIndexInfoHash, second); err != nil {
		t.Fatal(err)
	}
	got, err = s.LoadIndexVersionTorrent(feed, testIndexInfoHash)
	if err != nil || string(got) != string(second) {
		t.Fatalf("after replace = %q, %v; want %q", got, err, second)
	}
	path, err := s.IndexVersionTorrentPath(feed, testIndexInfoHash)
	if err != nil {
		t.Fatal(err)
	}
	temp := filepath.Join(filepath.Dir(path), "."+testIndexInfoHash+".torrent.tmp")
	if _, err := os.Stat(temp); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temporary sidecar remains: %v", err)
	}

	if _, err := s.LoadIndexVersionTorrent(feed, "89abcdef0123456789abcdef0123456789abcdef"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing sidecar error = %v, want not-exist", err)
	}
}

func TestCurrentIndexMetadataRoundTrip(t *testing.T) {
	s := openTestStore(t)
	const feed = "feed-A"
	metadata := []byte("current index metadata")
	if err := s.SaveIndexTorrent(feed, metadata); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadIndexTorrent(feed)
	if err != nil || string(got) != string(metadata) {
		t.Fatalf("LoadIndexTorrent = %q, %v; want %q", got, err, metadata)
	}
	path, err := s.IndexTorrentPath(feed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temporary current metadata remains: %v", err)
	}
}

func TestIndexVersionTorrentSidecarRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs extra privileges on Windows")
	}
	s := openTestStore(t)
	const feed = "feed-A"
	indexArea := filepath.Join(s.Root(), "feeds", feed, "index")
	if err := os.MkdirAll(indexArea, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(s.Root(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(indexArea, testIndexInfoHash+".torrent")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndexVersionTorrent(feed, testIndexInfoHash, []byte("new")); err == nil {
		t.Fatal("SaveIndexVersionTorrent followed a symlink")
	}
	contents, err := os.ReadFile(victim)
	if err != nil || string(contents) != "keep" {
		t.Fatalf("victim changed through symlink: %q, %v", contents, err)
	}
}

func TestIndexVersionNamesAfterClose(t *testing.T) {
	s := openTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IndexVersionNames("feed-A"); !errors.Is(err, ErrClosed) {
		t.Fatalf("IndexVersionNames after close = %v, want ErrClosed", err)
	}
	if _, err := s.IndexVersionDir("feed-A", testIndexInfoHash); !errors.Is(err, ErrClosed) {
		t.Fatalf("IndexVersionDir after close = %v, want ErrClosed", err)
	}
}

func TestReplaceIndexVersionKeepsCrashBackupWhenScratchIsMissing(t *testing.T) {
	s := openTestStore(t)
	const feed = "trumpet1-test"
	const infoHash = "0123456789abcdef0123456789abcdef01234567"
	final, err := s.IndexVersionDir(feed, infoHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(final, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(final, "root.txt"), []byte("root"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(s.Root(), indexBackupRelative(feed, infoHash))
	if err := os.Rename(final, backup); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceIndexVersion(feed, infoHash); err == nil {
		t.Fatal("ReplaceIndexVersion succeeded without a scratch directory")
	}
	if _, err := os.Stat(filepath.Join(backup, "root.txt")); err != nil {
		t.Fatalf("crash backup was removed: %v", err)
	}
}

func TestRestoreIndexVersionRecoversCrashBackup(t *testing.T) {
	s := openTestStore(t)
	const feed = "trumpet1-test"
	const infoHash = "0123456789abcdef0123456789abcdef01234567"
	final, err := s.IndexVersionDir(feed, infoHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(final, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(final, "root.txt"), []byte("root"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(s.Root(), indexBackupRelative(feed, infoHash))
	if err := os.Rename(final, backup); err != nil {
		t.Fatal(err)
	}
	restored, err := s.RestoreIndexVersion(feed, infoHash)
	if err != nil {
		t.Fatalf("RestoreIndexVersion: %v", err)
	}
	if !restored {
		t.Fatal("crash backup was not restored")
	}
	if _, err := os.Stat(filepath.Join(final, "root.txt")); err != nil {
		t.Fatalf("restored version is missing: %v", err)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup still exists after restore: %v", err)
	}
}

func TestIndexVersionHashesNamesEveryLeftover(t *testing.T) {
	s := openTestStore(t)
	const feed = "trumpet1-test"
	if got, err := s.IndexVersionHashes(feed); err != nil || len(got) != 0 {
		t.Fatalf("empty index area: %v, %v", got, err)
	}
	area := filepath.Join(s.Root(), "feeds", feed, "index")
	hash := func(digit string) string { return strings.Repeat(digit, 40) }
	for _, dir := range []string{hash("a"), ".scratch-" + hash("a"), ".scratch-" + hash("b"), ".previous-" + hash("c"), "notes"} {
		if err := os.MkdirAll(filepath.Join(area, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{hash("a") + ".torrent", hash("d") + ".torrent", "current", "notes.torrent"} {
		if err := os.WriteFile(filepath.Join(area, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.IndexVersionHashes(feed)
	if want := []string{hash("a"), hash("b"), hash("c"), hash("d")}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("IndexVersionHashes = %v, %v; want %v", got, err, want)
	}
}
