package dataset

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func TestPackWorkedExample(t *testing.T) {
	source := t.TempDir()
	writePackFile(t, source, "a.txt", bytes.Repeat([]byte("A"), 800))
	writePackFile(t, source, "b.txt", append(bytes.Repeat([]byte("B"), 650), bytes.Repeat([]byte("C"), 650)...))
	writePackFile(t, source, "c.txt", nil)
	writePackFile(t, source, "d.txt", bytes.Repeat([]byte("D"), 1000))
	writePackFile(t, source, "e/f.txt", bytes.Repeat([]byte("E"), 30))
	before := snapshotTree(t, source)

	destination := t.TempDir()
	result, err := Pack(source, destination, PackOptions{
		Collection: "demo",
		SizeCap:    1200,
		Copy:       true,
	})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}

	want := []struct {
		name      string
		size      int64
		fileCount int
		manifest  string
		wholes    string
	}{
		{"demo-000001", 872, 1, workedManifest1, ""},
		{"demo-000002", 809, 1, workedManifest2, workedWholes},
		{"demo-000003", 809, 1, workedManifest3, workedWholes},
		{"demo-000004", 1144, 2, workedManifest4, ""},
		{"demo-000005", 104, 1, workedManifest5, ""},
	}
	if len(result.Datasets) != len(want) {
		t.Fatalf("got %d datasets, want %d", len(result.Datasets), len(want))
	}
	for i, expected := range want {
		dataset := result.Datasets[i]
		if dataset.Collection != "demo" || dataset.Name != expected.name {
			t.Errorf("dataset %d = %s/%s, want demo/%s", i, dataset.Collection, dataset.Name, expected.name)
		}
		if dataset.Size != expected.size || dataset.FileCount != expected.fileCount {
			t.Errorf("%s: size/files = %d/%d, want %d/%d", expected.name, dataset.Size, dataset.FileCount, expected.size, expected.fileCount)
		}
		if got := readPackFile(t, filepath.Join(destination, expected.name, "manifest")); got != expected.manifest {
			t.Errorf("%s manifest:\n%s\nwant:\n%s", expected.name, got, expected.manifest)
		}
		wholesPath := filepath.Join(destination, expected.name, "wholes")
		if expected.wholes == "" {
			if _, err := os.Lstat(wholesPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s has an unexpected wholes file", expected.name)
			}
		} else if got := readPackFile(t, wholesPath); got != expected.wholes {
			t.Errorf("%s wholes = %q, want %q", expected.name, got, expected.wholes)
		}
		assertDatasetWithinCaps(t, filepath.Join(destination, expected.name), dataset, 1200, 10_000)
	}

	after := snapshotTree(t, source)
	if !equalSnapshots(before, after) {
		t.Fatalf("source directory changed:\nbefore %v\nafter  %v", before, after)
	}
}

func TestPackFileCapIsRespected(t *testing.T) {
	source := t.TempDir()
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		writePackFile(t, source, name, []byte("content of "+name))
	}
	result, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", SizeCap: 10_000, FileCap: 2, Copy: true})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(result.Datasets) != 3 {
		t.Fatalf("got %d datasets, want 3", len(result.Datasets))
	}
	wantCounts := []int{2, 2, 1}
	for i, dataset := range result.Datasets {
		if dataset.FileCount != wantCounts[i] {
			t.Errorf("%s file count = %d, want %d", dataset.Name, dataset.FileCount, wantCounts[i])
		}
		if dataset.FileCount > 2 {
			t.Errorf("%s exceeds the file cap", dataset.Name)
		}
	}
}

