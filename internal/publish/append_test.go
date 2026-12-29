package publish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func toot39SignOperatorEntry(t *testing.T, kind index.Kind, previous, target string, key keys.Key) index.Entry {
	t.Helper()
	var entry index.Entry
	var err error
	switch kind {
	case index.KindRetire:
		entry, err = index.NewRetire(previous, target, key)
	case index.KindDelete:
		entry, err = index.NewDelete(previous, target, key)
	case index.KindVoid:
		entry, err = index.NewVoid(previous, target, key)
	default:
		t.Fatalf("unsupported test kind %s", kind)
	}
	if err != nil {
		t.Fatalf("sign %s: %v", kind, err)
	}
	return entry
}

func toot39WriteEntryFile(t *testing.T, path string, entry index.Entry) {
	t.Helper()
	data := entry.Encode()
	if len(data) == 0 {
		t.Fatal("entry has no encoding")
	}
	writeTestFile(t, path, data, 0o600)
}

func toot39ExportTestHead(t *testing.T, work, path string) index.HeadExport {
	t.Helper()
	result, err := ExportHead(ExportHeadOptions{WorkDir: work, OutPath: path, Now: testNow})
	if err != nil {
		t.Fatalf("ExportHead: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	head, err := index.ParseHeadExport(data)
	if err != nil {
		t.Fatalf("ParseHeadExport: %v", err)
	}
	if head.Head != result.Head.Head {
		t.Fatalf("exported head = %s, result head = %s", head.Head, result.Head.Head)
	}
	return head
}

func toot39SegmentBytes(t *testing.T, work string) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte)
	dir := filepath.Join(work, IndexDirectory, index.IndexSegmentsDirectory)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[entry.Name()] = data
	}
	return out
}

func toot39AssertSegmentsUnchanged(t *testing.T, work string, before map[string][]byte) {
	t.Helper()
	after := toot39SegmentBytes(t, work)
	if len(after) < len(before) {
		t.Fatalf("segments disappeared: before %d, after %d", len(before), len(after))
	}
	for name, data := range before {
		if !bytes.Equal(after[name], data) {
			t.Errorf("segment %s changed after append", name)
		}
	}
}

func toot39SnapshotWorkTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte)
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func toot39AssertWorkTreeUnchanged(t *testing.T, before map[string][]byte, root string) {
	t.Helper()
	after := toot39SnapshotWorkTree(t, root)
	if len(before) != len(after) {
		t.Fatalf("work tree file count changed: before %d, after %d", len(before), len(after))
	}
	for name, data := range before {
		if !bytes.Equal(after[name], data) {
			t.Errorf("work file %s changed", name)
		}
	}
}

func toot39DatasetStatus(t *testing.T, work string, address keys.FeedAddress, id string) index.DatasetStatus {
	t.Helper()
	verified := verifyWorkIndex(t, work, address)
	row, ok := verified.Log.State().Dataset(id)
	if !ok {
		t.Fatalf("dataset %s is not in the log state", id)
	}
	return row.Status
}

// panicSwarmClient fails the test if any swarm method is called. Embedding a
// nil Client supplies every method; a call through it panics.
type panicSwarmClient struct {
	swarm.Client
}

func TestTOOT39NoSeedAppendTouchesNoSwarm(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entry := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	entryPath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, entryPath, entry)
	if _, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryFiles: []string{entryPath},
		NoSeed:     true,
		Client:     &panicSwarmClient{},
		Now:        testNow,
	}); err != nil {
		t.Fatalf("Append with a swarm that must not be touched: %v", err)
	}
}

