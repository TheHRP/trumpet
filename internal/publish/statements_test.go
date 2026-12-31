package publish

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// testFreeze is a freeze of the operator key by the trustees whose seeds are
// given. It hangs from previous.
func testFreeze(t *testing.T, id testIdentity, sequence uint64, previous string, seeds ...byte) keys.Statement {
	t.Helper()
	statement, err := keys.NewFreezeStatement(id.root.StatementID(), sequence, previous, nil, "", id.operator.PublicKey(), id.root.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range seeds {
		statement = statement.AddSignature(testKey(t, seed))
	}
	return statement
}

// saveTestItem writes the item of one trustee, with only that trustee's line
// when alone is set.
func saveTestItem(t *testing.T, dir string, statement keys.Statement, seed byte, transport int64, alone bool) string {
	t.Helper()
	if alone {
		statement.Signatures = nil
		statement = statement.AddSignature(testKey(t, seed))
	}
	item, err := feed.SignStatementItem(statement, testKey(t, seed), transport)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.Join([]string{statement.StatementID(), testKey(t, seed).PublicKeyText()}, "-")+statementItemSuffix)
	writeTestFile(t, path, nil, 0o600)
	if err := feed.SaveItem(path, item); err != nil {
		t.Fatal(err)
	}
	return path
}

func indexStatementIDs(t *testing.T, work string, id testIdentity) (ids []string) {
	t.Helper()
	verified := verifyWorkIndex(t, work, idAddress(t, id))
	for _, statement := range verified.KeyStatements {
		ids = append(ids, statement.StatementID())
	}
	if !bytes.Equal(verified.KeySet.FeedKey, id.feed.PublicKey()) {
		t.Fatal("the feed key changed")
	}
	return ids
}

// torrentOrder returns the files of the index torrent, which must match the
// index directory.
func torrentOrder(t *testing.T, work string) []string {
	t.Helper()
	info, err := swarm.ReadMetadata(readTestPath(t, filepath.Join(work, IndexTorrentFile)))
	if err != nil {
		t.Fatal(err)
	}
	if err := index.ValidateDirectoryFileOrderContents(filepath.Join(work, IndexDirectory), info.Files); err != nil {
		t.Fatalf("index torrent order: %v", err)
	}
	return info.Files
}

// The next version of the index gets every statement that the work directory
// holds, once it has enough signatures, and the earlier versions keep their
// place in the torrent.
func TestNextIndexVersionCarriesHeldStatements(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	items := filepath.Join(work, statementItemsDir)
	publish := func() (Result, string) {
		t.Helper()
		var stderr bytes.Buffer
		options := id.options(source, work)
		options.Stderr = &stderr
		result, err := Run(context.Background(), options)
		if err != nil {
			t.Fatalf("Run: %v\n%s", err, stderr.String())
		}
		return result, stderr.String()
	}

	// Each trustee signed alone. Two are too few.
	freeze := testFreeze(t, id, 2, id.statement.StatementID(), 1, 2, 3)
	saveTestItem(t, items, freeze, 1, 5, true)
	saveTestItem(t, items, freeze, 2, 5, true)
	if result, stderr := publish(); !result.NothingNew || !strings.Contains(stderr, "freeze: 2 trustee signatures, need 3") {
		t.Fatalf("a freeze with two signatures: nothing new = %v\n%s", result.NothingNew, stderr)
	}
	saveTestItem(t, items, freeze, 3, 5, true)
	before := torrentOrder(t, work)
	if result, _ := publish(); result.NothingNew || result.NewStatements != 1 {
		t.Fatalf("a freeze with three signatures: %+v", result)
	}
	if !slices.Contains(indexStatementIDs(t, work, id), freeze.StatementID()) {
		t.Fatal("the index does not carry the freeze")
	}
	after := torrentOrder(t, work)
	if !slices.Equal(after[:len(before)], before) {
		t.Fatalf("the earlier version moved in the torrent: %q then %q", before, after)
	}
	if result, stderr := publish(); !result.NothingNew || stderr != "" {
		t.Fatalf("a carried freeze is new again: %+v\n%s", result, stderr)
	}

	// Two statements for one place in key history wait. One alone goes in.
	replacement := testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]
	rival, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), testKey(t, 60).PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	immediate, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 3, replacement.StatementID(), testKey(t, 61).PublicKey(), keys.ActivationImmediate)
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []byte{1, 2, 3} {
		rival, immediate = rival.AddSignature(testKey(t, seed)), immediate.AddSignature(testKey(t, seed))
	}
	// This one names the same parent, but its sequence does not follow it, so
	// it is no rival.
	misplaced, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 4, id.statement.StatementID(), testKey(t, 62).PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []byte{1, 2, 3} {
		misplaced = misplaced.AddSignature(testKey(t, seed))
	}
	saveTestItem(t, items, misplaced, 2, 6, false)
	saveTestItem(t, items, replacement, 1, 6, false)
	path := saveTestItem(t, items, rival, 1, 6, false)
	if result, stderr := publish(); !result.NothingNew || strings.Count(stderr, "not the one statement") != 3 {
		t.Fatalf("two rivals: nothing new = %v\n%s", result.NothingNew, stderr)
	}
	writeTestFile(t, path, readTestPath(t, saveTestItem(t, items, immediate, 1, 7, false)), 0o600)
	result, stderr := publish()
	if ids := indexStatementIDs(t, work, id); result.NewStatements != 1 || !slices.Contains(ids, replacement.StatementID()) ||
		!strings.Contains(stderr, "3 trustee signatures, need 4 for activation immediate") {
		t.Fatalf("one replacement and an immediate one with three signatures: %+v, index has %q\n%s", result, ids, stderr)
	}
}

