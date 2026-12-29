package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenCreatesMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing", "nested", "data")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	}
	defer s.Close()

	marker, err := os.ReadFile(filepath.Join(s.Root(), MarkerName))
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if string(marker) != MarkerContents {
		t.Fatalf("marker = %q, want %q", marker, MarkerContents)
	}
	info, err := os.Stat(filepath.Join(s.Root(), LockName))
	if err != nil {
		t.Fatalf("stat lock: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("lock mode = %v, want a regular file", info.Mode())
	}
}

func TestOpenInitialisesEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(empty): %v", err)
	}
	defer s.Close()

	if _, err := os.Stat(filepath.Join(dir, MarkerName)); err != nil {
		t.Fatalf("marker was not created: %v", err)
	}
}

func TestOpenRefusesForeignDirectoryWithoutChanges(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("volunteer data"), 0o640); err != nil {
		t.Fatal(err)
	}
	beforeNames := directoryNames(t, dir)
	beforeInfo, err := os.Stat(keep)
	if err != nil {
		t.Fatal(err)
	}
	beforeDirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}

	_, err = Open(dir)
	if !errors.Is(err, ErrForeignDirectory) {
		t.Fatalf("Open(foreign) error = %v, want ErrForeignDirectory", err)
	}
	if err == nil || len(err.Error()) == 0 || err.Error()[len(err.Error())-1] != '.' {
		// The error is one actionable sentence for the volunteer.
		t.Errorf("foreign-directory error is not a sentence: %v", err)
	}

	afterNames := directoryNames(t, dir)
	if len(afterNames) != len(beforeNames) || afterNames[0] != beforeNames[0] {
		t.Fatalf("foreign directory entries changed: before %v, after %v", beforeNames, afterNames)
	}
	afterInfo, err := os.Stat(keep)
	if err != nil {
		t.Fatalf("unrelated file was touched: %v", err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) || afterInfo.Mode() != beforeInfo.Mode() || afterInfo.Size() != beforeInfo.Size() {
		t.Fatalf("unrelated file metadata changed: before %v, after %v", beforeInfo, afterInfo)
	}
	contents, err := os.ReadFile(keep)
	if err != nil || string(contents) != "volunteer data" {
		t.Fatalf("unrelated file contents = %q, %v", contents, err)
	}
	afterDirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !afterDirInfo.ModTime().Equal(beforeDirInfo.ModTime()) {
		t.Fatalf("foreign directory mtime changed: before %v, after %v", beforeDirInfo.ModTime(), afterDirInfo.ModTime())
	}
}

func TestOpenRefusesNewerMarkerWithoutChanges(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, MarkerName)
	newer := []byte("trumpet data directory\nformat 2\n")
	if err := os.WriteFile(marker, newer, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := Open(dir)
	if !errors.Is(err, ErrForeignDirectory) {
		t.Fatalf("Open(newer marker) error = %v, want ErrForeignDirectory", err)
	}
	contents, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != string(newer) {
		t.Fatalf("newer marker was rewritten: %q", contents)
	}
	if names := directoryNames(t, dir); len(names) != 1 || names[0] != MarkerName {
		t.Fatalf("refusing a newer marker changed the folder: %v", names)
	}
}

