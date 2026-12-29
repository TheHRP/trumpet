package catalog

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/index"
)

const (
	workedManifest1 = "0816ce95452b2213a15648a462086688f8929c9dd7c6ce9044f6b3ee411ed91d  a.txt\n"
	workedManifest2 = "eb010007096d572acd642c62614447bcc60e931712d53b47b0adaeb3d7ae6129  b.txt.part0001of0002\n"
	workedManifest3 = "96bce4c0f15131cedaa30ca4ee11614ef8fda4cd7757d7bb188be9561550eabd  b.txt.part0002of0002\n"
	workedManifest4 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  c.txt\n" +
		"c76cd26ee5fe20a8f0bbf376a1cf15fb1f87f203d7e64ca5b650b253af3edafc  d.txt\n"
	workedManifest5 = "4e63a63be541fc6370919f51c9f83b80fa4ec1f04a761cf358d80118080b3655  e/f.txt\n"
	workedWholes    = "038d28386422d08087105f7cdd10bc62eb5b479b49875e9143eec033e559f116  b.txt\n"

	workedCatalogManifest = "243200be297a2f5e9075b58b7e064a90b3088ce826b543fc879b7fabffba9555  1/demo-000001/manifest\n" +
		"3d974745392df852b1396c04e79a3708ac6250afc9f4ce80ba61ecb7ae5604d2  1/demo-000002/manifest\n" +
		"ab5dda8a55ee9ee6911509d9fd8ccd5cc553b16fa8d33120ef0ad4b2f4b0ff1a  1/demo-000002/wholes\n" +
		"1877bbd8440f95a4971975c400eaa65921cd8b112a7b19e67b57a586e43d8b7e  1/demo-000003/manifest\n" +
		"ab5dda8a55ee9ee6911509d9fd8ccd5cc553b16fa8d33120ef0ad4b2f4b0ff1a  1/demo-000003/wholes\n" +
		"81e52035b825057f524781410e0ee65480a79b06dcfcff130e591e09b60f0c2c  1/demo-000004/manifest\n" +
		"b62d7de8cdbdc5621add33eecb9cee7d5320cc03171c290ab7e493504bd1a41f  1/demo-000005/manifest\n"
)

func testID(n byte) string {
	return fmt.Sprintf("%040x", n)
}

func workedDatasets() []Dataset {
	return []Dataset{
		{DatasetID: testID(1), Name: "demo-000001", Collection: "demo", Manifest: mustEntries(workedManifest1)},
		{DatasetID: testID(2), Name: "demo-000002", Collection: "demo", Manifest: mustEntries(workedManifest2), Wholes: mustEntries(workedWholes)},
		{DatasetID: testID(3), Name: "demo-000003", Collection: "demo", Manifest: mustEntries(workedManifest3), Wholes: mustEntries(workedWholes)},
		{DatasetID: testID(4), Name: "demo-000004", Collection: "demo", Manifest: mustEntries(workedManifest4)},
		{DatasetID: testID(5), Name: "demo-000005", Collection: "demo", Manifest: mustEntries(workedManifest5)},
	}
}

func workedOrder() []index.Dataset {
	return []index.Dataset{
		{DatasetID: testID(1), Name: "demo-000001", Collection: "demo", AddPosition: 1, AddSegment: 1},
		{DatasetID: testID(2), Name: "demo-000002", Collection: "demo", AddPosition: 2, AddSegment: 1},
		{DatasetID: testID(3), Name: "demo-000003", Collection: "demo", AddPosition: 3, AddSegment: 1},
		{DatasetID: testID(4), Name: "demo-000004", Collection: "demo", AddPosition: 4, AddSegment: 1},
		{DatasetID: testID(5), Name: "demo-000005", Collection: "demo", AddPosition: 5, AddSegment: 1},
	}
}

func mustEntries(text string) []dataset.Entry {
	entries, err := dataset.ReadManifest(strings.NewReader(text))
	if err != nil {
		panic(err)
	}
	return entries
}

