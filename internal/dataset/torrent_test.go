package dataset

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	fixedDatasetName = "demo-000001"
	// fixedDatasetID is the info hash of the fixed dataset produced by
	// TestFixedDatasetID. It is hard-coded so a change in file ordering,
	// metadata fields, piece generation or hashing cannot silently change
	// every dataset ID.
	fixedDatasetID = "35b3d320345e54ef46d65a3e535c788498609f2f"
)

func TestFixedDatasetID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)

	work := t.TempDir()
	created, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work)
	if err != nil {
		t.Fatalf("CreateDatasetTorrent: %v", err)
	}
	if got := FormatDatasetID(created.InfoHash); got != fixedDatasetID {
		t.Fatalf("dataset ID = %s, want hard-coded %s", got, fixedDatasetID)
	}
	// The same bytes, name and order must give the same ID even with a
	// different work directory and a new client.
	again, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, t.TempDir())
	if err != nil {
		t.Fatalf("second CreateDatasetTorrent: %v", err)
	}
	if again.InfoHash != created.InfoHash || !bytes.Equal(again.Metadata, created.Metadata) {
		t.Fatal("identical input produced different torrent bytes")
	}
}

func TestDatasetTorrentWorkDirFromArchiveLayout(t *testing.T) {
	work := t.TempDir()
	dir := filepath.Join(work, "datasets", fixedDatasetName)
	writeFixedDataset(t, dir)

	created, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName)
	if err != nil {
		t.Fatalf("CreateDatasetTorrent without explicit work directory: %v", err)
	}
	wantPath := filepath.Join(work, "torrents", FormatDatasetID(created.InfoHash)+".torrent")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("torrent not saved at %s: %v", wantPath, err)
	}
	again, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName)
	if err != nil {
		t.Fatalf("second CreateDatasetTorrent: %v", err)
	}
	if again.InfoHash != created.InfoHash {
		t.Fatal("writing the torrent beside the dataset changed the dataset ID")
	}
}

func TestDatasetTorrentTempDirStagesAndLeavesNoTempFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)
	work := t.TempDir()
	tempDir := filepath.Join(work, ".publish-tmp")
	if err := os.Mkdir(tempDir, 0o700); err != nil {
		t.Fatal(err)
	}
	canonicalTemp, err := filepath.EvalSymlinks(tempDir)
	if err != nil {
		t.Fatal(err)
	}

	var stagedDirs []string
	originalCreateTemp := createTemp
	createTemp = func(dir, pattern string) (*os.File, error) {
		stagedDirs = append(stagedDirs, dir)
		return originalCreateTemp(dir, pattern)
	}
	t.Cleanup(func() { createTemp = originalCreateTemp })

	created, err := CreateDatasetTorrentWithTempDir(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work, tempDir)
	if err != nil {
		t.Fatalf("CreateDatasetTorrentWithTempDir: %v", err)
	}
	staged := false
	for _, dir := range stagedDirs {
		if dir == canonicalTemp {
			staged = true
		}
	}
	if !staged {
		t.Fatalf("temporary torrent staged in %q, want %s", stagedDirs, canonicalTemp)
	}
	saved := DatasetTorrentPath(work, created.InfoHash)
	contents, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("read saved torrent: %v", err)
	}
	if !bytes.Equal(contents, created.Metadata) {
		t.Fatal("saved .torrent differs from returned metadata")
	}
	assertNoTorrentTemp(t, tempDir)
	assertNoTorrentTemp(t, filepath.Join(work, "torrents"))
	entries, err := os.ReadDir(filepath.Join(work, "torrents"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != FormatDatasetID(created.InfoHash)+".torrent" {
		t.Fatalf("torrents directory = %v, want only the dataset .torrent", entries)
	}
}

func TestDatasetTorrentTempDirMustBeUsable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)
	work := t.TempDir()
	notADirectory := filepath.Join(work, "not-a-directory")
	if err := os.WriteFile(notADirectory, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := CreateDatasetTorrentWithTempDir(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work, notADirectory)
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("error = %v, want temporary directory refusal", err)
	}
	assertNoTorrentTemp(t, filepath.Join(work, "torrents"))
}