// A takedown takes the held statements along. The freeze has a lower sequence
// than a statement of an earlier version, so only the recorded order puts it
// into the new version.
func TestAppendCarriesHeldStatements(t *testing.T) {
	id, source, work, published := publishForOnlineTest(t)
	base := filepath.Dir(source)
	options := id.options(source, work)
	for i, replacement := range testTrusteeStatementChain(t, id, 2, 3, id.statement) {
		path := filepath.Join(base, fmt.Sprintf("replacement-%d.txt", i))
		writeTestFile(t, path, replacement.Encode(), 0o644)
		options.KeyStatementPaths = append(options.KeyStatementPaths, path)
	}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	before := torrentOrder(t, work)

	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entryPath := filepath.Join(base, "retire.entry")
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	toot39WriteEntryFile(t, entryPath, retire)
	// Its cutoff is the new entry, which therefore still counts.
	freeze, err := keys.NewFreezeStatement(id.root.StatementID(), 2, id.statement.StatementID(), nil, "", id.operator.PublicKey(), retire.Hash())
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []byte{1, 2, 3} {
		freeze = freeze.AddSignature(testKey(t, seed))
	}
	saveTestItem(t, work, freeze, 1, 5, false)
	var stderr bytes.Buffer
	if _, err := Append(context.Background(), AppendOptions{WorkDir: work, EntryFiles: []string{entryPath}, NoSeed: true, Now: testNow, Stderr: &stderr}); err != nil {
		t.Fatalf("Append: %v\n%s", err, stderr.String())
	}
	if !slices.Contains(indexStatementIDs(t, work, id), freeze.StatementID()) {
		t.Fatalf("the index does not carry the freeze\n%s", stderr.String())
	}
	after := torrentOrder(t, work)
	if !slices.Equal(after[:len(before)], before) || !slices.Contains(after[len(before):], index.KeyStatementPath(freeze)) {
		t.Fatalf("torrent order %q then %q\n%s", before, after, stderr.String())
	}
	// The next run, which publishes the retired file again, keeps that order.
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	if again := torrentOrder(t, work); !slices.Equal(again[:len(after)], after) {
		t.Fatalf("the torrent order changed to %q", again)
	}
}

func TestSuppliedStatementNeedsItsSignatures(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	replacement := testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]
	replacement.Signatures = replacement.Signatures[:2]
	foreignID := id
	foreign, err := keys.NewRootStatement(id.root.TrusteeKeys, id.root.OperatorKey, "open", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	foreignID.root = foreign
	unsigned, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), testKey(t, 60).PublicKey(), id.root.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		statement keys.Statement
		want      string
	}{
		{testFreeze(t, id, 2, id.statement.StatementID(), 1, 2), "2 trustee signatures, need 3"},
		{replacement, "2 trustee signatures, need 3"},
		{testFreeze(t, foreignID, 2, id.statement.StatementID(), 1, 2, 3), feed.ErrStatementFeed.Error()},
		{unsigned, keys.ErrSignatureInvalid.Error()},
	} {
		statement := test.statement
		path := filepath.Join(filepath.Dir(source), "statement.txt")
		writeTestFile(t, path, statement.Encode(), 0o644)
		options := id.options(source, work)
		options.KeyStatementPaths = append(options.KeyStatementPaths, path)
		if _, err := Run(context.Background(), options); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s: Run = %v, want a refusal", statement.Kind, err)
		}
	}
}

// Two files of one supplied statement count together, and a held statement can
// fill a gap in the key history.
func TestSuppliedCopiesAreMergedAndAGapIsFilled(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	chain := testTrusteeStatementChain(t, id, 2, 3, id.statement)
	options := id.options(source, work)
	add := func(name string, statement keys.Statement) {
		path := filepath.Join(filepath.Dir(source), name)
		writeTestFile(t, path, statement.Encode(), 0o644)
		options.KeyStatementPaths = append(options.KeyStatementPaths, path)
	}
	add("freeze-1", testFreeze(t, id, 2, id.statement.StatementID(), 1, 2))
	add("freeze-2", testFreeze(t, id, 2, id.statement.StatementID(), 2, 3))
	add("third", chain[1])
	if result, err := Run(context.Background(), options); err != nil || result.NewStatements != 2 {
		t.Fatalf("Run = %+v, %v", result, err)
	}
	saveTestItem(t, work, chain[0], 1, 5, false)
	if result, err := Run(context.Background(), id.options(source, work)); err != nil || result.NewStatements != 1 {
		t.Fatalf("Run = %+v, %v; want the statement that fills the gap", result, err)
	}
	verified := verifyWorkIndex(t, work, idAddress(t, id))
	if n := len(verified.KeySet.KeyHistoryStatements); n != 3 {
		t.Fatalf("the key history has %d statements, want 3", n)
	}
}

