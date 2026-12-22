package follow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestCheckOnceFromNothingAdoptsAndSeeds(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)

	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("CheckOnce: %v", err)
	}
	if !result.Adopted {
		t.Fatal("first check did not adopt the index")
	}
	if result.IndexInfoHash != infoHash {
		t.Fatalf("adopted %x, want %x", result.IndexInfoHash, infoHash)
	}
	if len(result.Log.Entries) != 1 {
		t.Fatalf("log has %d entries, want 1", len(result.Log.Entries))
	}
	f.verifyCurrent(t)

	// The source goes away. Only the follower can serve the index now.
	f.source.Close()
	observerDir := t.TempDir()
	observer := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: observerDir, Port: 44001, IP: "127.0.0.9"})
	if err := observer.Fetch(ctx, infoHash, observerDir, nil, nil); err != nil {
		t.Fatalf("follower is not seeding the index: %v", err)
	}
}

func TestCheckOnceNoChange(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)

	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	before := f.client.PiecesFetched(f.follow.heldInfoHash)
	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("second CheckOnce: %v", err)
	}
	if result.Adopted {
		t.Fatal("unchanged record adopted a new index")
	}
	if after := f.client.PiecesFetched(f.follow.heldInfoHash); after != before {
		t.Fatalf("unchanged index fetched %d pieces, want %d", after, before)
	}
	if got := f.verifyCurrent(t).Log.Head; got != result.Log.Head {
		t.Fatalf("head = %q, want %q", got, result.Log.Head)
	}
}

func TestNewVersionReusesOldSegmentBytes(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}

	second := f.entry(first.Hash(), 2)
	secondDir := t.TempDir()
	copyTree(t, firstDir, secondDir)
	secondHash := f.publish(secondDir, f.log(t, []index.Entry{first}, []index.Entry{second}), 2)

	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("CheckOnce new version: %v", err)
	}
	if !result.Adopted {
		t.Fatal("new version was not adopted")
	}
	reused := f.client.PiecesFetched(secondHash)

	fresh, freshClient, _ := f.newPeer(t, 44010)
	if _, err := fresh.CheckOnce(ctx); err != nil {
		t.Fatalf("fresh check: %v", err)
	}
	all := freshClient.PiecesFetched(secondHash)
	if reused == 0 {
		t.Fatal("new version fetched no pieces")
	}
	if reused >= all {
		t.Fatalf("reused version fetched %d pieces, fresh fetched %d; old segment bytes were fetched again", reused, all)
	}
}

type countingClient struct {
	swarm.Client
	mu      sync.Mutex
	fetches map[[20]byte]int
}

func (c *countingClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	c.mu.Lock()
	c.fetches[infoHash]++
	c.mu.Unlock()
	return c.Client.Fetch(ctx, infoHash, dir, files, progress)
}

func (c *countingClient) count(infoHash [20]byte) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fetches[infoHash]
}

func TestRewrittenHistoryRejectedAndNotDownloadedAgain(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstHash := f.publish(t.TempDir(), f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	counter := &countingClient{Client: f.client, fetches: make(map[[20]byte]int)}
	f.follow.opts.Client = counter

	other := f.entry(f.root.StatementID(), 3)
	badDir := t.TempDir()
	badHash := f.publish(badDir, f.log(t, []index.Entry{other}), 2)

	result, err := f.follow.CheckOnce(ctx)
	if err == nil {
		t.Fatal("rewrite was accepted")
	}
	if !result.Rejected {
		t.Fatal("result does not report a rejected candidate")
	}
	if got := f.follow.heldInfoHash; got != firstHash {
		t.Fatalf("held %x, want %x", got, firstHash)
	}
	candidateDir, err := f.store.IndexVersionDir(f.opts.Address, infoHashText(badHash))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(candidateDir); !os.IsNotExist(err) {
		t.Fatalf("rejected candidate folder still exists: %v", err)
	}
	if got := f.verifyCurrent(t).Log.Entries[0].Hash(); got != first.Hash() {
		t.Fatalf("held entry changed to %s", got)
	}
	if counter.count(badHash) != 1 {
		t.Fatalf("candidate fetched %d times, want 1", counter.count(badHash))
	}

	result, err = f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("tick after rejection: %v", err)
	}
	if !result.Rejected {
		t.Fatal("remembered rejection was not reported")
	}
	if counter.count(badHash) != 1 {
		t.Fatalf("rejected candidate downloaded again: %d fetches", counter.count(badHash))
	}
}

