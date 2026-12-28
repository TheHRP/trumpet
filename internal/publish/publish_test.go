package publish

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var testNow = time.Unix(1700000000, 0).UTC()

type testIdentity struct {
	root       keys.RootStatement
	rootBytes  []byte
	policy     []byte
	feed       keys.Key
	operator   keys.Key
	statement  keys.Statement
	rootPath   string
	policyPath string
	keyPath    string
	stmtPath   string
}

func testKey(t *testing.T, seedByte byte) keys.Key {
	t.Helper()
	key, err := keys.NewFromSeed(bytes.Repeat([]byte{seedByte}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func writeTestFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func makeIdentity(t *testing.T, dir string) testIdentity {
	t.Helper()
	trustees := []ed25519.PublicKey{
		testKey(t, 1).PublicKey(),
		testKey(t, 2).PublicKey(),
		testKey(t, 3).PublicKey(),
		testKey(t, 4).PublicKey(),
		testKey(t, 5).PublicKey(),
	}
	operator := testKey(t, 6)
	feed := testKey(t, 7)
	policy := []byte("Carry public-domain and openly licensed works only.\n")
	policyHash := sha256.Sum256(policy)
	root, err := keys.NewRootStatement(trustees, operator.PublicKey(), "open", policyHash[:])
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), feed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statement, err = statement.AddSignatureChecked(operator)
	if err != nil {
		t.Fatal(err)
	}

	rootPath := filepath.Join(dir, "root.txt")
	policyPath := filepath.Join(dir, "policy.txt")
	keyPath := filepath.Join(dir, "feed.key")
	stmtPath := filepath.Join(dir, "feed-statement.txt")
	writeTestFile(t, rootPath, root.Bytes(), 0o644)
	writeTestFile(t, policyPath, policy, 0o644)
	if err := feed.Save(keyPath); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, stmtPath, statement.Encode(), 0o644)
	return testIdentity{
		root:       root,
		rootBytes:  root.Bytes(),
		policy:     policy,
		feed:       feed,
		operator:   operator,
		statement:  statement,
		rootPath:   rootPath,
		policyPath: policyPath,
		keyPath:    keyPath,
		stmtPath:   stmtPath,
	}
}

func (id testIdentity) options(source, work string) Options {
	return Options{
		SourceDir:         source,
		Collection:        "demo",
		Weight:            1,
		WorkDir:           work,
		FeedKeyPath:       id.keyPath,
		RootPath:          id.rootPath,
		PolicyPath:        id.policyPath,
		KeyStatementPaths: []string{id.stmtPath},
		SizeCap:           1200,
		FileCap:           10000,
		Copy:              true,
		Now:               testNow,
	}
}

func makeWorkedSource(t *testing.T, dir string) {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, "a.txt"), bytes.Repeat([]byte("A"), 800), 0o644)
	writeTestFile(t, filepath.Join(dir, "b.txt"), append(bytes.Repeat([]byte("B"), 650), bytes.Repeat([]byte("C"), 650)...), 0o644)
	writeTestFile(t, filepath.Join(dir, "c.txt"), nil, 0o644)
	writeTestFile(t, filepath.Join(dir, "d.txt"), bytes.Repeat([]byte("D"), 1000), 0o644)
	writeTestFile(t, filepath.Join(dir, "e", "f.txt"), bytes.Repeat([]byte("E"), 30), 0o644)
}

func verifyWorkIndex(t *testing.T, work string, address keys.FeedAddress) index.DirectoryVerification {
	t.Helper()
	verified, err := index.VerifyDirectory(address, filepath.Join(work, IndexDirectory), testNow)
	if err != nil {
		t.Fatalf("VerifyDirectory: %v", err)
	}
	return verified
}

func TestWorkedExampleFirstPublish(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.NothingNew {
		t.Fatal("first run reported nothing new")
	}
	wantSizes := []int64{872, 809, 809, 1144, 104, 1155}
	if len(result.Datasets) != len(wantSizes) {
		t.Fatalf("datasets = %d, want %d: %#v", len(result.Datasets), len(wantSizes), result.Datasets)
	}
	for i, want := range wantSizes {
		if result.Datasets[i].Size != want {
			t.Errorf("dataset %d size = %d, want %d", i, result.Datasets[i].Size, want)
		}
	}
	if result.Datasets[0].Name != "demo-000001" || result.Datasets[4].Name != "demo-000005" {
		t.Fatalf("data names = %s .. %s", result.Datasets[0].Name, result.Datasets[4].Name)
	}
	if result.Datasets[5].Name != "catalog-000001" || result.Datasets[5].Collection != "catalog" {
		t.Fatalf("catalog = %#v", result.Datasets[5])
	}
	if result.IndexInfoText == "" {
		t.Fatal("no index info hash")
	}
	if result.NextRecordSeq != 1 {
		t.Fatalf("next record sequence = %d, want 1", result.NextRecordSeq)
	}

	verified := verifyWorkIndex(t, work, result.Address)
	if len(verified.Log.Segments) != 2 {
		t.Fatalf("segments = %d, want 2", len(verified.Log.Segments))
	}
	if len(verified.Log.Segments[0].Entries) != 5 || len(verified.Log.Segments[1].Entries) != 1 {
		t.Fatalf("segment entries = %d, %d", len(verified.Log.Segments[0].Entries), len(verified.Log.Segments[1].Entries))
	}
	if verified.Log.Segments[1].Entries[0].Collection != "catalog" {
		t.Fatalf("segment 2 collection = %q", verified.Log.Segments[1].Entries[0].Collection)
	}

	manifestPath := filepath.Join(work, "datasets", result.Datasets[0].ID, "manifest")
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	wantManifest := "0816ce95452b2213a15648a462086688f8929c9dd7c6ce9044f6b3ee411ed91d  a.txt\n"
	if string(manifest) != wantManifest {
		t.Fatalf("manifest = %q, want %q", manifest, wantManifest)
	}
	catalogManifest, err := os.ReadFile(filepath.Join(work, "datasets", result.Datasets[5].ID, "manifest"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(catalogManifest), "1/demo-000002/wholes") {
		t.Fatalf("catalog manifest lacks wholes copies:\n%s", catalogManifest)
	}
	if _, err := os.Stat(filepath.Join(work, "datasets", result.Datasets[5].ID, "wholes")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("catalog has its own wholes file")
	}
	indexMetadata, err := os.ReadFile(filepath.Join(work, "index.torrent"))
	if err != nil {
		t.Fatalf("index.torrent: %v", err)
	}
	info, err := swarm.ReadMetadata(indexMetadata)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{
		"root.txt",
		"policy.txt",
		"key-statements/1-" + id.statement.StatementID() + ".txt",
		"segments/000001",
		"segments/000002",
		"padding/2-1",
	}
	if strings.Join(info.Files, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("index torrent file order = %v, want %v", info.Files, wantOrder)
	}
	if info.PieceLength != index.IndexPieceSize {
		t.Fatalf("index piece length = %d", info.PieceLength)
	}
	if _, err := os.Stat(filepath.Join(work, "publish-state")); err != nil {
		t.Fatalf("publish-state: %v", err)
	}
}

func TestSecondRunNoChangesWritesNothing(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, filepath.Join(work, IndexDirectory))
	torrentBefore, err := os.ReadFile(filepath.Join(work, "index.torrent"))
	if err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(filepath.Join(work, "publish-state"))
	if err != nil {
		t.Fatal(err)
	}

	second, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if !second.NothingNew {
		t.Fatalf("second run did not report nothing new: first=%v newStmts=%d datasets=%d skipped=%d", second.FirstRun, second.NewStatements, len(second.Datasets), len(second.Skipped))
	}
	if second.IndexInfoText != first.IndexInfoText {
		t.Fatalf("index info hash changed: %s != %s", second.IndexInfoText, first.IndexInfoText)
	}
	after := treeSnapshot(t, filepath.Join(work, IndexDirectory))
	if !bytes.Equal(before, after) {
		t.Fatal("index directory changed on a no-op run")
	}
	torrentAfter, _ := os.ReadFile(filepath.Join(work, "index.torrent"))
	if !bytes.Equal(torrentBefore, torrentAfter) {
		t.Fatal("index.torrent changed on a no-op run")
	}
	stateAfter, _ := os.ReadFile(filepath.Join(work, "publish-state"))
	if !bytes.Equal(stateBefore, stateAfter) {
		t.Fatal("publish-state changed on a no-op run")
	}
	if _, err := os.Stat(filepath.Join(work, managedTempDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed temporary directory survived a no-op run: %v", err)
	}
}

func TestSecondRunWithChangedAndNewFiles(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	oldSegment := readTestPath(t, filepath.Join(work, IndexDirectory, "segments", "000001"))
	oldCatalogSegment := readTestPath(t, filepath.Join(work, IndexDirectory, "segments", "000002"))

	writeTestFile(t, filepath.Join(source, "a.txt"), []byte("new a"), 0o644)
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new file"), 0o644)

	second, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if second.NothingNew {
		t.Fatal("second run found nothing new")
	}
	if len(second.Datasets) != 2 {
		t.Fatalf("datasets = %d, want data + catalog: first=%v newStmts=%d skipped=%d names=%v", len(second.Datasets), second.FirstRun, second.NewStatements, len(second.Skipped), datasetNames(second.Datasets))
	}
	if second.Datasets[0].Name != "demo-000006" {
		t.Fatalf("new data name = %s, want demo-000006", second.Datasets[0].Name)
	}
	if second.Datasets[1].Name != "catalog-000002" {
		t.Fatalf("new catalog name = %s, want catalog-000002", second.Datasets[1].Name)
	}

	if got := readTestPath(t, filepath.Join(work, IndexDirectory, "segments", "000001")); !bytes.Equal(got, oldSegment) {
		t.Fatal("old data segment changed")
	}
	if got := readTestPath(t, filepath.Join(work, IndexDirectory, "segments", "000002")); !bytes.Equal(got, oldCatalogSegment) {
		t.Fatal("old catalog segment changed")
	}
	verified := verifyWorkIndex(t, work, second.Address)
	if len(verified.Log.Segments) != 4 {
		t.Fatalf("segments = %d, want 4", len(verified.Log.Segments))
	}
	var found bool
	for _, entry := range verified.Log.Segments[2].Entries {
		if entry.Name == "demo-000006" {
			found = true
			manifest, err := dataset.ReadManifest(bytes.NewReader(readTestPath(t, filepath.Join(work, "datasets", entry.DatasetID, "manifest"))))
			if err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, line := range manifest {
				paths = append(paths, line.Path)
			}
			if strings.Join(paths, ",") != "a.txt,new.txt" {
				t.Fatalf("new manifest paths = %v", paths)
			}
		}
	}
	if !found {
		t.Fatal("demo-000006 not in segment 3")
	}
	_ = first
}

func TestFileOverCapSplits(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	writeTestFile(t, filepath.Join(source, "big.bin"), bytes.Repeat([]byte("Z"), 3000), 0o644)
	id := makeIdentity(t, base)
	opts := id.options(source, work)
	opts.SizeCap = 1200

	result, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.SplitFiles) != 1 || result.SplitFiles[0] != "big.bin" {
		t.Fatalf("split files = %v", result.SplitFiles)
	}
	if len(result.Datasets) < 3 {
		t.Fatalf("datasets = %d, want parts plus catalog", len(result.Datasets))
	}
	for _, added := range result.Datasets[:len(result.Datasets)-1] {
		manifest, err := os.ReadFile(filepath.Join(work, "datasets", added.ID, "manifest"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(manifest), ".part000") {
			t.Fatalf("part dataset %s manifest = %s", added.Name, manifest)
		}
	}
}

func TestWrongFeedKeyRefused(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	wrong := testKey(t, 99)
	wrongPath := filepath.Join(base, "wrong.key")
	if err := wrong.Save(wrongPath); err != nil {
		t.Fatal(err)
	}
	opts := id.options(source, work)
	opts.FeedKeyPath = wrongPath

	if _, err := Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "current feed key") {
		t.Fatalf("error = %v, want current feed key refusal", err)
	}
	if _, err := os.Stat(filepath.Join(work, IndexDirectory)); err == nil {
		t.Fatal("index written despite wrong feed key")
	}
}

