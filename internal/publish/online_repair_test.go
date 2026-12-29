package publish

import (
	"bytes"
	"context"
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

// publishForOnlineTest runs one offline publish and returns its work
// directory.
func publishForOnlineTest(t *testing.T) (id testIdentity, source, work string, published Result) {
	t.Helper()
	base := t.TempDir()
	source = filepath.Join(base, "demo")
	work = filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id = makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	return id, source, work, published
}

func TestTOOT38SyncOpensForWritingOnWindows(t *testing.T) {
	// FlushFileBuffers refuses a read-only handle.
	if got := syncOpenFlag("windows"); got != os.O_RDWR {
		t.Fatalf("windows sync flag = %d, want O_RDWR", got)
	}
	if got := syncOpenFlag("linux"); got != os.O_RDONLY {
		t.Fatalf("linux sync flag = %d, want O_RDONLY", got)
	}
	path := filepath.Join(t.TempDir(), rootItemFileName)
	writeTestFile(t, path, []byte("item"), 0o600)
	if err := syncFileAndDirectory(path); err != nil {
		t.Fatal(err)
	}
	if got := readTestPath(t, path); string(got) != "item" {
		t.Fatalf("sync changed the file to %q", got)
	}
}

// planCase is one set of saved files and DHT contents for planRecord. An
// empty record or DHT index means there is none.
type planCase struct {
	name          string
	last          int64
	lastIndex     string
	recordAt      int64
	recordIndex   [20]byte
	dhtAt         int64
	dhtIndex      [20]byte
	lookupFails   bool
	wantSequence  int64
	wantReuse     bool
	wantLookupErr bool
}

func TestTOOT38PlanRecordWithDisagreeingOrUnknownIndexes(t *testing.T) {
	current := [20]byte{0xc}
	other := [20]byte{0xa}
	otherText := dataset.FormatDatasetID(other)
	currentText := dataset.FormatDatasetID(current)
	for _, test := range []planCase{
		{name: "state other, record current, DHT empty", last: 5, lastIndex: otherText, recordAt: 5, recordIndex: current, wantSequence: 6},
		{name: "state current, record other, DHT empty", last: 5, lastIndex: currentText, recordAt: 5, recordIndex: other, wantSequence: 6},
		{name: "tie with the DHT holding current", last: 5, lastIndex: otherText, recordAt: 5, recordIndex: current, dhtAt: 5, dhtIndex: current, wantSequence: 6},
		{name: "tie below the DHT", last: 5, lastIndex: otherText, recordAt: 5, recordIndex: current, dhtAt: 7, dhtIndex: current, wantSequence: 7},
		{name: "tie and a failed lookup", last: 5, lastIndex: currentText, recordAt: 5, recordIndex: other, lookupFails: true, wantLookupErr: true},
		{name: "unknown index, DHT holds current", last: 7, dhtAt: 7, dhtIndex: current, wantSequence: 7},
		{name: "unknown index at the maximum, DHT holds current", last: math.MaxInt64, dhtAt: math.MaxInt64, dhtIndex: current, wantSequence: math.MaxInt64},
		{name: "unknown index, DHT holds other", last: 7, dhtAt: 7, dhtIndex: other, wantSequence: 8},
		{name: "unknown index, DHT empty", last: 7, wantSequence: 8},
		{name: "unknown index, record current, failed lookup", last: 7, recordAt: 7, recordIndex: current, lookupFails: true, wantSequence: 7, wantReuse: true},
		{name: "unknown index, no record, failed lookup", last: 7, lookupFails: true, wantLookupErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			id := makeIdentity(t, base)
			work, err := OpenWorkDir(filepath.Join(base, "work"), true)
			if err != nil {
				t.Fatal(err)
			}
			if test.recordAt > 0 {
				record, err := feed.SignRecord(id.root.RootHash(), test.recordIndex, test.recordAt, id.feed)
				if err != nil {
					t.Fatal(err)
				}
				if err := feed.SaveRecord(work.Path(recordItemFileName), record); err != nil {
					t.Fatal(err)
				}
			}
			fake := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work.Root})
			defer fake.Close()
			if test.dhtAt > 0 {
				record, err := feed.SignRecord(id.root.RootHash(), test.dhtIndex, test.dhtAt, id.feed)
				if err != nil {
					t.Fatal(err)
				}
				if err := feed.PutRecord(context.Background(), fake, record.Item); err != nil {
					t.Fatal(err)
				}
			}
			var dht swarm.DHT = fake
			if test.lookupFails {
				dht = &lookupFailClient{FakeClient: fake}
			}
			state := publishState{
				Address:            mustAddress(t, id).String(),
				FeedKey:            id.feed.PublicKeyText(),
				LastRecordSequence: test.last,
				LastRecordIndex:    test.lastIndex,
				NextRecordSequence: test.last,
			}
			plan, err := planRecord(context.Background(), dht, work, state, id.root, id.feed, current)
			if test.wantLookupErr {
				if err == nil {
					t.Fatalf("plan = sequence %d, want the lookup error", plan.sequence)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan.sequence != test.wantSequence || plan.reuse != test.wantReuse || plan.record.IndexInfoHash != current {
				t.Fatalf("plan = sequence %d reuse %v index %x, want sequence %d reuse %v for the current index",
					plan.sequence, plan.reuse, plan.record.IndexInfoHash, test.wantSequence, test.wantReuse)
			}
		})
	}
}

