package publish

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

type onlineTestClock struct{ now time.Time }

type onlineTestTicker struct {
	ch chan time.Time
}

func (c *onlineTestClock) Now() time.Time { return c.now }

func (c *onlineTestClock) NewTicker(time.Duration) Ticker {
	return &onlineTestTicker{ch: make(chan time.Time, 1)}
}

func (t *onlineTestTicker) C() <-chan time.Time { return t.ch }
func (t *onlineTestTicker) Stop()               {}

type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

// onlineOrderClient records the order of seed and DHT operations on the
// fake swarm. The record put must follow the index seed.
type onlineOrderClient struct {
	*swarm.FakeClient
	events    *[]string
	indexInfo [20]byte
	root      [32]byte
}

func (c *onlineOrderClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	infoHash, err := swarm.MetadataInfoHash(metadata)
	if err != nil {
		return swarm.Torrent{}, err
	}
	if infoHash == c.indexInfo {
		*c.events = append(*c.events, "seed-index")
	} else {
		*c.events = append(*c.events, "seed-dataset")
	}
	return c.FakeClient.SeedTorrent(ctx, metadata, dir)
}

func (c *onlineOrderClient) SeedNamed(ctx context.Context, dir, name string, pieceLength int64) (swarm.Torrent, error) {
	*c.events = append(*c.events, "seed-named")
	return c.FakeClient.SeedNamed(ctx, dir, name, pieceLength)
}

func (c *onlineOrderClient) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	if bytes.Equal(salt, feed.RecordSalt(c.root)) {
		*c.events = append(*c.events, "put-record")
	} else {
		*c.events = append(*c.events, "put-item")
	}
	return c.FakeClient.PutMutable(ctx, publicKey, salt, seq, value, signature)
}

// putStatementItem writes the operator's ready-made new-feed-key item at
// the root of the work directory, exactly as an offline operator would.
func putStatementItem(t *testing.T, work string, id testIdentity) {
	t.Helper()
	salt, err := feed.StatementSalt(id.root.RootHash(), id.statement.Kind)
	if err != nil {
		t.Fatal(err)
	}
	value := feed.EncodeStatementValue(id.statement.Encode())
	sequence := int64(1)
	signature := id.operator.Sign(swarm.SigningBytes(salt, sequence, value))
	item := feed.Item{Salt: salt, Sequence: sequence, Value: value}
	copy(item.Key[:], id.operator.PublicKey())
	copy(item.Signature[:], signature)
	name := fmt.Sprintf("%s-%s-%d%s", id.statement.StatementID(), id.operator.PublicKeyText(), sequence, statementItemSuffix)
	if err := feed.SaveItem(filepath.Join(work, name), item); err != nil {
		t.Fatal(err)
	}
}

func startOnlineForTest(t *testing.T, work, feedKeyPath string, client swarm.Client, clock Clock, stdout, stderr *bytes.Buffer) *Online {
	t.Helper()
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: feedKeyPath,
		Client:      client,
		Clock:       clock,
		Stdout:      stdout,
		Stderr:      stderr,
	})
	if err != nil {
		t.Fatalf("OpenOnline: %v", err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return online
}

func TestTOOT38OnlineSeedsAndPublishesFromAddress(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)

	fakeSwarm := swarm.NewFakeSwarm()
	var events []string
	client := &onlineOrderClient{
		FakeClient: fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work, Port: 34567}),
		indexInfo:  published.IndexInfoHash,
		root:       id.root.RootHash(),
		events:     &events,
	}
	var stdout, stderr bytes.Buffer
	clock := &onlineTestClock{now: testNow}
	online := startOnlineForTest(t, work, id.keyPath, client, clock, &stdout, &stderr)
	defer online.Close()

	seedIndexAt := -1
	putRecordAt := -1
	for i, event := range events {
		switch event {
		case "seed-index":
			if seedIndexAt < 0 {
				seedIndexAt = i
			}
		case "put-record":
			if putRecordAt < 0 {
				putRecordAt = i
			}
		}
	}
	if seedIndexAt < 0 || putRecordAt < 0 || seedIndexAt > putRecordAt {
		t.Fatalf("record was put before the index was seeded: %v", events)
	}
	if got := countEvent(events, "seed-dataset"); got != len(published.Datasets) {
		t.Fatalf("seeded %d datasets, want %d: %v", got, len(published.Datasets), events)
	}

	addressText, err := idAddress(t, id).Text()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"feed address: " + addressText,
		"index info hash: " + published.IndexInfoText,
		"record sequence: 1",
		"listening port: 34567",
		fmt.Sprintf("datasets seeding: %d", len(published.Datasets)),
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stdout missing %q:\n%s", want, stdout.String())
		}
	}

	// A second fake client that knows only the address can find the root
	// item, the key-statement item, the record, and the seeded index.
	reader := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: filepath.Join(base, "reader"), Port: 34568})
	defer reader.Close()
	ctx := context.Background()
	rootItem, found, err := feed.GetRootItem(ctx, reader, idAddress(t, id))
	if err != nil || !found {
		t.Fatalf("GetRootItem: found=%v err=%v", found, err)
	}
	if _, err := feed.VerifyRootItem(rootItem, idAddress(t, id)); err != nil {
		t.Fatalf("VerifyRootItem: %v", err)
	}
	statements, err := feed.GetStatementItems(ctx, reader, id.root.RootHash(), id.root.OperatorKey, keys.KindNewFeedKey)
	if err != nil || len(statements) != 1 {
		t.Fatalf("GetStatementItems: %d, %v", len(statements), err)
	}
	if statements[0].StatementID() != id.statement.StatementID() {
		t.Fatalf("statement = %s, want %s", statements[0].StatementID(), id.statement.StatementID())
	}
	record, found, err := feed.GetRecord(ctx, reader, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found {
		t.Fatalf("GetRecord: found=%v err=%v", found, err)
	}
	if record.IndexInfoHash != published.IndexInfoHash {
		t.Fatalf("record index = %x, want %x", record.IndexInfoHash, published.IndexInfoHash)
	}
	if record.Sequence() != 1 {
		t.Fatalf("record sequence = %d, want 1", record.Sequence())
	}
	if _, err := reader.FetchMetadata(ctx, record.IndexInfoHash); err != nil {
		t.Fatalf("index metadata is not seeded: %v", err)
	}
	readerIndex := filepath.Join(base, "reader", "index")
	if err := reader.Fetch(ctx, record.IndexInfoHash, readerIndex, nil, nil); err != nil {
		t.Fatalf("fetch seeded index: %v", err)
	}
	if _, err := index.VerifyDirectory(idAddress(t, id), readerIndex, testNow); err != nil {
		t.Fatalf("fetched index does not verify: %v", err)
	}
}

func TestTOOT38SequenceAdvancesForNewIndexOnly(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	clock := &onlineTestClock{now: testNow}
	var stdout, stderr bytes.Buffer
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work, Port: 34569})
	online := startOnlineForTest(t, work, id.keyPath, client, clock, &stdout, &stderr)
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 1 {
		t.Fatalf("first record: sequence=%d found=%v err=%v", record.Sequence(), found, err)
	}
	online.Close()

	// A no-op publish and a seed-only restart re-put sequence 1.
	options := id.options(source, work)
	options.NoSeed = true
	noop, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if !noop.NothingNew {
		t.Fatal("second publish had something new")
	}
	online = startOnlineForTest(t, work, id.keyPath, client, clock, &stdout, &stderr)
	record, found, err = feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 1 {
		t.Fatalf("seed-only record: sequence=%d found=%v err=%v", record.Sequence(), found, err)
	}
	assertLastSequence(t, work, 1, noop.IndexInfoText)
	online.Close()

	// A publish with a new file writes a new index and advances by one.
	writeTestFile(t, filepath.Join(source, "new.txt"), bytes.Repeat([]byte("N"), 300), 0o644)
	newRun, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if newRun.IndexInfoHash == noop.IndexInfoHash {
		t.Fatal("new publish did not change the index")
	}
	online = startOnlineForTest(t, work, id.keyPath, client, clock, &stdout, &stderr)
	record, found, err = feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 2 {
		t.Fatalf("second record: sequence=%d found=%v err=%v", record.Sequence(), found, err)
	}
	assertLastSequence(t, work, 2, newRun.IndexInfoText)
	online.Close()

	// A separate seed-only run re-puts the same sequence.
	secondClient := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work, Port: 34570})
	var seedOnlyOut, seedOnlyErr bytes.Buffer
	seedOnly, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      secondClient,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &seedOnlyOut,
		Stderr:      &seedOnlyErr,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer seedOnly.Close()
	if err := seedOnly.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	record, found, err = feed.GetRecord(context.Background(), secondClient, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 2 {
		t.Fatalf("seed-only restart: sequence=%d found=%v err=%v", record.Sequence(), found, err)
	}
	assertLastSequence(t, work, 2, newRun.IndexInfoText)
}

func TestTOOT38DHTOutageKeepsSeedingAndRetries(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	fakeSwarm.DHT.SetFault(errors.New("DHT unreachable"))
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()

	if !strings.Contains(stderr.String(), "DHT record") {
		t.Fatalf("stderr does not report the DHT failure:\n%s", stderr.String())
	}
	if !strings.Contains(stdout.String(), "record sequence: 1 (DHT put pending)") {
		t.Fatalf("stdout does not show the pending record:\n%s", stdout.String())
	}
	assertLastSequence(t, work, 0, "")
	// The index is still seeded while the DHT is down.
	if _, err := client.FetchMetadata(context.Background(), published.IndexInfoHash); err != nil {
		t.Fatalf("index is not seeded during the outage: %v", err)
	}
	if online.seededDatasets != len(published.Datasets) {
		t.Fatalf("seeded %d datasets during the outage, want %d", online.seededDatasets, len(published.Datasets))
	}

	online.Close()
	fakeSwarm.DHT.SetFault(nil)
	// A new process retries the same reserved sequence, not one above it.
	online = startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 1 {
		t.Fatalf("record after recovery: sequence=%d found=%v err=%v", record.Sequence(), found, err)
	}
	assertLastSequence(t, work, 1, published.IndexInfoText)
}

// intervalClock hands each new re-put ticker's interval to the test, which
// then decides when it fires.
type intervalClock struct {
	intervals chan time.Duration
	ch        chan time.Time
}

func (c *intervalClock) Now() time.Time { return testNow }

func (c *intervalClock) NewTicker(d time.Duration) Ticker {
	if d == dhtTimeout {
		return &onlineTestTicker{} // never fires
	}
	c.intervals <- d
	return &onlineTestTicker{ch: c.ch}
}