func TestTOOT39ExportCarriesInvalidEntry(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	verified := verifyWorkIndex(t, work, mustAddress(t, id))
	body := []byte("trumpet-entry 1\nprevious=" + verified.Log.Head + " kind=add dataset=xyz name=bad-000001 size=1 collection=bad weight=1\n")
	invalid, err := index.ParseEntry(body)
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	invalid, err = invalid.Sign(id.feed)
	if err != nil {
		t.Fatalf("sign invalid entry: %v", err)
	}
	if err := index.Append(filepath.Join(work, IndexDirectory), id.root.StatementID(), []index.Entry{invalid}, verified.KeySet); err != nil {
		t.Fatalf("append invalid entry: %v", err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	row, ok := head.Entry(invalid.Hash())
	if !ok {
		t.Fatal("handoff does not carry the invalid entry")
	}
	if row.Target != "-" {
		t.Fatalf("invalid entry row target = %q, want - so export stays usable", row.Target)
	}

	// An entry with no kind at all is also carried, with placeholders.
	verified = verifyWorkIndex(t, work, mustAddress(t, id))
	noKind, err := index.ParseEntry([]byte("trumpet-entry 1\nprevious=" + verified.Log.Head + " dataset=xyz\n"))
	if err != nil {
		t.Fatalf("ParseEntry no kind: %v", err)
	}
	noKind, err = noKind.Sign(id.feed)
	if err != nil {
		t.Fatalf("sign no-kind entry: %v", err)
	}
	if err := index.Append(filepath.Join(work, IndexDirectory), id.root.StatementID(), []index.Entry{noKind}, verified.KeySet); err != nil {
		t.Fatalf("append no-kind entry: %v", err)
	}
	head = toot39ExportTestHead(t, work, filepath.Join(base, "head2.txt"))
	row, ok = head.Entry(noKind.Hash())
	if !ok {
		t.Fatal("handoff does not carry the no-kind entry")
	}
	if row.RawKind != "-" || row.Target != "-" {
		t.Fatalf("no-kind row = %+v, want kind and target - so export stays usable", row)
	}
}

func mustAddress(t *testing.T, id testIdentity) keys.FeedAddress {
	t.Helper()
	address, err := keys.NewFeedAddress(id.root.Bytes(), id.feed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return address
}

func TestTOOT39AppendEmergencyDelete(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entry, err := index.NewDelete(head.Head, published.Datasets[0].ID, id.operator, testKey(t, 1), testKey(t, 2), testKey(t, 3))
	if err != nil {
		t.Fatalf("NewDelete: %v", err)
	}
	if !index.DeleteCoSigned(entry) {
		t.Fatal("test entry is not co-signed")
	}
	entryPath := filepath.Join(base, "emergency-delete.entry")
	toot39WriteEntryFile(t, entryPath, entry)
	if _, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{entryPath},
		NoSeed:     true,
		Now:        testNow,
	}); err != nil {
		t.Fatalf("Append emergency delete: %v", err)
	}
	verified := verifyWorkIndex(t, work, published.Address)
	row, ok := verified.Log.State().Dataset(published.Datasets[0].ID)
	if !ok || row.Status != index.StatusDeleted || !row.CoSigned {
		t.Fatalf("emergency delete row = %+v, ok=%v", row, ok)
	}
}

func TestTOOT133RootItemSyncFailureDoesNotBlockDelete(t *testing.T) {
	t.Run("item in place", func(t *testing.T) { testTOOT133Delete(t, false) })
	t.Run("item recreated", func(t *testing.T) { testTOOT133Delete(t, true) })
}

func testTOOT133Delete(t *testing.T, recreate bool) {
	t.Helper()
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	datasetID := published.Datasets[0].ID
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entryPath := filepath.Join(base, "delete.entry")
	toot39WriteEntryFile(t, entryPath, toot39SignOperatorEntry(t, index.KindDelete, head.Head, datasetID, id.operator))

	options := AppendOptions{WorkDir: work, EntryPaths: []string{entryPath}, NoSeed: true, Now: testNow}
	if recreate {
		if err := os.Remove(filepath.Join(work, rootItemFileName)); err != nil {
			t.Fatal(err)
		}
		options.FeedKeyPath = id.keyPath
	}

	// The first flush of the work directory belongs to the managed temporary
	// directory, before anything is committed. Fail every later one.
	originalSync := syncDirectory
	defer func() { syncDirectory = originalSync }()
	rootFlushes := 0
	syncDirectory = func(path string) error {
		if filepath.Base(path) == filepath.Base(work) {
			if rootFlushes++; rootFlushes > 1 {
				return fmt.Errorf("%w: injected", errDirectorySync)
			}
		}
		return originalSync(path)
	}
	var stderr bytes.Buffer
	options.Stderr = &stderr
	if _, err := Append(context.Background(), options); err != nil {
		t.Fatalf("Append delete: %v", err)
	}
	if !strings.Contains(stderr.String(), "warning: publish: sync root item") {
		t.Fatalf("no root item warning on stderr: %q", stderr.String())
	}
	item, err := feed.LoadItem(filepath.Join(work, rootItemFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := feed.VerifyRootItem(item, mustAddress(t, id)); err != nil {
		t.Fatal(err)
	}
	if got := toot39DatasetStatus(t, work, published.Address, datasetID); got != index.StatusDeleted {
		t.Fatalf("status = %s, want deleted", got)
	}
}

func toot39SeedIndex(metadataCheck func(infoHash [20]byte) error) func(context.Context, swarm.Client, []byte, [20]byte) error {
	return func(_ context.Context, _ swarm.Client, metadata []byte, infoHash [20]byte) error {
		if err := swarm.VerifyMetadata(metadata, infoHash); err != nil {
			return err
		}
		if metadataCheck != nil {
			return metadataCheck(infoHash)
		}
		return nil
	}
}

func TestTOOT39SeedTransitionsUseFinalState(t *testing.T) {
	t.Run("delete then void of that delete does not stop", func(t *testing.T) {
		base := t.TempDir()
		source := filepath.Join(base, "demo")
		work := filepath.Join(base, "work")
		makeWorkedSource(t, source)
		id := makeIdentity(t, base)
		published, err := Run(context.Background(), id.options(source, work))
		if err != nil {
			t.Fatal(err)
		}
		head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
		deleteEntry := toot39SignOperatorEntry(t, index.KindDelete, head.Head, published.Datasets[0].ID, id.operator)
		voidEntry := toot39SignOperatorEntry(t, index.KindVoid, deleteEntry.Hash(), deleteEntry.Hash(), id.operator)
		deletePath := filepath.Join(base, "delete.entry")
		voidPath := filepath.Join(base, "void.entry")
		toot39WriteEntryFile(t, deletePath, deleteEntry)
		toot39WriteEntryFile(t, voidPath, voidEntry)
		client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
		defer client.Close()
		result, err := Append(context.Background(), AppendOptions{
			WorkDir:     work,
			EntryPaths:  []string{deletePath, voidPath},
			NoSeed:      false,
			Client:      client,
			SeedIndex:   toot39SeedIndex(nil),
			FeedKeyPath: id.keyPath,
			Now:         testNow,
		})
		if err != nil {
			t.Fatalf("Append: %v", err)
		}
		if len(result.SeedStops) != 0 {
			t.Fatalf("delete cancelled in the same batch stopped seeding: %+v", result.SeedStops)
		}
		if len(result.Deleted) != 1 || result.Deleted[0].SeedingStopped {
			t.Fatalf("delete entry recorded a stop: %+v", result.Deleted)
		}
		if got := toot39DatasetStatus(t, work, published.Address, published.Datasets[0].ID); got != index.StatusListed {
			t.Fatalf("status = %s, want listed", got)
		}
	})

	t.Run("void of an operative add stops", func(t *testing.T) {
		base := t.TempDir()
		source := filepath.Join(base, "demo")
		work := filepath.Join(base, "work")
		makeWorkedSource(t, source)
		id := makeIdentity(t, base)
		published, err := Run(context.Background(), id.options(source, work))
		if err != nil {
			t.Fatal(err)
		}
		head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
		targetID := published.Datasets[0].ID
		addHash := ""
		for _, row := range head.EntryList {
			if row.Kind == index.KindAdd && row.DatasetID == targetID {
				addHash = row.Hash
				break
			}
		}
		if addHash == "" {
			t.Fatal("head has no add row for the dataset")
		}
		voidEntry := toot39SignOperatorEntry(t, index.KindVoid, head.Head, addHash, id.operator)
		voidPath := filepath.Join(base, "void-add.entry")
		toot39WriteEntryFile(t, voidPath, voidEntry)
		fakeSwarm := swarm.NewFakeSwarm()
		client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
		defer client.Close()
		if _, err := client.SeedNamed(context.Background(), filepath.Join(work, "datasets", targetID), published.Datasets[0].Name, swarm.DefaultPieceLength); err != nil {
			t.Fatalf("SeedNamed: %v", err)
		}
		result, err := Append(context.Background(), AppendOptions{
			WorkDir:     work,
			EntryPaths:  []string{voidPath},
			NoSeed:      false,
			Client:      client,
			SeedIndex:   toot39SeedIndex(nil),
			FeedKeyPath: id.keyPath,
			Now:         testNow,
		})
		if err != nil {
			t.Fatalf("Append: %v", err)
		}
		if len(result.SeedStops) != 1 || !result.SeedStops[0].SeedingStopped {
			t.Fatalf("voided add did not stop seeding: %+v", result.SeedStops)
		}
		if got := toot39DatasetStatus(t, work, published.Address, targetID); got != index.StatusVoided {
			t.Fatalf("status = %s, want voided", got)
		}
	})
}

func TestTOOT39WorkDirLockBlocksExport(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	opened, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.Lock(); err != nil {
		t.Fatal(err)
	}
	_, err = ExportHead(ExportHeadOptions{WorkDir: work, OutPath: filepath.Join(base, "locked-head.txt"), Now: testNow})
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("ExportHead while locked error = %v, want lock error", err)
	}
	if err := opened.Unlock(); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportHead(ExportHeadOptions{WorkDir: work, OutPath: filepath.Join(base, "unlocked-head.txt"), Now: testNow}); err != nil {
		t.Fatalf("ExportHead after unlock: %v", err)
	}
}

func TestTOOT39FailedExportReleasesWorkDirLock(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(work, IndexDirectory, index.IndexRootFile)
	rootBytes, err := os.ReadFile(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootPath, []byte("corrupt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportHead(ExportHeadOptions{WorkDir: work, OutPath: filepath.Join(base, "bad-head.txt"), Now: testNow}); err == nil {
		t.Fatal("ExportHead with a corrupt index succeeded")
	}
	if err := os.WriteFile(rootPath, rootBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportHead(ExportHeadOptions{WorkDir: work, OutPath: filepath.Join(base, "good-head.txt"), Now: testNow}); err != nil {
		t.Fatalf("ExportHead after a failed verification did not release the lock: %v", err)
	}
}

func TestExportHeadWithUnreadablePublishState(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, FeedAddressFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(work, PublishStateFile), 0o755); err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	if head.Feed != id.root.StatementID() {
		t.Fatalf("head feed = %s, want %s", head.Feed, id.root.StatementID())
	}
}

func TestExportHeadWithoutAddressCopies(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{PublishStateFile, FeedAddressFile} {
		if err := os.Remove(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	if head.Feed != id.root.StatementID() {
		t.Fatalf("head feed = %s, want %s", head.Feed, id.root.StatementID())
	}
}

func TestAppendAfterPublishStateLossKeepsFeedAddress(t *testing.T) {
	id, _, work, _, wantAddress := makeRotatedPublish(t)
	writeTestFile(t, filepath.Join(work, PublishStateFile), []byte("damaged\n"), 0o644)

	// Export and append both read the durable address copy when the state
	// is unusable.
	head := toot39ExportTestHead(t, work, filepath.Join(t.TempDir(), "head.txt"))
	verified := verifyWorkIndex(t, work, mustAddress(t, id))
	listed := verified.Log.State().Listed()
	if len(listed) == 0 {
		t.Fatal("no listed dataset to retire")
	}
	entry := toot39SignOperatorEntry(t, index.KindRetire, head.Head, listed[0].DatasetID, id.operator)
	entryPath := filepath.Join(t.TempDir(), "retire.entry")
	toot39WriteEntryFile(t, entryPath, entry)
	if _, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{entryPath},
		NoSeed:     true,
		Now:        testNow,
	}); err != nil {
		t.Fatalf("append with damaged state: %v", err)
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

func TestTOOT39ExportIgnoresWrongFeedPublishState(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	otherPolicy := sha256.Sum256([]byte("another feed's policy"))
	otherRoot, err := keys.NewRootStatement(id.root.TrusteeKeys, id.operator.PublicKey(), "open", otherPolicy[:])
	if err != nil {
		t.Fatal(err)
	}
	otherAddress, err := keys.NewFeedAddress(otherRoot.Bytes(), id.feed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	otherText, err := otherAddress.Text()
	if err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            otherText,
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      published.IndexInfoText,
		NextRecordSequence: 1,
	}); err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	if head.Feed != id.root.StatementID() {
		t.Fatalf("head feed = %s, want %s", head.Feed, id.root.StatementID())
	}
}

func TestTOOT39ExportSignAppendRetireDeleteAndVoid(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(published.Datasets) < 3 {
		t.Fatalf("only %d datasets", len(published.Datasets))
	}
	retireID := published.Datasets[0].ID
	deleteID := published.Datasets[1].ID

	headPath := filepath.Join(base, "head.txt")
	head := toot39ExportTestHead(t, work, headPath)
	if head.Feed != id.root.StatementID() {
		t.Fatalf("head feed = %s, want %s", head.Feed, id.root.StatementID())
	}
	if head.Entries == 0 || head.NextSegment < 2 {
		t.Fatalf("head entries=%d next-segment=%d", head.Entries, head.NextSegment)
	}
	if _, ok := head.Dataset(retireID); !ok {
		t.Fatalf("head has no dataset %s", retireID)
	}
	oldSegments := toot39SegmentBytes(t, work)

	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, retireID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	appended, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{retirePath},
		NoSeed:     true,
		Now:        testNow,
	})
	if err != nil {
		t.Fatalf("Append retire: %v", err)
	}
	if got := toot39DatasetStatus(t, work, published.Address, retireID); got != index.StatusRetired {
		t.Fatalf("status after retire = %s, want retired", got)
	}
	if appended.SegmentsAdded != 1 {
		t.Fatalf("segments added = %d, want 1", appended.SegmentsAdded)
	}
	toot39AssertSegmentsUnchanged(t, work, oldSegments)

	head = toot39ExportTestHead(t, work, filepath.Join(base, "head2.txt"))
	delete := toot39SignOperatorEntry(t, index.KindDelete, head.Head, deleteID, id.operator)
	deletePath := filepath.Join(base, "delete.entry")
	toot39WriteEntryFile(t, deletePath, delete)
	if _, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{deletePath},
		NoSeed:     true,
		Now:        testNow,
	}); err != nil {
		t.Fatalf("Append delete: %v", err)
	}
	if got := toot39DatasetStatus(t, work, published.Address, deleteID); got != index.StatusDeleted {
		t.Fatalf("status after delete = %s, want deleted", got)
	}
	if _, err := os.Stat(filepath.Join(work, "datasets", deleteID)); err != nil {
		t.Fatalf("delete erased the archive's dataset directory: %v", err)
	}
	toot39AssertSegmentsUnchanged(t, work, oldSegments)

	// A feed key can append junk; the operator can void it, but the junk
	// stays in the log.
	verified := verifyWorkIndex(t, work, published.Address)
	junkID := strings.Repeat("ab", 20)
	junk, err := index.NewAdd(verified.Log.Head, junkID, "junk-000001", 123, "junk", 1, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.Append(filepath.Join(work, IndexDirectory), id.root.StatementID(), []index.Entry{junk}, verified.KeySet); err != nil {
		t.Fatalf("append junk add: %v", err)
	}
	verified = verifyWorkIndex(t, work, published.Address)
	junkHash := junk.Hash()
	found := false
	for _, entry := range verified.Log.Entries {
		if entry.Hash() == junkHash {
			found = true
		}
	}
	if !found {
		t.Fatal("junk add is not in the log")
	}
	if got := toot39DatasetStatus(t, work, published.Address, junkID); got != index.StatusListed {
		t.Fatalf("junk status before void = %s, want listed", got)
	}

	head = toot39ExportTestHead(t, work, filepath.Join(base, "head3.txt"))
	if _, ok := head.Entry(junkHash); !ok {
		t.Fatal("head handoff does not list the junk entry")
	}
	void := toot39SignOperatorEntry(t, index.KindVoid, head.Head, junkHash, id.operator)
	voidPath := filepath.Join(base, "void.entry")
	toot39WriteEntryFile(t, voidPath, void)
	if _, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{voidPath},
		NoSeed:     true,
		Now:        testNow,
	}); err != nil {
		t.Fatalf("Append void: %v", err)
	}
	verified = verifyWorkIndex(t, work, published.Address)
	found = false
	for _, entry := range verified.Log.Entries {
		if entry.Hash() == junkHash {
			found = true
		}
	}
	if !found {
		t.Fatal("void did not leave the junk add in the log")
	}
	row, ok := verified.Log.State().Dataset(junkID)
	if !ok {
		t.Fatal("voided junk dataset is not in the log state")
	}
	if row.Status != index.StatusVoided {
		t.Fatalf("junk status after void = %s, want voided", row.Status)
	}
	toot39AssertSegmentsUnchanged(t, work, oldSegments)
}