func TestPackSplitBoundaryUsesManifestAndWholes(t *testing.T) {
	// The path "f" has a 68-byte manifest line. At a 500-byte cap, 432
	// content bytes plus that line are exactly the cap and stay whole.
	for _, test := range []struct {
		name      string
		size      int
		wantSplit bool
	}{
		{name: "exactly cap with line", size: 432, wantSplit: false},
		{name: "one byte more", size: 433, wantSplit: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := t.TempDir()
			writePackFile(t, source, "f", bytes.Repeat([]byte("x"), test.size))
			result, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", SizeCap: 500, Copy: true})
			if err != nil {
				t.Fatalf("Pack: %v", err)
			}
			if test.wantSplit {
				if len(result.Datasets) != 2 {
					t.Fatalf("got %d datasets, want 2", len(result.Datasets))
				}
				for _, dataset := range result.Datasets {
					if len(dataset.Wholes) != 1 {
						t.Errorf("%s has no wholes line", dataset.Name)
					}
					if dataset.Size > 500 {
						t.Errorf("%s size %d exceeds cap", dataset.Name, dataset.Size)
					}
				}
			} else {
				if len(result.Datasets) != 1 {
					t.Fatalf("got %d datasets, want 1", len(result.Datasets))
				}
				if len(result.Datasets[0].Wholes) != 0 {
					t.Fatalf("whole file has a wholes file")
				}
				if result.Datasets[0].Size != 500 {
					t.Fatalf("dataset size = %d, want exactly 500", result.Datasets[0].Size)
				}
			}
		})
	}
}

func TestPackPartsJoinInNameOrder(t *testing.T) {
	source := t.TempDir()
	original := append(bytes.Repeat([]byte("B"), 650), bytes.Repeat([]byte("C"), 650)...)
	writePackFile(t, source, "b.txt", original)
	result, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", SizeCap: 1200, Copy: true})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(result.Datasets) != 2 {
		t.Fatalf("got %d datasets, want 2", len(result.Datasets))
	}

	var joined []byte
	var names []string
	for _, dataset := range result.Datasets {
		if len(dataset.Manifest) != 1 {
			t.Fatalf("%s manifest has %d lines", dataset.Name, len(dataset.Manifest))
		}
		entry := dataset.Manifest[0]
		names = append(names, entry.Path)
		joined = append(joined, readStored(t, filepath.Join(dataset.Directory), entry.Hash)...)
	}
	sort.Strings(names)
	wantNames := []string{"b.txt.part0001of0002", "b.txt.part0002of0002"}
	if fmt.Sprint(names) != fmt.Sprint(wantNames) {
		t.Fatalf("part names = %v, want %v", names, wantNames)
	}
	// The datasets are emitted in part order, which is also name order.
	if !bytes.Equal(joined, original) {
		t.Fatalf("joined parts differ from the original")
	}
	wholeHash := fmt.Sprintf("%x", sha256.Sum256(original))
	if result.Datasets[0].Wholes[0].Hash != wholeHash {
		t.Fatalf("wholes hash = %s, want %s", result.Datasets[0].Wholes[0].Hash, wholeHash)
	}
}

func TestPackDuplicateContentIsStoredOnce(t *testing.T) {
	source := t.TempDir()
	contents := []byte("same bytes")
	writePackFile(t, source, "a.txt", contents)
	writePackFile(t, source, "dir/b.txt", contents)

	destination := t.TempDir()
	result, err := Pack(source, destination, PackOptions{Collection: "demo", SizeCap: 10_000, Copy: true})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(result.Datasets) != 1 {
		t.Fatalf("got %d datasets, want 1", len(result.Datasets))
	}
	dataset := result.Datasets[0]
	if dataset.FileCount != 1 || len(dataset.Manifest) != 2 {
		t.Fatalf("file count/manifest lines = %d/%d, want 1/2", dataset.FileCount, len(dataset.Manifest))
	}
	if dataset.Manifest[0].Hash != dataset.Manifest[1].Hash {
		t.Fatalf("duplicate content has different hashes: %+v", dataset.Manifest)
	}
	if dataset.Manifest[0].Path == dataset.Manifest[1].Path {
		t.Fatalf("manifest lists one path twice: %+v", dataset.Manifest)
	}
	dataFiles := 0
	walkErr := filepath.WalkDir(filepath.Join(destination, dataset.Name), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == filepath.Join(destination, dataset.Name) {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Name() != "manifest" && entry.Name() != "wholes" {
			dataFiles++
		}
		return nil
	})
	if walkErr != nil {
		t.Fatal(walkErr)
	}
	if dataFiles != 1 {
		t.Fatalf("stored data files = %d, want 1", dataFiles)
	}
}