// TestTOOT38OutageIsRetriedSooner recovers inside one running process, and
// checks the design's timing: 30 minutes after a failed put, an hour after a
// successful one.
func TestTOOT38OutageIsRetriedSooner(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	fakeSwarm.DHT.SetFault(errors.New("DHT unreachable"))
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	fakeSwarm.DHT.SetFault(nil)

	clock := &intervalClock{intervals: make(chan time.Duration), ch: make(chan time.Time)}
	online.clock = clock
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- online.Wait(ctx) }()
	next := func() time.Duration {
		t.Helper()
		select {
		case d := <-clock.intervals:
			return d
		case <-time.After(10 * time.Second):
			t.Fatal("no new ticker")
			return 0
		}
	}
	if got := next(); got != 30*time.Minute {
		t.Fatalf("wait after a failed put = %v, want 30m", got)
	}
	clock.ch <- testNow
	// The dataset pass and then the main loop both start a ticker.
	for _, name := range []string{"dataset pass", "main loop"} {
		if got := next(); got != time.Hour {
			t.Fatalf("%s wait after a successful put = %v, want 1h", name, got)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 1 {
		t.Fatalf("record after recovery: sequence=%d found=%v err=%v", record.Sequence(), found, err)
	}
}

func TestTOOT38RunStopsCleanly(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	clock := &onlineTestClock{now: testNow}
	stdout := &lockedBuffer{}
	stderr := &lockedBuffer{}
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       clock,
		Stdout:      stdout,
		Stderr:      stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- online.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(stdout.String(), "feed address:") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop on cancellation")
	}
	if _, err := index.VerifyDirectory(idAddress(t, id), filepath.Join(work, IndexDirectory), testNow); err != nil {
		t.Fatalf("work directory does not verify after stop: %v", err)
	}
	// Run released the writer lock.
	reopened, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Lock(); err != nil {
		t.Fatalf("lock was not released: %v", err)
	}
	_ = reopened.Unlock()
}

func countEvent(events []string, want string) int {
	count := 0
	for _, event := range events {
		if event == want {
			count++
		}
	}
	return count
}

func assertLastSequence(t *testing.T, work string, sequence int64, indexText string) {
	t.Helper()
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	state, ok, err := readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: ok=%v err=%v", ok, err)
	}
	if state.LastRecordSequence != sequence {
		t.Fatalf("last record sequence = %d, want %d", state.LastRecordSequence, sequence)
	}
	if state.LastRecordIndex != indexText {
		t.Fatalf("last record index = %q, want %q", state.LastRecordIndex, indexText)
	}
}

func TestTOOT38RecordReservationSurvivesSaveFailure(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	clock := &onlineTestClock{now: testNow}
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, clock, &stdout, &stderr)
	online.Close()

	// A second publish builds a different index. Make the record save fail
	// after the fake DHT accepted the put, which is the dangerous window.
	writeTestFile(t, filepath.Join(source, "second.txt"), bytes.Repeat([]byte("S"), 100), 0o644)
	options := id.options(source, work)
	options.NoSeed = true
	second, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(work, recordItemFileName)
	if _, err := os.ReadFile(recordPath); err != nil {
		t.Fatal(err)
	}
	// Make the record save fail after the fake DHT accepted the put. The
	// old record stays readable, as it would after a failed replace.
	online, err = OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
		saveItem: func(*WorkDir, string, feed.Item) error {
			return errors.New("injected record save failure")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	online.Close()
	state := readOnlineTestState(t, work)
	if state.LastRecordSequence != 1 || state.LastRecordIndex != first.IndexInfoText {
		t.Fatalf("failed save advanced the last put: %+v", state)
	}
	if state.NextRecordSequence != 2 || state.NextRecordIndex != second.IndexInfoText {
		t.Fatalf("reservation was not kept: %+v", state)
	}

	// Restore the old record as if the save had never happened, then publish
	// a third index. The reserved sequence 2 may have been put, so the new
	// record must use 3 rather than reusing 2 for a different value.
	// A no-op offline run keeps the reservation exactly as it is.
	noop, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if !noop.NothingNew {
		t.Fatal("no-op publish had something new")
	}
	state = readOnlineTestState(t, work)
	if state.NextRecordSequence != 2 || state.NextRecordIndex != second.IndexInfoText {
		t.Fatalf("no-op changed the reservation: %+v", state)
	}
	// Restarting on the same index re-puts sequence 2, not 3.
	online, err = OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	online.Close()
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 2 || record.IndexInfoHash != second.IndexInfoHash {
		t.Fatalf("same-index retry = sequence %d index %x found=%v err=%v", record.Sequence(), record.IndexInfoHash, found, err)
	}

	writeTestFile(t, filepath.Join(source, "third.txt"), bytes.Repeat([]byte("T"), 100), 0o644)
	third, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	online, err = OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	record, found, err = feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found {
		t.Fatalf("GetRecord: found=%v err=%v", found, err)
	}
	if record.Sequence() != 3 || record.IndexInfoHash != third.IndexInfoHash {
		t.Fatalf("record = sequence %d index %x, want 3 and %x", record.Sequence(), record.IndexInfoHash, third.IndexInfoHash)
	}
	state = readOnlineTestState(t, work)
	if state.LastRecordSequence != 3 || state.LastRecordIndex != third.IndexInfoText || state.NextRecordIndex != "" {
		t.Fatalf("state after recovery = %+v", state)
	}
}

func TestTOOT38FeedKeyRotationDoesNotCarryLastRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      first.IndexInfoText,
		NextRecordSequence: 3,
		LastRecordSequence: 2,
		LastRecordIndex:    first.IndexInfoText,
		NextRecordIndex:    first.IndexInfoText,
	}); err != nil {
		t.Fatal(err)
	}

	newFeed := testKey(t, 9)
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
	options := id.options(source, work)
	options.FeedKeyPath = newFeedPath
	options.KeyStatementPaths = []string{statementPath}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatalf("key-statement-only Run: %v", err)
	}
	state := readOnlineTestState(t, work)
	if state.FeedKey != newFeed.PublicKeyText() {
		t.Fatalf("feed key = %s, want %s", state.FeedKey, newFeed.PublicKeyText())
	}
	if state.LastRecordSequence != 0 || state.LastRecordIndex != "" {
		t.Fatalf("old key's last put leaked into the new target: %+v", state)
	}
	if state.NextRecordSequence != 1 || state.NextRecordIndex != "" {
		t.Fatalf("next sequence for the new target = %d (%q), want 1 and no reservation", state.NextRecordSequence, state.NextRecordIndex)
	}

	// Simulate a crash that left the old key's state beside the new
	// index. Online repair must not carry the old sequence over.
	stale, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(stale, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      first.IndexInfoText,
		NextRecordSequence: 3,
		LastRecordSequence: 2,
		LastRecordIndex:    first.IndexInfoText,
		NextRecordIndex:    first.IndexInfoText,
	}); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: newFeedPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
	})
	if err != nil {
		t.Fatalf("OpenOnline after key rotation: %v", err)
	}
	online.Close()
	state = readOnlineTestState(t, work)
	if state.FeedKey != newFeed.PublicKeyText() || state.NextRecordSequence != 1 || state.NextRecordIndex != "" ||
		state.LastRecordSequence != 0 || state.LastRecordIndex != "" {
		t.Fatalf("online repair carried the old key sequence: %+v", state)
	}
}

func readOnlineTestState(t *testing.T, work string) publishState {
	t.Helper()
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	state, ok, err := readPublishState(workDir)
	if err != nil || !ok {
		t.Fatalf("read publish state: ok=%v err=%v", ok, err)
	}
	return state
}

func TestTOOT38SeedOnlyRepairsStaleIndexTorrent(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	oldTorrent, err := os.ReadFile(filepath.Join(work, IndexTorrentFile))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "new.txt"), bytes.Repeat([]byte("N"), 100), 0o644)
	options := id.options(source, work)
	options.NoSeed = true
	second, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after the new index directory was installed but
	// before its index.torrent replaced the old one.
	writeTestFile(t, filepath.Join(work, IndexTorrentFile), oldTorrent, 0o644)

	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatalf("OpenOnline: %v", err)
	}
	defer online.Close()
	if online.indexInfo != second.IndexInfoHash {
		t.Fatalf("online index = %x, want %x", online.indexInfo, second.IndexInfoHash)
	}
	metadata, err := os.ReadFile(filepath.Join(work, IndexTorrentFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := swarm.VerifyMetadata(metadata, second.IndexInfoHash); err != nil {
		t.Fatalf("repaired index torrent: %v", err)
	}
	state := readOnlineTestState(t, work)
	if state.IndexInfoHash != second.IndexInfoText {
		t.Fatalf("state index = %s, want %s", state.IndexInfoHash, second.IndexInfoText)
	}
}

func TestTOOT38AppendSeedsFromSavedDatasetMetadata(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	// An extra file would change a rebuilt torrent's info hash. The saved
	// metadata must still seed the exact dataset ID.
	writeTestFile(t, filepath.Join(work, "datasets", target.ID, "extra"), []byte("extra"), 0o644)
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, target.ID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	result, err := Append(context.Background(), AppendOptions{
		WorkDir:     work,
		EntryPaths:  []string{retirePath},
		NoSeed:      false,
		Client:      client,
		SeedIndex:   toot39SeedIndex(nil),
		FeedKeyPath: id.keyPath,
		Now:         testNow,
	})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	found := false
	for _, resume := range result.SeedResumes {
		if resume.DatasetID == target.ID {
			found = true
			if !resume.SeedingResumed {
				t.Fatalf("dataset %s was not resumed", target.ID)
			}
		}
	}
	if !found {
		t.Fatalf("dataset %s missing from resumes: %+v", target.ID, result.SeedResumes)
	}
}

func TestTOOT38SupersededStatementItemsAreNotReput(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	oldStatement := id.statement
	newStatement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, oldStatement.StatementID(), id.feed.PublicKey(), strings.Repeat("a", 52))
	if err != nil {
		t.Fatal(err)
	}
	newStatement, err = newStatement.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	work := &WorkDir{Root: base}
	terms := []keys.FeedKeyTerm{
		{Statement: oldStatement, StatementID: oldStatement.StatementID(), Sequence: oldStatement.Sequence, FeedKey: id.feed.PublicKey()},
		{Statement: newStatement, StatementID: newStatement.StatementID(), Sequence: newStatement.Sequence, FeedKey: id.feed.PublicKey()},
	}
	online := &Online{
		work: work,
		root: id.root,
		verified: index.DirectoryVerification{
			KeySet: keys.KeySet{
				FeedKeyHistory:       terms,
				KeyHistoryStatements: []keys.Statement{oldStatement, newStatement},
			},
			KeyStatements: []keys.Statement{oldStatement, newStatement},
		},
	}
	oldPath := filepath.Join(base, "old.dht-item")
	saveStatementItemFile(t, oldPath, id.root.RootHash(), oldStatement, id.operator, 1)
	if items, err := online.statementItems(); err != nil || len(items) != 0 {
		t.Fatalf("old item was selected without the new item file: %d, %v", len(items), err)
	}
	newPath := filepath.Join(base, "new.dht-item")
	saveStatementItemFile(t, newPath, id.root.RootHash(), newStatement, id.operator, 2)
	items, err := online.statementItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("selected %d items, want only the newest", len(items))
	}
	statementBytes, err := feed.ParseStatementValue(items[0].Value)
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.ParseStatement(statementBytes)
	if err != nil {
		t.Fatal(err)
	}
	if statement.StatementID() != newStatement.StatementID() {
		t.Fatalf("selected %s, want %s", statement.StatementID(), newStatement.StatementID())
	}
}

func saveStatementItemFile(t *testing.T, path string, root [32]byte, statement keys.Statement, signer keys.Key, transport int64) {
	t.Helper()
	salt, err := feed.StatementSalt(root, statement.Kind)
	if err != nil {
		t.Fatal(err)
	}
	value := feed.EncodeStatementValue(statement.Encode())
	signature := signer.Sign(swarm.SigningBytes(salt, transport, value))
	item := feed.Item{Salt: salt, Sequence: transport, Value: value}
	copy(item.Key[:], signer.PublicKey())
	copy(item.Signature[:], signature)
	if err := feed.SaveItem(path, item); err != nil {
		t.Fatal(err)
	}
}