func TestTOOT39AppendRefusesStaleHeadWithoutWriting(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	first := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	firstPath := filepath.Join(base, "first.entry")
	toot39WriteEntryFile(t, firstPath, first)
	if _, err := Append(context.Background(), AppendOptions{WorkDir: work, EntryPaths: []string{firstPath}, NoSeed: true, Now: testNow}); err != nil {
		t.Fatal(err)
	}

	stale := toot39SignOperatorEntry(t, index.KindDelete, head.Head, published.Datasets[1].ID, id.operator)
	stalePath := filepath.Join(base, "stale.entry")
	toot39WriteEntryFile(t, stalePath, stale)
	before := toot39SnapshotWorkTree(t, work)
	_, err = Append(context.Background(), AppendOptions{WorkDir: work, EntryPaths: []string{stalePath}, NoSeed: true, Now: testNow})
	if !errors.Is(err, ErrAppendStaleHead) {
		t.Fatalf("stale append error = %v, want ErrAppendStaleHead", err)
	}
	if !strings.Contains(err.Error(), "export again") || !strings.Contains(err.Error(), "re-sign") {
		t.Fatalf("stale error does not tell the operator to export and sign again: %v", err)
	}
	toot39AssertWorkTreeUnchanged(t, before, work)
}

func TestTOOT39AppendRefusesWrongKeyAndUnknownTargets(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))

	wrong := toot39SignOperatorEntry(t, index.KindDelete, head.Head, published.Datasets[0].ID, id.feed)
	wrongPath := filepath.Join(base, "wrong.entry")
	toot39WriteEntryFile(t, wrongPath, wrong)
	before := toot39SnapshotWorkTree(t, work)
	_, err = Append(context.Background(), AppendOptions{WorkDir: work, EntryPaths: []string{wrongPath}, NoSeed: true, Now: testNow})
	if err == nil || !strings.Contains(err.Error(), "current operator key") {
		t.Fatalf("wrong-key append error = %v", err)
	}
	toot39AssertWorkTreeUnchanged(t, before, work)

	unknownDataset := toot39SignOperatorEntry(t, index.KindRetire, head.Head, strings.Repeat("0", 40), id.operator)
	unknownDatasetPath := filepath.Join(base, "unknown-dataset.entry")
	toot39WriteEntryFile(t, unknownDatasetPath, unknownDataset)
	_, err = Append(context.Background(), AppendOptions{WorkDir: work, EntryPaths: []string{unknownDatasetPath}, NoSeed: true, Now: testNow})
	if err == nil || !strings.Contains(err.Error(), "unknown dataset") {
		t.Fatalf("unknown dataset error = %v", err)
	}

	unknownEntry := toot39SignOperatorEntry(t, index.KindVoid, head.Head, strings.Repeat("a", 52), id.operator)
	unknownEntryPath := filepath.Join(base, "unknown-entry.entry")
	toot39WriteEntryFile(t, unknownEntryPath, unknownEntry)
	_, err = Append(context.Background(), AppendOptions{WorkDir: work, EntryPaths: []string{unknownEntryPath}, NoSeed: true, Now: testNow})
	if err == nil || !strings.Contains(err.Error(), "unknown entry") {
		t.Fatalf("unknown entry error = %v", err)
	}
	toot39AssertWorkTreeUnchanged(t, before, work)
}

