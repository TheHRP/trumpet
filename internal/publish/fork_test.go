package publish

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func forkCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// makeForkIdentity makes a fork's own keys and files, for the old feed whose
// index is in oldIndex.
func makeForkIdentity(t *testing.T, dir, oldIndex, cutoff string) testIdentity {
	t.Helper()
	adoption, err := index.Adopt(oldIndex, cutoff, testNow)
	forkCheck(t, err)
	policy := []byte("The fork carries public-domain works only.\n")
	hash := sha256.Sum256(policy)
	id := testIdentity{
		policy: policy, feed: testKey(t, 27), operator: testKey(t, 26),
		rootPath: filepath.Join(dir, "root.txt"), policyPath: filepath.Join(dir, "policy.txt"),
		keyPath: filepath.Join(dir, "feed.key"), stmtPath: filepath.Join(dir, "statement.txt"),
	}
	trustees := []ed25519.PublicKey{testKey(t, 21).PublicKey(), testKey(t, 22).PublicKey(), testKey(t, 23).PublicKey()}
	id.root, err = keys.NewForkRootStatement(trustees, id.operator.PublicKey(), "open", hash[:], adoption.Names)
	forkCheck(t, err)
	id.rootBytes = id.root.Bytes()
	statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 1, id.root.StatementID(), id.feed.PublicKey())
	forkCheck(t, err)
	id.statement, err = statement.AddSignatureChecked(id.operator)
	forkCheck(t, err)
	writeTestFile(t, id.rootPath, id.rootBytes, 0o644)
	writeTestFile(t, id.policyPath, policy, 0o644)
	writeTestFile(t, id.stmtPath, id.statement.Encode(), 0o644)
	forkCheck(t, id.feed.Save(id.keyPath))
	return id
}

func (id testIdentity) forkOptions(oldIndex, work string) ForkOptions {
	return ForkOptions{
		OldIndexDir: oldIndex, WorkDir: work, FeedKeyPath: id.keyPath, RootPath: id.rootPath,
		PolicyPath: id.policyPath, KeyStatementPaths: []string{id.stmtPath}, Now: testNow,
	}
}