func TestWorkedExampleCatalogMatchesArchitecture(t *testing.T) {
	destination := t.TempDir()
	result, err := Build(destination, 1, workedDatasets(), BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(result.Datasets) != 1 {
		t.Fatalf("catalog datasets = %d, want 1", len(result.Datasets))
	}
	built := result.Datasets[0]
	if built.Collection != "catalog" || built.Name != "catalog-000001" {
		t.Fatalf("catalog identity = %s/%s", built.Collection, built.Name)
	}
	if built.Size != 1155 {
		t.Errorf("catalog size = %d, want 1155", built.Size)
	}
	manifest := readTestFile(t, filepath.Join(built.Directory, "manifest"))
	if manifest != workedCatalogManifest {
		t.Fatalf("catalog manifest:\n%s\nwant:\n%s", manifest, workedCatalogManifest)
	}
	if _, err := os.Stat(filepath.Join(built.Directory, "wholes")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("catalog has its own wholes file")
	}

	catalog, err := Read(built.Directory)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if catalog.Segment != 1 || len(catalog.Datasets) != 5 {
		t.Fatalf("Read returned segment %d with %d datasets", catalog.Segment, len(catalog.Datasets))
	}
	sources := workedDatasets()
	for i := range sources {
		if !reflect.DeepEqual(catalog.Datasets[i].Manifest, sources[i].Manifest) {
			t.Errorf("%s manifest = %#v, want %#v", sources[i].Name, catalog.Datasets[i].Manifest, sources[i].Manifest)
		}
		if !reflect.DeepEqual(catalog.Datasets[i].Wholes, sources[i].Wholes) {
			t.Errorf("%s wholes = %#v, want %#v", sources[i].Name, catalog.Datasets[i].Wholes, sources[i].Wholes)
		}
	}

	withIDs, err := Read(built.Directory, workedOrder())
	if err != nil {
		t.Fatalf("Read with log order: %v", err)
	}
	for i := range sources {
		if withIDs.Datasets[i].DatasetID != sources[i].DatasetID {
			t.Errorf("%s ID = %q, want %q", sources[i].Name, withIDs.Datasets[i].DatasetID, sources[i].DatasetID)
		}
	}

	// Building the same segment twice is byte-identical.
	again := t.TempDir()
	if _, err := Build(again, 1, workedDatasets(), BuildOptions{SizeCap: 1200}); err != nil {
		t.Fatalf("second Build: %v", err)
	}
	assertSameTree(t, destination, again)
	// Re-running into the same directory is a no-op, not a replacement.
	if _, err := Build(destination, 1, workedDatasets(), BuildOptions{SizeCap: 1200}); err != nil {
		t.Fatalf("repeat Build into same directory: %v", err)
	}
	assertSameTree(t, destination, again)
}

func TestWorkedExampleExtendedToTwoSegmentsAndLaterWins(t *testing.T) {
	changedHash := sha256.Sum256([]byte("new a"))
	changed := Dataset{
		DatasetID:  testID(6),
		Name:       "demo-000006",
		Collection: "demo",
		Manifest: []dataset.Entry{
			{Hash: fmt.Sprintf("%x", changedHash), Path: "a.txt"},
			{Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("pdf"))), Path: "dir/xyz.pdf"},
		},
	}
	firstDir, secondDir := t.TempDir(), t.TempDir()
	first, err := Build(firstDir, 1, workedDatasets(), BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Datasets) != 1 || first.Datasets[0].Name != "catalog-000001" {
		t.Fatalf("first catalog = %#v", first.Datasets)
	}
	second, err := Build(secondDir, 2, []Dataset{changed}, BuildOptions{SizeCap: 1200, StartSequence: 2})
	if err != nil {
		t.Fatal(err)
	}
	if second.Datasets[0].Name != "catalog-000002" {
		t.Fatalf("second catalog name = %q, want catalog-000002", second.Datasets[0].Name)
	}

	order := append(workedOrder(), index.Dataset{
		DatasetID: testID(6), Name: "demo-000006", Collection: "demo", AddPosition: 6, AddSegment: 2,
	})
	catalogs, err := ReadCatalogs(firstDir, order)
	if err != nil {
		t.Fatal(err)
	}
	more, err := ReadCatalogs(secondDir, order)
	if err != nil {
		t.Fatal(err)
	}
	catalogs = append(catalogs, more...)

	matches, err := Search(catalogs, order, regexp.MustCompile(`a\.txt$`))
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("matches = %d, want 1: %#v", len(matches), matches)
	}
	match := matches[0]
	if match.Collection != "demo" || match.Path != "a.txt" || match.DatasetID != testID(6) {
		t.Fatalf("later-wins result = %#v", match)
	}
	if match.Hash != fmt.Sprintf("%x", changedHash) {
		t.Fatalf("later hash = %q, want %x", match.Hash, changedHash)
	}

	endAnchored, err := Search(catalogs, order, regexp.MustCompile(`xyz\.pdf$`))
	if err != nil {
		t.Fatal(err)
	}
	if len(endAnchored) != 1 || endAnchored[0].Path != "dir/xyz.pdf" {
		t.Fatalf("end-anchored search = %#v", endAnchored)
	}

	// A path in two collections is two results.
	other := Dataset{
		DatasetID:  testID(7),
		Name:       "other-000001",
		Collection: "other",
		Manifest:   []dataset.Entry{{Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("same"))), Path: "shared.txt"}},
	}
	otherDir := t.TempDir()
	otherResult, err := Build(otherDir, 1, []Dataset{other}, BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatal(err)
	}
	otherOrder := []index.Dataset{{DatasetID: testID(7), Name: "other-000001", Collection: "other", AddPosition: 7, AddSegment: 1}}
	otherCatalog, err := Read(otherResult.Datasets[0].Directory, otherOrder)
	if err != nil {
		t.Fatal(err)
	}
	sharedSource := Dataset{
		DatasetID:  testID(8),
		Name:       "demo-000007",
		Collection: "demo",
		Manifest:   []dataset.Entry{{Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("same"))), Path: "shared.txt"}},
	}
	sharedDir := t.TempDir()
	sharedResult, err := Build(sharedDir, 2, []Dataset{sharedSource}, BuildOptions{SizeCap: 1200, StartSequence: 3})
	if err != nil {
		t.Fatal(err)
	}
	sharedOrder := append(otherOrder, index.Dataset{DatasetID: testID(8), Name: "demo-000007", Collection: "demo", AddPosition: 8, AddSegment: 2})
	sharedCatalog, err := Read(sharedResult.Datasets[0].Directory, sharedOrder)
	if err != nil {
		t.Fatal(err)
	}
	both, err := Search([]Catalog{otherCatalog, sharedCatalog}, sharedOrder, regexp.MustCompile(`shared\.txt$`))
	if err != nil {
		t.Fatal(err)
	}
	if len(both) != 2 || both[0].Collection != "demo" || both[1].Collection != "other" {
		t.Fatalf("same path in two collections = %#v", both)
	}
}