func TestTOOT39AppendTwoChainedEntriesInOneBatch(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	first := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	second := toot39SignOperatorEntry(t, index.KindDelete, first.Hash(), published.Datasets[1].ID, id.operator)
	third := toot39SignOperatorEntry(t, index.KindVoid, second.Hash(), first.Hash(), id.operator)
	firstPath := filepath.Join(base, "first.entry")
	secondPath := filepath.Join(base, "second.entry")
	thirdPath := filepath.Join(base, "third.entry")
	toot39WriteEntryFile(t, firstPath, first)
	toot39WriteEntryFile(t, secondPath, second)
	toot39WriteEntryFile(t, thirdPath, third)

	oldSegments := toot39SegmentBytes(t, work)
	result, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{firstPath, secondPath, thirdPath},
		NoSeed:     true,
		Now:        testNow,
	})
	if err != nil {
		t.Fatalf("Append chained batch: %v", err)
	}
	if len(result.Entries) != 3 {
		t.Fatalf("appended %d entries, want 3", len(result.Entries))
	}
	if got := toot39DatasetStatus(t, work, published.Address, published.Datasets[0].ID); got != index.StatusListed {
		t.Fatalf("first status = %s, want listed after its retire is voided", got)
	}
	if got := toot39DatasetStatus(t, work, published.Address, published.Datasets[1].ID); got != index.StatusDeleted {
		t.Fatalf("second status = %s, want deleted", got)
	}
	toot39AssertSegmentsUnchanged(t, work, oldSegments)
	verified := verifyWorkIndex(t, work, published.Address)
	if len(verified.Log.Segments) != len(oldSegments)+1 {
		t.Fatalf("segments = %d, want %d", len(verified.Log.Segments), len(oldSegments)+1)
	}
	if verified.Log.Head != third.Hash() {
		t.Fatalf("head = %s, want %s", verified.Log.Head, third.Hash())
	}
}