func TestTOOT38IgnoredStatementDoesNotSuppressValidItem(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	valid := id.statement
	bad, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, valid.StatementID(), id.feed.PublicKey(), strings.Repeat("a", 52))
	if err != nil {
		t.Fatal(err)
	}
	// A trustee signature is not the operator authorization this kind
	// needs, so the resolver ignores the statement.
	bad, err = bad.AddSignatureChecked(testKey(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	work := &WorkDir{Root: base}
	online := &Online{
		work: work,
		root: id.root,
		verified: index.DirectoryVerification{
			KeySet: keys.KeySet{
				FeedKeyHistory: []keys.FeedKeyTerm{{
					Statement: valid, StatementID: valid.StatementID(), Sequence: valid.Sequence, FeedKey: id.feed.PublicKey(),
				}},
				KeyHistoryStatements: []keys.Statement{valid},
			},
			KeyStatements: []keys.Statement{valid, bad},
		},
	}
	saveStatementItemFile(t, filepath.Join(base, "valid.dht-item"), id.root.RootHash(), valid, id.operator, 1)
	items, err := online.statementItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("selected %d items, want the valid one", len(items))
	}
}

func TestTOOT38FollowingRecordSequenceStopsAtMax(t *testing.T) {
	if got := followingRecordSequence(maxRecordSequence); got != maxRecordSequence {
		t.Fatalf("followingRecordSequence(max) = %d", got)
	}
	if got := followingRecordSequence(maxRecordSequence - 1); got != maxRecordSequence {
		t.Fatalf("followingRecordSequence(max-1) = %d", got)
	}
}

func TestTOOT38MaxSequenceRePutKeepsStateUsable(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	record, err := feed.SignRecord(id.root.RootHash(), published.IndexInfoHash, maxRecordSequence, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, recordItemFileName), record); err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      published.IndexInfoText,
		NextRecordSequence: maxRecordSequence,
		LastRecordSequence: maxRecordSequence,
		LastRecordIndex:    published.IndexInfoText,
	}); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatalf("OpenOnline at max sequence: %v", err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("Start at max sequence: %v", err)
	}
	online.Close()
	if !online.recordPut {
		t.Fatal("the max-sequence record was not re-put")
	}
	put, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || put.Sequence() != maxRecordSequence {
		t.Fatalf("DHT record: sequence=%d found=%v err=%v, want the maximum", put.Sequence(), found, err)
	}
	state := readOnlineTestState(t, work)
	if state.LastRecordSequence != maxRecordSequence || state.NextRecordSequence != maxRecordSequence {
		t.Fatalf("state after max re-put = %+v", state)
	}
}

func TestTOOT38AppendKeepsSeedingAfterRecordFailure(t *testing.T) {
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
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	fakeSwarm.DHT.SetFault(errors.New("DHT unavailable"))
	called := false
	result, err := Append(context.Background(), AppendOptions{
		WorkDir:     work,
		EntryPaths:  []string{retirePath},
		NoSeed:      false,
		Client:      client,
		SeedIndex:   toot39SeedIndex(nil),
		FeedKeyPath: id.keyPath,
		Now:         testNow,
		AfterOnline: func(context.Context, swarm.Client, AppendResult) error {
			called = true
			return nil
		},
	})
	if err == nil {
		t.Fatal("Append succeeded despite the DHT failure")
	}
	if !result.IndexSeeded {
		t.Fatal("Append did not report that the index was seeded")
	}
	if result.SeedErrors {
		t.Fatal("a record failure was reported as a dataset seeding failure")
	}
	if !slices.ContainsFunc(result.SeedResumes, func(d DeletedDataset) bool {
		return d.DatasetID == published.Datasets[0].ID && d.SeedingResumed
	}) {
		t.Fatalf("the retired dataset is not seeded after the record failure: %+v", result.SeedResumes)
	}
	if !called {
		t.Fatal("AfterOnline did not run after the record failure")
	}
}

func TestTOOT38SeedOnlyRebuildsLostPublishState(t *testing.T) {
	for _, mode := range []string{"missing", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "demo")
			work := filepath.Join(base, "work")
			makeWorkedSource(t, source)
			id := makeIdentity(t, base)
			if _, err := Run(context.Background(), id.options(source, work)); err != nil {
				t.Fatal(err)
			}
			putStatementItem(t, work, id)
			fakeSwarm := swarm.NewFakeSwarm()
			client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
			clock := &onlineTestClock{now: testNow}
			var stdout, stderr bytes.Buffer
			online := startOnlineForTest(t, work, id.keyPath, client, clock, &stdout, &stderr)
			online.Close()
			statePath := filepath.Join(work, PublishStateFile)
			if mode == "missing" {
				if err := os.Remove(statePath); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(statePath, []byte("not publish state\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			online, err := OpenOnline(OnlineOptions{
				WorkDir:     work,
				FeedKeyPath: id.keyPath,
				Client:      client,
				Clock:       &onlineTestClock{now: testNow},
				Stdout:      &stdout,
				Stderr:      &stderr,
			})
			if err != nil {
				t.Fatalf("OpenOnline with %s state: %v", mode, err)
			}
			if err := online.Start(context.Background()); err != nil {
				t.Fatalf("Start with %s state: %v", mode, err)
			}
			online.Close()
			state := readOnlineTestState(t, work)
			if state.LastRecordSequence != 1 {
				t.Fatalf("state after %s recovery = %+v", mode, state)
			}
			record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
			if err != nil || !found || record.Sequence() != 1 {
				t.Fatalf("record after %s recovery: seq=%d found=%v err=%v", mode, record.Sequence(), found, err)
			}
		})
	}
}

func TestTOOT38SeedOnlyRefusesSymlinkedIndex(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	realIndex := filepath.Join(work, "index-real")
	if err := os.Rename(filepath.Join(work, IndexDirectory), realIndex); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realIndex, filepath.Join(work, IndexDirectory)); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	_, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work}),
		Clock:       &onlineTestClock{now: testNow},
	})
	if err == nil || !strings.Contains(err.Error(), "not a real directory") {
		t.Fatalf("OpenOnline with symlinked index: %v", err)
	}
}

type stopFailClient struct {
	*swarm.FakeClient
	fail [20]byte
}

func (c *stopFailClient) StopSeeding(id [20]byte) error {
	if id == c.fail {
		return errors.New("injected stop failure")
	}
	return c.FakeClient.StopSeeding(id)
}

func TestTOOT38AppendReportsDatasetReconciliationErrors(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	targetID, err := parseDatasetID(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	deleteEntry := toot39SignOperatorEntry(t, index.KindDelete, head.Head, target.ID, id.operator)
	deletePath := filepath.Join(base, "delete.entry")
	toot39WriteEntryFile(t, deletePath, deleteEntry)
	fakeSwarm := swarm.NewFakeSwarm()
	client := &stopFailClient{
		FakeClient: fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work}),
		fail:       targetID,
	}
	defer client.Close()
	called := false
	result, err := Append(context.Background(), AppendOptions{
		WorkDir:     work,
		EntryPaths:  []string{deletePath},
		NoSeed:      false,
		Client:      client,
		SeedIndex:   toot39SeedIndex(nil),
		FeedKeyPath: id.keyPath,
		Now:         testNow,
		AfterOnline: func(_ context.Context, _ swarm.Client, result AppendResult) error {
			called = true
			if !result.SeedErrors {
				t.Error("SeedErrors is false after a failed stop")
			}
			return nil
		},
	})
	if err == nil {
		t.Fatal("Append succeeded despite the stop failure")
	}
	if !result.SeedErrors || !result.IndexSeeded {
		t.Fatalf("result = %+v, want SeedErrors and IndexSeeded", result)
	}
	if !called {
		t.Fatal("AfterOnline did not run")
	}
}

func TestTOOT38LostRecordCacheKeepsSameSequence(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()
	if err := os.Remove(filepath.Join(work, recordItemFileName)); err != nil {
		t.Fatal(err)
	}
	// Force the restart to re-put the record, not merely read the copy the
	// fake DHT still holds.
	fakeSwarm.DHT.LoseAll()
	online = startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found {
		t.Fatalf("GetRecord: found=%v err=%v", found, err)
	}
	if record.Sequence() != 1 || record.IndexInfoHash != published.IndexInfoHash {
		t.Fatalf("record after losing the cache = sequence %d index %x", record.Sequence(), record.IndexInfoHash)
	}
	state := readOnlineTestState(t, work)
	if state.LastRecordSequence != 1 || state.NextRecordSequence != 2 {
		t.Fatalf("state after re-signing the same index = %+v", state)
	}
}

func TestTOOT38RootItemFailureIsRetried(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	// The offline publish wrote a valid root.item; remove it so the
	// injected save failure is what the online half must retry.
	if err := os.Remove(filepath.Join(work, rootItemFileName)); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	failRoot := true
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
		saveItem: func(work *WorkDir, name string, item feed.Item) error {
			if name == rootItemFileName && failRoot {
				return errors.New("injected root save failure")
			}
			return saveWorkItem(work, name, item)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if online.haveRoot {
		t.Fatal("root item unexpectedly saved during the failure")
	}
	failRoot = false
	online.republish(context.Background())
	if !online.haveRoot {
		t.Fatal("root item was not retried")
	}
	if _, found, err := feed.GetRootItem(context.Background(), client, mustAddress(t, id)); err != nil || !found {
		t.Fatalf("root item after retry: found=%v err=%v", found, err)
	}
}

func TestTOOT38InterruptDuringStartupIsClean(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := online.Run(ctx); err != nil {
		t.Fatalf("Run with a cancelled context: %v", err)
	}
}

// recordingStopClient records the torrents the client was told to stop and
// every torrent it was given to seed.
type recordingStopClient struct {
	*swarm.FakeClient
	stops [][20]byte
	seeds [][20]byte
}

func (c *recordingStopClient) StopSeeding(id [20]byte) error {
	c.stops = append(c.stops, id)
	return c.FakeClient.StopSeeding(id)
}

func (c *recordingStopClient) SeedNamed(ctx context.Context, dir, name string, pieceLength int64) (swarm.Torrent, error) {
	torrent, err := c.FakeClient.SeedNamed(ctx, dir, name, pieceLength)
	c.seeds = append(c.seeds, torrent.InfoHash)
	return torrent, err
}

func (c *recordingStopClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	torrent, err := c.FakeClient.SeedTorrent(ctx, metadata, dir)
	c.seeds = append(c.seeds, torrent.InfoHash)
	return torrent, err
}

func TestTOOT38WrongRebuiltDatasetTorrentIsNeverSeeded(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	targetID, err := parseDatasetID(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Remove the saved metadata and add a file. The fallback rebuild has a
	// different info hash and must never reach the client.
	if err := os.Remove(filepath.Join(work, "torrents", target.ID+".torrent")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(work, "datasets", target.ID, "extra"), []byte("extra"), 0o644)
	client := &recordingStopClient{FakeClient: swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})}
	defer client.Close()
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	listed := map[[20]byte]bool{published.IndexInfoHash: true}
	for _, dataset := range published.Datasets[1:] {
		infoHash, err := parseDatasetID(dataset.ID)
		if err != nil {
			t.Fatal(err)
		}
		listed[infoHash] = true
	}
	for _, seeded := range client.seeds {
		if !listed[seeded] {
			t.Fatalf("client was given torrent %x, which the index does not list with these files", seeded)
		}
	}
	if len(client.seeds) != len(listed) {
		t.Fatalf("seeded %d torrents, want the index and the %d intact datasets", len(client.seeds), len(listed)-1)
	}
	if !slices.Contains(client.stops, targetID) {
		t.Fatalf("stops = %x, want the listed dataset ID %s", client.stops, target.ID)
	}
	if !strings.Contains(stderr.String(), "no longer hash to their dataset ID") {
		t.Fatalf("stderr does not report the changed dataset:\n%s", stderr.String())
	}
}