func TestOpenReopensWithoutRewritingMarkerAndLeavesUnknownFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, MarkerName)
	if err := os.Chtimes(marker, time.Unix(1_000_000_000, 0), time.Unix(1_000_000_000, 0)); err != nil {
		t.Fatalf("set marker mtime: %v", err)
	}
	old := markerModTime(t, marker)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	unknown := filepath.Join(dir, "unknown-volunteer-file")
	if err := os.WriteFile(unknown, []byte("leave me"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()

	after := markerModTime(t, marker)
	if !after.Equal(old) {
		t.Fatalf("marker was rewritten on reopen: mtime %v became %v", old, after)
	}
	contents, err := os.ReadFile(unknown)
	if err != nil || string(contents) != "leave me" {
		t.Fatalf("unknown file = %q, %v", contents, err)
	}
}

func TestOpenRefusesFilesystemRootHomeAndCurrentDirectory(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.VolumeName(cwd) + string(filepath.Separator)
	if err := checkSafeLocation(root); !errors.Is(err, ErrUnsafeLocation) {
		t.Fatalf("checkSafeLocation(root) error = %v, want ErrUnsafeLocation", err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := checkSafeLocation(home); !errors.Is(err, ErrUnsafeLocation) {
		t.Fatalf("checkSafeLocation(home) error = %v, want ErrUnsafeLocation", err)
	}
	if _, err := Open(home); !errors.Is(err, ErrUnsafeLocation) {
		t.Fatalf("Open(home) error = %v, want ErrUnsafeLocation", err)
	}
	if names := directoryNames(t, home); len(names) != 0 {
		t.Fatalf("refusing home changed it: %v", names)
	}
	if err := checkLocation(cwd, "", cwd); !errors.Is(err, ErrUnsafeLocation) {
		t.Fatalf("checkLocation(cwd) error = %v, want ErrUnsafeLocation", err)
	}

	child := filepath.Join(home, "child")
	if err := checkLocation(child, home, ""); err != nil {
		t.Fatalf("a child of home is allowed: %v", err)
	}
}

func directoryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}

func markerModTime(t *testing.T, path string) time.Time {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

// Nothing is written to whatever is left at the path: no folder, the empty
// mount point of an unplugged disk, or another data directory.
func TestDisappearedDirectoryIsNotRecreated(t *testing.T) {
	for name, leave := range map[string]func(root string) error{
		"deleted":           func(string) error { return nil },
		"empty mount point": func(root string) error { return os.Mkdir(root, 0o700) },
		"another data directory": func(root string) error {
			if err := os.Mkdir(root, 0o700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(root, MarkerName), []byte(MarkerContents), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Open(filepath.Join(t.TempDir(), "data"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			now := time.Unix(1700000000, 0)
			if _, err := s.LoadDurable(now); err != nil {
				t.Fatal(err)
			}
			// Keep the original, so its identity cannot be reused.
			moved := s.Root() + "-moved"
			if err := os.Rename(s.Root(), moved); err != nil {
				t.Fatal(err)
			}
			if err := leave(s.Root()); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadDir(s.Root())

			hash := strings.Repeat("a", 40)
			for operation, run := range map[string]func() error{
				"CheckPresent":  s.CheckPresent,
				"MakeDir":       func() error { return s.MakeDir(filepath.Join(s.Root(), "feeds")) },
				"SaveState":     func() error { return s.SaveState(NewState()) },
				"SaveFeedState": func() error { return s.SaveFeedState("feed", NewState()) },
				"SaveRootItem":  func() error { return s.SaveRootItem("feed", []byte("item")) },
				"WriteCurrent":  func() error { return s.WriteCurrentIndex("feed", hash) },
				"LoadDurable":   func() error { _, err := s.LoadDurable(now); return err },
				"IndexVersion":  func() error { _, err := s.IndexVersionDir("feed", hash); return err },
				"DeleteDataset": func() error { return s.DeleteDataset(hash) },
			} {
				if err := run(); !errors.Is(err, ErrDirectoryGone) {
					t.Errorf("%s = %v, want ErrDirectoryGone", operation, err)
				}
			}
			if after, _ := os.ReadDir(s.Root()); len(after) != len(before) {
				t.Fatalf("files were written: %v", after)
			}
			if name == "deleted" {
				if _, err := os.Lstat(s.Root()); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the folder was recreated: %v", err)
				}
			}

			// The original coming back does not revive this store.
			if err := os.RemoveAll(s.Root()); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(moved, s.Root()); err != nil {
				t.Fatal(err)
			}
			if err := s.CheckPresent(); !errors.Is(err, ErrDirectoryGone) {
				t.Fatalf("CheckPresent after the folder came back = %v", err)
			}
		})
	}
}