func TestTOOT39AppendOnlineStopsSeedingAndPutsRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	deleteID := published.Datasets[0].ID
	delete := toot39SignOperatorEntry(t, index.KindDelete, head.Head, deleteID, id.operator)
	deletePath := filepath.Join(base, "delete.entry")
	toot39WriteEntryFile(t, deletePath, delete)

	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	datasetDir := filepath.Join(work, "datasets", deleteID)
	if _, err := client.SeedNamed(context.Background(), datasetDir, published.Datasets[0].Name, swarm.DefaultPieceLength); err != nil {
		t.Fatalf("SeedNamed: %v", err)
	}

	var seededHash [20]byte
	result, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{deletePath},
		NoSeed:     false,
		Client:     client,
		SeedIndex: toot39SeedIndex(func(infoHash [20]byte) error {
			seededHash = infoHash
			return nil
		}),
		FeedKeyPath: id.keyPath,
		Now:         testNow,
	})
	if err != nil {
		t.Fatalf("Append online: %v", err)
	}
	if !result.RecordPut {
		t.Fatal("online append did not put the DHT record")
	}
	if seededHash != result.IndexInfoHash {
		t.Fatalf("seeded index info hash = %x, want %x", seededHash, result.IndexInfoHash)
	}
	if len(result.Deleted) != 1 || !result.Deleted[0].SeedingStopped {
		t.Fatalf("delete did not stop seeding: %+v", result.Deleted)
	}
	if _, err := os.Stat(filepath.Join(work, "datasets", deleteID)); err != nil {
		t.Fatalf("delete erased the dataset directory: %v", err)
	}
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found {
		t.Fatalf("GetRecord: found=%v err=%v", found, err)
	}
	if record.IndexInfoHash != result.IndexInfoHash {
		t.Fatalf("record points at %x, want %x", record.IndexInfoHash, result.IndexInfoHash)
	}
	if record.Sequence() != result.RecordSequence {
		t.Fatalf("record sequence = %d, want %d", record.Sequence(), result.RecordSequence)
	}
}