func TestTOOT38RootItemHintSurvivesStateRebuild(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()
	rootItemPath := filepath.Join(work, rootItemFileName)
	originalRootItem, err := os.ReadFile(rootItemPath)
	if err != nil {
		t.Fatal(err)
	}

	newFeed := testKey(t, 9)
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
	options := id.options(source, work)
	options.FeedKeyPath = newFeedPath
	options.KeyStatementPaths = []string{statementPath}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatalf("rotate feed key: %v", err)
	}

	// Lose the state cache, then rebuild it with an offline publish. The
	// old code used the current key as the hint and would later replace
	// root.item with one for the new hint.
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatalf("rebuild publish state: %v", err)
	}
	if after, err := os.ReadFile(rootItemPath); err != nil || !bytes.Equal(after, originalRootItem) {
		t.Fatalf("offline publish changed root.item: %v", err)
	}

	online, err = OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: newFeedPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatalf("OpenOnline: %v", err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	online.Close()
	wantAddress, err := mustAddress(t, id).Text()
	if err != nil {
		t.Fatal(err)
	}
	if got := online.address.String(); got != wantAddress {
		t.Fatalf("address = %s, want the original hint %s", got, wantAddress)
	}
	if after, err := os.ReadFile(rootItemPath); err != nil || !bytes.Equal(after, originalRootItem) {
		t.Fatalf("online run replaced the old-hint root.item: %v", err)
	}
}

func TestTOOT38ForeignStatementDoesNotSuppressValidItem(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	trustees := []keys.Key{testKey(t, 1), testKey(t, 2), testKey(t, 3)}
	newOperator := testKey(t, 6)
	local, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 1, id.root.StatementID(), newOperator.PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	otherRoot, err := keys.NewRootStatement(id.root.TrusteeKeys, id.root.OperatorKey, "open", bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := keys.NewOperatorKeyStatement(otherRoot.StatementID(), 2, otherRoot.StatementID(), newOperator.PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	for _, signer := range trustees {
		local, err = local.AddSignatureChecked(signer)
		if err != nil {
			t.Fatal(err)
		}
		foreign, err = foreign.AddSignatureChecked(signer)
		if err != nil {
			t.Fatal(err)
		}
	}
	work := &WorkDir{Root: base}
	online := &Online{
		work: work,
		root: id.root,
		verified: index.DirectoryVerification{
			KeySet: keys.KeySet{
				OperatorKey:          id.root.OperatorKey,
				TrusteeKeys:          id.root.TrusteeKeys,
				KeyHistoryStatements: []keys.Statement{local},
			},
			KeyStatements: []keys.Statement{local, foreign},
		},
	}
	saveStatementItemFile(t, filepath.Join(base, "local.dht-item"), id.root.RootHash(), local, trustees[0], 1)
	items, err := online.statementItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("selected %d items, want the local one", len(items))
	}
	statementBytes, err := feed.ParseStatementValue(items[0].Value)
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.ParseStatement(statementBytes)
	if err != nil {
		t.Fatal(err)
	}
	if statement.StatementID() != local.StatementID() {
		t.Fatalf("selected %s, want local %s", statement.StatementID(), local.StatementID())
	}
}

func TestTOOT38CommittedWriteErrorOnlyIgnoresDirectorySync(t *testing.T) {
	if err := committedWriteError(io.Discard, fmt.Errorf("%w: test", errDirectorySync)); err != nil {
		t.Fatalf("directory sync error was not treated as committed: %v", err)
	}
	other := errors.New("other")
	if err := committedWriteError(io.Discard, other); !errors.Is(err, other) {
		t.Fatalf("unrelated error = %v, want the original", err)
	}
}

func TestTOOT38OfflineRotationKeepsOriginalHint(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	// The offline first publish writes root.item, so a later feed-key
	// rotation keeps the original address hint.
	newFeed := testKey(t, 9)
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
	options := id.options(source, work)
	options.FeedKeyPath = newFeedPath
	options.KeyStatementPaths = []string{statementPath}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	checkHint := func(label string) {
		t.Helper()
		state := readOnlineTestState(t, work)
		address, err := keys.ParseFeedAddress(state.Address)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if !bytes.Equal(address.FeedKeyHint, id.feed.PublicKey()) {
			t.Fatalf("%s: hint = %s, want the original feed key", label, keys.EncodePublicKey(address.FeedKeyHint))
		}
	}

	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatalf("offline state rebuild: %v", err)
	}
	checkHint("offline rebuild")

	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: newFeedPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatalf("OpenOnline: %v", err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	online.Close()
	checkHint("online rebuild")
}

func TestTOOT38WrongFeedStateIsRebuilt(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	otherRoot, err := keys.NewRootStatement(id.root.TrusteeKeys, id.root.OperatorKey, "open", bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}
	otherAddress, err := keys.NewFeedAddress(otherRoot.Bytes(), id.feed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            otherAddress.String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      "0000000000000000000000000000000000000000",
		NextRecordSequence: 5,
	}); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatalf("OpenOnline with wrong-feed state: %v", err)
	}
	online.Close()
	state := readOnlineTestState(t, work)
	address, err := keys.ParseFeedAddress(state.Address)
	if err != nil {
		t.Fatal(err)
	}
	if !address.VerifyRootStatement(id.rootBytes) {
		t.Fatalf("rebuilt state names another feed: %s", state.Address)
	}
	if state.NextRecordSequence != 1 {
		t.Fatalf("next record sequence = %d, want 1", state.NextRecordSequence)
	}
}

func TestTOOT38ReservationSyncFailureDoesNotPut(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()
	writeTestFile(t, filepath.Join(source, "new.txt"), bytes.Repeat([]byte("N"), 100), 0o644)
	options := id.options(source, work)
	options.NoSeed = true
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}

	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatalf("OpenOnline: %v", err)
	}
	originalSync := syncDirectory
	syncDirectory = func(string) error { return fmt.Errorf("%w: injected", errDirectorySync) }
	defer func() { syncDirectory = originalSync }()
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 1 {
		t.Fatalf("record changed despite the reservation failure: seq=%d found=%v err=%v", record.Sequence(), found, err)
	}
	syncDirectory = originalSync
	online.republish(context.Background())
	record, found, err = feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found || record.Sequence() != 2 {
		t.Fatalf("record after retry = seq=%d found=%v err=%v", record.Sequence(), found, err)
	}
	online.Close()
}

func TestTOOT38NewIndexUsesDHTSequence(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()
	// Another copy of the archive advanced the record beyond the local
	// state. The next new index must continue from the DHT sequence.
	ahead, err := feed.SignRecord(id.root.RootHash(), first.IndexInfoHash, 5, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(context.Background(), client, ahead.Item); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "new.txt"), bytes.Repeat([]byte("N"), 100), 0o644)
	options := id.options(source, work)
	options.NoSeed = true
	second, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	online = startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found {
		t.Fatalf("GetRecord: found=%v err=%v", found, err)
	}
	if record.Sequence() != 6 || record.IndexInfoHash != second.IndexInfoHash {
		t.Fatalf("record = sequence %d index %x, want 6 and %x", record.Sequence(), record.IndexInfoHash, second.IndexInfoHash)
	}
}

func TestTOOT38LostCachesUseDHTCurrentRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()
	ahead, err := feed.SignRecord(id.root.RootHash(), published.IndexInfoHash, 5, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(context.Background(), client, ahead.Item); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, recordItemFileName)); err != nil {
		t.Fatal(err)
	}
	online = startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
	if err != nil || !found {
		t.Fatalf("GetRecord: found=%v err=%v", found, err)
	}
	if record.Sequence() != 5 || record.IndexInfoHash != published.IndexInfoHash {
		t.Fatalf("record after cache loss = sequence %d index %x, want 5", record.Sequence(), record.IndexInfoHash)
	}
}

func TestTOOT38ReservationRetryChecksDHT(t *testing.T) {
	for _, test := range []struct {
		name      string
		sameValue bool
		wantSeq   int64
	}{
		{name: "same value", sameValue: true, wantSeq: 6},
		{name: "different value", sameValue: false, wantSeq: 7},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "demo")
			work := filepath.Join(base, "work")
			makeWorkedSource(t, source)
			id := makeIdentity(t, base)
			first, err := Run(context.Background(), id.options(source, work))
			if err != nil {
				t.Fatal(err)
			}
			putStatementItem(t, work, id)
			fakeSwarm := swarm.NewFakeSwarm()
			client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
			var stdout, stderr bytes.Buffer
			online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
			online.Close()
			writeTestFile(t, filepath.Join(source, "new.txt"), bytes.Repeat([]byte("N"), 100), 0o644)
			options := id.options(source, work)
			options.NoSeed = true
			second, err := Run(context.Background(), options)
			if err != nil {
				t.Fatal(err)
			}

			otherIndex := [20]byte{}
			for i := range otherIndex {
				otherIndex[i] = 9
			}
			valueIndex := otherIndex
			if test.sameValue {
				valueIndex = second.IndexInfoHash
			}
			other, err := feed.SignRecord(id.root.RootHash(), valueIndex, 6, id.feed)
			if err != nil {
				t.Fatal(err)
			}
			if err := feed.PutRecord(context.Background(), client, other.Item); err != nil {
				t.Fatal(err)
			}
			workDir, err := OpenWorkDir(work, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := writePublishState(workDir, publishState{
				Address:            mustAddress(t, id).String(),
				FeedKey:            id.feed.PublicKeyText(),
				IndexInfoHash:      second.IndexInfoText,
				NextRecordSequence: 6,
				NextRecordIndex:    second.IndexInfoText,
				LastRecordSequence: 5,
				LastRecordIndex:    first.IndexInfoText,
			}); err != nil {
				t.Fatal(err)
			}
			online, err = OpenOnline(OnlineOptions{
				WorkDir:     work,
				FeedKeyPath: id.keyPath,
				Client:      client,
				Clock:       &onlineTestClock{now: testNow},
				Stdout:      &stdout,
				Stderr:      &stderr,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := online.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			online.Close()
			record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
			if err != nil || !found {
				t.Fatalf("GetRecord: found=%v err=%v", found, err)
			}
			if record.Sequence() != test.wantSeq || record.IndexInfoHash != second.IndexInfoHash {
				t.Fatalf("record = sequence %d index %x, want %d and %x", record.Sequence(), record.IndexInfoHash, test.wantSeq, second.IndexInfoHash)
			}
		})
	}
}