// A held statement that fills a gap before a new-feed-key would put that key in
// force. It stays out, and the takedown or publish goes on.
func TestHeldStatementDoesNotChangeTheFeedKey(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	gap := testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]
	head := verifyWorkIndex(t, work, idAddress(t, id)).Log.Entries
	rotation, err := keys.NewFeedKeyStatement(id.root.StatementID(), 3, gap.StatementID(), testKey(t, 60).PublicKey(), head[len(head)-1].Hash())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(source), "rotation")
	writeTestFile(t, path, rotation.AddSignature(id.operator).Encode(), 0o644)
	options := id.options(source, work)
	options.KeyStatementPaths = append(options.KeyStatementPaths, path)
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	saveTestItem(t, work, gap, 1, 5, false)
	var stderr bytes.Buffer
	options = id.options(source, work)
	options.Stderr = &stderr
	if _, err := Run(context.Background(), options); err != nil || !strings.Contains(stderr.String(), "would change the feed key") {
		t.Fatalf("Run = %v\n%s", err, stderr.String())
	}
	if slices.Contains(indexStatementIDs(t, work, id), gap.StatementID()) {
		t.Fatal("the statement went into the index")
	}
	// Followers would take the new key from the DHT item, so it is not put
	// either. The operator's item is, as before.
	online := &Online{work: mustOpenWork(t, work), root: id.root, verified: verifyWorkIndex(t, work, idAddress(t, id))}
	if items, err := online.statementItems(); err != nil || len(items) != 0 {
		t.Fatalf("statementItems = %d items, %v; want none", len(items), err)
	}
}

// A new-feed-key that waits for --key-statement is a rival all the same.
func TestWaitingFeedKeyIsARival(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	rotation, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), testKey(t, 60).PublicKey(), id.root.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	item, err := feed.SignStatementItem(rotation.AddSignature(id.operator), id.operator, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveItem(filepath.Join(work, "rotation"+statementItemSuffix), item); err != nil {
		t.Fatal(err)
	}
	replacement := testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]
	saveTestItem(t, work, replacement, 1, 5, false)
	var stderr bytes.Buffer
	options := id.options(source, work)
	options.Stderr = &stderr
	if result, err := Run(context.Background(), options); err != nil || !result.NothingNew {
		t.Fatalf("Run = %+v, %v; want neither rival in the index\n%s", result, err, stderr.String())
	}
	// Without it, the replacement goes in.
	if err := os.Remove(filepath.Join(work, "rotation"+statementItemSuffix)); err != nil {
		t.Fatal(err)
	}
	if result, err := Run(context.Background(), id.options(source, work)); err != nil || result.NewStatements != 1 {
		t.Fatalf("Run = %+v, %v; want the replacement in the index", result, err)
	}
}

func TestPublishRefusesAForkOfItsOwn(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	rival, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), testKey(t, 60).PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []byte{1, 2, 3} {
		rival = rival.AddSignature(testKey(t, seed))
	}
	options := id.options(source, work)
	for i, statement := range []keys.Statement{rival, testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]} {
		path := filepath.Join(filepath.Dir(source), string(rune('a'+i)))
		writeTestFile(t, path, statement.Encode(), 0o644)
		options.KeyStatementPaths = append(options.KeyStatementPaths, path)
	}
	if _, err := Run(context.Background(), options); err == nil || !strings.Contains(err.Error(), "same place in key history") {
		t.Fatalf("Run = %v, want a refusal", err)
	}
}

// The resolver stops at the gap and does not see the two statements behind it.
func TestPublishRefusesARivalBehindAGap(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	chain := testTrusteeStatementChain(t, id, 2, 3, id.statement)
	rival, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 3, chain[0].StatementID(), testKey(t, 60).PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []byte{1, 2, 3} {
		rival = rival.AddSignature(testKey(t, seed))
	}
	publish := func(statement keys.Statement) error {
		path := filepath.Join(filepath.Dir(source), "statement.txt")
		writeTestFile(t, path, statement.Encode(), 0o644)
		options := id.options(source, work)
		options.KeyStatementPaths = append(options.KeyStatementPaths, path)
		_, err := Run(context.Background(), options)
		return err
	}
	if err := publish(chain[1]); err != nil {
		t.Fatal(err)
	}
	if err := publish(rival); err == nil || !strings.Contains(err.Error(), "same place in key history, sequence 3") {
		t.Fatalf("Run = %v, want a refusal", err)
	}
	// A freeze takes no place, so it can name the same one.
	if err := publish(testFreeze(t, id, 3, chain[0].StatementID(), 1, 2, 3)); err != nil {
		t.Fatal(err)
	}
	if err := publish(chain[0]); err != nil {
		t.Fatal(err)
	}
	if set := verifyWorkIndex(t, work, idAddress(t, id)).KeySet; set.Forked || len(set.KeyHistoryStatements) != 3 {
		t.Fatalf("forked = %v with %d statements in the key history, want 3", set.Forked, len(set.KeyHistoryStatements))
	}
}