func TestPackSkipsOnlyAlreadyPublishedPathAndHash(t *testing.T) {
	source := t.TempDir()
	writePackFile(t, source, "a.txt", []byte("version one"))
	writePackFile(t, source, "b.txt", []byte("bee"))

	first, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", Copy: true})
	if err != nil {
		t.Fatalf("first Pack: %v", err)
	}
	var published []Entry
	for _, dataset := range first.Datasets {
		published = append(published, dataset.Manifest...)
	}

	second, err := Pack(source, t.TempDir(), PackOptions{
		Collection:       "demo",
		Copy:             true,
		AlreadyPublished: published,
	})
	if err != nil {
		t.Fatalf("second Pack: %v", err)
	}
	if len(second.Datasets) != 0 || len(second.Skipped) != 2 {
		t.Fatalf("second Pack datasets/skipped = %d/%d, want 0/2", len(second.Datasets), len(second.Skipped))
	}

	// A new path with known content is still packed with its bytes.
	writePackFile(t, source, "c.txt", []byte("version one"))
	third, err := Pack(source, t.TempDir(), PackOptions{
		Collection:       "demo",
		Copy:             true,
		AlreadyPublished: published,
	})
	if err != nil {
		t.Fatalf("third Pack: %v", err)
	}
	if len(third.Datasets) != 1 || len(third.Datasets[0].Manifest) != 1 || third.Datasets[0].Manifest[0].Path != "c.txt" {
		t.Fatalf("new path was not packed on its own: %+v", third.Datasets)
	}
	if got := readStored(t, third.Datasets[0].Directory, third.Datasets[0].Manifest[0].Hash); string(got) != "version one" {
		t.Fatalf("new path bytes = %q", got)
	}
	for _, dataset := range third.Datasets {
		published = append(published, dataset.Manifest...)
	}

	// A changed file at an old path is packed under that path.
	writePackFile(t, source, "a.txt", []byte("version two"))
	fourth, err := Pack(source, t.TempDir(), PackOptions{
		Collection:       "demo",
		Copy:             true,
		AlreadyPublished: published,
	})
	if err != nil {
		t.Fatalf("fourth Pack: %v", err)
	}
	if len(fourth.Datasets) != 1 || len(fourth.Datasets[0].Manifest) != 1 || fourth.Datasets[0].Manifest[0].Path != "a.txt" {
		t.Fatalf("changed file was not packed: %+v", fourth.Datasets)
	}
}

func TestPackRunTwiceIsByteIdentical(t *testing.T) {
	source := t.TempDir()
	writePackFile(t, source, "a.txt", bytes.Repeat([]byte("A"), 800))
	writePackFile(t, source, "b.txt", append(bytes.Repeat([]byte("B"), 650), bytes.Repeat([]byte("C"), 650)...))
	writePackFile(t, source, "c.txt", nil)
	writePackFile(t, source, "d.txt", bytes.Repeat([]byte("D"), 1000))
	writePackFile(t, source, "e/f.txt", bytes.Repeat([]byte("E"), 30))

	firstDir := t.TempDir()
	secondDir := t.TempDir()
	options := PackOptions{Collection: "demo", SizeCap: 1200, Copy: true}
	first, err := Pack(source, firstDir, options)
	if err != nil {
		t.Fatalf("first Pack: %v", err)
	}
	second, err := Pack(source, secondDir, options)
	if err != nil {
		t.Fatalf("second Pack: %v", err)
	}
	assertSameTrees(t, firstDir, secondDir)

	// Re-running into the same destination reuses the identical datasets.
	if _, err := Pack(source, firstDir, options); err != nil {
		t.Fatalf("re-run Pack: %v", err)
	}
	assertSameTrees(t, firstDir, secondDir)
	if len(first.Datasets) != len(second.Datasets) {
		t.Fatalf("dataset counts differ: %d and %d", len(first.Datasets), len(second.Datasets))
	}
}