func TestDatasetTorrentTempDirIsValidatedWhenTorrentAlreadyExists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)
	work := t.TempDir()
	validTemp := filepath.Join(work, ".publish-tmp")
	if err := os.Mkdir(validTemp, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateDatasetTorrentWithTempDir(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work, validTemp); err != nil {
		t.Fatalf("CreateDatasetTorrentWithTempDir: %v", err)
	}

	notADirectory := filepath.Join(work, "not-a-directory")
	if err := os.WriteFile(notADirectory, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := CreateDatasetTorrentWithTempDir(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work, notADirectory)
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("error = %v, want temporary directory refusal", err)
	}

	outside := t.TempDir()
	_, err = CreateDatasetTorrentWithTempDir(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work, outside)
	if err == nil || !strings.Contains(err.Error(), "outside work directory") {
		t.Fatalf("error = %v, want outside-work-directory refusal", err)
	}
}

func TestDatasetTorrentTempDirMustBeInsideWorkDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)
	work := t.TempDir()
	outside := t.TempDir()

	_, err := CreateDatasetTorrentWithTempDir(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work, outside)
	if err == nil || !strings.Contains(err.Error(), "outside work directory") {
		t.Fatalf("error = %v, want outside-work-directory refusal", err)
	}
	assertNoTorrentTemp(t, filepath.Join(work, "torrents"))
}

func TestDatasetTorrentTempDirSymlinkOutsideWorkDirIsRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)
	work := t.TempDir()
	outside := t.TempDir()
	escape := filepath.Join(work, "escape")
	if err := os.Symlink(outside, escape); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}

	_, err := CreateDatasetTorrentWithTempDir(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work, escape)
	if err == nil || !strings.Contains(err.Error(), "outside work directory") {
		t.Fatalf("error = %v, want outside-work-directory refusal", err)
	}
	assertNoTorrentTemp(t, outside)
	assertNoTorrentTemp(t, filepath.Join(work, "torrents"))
}

func TestDatasetTorrentWorkDirMayBeSymlinkOutsideDataset(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "dataset")
	writeFixedDataset(t, dir)
	outside := t.TempDir()
	work := filepath.Join(base, "work-link")
	if err := os.Symlink(outside, work); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}

	created, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work)
	if err != nil {
		t.Fatalf("CreateDatasetTorrent with a symlinked work directory: %v", err)
	}
	saved := DatasetTorrentPath(outside, created.InfoHash)
	if _, err := os.Stat(saved); err != nil {
		t.Fatalf("torrent not saved through the work-directory link: %v", err)
	}
}

func TestDatasetTorrentTempDirMustBeOutsideDataset(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)
	work := t.TempDir()

	_, err := CreateDatasetTorrentWithTempDir(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work, dir)
	if err == nil || !strings.Contains(err.Error(), "inside dataset directory") {
		t.Fatalf("error = %v, want inside-dataset refusal", err)
	}
}

func assertNoTorrentTemp(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".torrent-") {
			t.Fatalf("temporary torrent file %s left in %s", entry.Name(), dir)
		}
	}
}

func TestRelativeInside(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	sibling := t.TempDir()

	if rel, ok := relativeInside(root, root); !ok || rel != "." {
		t.Fatalf("relativeInside(root, root) = %q, %v, want . and true", rel, ok)
	}
	if rel, ok := relativeInside(root, child); !ok || rel != "child" {
		t.Fatalf("relativeInside(root, child) = %q, %v, want child and true", rel, ok)
	}
	if rel, ok := relativeInside(root, sibling); ok {
		t.Fatalf("relativeInside(root, sibling) = %q, %v, want false", rel, ok)
	}
}

func TestRelativeInsideCaseInsensitive(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "CaseRoot")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	varied := filepath.Join(parent, "caseroot")
	if _, err := os.Stat(varied); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}

	rel, ok := relativeInside(root, filepath.Join(varied, "child"))
	if !ok || rel != "child" {
		t.Fatalf("relativeInside(case-varied child) = %q, %v, want child and true", rel, ok)
	}
}

func TestDatasetIDChangesWithBytesAndName(t *testing.T) {
	t.Run("one byte", func(t *testing.T) {
		first := filepath.Join(t.TempDir(), "dataset")
		writeFixedDataset(t, first)
		second := filepath.Join(t.TempDir(), "dataset")
		writeFixedDataset(t, second)
		path := filepath.Join(second, "manifest")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data[len(data)-1] ^= 1
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if firstID, secondID := mustCreateID(t, first, fixedDatasetName), mustCreateID(t, second, fixedDatasetName); firstID == secondID {
			t.Fatal("changing one byte did not change the dataset ID")
		}
	})

	t.Run("name", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "dataset")
		writeFixedDataset(t, dir)
		if firstID, secondID := mustCreateID(t, dir, fixedDatasetName), mustCreateID(t, dir, "demo-000002"); firstID == secondID {
			t.Fatal("changing the torrent name did not change the dataset ID")
		}
	})
}

