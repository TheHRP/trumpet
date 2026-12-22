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