func TestPackDetectsFileChangedAfterHashing(t *testing.T) {
	for _, copyMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("copy=%v", copyMode), func(t *testing.T) {
			source := t.TempDir()
			path := filepath.Join(source, "a.txt")
			writePackFile(t, source, "a.txt", []byte("original"))

			options := PackOptions{Collection: "demo", Copy: copyMode}
			config, err := normalizePackOptions(options)
			if err != nil {
				t.Fatal(err)
			}
			root, err := collectionRoot(source)
			if err != nil {
				t.Fatal(err)
			}
			files, _, _, err := scanFiles(root, config, nil)
			if err != nil {
				t.Fatalf("scanFiles: %v", err)
			}
			plans, err := planDatasets(config, files)
			if err != nil {
				t.Fatalf("planDatasets: %v", err)
			}

			// Same size, different bytes, after the scan.
			if err := os.WriteFile(path, []byte("modified"), 0o644); err != nil {
				t.Fatal(err)
			}
			destination := t.TempDir()
			err = writeDatasetPlans(destination, plans, copyMode)
			if !errors.Is(err, ErrFileChanged) {
				t.Fatalf("writeDatasetPlans error = %v, want ErrFileChanged", err)
			}
			if matches, _ := filepath.Glob(filepath.Join(destination, "demo-*")); len(matches) != 0 {
				t.Fatalf("dataset directories left behind: %v", matches)
			}
		})
	}
}

func TestPackDetectsChangedSplitPart(t *testing.T) {
	source := t.TempDir()
	original := append(bytes.Repeat([]byte("B"), 650), bytes.Repeat([]byte("C"), 650)...)
	path := filepath.Join(source, "b.txt")
	writePackFile(t, source, "b.txt", original)

	options := PackOptions{Collection: "demo", SizeCap: 1200, Copy: true}
	config, err := normalizePackOptions(options)
	if err != nil {
		t.Fatal(err)
	}
	root, err := collectionRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	files, _, _, err := scanFiles(root, config, nil)
	if err != nil {
		t.Fatalf("scanFiles: %v", err)
	}
	plans, err := planDatasets(config, files)
	if err != nil {
		t.Fatalf("planDatasets: %v", err)
	}

	changed := append([]byte(nil), original...)
	changed[700] = 'X'
	if err := os.WriteFile(path, changed, 0o644); err != nil {
		t.Fatal(err)
	}
	destination := t.TempDir()
	if err := writeDatasetPlans(destination, plans, true); !errors.Is(err, ErrFileChanged) {
		t.Fatalf("writeDatasetPlans error = %v, want ErrFileChanged", err)
	}
}

func TestPackDuplicateHashAfterSealStillStoresBytes(t *testing.T) {
	source := t.TempDir()
	contents := bytes.Repeat([]byte("x"), 400)
	writePackFile(t, source, "a", contents)
	writePackFile(t, source, "b", contents)

	// Each manifest line is 68 bytes, so one file plus its line fits a
	// 500-byte cap but two manifest lines do not.
	result, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", SizeCap: 500, Copy: true})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(result.Datasets) != 2 {
		t.Fatalf("got %d datasets, want 2", len(result.Datasets))
	}
	for _, dataset := range result.Datasets {
		if dataset.FileCount != 1 || len(dataset.Manifest) != 1 {
			t.Errorf("%s file count/manifest lines = %d/%d, want 1/1", dataset.Name, dataset.FileCount, len(dataset.Manifest))
		}
		if dataset.Size != 468 {
			t.Errorf("%s size = %d, want 468", dataset.Name, dataset.Size)
		}
		entry := dataset.Manifest[0]
		if got := readStored(t, dataset.Directory, entry.Hash); !bytes.Equal(got, contents) {
			t.Errorf("%s stored bytes differ", dataset.Name)
		}
	}
}

