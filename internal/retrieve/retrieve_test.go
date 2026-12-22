package retrieve

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/swarm"
)

type testDataset struct {
	manifest []dataset.Entry
	wholes   []dataset.Entry
	contents map[string][]byte
}

func entryFor(path string, data []byte) dataset.Entry {
	sum := sha256.Sum256(data)
	return dataset.Entry{Hash: hex.EncodeToString(sum[:]), Path: path}
}

func seedTestDataset(t *testing.T, seeder *swarm.FakeClient, dataDir, name string, spec testDataset) swarm.Torrent {
	t.Helper()
	dir := filepath.Join(dataDir, "dataset-"+name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stored := make(map[string]bool)
	for _, entry := range spec.manifest {
		data, ok := spec.contents[entry.Path]
		if !ok {
			t.Fatalf("no test content for %q", entry.Path)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != entry.Hash {
			t.Fatalf("test content for %q does not match its manifest hash", entry.Path)
		}
		if stored[entry.Hash] {
			continue
		}
		stored[entry.Hash] = true
		path := filepath.Join(dir, entry.Hash[:2], entry.Hash)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	manifest, err := os.Create(filepath.Join(dir, "manifest"))
	if err != nil {
		t.Fatal(err)
	}
	if err := dataset.WriteManifest(manifest, spec.manifest); err != nil {
		t.Fatal(err)
	}
	if err := manifest.Close(); err != nil {
		t.Fatal(err)
	}
	if len(spec.wholes) != 0 {
		wholes, err := os.Create(filepath.Join(dir, "wholes"))
		if err != nil {
			t.Fatal(err)
		}
		if err := dataset.WriteWholes(wholes, spec.wholes); err != nil {
			t.Fatal(err)
		}
		if err := wholes.Close(); err != nil {
			t.Fatal(err)
		}
	}
	torrent, err := seeder.SeedNamed(context.Background(), dir, name, swarm.DefaultPieceLength)
	if err != nil {
		t.Fatalf("SeedNamed: %v", err)
	}
	return torrent
}

type testClient struct {
	*swarm.FakeClient
	mu       sync.Mutex
	calls    [][]string
	metadata int
}

func (c *testClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	c.mu.Lock()
	c.calls = append(c.calls, append([]string(nil), files...))
	c.mu.Unlock()
	return c.FakeClient.Fetch(ctx, infoHash, dir, files, progress)
}

func (c *testClient) FetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	c.mu.Lock()
	c.metadata++
	c.mu.Unlock()
	return c.FakeClient.FetchMetadata(ctx, infoHash)
}

func (c *testClient) dataCalls(t *testing.T) [][]string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.calls) < 2 {
		t.Fatalf("got %d Fetch calls, want manifest then data", len(c.calls))
	}
	return append([][]string(nil), c.calls[1:]...)
}