// Append goes online at once. An item by a key that the new version names is put
// then, not only after a restart.
func TestAppendPutsItemsByAKeyItAdds(t *testing.T) {
	id, _, work, published := publishForOnlineTest(t)
	base := filepath.Dir(work)
	operator := testKey(t, 60)
	replacement, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), operator.PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []byte{1, 2, 3} {
		replacement = replacement.AddSignature(testKey(t, seed))
	}
	saveTestItem(t, work, replacement, 1, 5, false)
	veto, err := keys.NewVetoStatement(replacement)
	if err != nil {
		t.Fatal(err)
	}
	saveTestItem(t, work, veto.AddSignature(operator), 60, 5, false)
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entryPath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, entryPath, toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator))
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	var stderr bytes.Buffer
	if _, err := Append(context.Background(), AppendOptions{WorkDir: work, EntryFiles: []string{entryPath}, FeedKeyPath: id.keyPath, Client: client, SeedIndex: toot39SeedIndex(nil), Now: testNow, Stderr: &stderr}); err != nil {
		t.Fatalf("Append: %v\n%s", err, stderr.String())
	}
	if !slices.Contains(indexStatementIDs(t, work, id), replacement.StatementID()) {
		t.Fatalf("the index does not carry the replacement\n%s", stderr.String())
	}
	salt, err := feed.StatementSalt(id.root.RootHash(), keys.KindVeto)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := client.GetMutable(context.Background(), [32]byte(operator.PublicKey()), salt); err != nil {
		t.Fatalf("the veto was not put: %v\n%s", err, stderr.String())
	}
}

// An items folder that cannot be read is reported, and the items beside it
// still go into the index.
func TestUnreadableItemsFolderDoesNotStopPublish(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	writeTestFile(t, filepath.Join(work, statementItemsDir), nil, 0o600)
	freeze := testFreeze(t, id, 2, id.statement.StatementID(), 1, 2, 3)
	saveTestItem(t, work, freeze, 1, 5, false)
	// A freeze under the kind code of a veto.
	salt := append(append([]byte(feed.StatementSaltPrefix), rootHash(id)...), 5)
	bad := feed.Item{Salt: salt, Sequence: 1, Value: feed.EncodeStatementValue(freeze.Encode())}
	copy(bad.Key[:], testKey(t, 1).PublicKey())
	copy(bad.Signature[:], testKey(t, 1).Sign(swarm.SigningBytes(salt, 1, bad.Value)))
	if err := feed.SaveItem(filepath.Join(work, "bad"+statementItemSuffix), bad); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	options := id.options(source, work)
	options.Stderr = &stderr
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "warning: read key-statement items") || !strings.Contains(stderr.String(), "bad"+statementItemSuffix) || !slices.Contains(indexStatementIDs(t, work, id), freeze.StatementID()) {
		t.Fatalf("the freeze is not in the index, or nothing was reported:\n%s", stderr.String())
	}
}