func TestSearchGathersSplitFileFromThreeDatasetsInOrder(t *testing.T) {
	partData := [][]byte{[]byte("first "), []byte("second "), []byte("third")}
	original := bytes.Join(partData, nil)
	wholeHash := fmt.Sprintf("%x", sha256.Sum256(original))

	sources := make([]Dataset, 0, 3)
	order := make([]index.Dataset, 0, 3)
	for i, data := range partData {
		partHash := fmt.Sprintf("%x", sha256.Sum256(data))
		partPath, err := dataset.PartPath("dir/f.bin", i+1, 3)
		if err != nil {
			t.Fatal(err)
		}
		id := testID(byte(20 + i))
		name := fmt.Sprintf("demo-%06d", i+1)
		sources = append(sources, Dataset{
			DatasetID:  id,
			Name:       name,
			Collection: "demo",
			Manifest:   []dataset.Entry{{Hash: partHash, Path: partPath}},
			Wholes:     []dataset.Entry{{Hash: wholeHash, Path: "dir/f.bin"}},
		})
		order = append(order, index.Dataset{
			DatasetID: id, Name: name, Collection: "demo", AddPosition: i + 1, AddSegment: 1,
		})
	}

	destination := t.TempDir()
	built, err := Build(destination, 1, sources, BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := Read(built.Datasets[0].Directory, order)
	if err != nil {
		t.Fatal(err)
	}
	matches, err := Search(catalog, order, regexp.MustCompile(`f\.bin$`))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("matches = %d, want 1", len(matches))
	}
	match := matches[0]
	if !match.Split || match.Missing || match.Path != "dir/f.bin" || match.Hash != wholeHash {
		t.Fatalf("split result = %#v", match)
	}
	if len(match.Parts) != 3 {
		t.Fatalf("parts = %d, want 3", len(match.Parts))
	}
	for i, part := range match.Parts {
		if part.Number != i+1 || part.Dataset != testID(byte(20+i)) || part.Total != 3 {
			t.Errorf("part %d = %#v", i, part)
		}
	}

	// Remove the middle part's dataset: the file is still returned, with
	// the missing part stated.
	missingCatalog, err := Build(t.TempDir(), 1, []Dataset{sources[0], sources[2]}, BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatal(err)
	}
	missing, err := Read(missingCatalog.Datasets[0].Directory, []index.Dataset{order[0], order[2]})
	if err != nil {
		t.Fatal(err)
	}
	matches, err = Search(missing, []index.Dataset{order[0], order[2]}, regexp.MustCompile(`f\.bin$`))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || !matches[0].Missing || !matches[0].MissingPart || len(matches[0].Parts) != 2 {
		t.Fatalf("missing-part result = %#v", matches)
	}
}