func TestTOOT38PublishRebuildsWrongFeedState(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	otherRoot, err := keys.NewRootStatement(id.root.TrusteeKeys, id.root.OperatorKey, "open", bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}
	otherAddress, err := keys.NewFeedAddress(otherRoot.Bytes(), id.feed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            otherAddress.String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      "0000000000000000000000000000000000000000",
		NextRecordSequence: 5,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatalf("publish with wrong-feed state: %v", err)
	}
	state := readOnlineTestState(t, work)
	address, err := keys.ParseFeedAddress(state.Address)
	if err != nil {
		t.Fatal(err)
	}
	if !address.VerifyRootStatement(id.rootBytes) {
		t.Fatalf("state still names another feed: %s", state.Address)
	}
	if state.NextRecordSequence != 1 {
		t.Fatalf("next record sequence = %d, want 1", state.NextRecordSequence)
	}
}

func TestTOOT38ReconcilePicksUpRestoredDataset(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !online.seededIDs[target.ID] {
		t.Fatalf("dataset %s was not marked seeded", target.ID)
	}
	dir := filepath.Join(work, "datasets", target.ID)
	aside := filepath.Join(work, "datasets", target.ID+".aside")
	if err := os.Rename(dir, aside); err != nil {
		t.Fatal(err)
	}
	online.reconcileDatasets(context.Background())
	if online.seededIDs[target.ID] {
		t.Fatal("missing dataset is still marked seeded")
	}
	if err := os.Rename(aside, dir); err != nil {
		t.Fatal(err)
	}
	online.reconcileDatasets(context.Background())
	if !online.seededIDs[target.ID] {
		t.Fatal("restored dataset was not seeded again")
	}
}

func TestTOOT38SameIndexRePutUsesHigherDHTSequence(t *testing.T) {
	for _, test := range []struct {
		name      string
		sameIndex bool
		wantSeq   int64
	}{
		{name: "same index", sameIndex: true, wantSeq: 5},
		{name: "other index", sameIndex: false, wantSeq: 6},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "demo")
			work := filepath.Join(base, "work")
			makeWorkedSource(t, source)
			id := makeIdentity(t, base)
			published, err := Run(context.Background(), id.options(source, work))
			if err != nil {
				t.Fatal(err)
			}
			putStatementItem(t, work, id)
			fakeSwarm := swarm.NewFakeSwarm()
			client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
			var stdout, stderr bytes.Buffer
			online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
			online.Close()
			index := published.IndexInfoHash
			if !test.sameIndex {
				for i := range index {
					index[i] = 9
				}
			}
			ahead, err := feed.SignRecord(id.root.RootHash(), index, 5, id.feed)
			if err != nil {
				t.Fatal(err)
			}
			if err := feed.PutRecord(context.Background(), client, ahead.Item); err != nil {
				t.Fatal(err)
			}
			online = startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
			defer online.Close()
			record, found, err := feed.GetRecord(context.Background(), client, id.root.RootHash(), id.feed.PublicKey(), nil)
			if err != nil || !found {
				t.Fatalf("GetRecord: found=%v err=%v", found, err)
			}
			if record.Sequence() != test.wantSeq || record.IndexInfoHash != published.IndexInfoHash {
				t.Fatalf("record = sequence %d index %x, want %d and %x", record.Sequence(), record.IndexInfoHash, test.wantSeq, published.IndexInfoHash)
			}
		})
	}
}

func TestTOOT38ReissuedHintIsPreserved(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	secondKey := testKey(t, 8)
	secondPath := filepath.Join(base, "second.key")
	if err := secondKey.Save(secondPath); err != nil {
		t.Fatal(err)
	}
	secondStatement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), secondKey.PublicKey(), first.HeadEntryHash)
	if err != nil {
		t.Fatal(err)
	}
	secondStatement, err = secondStatement.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	secondPathStmt := filepath.Join(base, "second-statement.txt")
	writeTestFile(t, secondPathStmt, secondStatement.Encode(), 0o644)
	secondOptions := id.options(source, work)
	secondOptions.FeedKeyPath = secondPath
	secondOptions.KeyStatementPaths = []string{secondPathStmt}
	second, err := Run(context.Background(), secondOptions)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate state written while K2 was current, then rotate to K3.
	staleAddress, err := keys.NewFeedAddress(id.rootBytes, secondKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            staleAddress.String(),
		FeedKey:            secondKey.PublicKeyText(),
		IndexInfoHash:      second.IndexInfoText,
		NextRecordSequence: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeFeedAddress(workDir, staleAddress.String()); err != nil {
		t.Fatal(err)
	}
	// The reissued address is only usable after the rotation if the
	// root item signed by the old hint key is present.
	staleRootItem, err := feed.SignRootItem(staleAddress, id.root, secondKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveWorkItem(workDir, rootItemFileName, staleRootItem); err != nil {
		t.Fatal(err)
	}
	thirdKey := testKey(t, 9)
	thirdPath := filepath.Join(base, "third.key")
	if err := thirdKey.Save(thirdPath); err != nil {
		t.Fatal(err)
	}
	thirdStatement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 3, secondStatement.StatementID(), thirdKey.PublicKey(), second.HeadEntryHash)
	if err != nil {
		t.Fatal(err)
	}
	thirdStatement, err = thirdStatement.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	thirdPathStmt := filepath.Join(base, "third-statement.txt")
	writeTestFile(t, thirdPathStmt, thirdStatement.Encode(), 0o644)
	thirdOptions := id.options(source, work)
	thirdOptions.FeedKeyPath = thirdPath
	thirdOptions.KeyStatementPaths = []string{thirdPathStmt}
	if _, err := Run(context.Background(), thirdOptions); err != nil {
		t.Fatal(err)
	}
	state := readOnlineTestState(t, work)
	address, err := keys.ParseFeedAddress(state.Address)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(address.FeedKeyHint, secondKey.PublicKey()) {
		t.Fatalf("offline hint = %s, want the reissued key", keys.EncodePublicKey(address.FeedKeyHint))
	}

	// The online path must repair the same stale hint, even without a
	// root.item to supply it.
	if err := os.Remove(filepath.Join(work, rootItemFileName)); err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            staleAddress.String(),
		FeedKey:            thirdKey.PublicKeyText(),
		IndexInfoHash:      second.IndexInfoText,
		NextRecordSequence: 2,
	}); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: thirdPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
	})
	if err != nil {
		t.Fatalf("OpenOnline: %v", err)
	}
	online.Close()
	state = readOnlineTestState(t, work)
	address, err = keys.ParseFeedAddress(state.Address)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(address.FeedKeyHint, secondKey.PublicKey()) {
		t.Fatalf("online hint = %s, want the reissued key", keys.EncodePublicKey(address.FeedKeyHint))
	}
}

func TestTOOT38MissingDatasetStopsSeeding(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	targetID, err := parseDatasetID(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	client := &recordingStopClient{FakeClient: swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})}
	defer client.Close()
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	client.stops = nil
	if err := os.RemoveAll(filepath.Join(work, "datasets", target.ID)); err != nil {
		t.Fatal(err)
	}
	online.reconcileDatasets(context.Background())
	found := false
	for _, stopped := range client.stops {
		if stopped == targetID {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing dataset %s was not stopped: %v", target.ID, client.stops)
	}
}

func TestTOOT38StatusShowsPendingAfterDHTFailure(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()

	fakeSwarm.DHT.SetFault(errors.New("DHT unavailable"))
	stdout.Reset()
	stderr.Reset()
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if online.recordPut {
		t.Fatal("record marked as put during the DHT failure")
	}
	if !strings.Contains(stdout.String(), "record sequence: 1 (DHT put pending)") {
		t.Fatalf("stdout does not show the pending record:\n%s", stdout.String())
	}
}

func TestTOOT38SkipSeedMarksOnlyProvidedDatasets(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0].ID
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	online, err := OpenOnline(OnlineOptions{
		WorkDir:        work,
		FeedKeyPath:    id.keyPath,
		Client:         client,
		Clock:          &onlineTestClock{now: testNow},
		SkipSeed:       true,
		SeededDatasets: map[string]string{},
		Stdout:         &bytes.Buffer{},
		Stderr:         &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if online.seededIDs[target] {
		t.Fatal("an unseeded dataset was marked as seeded")
	}
	online.reconcileDatasets(context.Background())
	if !online.seededIDs[target] {
		t.Fatal("reconciliation did not seed the missing dataset")
	}
}

func TestTOOT38AppendRefusesMaxSequenceWithMissingRecord(t *testing.T) {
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
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      published.IndexInfoText,
		NextRecordSequence: maxRecordSequence,
		LastRecordSequence: maxRecordSequence,
		LastRecordIndex:    published.IndexInfoText,
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, recordItemFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	_, err = Append(context.Background(), AppendOptions{
		WorkDir:     work,
		EntryPaths:  []string{retirePath},
		NoSeed:      true,
		FeedKeyPath: id.keyPath,
		Now:         testNow,
	})
	if err == nil || !strings.Contains(err.Error(), "no valid next sequence") {
		t.Fatalf("Append error = %v, want maximum-sequence refusal", err)
	}
}

func TestTOOT38FirstPublishKeepsCurrentKeyHint(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	current := testKey(t, 8)
	currentPath := filepath.Join(base, "current.key")
	if err := current.Save(currentPath); err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 1, id.root.StatementID(), current.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statement, err = statement.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	statementPath := filepath.Join(base, "current-statement.txt")
	writeTestFile(t, statementPath, statement.Encode(), 0o644)
	options := id.options(source, work)
	options.FeedKeyPath = currentPath
	options.KeyStatementPaths = []string{statementPath}
	first, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Address.FeedKeyHint, current.PublicKey()) {
		t.Fatalf("first hint = %s, want current key", keys.EncodePublicKey(first.Address.FeedKeyHint))
	}
	second, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(second.Address.FeedKeyHint, current.PublicKey()) {
		t.Fatalf("second hint = %s, want current key", keys.EncodePublicKey(second.Address.FeedKeyHint))
	}
	// The online half can sign and verify the root item under that hint.
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, currentPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	item, err := feed.LoadItem(filepath.Join(work, rootItemFileName))
	if err != nil {
		t.Fatal(err)
	}
	state := readOnlineTestState(t, work)
	address, err := keys.ParseFeedAddress(state.Address)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := feed.VerifyRootItem(item, address); err != nil {
		t.Fatalf("root.item does not verify for the address: %v", err)
	}
}

func TestTOOT38RebuiltDatasetMetadataIsSaved(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	torrentPath := filepath.Join(work, "torrents", target.ID+".torrent")
	if err := os.Remove(torrentPath); err != nil {
		t.Fatal(err)
	}
	client := swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work})
	defer client.Close()
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	online.Close()
	metadata, err := os.ReadFile(torrentPath)
	if err != nil {
		t.Fatalf("rebuilt metadata was not saved: %v", err)
	}
	want, err := parseDatasetID(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := swarm.VerifyMetadata(metadata, want); err != nil {
		t.Fatalf("saved metadata: %v", err)
	}
	// An extra file no longer changes the dataset's identity.
	writeTestFile(t, filepath.Join(work, "datasets", target.ID, "extra"), []byte("extra"), 0o644)
	online, err = OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("restart with extra file: %v", err)
	}
	if !online.seededIDs[target.ID] {
		t.Fatal("dataset with saved metadata was not seeded")
	}
}