func TestIndexOfAnotherFeedRejected(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	held := f.verifyCurrent(t).Log.Head

	otherOperator, _ := keys.NewFromSeed(bytes.Repeat([]byte{0x55}, 32))
	otherFeed, _ := keys.NewFromSeed(bytes.Repeat([]byte{0x56}, 32))
	trustees := make([]ed25519.PublicKey, 5)
	for i := range trustees {
		key, _ := keys.NewFromSeed(bytes.Repeat([]byte{byte(0x60 + i)}, 32))
		trustees[i] = key.PublicKey()
	}
	policy := []byte("another feed\n")
	policyHash := sha256.Sum256(policy)
	root, err := keys.NewRootStatement(trustees, otherOperator.PublicKey(), "open", policyHash[:])
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), otherFeed.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statement = statement.AddSignature(otherOperator)
	entry, err := index.NewAdd(root.StatementID(), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "other-000001", 10, "other", 1, otherFeed)
	if err != nil {
		t.Fatal(err)
	}
	log := f.log(t, []index.Entry{entry})
	log.RootID = root.StatementID()
	log.StartingHash = root.StatementID()
	log.Head = entry.Hash()
	dir := t.TempDir()
	written, err := index.WriteDirectoryResult(dir, root, []keys.Statement{statement}, policy, log)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := swarm.BuildOrderedTorrent(dir, "trumpet-index-"+root.StatementID(), index.IndexPieceSize, written.Files)
	if err != nil {
		t.Fatal(err)
	}
	staged := f.stageSource(dir)
	torrent, err := f.source.SeedTorrent(ctx, metadata.Metadata, staged)
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(f.address.RootHash, torrent.InfoHash, 2, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, record.Item); err != nil {
		t.Fatal(err)
	}

	result, err := f.follow.CheckOnce(ctx)
	if err == nil || !result.Rejected {
		t.Fatalf("wrong-feed index: result=%+v err=%v", result, err)
	}
	if got := f.verifyCurrent(t).Log.Head; got != held {
		t.Fatalf("held head changed to %s", got)
	}
}

func TestOversizeIndexRefusedAndRemembered(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	second := f.entry(first.Hash(), 2)
	secondDir := t.TempDir()
	copyTree(t, firstDir, secondDir)
	secondHash := f.publish(secondDir, f.log(t, []index.Entry{first}, []index.Entry{second}), 2)

	counter := &countingClient{Client: f.client, fetches: make(map[[20]byte]int)}
	f.follow.opts.Client = counter
	f.follow.opts.MaxIndexBytes = 1

	result, err := f.follow.CheckOnce(ctx)
	if !errors.Is(err, ErrIndexTooLarge) {
		t.Fatalf("error = %v, want ErrIndexTooLarge", err)
	}
	if !result.Rejected {
		t.Fatal("oversize candidate was not reported rejected")
	}
	if counter.count(secondHash) != 1 {
		t.Fatalf("oversize candidate fetched %d times", counter.count(secondHash))
	}
	f.verifyCurrent(t)

	f.follow.opts.MaxIndexBytes = DefaultMaxIndexBytes
	result, err = f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("tick after oversize: %v", err)
	}
	if !result.Rejected || counter.count(secondHash) != 1 {
		t.Fatalf("oversize candidate was downloaded again: result=%+v fetches=%d", result, counter.count(secondHash))
	}
}

func TestFirstSeenWrittenOnce(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	entrySeen, ok, err := f.store.FirstSeen(store.FirstSeenEntry, first.Hash())
	if err != nil || !ok {
		t.Fatalf("entry first-seen: ok=%v err=%v", ok, err)
	}
	statementSeen, ok, err := f.store.FirstSeen(store.FirstSeenStatement, f.statement.StatementID())
	if err != nil || !ok {
		t.Fatalf("statement first-seen: ok=%v err=%v", ok, err)
	}

	f.clock.Advance(time.Hour)
	second := f.entry(first.Hash(), 2)
	secondDir := t.TempDir()
	copyTree(t, firstDir, secondDir)
	f.publish(secondDir, f.log(t, []index.Entry{first}, []index.Entry{second}), 2)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	again, _, _ := f.store.FirstSeen(store.FirstSeenEntry, first.Hash())
	if !again.Equal(entrySeen) {
		t.Fatalf("entry first-seen changed from %v to %v", entrySeen, again)
	}
	statementAgain, _, _ := f.store.FirstSeen(store.FirstSeenStatement, f.statement.StatementID())
	if !statementAgain.Equal(statementSeen) {
		t.Fatalf("statement first-seen changed from %v to %v", statementSeen, statementAgain)
	}
	secondSeen, ok, _ := f.store.FirstSeen(store.FirstSeenEntry, second.Hash())
	if !ok || secondSeen.Before(entrySeen) {
		t.Fatalf("new entry first-seen = %v, want at or after %v", secondSeen, entrySeen)
	}
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	secondAgain, _, _ := f.store.FirstSeen(store.FirstSeenEntry, second.Hash())
	if !secondAgain.Equal(secondSeen) {
		t.Fatalf("new entry first-seen changed from %v to %v", secondSeen, secondAgain)
	}
}