func TestTamperedIndexRefused(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	segment := filepath.Join(work, IndexDirectory, "segments", "000001")
	data, err := os.ReadFile(segment)
	if err != nil {
		t.Fatal(err)
	}
	data = data[:len(data)-1]
	writeTestFile(t, segment, data, 0o644)

	if _, err := Run(context.Background(), id.options(source, work)); err == nil || !strings.Contains(err.Error(), "does not verify") {
		t.Fatalf("error = %v, want verification refusal", err)
	}
}

func TestSourceDirectoryUnchanged(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	before := sourceSnapshot(t, source)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	after := sourceSnapshot(t, source)
	if !bytes.Equal(before, after) {
		t.Fatal("source directory changed")
	}
}

func TestInterruptionAfterEachStepKeepsOldIndex(t *testing.T) {
	for step := 1; step <= 5; step++ {
		t.Run(fmt.Sprintf("step-%d", step), func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "demo")
			work := filepath.Join(base, "work")
			makeWorkedSource(t, source)
			id := makeIdentity(t, base)
			if _, err := Run(context.Background(), id.options(source, work)); err != nil {
				t.Fatal(err)
			}
			oldIndex := treeSnapshot(t, filepath.Join(work, IndexDirectory))
			oldTorrent := readTestPath(t, filepath.Join(work, "index.torrent"))
			oldState := readTestPath(t, filepath.Join(work, "publish-state"))

			// New content ensures the second run reaches every step.
			writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)
			opts := id.options(source, work)
			opts.AfterStep = func(got int) error {
				if got == step {
					return errors.New("stop")
				}
				return nil
			}
			if _, err := Run(context.Background(), opts); err == nil {
				t.Fatal("run did not stop")
			}
			if got := treeSnapshot(t, filepath.Join(work, IndexDirectory)); !bytes.Equal(got, oldIndex) {
				t.Fatal("old index changed")
			}
			if got := readTestPath(t, filepath.Join(work, "index.torrent")); !bytes.Equal(got, oldTorrent) {
				t.Fatal("index.torrent changed")
			}
			if got := readTestPath(t, filepath.Join(work, "publish-state")); !bytes.Equal(got, oldState) {
				t.Fatal("publish-state changed")
			}
			if _, err := index.VerifyDirectory(idAddress(t, id), filepath.Join(work, IndexDirectory), testNow); err != nil {
				t.Fatalf("old index no longer verifies: %v", err)
			}
		})
	}
}

func TestCommitInterruptionRestoresOldIndex(t *testing.T) {
	for _, point := range []string{"datasets-renamed", "index-swapped", "torrent-replaced"} {
		t.Run(point, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "demo")
			work := filepath.Join(base, "work")
			makeWorkedSource(t, source)
			id := makeIdentity(t, base)
			if _, err := Run(context.Background(), id.options(source, work)); err != nil {
				t.Fatal(err)
			}
			oldIndex := treeSnapshot(t, filepath.Join(work, IndexDirectory))
			oldTorrent := readTestPath(t, filepath.Join(work, "index.torrent"))
			oldState := readTestPath(t, filepath.Join(work, "publish-state"))

			writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)
			opts := id.options(source, work)
			opts.CommitHook = func(got string) error {
				if got == point {
					return errors.New("stop commit")
				}
				return nil
			}
			if _, err := Run(context.Background(), opts); err == nil {
				t.Fatal("run did not stop")
			}
			if got := treeSnapshot(t, filepath.Join(work, IndexDirectory)); !bytes.Equal(got, oldIndex) {
				t.Fatal("old index not restored")
			}
			if got := readTestPath(t, filepath.Join(work, "index.torrent")); !bytes.Equal(got, oldTorrent) {
				t.Fatal("old index torrent not restored")
			}
			if got := readTestPath(t, filepath.Join(work, "publish-state")); !bytes.Equal(got, oldState) {
				t.Fatal("publish state changed")
			}
		})
	}
}

func TestOfflineClientIsUsedWithoutNetwork(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	opts := id.options(source, work)
	opts.Client = swarm.NewOfflineClient()
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatalf("offline client failed (a network call would return ErrOffline): %v", err)
	}
}

func idAddress(t *testing.T, id testIdentity) keys.FeedAddress {
	t.Helper()
	address, err := keys.NewFeedAddress(id.rootBytes, id.feed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return address
}

func readTestPath(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func treeSnapshot(t *testing.T, root string) []byte {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.IsDir() {
			fmt.Fprintf(&b, "dir %s\n", entry.Name())
			sub := treeSnapshot(t, path)
			fmt.Fprintf(&b, "%s", sub)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "file %s %x\n", entry.Name(), sha256.Sum256(data))
	}
	return []byte(b.String())
}

func sourceSnapshot(t *testing.T, root string) []byte {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		fmt.Fprintf(&b, "%s %d %o\n", filepath.ToSlash(rel), info.Size(), info.Mode().Perm())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return []byte(b.String())
}

func datasetNames(ds []DatasetResult) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.Name
	}
	return out
}

func TestNextRecordSequenceFollowsExistingRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(id.root.RootHash(), first.IndexInfoHash, 5, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, "dht-record.item"), record); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)

	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextRecordSeq != 6 {
		t.Fatalf("next record sequence = %d, want 6", result.NextRecordSeq)
	}
	state, ok, err := readPublishState(mustOpenWork(t, work))
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	if state.NextRecordSequence != 6 {
		t.Fatalf("stored next record sequence = %d, want 6", state.NextRecordSequence)
	}
}

func TestNextRecordSequenceIgnoresAnotherRootsRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	// The same feed key can sign records under another root's salt. That
	// record is another feed's BEP 44 item, so it must not advance this
	// feed's sequence.
	otherRoot := id.root.RootHash()
	otherRoot[0] ^= 0xff
	record, err := feed.SignRecord(otherRoot, first.IndexInfoHash, 5, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, "dht-record.item"), record); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)

	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextRecordSeq != 1 {
		t.Fatalf("next record sequence = %d, want 1", result.NextRecordSeq)
	}
	state, ok, err := readPublishState(mustOpenWork(t, work))
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	if state.NextRecordSequence != 1 {
		t.Fatalf("stored next record sequence = %d, want 1", state.NextRecordSequence)
	}
}

func TestNextRecordSequenceRejectsMaximumRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(id.root.RootHash(), first.IndexInfoHash, math.MaxInt64, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, "dht-record.item"), record); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)

	_, err = Run(context.Background(), id.options(source, work))
	if err == nil || !strings.Contains(err.Error(), "no valid next sequence") {
		t.Fatalf("error = %v, want maximum-sequence rejection", err)
	}
}

func mustOpenWork(t *testing.T, path string) *WorkDir {
	t.Helper()
	work, err := OpenWorkDir(path, false)
	if err != nil {
		t.Fatal(err)
	}
	return work
}

func TestCorruptPublishStateIsRebuilt(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(id.root.RootHash(), first.IndexInfoHash, 5, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, "dht-record.item"), record); err != nil {
		t.Fatal(err)
	}

	// A publish that adds data must not be stopped by a damaged cache.
	writeTestFile(t, filepath.Join(work, PublishStateFile), []byte("damaged\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)
	second, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("publish with corrupt state: %v", err)
	}
	if second.NothingNew {
		t.Fatal("second run reported nothing new")
	}
	if second.NextRecordSeq != 6 {
		t.Fatalf("next record sequence = %d, want 6", second.NextRecordSeq)
	}
	assertRepairedPublishState(t, work, second, 6)

	// A no-op run must reach the repair path and rewrite the same state.
	writeTestFile(t, filepath.Join(work, PublishStateFile), []byte("damaged again\n"), 0o644)
	third, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("no-op with corrupt state: %v", err)
	}
	if !third.NothingNew {
		t.Fatal("third run did not report nothing new")
	}
	if third.NextRecordSeq != 6 {
		t.Fatalf("repaired next record sequence = %d, want 6", third.NextRecordSeq)
	}
	assertRepairedPublishState(t, work, third, 6)
}

func TestPublishStateDirectoryIsFatal(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(work, PublishStateFile), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)

	if _, err := Run(context.Background(), id.options(source, work)); err == nil ||
		!strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("error = %v, want non-regular publish-state failure", err)
	}
}

func assertRepairedPublishState(t *testing.T, work string, result Result, sequence int64) {
	t.Helper()
	state, ok, err := readPublishState(mustOpenWork(t, work))
	if err != nil || !ok {
		t.Fatalf("read repaired publish state: ok=%v err=%v", ok, err)
	}
	if state.NextRecordSequence != sequence {
		t.Fatalf("stored next record sequence = %d, want %d", state.NextRecordSequence, sequence)
	}
	address, err := result.Address.Text()
	if err != nil {
		t.Fatalf("encode feed address: %v", err)
	}
	if state.Address != address {
		t.Fatalf("state address = %q, want %q", state.Address, address)
	}
	if state.FeedKey != result.FeedKey.PublicKeyText() {
		t.Fatalf("state feed key = %q, want %q", state.FeedKey, result.FeedKey.PublicKeyText())
	}
	if state.IndexInfoHash != result.IndexInfoText {
		t.Fatalf("state index info hash = %q, want %q", state.IndexInfoHash, result.IndexInfoText)
	}
}

func assertFeedAddressCopy(t *testing.T, work, want string) {
	t.Helper()
	address, ok, err := readFeedAddress(mustOpenWork(t, work))
	if err != nil || !ok {
		t.Fatalf("read feed address copy: ok=%v err=%v", ok, err)
	}
	if address != want {
		t.Fatalf("feed address copy = %q, want %q", address, want)
	}
}

func makeRotatedPublish(t *testing.T) (testIdentity, string, string, string, string) {
	t.Helper()
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	firstAddress, err := first.Address.Text()
	if err != nil {
		t.Fatal(err)
	}
	assertFeedAddressCopy(t, work, firstAddress)

	newFeed := testKey(t, 8)
	newFeedPath := filepath.Join(base, "new-feed.key")
	if err := newFeed.Save(newFeedPath); err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), newFeed.PublicKey(), first.HeadEntryHash)
	if err != nil {
		t.Fatal(err)
	}
	statement, err = statement.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	statementPath := filepath.Join(base, "new-feed-statement.txt")
	writeTestFile(t, statementPath, statement.Encode(), 0o644)

	opts := id.options(source, work)
	opts.FeedKeyPath = newFeedPath
	opts.KeyStatementPaths = []string{statementPath}
	second, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("key rotation: %v", err)
	}
	secondAddress, err := second.Address.Text()
	if err != nil {
		t.Fatal(err)
	}
	if secondAddress != firstAddress {
		t.Fatalf("address after rotation = %q, want original %q", secondAddress, firstAddress)
	}
	assertFeedAddressCopy(t, work, firstAddress)
	return id, source, work, newFeedPath, firstAddress
}

func TestPublishStateLossKeepsFeedAddressAfterKeyRotation(t *testing.T) {
	for _, mode := range []string{"missing", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			id, source, work, newFeedPath, wantAddress := makeRotatedPublish(t)
			switch mode {
			case "missing":
				if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
					t.Fatal(err)
				}
			case "malformed":
				writeTestFile(t, filepath.Join(work, PublishStateFile), []byte("damaged\n"), 0o644)
			}

			opts := id.options(source, work)
			opts.FeedKeyPath = newFeedPath
			opts.KeyStatementPaths = nil
			result, err := Run(context.Background(), opts)
			if err != nil {
				t.Fatalf("publish with %s state: %v", mode, err)
			}
			gotAddress, err := result.Address.Text()
			if err != nil {
				t.Fatal(err)
			}
			if gotAddress != wantAddress {
				t.Fatalf("address = %q, want original %q", gotAddress, wantAddress)
			}
			state, ok, err := readPublishState(mustOpenWork(t, work))
			if err != nil || !ok {
				t.Fatalf("read repaired state: ok=%v err=%v", ok, err)
			}
			if state.Address != wantAddress {
				t.Fatalf("state address = %q, want original %q", state.Address, wantAddress)
			}
			if state.FeedKey != testKey(t, 8).PublicKeyText() {
				t.Fatalf("state feed key = %q, want rotated key", state.FeedKey)
			}
			assertFeedAddressCopy(t, work, wantAddress)

			// A healthy state repairs the other durable copy too.
			if err := os.Remove(filepath.Join(work, FeedAddressFile)); err != nil {
				t.Fatal(err)
			}
			if _, err := Run(context.Background(), opts); err != nil {
				t.Fatalf("repair feed address copy: %v", err)
			}
			assertFeedAddressCopy(t, work, wantAddress)
		})
	}
}

func TestSameRootAddressHintConflictRefusesWrite(t *testing.T) {
	id, source, work, newFeedPath, _ := makeRotatedPublish(t)
	workDir := mustOpenWork(t, work)
	state, ok, err := readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read state: ok=%v err=%v", ok, err)
	}
	newFeed := testKey(t, 8)
	otherHint, err := keys.NewFeedAddress(id.rootBytes, newFeed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	state.Address, err = otherHint.Text()
	if err != nil {
		t.Fatal(err)
	}
	state.FeedKey = newFeed.PublicKeyText()
	if err := writePublishState(workDir, state); err != nil {
		t.Fatal(err)
	}
	indexBefore := treeSnapshot(t, filepath.Join(work, IndexDirectory))
	torrentBefore := readTestPath(t, filepath.Join(work, IndexTorrentFile))
	stateBefore := readTestPath(t, filepath.Join(work, PublishStateFile))
	copyBefore := readTestPath(t, filepath.Join(work, FeedAddressFile))

	opts := id.options(source, work)
	opts.FeedKeyPath = newFeedPath
	opts.KeyStatementPaths = nil
	if _, err := Run(context.Background(), opts); err == nil ||
		!strings.Contains(err.Error(), "different feed key hints") {
		t.Fatalf("error = %v, want feed key hint conflict", err)
	}
	if got := treeSnapshot(t, filepath.Join(work, IndexDirectory)); !bytes.Equal(got, indexBefore) {
		t.Fatal("index changed after address conflict")
	}
	if got := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(got, torrentBefore) {
		t.Fatal("index torrent changed after address conflict")
	}
	if got := readTestPath(t, filepath.Join(work, PublishStateFile)); !bytes.Equal(got, stateBefore) {
		t.Fatal("publish-state changed after address conflict")
	}
	if got := readTestPath(t, filepath.Join(work, FeedAddressFile)); !bytes.Equal(got, copyBefore) {
		t.Fatal("feed-address changed after address conflict")
	}
}