func TestTOOT38AppendRefusesReservedMaxSequenceForAnotherIndex(t *testing.T) {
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
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	otherIndex := strings.Repeat("0", 40)
	if err := writePublishState(workDir, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      published.IndexInfoText,
		NextRecordSequence: maxRecordSequence,
		NextRecordIndex:    otherIndex,
		LastRecordSequence: maxRecordSequence - 1,
		LastRecordIndex:    published.IndexInfoText,
	}); err != nil {
		t.Fatal(err)
	}
	_, err = Append(context.Background(), AppendOptions{
		WorkDir:     work,
		EntryPaths:  []string{retirePath},
		NoSeed:      true,
		FeedKeyPath: id.keyPath,
		Now:         testNow,
	})
	if err == nil || !strings.Contains(err.Error(), "no valid next sequence") {
		t.Fatalf("Append error = %v, want maximum-sequence reservation refusal", err)
	}
}

func TestTOOT38NoopPublishAtMaxSequenceSucceeds(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(id.root.RootHash(), published.IndexInfoHash, maxRecordSequence, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, recordItemFileName), record); err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      published.IndexInfoText,
		NextRecordSequence: maxRecordSequence,
		LastRecordSequence: maxRecordSequence,
		LastRecordIndex:    published.IndexInfoText,
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexTorrentFile)); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("no-op publish at max sequence: %v", err)
	}
	if !result.NothingNew {
		t.Fatal("no-op publish reported something new")
	}
}

func TestTOOT38NoopMaxRebuildsLastFromRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(id.root.RootHash(), published.IndexInfoHash, maxRecordSequence, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, recordItemFileName), record); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatalf("no-op publish with missing state: %v", err)
	}
	state := readOnlineTestState(t, work)
	if state.LastRecordSequence != maxRecordSequence || state.LastRecordIndex != published.IndexInfoText {
		t.Fatalf("rebuilt last record = %+v", state)
	}
	if state.NextRecordSequence != maxRecordSequence {
		t.Fatalf("rebuilt next sequence = %d, want %d", state.NextRecordSequence, maxRecordSequence)
	}
}

func TestTOOT38StateAcceptsLastSequenceWithoutIndex(t *testing.T) {
	id := makeIdentity(t, t.TempDir())
	data := []byte("trumpet-publish-state 1\n" +
		"address=" + mustAddress(t, id).String() + "\n" +
		"feed-key=" + id.feed.PublicKeyText() + "\n" +
		"index=\n" +
		"next-record-sequence=2\n" +
		"last-record-sequence=1\n" +
		"last-record-index=\n")
	state, err := parsePublishState(data)
	if err != nil {
		t.Fatalf("parse error = %v", err)
	}
	if state.LastRecordSequence != 1 || state.LastRecordIndex != "" {
		t.Fatalf("state = %+v, want the last sequence floor preserved", state)
	}
}

type lookupFailClient struct {
	*swarm.FakeClient
}

func (c *lookupFailClient) GetMutable(context.Context, [32]byte, []byte) ([]byte, int64, [64]byte, error) {
	return nil, 0, [64]byte{}, errors.New("injected lookup failure")
}

func TestTOOT38SameIndexRePutSurvivesLookupFailure(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()

	// Reads fail, but the saved same-index record is still safe to put.
	failing := &lookupFailClient{FakeClient: client}
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      failing,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if !online.recordPut {
		t.Fatal("same-index record was not re-put after a lookup failure")
	}
	key := [32]byte{}
	copy(key[:], id.feed.PublicKey())
	_, seq, _, err := client.Fake.GetMutable(context.Background(), key, feed.RecordSalt(id.root.RootHash()))
	if err != nil || seq != 1 {
		t.Fatalf("record after fallback re-put: seq=%d err=%v", seq, err)
	}
}

func TestTOOT38StopErrorClearsSeededMark(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	targetID, err := parseDatasetID(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	client := &stopFailClient{
		FakeClient: swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work}),
		fail:       targetID,
	}
	defer client.Close()
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !online.seededIDs[target.ID] {
		t.Fatal("dataset was not marked seeded")
	}

	add, err := index.NewAdd(id.root.StatementID(), target.ID, target.Name, target.Size, target.Collection, 1, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	deleteEntry, err := index.NewDelete(add.Hash(), target.ID, id.operator)
	if err != nil {
		t.Fatal(err)
	}
	online.verified = index.DirectoryVerification{
		Log: index.Log{Entries: []index.Entry{add, deleteEntry}},
	}
	online.reconcileDatasets(context.Background())
	if online.seededIDs[target.ID] {
		t.Fatal("failed stop left the dataset marked seeded")
	}
}

func TestTOOT38ChainInvalidStatementDoesNotSuppressValidItem(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	trustees := []keys.Key{testKey(t, 1), testKey(t, 2), testKey(t, 3)}
	otherRoot, err := keys.NewRootStatement(id.root.TrusteeKeys, id.root.OperatorKey, "open", bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	bad, err := keys.NewOperatorKeyStatement(id.root.StatementID(), 2, otherRoot.StatementID(), testKey(t, 6).PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	for _, signer := range trustees {
		bad, err = bad.AddSignatureChecked(signer)
		if err != nil {
			t.Fatal(err)
		}
	}
	set := keys.ResolveKeySet(id.root, []keys.ObservedStatement{
		{Statement: id.statement, FirstSeen: testNow},
		{Statement: bad, FirstSeen: testNow},
	}, testNow)
	for _, statement := range set.KeyHistoryStatements {
		if statement.StatementID() == bad.StatementID() {
			t.Fatal("chain-invalid statement is in the resolver's chain")
		}
	}
	work := &WorkDir{Root: base}
	online := &Online{
		work: work,
		root: id.root,
		verified: index.DirectoryVerification{
			KeySet:        set,
			KeyStatements: []keys.Statement{id.statement, bad},
		},
	}
	saveStatementItemFile(t, filepath.Join(base, "valid.dht-item"), id.root.RootHash(), id.statement, id.operator, 1)
	// A transport item can exist for a statement the resolver rejected.
	// It is still signed by a trustee, so the old KeyStatements-based
	// selection would have re-put it.
	saveStatementItemFile(t, filepath.Join(base, "chain-invalid.dht-item"), id.root.RootHash(), bad, testKey(t, 1), 2)
	items, err := online.statementItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("selected %d items, want only the valid one", len(items))
	}
	value, err := feed.ParseStatementValue(items[0].Value)
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.ParseStatement(value)
	if err != nil {
		t.Fatal(err)
	}
	if statement.StatementID() != id.statement.StatementID() {
		t.Fatalf("selected statement = %s, want %s", statement.StatementID(), id.statement.StatementID())
	}
}

func TestTOOT38LookupFailureKeepsHigherReservation(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      published.IndexInfoText,
		NextRecordSequence: 5,
		NextRecordIndex:    published.IndexInfoText,
		LastRecordSequence: 1,
		LastRecordIndex:    published.IndexInfoText,
	}); err != nil {
		t.Fatal(err)
	}
	failing := &lookupFailClient{FakeClient: client}
	online, err = OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      failing,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	online.Close()
	if online.recordPut {
		t.Fatal("record was put while a higher reservation was outstanding")
	}
	state := readOnlineTestState(t, work)
	if state.NextRecordIndex != published.IndexInfoText || state.NextRecordSequence != 5 {
		t.Fatalf("reservation was lost: %+v", state)
	}
}

func TestTOOT38AppendRecoversHintFromFeedAddress(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()

	newFeed := testKey(t, 9)
	newFeedPath := filepath.Join(base, "new-feed.key")
	if err := newFeed.Save(newFeedPath); err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(id.root.StatementID(), 2, id.statement.StatementID(), newFeed.PublicKey(), published.HeadEntryHash)
	if err != nil {
		t.Fatal(err)
	}
	statement, err = statement.AddSignatureChecked(id.operator)
	if err != nil {
		t.Fatal(err)
	}
	statementPath := filepath.Join(base, "rotate.txt")
	writeTestFile(t, statementPath, statement.Encode(), 0o644)
	options := id.options(source, work)
	options.FeedKeyPath = newFeedPath
	options.KeyStatementPaths = []string{statementPath}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, PublishStateFile)); err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	if _, err := Append(context.Background(), AppendOptions{
		WorkDir:     work,
		EntryPaths:  []string{retirePath},
		NoSeed:      true,
		FeedKeyPath: newFeedPath,
		Now:         testNow,
	}); err != nil {
		t.Fatalf("Append with lost state: %v", err)
	}
	state := readOnlineTestState(t, work)
	address, err := keys.ParseFeedAddress(state.Address)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(address.FeedKeyHint, id.feed.PublicKey()) {
		t.Fatalf("append hint = %s, want the original feed key", keys.EncodePublicKey(address.FeedKeyHint))
	}
}

func TestTOOT38LookupFailureRePutsReservedRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	online.Close()
	reserved, err := feed.SignRecord(id.root.RootHash(), published.IndexInfoHash, 5, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(filepath.Join(work, recordItemFileName), reserved); err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(workDir, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      published.IndexInfoText,
		NextRecordSequence: 5,
		NextRecordIndex:    published.IndexInfoText,
		LastRecordSequence: 1,
		LastRecordIndex:    published.IndexInfoText,
	}); err != nil {
		t.Fatal(err)
	}
	failing := &lookupFailClient{FakeClient: client}
	online, err = OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      failing,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	online.Close()
	if !online.recordPut {
		t.Fatal("reserved record was not re-put after a lookup failure")
	}
	state := readOnlineTestState(t, work)
	if state.NextRecordIndex != "" || state.LastRecordSequence != 5 {
		t.Fatalf("reservation was not completed: %+v", state)
	}
}

type manualTickerClock struct {
	now time.Time
	ch  chan time.Time
}

func (c *manualTickerClock) Now() time.Time { return c.now }
func (c *manualTickerClock) NewTicker(d time.Duration) Ticker {
	if d == dhtTimeout {
		return &manualTicker{} // never fires
	}
	return &manualTicker{ch: c.ch}
}

type manualTicker struct{ ch chan time.Time }

func (t *manualTicker) C() <-chan time.Time { return t.ch }
func (t *manualTicker) Stop()               {}

type blockingAppendClient struct {
	*swarm.FakeClient
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	puts    int32
	root    [32]byte
}

func (c *blockingAppendClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	c.once.Do(func() {
		close(c.entered)
		<-c.release
	})
	return c.FakeClient.SeedTorrent(ctx, metadata, dir)
}

func (c *blockingAppendClient) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	// Count only accepted puts: a refused re-put refreshes nothing.
	err := c.FakeClient.PutMutable(ctx, publicKey, salt, seq, value, signature)
	if err == nil && bytes.Equal(salt, feed.RecordSalt(c.root)) {
		atomic.AddInt32(&c.puts, 1)
	}
	return err
}