func newTestRetrieve(t *testing.T, spec testDataset) (*swarm.FakeClient, *testClient, dataset.DatasetID, string, string) {
	t.Helper()
	fake := swarm.NewFakeSwarm()
	seederDir := t.TempDir()
	seeder := fake.NewClient(swarm.FakeClientConfig{DataDir: seederDir, Port: 4201, IP: "10.0.0.1"})
	torrent := seedTestDataset(t, seeder, seederDir, "collection-000001", spec)
	dest := t.TempDir()
	work := filepath.Join(dest, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	client := &testClient{FakeClient: fake.NewClient(swarm.FakeClientConfig{DataDir: dest, Port: 4202, IP: "10.0.0.2"})}
	return seeder, client, dataset.DatasetID(torrent.InfoHash), dest, work
}

func runTestRetrieve(ctx context.Context, client Client, id dataset.DatasetID, dest, work, pattern string, list, overwrite bool) (Result, error) {
	return Retrieve(ctx, client, id, dest, Options{
		Pattern:   regexp.MustCompile(pattern),
		List:      list,
		Overwrite: overwrite,
		WorkDir:   work,
		Stderr:    io.Discard,
	})
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRetrieveOneMatch(t *testing.T) {
	content := []byte("hello world\n")
	spec := testDataset{
		manifest: []dataset.Entry{entryFor("docs/a.txt", content)},
		contents: map[string][]byte{"docs/a.txt": content},
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	result, err := runTestRetrieve(context.Background(), client, id, dest, work, `a\.txt$`, false, false)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if got := readFile(t, filepath.Join(dest, "docs", "a.txt")); got != string(content) {
		t.Fatalf("output = %q, want %q", got, content)
	}
	if len(result.Written) != 1 || result.Written[0] != "docs/a.txt" {
		t.Fatalf("Written = %v", result.Written)
	}
}

func TestRetrieveSeveralMatches(t *testing.T) {
	files := map[string][]byte{
		"a.txt": []byte("a"),
		"b.txt": []byte("b"),
		"c.bin": []byte("c"),
	}
	spec := testDataset{contents: files}
	for path := range files {
		spec.manifest = append(spec.manifest, entryFor(path, files[path]))
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	result, err := runTestRetrieve(context.Background(), client, id, dest, work, `\.txt$`, false, false)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(result.Written) != 2 {
		t.Fatalf("Written = %v, want two files", result.Written)
	}
	for _, path := range []string{"a.txt", "b.txt"} {
		if readFile(t, filepath.Join(dest, path)) != string(files[path]) {
			t.Fatalf("%s content differs", path)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "c.bin")); !os.IsNotExist(err) {
		t.Fatalf("c.bin was written: %v", err)
	}
}

func TestRetrieveNoMatch(t *testing.T) {
	content := []byte("a")
	spec := testDataset{
		manifest: []dataset.Entry{entryFor("a.txt", content)},
		contents: map[string][]byte{"a.txt": content},
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	if _, err := runTestRetrieve(context.Background(), client, id, dest, work, `zzz`, false, false); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("error = %v, want ErrNoMatch", err)
	}
}

func TestRetrieveList(t *testing.T) {
	files := map[string][]byte{"a.txt": []byte("aaaa"), "b.txt": []byte("bb")}
	spec := testDataset{contents: files}
	for path := range files {
		spec.manifest = append(spec.manifest, entryFor(path, files[path]))
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	result, err := runTestRetrieve(context.Background(), client, id, dest, work, `\.txt$`, true, false)
	if err != nil {
		t.Fatalf("Retrieve --list: %v", err)
	}
	if len(result.Written) != 0 {
		t.Fatalf("Written = %v, want none", result.Written)
	}
	if len(result.Matches) != 2 {
		t.Fatalf("Matches = %v, want two", result.Matches)
	}
	sizes := make(map[string]int64)
	for _, match := range result.Matches {
		sizes[match.Path] = match.Size
	}
	if sizes["a.txt"] != 4 || sizes["b.txt"] != 2 {
		t.Fatalf("sizes = %v", sizes)
	}
	for _, path := range []string{"a.txt", "b.txt"} {
		if _, err := os.Stat(filepath.Join(dest, path)); !os.IsNotExist(err) {
			t.Fatalf("--list wrote %s", path)
		}
	}
}

func TestRetrieveDuplicateContentFetchedOnceAndWrittenTwice(t *testing.T) {
	shared := []byte("same content")
	files := map[string][]byte{
		"one.txt":   shared,
		"two.txt":   shared,
		"other.bin": []byte("other"),
	}
	spec := testDataset{contents: files}
	for path := range files {
		spec.manifest = append(spec.manifest, entryFor(path, files[path]))
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	result, err := runTestRetrieve(context.Background(), client, id, dest, work, `\.txt$`, false, false)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(result.Written) != 2 {
		t.Fatalf("Written = %v", result.Written)
	}
	calls := client.dataCalls(t)
	if len(calls) != 1 {
		t.Fatalf("data Fetch calls = %d, want 1", len(calls))
	}
	stored := storedPath(entryFor("one.txt", shared).Hash)
	if len(calls[0]) != 1 || calls[0][0] != stored {
		t.Fatalf("requested files = %v, want only %s", calls[0], stored)
	}
	for _, path := range []string{"one.txt", "two.txt"} {
		if readFile(t, filepath.Join(dest, path)) != string(shared) {
			t.Fatalf("%s content differs", path)
		}
	}
}

func TestRetrieveRequestsOnlyNeededFiles(t *testing.T) {
	files := map[string][]byte{
		"a.txt": []byte("aaaa"),
		"b.txt": []byte("bbbb"),
		"c.bin": []byte("cccc"),
	}
	spec := testDataset{contents: files}
	for path := range files {
		spec.manifest = append(spec.manifest, entryFor(path, files[path]))
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	if _, err := runTestRetrieve(context.Background(), client, id, dest, work, `\.txt$`, false, false); err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	calls := client.dataCalls(t)
	if len(calls) != 1 {
		t.Fatalf("data Fetch calls = %d, want 1", len(calls))
	}
	want := []string{storedPath(entryFor("a.txt", files["a.txt"]).Hash), storedPath(entryFor("b.txt", files["b.txt"]).Hash)}
	sort.Strings(want)
	got := append([]string(nil), calls[0]...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("requested files = %v, want %v", got, want)
	}
	for _, unwanted := range []string{storedPath(entryFor("c.bin", files["c.bin"]).Hash), "manifest", "wholes"} {
		for _, name := range got {
			if name == unwanted {
				t.Fatalf("requested %s, which was not needed", unwanted)
			}
		}
	}
}

type corruptClient struct {
	*swarm.FakeClient
	stored string
}

func (c *corruptClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	if err := c.FakeClient.Fetch(ctx, infoHash, dir, files, progress); err != nil {
		return err
	}
	for _, name := range files {
		if name != c.stored {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(name))
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(data) == 0 {
			return errors.New("cannot corrupt an empty file")
		}
		data[0] ^= 0xff
		return os.WriteFile(path, data, 0o644)
	}
	return nil
}

func TestRetrieveCorruptDownloadFailsVerificationAndLeavesNoOutput(t *testing.T) {
	content := []byte("correct content")
	entry := entryFor("a.txt", content)
	spec := testDataset{
		manifest: []dataset.Entry{entry},
		contents: map[string][]byte{"a.txt": content},
	}
	fake := swarm.NewFakeSwarm()
	seederDir := t.TempDir()
	seeder := fake.NewClient(swarm.FakeClientConfig{DataDir: seederDir, Port: 4201})
	torrent := seedTestDataset(t, seeder, seederDir, "collection-000001", spec)
	dest := t.TempDir()
	work := filepath.Join(dest, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	client := &corruptClient{
		FakeClient: fake.NewClient(swarm.FakeClientConfig{DataDir: dest, Port: 4202}),
		stored:     storedPath(entry.Hash),
	}
	_, err := runTestRetrieve(context.Background(), client, dataset.DatasetID(torrent.InfoHash), dest, work, `a\.txt$`, false, false)
	if !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("error = %v, want ErrHashMismatch", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("corrupt output was left behind: %v", err)
	}
}

func TestRetrieveRefusesUnsafeManifestPath(t *testing.T) {
	content := []byte("hostile")
	entry := entryFor("../evil", content)
	spec := testDataset{
		manifest: []dataset.Entry{entry},
		contents: map[string][]byte{"../evil": content},
	}
	parent := t.TempDir()
	dest := filepath.Join(parent, "dest")
	work := filepath.Join(dest, "work")
	fake := swarm.NewFakeSwarm()
	seederDir := t.TempDir()
	seeder := fake.NewClient(swarm.FakeClientConfig{DataDir: seederDir, Port: 4201})
	torrent := seedTestDataset(t, seeder, seederDir, "collection-000001", spec)
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	client := fake.NewClient(swarm.FakeClientConfig{DataDir: dest, Port: 4202})
	_, err := runTestRetrieve(context.Background(), client, dataset.DatasetID(torrent.InfoHash), dest, work, `evil`, false, false)
	if !errors.Is(err, dataset.ErrUnsafePath) {
		t.Fatalf("error = %v, want dataset.ErrUnsafePath", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "evil")); !os.IsNotExist(err) {
		t.Fatalf("hostile manifest wrote outside the destination: %v", err)
	}
}

func TestRetrieveRefusesSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symbolic link needs extra privileges on Windows")
	}
	content := []byte("escape")
	spec := testDataset{
		manifest: []dataset.Entry{entryFor("sub/evil.txt", content)},
		contents: map[string][]byte{"sub/evil.txt": content},
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dest, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := runTestRetrieve(context.Background(), client, id, dest, work, `evil\.txt$`, false, false); err == nil {
		t.Fatal("retrieve followed a symbolic link out of the destination")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); !os.IsNotExist(err) {
		t.Fatalf("retrieve wrote through a symbolic link outside the destination: %v", err)
	}
}

func TestRetrieveDoesNotOverwriteWithoutFlag(t *testing.T) {
	content := []byte("new")
	spec := testDataset{
		manifest: []dataset.Entry{entryFor("a.txt", content)},
		contents: map[string][]byte{"a.txt": content},
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	if err := os.WriteFile(filepath.Join(dest, "a.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runTestRetrieve(context.Background(), client, id, dest, work, `a\.txt$`, false, false); !errors.Is(err, ErrOutputExists) {
		t.Fatalf("error = %v, want ErrOutputExists", err)
	}
	if got := readFile(t, filepath.Join(dest, "a.txt")); got != "keep" {
		t.Fatalf("existing file changed to %q", got)
	}
	if _, err := runTestRetrieve(context.Background(), client, id, dest, work, `a\.txt$`, false, true); err != nil {
		t.Fatalf("Retrieve --overwrite: %v", err)
	}
	if got := readFile(t, filepath.Join(dest, "a.txt")); got != string(content) {
		t.Fatalf("overwritten file = %q, want %q", got, content)
	}
}

func TestRetrieveJoinsAllPartsInOneDataset(t *testing.T) {
	parts := [][]byte{[]byte("first part "), []byte("second part "), []byte("third")}
	full := bytes.Join(parts, nil)
	original := "dir/big.bin"
	spec := testDataset{contents: make(map[string][]byte)}
	for i, data := range parts {
		path, err := dataset.PartPath(original, i+1, len(parts))
		if err != nil {
			t.Fatal(err)
		}
		spec.contents[path] = data
		spec.manifest = append(spec.manifest, entryFor(path, data))
	}
	spec.wholes = []dataset.Entry{entryFor(original, full)}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	result, err := runTestRetrieve(context.Background(), client, id, dest, work, `big\.bin$`, false, false)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(result.NeedsFeed) != 0 {
		t.Fatalf("NeedsFeed = %v, want none", result.NeedsFeed)
	}
	if len(result.Written) != 1 || result.Written[0] != original {
		t.Fatalf("Written = %v", result.Written)
	}
	if got := readFile(t, filepath.Join(dest, "dir", "big.bin")); got != string(full) {
		t.Fatalf("joined content = %q, want %q", got, full)
	}
	calls := client.dataCalls(t)
	if len(calls) != 1 || len(calls[0]) != len(parts) {
		t.Fatalf("data requests = %v, want %d parts", calls, len(parts))
	}
}

func TestRetrievePartPathSelectsPart(t *testing.T) {
	parts := [][]byte{[]byte("first "), []byte("second "), []byte("third")}
	full := bytes.Join(parts, nil)
	original := "big.bin"
	spec := testDataset{contents: make(map[string][]byte)}
	for i, data := range parts {
		path, err := dataset.PartPath(original, i+1, len(parts))
		if err != nil {
			t.Fatal(err)
		}
		spec.contents[path] = data
		spec.manifest = append(spec.manifest, entryFor(path, data))
	}
	spec.wholes = []dataset.Entry{entryFor(original, full)}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	partPath, err := dataset.PartPath(original, 2, len(parts))
	if err != nil {
		t.Fatal(err)
	}
	result, err := runTestRetrieve(context.Background(), client, id, dest, work, regexp.QuoteMeta(partPath)+"$", false, false)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(result.Written) != 1 || result.Written[0] != original {
		t.Fatalf("Written = %v, want the joined original", result.Written)
	}
	if got := readFile(t, filepath.Join(dest, original)); got != string(full) {
		t.Fatalf("joined content = %q", got)
	}
}

func TestRetrievePartPathWritesOnlyThatPartWhenIncomplete(t *testing.T) {
	part1 := []byte("first part")
	part2 := []byte("second part")
	original := "big.bin"
	path1, err := dataset.PartPath(original, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	path2, err := dataset.PartPath(original, 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	spec := testDataset{
		manifest: []dataset.Entry{entryFor(path1, part1), entryFor(path2, part2)},
		wholes:   []dataset.Entry{entryFor(original, []byte("whole"))},
		contents: map[string][]byte{path1: part1, path2: part2},
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	result, err := runTestRetrieve(context.Background(), client, id, dest, work, regexp.QuoteMeta(path1)+"$", false, false)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(result.Written) != 1 || result.Written[0] != path1 {
		t.Fatalf("Written = %v, want only %s", result.Written, path1)
	}
	if len(result.NeedsFeed) != 1 || result.NeedsFeed[0] != original {
		t.Fatalf("NeedsFeed = %v", result.NeedsFeed)
	}
	if _, err := os.Stat(filepath.Join(dest, path2)); !os.IsNotExist(err) {
		t.Fatalf("unmatched part %s was written", path2)
	}
}

func TestRetrieveReportsPartInAnotherDataset(t *testing.T) {
	part := []byte("only the first part")
	original := "big.bin"
	partPath, err := dataset.PartPath(original, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	spec := testDataset{
		manifest: []dataset.Entry{entryFor(partPath, part)},
		wholes:   []dataset.Entry{entryFor(original, []byte("the whole file"))},
		contents: map[string][]byte{partPath: part},
	}
	_, client, id, dest, work := newTestRetrieve(t, spec)
	var stderr bytes.Buffer
	result, err := Retrieve(context.Background(), client, id, dest, Options{
		Pattern: regexp.MustCompile(`big\.bin$`),
		WorkDir: work,
		Stderr:  &stderr,
	})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(result.NeedsFeed) != 1 || result.NeedsFeed[0] != original {
		t.Fatalf("NeedsFeed = %v", result.NeedsFeed)
	}
	if len(result.Written) != 1 || result.Written[0] != partPath {
		t.Fatalf("Written = %v", result.Written)
	}
	if got := readFile(t, filepath.Join(dest, partPath)); got != string(part) {
		t.Fatalf("part content = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dest, original)); !os.IsNotExist(err) {
		t.Fatalf("joined file exists although a part is missing: %v", err)
	}
	if !strings.Contains(stderr.String(), "feed form") {
		t.Fatalf("stderr = %q, want the feed-form notice", stderr.String())
	}
}

type wrongMetadataClient struct {
	*swarm.FakeClient
	wrong swarm.Torrent
	mu    sync.Mutex
	fetch int
}

func (c *wrongMetadataClient) FetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	return c.wrong, nil
}

func (c *wrongMetadataClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	c.mu.Lock()
	c.fetch++
	c.mu.Unlock()
	return c.FakeClient.Fetch(ctx, infoHash, dir, files, progress)
}

func TestRetrieveRefusesWrongMetadata(t *testing.T) {
	content := []byte("a")
	specA := testDataset{
		manifest: []dataset.Entry{entryFor("a.txt", content)},
		contents: map[string][]byte{"a.txt": content},
	}
	specB := testDataset{
		manifest: []dataset.Entry{entryFor("b.txt", []byte("b"))},
		contents: map[string][]byte{"b.txt": []byte("b")},
	}
	fake := swarm.NewFakeSwarm()
	seederDir := t.TempDir()
	seeder := fake.NewClient(swarm.FakeClientConfig{DataDir: seederDir, Port: 4201})
	torrentA := seedTestDataset(t, seeder, seederDir, "collection-000001", specA)
	torrentB := seedTestDataset(t, seeder, seederDir, "collection-000002", specB)
	dest := t.TempDir()
	work := filepath.Join(dest, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	client := &wrongMetadataClient{
		FakeClient: fake.NewClient(swarm.FakeClientConfig{DataDir: dest, Port: 4202}),
		wrong:      torrentB,
	}
	_, err := runTestRetrieve(context.Background(), client, dataset.DatasetID(torrentA.InfoHash), dest, work, `a\.txt$`, false, false)
	if !errors.Is(err, dataset.ErrDatasetIDMismatch) {
		t.Fatalf("error = %v, want dataset.ErrDatasetIDMismatch", err)
	}
	client.mu.Lock()
	fetchCalls := client.fetch
	client.mu.Unlock()
	if fetchCalls != 0 {
		t.Fatalf("Fetch was called %d times after wrong metadata", fetchCalls)
	}
	if _, err := os.Stat(filepath.Join(dest, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("wrong metadata produced output: %v", err)
	}
}