// PutItems needs no key and no work directory. The archive that is seeding puts
// the items it keeps again after they lapse.
func TestPutItemsAndPutThemAgain(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	base := filepath.Dir(source)
	freeze := testFreeze(t, id, 2, id.statement.StatementID(), 1, 2, 3)
	unknown, err := keys.NewStatement("future-kind", id.root.StatementID(), 2, id.statement.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	unknown = unknown.AddSignature(testKey(t, 4))
	salt := append(append([]byte(feed.StatementSaltPrefix), rootHash(id)...), 9)
	unknownItem := feed.Item{Salt: salt, Sequence: 1, Value: feed.EncodeStatementValue(unknown.Encode())}
	copy(unknownItem.Key[:], testKey(t, 4).PublicKey())
	copy(unknownItem.Signature[:], testKey(t, 4).Sign(swarm.SigningBytes(salt, 1, unknownItem.Value)))
	unknownPath := filepath.Join(base, "unknown"+statementItemSuffix)
	if err := feed.SaveItem(unknownPath, unknownItem); err != nil {
		t.Fatal(err)
	}
	paths := []string{unknownPath}
	for _, seed := range []byte{1, 2, 3} {
		paths = append(paths, saveTestItem(t, base, freeze, seed, 5, false))
	}

	dht := swarm.NewFake()
	put := func(workDir string, paths ...string) (string, error) {
		var stdout bytes.Buffer
		err := PutItems(context.Background(), PutItemsOptions{
			Paths:   paths,
			WorkDir: workDir,
			Open:    func(context.Context) (swarm.DHT, func(), error) { return dht, func() {}, nil },
			Clock:   &onlineTestClock{now: testNow},
			Stdout:  &stdout,
		})
		return stdout.String(), err
	}
	stored := func(dht swarm.DHT) (count int) {
		for _, path := range paths {
			item, err := feed.LoadItem(path)
			if err != nil {
				t.Fatal(err)
			}
			if value, _, _, err := dht.GetMutable(context.Background(), item.Key, item.Salt); err == nil && bytes.Equal(value, item.Value) {
				count++
			}
		}
		return count
	}
	if stdout, err := put("", paths...); err != nil || strings.Count(stdout, freeze.StatementID()) != 3 || stored(dht) != 4 {
		t.Fatalf("PutItems = %v, %d items stored\n%s", err, stored(dht), stdout)
	}

	// Of two items for one slot the newest is put, whatever the order.
	older := filepath.Join(base, "older")
	if err := os.Mkdir(older, 0o700); err != nil {
		t.Fatal(err)
	}
	olderPath := saveTestItem(t, older, freeze, 1, 4, false)
	if stdout, err := put("", paths[1], olderPath); err != nil || !strings.Contains(stdout, "skipped "+olderPath) {
		t.Fatalf("PutItems = %v\n%s", err, stdout)
	}
	if stdout, err := put("", olderPath, paths[1]); err != nil || !strings.Contains(stdout, "skipped "+olderPath) {
		t.Fatalf("PutItems = %v\n%s", err, stdout)
	}

	// An earlier statement with a later transport sequence would hide the later
	// one, and two items with one sequence cannot both be put.
	chain := testTrusteeStatementChain(t, id, 2, 3, id.statement)
	laterPath := saveTestItem(t, older, chain[1], 1, 5, false)
	dht = swarm.NewFake()
	for sequence, want := range map[int64]string{6: "would hide it", 5: "same transport sequence"} {
		earlierPath := saveTestItem(t, older, chain[0], 1, sequence, false)
		for _, order := range [][]string{{laterPath, earlierPath}, {earlierPath, laterPath}} {
			if stdout, err := put("", order...); err == nil || !strings.Contains(err.Error(), want) || stdout != "" {
				t.Fatalf("PutItems = %v, want %q\n%s", err, want, stdout)
			}
		}
	}

	// Two statements of one signer for one place are a fork, and the later item
	// does not decide between them.
	rival, err := keys.NewTrusteeStatement(id.root.StatementID(), 3, chain[0].StatementID(), testKey(t, 61).PublicKey(), testKey(t, 4).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	rivalPath := saveTestItem(t, older, rival.AddSignature(testKey(t, 1)), 1, 6, false)
	for _, order := range [][]string{{laterPath, rivalPath}, {rivalPath, laterPath}} {
		if stdout, err := put("", order...); err == nil || !strings.Contains(err.Error(), "that is a fork") || stdout != "" {
			t.Fatalf("PutItems = %v, want a refusal\n%s", err, stdout)
		}
	}

	// One bad file stops everything, and so does another feed's work directory.
	dht = swarm.NewFake()
	root := filepath.Join(base, "root"+statementItemSuffix)
	writeTestFile(t, root, readTestPath(t, filepath.Join(work, rootItemFileName)), 0o600)
	if _, err := put("", paths[0], root); !errors.Is(err, feed.ErrWrongSalt) || stored(dht) != 0 {
		t.Fatalf("PutItems with a root item = %v, %d items stored", err, stored(dht))
	}
	other := id
	other.root, err = keys.NewRootStatement(id.root.TrusteeKeys, id.root.OperatorKey, "open", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	foreign := saveTestItem(t, base, testFreeze(t, other, 1, other.root.StatementID(), 1), 1, 5, false)
	if _, err := put(work, paths[0], foreign); !errors.Is(err, feed.ErrStatementFeed) || stored(dht) != 0 {
		t.Fatalf("PutItems for another feed = %v, %d items stored", err, stored(dht))
	}

	if _, err := put(work, paths...); err != nil {
		t.Fatal(err)
	}
	// Another item with the same name does not replace a kept one.
	if _, err := put(work, saveTestItem(t, older, freeze, 1, 5, true)); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Fatalf("PutItems = %v, want a refusal", err)
	}
	// Nor does an item replace a file there that cannot be read.
	third := saveTestItem(t, older, freeze, 1, 7, false)
	damaged := filepath.Join(work, statementItemsDir, freeze.StatementID()+"-"+testKey(t, 1).PublicKeyText()+"-7"+statementItemSuffix)
	writeTestFile(t, damaged, []byte("damaged"), 0o600)
	if _, err := put(work, third); err == nil || !strings.Contains(err.Error(), "cannot be read") || string(readTestPath(t, damaged)) != "damaged" {
		t.Fatalf("PutItems = %v, want a refusal that keeps the file", err)
	}
	if err := os.Remove(damaged); err != nil {
		t.Fatal(err)
	}
	fake := swarm.NewFakeSwarm()
	client := fake.NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	fake.DHT.LoseAll()
	online.republish(context.Background())
	if stored(fake.DHT) != 4 {
		t.Fatalf("the archive put %d of 4 items again\n%s", stored(fake.DHT), stderr.String())
	}
}

func rootHash(id testIdentity) []byte {
	hash := id.root.RootHash()
	return hash[:]
}

// A trustee's replacement statement is put while the index does not carry it
// yet, because the other signatures may still be on their way.
func TestStatementAheadOfTheIndexIsPut(t *testing.T) {
	id, _, work, _ := publishForOnlineTest(t)
	ahead := testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]
	ahead.Signatures = ahead.Signatures[:1]
	stale, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 1, id.root.StatementID(), testKey(t, 60).PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	saveTestItem(t, work, ahead, 1, 5, false)
	// The same slot, a later transport sequence, and a place it cannot take.
	saveTestItem(t, work, testTrusteeStatementChain(t, id, 3, 3, id.statement)[0], 1, 9, false)
	saveTestItem(t, work, stale.AddSignature(testKey(t, 2)), 2, 5, false)
	online := &Online{work: mustOpenWork(t, work), root: id.root, verified: verifyWorkIndex(t, work, idAddress(t, id))}
	items, err := online.statementItems()
	if err != nil || len(items) != 1 || !bytes.Equal(items[0].Value, feed.EncodeStatementValue(ahead.Encode())) {
		t.Fatalf("statementItems = %d items, %v; want the one ahead of the index", len(items), err)
	}

	// A rival that lacks signatures too does not stop it, one with enough goes
	// first, and of two with enough neither is put.
	rival, err := keys.NewTrusteeStatement(id.root.StatementID(), 2, id.statement.StatementID(), testKey(t, 61).PublicKey(), testKey(t, 4).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	put := func(want ...keys.Statement) {
		t.Helper()
		items, err := online.statementItems()
		if err != nil || len(items) != len(want) {
			t.Fatalf("statementItems = %d items, %v; want %d", len(items), err, len(want))
		}
		for _, statement := range want {
			if !slices.ContainsFunc(items, func(item feed.Item) bool {
				return bytes.Contains(item.Value, statement.SignedBytes())
			}) {
				t.Fatalf("%s is not put", statement.StatementID())
			}
		}
	}
	rival = rival.AddSignature(testKey(t, 2))
	saveTestItem(t, work, rival, 2, 5, false)
	put(ahead, rival)
	rival = rival.AddSignature(testKey(t, 3)).AddSignature(testKey(t, 4))
	saveTestItem(t, work, rival, 2, 5, false)
	put(rival)
	saveTestItem(t, work, testTrusteeStatementChain(t, id, 2, 2, id.statement)[0], 1, 5, false)
	put()
}

// The signer numbered the items of two linked statements in the wrong order.
func TestLaterStatementIsPutWhateverItsTransportSequence(t *testing.T) {
	id, _, work, _ := publishForOnlineTest(t)
	chain := testTrusteeStatementChain(t, id, 2, 3, id.statement)
	saveTestItem(t, work, chain[0], 1, 10, false)
	saveTestItem(t, work, chain[1], 1, 5, false)
	online := &Online{work: mustOpenWork(t, work), root: id.root, verified: verifyWorkIndex(t, work, idAddress(t, id))}
	items, err := online.statementItems()
	if err != nil || len(items) != 1 || !bytes.Contains(items[0].Value, chain[1].SignedBytes()) {
		t.Fatalf("statementItems = %d items, %v; want the later statement", len(items), err)
	}
}

// Clients take a new-operator-key with three signatures as a link, also one with
// activation immediate, which publish asks four for. A version of publish that
// did not ask can have put it into the index.
func TestImmediateReplacementWithThreeSignaturesIsALink(t *testing.T) {
	id, _, work, _ := publishForOnlineTest(t)
	gap := testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]
	saveTestItem(t, work, gap, 1, 5, false)
	for signatures, want := range map[int]int{2: 1, 3: 0, 4: 0} {
		link, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 3, gap.StatementID(), testKey(t, 60).PublicKey(), keys.ActivationImmediate)
		if err != nil {
			t.Fatal(err)
		}
		for seed := range signatures {
			link = link.AddSignature(testKey(t, byte(seed+1)))
		}
		rotation, err := keys.NewFeedKeyStatement(id.root.StatementID(), 4, link.StatementID(), testKey(t, 61).PublicKey(), id.root.StatementID())
		if err != nil {
			t.Fatal(err)
		}
		rotation = rotation.AddSignature(id.operator)
		online := &Online{work: mustOpenWork(t, work), root: id.root, verified: verifyWorkIndex(t, work, idAddress(t, id))}
		online.verified.KeyStatements = append(slices.Clone(online.verified.KeyStatements), link, rotation)
		items, err := online.statementItems()
		if err != nil || len(items) != want {
			t.Fatalf("%d signatures: statementItems = %d items, %v; want %d", signatures, len(items), err, want)
		}
		// It is put exactly when it leaves a client's feed key as it is.
		var observed []keys.ObservedStatement
		for _, statement := range append(online.verified.KeyStatements, gap) {
			observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: testNow})
		}
		if same := bytes.Equal(keys.ResolveKeySet(id.root, observed, testNow).FeedKey, id.feed.PublicKey()); same != (want == 1) {
			t.Fatalf("%d signatures: a client keeps the feed key = %v", signatures, same)
		}
	}
}