func TestTOOT132OnlineAppendWithoutSeederWritesNothing(t *testing.T) {
	id, _, work, published := publishForOnlineTest(t)
	base := filepath.Dir(work)
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entryPath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, entryPath, toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator))
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	before := toot39SnapshotWorkTree(t, work)

	options := AppendOptions{WorkDir: work, EntryPaths: []string{entryPath}, FeedKeyPath: id.keyPath, Now: testNow}
	noClient, noSeedIndex := options, options
	noClient.SeedIndex = toot39SeedIndex(nil)
	noSeedIndex.Client = client
	for name, options := range map[string]AppendOptions{"no client": noClient, "no SeedIndex": noSeedIndex} {
		if _, err := Append(context.Background(), options); !errors.Is(err, ErrAppendOnlinePending) {
			t.Errorf("%s: Append error = %v, want ErrAppendOnlinePending", name, err)
		}
		toot39AssertWorkTreeUnchanged(t, before, work)
	}
}

// failThenCancelClient fails its first dataset stop or seed and cancels the
// run at the same moment, as an interrupt during a failing pass would.
type failThenCancelClient struct {
	*swarm.FakeClient
	cancel  context.CancelFunc
	failure error
}

func (c *failThenCancelClient) StopSeeding([20]byte) error {
	c.cancel()
	return c.failure
}