func TestDatasetTorrentFileOrderIsByteOrder(t *testing.T) {
	// These names do not have the same order under a locale-aware collation
	// and under byte comparison. The torrent must use byte order.
	names := []string{"a.txt", "B.txt", "c.txt", "D.txt", "e.txt", "F.txt", "g.txt", "H.txt", "i.txt", "J.txt"}
	want := append([]string(nil), names...)
	sort.Strings(want)

	makeDir := func(order []string) string {
		dir := filepath.Join(t.TempDir(), "dataset")
		for _, name := range order {
			writeTestFile(t, dir, name, []byte("contents of "+name))
		}
		return dir
	}
	first := makeDir(names)
	reversed := append([]string(nil), names...)
	for left, right := 0, len(reversed)-1; left < right; left, right = left+1, right-1 {
		reversed[left], reversed[right] = reversed[right], reversed[left]
	}
	second := makeDir(reversed)

	firstCreated, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), first, fixedDatasetName, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secondCreated, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), second, fixedDatasetName, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	firstID, secondID := DatasetID(firstCreated.InfoHash), DatasetID(secondCreated.InfoHash)
	metadata, err := swarm.ReadMetadata(firstCreated.Metadata)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	secondMetadata, err := swarm.ReadMetadata(secondCreated.Metadata)
	if err != nil {
		t.Fatalf("ReadMetadata second: %v", err)
	}
	if firstID != secondID {
		t.Fatalf("filesystem creation order changed the dataset ID: %s != %s\nfirst files: %q\nsecond files: %q", firstID, secondID, metadata.Files, secondMetadata.Files)
	}

	if !reflect.DeepEqual(metadata.Files, want) {
		t.Fatalf("file order = %q, want byte order %q", metadata.Files, want)
	}
	if !sort.StringsAreSorted(metadata.Files) {
		t.Fatalf("file order is not sorted: %q", metadata.Files)
	}
}

func TestDatasetTorrentMetadataShape(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)
	work := t.TempDir()
	created, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work)
	if err != nil {
		t.Fatalf("CreateDatasetTorrent: %v", err)
	}
	metadata, err := swarm.ReadMetadata(created.Metadata)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	if metadata.Name != fixedDatasetName {
		t.Errorf("name = %q, want %q", metadata.Name, fixedDatasetName)
	}
	if metadata.PieceLength != 4<<20 {
		t.Errorf("piece length = %d, want %d", metadata.PieceLength, int64(4<<20))
	}
	if !metadata.V1 || metadata.V2 {
		t.Errorf("version flags v1/v2 = %v/%v, want true/false", metadata.V1, metadata.V2)
	}
	if metadata.HasPrivate || metadata.Private {
		t.Errorf("private flag is present or set: %+v", metadata)
	}
	if metadata.Announce != "" || len(metadata.AnnounceList) != 0 {
		t.Errorf("announce data present: %q %v", metadata.Announce, metadata.AnnounceList)
	}
	if len(metadata.WebSeeds) != 0 {
		t.Errorf("web seeds present: %v", metadata.WebSeeds)
	}
	if metadata.Nodes != 0 {
		t.Errorf("DHT nodes present: %d", metadata.Nodes)
	}
	if metadata.CreationDate != 0 || metadata.Comment != "" || metadata.CreatedBy != "" {
		t.Errorf("variable metadata present: creation date %d, comment %q, created by %q",
			metadata.CreationDate, metadata.Comment, metadata.CreatedBy)
	}

	path := DatasetTorrentPath(work, created.InfoHash)
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved torrent: %v", err)
	}
	if !bytes.Equal(saved, created.Metadata) {
		t.Fatal("saved .torrent differs from returned metadata")
	}
	if _, err := os.Stat(filepath.Join(dir, "torrents")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("torrent was written inside the dataset: %v", err)
	}

	if err := CheckTorrent(created.Metadata, created.InfoHash); err != nil {
		t.Errorf("CheckTorrent(raw info hash): %v", err)
	}
	if err := CheckTorrent(created.Metadata, DatasetID(created.InfoHash)); err != nil {
		t.Errorf("CheckTorrent(DatasetID): %v", err)
	}
	if err := CheckTorrent(created.Metadata, FormatDatasetID(created.InfoHash)); err != nil {
		t.Errorf("CheckTorrent(text): %v", err)
	}
	wrong := created.InfoHash
	wrong[0] ^= 0xff
	if err := CheckTorrent(created.Metadata, wrong); !errors.Is(err, ErrDatasetIDMismatch) {
		t.Errorf("CheckTorrent(wrong ID) error = %v, want ErrDatasetIDMismatch", err)
	}
	if err := CheckTorrent([]byte("not a torrent"), created.InfoHash); err == nil {
		t.Error("CheckTorrent accepted malformed metadata")
	}
	if MetadataMatchesDatasetID(created.Metadata, wrong) {
		t.Error("MetadataMatchesDatasetID accepted a wrong ID")
	}
}