func TestWrongRootPublishStateIsIgnored(t *testing.T) {
	id, source, work, newFeedPath, wantAddress := makeRotatedPublish(t)
	newFeed := testKey(t, 8)
	otherPolicy := sha256.Sum256([]byte("another feed's policy"))
	otherRoot, err := keys.NewRootStatement(id.root.TrusteeKeys, id.operator.PublicKey(), "open", otherPolicy[:])
	if err != nil {
		t.Fatal(err)
	}
	otherAddress, err := keys.NewFeedAddress(otherRoot.Bytes(), newFeed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	otherText, err := otherAddress.Text()
	if err != nil {
		t.Fatal(err)
	}
	workDir := mustOpenWork(t, work)
	if err := writePublishState(workDir, publishState{
		Address:            otherText,
		FeedKey:            newFeed.PublicKeyText(),
		IndexInfoHash:      strings.Repeat("0", 40),
		NextRecordSequence: 500,
	}); err != nil {
		t.Fatal(err)
	}
	indexMetadata := readTestPath(t, filepath.Join(work, IndexTorrentFile))
	indexHash, err := swarm.MetadataInfoHash(indexMetadata)
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(id.root.RootHash(), indexHash, 5, newFeed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, "dht-record.item"), record); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{IndexTorrentFile, IndexOrderFile} {
		if err := os.Remove(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}

	opts := id.options(source, work)
	opts.FeedKeyPath = newFeedPath
	opts.KeyStatementPaths = nil
	result, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("publish with another root's state: %v", err)
	}
	if result.NextRecordSeq != 6 {
		t.Fatalf("next record sequence = %d, want 6", result.NextRecordSeq)
	}
	state, ok, err := readPublishState(mustOpenWork(t, work))
	if err != nil || !ok {
		t.Fatalf("read repaired state: ok=%v err=%v", ok, err)
	}
	if state.Address != wantAddress {
		t.Fatalf("state address = %q, want original %q", state.Address, wantAddress)
	}
	if state.IndexInfoHash != result.IndexInfoText {
		t.Fatalf("state index = %q, want %q", state.IndexInfoHash, result.IndexInfoText)
	}
	assertFeedAddressCopy(t, work, wantAddress)
}

func TestFirstPublishStagesAddressBeforeIndexSwap(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	opts := id.options(source, work)
	opts.CommitHook = func(point string) error {
		if point != "index-swapped" {
			return nil
		}
		staged := filepath.Join(managedTempPath(work), stagedFeedAddressName)
		data, err := os.ReadFile(staged)
		if err != nil {
			t.Errorf("staged feed address at index swap: %v", err)
			return nil
		}
		if _, err := parseFeedAddress(data); err != nil {
			t.Errorf("staged feed address: %v", err)
		}
		if _, err := os.Stat(filepath.Join(work, FeedAddressFile)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("feed-address installed before the index swap")
		}
		return nil
	}
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedFirstPublishRecoversStagedAddress(t *testing.T) {
	id, source, work, newFeedPath, wantAddress := makeRotatedPublish(t)
	for _, name := range []string{PublishStateFile, FeedAddressFile} {
		if err := os.Remove(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	managed, err := ensureManagedTempDir(work)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(managed, stagedFeedAddressName), encodeFeedAddress(wantAddress), 0o644)

	opts := id.options(source, work)
	opts.FeedKeyPath = newFeedPath
	opts.KeyStatementPaths = nil
	result, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("recover interrupted first publish: %v", err)
	}
	gotAddress, err := result.Address.Text()
	if err != nil {
		t.Fatal(err)
	}
	if gotAddress != wantAddress {
		t.Fatalf("address = %q, want original %q", gotAddress, wantAddress)
	}
	state, ok, err := readPublishState(mustOpenWork(t, work))
	if err != nil || !ok {
		t.Fatalf("read repaired state: ok=%v err=%v", ok, err)
	}
	if state.Address != wantAddress {
		t.Fatalf("state address = %q, want original %q", state.Address, wantAddress)
	}
	assertFeedAddressCopy(t, work, wantAddress)
}

func TestRecoveryDiscardsStagedAddressWithoutIndex(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	address, err := mustAddress(t, id).Text()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "work")
	if _, err := OpenWorkDir(root, true); err != nil {
		t.Fatal(err)
	}
	managed, err := ensureManagedTempDir(root)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(managed, stagedFeedAddressName), encodeFeedAddress(address), 0o644)
	if err := recoverInterruptedCommit(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, FeedAddressFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("feed-address installed without an index: %v", err)
	}
	if _, err := os.Stat(managed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed temporary directory survived recovery: %v", err)
	}
}

func TestRecoveryDiscardsStagedAddressWithEmptyIndex(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	address, err := mustAddress(t, id).Text()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "work")
	if _, err := OpenWorkDir(root, true); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, IndexDirectory), 0o755); err != nil {
		t.Fatal(err)
	}
	managed, err := ensureManagedTempDir(root)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(managed, stagedFeedAddressName), encodeFeedAddress(address), 0o644)
	if err := recoverInterruptedCommit(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, FeedAddressFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("feed-address installed with an empty index: %v", err)
	}
	if _, err := os.Stat(managed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed temporary directory survived recovery: %v", err)
	}
}

func TestFailedFirstPublishRemovesNewAddressCopy(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	opts := id.options(source, work)
	opts.CommitHook = func(point string) error {
		if point == "torrent-replaced" {
			return os.Mkdir(filepath.Join(work, PublishStateFile), 0o755)
		}
		return nil
	}
	if _, err := Run(context.Background(), opts); err == nil {
		t.Fatal("publish succeeded despite a publish-state write failure")
	}
	if _, err := os.Stat(filepath.Join(work, FeedAddressFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("feed-address survived the failed first publish: %v", err)
	}
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}

	opts.CommitHook = nil
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatalf("retry after failed first publish: %v", err)
	}
}

func TestLostAddressCopiesRefuseBeforeWriting(t *testing.T) {
	id, source, work, newFeedPath, _ := makeRotatedPublish(t)
	indexBefore := treeSnapshot(t, filepath.Join(work, IndexDirectory))
	torrentBefore := readTestPath(t, filepath.Join(work, IndexTorrentFile))
	for _, name := range []string{PublishStateFile, FeedAddressFile} {
		if err := os.Remove(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)

	opts := id.options(source, work)
	opts.FeedKeyPath = newFeedPath
	opts.KeyStatementPaths = nil
	if _, err := Run(context.Background(), opts); err == nil ||
		!strings.Contains(err.Error(), "feed address is lost") {
		t.Fatalf("error = %v, want lost feed address refusal", err)
	}
	if got := treeSnapshot(t, filepath.Join(work, IndexDirectory)); !bytes.Equal(got, indexBefore) {
		t.Fatal("index changed after lost address refusal")
	}
	if got := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(got, torrentBefore) {
		t.Fatal("index torrent changed after lost address refusal")
	}
	for _, name := range []string{PublishStateFile, FeedAddressFile} {
		if _, err := os.Stat(filepath.Join(work, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists after lost address refusal", name)
		}
	}
}

func TestKeyStatementOnlyPublishReplacesFeedKey(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}

	newFeed := testKey(t, 8)
	newFeedPath := filepath.Join(base, "new-feed.key")
	if err := newFeed.Save(newFeedPath); err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), newFeed.PublicKey(), first.HeadEntryHash)
	if err != nil {
		t.Fatal(err)
	}
	statement, err = statement.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	statementPath := filepath.Join(base, "new-feed-statement.txt")
	writeTestFile(t, statementPath, statement.Encode(), 0o644)

	opts := id.options(source, work)
	opts.FeedKeyPath = newFeedPath
	opts.KeyStatementPaths = []string{statementPath}
	second, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("key-statement-only Run: %v", err)
	}
	if second.NothingNew || second.NewStatements != 1 {
		t.Fatalf("nothing new = %v, new statements = %d", second.NothingNew, second.NewStatements)
	}
	if len(second.Datasets) != 0 {
		t.Fatalf("datasets = %d, want none", len(second.Datasets))
	}
	if second.SegmentsAdded != 0 {
		t.Fatalf("segments added = %d, want 0", second.SegmentsAdded)
	}
	verified := verifyWorkIndex(t, work, second.Address)
	if !bytes.Equal(verified.KeySet.FeedKey, newFeed.PublicKey()) {
		t.Fatal("new feed key is not current")
	}
	if len(verified.Log.Segments) != 2 {
		t.Fatalf("segments = %d, want 2", len(verified.Log.Segments))
	}

	// The next run uses the replacement key without repeating the statement.
	thirdOpts := id.options(source, work)
	thirdOpts.FeedKeyPath = newFeedPath
	third, err := Run(context.Background(), thirdOpts)
	if err != nil {
		t.Fatalf("run after key replacement: %v", err)
	}
	if !third.NothingNew {
		t.Fatal("third run did not report nothing new")
	}
}

func TestEveryDatasetDirectoryIsListed(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "a.txt"), []byte("changed"), 0o644)
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new"), 0o644)
	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	verified := verifyWorkIndex(t, work, result.Address)
	state := verified.Log.State()
	entries, err := os.ReadDir(filepath.Join(work, "datasets"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no dataset directories")
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			t.Fatalf("datasets/%s is not a directory", entry.Name())
		}
		if _, ok := state.Dataset(entry.Name()); !ok {
			t.Errorf("dataset directory %s is not listed in the log", entry.Name())
		}
	}
}