func TestPackHardLinkDefaultAndCopy(t *testing.T) {
	source := t.TempDir()
	writePackFile(t, source, "a.txt", []byte("contents"))
	sourceInfo, err := os.Stat(filepath.Join(source, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}

	linked, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo"})
	if err != nil {
		t.Fatalf("hard-link Pack: %v", err)
	}
	linkedInfo, err := os.Stat(filepath.Join(linked.Datasets[0].Directory, linked.Datasets[0].Manifest[0].Hash[:2], linked.Datasets[0].Manifest[0].Hash))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(sourceInfo, linkedInfo) {
		t.Fatal("default packing did not hard-link the source")
	}

	copied, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", Copy: true})
	if err != nil {
		t.Fatalf("copy Pack: %v", err)
	}
	copiedInfo, err := os.Stat(filepath.Join(copied.Datasets[0].Directory, copied.Datasets[0].Manifest[0].Hash[:2], copied.Datasets[0].Manifest[0].Hash))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(sourceInfo, copiedInfo) {
		t.Fatal("copy mode still shares the source inode")
	}
}

func TestCleanTemporaryRemovesOnlyItsOwnStaging(t *testing.T) {
	destination := t.TempDir()
	ourTemp := filepath.Join(destination, tempName("demo-000001"))
	if err := os.Mkdir(ourTemp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ourTemp, "partial"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, ownerName("demo-000001")), []byte(ownerContents), 0o600); err != nil {
		t.Fatal(err)
	}

	foreignTemp := filepath.Join(destination, ".foreign"+tempSuffix)
	if err := os.Mkdir(foreignTemp, 0o755); err != nil {
		t.Fatal(err)
	}
	foreignOwner := filepath.Join(destination, ".foreign"+tempSuffix+ownerSuffix)
	if err := os.WriteFile(foreignOwner, []byte("not our marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(destination, "keep.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := cleanTemporary(destination); err != nil {
		t.Fatalf("cleanTemporary: %v", err)
	}
	if _, err := os.Lstat(ourTemp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("our staging directory was not removed")
	}
	if _, err := os.Lstat(filepath.Join(destination, ownerName("demo-000001"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("our staging marker was not removed")
	}
	if _, err := os.Lstat(foreignTemp); err != nil {
		t.Errorf("foreign staging directory was removed: %v", err)
	}
	if _, err := os.Lstat(foreignOwner); err != nil {
		t.Errorf("foreign marker was removed: %v", err)
	}
	if _, err := os.Lstat(unrelated); err != nil {
		t.Errorf("unrelated file was removed: %v", err)
	}
}

func TestPackEmptySourceLeavesDestinationAlone(t *testing.T) {
	source := t.TempDir()
	destination := filepath.Join(t.TempDir(), "not-created")
	result, err := Pack(source, destination, PackOptions{Collection: "demo", Copy: true})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(result.Datasets) != 0 {
		t.Fatalf("got %d datasets, want 0", len(result.Datasets))
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination was created for an empty source")
	}
}

func TestPackDoesNotReplaceDifferentDataset(t *testing.T) {
	source := t.TempDir()
	writePackFile(t, source, "a.txt", []byte("first"))
	destination := t.TempDir()
	options := PackOptions{Collection: "demo", Copy: true}
	first, err := Pack(source, destination, options)
	if err != nil {
		t.Fatalf("first Pack: %v", err)
	}
	before := snapshotTree(t, filepath.Join(destination, first.Datasets[0].Name))

	writePackFile(t, source, "a.txt", []byte("second"))
	_, err = Pack(source, destination, options)
	if !errors.Is(err, ErrDatasetExists) {
		t.Fatalf("second Pack error = %v, want ErrDatasetExists", err)
	}
	after := snapshotTree(t, filepath.Join(destination, first.Datasets[0].Name))
	if !equalSnapshots(before, after) {
		t.Fatal("existing dataset was replaced")
	}
	if matches, _ := filepath.Glob(filepath.Join(destination, "*"+tempSuffix)); len(matches) != 0 {
		t.Fatalf("staging directories left behind: %v", matches)
	}
}

func TestPackCleansInterruptedRunEvenWithNoNewFiles(t *testing.T) {
	source := t.TempDir()
	destination := t.TempDir()
	temp := filepath.Join(destination, tempName("demo-000001"))
	if err := os.Mkdir(temp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(temp, "partial"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, ownerName("demo-000001")), []byte(ownerContents), 0o600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(destination, "keep")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Pack(source, destination, PackOptions{Collection: "demo", Copy: true}); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if _, err := os.Lstat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("interrupted staging directory was not removed")
	}
	if _, err := os.Lstat(keep); err != nil {
		t.Fatal("unrelated file was removed")
	}
}

func TestPackPathWithSpaceAndNewline(t *testing.T) {
	source := t.TempDir()
	name := "dir/line\nbreak file.txt"
	contents := []byte("contents")
	writePackFile(t, source, name, contents)

	result, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", Copy: true})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(result.Datasets) != 1 {
		t.Fatalf("got %d datasets, want 1", len(result.Datasets))
	}
	dataset := result.Datasets[0]
	if len(dataset.Manifest) != 1 || dataset.Manifest[0].Path != name {
		t.Fatalf("manifest = %+v, want path %q", dataset.Manifest, name)
	}
	manifestFile, err := os.Open(filepath.Join(dataset.Directory, "manifest"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := ReadManifest(manifestFile)
	manifestFile.Close()
	if err != nil {
		t.Fatalf("ReadManifest: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != name {
		t.Fatalf("round-tripped manifest = %+v", entries)
	}
	wantSize := int64(len(contents)) + int64(manifestLineLength(name))
	if dataset.Size != wantSize {
		t.Fatalf("size = %d, want %d", dataset.Size, wantSize)
	}
}

func TestPackRandomCapsAreRespected(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	for iteration := 0; iteration < 25; iteration++ {
		source := t.TempDir()
		fileCount := 1 + random.Intn(20)
		for i := 0; i < fileCount; i++ {
			name := fmt.Sprintf("d%d/f%d", random.Intn(4), i)
			contents := bytes.Repeat([]byte{byte(random.Intn(5))}, random.Intn(800))
			writePackFile(t, source, name, contents)
		}
		sizeCap := int64(300 + random.Intn(1700))
		fileCap := 1 + random.Intn(5)
		result, err := Pack(source, t.TempDir(), PackOptions{
			Collection: "demo",
			SizeCap:    sizeCap,
			FileCap:    fileCap,
			Copy:       true,
		})
		if err != nil {
			t.Fatalf("iteration %d: Pack: %v", iteration, err)
		}
		for _, dataset := range result.Datasets {
			assertDatasetWithinCaps(t, dataset.Directory, dataset, sizeCap, fileCap)
		}
	}
}

func TestSplitPlanRefusals(t *testing.T) {
	if _, _, err := splitPlan("f", 2_000_000, 300); !errors.Is(err, ErrUnrepresentable) {
		t.Fatalf("more than 9999 parts: error = %v, want ErrUnrepresentable", err)
	}
	if _, _, err := splitPlan("f", 100, 100); !errors.Is(err, ErrUnrepresentable) {
		t.Fatalf("no room for part lines: error = %v, want ErrUnrepresentable", err)
	}
}

func TestPackUnreadableFileReportsPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits do not make a file unreadable on Windows")
	}
	source := t.TempDir()
	path := filepath.Join(source, "secret.txt")
	writePackFile(t, source, "secret.txt", []byte("secret"))
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0o600)
	if file, err := os.Open(path); err == nil {
		file.Close()
		t.Skip("this user can read a file with mode 000")
	}

	_, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", Copy: true})
	if err == nil {
		t.Fatal("Pack succeeded with an unreadable file")
	}
	var fileErr *FileError
	if !errors.As(err, &fileErr) {
		t.Fatalf("error = %T %v, want *FileError", err, err)
	}
	if fileErr.Path != "secret.txt" {
		t.Fatalf("error path = %q, want secret.txt", fileErr.Path)
	}
	if !strings.Contains(err.Error(), "secret.txt") {
		t.Fatalf("error %q does not name the path", err)
	}
}

func TestPackSkipsSymbolicLinkWithWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symbolic links needs privileges on Windows")
	}
	source := t.TempDir()
	writePackFile(t, source, "real.txt", []byte("real"))
	if err := os.Symlink("real.txt", filepath.Join(source, "link.txt")); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	result, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", Copy: true, Warnings: &warnings})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(result.Datasets) != 1 || len(result.Datasets[0].Manifest) != 1 {
		t.Fatalf("symlink was packed: %+v", result.Datasets)
	}
	if len(result.Warnings) != 1 || result.Warnings[0].Path != "link.txt" {
		t.Fatalf("warnings = %+v", result.Warnings)
	}
	if !strings.Contains(warnings.String(), "link.txt") {
		t.Fatalf("warning output = %q", warnings.String())
	}
}