func TestDatasetIDTextForm(t *testing.T) {
	id := DatasetID{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23,
		0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67}
	const text = "0123456789abcdef0123456789abcdef01234567"
	if got := id.String(); got != text {
		t.Fatalf("String() = %q, want %q", got, text)
	}
	if got := FormatDatasetID(id.InfoHash()); got != text {
		t.Fatalf("FormatDatasetID() = %q, want %q", got, text)
	}
	parsed, err := ParseDatasetID(text)
	if err != nil {
		t.Fatalf("ParseDatasetID: %v", err)
	}
	if parsed != id {
		t.Fatalf("ParseDatasetID = %x, want %x", parsed, id)
	}
	if !ValidDatasetID(text) {
		t.Fatal("ValidDatasetID rejected canonical text")
	}
	for _, bad := range []string{
		"",
		"0123456789abcdef0123456789abcdef0123456",
		"0123456789abcdef0123456789abcdef012345678",
		"0123456789ABCDEF0123456789ABCDEF01234567",
		"0123456789abcdef0123456789abcdef0123456g",
		" 123456789abcdef0123456789abcdef01234567",
	} {
		if _, err := ParseDatasetID(bad); !errors.Is(err, ErrInvalidDatasetID) {
			t.Errorf("ParseDatasetID(%q) error = %v, want ErrInvalidDatasetID", bad, err)
		}
	}
	if got := DatasetTorrentPath("/work", text); got != filepath.Join("/work", "torrents", text+".torrent") {
		t.Errorf("DatasetTorrentPath = %q", got)
	}
}

func TestFakeSwarmCreateSeedAndFetchByDatasetID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	network := swarm.NewFakeSwarm()
	workA := t.TempDir()
	workB := t.TempDir()
	datasetDir := filepath.Join(workA, "datasets", "sealed-directory-name")
	writeFixedDataset(t, datasetDir)

	a := network.NewClient(swarm.FakeClientConfig{DataDir: workA, Port: 4211, IP: "10.0.0.1"})
	b := network.NewClient(swarm.FakeClientConfig{DataDir: workB, Port: 4212, IP: "10.0.0.2"})
	defer a.Close()
	defer b.Close()

	created, err := CreateDatasetTorrent(ctx, a, datasetDir, fixedDatasetName, workA)
	if err != nil {
		t.Fatalf("CreateDatasetTorrent: %v", err)
	}
	seeded, err := a.SeedNamed(ctx, datasetDir, fixedDatasetName, swarm.DefaultPieceLength)
	if err != nil {
		t.Fatalf("SeedNamed: %v", err)
	}
	if seeded.InfoHash != created.InfoHash || !bytes.Equal(seeded.Metadata, created.Metadata) {
		t.Fatal("seeding with the dataset name produced a different torrent")
	}
	if _, err := os.Stat(DatasetTorrentPath(workA, created.InfoHash)); err != nil {
		t.Fatalf("torrent was not saved in the archive layout: %v", err)
	}

	destination := filepath.Join(workB, "incoming")
	if err := b.Fetch(ctx, created.InfoHash, destination, nil, nil); err != nil {
		t.Fatalf("Fetch by dataset ID: %v", err)
	}
	assertSameTrees(t, datasetDir, destination)
	if failed, err := b.Verify(ctx, created.InfoHash); err != nil || len(failed) != 0 {
		t.Fatalf("fetched Verify = %v, %v; want no failed pieces", failed, err)
	}
}