func TestRepublishesWithoutPrivateKey(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	before := f.events.count(EventRecordRepublished)

	f.dht.LoseAll()
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatalf("CheckOnce after DHT loss: %v", err)
	}
	if f.events.count(EventRecordRepublished) <= before {
		t.Fatal("record was not republished")
	}
	if _, found, err := feed.GetRecord(ctx, f.dht, f.address.RootHash, f.feedKey.PublicKey(), nil); err != nil || !found {
		t.Fatalf("record not re-put: found=%v err=%v", found, err)
	}
	if _, found, err := feed.GetRootItem(ctx, f.dht, f.address); err != nil || !found {
		t.Fatalf("root item not re-put: found=%v err=%v", found, err)
	}
	statements, err := feed.GetStatementItems(ctx, f.dht, f.address.RootHash, f.operator.PublicKey(), keys.KindNewFeedKey)
	if err != nil || len(statements) != 1 {
		t.Fatalf("statement item not re-put: %d, %v", len(statements), err)
	}
}

func TestDHTOutageKeepsIndexAndRecovers(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	firstHash := f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	second := f.entry(first.Hash(), 2)
	secondDir := t.TempDir()
	copyTree(t, firstDir, secondDir)
	secondHash := f.publish(secondDir, f.log(t, []index.Entry{first}, []index.Entry{second}), 2)

	f.dht.SetFault(errors.New("DHT unreachable"))
	for i := 0; i < 3; i++ {
		if _, err := f.follow.CheckOnce(ctx); err == nil {
			t.Fatalf("outage tick %d returned no error", i+1)
		}
		if f.follow.heldInfoHash != firstHash {
			t.Fatalf("outage tick %d lost the held index", i+1)
		}
		if !f.follow.haveKeySet || !f.follow.keySet.HasFeedKey() {
			t.Fatalf("outage tick %d zeroed the held key set", i+1)
		}
		f.verifyCurrent(t)
	}
	f.dht.SetFault(nil)
	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("recovery check: %v", err)
	}
	if !result.Adopted || f.follow.heldInfoHash != secondHash {
		t.Fatalf("recovery did not adopt the new index: result=%+v", result)
	}
	f.verifyCurrent(t)
}

func TestOneShotFetchesVerifiesAndLeavesNoPointer(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	destination := filepath.Join(f.store.Root(), "one-shot")

	result, err := f.follow.OneShot(ctx, destination)
	if err != nil {
		t.Fatalf("OneShot: %v", err)
	}
	if result.IndexInfoHash != infoHash || len(result.Log.Entries) != 1 {
		t.Fatalf("one-shot result = %+v", result)
	}
	if _, err := index.VerifyDirectory(f.address, destination, index.VerifyDirectoryOptions{Now: f.clock.Now()}); err != nil {
		t.Fatalf("one-shot directory: %v", err)
	}
	if _, found, err := f.store.ReadCurrentIndex(f.opts.Address); err != nil || found {
		t.Fatalf("one-shot changed the current index pointer: found=%v err=%v", found, err)
	}

	// One-shot does not follow: after the source leaves, the follower must
	// not be seeding the index.
	f.source.Close()
	observerDir := t.TempDir()
	observer := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: observerDir, Port: 44020, IP: "127.0.0.10"})
	if err := observer.Fetch(ctx, infoHash, observerDir, nil, nil); err == nil {
		t.Fatal("one-shot left the index seeding")
	}

	events := f.events.count(EventIndexAdopted) + f.events.count(EventRecordRepublished)
	f.clock.Advance(DefaultCheckInterval)
	select {
	case event := <-f.events.notify:
		t.Fatalf("one-shot left a loop running: %+v", event)
	default:
	}
	if got := f.events.count(EventIndexAdopted) + f.events.count(EventRecordRepublished); got != events {
		t.Fatalf("one-shot produced extra events after the clock advanced: %d -> %d", events, got)
	}
}