// The startup repair rewrites publish-state before planRecord reads it, so it
// must not settle a disagreement in the record's favour.
func TestTOOT38SeedOnlyMovesPastDisagreeingRecordFiles(t *testing.T) {
	id, _, workPath, published := publishForOnlineTest(t)
	work, err := OpenWorkDir(workPath, false)
	if err != nil {
		t.Fatal(err)
	}
	state := readOnlineTestState(t, workPath)
	state.LastRecordSequence = 5
	state.LastRecordIndex = strings.Repeat("aa", 20)
	state.NextRecordSequence = 5
	if err := writePublishState(work, state); err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(id.root.RootHash(), published.IndexInfoHash, 5, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(work.Path(recordItemFileName), record); err != nil {
		t.Fatal(err)
	}
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: workPath})
	defer client.Close()
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, workPath, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	got, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || got.Sequence() != 6 || got.IndexInfoHash != published.IndexInfoHash {
		t.Fatalf("record = sequence %d found %v err %v, want the current index at 6", got.Sequence(), found, err)
	}
	assertLastSequence(t, workPath, 6, published.IndexInfoText)
}

func TestTOOT38MalformedDHTValueConsumesItsSequence(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	work, err := OpenWorkDir(filepath.Join(base, "work"), true)
	if err != nil {
		t.Fatal(err)
	}
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work.Root})
	defer client.Close()
	salt := feed.RecordSalt(id.root.RootHash())
	value := []byte("3:bad")
	if _, err := feed.ParseRecordValue(value); err == nil {
		t.Fatal("the test value parses as a record")
	}
	var key [32]byte
	copy(key[:], id.feed.PublicKey())
	var signature [64]byte
	copy(signature[:], id.feed.Sign(swarm.SigningBytes(salt, 7, value)))
	if err := client.PutMutable(context.Background(), key, salt, 7, value, signature); err != nil {
		t.Fatal(err)
	}
	current := [20]byte{0xc}
	// Without saved facts, and with this index last put at the same
	// sequence: the malformed value holds 7 in both cases.
	for _, state := range []publishState{
		{NextRecordSequence: 1},
		{NextRecordSequence: 8, LastRecordSequence: 7, LastRecordIndex: dataset.FormatDatasetID(current)},
	} {
		plan, err := planRecord(context.Background(), client, work, state, id.root, id.feed, current)
		if err != nil {
			t.Fatal(err)
		}
		if plan.sequence != 8 {
			t.Fatalf("plan sequence = %d with last %d, want 8 above the malformed value", plan.sequence, state.LastRecordSequence)
		}
		if err := feed.PutRecord(context.Background(), swarm.NewFake(), plan.record.Item); err != nil {
			t.Fatalf("planned record is not valid: %v", err)
		}
	}
}

func TestTOOT38AppendPutsBootstrapItemsBeforeRecord(t *testing.T) {
	id, _, work, published := publishForOnlineTest(t)
	putStatementItem(t, work, id)
	base := filepath.Dir(work)
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	var events []string
	client := &onlineOrderClient{
		FakeClient: swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work}),
		root:       id.root.RootHash(),
		events:     &events,
	}
	defer client.Close()
	if _, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{retirePath},
		Client:     client,
		SeedIndex: toot39SeedIndex(func([20]byte) error {
			events = append(events, "seed-new-index")
			return nil
		}),
		FeedKeyPath: id.keyPath,
		Now:         testNow,
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	want := []string{"seed-new-index", "put-item", "put-item", "put-record"}
	if len(events) < len(want) || strings.Join(events[:len(want)], " ") != strings.Join(want, " ") {
		t.Fatalf("events = %v, want them to start with %v", events, want)
	}
}