func TestCatalogNeverDescribesCatalog(t *testing.T) {
	_, err := Build(t.TempDir(), 1, []Dataset{{
		DatasetID:  testID(1),
		Name:       "catalog-000001",
		Collection: "catalog",
		Manifest:   []dataset.Entry{{Hash: testID(1) + testID(1)[:24], Path: "x"}},
	}}, BuildOptions{SizeCap: 1200})
	if !errors.Is(err, ErrCatalogRecursion) {
		t.Fatalf("Build catalog input error = %v, want ErrCatalogRecursion", err)
	}

	// A hand-built catalog logical path that names a catalog dataset is
	// refused by Read even though it is a safe path.
	dir := t.TempDir()
	writeRaw(t, filepath.Join(dir, "manifest"), []byte(fmt.Sprintf("%064x  1/catalog-000001/manifest\n", 1)))
	_, err = Read(dir)
	if !errors.Is(err, ErrCatalogRecursion) {
		t.Fatalf("catalog logical path error = %v, want ErrCatalogRecursion", err)
	}
}

func TestSearchRefusesCatalogCollection(t *testing.T) {
	manual := Catalog{
		Segment: 1,
		Datasets: []Dataset{{
			DatasetID:  testID(1),
			Name:       "catalog-000001",
			Collection: "catalog",
			Manifest:   []dataset.Entry{{Hash: fmt.Sprintf("%064x", 1), Path: "x"}},
		}},
	}
	_, err := Search(manual, nil, regexp.MustCompile(`x$`))
	if !errors.Is(err, ErrCatalogRecursion) {
		t.Fatalf("Search error = %v, want ErrCatalogRecursion", err)
	}
}