type blockingClient struct {
	swarm.Client
	started chan struct{}
	once    sync.Once
}

func (c *blockingClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	c.once.Do(func() { close(c.started) })
	<-ctx.Done()
	return ctx.Err()
}

func TestIndexDownloadTimeoutKeepsHeldAndRetries(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	firstHash := f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	second := f.entry(first.Hash(), 2)
	secondDir := t.TempDir()
	copyTree(t, firstDir, secondDir)
	secondHash := f.publish(secondDir, f.log(t, []index.Entry{first}, []index.Entry{second}), 2)

	blocker := &blockingClient{Client: f.client, started: make(chan struct{})}
	f.follow.opts.Client = blocker
	f.follow.opts.IndexTimeout = 5 * time.Minute
	done := make(chan error, 1)
	go func() {
		_, err := f.follow.CheckOnce(ctx)
		done <- err
	}()
	select {
	case <-blocker.started:
	case <-time.After(2 * time.Second):
		t.Fatal("download did not start")
	}
	f.clock.Advance(5 * time.Minute)
	select {
	case err := <-done:
		if !errors.Is(err, ErrIndexTimeout) {
			t.Fatalf("error = %v, want ErrIndexTimeout", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("check did not time out")
	}
	if f.follow.heldInfoHash != firstHash {
		t.Fatal("timeout changed the held index")
	}
	f.verifyCurrent(t)
	if _, rejected := f.follow.rejected[secondHash]; rejected {
		t.Fatal("a timed-out candidate was remembered as permanently rejected")
	}

	f.follow.opts.Client = f.client
	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("retry after timeout: %v", err)
	}
	if !result.Adopted || f.follow.heldInfoHash != secondHash {
		t.Fatal("candidate was not retried on the next tick")
	}
}

type flakySeedClient struct {
	swarm.Client
	fail bool
}

func (c *flakySeedClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	if c.fail {
		c.fail = false
		return swarm.Torrent{}, errors.New("transient seed failure")
	}
	return c.Client.SeedTorrent(ctx, metadata, dir)
}

func TestIncompleteCandidateCannotBorrowHeldFiles(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	firstHash := f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}

	second := f.entry(first.Hash(), 2)
	candidateDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(candidateDir, "segments"), 0o700); err != nil {
		t.Fatal(err)
	}
	segment, err := index.EncodeSegment([]index.Entry{second})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(candidateDir, "segments", "000002"), segment, 0o600); err != nil {
		t.Fatal(err)
	}
	staged := f.stageSource(candidateDir)
	metadata, err := swarm.BuildOrderedTorrent(staged, "trumpet-index-"+f.root.StatementID(), index.IndexPieceSize, []string{"segments/000002"})
	if err != nil {
		t.Fatal(err)
	}
	torrent, err := f.source.SeedTorrent(ctx, metadata.Metadata, staged)
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(f.address.RootHash, torrent.InfoHash, 2, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, record.Item); err != nil {
		t.Fatal(err)
	}

	result, err := f.follow.CheckOnce(ctx)
	if err == nil || !result.Rejected {
		t.Fatalf("incomplete candidate was accepted: result=%+v err=%v", result, err)
	}
	if f.follow.heldInfoHash != firstHash {
		t.Fatal("incomplete candidate replaced the held index")
	}
	f.verifyCurrent(t)
}

func TestSeedFailureIsRetriedNotRemembered(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	firstHash := f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	second := f.entry(first.Hash(), 2)
	secondDir := t.TempDir()
	copyTree(t, firstDir, secondDir)
	secondHash := f.publish(secondDir, f.log(t, []index.Entry{first}, []index.Entry{second}), 2)

	flaky := &flakySeedClient{Client: f.client, fail: true}
	f.follow.opts.Client = flaky
	// The held version is already seeded, so only the candidate calls
	// SeedTorrent in this check.
	f.follow.seeded = true
	f.follow.seededHash = firstHash
	result, err := f.follow.CheckOnce(ctx)
	if err == nil {
		t.Fatal("seed failure did not fail the check")
	}
	if !result.Rejected {
		t.Fatal("candidate failure was not reported")
	}
	if _, remembered := f.follow.rejected[secondHash]; remembered {
		t.Fatal("transient seed failure permanently rejected the candidate")
	}

	f.follow.opts.Client = f.client
	result, err = f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("retry after seed failure: %v", err)
	}
	if !result.Adopted || f.follow.heldInfoHash != secondHash {
		t.Fatal("candidate was not retried after a transient seed failure")
	}
}