func TestTOOT38FirstPublishKeepsAnotherAddressRootItem(t *testing.T) {
	id, source, work, _ := publishForOnlineTest(t)
	rootItem := filepath.Join(work, rootItemFileName)
	saved := readTestPath(t, rootItem)
	loseAllButRootItem := func() {
		t.Helper()
		for _, name := range []string{IndexDirectory, IndexTorrentFile, PublishStateFile, FeedAddressFile} {
			if err := os.RemoveAll(filepath.Join(work, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	loseAllButRootItem()

	// The same root with a new feed key is a new address.
	other := id
	other.feed = testKey(t, 9)
	base := t.TempDir()
	other.keyPath = filepath.Join(base, "other-feed.key")
	if err := other.feed.Save(other.keyPath); err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 1, id.root.StatementID(), other.feed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statement, err = statement.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	other.stmtPath = filepath.Join(base, "other-statement.txt")
	writeTestFile(t, other.stmtPath, statement.Encode(), 0o644)
	_, err = Run(context.Background(), other.options(source, work))
	if err == nil || !strings.Contains(err.Error(), rootItemFileName) {
		t.Fatalf("first publish over another address's root item: %v, want a refusal naming %s", err, rootItemFileName)
	}
	if !bytes.Equal(readTestPath(t, rootItem), saved) {
		t.Fatal("the refused publish changed root.item")
	}
	if fileExists(filepath.Join(work, PublishStateFile)) || fileExists(filepath.Join(work, IndexDirectory)) {
		t.Fatal("the refused publish wrote an index or publish-state")
	}

	// The same address may retry its own first publish.
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatalf("first publish with its own root item: %v", err)
	}
}

func TestTOOT38SeedOnlyKeepsServingWithUnwritableRootItem(t *testing.T) {
	id, _, work, published := publishForOnlineTest(t)
	rootPath := filepath.Join(work, rootItemFileName)
	if err := os.Remove(rootPath); err != nil {
		t.Fatal(err)
	}
	// A rename cannot replace a directory that is not empty.
	writeTestFile(t, filepath.Join(rootPath, "keep"), []byte("x"), 0o644)
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	if !online.recordPut || online.seededDatasets != len(published.Datasets) {
		t.Fatalf("record put %v, datasets seeding %d; want the record and all %d datasets", online.recordPut, online.seededDatasets, len(published.Datasets))
	}
	if !strings.Contains(stderr.String(), "root item") {
		t.Fatalf("stderr does not report the root item failure:\n%s", stderr.String())
	}
}

// The append hands its datasets to the long-lived loop with the fingerprints
// it took before seeding, so an edit in between is verified again.
func TestTOOT38EditAfterCallerSeedIsVerifiedAgain(t *testing.T) {
	id, _, work, published := publishForOnlineTest(t)
	target := published.Datasets[0]
	base := filepath.Dir(work)
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, target.ID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	client := &countingSeedClient{FakeClient: swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})}
	defer client.Close()
	called := false
	_, err := Append(context.Background(), AppendOptions{
		WorkDir:     work,
		EntryPaths:  []string{retirePath},
		Client:      client,
		SeedIndex:   toot39SeedIndex(nil),
		FeedKeyPath: id.keyPath,
		Now:         testNow,
		AfterOnline: func(ctx context.Context, _ swarm.Client, result AppendResult) error {
			called = true
			seeded := make(map[string]string)
			for _, resume := range result.SeedResumes {
				if resume.SeedingResumed {
					seeded[resume.DatasetID] = resume.Fingerprint
				}
			}
			manifest := filepath.Join(work, "datasets", target.ID, "manifest")
			edited := readTestPath(t, manifest)
			edited[0] ^= 1
			writeTestFile(t, manifest, edited, 0o644)
			online, err := OpenOnline(OnlineOptions{
				WorkDir:        work,
				FeedKeyPath:    id.keyPath,
				Client:         client,
				Clock:          &onlineTestClock{now: testNow},
				AlreadyLocked:  true,
				SkipSeed:       true,
				SeededDatasets: seeded,
			})
			if err != nil {
				return err
			}
			defer online.Close()
			if err := online.Start(ctx); err != nil {
				return err
			}
			before := client.seeds
			online.reconcileDatasets(ctx)
			if got := client.seeds - before; got != 1 {
				t.Errorf("reconciliation verified %d datasets, want only the edited one", got)
			}
			if online.seededIDs[target.ID] {
				t.Error("the edited dataset is still reported as seeded")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if !called {
		t.Fatal("AfterOnline did not run")
	}
}

func TestTOOT38InterruptDoesNotHideStartupError(t *testing.T) {
	id, _, work, _ := publishForOnlineTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failure := errors.New("port is in use")
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Clock:       &onlineTestClock{now: testNow},
		ClientFactory: func() (swarm.Client, error) {
			cancel()
			return nil, failure
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Run(ctx); !errors.Is(err, failure) {
		t.Fatalf("Run = %v, want the startup error despite the interrupt", err)
	}
}

func TestTOOT38UnreadableItemFolderIsReported(t *testing.T) {
	id, _, work, _ := publishForOnlineTest(t)
	putStatementItem(t, work, id)
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	if online.putFailed || strings.Contains(stderr.String(), "key-statement items") {
		t.Fatalf("a missing dht-items folder was reported as a failure:\n%s", stderr.String())
	}
	// A file in the folder's place cannot be listed, whoever runs the test.
	writeTestFile(t, filepath.Join(work, "dht-items"), []byte("x"), 0o644)
	online.republish(context.Background())
	if !online.putFailed || !strings.Contains(stderr.String(), "read key-statement items") {
		t.Fatalf("putFailed = %v, want a reported failure that is retried sooner:\n%s", online.putFailed, stderr.String())
	}
	if items, err := online.statementItems(); err == nil || len(items) != 1 {
		t.Fatalf("statementItems = %d items, %v; want the readable item and the error", len(items), err)
	}
}

func TestTOOT132RunReportsAnotherContextsCancellation(t *testing.T) {
	id, _, work, _ := publishForOnlineTest(t)
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Clock:       &onlineTestClock{now: testNow},
		ClientFactory: func() (swarm.Client, error) {
			return nil, context.Canceled
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Run(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want the client's cancellation reported as a failure", err)
	}
}

func TestTOOT132RecordWithUnknownFieldIsRePutUnchanged(t *testing.T) {
	for _, held := range []string{"DHT", "work directory"} {
		t.Run(held, func(t *testing.T) {
			id, _, work, published := publishForOnlineTest(t)
			// A later version's record: a valid value with one more field.
			value := feed.EncodeRecordValue(published.IndexInfoHash)
			value = append(value[:len(value)-1], "1:xi1ee"...)
			item := feed.Item{Salt: feed.RecordSalt(id.root.RootHash()), Sequence: 3, Value: value}
			copy(item.Key[:], id.feed.PublicKey())
			copy(item.Signature[:], id.feed.Sign(swarm.SigningBytes(item.Salt, item.Sequence, value)))

			client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
			defer client.Close()
			if held == "DHT" {
				if err := feed.PutRecord(context.Background(), client, item); err != nil {
					t.Fatal(err)
				}
			} else if err := feed.SaveItem(filepath.Join(work, recordItemFileName), item); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
			defer online.Close()
			if !online.recordPut {
				t.Fatalf("the held record was not re-put:\n%s", stderr.String())
			}
			got, sequence, _, err := client.GetMutable(context.Background(), item.Key, item.Salt)
			if err != nil || sequence != item.Sequence || !bytes.Equal(got, value) {
				t.Fatalf("DHT record = %q at %d (%v), want %q at %d", got, sequence, err, value, item.Sequence)
			}
		})
	}
}

func TestTOOT132PutWaitIsNeverZero(t *testing.T) {
	if got := putWait(1, true); got != 1 {
		t.Fatalf("putWait(1ns, failed) = %d, want 1ns: a ticker panics on zero", got)
	}
}

func TestTOOT132ManagedTempDirIsFlushed(t *testing.T) {
	originalSync := syncDirectory
	defer func() { syncDirectory = originalSync }()

	root := t.TempDir()
	var flushed []string
	syncDirectory = func(path string) error {
		flushed = append(flushed, path)
		installed := validManagedTempDir(managedTempPath(root))
		if path == root {
			if !installed {
				t.Error("the work directory was flushed before the rename")
			}
		} else if installed || !validManagedTempDir(path) {
			t.Errorf("%s was not flushed between the marker write and the rename", path)
		}
		return nil
	}
	if _, err := ensureManagedTempDir(root); err != nil {
		t.Fatal(err)
	}
	if len(flushed) != 2 || !strings.HasPrefix(filepath.Base(flushed[0]), managedTempInitPrefix) || flushed[1] != root {
		t.Fatalf("flushed %q, want the staging directory and then the work directory", flushed)
	}

	// A failed flush stops the caller. It is not errDirectorySync, which
	// would tell the caller that its own file is already in place.
	for _, failAt := range []int{1, 2} {
		root := t.TempDir()
		calls := 0
		syncDirectory = func(string) error {
			calls++
			if calls == failAt {
				return errDirectorySync
			}
			return nil
		}
		if _, err := ensureManagedTempDir(root); err == nil || errors.Is(err, errDirectorySync) {
			t.Fatalf("flush %d failed: error = %v", failAt, err)
		}
		if _, err := ensureManagedTempDir(root); err != nil {
			t.Fatalf("retry after failed flush %d: %v", failAt, err)
		}
	}
}

// stallClock lets a stalled call end the newest DHT time limit. No other
// ticker fires.
type stallClock struct {
	onlineTestClock
	limit chan time.Time
}

func (c *stallClock) NewTicker(d time.Duration) Ticker {
	ch := make(chan time.Time, 1)
	if d == dhtTimeout {
		c.limit = ch
	}
	return &onlineTestTicker{ch: ch}
}

// stalledClient answers a DHT call only when its context ends. Its lookup
// then says "not found", the most dangerous answer to a cut-short lookup.
type stalledClient struct {
	*swarm.FakeClient
	clock       *stallClock
	lookupsWork bool
	calls       int
}

func (c *stalledClient) stall(ctx context.Context) {
	c.calls++
	c.clock.limit <- c.clock.now
	<-ctx.Done()
}

func (c *stalledClient) GetMutable(ctx context.Context, key [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if c.lookupsWork {
		return c.FakeClient.GetMutable(ctx, key, salt)
	}
	c.stall(ctx)
	return nil, 0, [64]byte{}, swarm.ErrNotFound
}

func (c *stalledClient) PutMutable(ctx context.Context, _ [32]byte, _ []byte, _ int64, _ []byte, _ [64]byte) error {
	c.stall(ctx)
	return ctx.Err()
}

func newStalledClient(client *swarm.FakeClient) *stalledClient {
	return &stalledClient{FakeClient: client, clock: &stallClock{onlineTestClock: onlineTestClock{now: testNow}}}
}

func TestTOOT134StalledDHTDoesNotStopRePuts(t *testing.T) {
	id, _, work, _ := publishForOnlineTest(t)
	putStatementItem(t, work, id)
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	clock := &onlineTestClock{now: testNow}
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, clock, &stdout, &stderr)
	defer online.Close()
	if online.putFailed {
		t.Fatalf("first puts failed: %s", stderr.String())
	}

	stalled := newStalledClient(client)
	online.client, online.clock = stalled, stalled.clock
	online.republish(context.Background())
	// The root item, the key statement, the record lookup and the record.
	if stalled.calls != 4 || !online.putFailed || online.recordPut {
		t.Fatalf("calls = %d, putFailed = %v, recordPut = %v", stalled.calls, online.putFailed, online.recordPut)
	}
	if got := strings.Count(stderr.String(), errDHTTimeout.Error()); got != 3 {
		t.Fatalf("%d put timeouts reported, want 3: %s", got, stderr.String())
	}

	online.client, online.clock = client, clock
	online.republish(context.Background())
	if online.putFailed {
		t.Fatalf("puts after the stall failed: %s", stderr.String())
	}
}

func TestTOOT134StalledDHTDoesNotStopAppend(t *testing.T) {
	for _, lookupsWork := range []bool{false, true} {
		t.Run(fmt.Sprintf("lookupsWork=%v", lookupsWork), func(t *testing.T) {
			id, _, work, published := publishForOnlineTest(t)
			base := t.TempDir()
			head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
			retirePath := filepath.Join(base, "retire.entry")
			toot39WriteEntryFile(t, retirePath, toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator))
			client := newStalledClient(swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work}))
			client.lookupsWork = lookupsWork
			_, err := Append(context.Background(), AppendOptions{
				WorkDir:     work,
				EntryPaths:  []string{retirePath},
				Client:      client,
				SeedIndex:   toot39SeedIndex(nil),
				FeedKeyPath: id.keyPath,
				Clock:       client.clock,
				Now:         testNow,
			})
			if !errors.Is(err, errDHTTimeout) {
				t.Fatalf("Append error = %v, want errDHTTimeout", err)
			}
			// Only a finished lookup is proof that the new index's sequence
			// is free, and only a successful put records it as used.
			state := readOnlineTestState(t, work)
			if reserved := state.NextRecordIndex != ""; reserved != lookupsWork || state.LastRecordSequence != 0 {
				t.Fatalf("state after a timeout: %+v", state)
			}
		})
	}
}

func TestTOOT134CancelledLookupIsNotNotFound(t *testing.T) {
	client := newStalledClient(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _, err := timedDHT{DHT: client, clock: client.clock}.GetMutable(ctx, [32]byte{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}
