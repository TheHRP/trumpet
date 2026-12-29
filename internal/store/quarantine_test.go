package store

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestQuarantineMovesADatasetThereAndBack(t *testing.T) {
	s := openTestStore(t)
	id, other := strings.Repeat("1", 40), strings.Repeat("2", 40)
	active, held := filepath.Join(s.Root(), id), filepath.Join(s.Root(), "quarantine", id)
	writeTestFile(t, filepath.Join(active, "ab", "file"), 10)
	writeTestFile(t, filepath.Join(s.Root(), other, "file"), 20)
	before, err := s.DiskUsage()
	if err != nil {
		t.Fatal(err)
	}

	for range 2 { // the second call finds nothing to move
		if err := s.QuarantineDataset(id); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := s.QuarantinedDatasets()
	if err != nil || !slices.Equal(ids, []string{id}) {
		t.Fatalf("quarantined = %v, %v", ids, err)
	}
	if after, err := s.DiskUsage(); err != nil || after.Total != before.Total || len(after.Datasets) != 1 {
		t.Errorf("disk use = %+v, %v; want the same total with one active dataset", after, err)
	}

	// Neither move replaces a folder that is already there.
	writeTestFile(t, filepath.Join(active, "new"), 1)
	if s.QuarantineDataset(id) == nil || s.RestoreDataset(id) == nil {
		t.Error("a move replaced a folder")
	}
	if err := os.RemoveAll(active); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreDataset(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(active, "ab", "file")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(held); !os.IsNotExist(err) {
		t.Errorf("the quarantine copy is still there: %v", err)
	}
	if s.QuarantineDataset("../x") == nil || s.RestoreDataset("../x") == nil {
		t.Error("a hostile dataset ID was accepted")
	}
}

func TestQuarantineMovesDoNotReplaceAnEmptyFolder(t *testing.T) {
	for _, test := range []struct {
		from, to string
		move     func(*Store, string) error
	}{
		{"", "quarantine", (*Store).QuarantineDataset},
		{"quarantine", "", (*Store).RestoreDataset},
	} {
		s := openTestStore(t)
		id := strings.Repeat("1", 40)
		writeTestFile(t, filepath.Join(s.Root(), test.from, id, "file"), 10)
		if err := os.MkdirAll(filepath.Join(s.Root(), test.to, id), 0o700); err != nil {
			t.Fatal(err)
		}
		if test.move(s, id) == nil {
			t.Errorf("a move to %q replaced an empty folder", test.to)
		}
		if _, err := os.Stat(filepath.Join(s.Root(), test.from, id, "file")); err != nil {
			t.Error(err)
		}
		if entries, err := os.ReadDir(filepath.Join(s.Root(), test.to, id)); err != nil || len(entries) != 0 {
			t.Errorf("the existing folder changed: %v, %v", entries, err)
		}
	}
}

func TestQuarantineRefusesLinks(t *testing.T) {
	s := openTestStore(t)
	id, outside := strings.Repeat("1", 40), t.TempDir()
	writeTestFile(t, filepath.Join(s.Root(), id, "file"), 10)
	if err := os.Symlink(outside, filepath.Join(s.Root(), "quarantine")); err != nil {
		t.Skipf("cannot create symbolic links on this target: %v", err)
	}
	if s.QuarantineDataset(id) == nil {
		t.Error("a dataset was moved through a link")
	}
	if _, err := s.QuarantinedDatasets(); err == nil {
		t.Error("a linked quarantine folder was read")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Errorf("the link's target was touched: %v, %v", entries, err)
	}
}

func TestDeleteRemovesEveryCopyOfOneDataset(t *testing.T) {
	s := openTestStore(t)
	id, other := strings.Repeat("1", 40), strings.Repeat("2", 40)
	parents := []string{"", "quarantine", "partial"}
	for _, parent := range parents {
		writeTestFile(t, filepath.Join(s.Root(), parent, id, "file"), 10)
		writeTestFile(t, filepath.Join(s.Root(), parent, other, "file"), 10)
	}
	if _, _, err := s.EraseDataset(id); err != nil {
		t.Fatal(err)
	}
	for _, parent := range parents {
		if _, err := os.Stat(filepath.Join(s.Root(), parent, id)); !os.IsNotExist(err) {
			t.Errorf("a copy is left in %q: %v", parent, err)
		}
		if _, err := os.Stat(filepath.Join(s.Root(), parent, other, "file")); err != nil {
			t.Errorf("another dataset was touched: %v", err)
		}
	}
}

// One copy that is a link is refused, but does not protect the others.
func TestDeleteRemovesTheOtherCopiesBesideALink(t *testing.T) {
	s := openTestStore(t)
	id, outside := strings.Repeat("1", 40), t.TempDir()
	writeTestFile(t, filepath.Join(outside, "file"), 10)
	if err := os.Symlink(outside, filepath.Join(s.Root(), id)); err != nil {
		t.Skipf("cannot create symbolic links on this target: %v", err)
	}
	for _, parent := range []string{"quarantine", "partial"} {
		writeTestFile(t, filepath.Join(s.Root(), parent, id, "file"), 10)
	}
	if _, _, err := s.EraseDataset(id); err == nil {
		t.Error("a link was not reported")
	}
	for _, parent := range []string{"quarantine", "partial"} {
		if _, err := os.Stat(filepath.Join(s.Root(), parent, id)); !os.IsNotExist(err) {
			t.Errorf("a copy is left in %q: %v", parent, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "file")); err != nil {
		t.Errorf("the link's target was touched: %v", err)
	}
}