func TestDamagedHeldIndexIsRebuilt(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	heldDir := f.currentDir(t)
	if err := os.Remove(filepath.Join(heldDir, index.IndexPaddingDirectory, "1-1")); err != nil {
		t.Fatal(err)
	}
	// Simulate a restart that notices the local damage.
	f.follow.seeded = false
	result, err := f.follow.CheckOnce(ctx)
	if err == nil {
		t.Fatal("damaged held index did not report a seed failure")
	}
	if !result.Adopted {
		t.Fatalf("damaged held index was not rebuilt: %+v", result)
	}
	if f.follow.heldInfoHash != infoHash {
		t.Fatalf("held %x, want %x", f.follow.heldInfoHash, infoHash)
	}
	f.verifyCurrent(t)
}

func TestMetadataRefetchDoesNotDownloadPayload(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	before := f.client.PiecesFetched(infoHash)
	metadataPath, err := f.store.IndexTorrentPath(f.opts.Address)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(metadataPath); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Release(infoHash, f.follow.heldDir); err != nil {
		t.Fatal(err)
	}
	f.follow.seeded = false
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatalf("CheckOnce after metadata loss: %v", err)
	}
	if after := f.client.PiecesFetched(infoHash); after != before {
		t.Fatalf("metadata refetch downloaded payload: %d -> %d", before, after)
	}
}

type oversizeSuccessClient struct {
	swarm.Client
}

func (c *oversizeSuccessClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	if progress != nil {
		progress(swarm.FetchProgress{BytesTotal: 1 << 30})
	}
	return nil
}

func TestOversizeIsRefusedEvenWhenFetchReturnsSuccess(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	second := f.entry(first.Hash(), 2)
	secondDir := t.TempDir()
	copyTree(t, firstDir, secondDir)
	secondHash := f.publish(secondDir, f.log(t, []index.Entry{first}, []index.Entry{second}), 2)

	f.follow.opts.Client = &oversizeSuccessClient{Client: f.client}
	f.follow.opts.MaxIndexBytes = 1
	result, err := f.follow.CheckOnce(ctx)
	if !errors.Is(err, ErrIndexTooLarge) {
		t.Fatalf("error = %v, want ErrIndexTooLarge", err)
	}
	if !result.Rejected {
		t.Fatal("oversize candidate was not rejected")
	}
	if _, remembered := f.follow.rejected[secondHash]; !remembered {
		t.Fatal("oversize candidate was not remembered")
	}
	f.verifyCurrent(t)
}

func TestOneShotFailureKeepsHeldIndex(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	heldDir := f.currentDir(t)
	other := filepath.Join(f.store.Root(), "one-shot")
	if _, err := f.follow.OneShot(ctx, other); err == nil {
		t.Fatal("one-shot into a second folder unexpectedly succeeded")
	}
	if _, err := os.Stat(filepath.Join(heldDir, index.IndexRootFile)); err != nil {
		t.Fatalf("one-shot failure removed the held index: %v", err)
	}
	f.verifyCurrent(t)
}

func TestCheckOnceAfterOneShotLoadsCurrentIndex(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}

	client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.store.Root(), Port: 44030, IP: "127.0.0.11"})
	opts := f.opts
	opts.Client = client
	follower, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	oneShotDir := filepath.Join(f.store.Root(), "one-shot")
	if _, err := follower.OneShot(ctx, oneShotDir); err != nil {
		t.Fatalf("OneShot: %v", err)
	}

	// A later check must load the pointer instead of treating the store as
	// empty and deleting the version the pointer names. With no seeder
	// left, that deletion would be visible.
	f.source.Close()
	f.client.Close()
	result, err := follower.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("CheckOnce after OneShot: %v", err)
	}
	if result.IndexInfoHash != infoHash || follower.heldInfoHash != infoHash {
		t.Fatalf("held %x, want %x", follower.heldInfoHash, infoHash)
	}
	f.verifyCurrent(t)
}

func TestRunChecksExactlyOncePerInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	events := newEventLog()
	f.follow.opts.OnEvent = events.add

	done := make(chan error, 1)
	go func() { done <- f.follow.Run(ctx) }()
	for !f.clock.pendingFor(DefaultCheckInterval) {
		runtime.Gosched()
	}
	f.clock.Advance(DefaultCheckInterval)
	select {
	case <-events.notify:
	case <-time.After(2 * time.Second):
		t.Fatal("no check after one interval")
	}
	// The check emits one record-republished event. A second immediate
	// check would emit another.
	select {
	case event := <-events.notify:
		t.Fatalf("second check in one interval: %+v", event)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}