func TestReadRefusesHostilePaths(t *testing.T) {
	// The logical catalog path itself fails TOOT-31 before any other file is
	// opened.
	dir := t.TempDir()
	manifest := fmt.Sprintf("%064x  1/demo-000001/manifest\n", 1)
	manifest = strings.Replace(manifest, "1/demo-000001/manifest", "1/../evil", 1)
	writeRaw(t, filepath.Join(dir, "manifest"), []byte(manifest))
	_, err := Read(dir)
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("hostile logical path error = %v, want ErrUnsafePath", err)
	}

	// A path that passes TOOT-31 but is not one of the two catalog member
	// kinds is refused.
	writeRaw(t, filepath.Join(dir, "manifest"), []byte(fmt.Sprintf("%064x  1/demo-000001/other\n", 1)))
	_, err = Read(dir)
	if !errors.Is(err, ErrInvalidCatalog) {
		t.Fatalf("non-catalog member error = %v, want ErrInvalidCatalog", err)
	}

	// A hostile path inside a copied manifest is refused by the same rules.
	copied := []byte(fmt.Sprintf("%064x  ../escape\n", 2))
	copiedHash := fmt.Sprintf("%x", sha256.Sum256(copied))
	writeStored(t, dir, copied)
	logical := fmt.Sprintf("%s  1/demo-000001/manifest\n", copiedHash)
	writeRaw(t, filepath.Join(dir, "manifest"), []byte(logical))
	_, err = Read(dir)
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("hostile copied path error = %v, want ErrUnsafePath", err)
	}
}

func TestSearchJoinsManifestAndWholesAcrossCatalogBoundary(t *testing.T) {
	// A file cap of one puts every logical copy in its own catalog dataset,
	// so a part's manifest and its wholes line are in different catalogs.
	// The approved packing rule allows that; searching the catalog set must
	// still recover the whole split file and its whole-file hash.
	destination := t.TempDir()
	built, err := Build(destination, 1, workedDatasets(), BuildOptions{SizeCap: 10_000, FileCap: 1})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(built.Datasets) < 7 {
		t.Fatalf("catalog datasets = %d, want at least 7", len(built.Datasets))
	}
	catalogs, err := ReadCatalogs(destination, workedOrder())
	if err != nil {
		t.Fatalf("ReadCatalogs: %v", err)
	}
	matches, err := Search(catalogs, workedOrder(), regexp.MustCompile(`b\.txt$`))
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("matches = %d, want 1", len(matches))
	}
	match := matches[0]
	if !match.Split || match.Missing || len(match.Parts) != 2 {
		t.Fatalf("split result = %#v", match)
	}
	if match.Hash != "038d28386422d08087105f7cdd10bc62eb5b479b49875e9143eec033e559f116" {
		t.Fatalf("whole hash = %q", match.Hash)
	}
	if match.Parts[0].Dataset != testID(2) || match.Parts[1].Dataset != testID(3) {
		t.Fatalf("part datasets = %#v", match.Parts)
	}
}

func TestCatalogOverCapUsesSeveralDatasetsAndRefusesSplit(t *testing.T) {
	destination := t.TempDir()
	result, err := Build(destination, 1, workedDatasets(), BuildOptions{SizeCap: 500, FileCap: 2})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(result.Datasets) < 2 {
		t.Fatalf("catalog datasets = %d, want several", len(result.Datasets))
	}
	seen := make(map[string]bool)
	for _, catalog := range result.Datasets {
		if catalog.Size > 500 || catalog.FileCount > 2 {
			t.Errorf("%s size/files = %d/%d, caps are 500/2", catalog.Name, catalog.Size, catalog.FileCount)
		}
		if _, err := os.Stat(filepath.Join(catalog.Directory, "wholes")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s has its own wholes file", catalog.Name)
		}
		read, err := Read(catalog.Directory)
		if err != nil {
			t.Fatalf("Read %s: %v", catalog.Name, err)
		}
		for _, record := range read.Datasets {
			seen[record.Name] = true
		}
	}
	for _, source := range workedDatasets() {
		if !seen[source.Name] {
			t.Errorf("catalog set omits %s", source.Name)
		}
	}

	_, err = Build(t.TempDir(), 1, workedDatasets(), BuildOptions{SizeCap: 100})
	if !errors.Is(err, dataset.ErrCatalogWouldSplit) {
		t.Fatalf("over-cap copied manifest error = %v, want ErrCatalogWouldSplit", err)
	}
}