// publishOldFeed publishes a feed and appends a delete of its first dataset. It
// returns the feed's index directory, the head before the delete, and the ID.
func publishOldFeed(t *testing.T, base string) (oldIndex, cutoff, deleted string) {
	t.Helper()
	source, work := filepath.Join(base, "demo"), filepath.Join(base, "old-work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	forkCheck(t, err)
	deleted = published.Datasets[0].ID
	path := filepath.Join(base, "delete.entry")
	toot39WriteEntryFile(t, path, toot39SignOperatorEntry(t, index.KindDelete, published.HeadEntryHash, deleted, id.operator))
	_, err = Append(context.Background(), AppendOptions{WorkDir: work, EntryPaths: []string{path}, NoSeed: true, Now: testNow})
	forkCheck(t, err)
	return filepath.Join(work, IndexDirectory), published.HeadEntryHash, deleted
}

func TestForkStartsAWorkDirectoryThatPublishesLikeAnyOther(t *testing.T) {
	base := t.TempDir()
	oldIndex, cutoff, deleted := publishOldFeed(t, base)
	id := makeForkIdentity(t, filepath.Join(base, "fork"), oldIndex, cutoff)
	oldTree := toot39SnapshotWorkTree(t, filepath.Dir(oldIndex))
	work := filepath.Join(base, "fork-work")

	result, err := Fork(context.Background(), id.forkOptions(oldIndex, work))
	forkCheck(t, err)
	toot39AssertWorkTreeUnchanged(t, oldTree, filepath.Dir(oldIndex))
	if len(result.Left) != 1 || result.Left[0].Entry.Kind != index.KindDelete || result.Left[0].Entry.DatasetID != deleted {
		t.Fatalf("left out = %+v, want the old delete", result.Left)
	}
	verified := verifyWorkIndex(t, work, result.Address)
	if verified.Head != cutoff || result.Adopted != len(verified.Entries) {
		t.Fatalf("head = %s, adopted = %d", verified.Head, result.Adopted)
	}
	if row, _ := verified.Log.State().Dataset(deleted); row.Status != index.StatusListed {
		t.Fatalf("the dataset deleted after the cutoff is %s in the fork", row.Status)
	}
	carried := toot39SegmentBytes(t, work)
	for name, data := range carried {
		old, err := os.ReadFile(filepath.Join(oldIndex, index.IndexSegmentsDirectory, name))
		if err != nil || !bytes.Equal(old, data) {
			t.Fatalf("segment %s is not the old feed's: %v", name, err)
		}
	}

	// A later publish adds the fork's own entries after the adopted ones.
	// The adopted collection needs its datasets' folders first.
	oldSource := filepath.Join(base, "demo")
	writeTestFile(t, filepath.Join(oldSource, "late.txt"), []byte("late\n"), 0o644)
	if _, err := Run(context.Background(), id.options(oldSource, work)); err == nil || !strings.Contains(err.Error(), "put the dataset's folder there") {
		t.Fatalf("publish into an adopted collection without its datasets: %v", err)
	}
	forkCheck(t, copyTree(filepath.Join(filepath.Dir(oldIndex), "datasets"), filepath.Join(work, "datasets")))
	late, err := Run(context.Background(), id.options(oldSource, work))
	forkCheck(t, err)
	if len(late.Datasets) != 2 || late.Datasets[0].Size > 200 {
		t.Fatalf("datasets = %+v, want one with only the new file, and its catalog", late.Datasets)
	}
	source := filepath.Join(base, "more")
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new\n"), 0o644)
	options := id.options(source, work)
	options.Collection = "more"
	added, err := Run(context.Background(), options)
	forkCheck(t, err)
	if added.FirstRun || len(added.Datasets) != 2 {
		t.Fatalf("later publish = %+v", added)
	}
	// The fork's operator issues the old delete again.
	path := filepath.Join(base, "again.entry")
	toot39WriteEntryFile(t, path, toot39SignOperatorEntry(t, index.KindDelete, added.HeadEntryHash, deleted, id.operator))
	appended, err := Append(context.Background(), AppendOptions{WorkDir: work, EntryPaths: []string{path}, NoSeed: true, Now: testNow})
	forkCheck(t, err)
	toot39AssertSegmentsUnchanged(t, work, carried)
	verified = verifyWorkIndex(t, work, result.Address)
	if row, _ := verified.Log.State().Dataset(deleted); row.Status != index.StatusDeleted || len(verified.Ignored) != 0 {
		t.Fatalf("dataset = %+v, ignored = %v", row, verified.Ignored)
	}

	// A lost torrent and order file are rebuilt with the same identity.
	forkCheck(t, os.Remove(filepath.Join(work, IndexTorrentFile)))
	forkCheck(t, os.Remove(filepath.Join(work, "index-order")))
	repaired, err := Run(context.Background(), options)
	forkCheck(t, err)
	if !repaired.NothingNew || repaired.IndexInfoText != appended.IndexInfoText {
		t.Fatalf("repaired index = %s, want %s", repaired.IndexInfoText, appended.IndexInfoText)
	}

	// The online half serves the fork under its own address only.
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.IndexInfoHash != repaired.IndexInfoHash {
		t.Fatalf("record = %+v, found %v, %v", record, found, err)
	}
}

func TestForkRefusals(t *testing.T) {
	base := t.TempDir()
	oldIndex, cutoff, _ := publishOldFeed(t, base)
	id := makeForkIdentity(t, filepath.Join(base, "fork"), oldIndex, cutoff)
	fork := func(change func(*ForkOptions)) error {
		options := id.forkOptions(oldIndex, filepath.Join(base, "fork-work"))
		change(&options)
		_, err := Fork(context.Background(), options)
		return err
	}
	wrong := func(names keys.Adoption) func(*ForkOptions) {
		return func(options *ForkOptions) {
			root, err := keys.NewForkRootStatement(id.root.TrusteeKeys, id.root.OperatorKey, "open", id.root.PolicyHash, names)
			forkCheck(t, err)
			options.RootPath = filepath.Join(t.TempDir(), "root.txt")
			writeTestFile(t, options.RootPath, root.Bytes(), 0o644)
		}
	}
	other := id.root.StatementID()
	otherCutoff, otherFeed := id.root.Adoption, id.root.Adoption
	otherCutoff.Cutoff, otherFeed.Feed = other, other
	if err := fork(wrong(otherCutoff)); !errors.Is(err, index.ErrCutoffNotInLog) {
		t.Errorf("unknown cutoff: %v", err)
	}
	if err := fork(wrong(otherFeed)); !errors.Is(err, index.ErrAdoption) {
		t.Errorf("another feed's index: %v", err)
	}
	if err := fork(func(options *ForkOptions) {
		options.RootPath = filepath.Join(base, "root.txt")
		options.PolicyPath = filepath.Join(base, "policy.txt")
	}); err == nil || !strings.Contains(err.Error(), "does not name an old feed") {
		t.Errorf("a root that is not a fork's: %v", err)
	}
	if err := fork(func(options *ForkOptions) { options.WorkDir = filepath.Join(oldIndex, "work") }); err == nil || !strings.Contains(err.Error(), "inside the old index") {
		t.Errorf("work directory inside the old index: %v", err)
	}
	if err := fork(func(options *ForkOptions) { options.WorkDir = filepath.Dir(oldIndex) }); err == nil || !strings.Contains(err.Error(), "already holds a feed") {
		t.Errorf("the old feed's own work directory: %v", err)
	}
	// An ordinary first publish cannot start a fork without the old log.
	source := filepath.Join(base, "demo")
	if _, err := Run(context.Background(), id.options(source, filepath.Join(base, "plain"))); err == nil || !strings.Contains(err.Error(), "publish --fork") {
		t.Errorf("a first publish with a fork's root: %v", err)
	}
	// Nothing above blocks the right command, and neither does what a crash
	// during the first version leaves.
	interrupted, err := OpenWorkDir(filepath.Join(base, "fork-work"), true)
	forkCheck(t, err)
	_, err = interrupted.ManagedTempDir()
	forkCheck(t, err)
	if err := fork(func(*ForkOptions) {}); err != nil {
		t.Error(err)
	}
}