func TestNoopRepairsMissingIndexTorrentAndState(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	indexBefore := treeSnapshot(t, filepath.Join(work, IndexDirectory))
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}

	second, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("no-op repair: %v", err)
	}
	if !second.NothingNew {
		t.Fatal("expected nothing new")
	}
	if second.IndexInfoText != first.IndexInfoText {
		t.Fatalf("repaired index info hash = %s, want %s", second.IndexInfoText, first.IndexInfoText)
	}
	if got := treeSnapshot(t, filepath.Join(work, IndexDirectory)); !bytes.Equal(got, indexBefore) {
		t.Fatal("index changed during repair")
	}
	if _, err := os.Stat(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatalf("index.torrent not repaired: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatalf("publish-state not repaired: %v", err)
	}
}

func TestNoopReportsCorruptRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(work, "dht-record.item"), []byte("not a record\n"), 0o600)
	if _, err := Run(context.Background(), id.options(source, work)); err == nil || !strings.Contains(err.Error(), "dht record") {
		t.Fatalf("error = %v, want corrupt record failure", err)
	}
}

func TestInterruptedIndexRenameRecovers(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	indexBefore := treeSnapshot(t, filepath.Join(work, IndexDirectory))
	managed := managedTempPath(work)
	if err := os.Mkdir(managed, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(managed, managedTempMarkerName), []byte(managedTempMarkerContent), 0o600)
	backup := filepath.Join(managed, indexBackupPrefix+"test")
	if err := os.Rename(filepath.Join(work, IndexDirectory), backup); err != nil {
		t.Fatal(err)
	}

	second, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("recovery run: %v", err)
	}
	if !second.NothingNew {
		t.Fatal("expected nothing new")
	}
	if second.IndexInfoText != first.IndexInfoText {
		t.Fatalf("index info hash = %s, want %s", second.IndexInfoText, first.IndexInfoText)
	}
	if got := treeSnapshot(t, filepath.Join(work, IndexDirectory)); !bytes.Equal(got, indexBefore) {
		t.Fatal("recovered index differs")
	}
	if _, err := os.Lstat(backup); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup still exists: %v", err)
	}
}

func TestCrashedWorkMarkerWriteRecovers(t *testing.T) {
	for _, test := range []struct {
		name     string
		contents string
	}{
		{name: "empty file", contents: ""},
		{name: "first line", contents: "trumpet archive work directory\n"},
		{name: "partial line", contents: "trumpet archive work dir"},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "demo")
			work := filepath.Join(base, "work")
			makeWorkedSource(t, source)
			id := makeIdentity(t, base)
			// The first publish creates the work directory and starts writing
			// TRUMPET-WORK. A process death here leaves a prefix, not a
			// marker the next run may trust.
			writeTestFile(t, filepath.Join(work, WorkMarker), []byte(test.contents), 0o644)

			if _, err := Run(context.Background(), id.options(source, work)); err != nil {
				t.Fatalf("publish after interrupted marker write: %v", err)
			}
			contents, err := os.ReadFile(filepath.Join(work, WorkMarker))
			if err != nil {
				t.Fatal(err)
			}
			if string(contents) != workMarkerContents {
				t.Fatalf("marker = %q, want %q", contents, workMarkerContents)
			}
			mustOpenWork(t, work)
		})
	}
}

func TestTruncatedWorkMarkerWithOtherFilesIsRefused(t *testing.T) {
	work := t.TempDir()
	marker := filepath.Join(work, WorkMarker)
	truncated := []byte("trumpet archive work")
	writeTestFile(t, marker, truncated, 0o644)
	writeTestFile(t, filepath.Join(work, "keep.bin"), []byte("unknown"), 0o600)

	if _, err := OpenWorkDir(work, true); !errors.Is(err, ErrWorkDirMarker) {
		t.Fatalf("error = %v, want %v", err, ErrWorkDirMarker)
	}
	contents, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(contents, truncated) {
		t.Fatalf("truncated marker changed: %q", contents)
	}
}

func TestNonPrefixWorkMarkerIsRefused(t *testing.T) {
	work := t.TempDir()
	marker := filepath.Join(work, WorkMarker)
	contents := []byte("trumpet archive work directorX")
	writeTestFile(t, marker, contents, 0o644)

	if _, err := OpenWorkDir(work, true); !errors.Is(err, ErrWorkDirMarker) {
		t.Fatalf("error = %v, want %v", err, ErrWorkDirMarker)
	}
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, contents) {
		t.Fatalf("foreign marker changed: %q", got)
	}
}

func TestRecoveryLeavesUnknownLookalikesAfterFailedPublish(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}

	lookalikes := []string{
		filepath.Join(work, ".index-tmp-notes", "keep.bin"),
		filepath.Join(work, ".publish-datasets-notes", "keep.bin"),
		filepath.Join(work, ".index-old-notes", "keep.bin"),
		filepath.Join(work, ".index-torrent-old-notes", "keep.bin"),
		filepath.Join(work, ".publish-tmp-notes", "keep.bin"),
	}
	for _, path := range lookalikes {
		writeTestFile(t, path, []byte("unknown"), 0o600)
	}

	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)
	opts := id.options(source, work)
	opts.CommitHook = func(point string) error {
		if point == "index-swapped" {
			return errors.New("stop commit")
		}
		return nil
	}
	if _, err := Run(context.Background(), opts); err == nil {
		t.Fatal("run did not stop")
	}

	managed := managedTempPath(work)
	entries, err := os.ReadDir(managed)
	if err != nil {
		t.Fatalf("managed temporary directory after failed publish: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("failed publish left no managed temporary entries to recover")
	}

	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatalf("recovery run: %v", err)
	}
	for _, path := range lookalikes {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("unknown lookalike %s was not left alone: %v", path, err)
		}
	}
	if _, err := os.Stat(managed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed temporary directory survived recovery: %v", err)
	}
}

func TestRecoveryLeavesUnmarkedManagedLookalike(t *testing.T) {
	root := t.TempDir()
	lookalike := filepath.Join(root, managedTempDirName, "keep.bin")
	writeTestFile(t, lookalike, []byte("unknown"), 0o600)

	if err := recoverInterruptedCommit(root); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if _, err := os.Stat(lookalike); err != nil {
		t.Fatalf("unmarked managed-directory lookalike was not left alone: %v", err)
	}
}

func TestRecoveryRemovesDatasetTorrentTempFromManagedDir(t *testing.T) {
	root := t.TempDir()
	managed := managedTempPath(root)
	writeTestFile(t, filepath.Join(managed, managedTempMarkerName), []byte(managedTempMarkerContent), 0o600)
	writeTestFile(t, filepath.Join(managed, ".torrent-crashed"), []byte("partial torrent"), 0o600)
	lookalike := filepath.Join(root, "torrents", ".torrent-unknown")
	writeTestFile(t, lookalike, []byte("unknown"), 0o600)

	if err := recoverInterruptedCommit(root); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if _, err := os.Stat(managed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed temporary directory survived recovery: %v", err)
	}
	if _, err := os.Stat(lookalike); err != nil {
		t.Fatalf("unknown .torrent-* file in torrents was not left alone: %v", err)
	}
}

func TestPublishStagesDatasetTorrentsInManagedTempDir(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	original := createDatasetTorrentWithTempDir
	var names []string
	createDatasetTorrentWithTempDir = func(ctx context.Context, client swarm.Client, datasetDir, name, workDir, tempDir string) (swarm.Torrent, error) {
		resolvedWork, err := filepath.EvalSymlinks(work)
		if err != nil {
			t.Errorf("resolve work directory: %v", err)
		} else {
			if workDir != resolvedWork {
				t.Errorf("dataset %s work directory = %s, want %s", name, workDir, resolvedWork)
			}
			if want := managedTempPath(resolvedWork); tempDir != want {
				t.Errorf("dataset %s staged its torrent in %s, want %s", name, tempDir, want)
			}
		}
		names = append(names, name)
		return original(ctx, client, datasetDir, name, workDir, tempDir)
	}
	t.Cleanup(func() { createDatasetTorrentWithTempDir = original })

	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var data, catalogs int
	for _, name := range names {
		if strings.HasPrefix(name, "catalog-") {
			catalogs++
		} else {
			data++
		}
	}
	if data == 0 || catalogs == 0 {
		t.Fatalf("dataset torrent calls = %q, want data and catalog datasets", names)
	}
}