func TestSearchReadsOnlyCatalogDirectories(t *testing.T) {
	parent := t.TempDir()
	catalogDir := filepath.Join(parent, "catalog-000001")
	dataDir := filepath.Join(parent, "demo-000001")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	source := Dataset{
		DatasetID:  testID(1),
		Name:       "demo-000001",
		Collection: "demo",
		Manifest:   []dataset.Entry{{Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("data"))), Path: "only.txt"}},
	}
	built, err := Build(parent, 1, []Dataset{source}, BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatal(err)
	}
	if built.Datasets[0].Directory != catalogDir {
		t.Fatalf("catalog directory = %s, want %s", built.Datasets[0].Directory, catalogDir)
	}
	order := []index.Dataset{{DatasetID: testID(1), Name: "demo-000001", Collection: "demo", AddPosition: 1, AddSegment: 1}}
	if _, err := Read(catalogDir, order); err != nil {
		t.Fatal(err)
	}

	// Poison every data dataset path. Search receives only the catalog
	// directory and must not open the sibling data dataset.
	if err := os.WriteFile(filepath.Join(dataDir, "manifest"), []byte("not a manifest"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dataDir); err != nil {
		t.Fatal(err)
	}
	matches, err := Search(catalogDir, order, regexp.MustCompile(`only\.txt$`))
	if err != nil {
		t.Fatalf("Search touched a data dataset: %v", err)
	}
	if len(matches) != 1 || matches[0].DatasetID != testID(1) {
		t.Fatalf("matches = %#v", matches)
	}
}

func TestSplitPartMissingFromCatalogIsReported(t *testing.T) {
	// A single catalog with parts 1 and 3 of a three-part file reports the
	// gap rather than pretending the file is complete.
	whole := fmt.Sprintf("%x", sha256.Sum256([]byte("whole")))
	part := func(number int) dataset.Entry {
		path, _ := dataset.PartPath("f", number, 3)
		return dataset.Entry{Hash: fmt.Sprintf("%064x", number), Path: path}
	}
	sources := []Dataset{
		{DatasetID: testID(1), Name: "demo-000001", Collection: "demo", Manifest: []dataset.Entry{part(1)}, Wholes: []dataset.Entry{{Hash: whole, Path: "f"}}},
		{DatasetID: testID(2), Name: "demo-000002", Collection: "demo", Manifest: []dataset.Entry{part(3)}, Wholes: []dataset.Entry{{Hash: whole, Path: "f"}}},
	}
	built, err := Build(t.TempDir(), 1, sources, BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatal(err)
	}
	order := []index.Dataset{
		{DatasetID: testID(1), Name: "demo-000001", Collection: "demo", AddPosition: 1, AddSegment: 1},
		{DatasetID: testID(2), Name: "demo-000002", Collection: "demo", AddPosition: 2, AddSegment: 1},
	}
	catalog, err := Read(built.Datasets[0].Directory, order)
	if err != nil {
		t.Fatal(err)
	}
	matches, err := Search(catalog, order, regexp.MustCompile(`f$`))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || !matches[0].Missing || len(matches[0].Parts) != 2 {
		t.Fatalf("matches = %#v", matches)
	}
	if matches[0].Parts[0].Number != 1 || matches[0].Parts[1].Number != 3 {
		t.Fatalf("part order = %#v", matches[0].Parts)
	}
}

func TestBuildRejectsUnsafeAndCatalogInputs(t *testing.T) {
	_, err := Build(t.TempDir(), 1, []Dataset{{
		DatasetID:  testID(1),
		Name:       "demo-000001",
		Collection: "demo",
		Manifest:   []dataset.Entry{{Hash: fmt.Sprintf("%064x", 1), Path: "../evil"}},
	}})
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("unsafe build input error = %v", err)
	}
	_, err = Build(t.TempDir(), 1, []Dataset{{
		DatasetID:  testID(1),
		Name:       "demo-000001",
		Collection: "catalog",
		Manifest:   []dataset.Entry{{Hash: fmt.Sprintf("%064x", 1), Path: "x"}},
	}})
	if !errors.Is(err, ErrCatalogRecursion) {
		t.Fatalf("catalog build input error = %v", err)
	}
}