// A new-feed-key in the index that can never follow a statement does not stop
// that one from being put.
func TestFeedKeyWithAWrongSequenceHoldsNothingBack(t *testing.T) {
	id, _, work, _ := publishForOnlineTest(t)
	ahead := testTrusteeStatementChain(t, id, 2, 2, id.statement)[0]
	saveTestItem(t, work, ahead, 1, 5, false)
	verified := verifyWorkIndex(t, work, idAddress(t, id))
	for sequence, want := range map[uint64]int{3: 0, 4: 1} {
		rotation, err := keys.NewFeedKeyStatement(id.root.StatementID(), sequence, ahead.StatementID(), testKey(t, 60).PublicKey(), id.root.StatementID())
		if err != nil {
			t.Fatal(err)
		}
		online := &Online{work: mustOpenWork(t, work), root: id.root, verified: verified}
		online.verified.KeyStatements = append(slices.Clone(verified.KeyStatements), rotation.AddSignature(id.operator))
		if items, err := online.statementItems(); err != nil || len(items) != want {
			t.Fatalf("sequence %d: statementItems = %d items, %v; want %d", sequence, len(items), err, want)
		}
	}
}

// Clients refuse an index under a frozen feed key, and entries by a frozen operator
// key do nothing, so neither is published.
func TestPublishRefusesAFrozenKey(t *testing.T) {
	id, source, work, published := publishForOnlineTest(t)
	base := filepath.Dir(source)
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entryPath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, entryPath, toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator))
	appendEntry := func() error {
		_, err := Append(context.Background(), AppendOptions{WorkDir: work, EntryFiles: []string{entryPath}, NoSeed: true, Now: testNow, Stderr: &bytes.Buffer{}})
		return err
	}
	save := func(freeze keys.Statement, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for _, seed := range []byte{1, 2, 3} {
			freeze = freeze.AddSignature(testKey(t, seed))
		}
		return saveTestItem(t, work, freeze, 1, 5, false)
	}
	before := torrentOrder(t, work)

	path := save(keys.NewFreezeStatement(id.root.StatementID(), 2, id.statement.StatementID(), nil, "", id.operator.PublicKey(), head.Head))
	if err := appendEntry(); err == nil || !strings.Contains(err.Error(), "append entry 1 would have no effect") {
		t.Fatalf("Append with a frozen operator key: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	save(keys.NewFreezeStatement(id.root.StatementID(), 2, id.statement.StatementID(), id.feed.PublicKey(), head.Head, nil, ""))
	if err := appendEntry(); err == nil || !strings.Contains(err.Error(), "froze the current feed key") {
		t.Fatalf("Append with a frozen feed key: %v", err)
	}
	if _, err := Run(context.Background(), id.options(source, work)); err == nil || !strings.Contains(err.Error(), "froze the current feed key") {
		t.Fatalf("Run with a frozen feed key: %v", err)
	}
	if !slices.Equal(torrentOrder(t, work), before) {
		t.Fatal("a refused publish changed the index")
	}

	// The operator names a new feed key after the cutoff, and the feed goes on.
	next := testKey(t, 71)
	statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), next.PublicKey(), head.Head)
	if err != nil {
		t.Fatal(err)
	}
	statementPath := filepath.Join(base, "next-feed-key.txt")
	writeTestFile(t, statementPath, statement.AddSignature(id.operator).Encode(), 0o600)
	options := id.options(source, work)
	options.FeedKeyPath = filepath.Join(base, "next-feed-key")
	if err := next.Save(options.FeedKeyPath); err != nil {
		t.Fatal(err)
	}
	options.KeyStatementPaths = []string{statementPath}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatalf("Run with a new feed key: %v", err)
	}
	verified := verifyWorkIndex(t, work, idAddress(t, id))
	if len(verified.KeySet.Freezes) != 1 || !bytes.Equal(verified.KeySet.FeedKey, next.PublicKey()) || len(verified.IgnoredEntries) != 0 {
		t.Fatalf("freezes = %d, feed key %s, ignored %v", len(verified.KeySet.Freezes), verified.KeySet.FeedKeyStatus(), verified.IgnoredEntries)
	}
}