func TestDatasetsSymlinkIsRefused(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside")
	if err := os.Rename(filepath.Join(work, "datasets"), outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(work, "datasets")); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), id.options(source, work)); err == nil || !strings.Contains(err.Error(), "not a real directory") {
		t.Fatalf("error = %v, want symlinked datasets refusal", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 6 {
		t.Fatalf("outside dataset directory was modified: %d entries", len(entries))
	}
}

func TestInvalidWeightAndCollectionFailBeforeWorkDir(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	weightOpts := id.options(source, filepath.Join(base, "weight-work"))
	weightOpts.Weight = 0
	if _, err := Run(context.Background(), weightOpts); err == nil || !strings.Contains(err.Error(), "weight") {
		t.Fatalf("weight 0 error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "weight-work")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("work directory created for invalid weight")
	}

	collectionOpts := id.options(source, filepath.Join(base, "collection-work"))
	collectionOpts.Collection = "My Files"
	if _, err := Run(context.Background(), collectionOpts); err == nil || !strings.Contains(err.Error(), "collection") {
		t.Fatalf("collection error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "collection-work")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("work directory created for invalid collection")
	}
}

func TestNoopPublishKeepsIndexTorrentAfterSequenceTen(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	previous := id.statement
	wantStatements := []string{index.KeyStatementPath(previous)}
	for sequence := uint64(2); sequence <= 10; sequence++ {
		statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), sequence, previous.StatementID(), id.feed.PublicKey(), first.HeadEntryHash)
		if err != nil {
			t.Fatal(err)
		}
		statement, err = statement.AddSignatureChecked(id.operator)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(base, fmt.Sprintf("statement-%02d.txt", sequence))
		writeTestFile(t, path, statement.Encode(), 0o644)

		opts := id.options(source, work)
		opts.KeyStatementPaths = []string{path}
		result, err := Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("publish sequence %d: %v", sequence, err)
		}
		if result.NothingNew || result.NewStatements != 1 {
			t.Fatalf("sequence %d: nothing new = %v, new statements = %d", sequence, result.NothingNew, result.NewStatements)
		}
		wantStatements = append(wantStatements, index.KeyStatementPath(statement))
		previous = statement
	}

	before := readTestPath(t, filepath.Join(work, IndexTorrentFile))
	info, err := swarm.ReadMetadata(before)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Files) < 6 {
		t.Fatalf("index torrent has too few files: %v", info.Files)
	}
	if got := indexTorrentKeyStatements(info.Files); strings.Join(got, "\n") != strings.Join(wantStatements, "\n") {
		t.Fatalf("key statement order =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantStatements, "\n"))
	}
	if info.Files[len(info.Files)-1] != "padding/2-10" {
		t.Fatalf("last index file = %q, want padding/2-10", info.Files[len(info.Files)-1])
	}

	opts := id.options(source, work)
	opts.KeyStatementPaths = nil
	result, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("no-op publish: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("no-op publish reported new content")
	}
	after := readTestPath(t, filepath.Join(work, IndexTorrentFile))
	if !bytes.Equal(before, after) {
		beforeInfo, _ := swarm.ReadMetadata(before)
		afterInfo, _ := swarm.ReadMetadata(after)
		t.Fatalf("index.torrent changed on a no-op publish\nbefore: %v\nafter:  %v", beforeInfo.Files, afterInfo.Files)
	}

	// Losing the torrent and the order log falls back to the directory
	// writer's sequence-ordered reconstruction, which must reproduce the
	// same bytes.
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}
	result, err = Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("no-op publish with missing index.torrent: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("missing-torrent repair reported new content")
	}
	if got := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(before, got) {
		t.Fatal("index.torrent changed while repairing the missing torrent")
	}

	// A work directory written by the old lexical reconstruction can hold a
	// different, but still structurally valid, historical order. The existing
	// index.torrent is authoritative, so the no-op repair must not "correct"
	// it back into canonical sequence order.
	legacyOrder := append([]string(nil), info.Files[:6]...)
	for version := 2; version <= 10; version++ {
		sequence := version - 1
		if version == 2 {
			sequence = 10
		}
		legacyOrder = append(legacyOrder,
			wantStatements[sequence-1],
			fmt.Sprintf("padding/2-%d", version),
		)
	}
	indexName := "trumpet-index-" + id.root.StatementID()
	legacy, err := swarm.BuildOrderedTorrent(context.Background(), filepath.Join(work, IndexDirectory), indexName, index.IndexPieceSize, legacyOrder)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(work, IndexTorrentFile), legacy.Metadata, 0o644)
	workDir := mustOpenWork(t, work)
	if err := writeIndexOrder(workDir, legacyOrder); err != nil {
		t.Fatal(err)
	}
	state, ok, err := readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	state.IndexInfoHash = dataset.FormatDatasetID(legacy.InfoHash)
	if err := writePublishState(workDir, state); err != nil {
		t.Fatal(err)
	}

	result, err = Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("no-op publish over legacy order: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("legacy-order no-op reported new content")
	}
	if got := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(legacy.Metadata, got) {
		t.Fatal("no-op publish rewrote the authoritative legacy index.torrent order")
	}

	// The same legacy order may already be the one recorded in
	// publish-state. With the torrent gone, repair must find that order
	// instead of silently returning to canonical sequence order.
	state, ok, err = readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	state.IndexInfoHash = dataset.FormatDatasetID(legacy.InfoHash)
	if err := writePublishState(workDir, state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}
	result, err = Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("legacy-order repair: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("legacy-order repair reported new content")
	}
	if result.IndexInfoText != dataset.FormatDatasetID(legacy.InfoHash) {
		t.Fatalf("repaired legacy index info hash = %s, want %s", result.IndexInfoText, dataset.FormatDatasetID(legacy.InfoHash))
	}
	if got := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(legacy.Metadata, got) {
		t.Fatal("legacy index.torrent was rebuilt in a different order")
	}

	// If publish-state names an index that no candidate reproduces, repair
	// must refuse to write rather than silently change the identity.
	state, ok, err = readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	state.IndexInfoHash = strings.Repeat("0", 40)
	if err := writePublishState(workDir, state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "cannot reconstruct index order") {
		t.Fatalf("error = %v, want an unmatched publish-state refusal", err)
	}
}

func TestPublishAppendsNewKeyStatementsInSequenceOrder(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	// Put sequence 1 and sequences 2 through 8 in the first block, then add
	// 9 and 10 together. Lexical path order would put 10 before 9 in the
	// second block.
	statements := testTrusteeStatementChain(t, id, 2, 8, id.statement)
	paths := []string{id.stmtPath}
	for i, statement := range statements {
		path := filepath.Join(base, fmt.Sprintf("early-%02d.txt", i+2))
		writeTestFile(t, path, statement.Encode(), 0o644)
		paths = append(paths, path)
	}
	opts := id.options(source, work)
	opts.KeyStatementPaths = paths
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatalf("first publish: %v", err)
	}

	previous := statements[len(statements)-1]
	last := testTrusteeStatementChain(t, id, 9, 10, previous)
	paths = nil
	for i, statement := range last {
		path := filepath.Join(base, fmt.Sprintf("late-%02d.txt", i+9))
		writeTestFile(t, path, statement.Encode(), 0o644)
		paths = append(paths, path)
	}
	opts = id.options(source, work)
	opts.KeyStatementPaths = paths
	before, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if before.NothingNew || before.NewStatements != 2 {
		t.Fatalf("nothing new = %v, new statements = %d", before.NothingNew, before.NewStatements)
	}

	wantStatements := []string{index.KeyStatementPath(id.statement)}
	for _, statement := range append(append([]keys.Statement(nil), statements...), last...) {
		wantStatements = append(wantStatements, index.KeyStatementPath(statement))
	}
	metadata := readTestPath(t, filepath.Join(work, IndexTorrentFile))
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if got := indexTorrentKeyStatements(info.Files); strings.Join(got, "\n") != strings.Join(wantStatements, "\n") {
		t.Fatalf("key statement order =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantStatements, "\n"))
	}

	// A no-op with no index.torrent or order log must rebuild it from the
	// directory's sequence-ordered blocks, not from a lexical block sort.
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}
	opts = id.options(source, work)
	opts.KeyStatementPaths = nil
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatalf("no-op publish with missing index.torrent: %v", err)
	}
	if after := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(metadata, after) {
		t.Fatal("rebuilt index.torrent differs after sequence 10")
	}

	// A pre-fix writer put 10 before 9 in this second block. Reproduce that
	// directory and its recorded info hash, remove the torrent, and check
	// that repair matches the legacy order rather than changing identity.
	legacyOrder := append([]string(nil), info.Files...)
	position := make(map[string]int, len(legacyOrder))
	for i, name := range legacyOrder {
		position[name] = i
	}
	statement9 := index.KeyStatementPath(last[0])
	statement10 := index.KeyStatementPath(last[1])
	legacyOrder[position[statement9]], legacyOrder[position[statement10]] = legacyOrder[position[statement10]], legacyOrder[position[statement9]]
	indexName := "trumpet-index-" + id.root.StatementID()
	legacy, err := swarm.BuildOrderedTorrent(context.Background(), filepath.Join(work, IndexDirectory), indexName, index.IndexPieceSize, legacyOrder)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(work, IndexTorrentFile), legacy.Metadata, 0o644)
	workDir := mustOpenWork(t, work)
	if err := writeIndexOrder(workDir, legacyOrder); err != nil {
		t.Fatal(err)
	}
	state, ok, err := readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	state.IndexInfoHash = dataset.FormatDatasetID(legacy.InfoHash)
	if err := writePublishState(workDir, state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}

	result, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("legacy no-op publish: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("legacy no-op reported new content")
	}
	if result.IndexInfoText != dataset.FormatDatasetID(legacy.InfoHash) {
		t.Fatalf("repaired index info hash = %s, want legacy %s", result.IndexInfoText, dataset.FormatDatasetID(legacy.InfoHash))
	}
	if after := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(legacy.Metadata, after) {
		t.Fatal("legacy index.torrent was rebuilt in a different order")
	}
}