func writeStored(t *testing.T, dir string, data []byte) string {
	t.Helper()
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	path := filepath.Join(dir, hash[:2], hash)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return hash
}

func writeRaw(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertSameTree(t *testing.T, a, b string) {
	t.Helper()
	left := snapshot(t, a)
	right := snapshot(t, b)
	if !reflect.DeepEqual(left, right) {
		t.Fatalf("trees differ:\n%v\n%v", left, right)
	}
}

func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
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
		if entry.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = fmt.Sprintf("%x", sha256.Sum256(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSearchOrderCanBeIDOnlyAndCanOmitCatalogDatasets(t *testing.T) {
	built, err := Build(t.TempDir(), 1, workedDatasets()[:2], BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := Read(built.Datasets[0].Directory)
	if err != nil {
		t.Fatal(err)
	}
	order := []index.Dataset{{DatasetID: testID(1)}, {DatasetID: testID(2)}}
	matches, err := Search(catalog, order, regexp.MustCompile(`a\.txt$`))
	if err != nil {
		t.Fatalf("Search with ID-only order: %v", err)
	}
	if len(matches) != 1 || matches[0].DatasetID != testID(1) {
		t.Fatalf("matches = %#v", matches)
	}

	// An order that omits a catalog dataset narrows the search; it does not
	// make the rest of the catalog unreadable.
	matches, err = Search(catalog, order[:1], regexp.MustCompile(`.`))
	if err != nil {
		t.Fatalf("Search with narrowed order: %v", err)
	}
	for _, match := range matches {
		if match.DatasetID != testID(1) {
			t.Fatalf("result from dataset outside the order: %#v", match)
		}
	}
}

func TestSearchResultOrderIsDeterministic(t *testing.T) {
	order := workedOrder()
	built, err := Build(t.TempDir(), 1, workedDatasets(), BuildOptions{SizeCap: 1200})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := Read(built.Datasets[0].Directory, order)
	if err != nil {
		t.Fatal(err)
	}
	first, err := Search(catalog, order, regexp.MustCompile(`.`))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Search(catalog, order, regexp.MustCompile(`.`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("search is not deterministic")
	}
	paths := make([]string, len(first))
	for i := range first {
		paths[i] = first[i].FullPath
	}
	if !sort.StringsAreSorted(paths) {
		t.Fatalf("paths not sorted: %v", paths)
	}
}

// A path can be split in one version and ordinary in the next. The later add
// position wins in both directions, whatever the dataset IDs are.
func TestSearchLaterWinsBetweenSplitAndOrdinary(t *testing.T) {
	low, high := strings.Repeat("1", 40), strings.Repeat("f", 40)
	hash := strings.Repeat("a", 64)
	split := Dataset{Name: "demo-000001", Collection: "demo",
		Manifest: []dataset.Entry{{Hash: hash, Path: "x.part0001of0001"}},
		Wholes:   []dataset.Entry{{Hash: hash, Path: "x"}}}
	ordinary := Dataset{Name: "demo-000002", Collection: "demo", Manifest: []dataset.Entry{{Hash: hash, Path: "x"}}}
	for _, ids := range [][2]string{{low, high}, {high, low}} {
		for _, splitPosition := range []int{1, 3} {
			split.DatasetID, ordinary.DatasetID = ids[0], ids[1]
			order := []index.Dataset{
				{DatasetID: split.DatasetID, Name: split.Name, Collection: "demo", AddPosition: splitPosition},
				{DatasetID: ordinary.DatasetID, Name: ordinary.Name, Collection: "demo", AddPosition: 2},
			}
			got, err := Search([]Catalog{{Segment: 1, Datasets: []Dataset{split, ordinary}}}, order, regexp.MustCompile("x$"))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Split != (splitPosition == 3) {
				t.Errorf("split at %d, ordinary at 2, IDs %.1s/%.1s: got %+v", splitPosition, ids[0], ids[1], got)
			}
		}
	}
}