func TestTOOT38AppendRePutsRecordDuringDatasetPass(t *testing.T) {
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
	retire := toot39SignOperatorEntry(t, index.KindRetire, head.Head, published.Datasets[0].ID, id.operator)
	retirePath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, retirePath, retire)
	fakeSwarm := swarm.NewFakeSwarm()
	client := &blockingAppendClient{
		FakeClient: fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work}),
		entered:    make(chan struct{}),
		release:    make(chan struct{}),
		root:       id.root.RootHash(),
	}
	clock := &manualTickerClock{now: testNow, ch: make(chan time.Time, 1)}
	done := make(chan error, 1)
	go func() {
		_, err := Append(context.Background(), AppendOptions{
			WorkDir:           work,
			EntryPaths:        []string{retirePath},
			NoSeed:            false,
			Client:            client,
			SeedIndex:         toot39SeedIndex(nil),
			FeedKeyPath:       id.keyPath,
			Clock:             clock,
			RepublishInterval: time.Hour,
			Now:               testNow,
		})
		done <- err
	}()
	select {
	case <-client.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("dataset pass did not start")
	}
	clock.ch <- testNow
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&client.puts) < 2 {
		if time.Now().After(deadline) {
			close(client.release)
			t.Fatal("record was not re-put while the dataset pass was still blocked")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(client.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Append: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Append did not finish")
	}
	if got := atomic.LoadInt32(&client.puts); got < 2 {
		t.Fatalf("record puts = %d, want the initial put and a re-put during the dataset pass", got)
	}
}

func TestTOOT38NonRegularMetadataCacheIsRebuilt(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	cache := filepath.Join(work, "torrents", target.ID+".torrent")
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	online.Close()
	if !online.seededIDs[target.ID] {
		t.Fatalf("dataset with a non-regular metadata cache was not seeded: seeded=%v stderr=%s", online.seededIDs, stderr.String())
	}
	if !strings.Contains(stderr.String(), "rebuilding it") {
		t.Fatalf("stderr = %q, want rebuild notice", stderr.String())
	}
	if info, err := os.Lstat(cache); err != nil || !info.IsDir() {
		t.Fatal("non-regular cache path was replaced")
	}
}

func TestTOOT38ReportNextSequenceSkipsOtherReservation(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	work, err := OpenWorkDir(filepath.Join(base, "work"), true)
	if err != nil {
		t.Fatal(err)
	}
	root := id.root.RootHash()
	feedKey := id.feed.PublicKeyText()
	reservedIndex := strings.Repeat("22", 20)
	currentIndex := strings.Repeat("33", 20)
	if err := writePublishState(work, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            feedKey,
		NextRecordSequence: 5,
		NextRecordIndex:    reservedIndex,
	}); err != nil {
		t.Fatal(err)
	}
	if got := reportNextRecordSequence(work, feedKey, root, currentIndex, 5); got != 6 {
		t.Fatalf("report for a new index = %d, want 6", got)
	}
	if got := reportNextRecordSequence(work, feedKey, root, reservedIndex, 5); got != 5 {
		t.Fatalf("report for the reserved index = %d, want 5", got)
	}
}

func TestTOOT38RepairClearsSpentReservation(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	workPath := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, workPath))
	if err != nil {
		t.Fatal(err)
	}
	work, err := OpenWorkDir(workPath, false)
	if err != nil {
		t.Fatal(err)
	}
	reservedIndex := strings.Repeat("22", 20)
	if err := writePublishState(work, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		NextRecordSequence: 5,
		NextRecordIndex:    reservedIndex,
		LastRecordSequence: 4,
		LastRecordIndex:    strings.Repeat("11", 20),
	}); err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(id.root.RootHash(), [20]byte{7}, 7, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(work.Path(recordItemFileName), record); err != nil {
		t.Fatal(err)
	}
	run := &publishRun{
		ctx:           context.Background(),
		work:          work,
		root:          id.root,
		feedKey:       id.feed,
		address:       mustAddress(t, id),
		indexInfoText: published.IndexInfoText,
		stderr:        &bytes.Buffer{},
	}
	if err := run.repairMetadata(); err != nil {
		t.Fatal(err)
	}
	state, ok, err := readPublishState(work)
	if err != nil || !ok {
		t.Fatalf("read state: ok=%v err=%v", ok, err)
	}
	if state.NextRecordIndex != "" || state.NextRecordSequence != 7 || state.LastRecordSequence != 7 {
		t.Fatalf("repaired state = %+v, want a cleared reservation at 7", state)
	}
	if err := run.computeNextRecordSequence(); err != nil {
		t.Fatal(err)
	}
	if run.nextRecord != 8 {
		t.Fatalf("next record = %d, want 8", run.nextRecord)
	}
	// The floor must survive losing the signed record cache too.
	if err := os.Remove(work.Path(recordItemFileName)); err != nil {
		t.Fatal(err)
	}
	if err := run.computeNextRecordSequence(); err != nil {
		t.Fatal(err)
	}
	if run.nextRecord != 8 {
		t.Fatalf("next record without the record cache = %d, want 8", run.nextRecord)
	}
}

func TestTOOT38SpentReservationAdvancesPastSavedRecord(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	work, err := OpenWorkDir(filepath.Join(base, "work"), true)
	if err != nil {
		t.Fatal(err)
	}
	reservedIndex := strings.Repeat("22", 20)
	if err := writePublishState(work, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		NextRecordSequence: 5,
		NextRecordIndex:    reservedIndex,
		LastRecordSequence: 4,
		LastRecordIndex:    strings.Repeat("11", 20),
	}); err != nil {
		t.Fatal(err)
	}
	recordIndex := [20]byte{7}
	record, err := feed.SignRecord(id.root.RootHash(), recordIndex, 7, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(work.Path(recordItemFileName), record); err != nil {
		t.Fatal(err)
	}
	current := strings.Repeat("33", 20)
	next, err := nextRecordSequence(work, id.feed.PublicKeyText(), id.root.RootHash(), current)
	if err != nil {
		t.Fatal(err)
	}
	if next != 8 {
		t.Fatalf("next sequence = %d, want 8", next)
	}
	if got, err := nextRecordIndex(work, id.feed.PublicKeyText(), id.root.RootHash()); err != nil || got != "" {
		t.Fatalf("spent reservation survived: %q, %v", got, err)
	}
	if got := reportNextRecordSequence(work, id.feed.PublicKeyText(), id.root.RootHash(), current, next); got != 8 {
		t.Fatalf("reported next sequence = %d, want 8", got)
	}
}

func TestTOOT38CanceledStartHasNoClientOrFileSideEffects(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(work, rootItemFileName)
	before, beforeErr := os.ReadFile(rootPath)
	var factoryCalls int32
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		ClientFactory: func() (swarm.Client, error) {
			atomic.AddInt32(&factoryCalls, 1)
			return swarm.NewFakeSwarm().NewClient(swarm.FakeClientConfig{DataDir: work}), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := online.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start error = %v, want context.Canceled", err)
	}
	if got := atomic.LoadInt32(&factoryCalls); got != 0 {
		t.Fatalf("client factory calls = %d, want 0", got)
	}
	after, afterErr := os.ReadFile(rootPath)
	if !errors.Is(beforeErr, os.ErrNotExist) || !errors.Is(afterErr, os.ErrNotExist) {
		if !bytes.Equal(before, after) || (beforeErr == nil) != (afterErr == nil) {
			t.Fatal("canceled Start changed root.item")
		}
	}
}

type countingRecordClient struct {
	*swarm.FakeClient
	puts int32
	root [32]byte
}

func (c *countingRecordClient) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	// Count only accepted puts: a refused re-put refreshes nothing.
	err := c.FakeClient.PutMutable(ctx, publicKey, salt, seq, value, signature)
	if err == nil && bytes.Equal(salt, feed.RecordSalt(c.root)) {
		atomic.AddInt32(&c.puts, 1)
	}
	return err
}

func TestTOOT38DatasetPassTickerRunsDuringBlockedReconcile(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	_, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	fake := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      fake,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	client := &countingRecordClient{FakeClient: fake, root: id.root.RootHash()}
	online.client = client
	clock := &manualTickerClock{now: testNow, ch: make(chan time.Time, 1)}
	online.clock = clock
	baseline := atomic.LoadInt32(&client.puts)
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		_ = online.withRepublishTicker(context.Background(), func() error {
			close(entered)
			<-release
			return nil
		})
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("dataset pass did not start")
	}
	clock.ch <- testNow
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&client.puts) <= baseline {
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("record was not re-put while reconciliation was blocked")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("dataset pass did not finish")
	}
}

func TestTOOT38OfflinePublishWritesRootItemBeforeRotation(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	options := id.options(source, work)
	options.NoSeed = true
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	address := mustAddress(t, id)
	item, err := feed.LoadItem(filepath.Join(work, rootItemFileName))
	if err != nil {
		t.Fatalf("offline publish did not write root.item: %v", err)
	}
	if _, err := feed.VerifyRootItem(item, address); err != nil {
		t.Fatalf("offline root item: %v", err)
	}
	rotated, err := keys.Generate()
	if err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	online := &Online{
		work:    workDir,
		address: address,
		root:    id.root,
		feedKey: rotated,
		stderr:  &bytes.Buffer{},
	}
	if err := online.prepareRootItem(); err != nil {
		t.Fatalf("rotated seed-only could not use the offline root item: %v", err)
	}
	if !online.haveRoot {
		t.Fatal("rotated seed-only did not load root.item")
	}
}

func TestTOOT38ManagedTempDirConcurrentCreate(t *testing.T) {
	root := t.TempDir()
	const writers = 16
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path, err := ensureManagedTempDir(root)
			if err == nil && path != managedTempPath(root) {
				err = fmt.Errorf("path = %q, want %q", path, managedTempPath(root))
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent managed temp creation: %v", err)
		}
	}
}

func TestTOOT38AppendIndexSeedFailureDoesNotPutRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entry := toot39SignOperatorEntry(t, index.KindRetire, head.Head, head.Datasets[0].DatasetID, id.operator)
	entryPath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, entryPath, entry)
	fakeSwarm := swarm.NewFakeSwarm()
	client := &countingSeedClient{FakeClient: fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})}
	seedFailure := errors.New("index not seeded")
	seedCalled := false
	result, err := Append(context.Background(), AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{entryPath},
		NoSeed:     false,
		Client:     client,
		SeedIndex: func(context.Context, swarm.Client, []byte, [20]byte) error {
			seedCalled = true
			return seedFailure
		},
		FeedKeyPath: id.keyPath,
		Now:         testNow,
	})
	if !seedCalled || !errors.Is(err, seedFailure) {
		t.Fatalf("Append error = %v (SeedIndex called: %v), want the index seed failure", err, seedCalled)
	}
	// The failure is reported without a pass over the datasets.
	if client.seeds != 0 {
		t.Fatalf("%d datasets were checked before the index failure was reported", client.seeds)
	}
	if !result.SeedErrors {
		t.Fatal("the skipped dataset pass was not reported in SeedErrors")
	}
	// Read the raw target: any item there is a failure, usable or not.
	var key [32]byte
	copy(key[:], id.feed.PublicKey())
	_, sequence, _, err := client.GetMutable(context.Background(), key, feed.RecordSalt(id.root.RootHash()))
	if !errors.Is(err, swarm.ErrNotFound) {
		t.Fatalf("record target after an unseeded index: sequence %d, err %v; want no item", sequence, err)
	}
}