func testTrusteeStatementChain(t *testing.T, id testIdentity, from, to uint64, previous keys.Statement) []keys.Statement {
	t.Helper()
	signers := []keys.Key{testKey(t, 1), testKey(t, 2), testKey(t, 3)}
	statements := make([]keys.Statement, 0, to-from+1)
	for sequence := from; sequence <= to; sequence++ {
		replacement := testKey(t, byte(20+sequence))
		statement, err := keys.NewTrusteeStatement(
			id.root.StatementID(),
			sequence,
			previous.StatementID(),
			replacement.PublicKey(),
			testKey(t, 5).PublicKey(),
		)
		if err != nil {
			t.Fatal(err)
		}
		for _, signer := range signers {
			statement, err = statement.AddSignatureChecked(signer)
			if err != nil {
				t.Fatal(err)
			}
		}
		statements = append(statements, statement)
		previous = statement
	}
	return statements
}

func indexTorrentKeyStatements(files []string) []string {
	prefix := index.KeyStatementsDirectory + "/"
	var statements []string
	for _, name := range files {
		if strings.HasPrefix(name, prefix) {
			statements = append(statements, name)
		}
	}
	return statements
}

func TestLegacyLastAppendOrderSurvivesMissingTorrent(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	previous := id.statement
	statements := map[uint64]keys.Statement{1: previous}
	for sequence := uint64(2); sequence <= 11; sequence++ {
		statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), sequence, previous.StatementID(), id.feed.PublicKey(), first.HeadEntryHash)
		if err != nil {
			t.Fatal(err)
		}
		statement, err = statement.AddSignatureChecked(id.operator)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(base, fmt.Sprintf("statement-%02d.txt", sequence))
		writeTestFile(t, path, statement.Encode(), 0o644)
		opts := id.options(source, work)
		opts.KeyStatementPaths = []string{path}
		if _, err := Run(context.Background(), opts); err != nil {
			t.Fatalf("publish sequence %d: %v", sequence, err)
		}
		statements[sequence] = statement
		previous = statement
	}

	// The old writer's last append reconstructed sequences 1..10 lexically
	// and then appended 11, producing 1,10,2,...,9,11.
	legacyOrder, err := index.DirectoryFileOrderLegacy(filepath.Join(work, IndexDirectory))
	if err != nil {
		t.Fatal(err)
	}
	wantSequences := []uint64{1, 10, 2, 3, 4, 5, 6, 7, 8, 9, 11}
	wantPaths := make([]string, 0, len(wantSequences))
	for _, sequence := range wantSequences {
		wantPaths = append(wantPaths, index.KeyStatementPath(statements[sequence]))
	}
	if got := indexTorrentKeyStatements(legacyOrder); strings.Join(got, "\n") != strings.Join(wantPaths, "\n") {
		t.Fatalf("legacy order =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantPaths, "\n"))
	}

	indexName := "trumpet-index-" + id.root.StatementID()
	legacy, err := swarm.BuildOrderedTorrent(context.Background(), filepath.Join(work, IndexDirectory), indexName, index.IndexPieceSize, legacyOrder)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(work, IndexTorrentFile), legacy.Metadata, 0o644)
	workDir := mustOpenWork(t, work)
	if err := writeIndexOrder(workDir, legacyOrder); err != nil {
		t.Fatal(err)
	}
	state, ok, err := readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	state.IndexInfoHash = dataset.FormatDatasetID(legacy.InfoHash)
	if err := writePublishState(workDir, state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}

	opts := id.options(source, work)
	opts.KeyStatementPaths = nil
	result, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("legacy no-op publish: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("legacy no-op reported new content")
	}
	if result.IndexInfoText != dataset.FormatDatasetID(legacy.InfoHash) {
		t.Fatalf("repaired index info hash = %s, want legacy %s", result.IndexInfoText, dataset.FormatDatasetID(legacy.InfoHash))
	}
	if after := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(legacy.Metadata, after) {
		t.Fatal("legacy index.torrent was rebuilt in a different order")
	}

	// A DHT record must not override an unmatched publish-state. The state
	// is the current-index authority; the record can lag behind it.
	record, err := feed.SignRecord(id.root.RootHash(), legacy.InfoHash, 1, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, "dht-record.item"), record); err != nil {
		t.Fatal(err)
	}
	state, ok, err = readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	state.IndexInfoHash = strings.Repeat("0", 40)
	if err := writePublishState(workDir, state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "cannot reconstruct index order") {
		t.Fatalf("error = %v, want publish-state to take precedence over the DHT record", err)
	}
}

func TestOutOfSequenceStatementsKeepPublishedOrder(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	// Sequence 3 is published before sequence 2. The final history is still
	// gapless, but its file order is the order the publisher recorded, not a
	// sequence sort.
	sequence2 := testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]
	sequence3 := testTrusteeStatementChain(t, id, 3, 3, sequence2)[0]
	sequence3Path := filepath.Join(base, "sequence-3.txt")
	writeTestFile(t, sequence3Path, sequence3.Encode(), 0o644)
	opts := id.options(source, work)
	opts.KeyStatementPaths = []string{sequence3Path}
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatalf("publish sequence 3: %v", err)
	}
	sequence2Path := filepath.Join(base, "sequence-2.txt")
	writeTestFile(t, sequence2Path, sequence2.Encode(), 0o644)
	opts = id.options(source, work)
	opts.KeyStatementPaths = []string{sequence2Path}
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatalf("publish sequence 2: %v", err)
	}

	metadata := readTestPath(t, filepath.Join(work, IndexTorrentFile))
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		index.KeyStatementPath(id.statement),
		index.KeyStatementPath(sequence3),
		index.KeyStatementPath(sequence2),
	}
	if got := indexTorrentKeyStatements(info.Files); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("key statement order =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The order log, not a sequence sort, rebuilds the same torrent when
	// the torrent cache is lost.
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	opts = id.options(source, work)
	opts.KeyStatementPaths = nil
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatalf("repair with order log: %v", err)
	}
	if after := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(metadata, after) {
		t.Fatal("out-of-sequence index.torrent was rebuilt in a different order")
	}

	// Without the order log the directory alone cannot prove which
	// statements arrived in which version. It must refuse rather than guess
	// a different identity.
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	opts = id.options(source, work)
	opts.KeyStatementPaths = nil
	if _, err := Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "without a recorded index identity") {
		t.Fatalf("error = %v, want an out-of-sequence cache-loss refusal", err)
	}
}

func TestInterruptedPublishKeepsOldOrderAndAdvances(t *testing.T) {
	for _, mode := range []string{"old torrent present", "old torrent missing", "both caches missing"} {
		t.Run(mode, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "demo")
			work := filepath.Join(base, "work")
			makeWorkedSource(t, source)
			id := makeIdentity(t, base)

			if _, err := Run(context.Background(), id.options(source, work)); err != nil {
				t.Fatal(err)
			}
			oldTorrent := readTestPath(t, filepath.Join(work, IndexTorrentFile))
			oldOrder := readTestPath(t, filepath.Join(work, IndexOrderFile))
			oldState := readTestPath(t, filepath.Join(work, PublishStateFile))

			writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)
			second, err := Run(context.Background(), id.options(source, work))
			if err != nil {
				t.Fatal(err)
			}
			if second.NothingNew {
				t.Fatal("second publish found nothing new")
			}

			// A crash after the index directory swap leaves the new index
			// beside the previous torrent/order/state.
			writeTestFile(t, filepath.Join(work, IndexTorrentFile), oldTorrent, 0o644)
			writeTestFile(t, filepath.Join(work, IndexOrderFile), oldOrder, 0o644)
			writeTestFile(t, filepath.Join(work, PublishStateFile), oldState, 0o644)
			if mode != "old torrent present" {
				if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "both caches missing" {
				if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
					t.Fatal(err)
				}
			}

			result, err := Run(context.Background(), id.options(source, work))
			if err != nil {
				t.Fatalf("recovery publish: %v", err)
			}
			if !result.NothingNew {
				t.Fatal("recovery reported new content")
			}
			if result.IndexInfoText != second.IndexInfoText {
				t.Fatalf("recovered index info hash = %s, want %s", result.IndexInfoText, second.IndexInfoText)
			}
		})
	}
}

func TestUnusableIndexOrderDoesNotBlockPublish(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	orderPath := filepath.Join(work, IndexOrderFile)
	if err := os.Remove(orderPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(orderPath, 0o755); err != nil {
		t.Fatal(err)
	}

	before := readTestPath(t, filepath.Join(work, IndexTorrentFile))
	noop, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("no-op with unusable index-order: %v", err)
	}
	if !noop.NothingNew {
		t.Fatal("no-op reported new content")
	}
	if after := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(before, after) {
		t.Fatal("index.torrent changed while the order cache was unusable")
	}

	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o644)
	second, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("publish with unusable index-order: %v", err)
	}
	if second.NothingNew {
		t.Fatal("publish with new content reported nothing new")
	}
	if second.IndexInfoText == first.IndexInfoText {
		t.Fatal("index did not advance")
	}
}