// Append reads its entries, and names the feed key, as the version it writes does.
func TestAppendWithAFreezeOfAnEarlierKey(t *testing.T) {
	id, source, work, published := publishForOnlineTest(t)
	base := filepath.Dir(source)
	rotated := toot39ExportTestHead(t, work, filepath.Join(base, "head-1.txt")).Head
	next := testKey(t, 71)
	second, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), next.PublicKey(), rotated)
	if err != nil {
		t.Fatal(err)
	}
	options := id.options(source, work)
	options.FeedKeyPath = filepath.Join(base, "next-feed-key")
	if err := next.Save(options.FeedKeyPath); err != nil {
		t.Fatal(err)
	}
	options.KeyStatementPaths = []string{filepath.Join(base, "second.txt")}
	writeTestFile(t, options.KeyStatementPaths[0], second.AddSignature(id.operator).Encode(), 0o600)
	writeTestFile(t, filepath.Join(source, "later.txt"), []byte("later"), 0o600)
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}

	head := toot39ExportTestHead(t, work, filepath.Join(base, "head-2.txt")).Head
	old := published.Datasets[0].ID
	appendWith := func(freeze keys.Statement, err error, entry index.Entry) error {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for _, seed := range []byte{1, 2, 3} {
			freeze = freeze.AddSignature(testKey(t, seed))
		}
		item := saveTestItem(t, work, freeze, 1, 5, false)
		defer os.Remove(item)
		path := filepath.Join(base, "operator.entry")
		toot39WriteEntryFile(t, path, entry)
		_, err = Append(context.Background(), AppendOptions{WorkDir: work, EntryFiles: []string{path}, NoSeed: true, Now: testNow, Stderr: &bytes.Buffer{}})
		return err
	}
	freezeFirst := func() (keys.Statement, error) {
		return keys.NewFreezeStatement(id.root.StatementID(), 3, second.StatementID(), id.feed.PublicKey(), id.root.StatementID(), nil, "")
	}
	freezeOperator := func(after string) (keys.Statement, error) {
		return keys.NewFreezeStatement(id.root.StatementID(), 2, id.statement.StatementID(), nil, "", id.operator.PublicKey(), after)
	}
	retire := toot39SignOperatorEntry(t, index.KindRetire, head, old, id.operator)
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "append entry 1 would have no effect") {
			t.Errorf("Append of %s: %v", what, err)
		}
	}
	freeze, err := freezeFirst()
	refused("a retire of a dataset that a frozen key added", appendWith(freeze, err, retire))
	missing, err := freezeOperator(strings.Repeat("a", 51) + "q")
	refused("an entry with a freeze whose cutoff is missing", appendWith(missing, err, retire))

	// The freeze cuts the statement that named the second feed key. The entry is the
	// cutoff, so it counts.
	cut, err := freezeOperator(retire.Hash())
	if err := appendWith(cut, err, retire); err != nil {
		t.Fatal(err)
	}
	if set := verifyWorkIndex(t, work, idAddress(t, id)).KeySet; !bytes.Equal(set.FeedKey, id.feed.PublicKey()) {
		t.Fatalf("the feed key is %s, want the first one", set.FeedKeyStatus())
	}
	if state := string(readTestPath(t, filepath.Join(work, PublishStateFile))); !strings.Contains(state, id.feed.PublicKeyText()) || strings.Contains(state, next.PublicKeyText()) {
		t.Errorf("publish state names the wrong feed key:\n%s", state)
	}
	// A trustee-signed statement takes the place of the cut one.
	options = id.options(source, work)
	options.KeyStatementPaths = []string{filepath.Join(base, "replacement.txt")}
	writeTestFile(t, options.KeyStatementPaths[0], testTrusteeStatementChain(t, id, 2, 2, id.statement)[0].Encode(), 0o600)
	if _, err := Run(context.Background(), options); err != nil {
		t.Errorf("Run with a statement in the place of a cut one: %v", err)
	}
}