func TestStockToolReadsDatasetTorrent(t *testing.T) {
	tools := []struct {
		name string
		path string
	}{}
	for _, name := range []string{"transmission-show", "aria2c"} {
		if path, err := exec.LookPath(name); err == nil {
			tools = append(tools, struct {
				name string
				path string
			}{name: name, path: path})
		}
	}
	if len(tools) == 0 {
		t.Skip("neither transmission-show nor aria2c is installed; stock-tool interoperability evidence skipped")
	}

	dir := filepath.Join(t.TempDir(), "dataset")
	writeFixedDataset(t, dir)
	work := t.TempDir()
	created, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), dir, fixedDatasetName, work)
	if err != nil {
		t.Fatalf("CreateDatasetTorrent: %v", err)
	}
	want := FormatDatasetID(created.InfoHash)
	torrentPath := DatasetTorrentPath(work, created.InfoHash)

	for _, tool := range tools {
		t.Run(tool.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var cmd *exec.Cmd
			switch tool.name {
			case "transmission-show":
				cmd = exec.CommandContext(ctx, tool.path, torrentPath)
			case "aria2c":
				cmd = exec.CommandContext(ctx, tool.path, "--show-files=true", torrentPath)
			}
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", tool.name, err, output)
			}
			got, ok := stockToolInfoHash(string(output))
			if !ok {
				t.Fatalf("%s output has no info hash:\n%s", tool.name, output)
			}
			if got != want {
				t.Fatalf("%s reports info hash %s, want %s\n%s", tool.name, got, want, output)
			}
		})
	}
}

func TestStockToolInfoHash(t *testing.T) {
	want := strings.Repeat("ab", 20)
	for _, label := range []string{"Hash", "Hash v1", "Info Hash"} {
		output := "GENERAL\n\n  Name: dataset\n  " + label + ": " + want + "\n  Piece Count: 1\n"
		if got, ok := stockToolInfoHash(output); !ok || got != want {
			t.Errorf("label %q: got %q, %v; want %q", label, got, ok, want)
		}
	}
	if got, ok := stockToolInfoHash("  Hash v2: " + strings.Repeat("ab", 32) + "\n"); ok {
		t.Errorf("v2 hash accepted as a v1 info hash: %q", got)
	}
}

func stockToolInfoHash(output string) (string, bool) {
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		// transmission-show prints "Hash:" before 4.0 and "Hash v1:" from 4.0; aria2c prints "Info Hash:".
		if !strings.HasPrefix(lower, "hash:") && !strings.HasPrefix(lower, "hash v1:") && !strings.HasPrefix(lower, "info hash:") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		candidate := strings.ToLower(fields[len(fields)-1])
		if ValidDatasetID(candidate) {
			return candidate, true
		}
	}
	return "", false
}

func writeFixedDataset(t *testing.T, dir string) {
	t.Helper()
	manifest := "74a56970a25d5ef9d36c1f6f006796a87391eaad02964c355c488653ac3f4e7d  bytes.bin\n" +
		"ae9445f2ca306c4d998eb09951349e3044a1ef034648a1ab1d7f8b8ac6defdd2  dir/last.txt\n" +
		"2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824  hello.txt\n"
	writeTestFile(t, dir, "manifest", []byte(manifest))
	writeTestFile(t, dir, "74/74a56970a25d5ef9d36c1f6f006796a87391eaad02964c355c488653ac3f4e7d", []byte("fixed dataset bytes\x00\x01\x02"))
	writeTestFile(t, dir, "ae/ae9445f2ca306c4d998eb09951349e3044a1ef034648a1ab1d7f8b8ac6defdd2", []byte("last file"))
	writeTestFile(t, dir, "2c/2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", []byte("hello"))
}

func mustCreateID(t *testing.T, dir, name string) DatasetID {
	t.Helper()
	created, err := CreateDatasetTorrent(context.Background(), newFakeCreateClient(t), dir, name, t.TempDir())
	if err != nil {
		t.Fatalf("CreateDatasetTorrent: %v", err)
	}
	return DatasetID(created.InfoHash)
}

func newFakeCreateClient(t *testing.T) *swarm.FakeClient {
	t.Helper()
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: t.TempDir()})
	t.Cleanup(client.Close)
	return client
}
