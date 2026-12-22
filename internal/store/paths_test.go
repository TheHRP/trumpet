package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLayoutPathsComeFromStore(t *testing.T) {
	s := openTestStore(t)
	datasetID := strings.Repeat("a", 40)
	fileHash := strings.Repeat("b", 64)
	feed := "trumpet1-test-feed"

	datasetDir, err := s.DatasetDir(datasetID)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root(), datasetID); datasetDir != want {
		t.Errorf("DatasetDir = %q, want %q", datasetDir, want)
	}
	filePath, err := s.DatasetFilePath(datasetID, fileHash)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root(), datasetID, "bb", fileHash); filePath != want {
		t.Errorf("DatasetFilePath = %q, want %q", filePath, want)
	}
	indexDir, err := s.IndexDir(feed)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root(), "feeds", feed, "index"); indexDir != want {
		t.Errorf("IndexDir = %q, want %q", indexDir, want)
	}
	feedDir, err := s.FeedDir(feed)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root(), "feeds", feed); feedDir != want {
		t.Errorf("FeedDir = %q, want %q", feedDir, want)
	}
	torrent, err := s.TorrentPath(datasetID)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root(), "torrents", datasetID+".torrent"); torrent != want {
		t.Errorf("TorrentPath = %q, want %q", torrent, want)
	}
}

func TestDatasetIDValidation(t *testing.T) {
	s := openTestStore(t)
	valid := strings.Repeat("0123456789abcdef", 2) + strings.Repeat("a", 8)
	if !ValidDatasetID(valid) {
		t.Fatalf("ValidDatasetID(%q) = false", valid)
	}
	if _, err := s.DatasetDir(valid); err != nil {
		t.Fatalf("valid ID rejected: %v", err)
	}

	invalid := []string{
		"",
		"../x",
		"/absolute/path",
		strings.Repeat("A", 40),
		strings.Repeat("g", 40),
		strings.Repeat("a", 39),
		strings.Repeat("a", 41),
		strings.Repeat("a", 20) + "/" + strings.Repeat("a", 19),
	}
	for _, id := range invalid {
		if ValidDatasetID(id) {
			t.Errorf("ValidDatasetID(%q) = true", id)
		}
		if _, err := s.DatasetDir(id); !errors.Is(err, ErrInvalidDatasetID) {
			t.Errorf("DatasetDir(%q) error = %v, want ErrInvalidDatasetID", id, err)
		}
	}
}

func TestFeedPathsRejectUnsafeComponents(t *testing.T) {
	s := openTestStore(t)
	for _, feed := range []string{"", ".", "..", "a/b", `a\b`, "/absolute", "a:b", "two words"} {
		if _, err := s.IndexDir(feed); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("IndexDir(%q) error = %v, want ErrInvalidPath", feed, err)
		}
	}
}

func TestResolveConfinesParentTraversalAndAbsolutePaths(t *testing.T) {
	s := openTestStore(t)

	if got, err := s.Resolve("a/../b"); err != nil {
		t.Fatalf("Resolve(inside clean path): %v", err)
	} else if want := filepath.Join(s.Root(), "b"); got != want {
		t.Fatalf("Resolve(a/../b) = %q, want %q", got, want)
	}
	if got, err := s.Resolve("."); err != nil || got != s.Root() {
		t.Fatalf("Resolve(.) = %q, %v; want %q", got, err, s.Root())
	}

	absolute := filepath.Join(s.Root(), "elsewhere")
	for _, path := range []string{"", "..", "../x", "a/../../x", absolute} {
		if _, err := s.Resolve(path); err == nil {
			t.Errorf("Resolve(%q) succeeded, want refusal", path)
		}
	}
	if _, err := s.Resolve("../x"); !errors.Is(err, ErrOutside) {
		t.Errorf("Resolve(../x) error = %v, want ErrOutside", err)
	}
	if _, err := s.Resolve(absolute); !errors.Is(err, ErrOutside) {
		t.Errorf("Resolve(absolute) error = %v, want ErrOutside", err)
	}
}

func TestResolveRefusesSymlinkPointingOutside(t *testing.T) {
	s := openTestStore(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "file"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(s.Root(), "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("cannot create symbolic links on this target: %v", err)
	}
	for _, path := range []string{"escape", "escape/file"} {
		if _, err := s.Resolve(path); err == nil {
			t.Errorf("Resolve(%q) followed a link outside", path)
		} else if !errors.Is(err, ErrOutside) {
			t.Errorf("Resolve(%q) error = %v, want ErrOutside", path, err)
		}
	}

	dangling := filepath.Join(s.Root(), "dangling")
	if err := os.Symlink(filepath.Join(outside, "does-not-exist"), dangling); err != nil {
		t.Skipf("cannot create symbolic links on this target: %v", err)
	}
	if _, err := s.Resolve("dangling"); err == nil {
		t.Error("Resolve followed a dangling symbolic link")
	}
}
