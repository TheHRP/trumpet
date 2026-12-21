package dataset

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestPartPathRoundTrip(t *testing.T) {
	originals := []string{
		"a.txt",
		"dir/a b.txt",
		"-leading-dash",
		"unicodé/雪.txt",
		"line\nbreak.txt",
	}
	numbers := []struct {
		number int
		total  int
	}{
		{1, 1},
		{1, 2},
		{2, 2},
		{12, 34},
		{9999, 9999},
	}
	for _, original := range originals {
		for _, n := range numbers {
			path, err := PartPath(original, n.number, n.total)
			if err != nil {
				t.Fatalf("PartPath(%q, %d, %d): %v", original, n.number, n.total, err)
			}
			if !HasPartSuffix(path) {
				t.Errorf("HasPartSuffix(%q) = false", path)
			}
			gotOriginal, gotNumber, gotTotal, ok := ParsePartPath(path)
			if !ok {
				t.Fatalf("ParsePartPath(%q) says not a part", path)
			}
			if gotOriginal != original || gotNumber != n.number || gotTotal != n.total {
				t.Errorf("ParsePartPath(%q) = %q, %d, %d; want %q, %d, %d",
					path, gotOriginal, gotNumber, gotTotal, original, n.number, n.total)
			}
		}
	}
}

func TestPartPathSuffixFormat(t *testing.T) {
	path, err := PartPath("dir/f.bin", 3, 20)
	if err != nil {
		t.Fatal(err)
	}
	if want := "dir/f.bin.part0003of0020"; path != want {
		t.Fatalf("PartPath = %q, want %q", path, want)
	}
}

func TestPartPathRejectsInvalidNumbers(t *testing.T) {
	for _, test := range []struct {
		original string
		number   int
		total    int
	}{
		{"", 1, 1},
		{"f", 0, 1},
		{"f", 1, 0},
		{"f", 2, 1},
		{"f", 1, 10000},
	} {
		if _, err := PartPath(test.original, test.number, test.total); err == nil {
			t.Errorf("PartPath(%q, %d, %d) succeeded, want error", test.original, test.number, test.total)
		}
	}
}

func TestParsePartPathRejectsInvalidSuffixes(t *testing.T) {
	for _, path := range []string{
		"file.txt",
		"file.part001of0002",
		"file.part0001of002",
		"file.part0001of0002x",
		"file.PART0001of0002",
		".part0001of0002",
		"file.part0000of0002",
		"file.part0002of0001",
	} {
		if _, _, _, ok := ParsePartPath(path); ok {
			t.Errorf("ParsePartPath(%q) succeeded, want not a part", path)
		}
	}
}

func TestHasPartSuffixReservesWholeSuffix(t *testing.T) {
	for _, path := range []string{
		"f.part0001of0002",
		"f.part0000of0000",
		"f.part9999of9999",
	} {
		if !HasPartSuffix(path) {
			t.Errorf("HasPartSuffix(%q) = false", path)
		}
	}
	for _, path := range []string{
		"f.part0001of002",
		"f.part0001of0002x",
		"f.part00010f0002",
	} {
		if HasPartSuffix(path) {
			t.Errorf("HasPartSuffix(%q) = true", path)
		}
	}
}