func TestPackRejectsReservedPartSuffix(t *testing.T) {
	source := t.TempDir()
	writePackFile(t, source, "movie.part0001of0002", []byte("pretend"))
	_, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", Copy: true})
	if err == nil || !strings.Contains(err.Error(), "reserved part suffix") {
		t.Fatalf("Pack error = %v, want reserved part suffix", err)
	}
}

func TestPackRejectsDestinationInsideSource(t *testing.T) {
	source := t.TempDir()
	writePackFile(t, source, "a.txt", []byte("a"))
	_, err := Pack(source, filepath.Join(source, "out"), PackOptions{Collection: "demo", Copy: true})
	if !errors.Is(err, ErrInvalidPackOptions) {
		t.Fatalf("Pack error = %v, want ErrInvalidPackOptions", err)
	}
	entries, readErr := os.ReadDir(source)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 1 {
		t.Fatalf("destination was created inside the source: %v", entries)
	}
}

func TestPackMemoryDoesNotGrowWithFileSize(t *testing.T) {
	if testing.Short() {
		t.Skip("large sparse-file test")
	}
	const size = 256 << 20
	source := t.TempDir()
	path := filepath.Join(source, "large.bin")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(size); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	result, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo"})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(result.Datasets) != 1 || result.Datasets[0].Size != int64(size)+int64(manifestLineLength("large.bin")) {
		t.Fatalf("unexpected dataset: %+v", result.Datasets)
	}
	// A 256 MB file must not produce hundreds of MB of allocation. The
	// buffers are fixed-size; this bound leaves room for test overhead.
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 64<<20 {
		t.Fatalf("packing allocated %d bytes for a %d-byte file", allocated, int64(size))
	}
}