// A volunteer can still hold what a frozen key added, so a delete of it counts.
func TestAppendDeletesWhatAFrozenKeyAdded(t *testing.T) {
	id, source, work, published := publishForOnlineTest(t)
	base := filepath.Dir(source)
	next := testKey(t, 71)
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head-1.txt")).Head
	second, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), next.PublicKey(), head)
	if err != nil {
		t.Fatal(err)
	}
	freeze, err := keys.NewFreezeStatement(id.root.StatementID(), 2, id.statement.StatementID(), id.feed.PublicKey(), id.root.StatementID(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []byte{1, 2, 3} {
		freeze = freeze.AddSignature(testKey(t, seed))
	}
	options := id.options(source, work)
	options.FeedKeyPath = filepath.Join(base, "next-feed-key")
	if err := next.Save(options.FeedKeyPath); err != nil {
		t.Fatal(err)
	}
	for name, statement := range map[string]keys.Statement{"second.txt": second.AddSignature(id.operator), "freeze.txt": freeze} {
		path := filepath.Join(base, name)
		writeTestFile(t, path, statement.Encode(), 0o600)
		options.KeyStatementPaths = append(options.KeyStatementPaths, path)
	}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	head = toot39ExportTestHead(t, work, filepath.Join(base, "head-2.txt")).Head
	path := filepath.Join(base, "delete.entry")
	toot39WriteEntryFile(t, path, toot39SignOperatorEntry(t, index.KindDelete, head, published.Datasets[0].ID, id.operator))
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	result, err := Append(context.Background(), AppendOptions{
		WorkDir: work, EntryFiles: []string{path}, Client: client, SeedIndex: toot39SeedIndex(nil), FeedKeyPath: options.FeedKeyPath, Now: testNow, Stderr: &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.SeedStops) != 1 || result.SeedStops[0].DatasetID != published.Datasets[0].ID {
		t.Fatalf("the archive stops seeding %+v, want the deleted dataset", result.SeedStops)
	}
	// So does a void of the add.
	voided := published.Datasets[1].ID
	log := verifyWorkIndex(t, work, idAddress(t, id)).Log
	added := log.Entries[slices.IndexFunc(log.Entries, func(entry index.Entry) bool { return entry.DatasetID == voided })]
	toot39WriteEntryFile(t, path, toot39SignOperatorEntry(t, index.KindVoid, log.Head, added.Hash(), id.operator))
	if _, err := Append(context.Background(), AppendOptions{WorkDir: work, EntryFiles: []string{path}, NoSeed: true, Now: testNow, Stderr: &bytes.Buffer{}}); err != nil {
		t.Fatal(err)
	}
	log = verifyWorkIndex(t, work, idAddress(t, id)).Log
	if rows := index.FrozenDatasets(log); !slices.ContainsFunc(rows, func(row index.Dataset) bool { return row.DatasetID == voided && row.Status == index.StatusVoided }) {
		t.Errorf("the voided dataset is not among %+v", rows)
	}
}