func TestPartLookingOrdinaryPathIsAPart(t *testing.T) {
	entry := Entry{Hash: testHash(1), Path: "real.part0001of0002"}
	got := GroupEntries([]Entry{entry}, nil)
	want := []SplitFile{{
		Path:      "real",
		WholeHash: "",
		Parts: []Part{{
			Hash:   testHash(1),
			Path:   "real.part0001of0002",
			Number: 1,
			Total:  2,
		}},
		Missing: true,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("GroupEntries:\n got %#v\nwant %#v", got, want)
	}
}

func TestGroupPartsSortsAndReportsMissing(t *testing.T) {
	manifest := []Entry{
		{Hash: testHash(2), Path: "dir/f.part0002of0003"},
		{Hash: testHash(1), Path: "dir/f.part0001of0003"},
	}
	wholes := []Entry{{Hash: testHash(99), Path: "dir/f"}}

	got := GroupEntries(manifest, wholes)
	want := []SplitFile{{
		Path:      "dir/f",
		WholeHash: testHash(99),
		Parts: []Part{
			{Hash: testHash(1), Path: "dir/f.part0001of0003", Number: 1, Total: 3},
			{Hash: testHash(2), Path: "dir/f.part0002of0003", Number: 2, Total: 3},
		},
		Missing: true,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("GroupEntries:\n got %#v\nwant %#v", got, want)
	}

	manifest = append(manifest, Entry{Hash: testHash(3), Path: "dir/f.part0003of0003"})
	got = GroupEntries(manifest, wholes)
	if got[0].Missing {
		t.Fatal("complete part set reported missing")
	}
	if len(got[0].Parts) != 3 || got[0].Parts[2].Number != 3 {
		t.Fatalf("parts not sorted: %#v", got[0].Parts)
	}
}

func TestGroupPartsSamePartInSeveralDatasetsIsNotAConflict(t *testing.T) {
	manifest := []Entry{{Hash: testHash(1), Path: "f.part0001of0001"}}
	wholes := []Entry{{Hash: testHash(2), Path: "f"}}
	got := GroupParts([]DatasetFiles{
		{ID: "dataset-b", Manifest: manifest, Wholes: wholes},
		{ID: "dataset-a", Manifest: manifest, Wholes: wholes},
	})
	if len(got) != 1 || got[0].Missing {
		t.Fatalf("got %#v, want one complete group", got)
	}
	if len(got[0].Parts) != 1 {
		t.Fatalf("got %d parts, want one", len(got[0].Parts))
	}
	if got[0].Parts[0].Dataset != "dataset-a" {
		t.Fatalf("dataset = %q, want deterministic first copy dataset-a", got[0].Parts[0].Dataset)
	}
}

func TestGroupPartsConflictingCopiesAreMissing(t *testing.T) {
	manifestA := []Entry{{Hash: testHash(1), Path: "f.part0001of0001"}}
	manifestB := []Entry{{Hash: testHash(2), Path: "f.part0001of0001"}}
	wholes := []Entry{{Hash: testHash(3), Path: "f"}}
	got := GroupParts([]DatasetFiles{
		{ID: "a", Manifest: manifestA, Wholes: wholes},
		{ID: "b", Manifest: manifestB, Wholes: wholes},
	})
	if len(got) != 1 || !got[0].Missing {
		t.Fatalf("got %#v, want one group marked missing", got)
	}
}

func TestGroupPartsCatInNameOrder(t *testing.T) {
	partBytes := [][]byte{
		[]byte("first part; "),
		[]byte("second part; "),
		[]byte("third"),
	}
	original := bytes.Join(partBytes, nil)
	whole := sha256.Sum256(original)

	byHash := make(map[string][]byte, len(partBytes))
	entries := make([]Entry, 0, len(partBytes))
	for i, data := range partBytes {
		sum := sha256.Sum256(data)
		hash := fmt.Sprintf("%x", sum)
		byHash[hash] = data
		path, err := PartPath("dir/f.bin", i+1, len(partBytes))
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, Entry{Hash: hash, Path: path})
	}
	// Deliberately present the parts out of order.
	entries[0], entries[1], entries[2] = entries[2], entries[0], entries[1]
	wholeHash := fmt.Sprintf("%x", whole)

	got := GroupEntries(entries, []Entry{{Hash: wholeHash, Path: "dir/f.bin"}})
	if len(got) != 1 {
		t.Fatalf("got %d groups, want 1", len(got))
	}
	split := got[0]
	if split.Missing {
		t.Fatal("complete part set reported missing")
	}
	if split.WholeHash != wholeHash {
		t.Fatalf("whole hash = %q, want %q", split.WholeHash, wholeHash)
	}

	partPaths := make([]string, len(split.Parts))
	var joined []byte
	for i, part := range split.Parts {
		partPaths[i] = part.Path
		joined = append(joined, byHash[part.Hash]...)
	}
	if !sort.StringsAreSorted(partPaths) {
		t.Fatalf("part names not in cat order: %q", partPaths)
	}
	if !bytes.Equal(joined, original) {
		t.Fatalf("joined parts = %q, want %q", joined, original)
	}
	gotWhole := sha256.Sum256(joined)
	if fmt.Sprintf("%x", gotWhole) != wholeHash {
		t.Fatalf("joined whole hash = %x, want %s", gotWhole, wholeHash)
	}
}

func TestGroupPartsIgnoresOrdinaryFiles(t *testing.T) {
	manifest := []Entry{
		{Hash: testHash(1), Path: "ordinary.txt"},
		{Hash: testHash(2), Path: "split.part0001of0002"},
	}
	got := GroupEntries(manifest, []Entry{{Hash: testHash(3), Path: "split"}})
	if len(got) != 1 || got[0].Path != "split" {
		t.Fatalf("got %#v, want only the split file", got)
	}
}

func TestPartPathsWithSpacesAndUnicode(t *testing.T) {
	path, err := PartPath("dir with space/雪.txt", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, ".part0001of0002") {
		t.Fatalf("part path %q lacks suffix", path)
	}
	original, number, total, ok := ParsePartPath(path)
	if !ok || original != "dir with space/雪.txt" || number != 1 || total != 2 {
		t.Fatalf("ParsePartPath(%q) = %q, %d, %d, %v", path, original, number, total, ok)
	}
}