func (c *failThenCancelClient) SeedTorrent(context.Context, []byte, string) (swarm.Torrent, error) {
	c.cancel()
	return swarm.Torrent{}, c.failure
}

func TestTOOT132InterruptDoesNotHideDatasetError(t *testing.T) {
	for _, kind := range []index.Kind{index.KindRetire, index.KindDelete} {
		t.Run(string(kind), func(t *testing.T) {
			id, source, work, _ := publishForOnlineTest(t)
			writeTestFile(t, filepath.Join(source, "new.txt"), bytes.Repeat([]byte("N"), 300), 0o644)
			if _, err := Run(context.Background(), id.options(source, work)); err != nil {
				t.Fatal(err)
			}
			base := filepath.Dir(work)
			head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
			if len(head.Datasets) < 2 {
				t.Fatalf("the test needs two datasets, got %d", len(head.Datasets))
			}
			// A retire leaves every dataset to seed; a delete of each one
			// leaves every dataset to stop.
			var paths []string
			previous := head.Head
			for _, target := range head.Datasets {
				entry := toot39SignOperatorEntry(t, kind, previous, target.DatasetID, id.operator)
				path := filepath.Join(base, target.DatasetID+".entry")
				toot39WriteEntryFile(t, path, entry)
				paths = append(paths, path)
				previous = entry.Hash()
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			failure := errors.New("disk error")
			client := &failThenCancelClient{
				FakeClient: swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work}),
				cancel:     cancel,
				failure:    failure,
			}
			defer client.Close()
			result, err := Append(ctx, AppendOptions{
				WorkDir:     work,
				EntryPaths:  paths,
				Client:      client,
				SeedIndex:   toot39SeedIndex(nil),
				FeedKeyPath: id.keyPath,
				Now:         testNow,
			})
			if !errors.Is(err, failure) || errors.Is(err, context.Canceled) {
				t.Fatalf("Append error = %v, want only the dataset error", err)
			}
			if !result.SeedErrors {
				t.Fatal("SeedErrors is not set after an interrupted dataset pass")
			}
		})
	}
}