func TestTOOT38SkipSeedDoesNotMarkMissingDataset(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	datasetDir := filepath.Join(work, "datasets", target.ID)
	backup := filepath.Join(base, "dataset-backup")
	if err := os.Rename(datasetDir, backup); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	online, err := OpenOnline(OnlineOptions{
		WorkDir:        work,
		FeedKeyPath:    id.keyPath,
		Client:         client,
		Clock:          &onlineTestClock{now: testNow},
		SkipSeed:       true,
		SeededDatasets: map[string]string{target.ID: "taken before the files went missing"},
		Stdout:         &bytes.Buffer{},
		Stderr:         &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if online.seededIDs[target.ID] {
		t.Fatal("missing dataset was pre-marked as seeded")
	}
	if err := os.Rename(backup, datasetDir); err != nil {
		t.Fatal(err)
	}
	online.reconcileDatasets(context.Background())
	if !online.seededIDs[target.ID] {
		t.Fatal("restored dataset was not seeded during reconciliation")
	}
}

func TestTOOT38LastSequenceWithoutIndexKeepsFloor(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	work, err := OpenWorkDir(filepath.Join(base, "work"), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePublishState(work, publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		NextRecordSequence: 6,
		LastRecordSequence: 5,
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := readPublishState(work); err != nil || !ok {
		t.Fatalf("state with a last sequence and no index was rejected: ok=%v err=%v", ok, err)
	}
	current := strings.Repeat("33", 20)
	next, err := nextRecordSequence(work, id.feed.PublicKeyText(), id.root.RootHash(), current)
	if err != nil {
		t.Fatal(err)
	}
	if next != 6 {
		t.Fatalf("next sequence = %d, want the preserved floor 6", next)
	}
}

func TestTOOT38NoOpOfflinePublishRestoresRootItem(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	options := id.options(source, work)
	options.NoSeed = true
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(work, rootItemFileName)
	if err := os.Remove(rootPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	item, err := feed.LoadItem(rootPath)
	if err != nil {
		t.Fatalf("no-op offline publish did not restore root.item: %v", err)
	}
	if _, err := feed.VerifyRootItem(item, mustAddress(t, id)); err != nil {
		t.Fatal(err)
	}
}

func TestTOOT38OfflineAppendRestoresRootItem(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	options := id.options(source, work)
	options.NoSeed = true
	if _, err := Run(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entry := toot39SignOperatorEntry(t, index.KindRetire, head.Head, head.Datasets[0].DatasetID, id.operator)
	entryPath := filepath.Join(base, "retire.entry")
	toot39WriteEntryFile(t, entryPath, entry)
	rootPath := filepath.Join(work, rootItemFileName)
	if err := os.Remove(rootPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Append(context.Background(), AppendOptions{
		WorkDir:     work,
		EntryPaths:  []string{entryPath},
		NoSeed:      true,
		FeedKeyPath: id.keyPath,
		Now:         testNow,
	}); err != nil {
		t.Fatal(err)
	}
	item, err := feed.LoadItem(rootPath)
	if err != nil {
		t.Fatalf("offline append did not restore root.item: %v", err)
	}
	if _, err := feed.VerifyRootItem(item, mustAddress(t, id)); err != nil {
		t.Fatal(err)
	}
}

func TestTOOT38LookupFailureReSignsStateLastRecord(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	putStatementItem(t, work, id)
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online := startOnlineForTest(t, work, id.keyPath, client, &onlineTestClock{now: testNow}, &stdout, &stderr)
	defer online.Close()
	if !online.recordPut {
		t.Fatal("initial record was not put")
	}
	if err := os.Remove(filepath.Join(work, recordItemFileName)); err != nil {
		t.Fatal(err)
	}
	fakeSwarm.DHT.LoseAll()
	online.client = &lookupFailClient{FakeClient: client}
	online.recordPut = false
	online.republish(context.Background())
	if !online.recordPut {
		t.Fatal("record was not re-put from the state floor after a lookup failure")
	}
	record, err := feed.LoadRecord(filepath.Join(work, recordItemFileName))
	if err != nil {
		t.Fatalf("record cache was not rebuilt: %v", err)
	}
	if record.Sequence() != 1 || record.IndexInfoHash != online.indexInfo {
		t.Fatalf("rebuilt record = sequence %d index %x, want sequence 1 index %x", record.Sequence(), record.IndexInfoHash, online.indexInfo)
	}
}

func TestTOOT38DamagedRecordCacheStopsRepair(t *testing.T) {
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
	writeTestFile(t, filepath.Join(work, recordItemFileName), []byte("not a record"), 0o600)
	if online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
	}); err == nil {
		online.Close()
		t.Fatal("OpenOnline accepted a damaged record cache")
	}
	if _, err := os.Lstat(filepath.Join(work, PublishStateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("repair rewrote publish-state after a damaged record read")
	}
}

func TestTOOT38RotationWithoutRootItemIsRefused(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	options := id.options(source, work)
	options.NoSeed = true
	first, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	newFeed := testKey(t, 9)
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
	if err := os.Remove(filepath.Join(work, rootItemFileName)); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new"), 0o644)
	rotated := id.options(source, work)
	rotated.NoSeed = true
	rotated.FeedKeyPath = newFeedPath
	rotated.KeyStatementPaths = []string{statementPath}
	if _, err := Run(context.Background(), rotated); err == nil {
		t.Fatal("rotation succeeded without the old hint key's root item")
	}
	state := readOnlineTestState(t, work)
	if state.FeedKey != id.feed.PublicKeyText() {
		t.Fatalf("state feed key = %s, want the unchanged old key", state.FeedKey)
	}
}

func TestTOOT38RootItemWriteFailureFailsPublish(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	first, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(work, rootItemFileName)
	if err := os.Remove(rootPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(rootPath, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new"), 0o644)
	if _, err := Run(context.Background(), id.options(source, work)); err == nil {
		t.Fatal("publish succeeded without writing the root item")
	}
	state := readOnlineTestState(t, work)
	if state.IndexInfoHash != first.IndexInfoText {
		t.Fatalf("publish-state advanced to %s after the root item failure", state.IndexInfoHash)
	}
}

type countingSeedClient struct {
	*swarm.FakeClient
	seeds int32
}

func (c *countingSeedClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	atomic.AddInt32(&c.seeds, 1)
	return c.FakeClient.SeedTorrent(ctx, metadata, dir)
}

func TestTOOT38ReconciliationRechecksChangedDataset(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	published, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatal(err)
	}
	target := published.Datasets[0]
	fakeSwarm := swarm.NewFakeSwarm()
	client := &countingSeedClient{FakeClient: fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})}
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := atomic.LoadInt32(&client.seeds)
	writeTestFile(t, filepath.Join(work, "datasets", target.ID, "edited"), []byte("edited"), 0o644)
	online.reconcileDatasets(context.Background())
	if got := atomic.LoadInt32(&client.seeds); got <= before {
		t.Fatalf("reconciliation did not re-verify a changed dataset: seeds %d -> %d", before, got)
	}
	if !online.seededIDs[target.ID] {
		t.Fatal("changed dataset was not seeded again")
	}
}

func TestTOOT38RepairRootItemRestoresRotatedAddress(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	options := id.options(source, work)
	options.NoSeed = true
	first, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	newFeed := testKey(t, 9)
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
	rotated := id.options(source, work)
	rotated.NoSeed = true
	rotated.FeedKeyPath = newFeedPath
	rotated.KeyStatementPaths = []string{statementPath}
	if _, err := Run(context.Background(), rotated); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(work, rootItemFileName)
	if err := os.Remove(rootPath); err != nil {
		t.Fatal(err)
	}
	// The rotation is done, so the lost item is a warning: neither a
	// publish nor a takedown may depend on a key that may be gone.
	var stderr bytes.Buffer
	rotated.Stderr = &stderr
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new"), 0o644)
	if _, err := Run(context.Background(), rotated); err != nil {
		t.Fatalf("publish after the rotation: %v", err)
	}
	if !strings.Contains(stderr.String(), "--repair-root-item") {
		t.Fatalf("stderr does not name the repair: %s", stderr.String())
	}
	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	entryPath := filepath.Join(base, "delete.entry")
	toot39WriteEntryFile(t, entryPath, toot39SignOperatorEntry(t, index.KindDelete, head.Head, head.Datasets[0].DatasetID, id.operator))
	if _, err := Append(context.Background(), AppendOptions{WorkDir: work, EntryPaths: []string{entryPath}, NoSeed: true, Now: testNow}); err != nil {
		t.Fatalf("delete after the rotation: %v", err)
	}
	if err := RepairRootItem(RepairRootItemOptions{WorkDir: work, FeedKeyPath: id.keyPath}); err != nil {
		t.Fatal(err)
	}
	item, err := feed.LoadItem(rootPath)
	if err != nil {
		t.Fatalf("repaired root item: %v", err)
	}
	state := readOnlineTestState(t, work)
	address, err := keys.ParseFeedAddress(state.Address)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := feed.VerifyRootItem(item, address); err != nil {
		t.Fatal(err)
	}
}

func TestTOOT38SeedOnlyStartsAfterRotationWithoutRootItem(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	options := id.options(source, work)
	options.NoSeed = true
	first, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	newFeed := testKey(t, 9)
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
	rotated := id.options(source, work)
	rotated.NoSeed = true
	rotated.FeedKeyPath = newFeedPath
	rotated.KeyStatementPaths = []string{statementPath}
	if _, err := Run(context.Background(), rotated); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, rootItemFileName)); err != nil {
		t.Fatal(err)
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work})
	var stdout, stderr bytes.Buffer
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: newFeedPath,
		Client:      client,
		Clock:       &onlineTestClock{now: testNow},
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatalf("seed-only repair required the old hint key: %v", err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("seed-only start: %v", err)
	}
	if online.haveRoot {
		t.Fatal("seed-only unexpectedly created the old-hint root item")
	}
}

func TestTOOT38LookupFailureUsesNewerSavedRecord(t *testing.T) {
	base := t.TempDir()
	id := makeIdentity(t, base)
	work, err := OpenWorkDir(filepath.Join(base, "work"), true)
	if err != nil {
		t.Fatal(err)
	}
	indexInfo := [20]byte{7}
	record, err := feed.SignRecord(id.root.RootHash(), indexInfo, 9, id.feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(work.Path(recordItemFileName), record); err != nil {
		t.Fatal(err)
	}
	state := publishState{
		Address:            mustAddress(t, id).String(),
		FeedKey:            id.feed.PublicKeyText(),
		IndexInfoHash:      dataset.FormatDatasetID(indexInfo),
		LastRecordSequence: 5,
		LastRecordIndex:    dataset.FormatDatasetID(indexInfo),
		NextRecordSequence: 10,
	}
	fakeSwarm := swarm.NewFakeSwarm()
	client := &lookupFailClient{FakeClient: fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: work.Root})}
	plan, err := planRecord(context.Background(), client, work, state, id.root, id.feed, indexInfo)
	if err != nil {
		t.Fatal(err)
	}
	if plan.sequence != 9 || !plan.reuse {
		t.Fatalf("plan = sequence %d reuse %v, want the newer saved record 9", plan.sequence, plan.reuse)
	}
}

func TestTOOT38RootItemSyncFailureStopsRepair(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	if _, err := Run(context.Background(), id.options(source, work)); err != nil {
		t.Fatal(err)
	}
	workDir, err := OpenWorkDir(work, false)
	if err != nil {
		t.Fatal(err)
	}
	originalSync := syncDirectory
	syncDirectory = func(string) error { return fmt.Errorf("%w: injected", errDirectorySync) }
	defer func() { syncDirectory = originalSync }()
	if err := writeHintRootItem(workDir, &bytes.Buffer{}, id.root, mustAddress(t, id), id.feed); err == nil {
		t.Fatal("root item sync failure was ignored")
	}
}