func TestReversedIndexOrderDoesNotChangeIndex(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	orderPath := filepath.Join(work, IndexOrderFile)
	original := readTestPath(t, orderPath)
	lines := strings.Split(strings.TrimSuffix(string(original), "\n"), "\n")
	reversed := []string{lines[0]}
	for i := len(lines) - 1; i >= 1; i-- {
		reversed = append(reversed, lines[i])
	}
	writeTestFile(t, orderPath, []byte(strings.Join(reversed, "\n")+"\n"), 0o644)
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}

	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("repair with reversed index-order: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("repair reported new content")
	}
	if result.IndexInfoText != first.IndexInfoText {
		t.Fatalf("repaired index info hash = %s, want %s", result.IndexInfoText, first.IndexInfoText)
	}
	if after := readTestPath(t, orderPath); !bytes.Equal(original, after) {
		t.Fatal("reversed index-order was not replaced with the canonical order")
	}
}

func TestPaddingDamageIsRefusedWithoutChangingIndex(t *testing.T) {
	for _, mode := range []string{"length", "nonzero"} {
		t.Run(mode, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "demo")
			work := filepath.Join(base, "work")
			makeWorkedSource(t, source)
			id := makeIdentity(t, base)

			if _, err := Run(context.Background(), id.options(source, work)); err != nil {
				t.Fatal(err)
			}
			paddingPath := filepath.Join(work, IndexDirectory, "padding", "2-1")
			padding := readTestPath(t, paddingPath)
			switch mode {
			case "length":
				padding = padding[:len(padding)-1]
			case "nonzero":
				padding[0] = 1
			}
			writeTestFile(t, paddingPath, padding, 0o644)
			torrentBefore := readTestPath(t, filepath.Join(work, IndexTorrentFile))
			stateBefore := readTestPath(t, filepath.Join(work, PublishStateFile))

			if _, err := Run(context.Background(), id.options(source, work)); err == nil {
				t.Fatal("no-op publish accepted damaged padding")
			}
			if after := readTestPath(t, filepath.Join(work, IndexTorrentFile)); !bytes.Equal(torrentBefore, after) {
				t.Fatal("index.torrent changed despite damaged padding")
			}
			if after := readTestPath(t, filepath.Join(work, PublishStateFile)); !bytes.Equal(stateBefore, after) {
				t.Fatal("publish-state changed despite damaged padding")
			}
		})
	}
}

func TestLegacyOrderAdvancesThroughNewPublishBeforeCacheLoss(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	previous := id.statement
	for sequence := uint64(2); sequence <= 11; sequence++ {
		statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), sequence, previous.StatementID(), id.feed.PublicKey(), first.HeadEntryHash)
		if err != nil {
			t.Fatal(err)
		}
		statement, err = statement.AddSignatureChecked(id.operator)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(base, fmt.Sprintf("statement-%02d.txt", sequence))
		writeTestFile(t, path, statement.Encode(), 0o644)
		opts := id.options(source, work)
		opts.KeyStatementPaths = []string{path}
		if _, err := Run(context.Background(), opts); err != nil {
			t.Fatalf("publish sequence %d: %v", sequence, err)
		}
		previous = statement
	}

	// Put the old writer's last-append order and identity in place, then let
	// the current publisher append one new version to it.
	legacyOrder, err := index.DirectoryFileOrderLegacy(filepath.Join(work, IndexDirectory))
	if err != nil {
		t.Fatal(err)
	}
	indexName := "trumpet-index-" + id.root.StatementID()
	legacy, err := swarm.BuildOrderedTorrent(context.Background(), filepath.Join(work, IndexDirectory), indexName, index.IndexPieceSize, legacyOrder)
	if err != nil {
		t.Fatal(err)
	}
	workDir := mustOpenWork(t, work)
	writeTestFile(t, filepath.Join(work, IndexTorrentFile), legacy.Metadata, 0o644)
	if err := writeIndexOrder(workDir, legacyOrder); err != nil {
		t.Fatal(err)
	}
	state, ok, err := readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: %v %v", ok, err)
	}
	state.IndexInfoHash = dataset.FormatDatasetID(legacy.InfoHash)
	if err := writePublishState(workDir, state); err != nil {
		t.Fatal(err)
	}

	sequence12, err := keys.NewFeedKeyStatement(id.root.StatementID(), 12, previous.StatementID(), id.feed.PublicKey(), first.HeadEntryHash)
	if err != nil {
		t.Fatal(err)
	}
	sequence12, err = sequence12.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	sequence12Path := filepath.Join(base, "statement-12.txt")
	writeTestFile(t, sequence12Path, sequence12.Encode(), 0o644)
	opts := id.options(source, work)
	opts.KeyStatementPaths = []string{sequence12Path}
	second, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("publish after legacy order: %v", err)
	}
	if second.NothingNew {
		t.Fatal("sequence 12 publish found nothing new")
	}

	// Lose both order files. The completed prefix must still reproduce the
	// advanced index identity.
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexOrderFile)); err != nil {
		t.Fatal(err)
	}
	opts = id.options(source, work)
	opts.KeyStatementPaths = nil
	result, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("recovery after legacy advance: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("recovery reported new content")
	}
	if result.IndexInfoText != second.IndexInfoText {
		t.Fatalf("recovered index info hash = %s, want %s", result.IndexInfoText, second.IndexInfoText)
	}
}

func TestCacheLossWithoutRecordedIdentityIsRefused(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	statements := testTrusteeStatementChain(t, id, 2, 10, id.statement)
	paths := []string{id.stmtPath}
	for i, statement := range statements {
		path := filepath.Join(base, fmt.Sprintf("statement-%02d.txt", i+2))
		writeTestFile(t, path, statement.Encode(), 0o644)
		paths = append(paths, path)
	}
	opts := id.options(source, work)
	opts.KeyStatementPaths = paths
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{IndexTorrentFile, IndexOrderFile, PublishStateFile} {
		if err := os.Remove(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}

	opts = id.options(source, work)
	opts.KeyStatementPaths = nil
	if _, err := Run(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "without a recorded index identity") {
		t.Fatalf("error = %v, want an ambiguous-order refusal", err)
	}
}

func TestPrefixRecoveryUsesLegacySuffixOrder(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	early := testTrusteeStatementChain(t, id, 2, 8, id.statement)
	paths := []string{id.stmtPath}
	for i, statement := range early {
		path := filepath.Join(base, fmt.Sprintf("early-%02d.txt", i+2))
		writeTestFile(t, path, statement.Encode(), 0o644)
		paths = append(paths, path)
	}
	opts := id.options(source, work)
	opts.KeyStatementPaths = paths
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	oldState := readTestPath(t, filepath.Join(work, PublishStateFile))

	sequence9 := testTrusteeStatementChain(t, id, 9, 9, early[len(early)-1])[0]
	sequence10 := testTrusteeStatementChain(t, id, 10, 10, sequence9)[0]
	sequence10Path := filepath.Join(base, "sequence-10.txt")
	writeTestFile(t, sequence10Path, sequence10.Encode(), 0o644)
	opts = id.options(source, work)
	opts.KeyStatementPaths = []string{sequence10Path}
	if _, err := Run(context.Background(), opts); err != nil {
		t.Fatalf("publish sequence 10: %v", err)
	}
	sequence9Path := filepath.Join(base, "sequence-09.txt")
	writeTestFile(t, sequence9Path, sequence9.Encode(), 0o644)
	opts = id.options(source, work)
	opts.KeyStatementPaths = []string{sequence9Path}
	third, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("publish sequence 9: %v", err)
	}

	// The surviving state names the first version. The suffix arrived as
	// sequence 10 then 9, so recovery must use the legacy suffix order
	// rather than the canonical 9,10 order.
	writeTestFile(t, filepath.Join(work, PublishStateFile), oldState, 0o644)
	for _, name := range []string{IndexTorrentFile, IndexOrderFile} {
		if err := os.Remove(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	opts = id.options(source, work)
	opts.KeyStatementPaths = nil
	result, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("recovery with legacy suffix: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("recovery reported new content")
	}
	if result.IndexInfoText != third.IndexInfoText {
		t.Fatalf("recovered index info hash = %s, want %s", result.IndexInfoText, third.IndexInfoText)
	}
}

func TestRecordForAnotherFeedDoesNotBlockRepair(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	otherRoot, err := keys.NewRootStatement(id.root.TrusteeKeys, id.root.OperatorKey, "open", bytes.Repeat([]byte{1}, keys.PolicyHashSize))
	if err != nil {
		t.Fatal(err)
	}
	otherRecord, err := feed.SignRecord(otherRoot.RootHash(), [20]byte{1}, 1, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, "dht-record.item"), otherRecord); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{IndexTorrentFile, IndexOrderFile, PublishStateFile} {
		if err := os.Remove(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}

	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("repair with another feed's record: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("repair reported new content")
	}
	if result.IndexInfoText != first.IndexInfoText {
		t.Fatalf("repaired index info hash = %s, want %s", result.IndexInfoText, first.IndexInfoText)
	}
}