func TestPackedDatasetsVerifyWithSHA256Sum(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test file names use Unix-only characters")
	}
	tool := requireGNUSHA256Sum(t)
	source := t.TempDir()
	writePackFile(t, source, "a.txt", bytes.Repeat([]byte("A"), 800))
	writePackFile(t, source, "b.txt", append(bytes.Repeat([]byte("B"), 650), bytes.Repeat([]byte("C"), 650)...))
	writePackFile(t, source, "c.txt", nil)
	writePackFile(t, source, "d.txt", bytes.Repeat([]byte("D"), 1000))
	writePackFile(t, source, "e/f.txt", bytes.Repeat([]byte("E"), 30))

	result, err := Pack(source, t.TempDir(), PackOptions{Collection: "demo", SizeCap: 1200, Copy: true})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	for _, dataset := range result.Datasets {
		restored := t.TempDir()
		for _, entry := range dataset.Manifest {
			contents := readStored(t, dataset.Directory, entry.Hash)
			target, err := SafeJoin(restored, entry.Path)
			if err != nil {
				t.Fatalf("SafeJoin(%q): %v", entry.Path, err)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, contents, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(tool, "-c", filepath.Join(dataset.Directory, "manifest"))
		cmd.Dir = restored
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s manifest check: %v\n%s", dataset.Name, err, output)
		}
	}

	// Join the parts of every split file in name order and check the
	// wholes line with the stock tool.
	for _, dataset := range result.Datasets {
		if len(dataset.Wholes) == 0 {
			continue
		}
		original := dataset.Wholes[0].Path
		type partLocation struct {
			directory string
			entry     Entry
		}
		parts := make(map[int]partLocation)
		total := 0
		for _, candidate := range result.Datasets {
			for _, entry := range candidate.Manifest {
				path, number, count, ok := ParsePartPath(entry.Path)
				if ok && path == original {
					parts[number] = partLocation{directory: candidate.Directory, entry: entry}
					total = count
				}
			}
		}
		if len(parts) != total {
			t.Fatalf("found %d of %d parts for %s", len(parts), total, original)
		}
		restored := t.TempDir()
		target, err := SafeJoin(restored, original)
		if err != nil {
			t.Fatalf("SafeJoin(%q): %v", original, err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		joined, err := os.Create(target)
		if err != nil {
			t.Fatal(err)
		}
		for number := 1; number <= total; number++ {
			part, ok := parts[number]
			if !ok {
				t.Fatalf("missing part %d of %s", number, original)
			}
			if _, err := joined.Write(readStored(t, part.directory, part.entry.Hash)); err != nil {
				t.Fatal(err)
			}
		}
		if err := joined.Close(); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(tool, "-c", filepath.Join(dataset.Directory, "wholes"))
		cmd.Dir = restored
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s wholes check: %v\n%s", dataset.Name, err, output)
		}
	}
}

func TestManifestLineLengthMatchesWriter(t *testing.T) {
	paths := []string{
		"plain.txt",
		"with space/and-dash-é.txt",
		"line\nbreak.txt",
		"back\\slash.txt",
	}
	for _, path := range paths {
		var buffer bytes.Buffer
		if err := WriteManifest(&buffer, []Entry{{Hash: strings.Repeat("0", 64), Path: path}}); err != nil {
			t.Fatalf("WriteManifest(%q): %v", path, err)
		}
		if buffer.Len() != manifestLineLength(path) {
			t.Errorf("manifestLineLength(%q) = %d, written %d", path, manifestLineLength(path), buffer.Len())
		}
	}
}

func writePackFile(t *testing.T, root, name string, contents []byte) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readPackFile(t *testing.T, path string) string {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

func readStored(t *testing.T, datasetDir, hash string) []byte {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(datasetDir, hash[:2], hash))
	if err != nil {
		t.Fatal(err)
	}
	return contents
}

func assertDatasetWithinCaps(t *testing.T, dir string, dataset DatasetDescription, sizeCap int64, fileCap int) {
	t.Helper()
	if dataset.Size > sizeCap {
		t.Errorf("%s size %d exceeds %d", dataset.Name, dataset.Size, sizeCap)
	}
	if dataset.FileCount > fileCap {
		t.Errorf("%s file count %d exceeds %d", dataset.Name, dataset.FileCount, fileCap)
	}
	var total int64
	stored := make(map[string]bool)
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		total += info.Size()
		if filepath.Dir(rel) != "." {
			stored[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != dataset.FileCount {
		t.Errorf("%s stored data files = %d, description says %d", dataset.Name, len(stored), dataset.FileCount)
	}
	if total != dataset.Size {
		t.Errorf("%s on-disk size = %d, description says %d", dataset.Name, total, dataset.Size)
	}
}

type snapshotEntry struct {
	dir  bool
	hash string
}

func snapshotTree(t *testing.T, root string) map[string]snapshotEntry {
	t.Helper()
	result := make(map[string]snapshotEntry)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := snapshotEntry{dir: info.IsDir()}
		if !info.IsDir() {
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			item.hash = fmt.Sprintf("%x", sha256.Sum256(contents))
		}
		result[filepath.ToSlash(rel)] = item
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func equalSnapshots(a, b map[string]snapshotEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for path, left := range a {
		right, ok := b[path]
		if !ok || left != right {
			return false
		}
	}
	return true
}

func assertSameTrees(t *testing.T, a, b string) {
	t.Helper()
	left := snapshotTree(t, a)
	right := snapshotTree(t, b)
	if !equalSnapshots(left, right) {
		t.Fatalf("directories differ:\n%v\n%v", left, right)
	}
}
