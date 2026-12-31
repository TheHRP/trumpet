package follow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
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
	badHash := f.publish(t.TempDir(), f.log(t, []index.Entry{other}), 2)

	result, err := f.follow.CheckOnce(ctx)
	if err == nil {
		t.Fatal("rewrite was accepted")
	}
	if !result.Rejected {
		t.Fatal("result does not report a rejected candidate")
	}
	if !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("error = %v, want ErrCandidateRejected", err)
	}
	if got := f.follow.heldInfoHash; got != firstHash {
		t.Fatalf("held %x, want %x", got, firstHash)
	}
	candidateDir, err := f.store.IndexVersionDir(f.address.String(), infoHashText(badHash))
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
	metadata, err := swarm.BuildOrderedTorrent(ctx, dir, "trumpet-index-"+root.StatementID(), index.IndexPieceSize, written.Files)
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
	if counter.count(secondHash) != 0 {
		t.Fatalf("oversize candidate payload fetched %d times, want 0", counter.count(secondHash))
	}
	f.verifyCurrent(t)

	f.follow.opts.MaxIndexBytes = DefaultMaxIndexBytes
	result, err = f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("tick after oversize: %v", err)
	}
	if !result.Rejected || counter.count(secondHash) != 0 {
		t.Fatalf("oversize candidate was downloaded again: result=%+v fetches=%d", result, counter.count(secondHash))
	}
}

func TestMalformedCandidateNotDownloadedAgain(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	counter := &countingClient{Client: f.client, fetches: make(map[[20]byte]int)}
	f.follow.opts.Client = counter

	// A torrent whose payload has no root.txt is malformed even though the
	// missing-file error is an *os.PathError. It must not be fetched again.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "segments"), 0o700); err != nil {
		t.Fatal(err)
	}
	second := f.entry(first.Hash(), 2)
	segment, err := index.EncodeSegment([]index.Entry{second})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "segments", "000002"), segment, 0o600); err != nil {
		t.Fatal(err)
	}
	staged := f.stageSource(dir)
	metadata, err := swarm.BuildOrderedTorrent(ctx, staged, "trumpet-index-"+f.root.StatementID(), index.IndexPieceSize, []string{"segments/000002"})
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

	if _, err := f.follow.CheckOnce(ctx); err == nil {
		t.Fatal("malformed candidate was accepted")
	}
	if _, rejected := f.follow.rejected[torrent.InfoHash]; !rejected {
		t.Fatal("malformed candidate was not remembered")
	}
	if counter.count(torrent.InfoHash) != 1 {
		t.Fatalf("malformed candidate fetched %d times, want 1", counter.count(torrent.InfoHash))
	}
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatalf("second check: %v", err)
	}
	if counter.count(torrent.InfoHash) != 1 {
		t.Fatalf("malformed candidate fetched %d times after second check", counter.count(torrent.InfoHash))
	}
	destination := filepath.Join(f.store.Root(), "one-shot-rejected")
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted a remembered malformed candidate")
	}
	if counter.count(torrent.InfoHash) != 1 {
		t.Fatalf("one-shot re-downloaded malformed candidate: %d fetches", counter.count(torrent.InfoHash))
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("rejected one-shot left a destination: %v", err)
	}
	f.verifyCurrent(t)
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

func TestMissingRootItemCacheDoesNotBlockKeyRefresh(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}

	rootItemPath, err := f.store.RootItemPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rootItemPath); err != nil {
		t.Fatal(err)
	}
	// The root item also disappears from the DHT. The verified root in the
	// current index is enough to refresh the key set.
	f.dht.LoseAll()
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	value := feed.EncodeStatementValue(f.statement.Encode())
	signature := f.operator.Sign(swarm.SigningBytes(salt, 1, value))
	var sig [keys.SignatureSize]byte
	copy(sig[:], signature)
	item := feed.Item{Salt: salt, Sequence: 1, Value: value, Signature: sig}
	copy(item.Key[:], f.operator.PublicKey())
	if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(f.address.RootHash, infoHash, 1, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, record.Item); err != nil {
		t.Fatal(err)
	}

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	result, err := fresh.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("refresh without root item: %v", err)
	}
	if result.IndexInfoHash != infoHash {
		t.Fatalf("index = %x, want %x", result.IndexInfoHash, infoHash)
	}
	if !fresh.haveRoot || fresh.haveRootItem {
		t.Fatalf("root state: haveRoot=%v haveRootItem=%v", fresh.haveRoot, fresh.haveRootItem)
	}
}

func TestOneShotDestinationLeavesNoPointerOrSeeding(t *testing.T) {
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
	if _, found, err := f.store.ReadCurrentIndex(f.address.String()); err != nil || found {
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
}

func TestOneShotAdoptsAndLeavesNoLoop(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)

	result, err := f.follow.OneShot(ctx)
	if err != nil {
		t.Fatalf("OneShot: %v", err)
	}
	if !result.Adopted || result.IndexInfoHash != infoHash {
		t.Fatalf("one-shot result = %+v", result)
	}
	f.verifyCurrent(t)

	f.source.Close()
	observerDir := t.TempDir()
	observer := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: observerDir, Port: 44021, IP: "127.0.0.11"})
	if err := observer.Fetch(ctx, infoHash, observerDir, nil, nil); err != nil {
		t.Fatalf("one-shot did not leave the adopted index seeded: %v", err)
	}
	f.clock.Advance(DefaultCheckInterval)
}

func TestCanonicalAddressUsedForStorePaths(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	typed := " \t\r\n" + strings.ToUpper(f.address.String()) + "\n "

	follower, err := New(Options{
		Address:       typed,
		Client:        f.client,
		Store:         f.store,
		Clock:         f.clock,
		IndexTimeout:  DefaultIndexTimeout,
		MaxIndexBytes: DefaultMaxIndexBytes,
	})
	if err != nil {
		t.Fatalf("New with typed address: %v", err)
	}
	if follower.StoreAddress() != f.address.String() {
		t.Fatalf("store address = %q, want canonical %q", follower.StoreAddress(), f.address.String())
	}
	if follower.RootStatementID() != f.root.StatementID() {
		t.Fatalf("storage identity = %q, want root Statement ID %q", follower.RootStatementID(), f.root.StatementID())
	}
	if _, err := f.store.FeedDir(typed); err == nil {
		t.Fatal("raw typed address was accepted as a store path")
	}
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := f.store.ReadCurrentIndex(f.address.String()); err != nil || !found {
		t.Fatalf("canonical pointer missing: found=%v err=%v", found, err)
	}
	result, err := follower.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("typed follower: %v", err)
	}
	if result.Adopted {
		t.Fatal("same canonical address adopted a second copy")
	}
	canonicalDir, err := f.store.FeedDir(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(canonicalDir); err != nil {
		t.Fatalf("canonical feed directory: %v", err)
	}
}

type batchOnlyRecorder struct {
	store *store.Store
	calls int
	keys  int
}

func (r *batchOnlyRecorder) RecordFirstSeenBatch(keys []store.FirstSeenKey, now time.Time) (map[store.FirstSeenKey]time.Time, error) {
	r.calls++
	r.keys += len(keys)
	return r.store.RecordFirstSeenBatch(keys, now)
}

func TestFirstSeenUsesBatchRecorder(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	recorder := &batchOnlyRecorder{store: f.store}
	f.follow.opts.FirstSeen = recorder

	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatalf("CheckOnce with batch-only recorder: %v", err)
	}
	if recorder.calls == 0 || recorder.keys == 0 {
		t.Fatalf("batch recorder calls=%d keys=%d, want first-seen writes", recorder.calls, recorder.keys)
	}
	if _, ok, err := f.store.FirstSeen(store.FirstSeenEntry, entry.Hash()); err != nil || !ok {
		t.Fatalf("entry first-seen: ok=%v err=%v", ok, err)
	}
	if _, ok, err := f.store.FirstSeen(store.FirstSeenStatement, f.statement.StatementID()); err != nil || !ok {
		t.Fatalf("statement first-seen: ok=%v err=%v", ok, err)
	}
}

func TestOneShotFromHeldIndexCopiesWithoutFetch(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	heldDir := f.currentDir(t)
	other := filepath.Join(f.store.Root(), "one-shot")
	before := f.client.PiecesFetched(infoHash)
	result, err := f.follow.OneShot(ctx, other)
	if err != nil {
		t.Fatalf("one-shot from held index: %v", err)
	}
	if result.IndexDir != other || len(result.Log.Entries) != 1 {
		t.Fatalf("one-shot result = %+v", result)
	}
	if after := f.client.PiecesFetched(infoHash); after != before {
		t.Fatalf("one-shot re-downloaded the held index: %d -> %d", before, after)
	}
	if _, err := os.Stat(filepath.Join(other, index.IndexRootFile)); err != nil {
		t.Fatalf("one-shot did not copy the held index: %v", err)
	}
	if _, err := os.Stat(filepath.Join(heldDir, index.IndexRootFile)); err != nil {
		t.Fatalf("one-shot removed the held index: %v", err)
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

type flakySeedClient struct {
	swarm.Client
	failures int
}

func (c *flakySeedClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	if c.failures > 0 {
		c.failures--
		return swarm.Torrent{}, errors.New("transient seed failure")
	}
	return c.Client.(swarm.FollowerClient).SeedTorrent(ctx, metadata, dir)
}

func TestTransientSeedFailureIsNotRemembered(t *testing.T) {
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

	flaky := &flakySeedClient{Client: f.client, failures: 2}
	f.follow.opts.Client = flaky
	f.follow.seeded = true
	f.follow.seededHash = firstHashForTest(t, f.follow)
	result, err := f.follow.CheckOnce(ctx)
	if err == nil {
		t.Fatal("seed failure did not fail the check")
	}
	if result.Adopted {
		t.Fatal("seed failure adopted the candidate")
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

func firstHashForTest(t *testing.T, f *Follower) [20]byte {
	t.Helper()
	return f.heldInfoHash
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

func TestIndexDownloadTimeoutIsNotRemembered(t *testing.T) {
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

// progressClient reports each step's completed bytes one minute apart on the
// fake clock, then downloads for real.
type progressClient struct {
	swarm.FollowerClient
	clock *fakeClock
	steps []int64
	// wait is the real time a timeout gets to reach the fetch, because it
	// travels through goroutines.
	wait time.Duration
}

func (c *progressClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	for _, completed := range c.steps {
		c.clock.Advance(time.Minute)
		progress(swarm.FetchProgress{BytesCompleted: completed, BytesTotal: DefaultMaxIndexBytes})
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.wait):
	}
	return c.FollowerClient.Fetch(ctx, infoHash, dir, files, progress)
}

func TestIndexTimeoutFollowsProgress(t *testing.T) {
	const step = indexProgressStep
	for _, test := range []struct {
		name  string
		steps []int64
		want  error
	}{
		{"slow but steady", []int64{0, 0, 0, step, step, step, step, 2 * step, 2 * step, 2 * step, 2 * step, 3 * step}, nil},
		{"no progress", []int64{0, 0, 0, 0, 0}, ErrIndexTimeout},
		{"trickle", []int64{1, 2, 3, 4, step - 1}, ErrIndexTimeout},
		{"same bytes again", []int64{step, 0, step, 0, step, 0}, ErrIndexTimeout},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			entry := f.entry(f.root.StatementID(), 1)
			f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
			wait := 10 * time.Second
			if test.want == nil {
				wait = 100 * time.Millisecond
			}
			f.follow.opts.Client = &progressClient{FollowerClient: f.client, clock: f.clock, steps: test.steps, wait: wait}
			result, err := f.follow.CheckOnce(context.Background())
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			if result.Adopted != (test.want == nil) {
				t.Fatalf("adopted = %v", result.Adopted)
			}
		})
	}
}

func TestOneShotFirstSeenIsWhenTheDownloadEnded(t *testing.T) {
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	f.follow.opts.Client = &progressClient{FollowerClient: f.client, clock: f.clock, steps: []int64{0, 0, 0}}
	if _, err := f.follow.OneShot(context.Background(), filepath.Join(t.TempDir(), "out")); err != nil {
		t.Fatal(err)
	}
	got, _, err := f.store.FirstSeen(store.FirstSeenEntry, entry.Hash())
	if want := f.clock.Now(); err != nil || !got.Equal(want) {
		t.Fatalf("entry first seen at %v, %v, want %v", got, err, want)
	}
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
	metadataPath, err := f.store.IndexTorrentPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(metadataPath); err != nil {
		t.Fatal(err)
	}
	sidecar, err := f.store.IndexVersionTorrentPath(f.address.String(), infoHashText(infoHash))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sidecar); err != nil {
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

func TestRestartRefetchesMissingMetadataWithoutRedownload(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	metadataPath, err := f.store.IndexTorrentPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(metadataPath); err != nil {
		t.Fatal(err)
	}
	sidecar, err := f.store.IndexVersionTorrentPath(f.address.String(), infoHashText(infoHash))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	before := f.client.PiecesFetched(infoHash)
	result, err := fresh.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("restart with missing metadata: %v", err)
	}
	if result.Adopted {
		t.Fatal("metadata-only loss caused a new adoption")
	}
	if fresh.heldInfoHash != infoHash {
		t.Fatalf("held %x, want %x", fresh.heldInfoHash, infoHash)
	}
	if after := f.client.PiecesFetched(infoHash); after != before {
		t.Fatalf("metadata refetch downloaded payload: %d -> %d", before, after)
	}
}

func TestStrayFileInCurrentIndexIsRefetched(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	current := f.currentDir(t)
	if err := os.WriteFile(filepath.Join(current, ".DS_Store"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	result, err := fresh.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("repair check: %v", err)
	}
	if !result.Adopted || fresh.heldInfoHash != infoHash {
		t.Fatalf("same version was not re-adopted after repair: result=%+v", result)
	}
	if _, err := os.Stat(filepath.Join(fresh.heldDir, ".DS_Store")); !os.IsNotExist(err) {
		t.Fatalf("stray file survived repair: %v", err)
	}
}

func TestOneShotRefusesNonEmptyDestination(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	destination := filepath.Join(f.store.Root(), "occupied")
	if err := os.MkdirAll(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(destination, "policy.txt")
	original := []byte("do not overwrite\n")
	if err := os.WriteFile(marker, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted a non-empty destination")
	}
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatal("one-shot overwrote a file in a non-empty destination")
	}
}

func TestStatementCopiesMergeBeforeCaching(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)

	feedKeyStatement := f.statement
	unsigned, err := keys.NewTrusteeStatement(
		f.root.StatementID(),
		2,
		feedKeyStatement.StatementID(),
		func() ed25519.PublicKey {
			k, _ := keys.NewFromSeed(bytes.Repeat([]byte{0x77}, 32))
			return k.PublicKey()
		}(),
		func() ed25519.PublicKey {
			k, _ := keys.NewFromSeed(bytes.Repeat([]byte{0x78}, 32))
			return k.PublicKey()
		}(),
	)
	if err != nil {
		t.Fatal(err)
	}
	copies := make([]keys.Statement, 3)
	for i := 0; i < 3; i++ {
		copies[i] = unsigned.AddSignature(f.trustees[i])
		salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewTrustee)
		if err != nil {
			t.Fatal(err)
		}
		value := feed.EncodeStatementValue(copies[i].Encode())
		signature := f.trustees[i].Sign(swarm.SigningBytes(salt, int64(10+i), value))
		var sig [keys.SignatureSize]byte
		copy(sig[:], signature)
		item := feed.Item{Salt: salt, Sequence: int64(10 + i), Value: value, Signature: sig}
		copy(item.Key[:], f.trustees[i].PublicKey())
		if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
			t.Fatal(err)
		}
	}

	// The fixture's operator item is already in the DHT. Refresh the key
	// cache directly so the test does not depend on a published record.
	if err := f.follow.refreshKeys(ctx, f.clock.Now()); err != nil {
		t.Fatalf("refreshKeys: %v", err)
	}
	id := unsigned.StatementID()
	merged, ok := f.follow.statements[id]
	if !ok {
		t.Fatal("merged statement was not cached")
	}
	if got := len(merged.CheckSignatures().Valid); got != 3 {
		t.Fatalf("merged statement has %d valid signers, want 3", got)
	}

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	fresh.loadCaches(f.clock.Now())
	observed := fresh.heldObserved()
	var found bool
	for _, statement := range observed {
		if statement.Statement.StatementID() == id {
			found = true
			if got := len(statement.Statement.CheckSignatures().Valid); got != 3 {
				t.Fatalf("reloaded statement has %d valid signers, want 3", got)
			}
		}
	}
	if !found {
		t.Fatal("merged statement was not reloaded from the cache")
	}
	path, err := f.store.KeyStatementPath(f.address.String(), id)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fromDisk, err := keys.ParseStatement(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(fromDisk.CheckSignatures().Valid); got != 3 {
		t.Fatalf("statement file has %d valid signers, want 3", got)
	}
}

func TestStaleTransportItemDoesNotOverwriteVerifiedItem(t *testing.T) {
	f := newFixture(t)
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	otherFeedKey, err := keys.NewFromSeed(bytes.Repeat([]byte{0x79}, 32))
	if err != nil {
		t.Fatal(err)
	}
	otherStatement, err := keys.NewFeedKeyStatement(f.root.StatementID(), 1, f.root.StatementID(), otherFeedKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	otherStatement = otherStatement.AddSignature(f.operator)
	newItem := func(sequence int64, statement keys.Statement) feed.Item {
		value := feed.EncodeStatementValue(statement.Encode())
		signature := f.operator.Sign(swarm.SigningBytes(salt, sequence, value))
		var sig [keys.SignatureSize]byte
		copy(sig[:], signature)
		item := feed.Item{Salt: salt, Sequence: sequence, Value: value, Signature: sig}
		copy(item.Key[:], f.operator.PublicKey())
		return item
	}
	f.follow.root, f.follow.haveRoot = f.root, true
	acceptItem := func(item feed.StatementItem) {
		t.Helper()
		if err := f.follow.acceptStatements([]feed.StatementItem{item}, nil, f.clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	newer := newItem(10, otherStatement)
	acceptItem(feed.StatementItem{
		Item:      newer,
		Statement: otherStatement,
		Kind:      keys.KindNewFeedKey,
	})
	target := statementItemKey(newer)
	path, err := f.store.KeyStatementItemPath(f.address.String(), target)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := feed.LoadItem(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Sequence != 10 {
		t.Fatalf("cached sequence = %d, want 10", loaded.Sequence)
	}

	stale := newItem(9, f.statement)
	acceptItem(feed.StatementItem{
		Item:      stale,
		Statement: f.statement,
		Kind:      keys.KindNewFeedKey,
	})
	loaded, err = feed.LoadItem(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Sequence != 10 {
		t.Fatalf("stale item replaced the verified sequence: %d", loaded.Sequence)
	}

	conflict := newItem(10, f.statement)
	acceptItem(feed.StatementItem{
		Item:      conflict,
		Statement: f.statement,
		Kind:      keys.KindNewFeedKey,
	})
	loaded, err = feed.LoadItem(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Sequence != 10 || !bytes.Equal(loaded.Value, newer.Value) {
		t.Fatal("equal-sequence conflict replaced the verified transport item")
	}
	statementPath, err := f.store.KeyStatementPath(f.address.String(), f.statement.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statementPath); err != nil {
		t.Fatalf("conflicting statement was not retained: %v", err)
	}
}

func TestUnverifiedPointerBlocksDifferentHistory(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	firstHash := f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	current := f.currentDir(t)
	// Damage the held version and leave no peer that could repair it.
	undo := damageFile(t, filepath.Join(current, "segments", "000001"))
	f.stopSource(t, firstHash, 1)

	second := f.entry(first.Hash(), 2)
	secondDir := t.TempDir()
	copyTree(t, firstDir, secondDir)
	secondHash := f.publish(secondDir, f.log(t, []index.Entry{first}, []index.Entry{second}), 2)

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	result, err := fresh.CheckOnce(ctx)
	if err == nil || !errors.Is(err, ErrUnverifiedIndex) {
		t.Fatalf("error = %v, want ErrUnverifiedIndex", err)
	}
	if result.Adopted {
		t.Fatal("unverified pointer adopted a different history")
	}
	if got, _, _ := f.store.ReadCurrentIndex(f.address.String()); got != infoHashText(firstHash) {
		t.Fatalf("pointer = %s, want first version %x", got, firstHash)
	}
	if fresh.loaded {
		t.Fatal("failed startup load was marked loaded")
	}

	undo()
	result, err = fresh.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("repair check: %v", err)
	}
	if !result.Adopted || fresh.heldInfoHash != secondHash {
		t.Fatalf("verified pointer did not resume adoption: result=%+v", result)
	}
}

func TestCandidateWithoutFeedKeyRejected(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	dir := t.TempDir()
	log := f.log(t)
	written, err := index.WriteDirectoryResult(dir, f.root, nil, f.policy, log)
	if err != nil {
		t.Fatal(err)
	}
	staged := f.stageSource(dir)
	metadata, err := swarm.BuildOrderedTorrent(ctx, staged, "trumpet-index-"+f.root.StatementID(), index.IndexPieceSize, written.Files)
	if err != nil {
		t.Fatal(err)
	}
	torrent, err := f.source.SeedTorrent(ctx, metadata.Metadata, staged)
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(f.address.RootHash, torrent.InfoHash, 1, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, record.Item); err != nil {
		t.Fatal(err)
	}

	result, err := f.follow.CheckOnce(ctx)
	if err == nil || !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("error = %v, want ErrCandidateRejected", err)
	}
	if !result.Rejected {
		t.Fatal("candidate without a feed key was not rejected")
	}
	if _, found, _ := f.store.ReadCurrentIndex(f.address.String()); found {
		t.Fatal("candidate without a feed key became current")
	}
}

func TestCandidateWithDivergentKeyHistoryRejected(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	f.publish(firstDir, f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}

	otherFeedKey, err := keys.NewFromSeed(bytes.Repeat([]byte{0x7a}, 32))
	if err != nil {
		t.Fatal(err)
	}
	otherStatement, err := keys.NewFeedKeyStatement(f.root.StatementID(), 1, f.root.StatementID(), otherFeedKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	otherStatement = otherStatement.AddSignature(f.operator)
	dir := t.TempDir()
	log := f.log(t)
	written, err := index.WriteDirectoryResult(dir, f.root, []keys.Statement{otherStatement}, f.policy, log)
	if err != nil {
		t.Fatal(err)
	}
	staged := f.stageSource(dir)
	metadata, err := swarm.BuildOrderedTorrent(ctx, staged, "trumpet-index-"+f.root.StatementID(), index.IndexPieceSize, written.Files)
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
	if err == nil || !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("error = %v, want ErrCandidateRejected", err)
	}
	if !result.Rejected {
		t.Fatal("divergent key history was not rejected")
	}
	if got := f.verifyCurrent(t).KeySet.FeedKeyStatus(); got != f.feedKey.PublicKeyText() {
		t.Fatalf("held feed key = %s, want %s", got, f.feedKey.PublicKeyText())
	}
}

type recordConflictClient struct {
	swarm.Client
	root [32]byte
	item feed.Item
}

func (c *recordConflictClient) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if bytes.Equal(salt, feed.RecordSalt(c.root)) {
		return append([]byte(nil), c.item.Value...), c.item.Sequence, c.item.Signature, nil
	}
	return c.Client.GetMutable(ctx, publicKey, salt)
}

func TestRecordSequenceConflictIsReported(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	held := f.verifyCurrent(t).Log.Head

	conflict, err := feed.SignRecord(f.address.RootHash, [20]byte{0x42}, 1, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	f.follow.opts.Client = &recordConflictClient{
		Client: f.client,
		root:   f.address.RootHash,
		item:   conflict.Item,
	}
	result, err := f.follow.CheckOnce(ctx)
	if !errors.Is(err, feed.ErrSequenceConflict) {
		t.Fatalf("error = %v, want ErrSequenceConflict", err)
	}
	if !errors.Is(result.Reason, feed.ErrSequenceConflict) {
		t.Fatalf("result reason = %v, want ErrSequenceConflict", result.Reason)
	}
	if result.Adopted {
		t.Fatal("conflicting record adopted an index")
	}
	if got := f.verifyCurrent(t).Log.Head; got != held {
		t.Fatalf("held head changed to %s", got)
	}
	// The bad item must not replace the verified record used for the next
	// conflict check.
	result, err = f.follow.CheckOnce(ctx)
	if !errors.Is(err, feed.ErrSequenceConflict) {
		t.Fatalf("second error = %v, want ErrSequenceConflict", err)
	}
	if !errors.Is(result.Reason, feed.ErrSequenceConflict) {
		t.Fatalf("second result reason = %v, want ErrSequenceConflict", result.Reason)
	}
	if got := f.verifyCurrent(t).Log.Head; got != held {
		t.Fatalf("held head changed after second conflict to %s", got)
	}
}

func TestOneShotWritesOutsideDataDirOnlyAfterVerification(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	outside := filepath.Join(t.TempDir(), "retrieve-output")

	result, err := f.follow.OneShot(ctx, outside)
	if err != nil {
		t.Fatalf("OneShot to an outside destination: %v", err)
	}
	if result.IndexInfoHash != infoHash || result.IndexDir != outside {
		t.Fatalf("one-shot result = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(outside, index.IndexRootFile)); err != nil {
		t.Fatalf("verified index was not copied to the destination: %v", err)
	}

	// A failed fetch must not create the destination at all.
	f.source.Close()
	missingRecord, err := feed.SignRecord(f.address.RootHash, [20]byte{0x77}, 2, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, missingRecord.Item); err != nil {
		t.Fatal(err)
	}
	failed := filepath.Join(t.TempDir(), "must-not-exist")
	if _, err := f.follow.OneShot(ctx, failed); err == nil {
		t.Fatal("one-shot unexpectedly fetched an unavailable index")
	}
	if _, err := os.Lstat(failed); !os.IsNotExist(err) {
		t.Fatalf("failed one-shot created its destination: %v", err)
	}
}

func TestRestartRestoresMissingFirstSeenForHeldIndex(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	path, err := f.store.FirstSeenPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Hour)
	want := time.Unix(f.clock.Now().Unix(), 0)

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.CheckOnce(ctx); err != nil {
		t.Fatalf("restart after first-seen loss: %v", err)
	}
	entrySeen, ok, err := f.store.FirstSeen(store.FirstSeenEntry, entry.Hash())
	if err != nil || !ok {
		t.Fatalf("entry first-seen: ok=%v err=%v", ok, err)
	}
	if !entrySeen.Equal(want) {
		t.Fatalf("entry first-seen = %v, want restart time %v", entrySeen, want)
	}
	statementSeen, ok, err := f.store.FirstSeen(store.FirstSeenStatement, f.statement.StatementID())
	if err != nil || !ok {
		t.Fatalf("statement first-seen: ok=%v err=%v", ok, err)
	}
	if !statementSeen.Equal(want) {
		t.Fatalf("statement first-seen = %v, want restart time %v", statementSeen, want)
	}
}

type failingFetchClient struct {
	swarm.Client
	err     error
	fetches int
}

func (c *failingFetchClient) Fetch(context.Context, [20]byte, string, []string, func(swarm.FetchProgress)) error {
	c.fetches++
	return c.err
}

func TestDeterministicFetchFailureIsRemembered(t *testing.T) {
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

	failing := &failingFetchClient{Client: f.client, err: swarm.ErrValueTooBig}
	f.follow.opts.Client = failing
	if _, err := f.follow.CheckOnce(ctx); err == nil || !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("error = %v, want ErrCandidateRejected", err)
	}
	if _, rejected := f.follow.rejected[secondHash]; !rejected {
		t.Fatal("deterministic fetch failure was not remembered")
	}
	if failing.fetches != 1 {
		t.Fatalf("fetches = %d, want 1", failing.fetches)
	}
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatalf("second check: %v", err)
	}
	if failing.fetches != 1 {
		t.Fatalf("deterministic candidate fetched %d times, want 1", failing.fetches)
	}
	f.verifyCurrent(t)
}

type offlineMetadataClient struct {
	swarm.FollowerClient
	err error
}

func (c *offlineMetadataClient) Metadata([20]byte) (swarm.Torrent, bool, error) {
	return swarm.Torrent{}, false, nil
}

func (c *offlineMetadataClient) FetchMetadata(context.Context, [20]byte) (swarm.Torrent, error) {
	return swarm.Torrent{}, c.err
}

func TestRepairDoesNotDeletePointerVersionBeforeReplacement(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	finalDir := f.currentDir(t)
	metadataPath, err := f.store.IndexTorrentPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(metadataPath); err != nil {
		t.Fatal(err)
	}
	sidecar, err := f.store.IndexVersionTorrentPath(f.address.String(), infoHashText(infoHash))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}

	f.source.Close()
	wrapped := &offlineMetadataClient{FollowerClient: f.client, err: errors.New("metadata offline")}
	fresh, err := New(Options{
		Address:       f.address.String(),
		Client:        wrapped,
		Store:         f.store,
		Clock:         f.clock,
		IndexTimeout:  DefaultIndexTimeout,
		MaxIndexBytes: DefaultMaxIndexBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.CheckOnce(ctx); err == nil {
		t.Fatal("repair unexpectedly succeeded with no metadata or payload source")
	}
	if _, err := os.Stat(filepath.Join(finalDir, index.IndexRootFile)); err != nil {
		t.Fatalf("failed repair deleted the pointer-named index: %v", err)
	}
}

func TestCandidateCannotSettleFeedKeyFork(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	baseDir := t.TempDir()
	f.publishIndex(baseDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1}), 1, f.feedKey)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}

	keyB, err := keys.NewFromSeed(bytes.Repeat([]byte{0x7b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	keyC, err := keys.NewFromSeed(bytes.Repeat([]byte{0x7c}, 32))
	if err != nil {
		t.Fatal(err)
	}
	statementB, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), keyB.PublicKey(), e1.Hash())
	if err != nil {
		t.Fatal(err)
	}
	statementB = statementB.AddSignature(f.operator)
	statementC, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), keyC.PublicKey(), e1.Hash())
	if err != nil {
		t.Fatal(err)
	}
	statementC = statementC.AddSignature(f.operator)

	// B and then C arrive through the DHT. The resolver sees both sequence-2
	// statements and stops at their common parent A.
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	putTransport := func(sequence int64, statement keys.Statement) {
		value := feed.EncodeStatementValue(statement.Encode())
		signature := f.operator.Sign(swarm.SigningBytes(salt, sequence, value))
		var sig [keys.SignatureSize]byte
		copy(sig[:], signature)
		item := feed.Item{Salt: salt, Sequence: sequence, Value: value, Signature: sig}
		copy(item.Key[:], f.operator.PublicKey())
		if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
			t.Fatal(err)
		}
	}
	putTransport(2, statementB)
	if err := f.follow.refreshKeys(ctx, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	putTransport(3, statementC)
	if err := f.follow.refreshKeys(ctx, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if !f.follow.keySet.Forked || !f.follow.keySet.HasFeedKey() {
		t.Fatalf("key set did not retain the fork: %+v", f.follow.keySet)
	}
	for _, ignored := range f.follow.keySet.Ignored {
		if !ignored.InKeyHistory {
			t.Fatalf("fork alternative %s was reported outside key history", ignored.Statement.StatementID())
		}
	}

	// Build a valid B-branch index. It extends A with B but omits the C
	// alternative the follower already holds.
	e2, err := index.NewAdd(e1.Hash(), fmt.Sprintf("%040x", 2), "data-000002", 1002, "data", 1, keyB)
	if err != nil {
		t.Fatal(err)
	}
	candidateDir := t.TempDir()
	f.writeIndexVersion(candidateDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1}))
	verification := f.writeIndexVersion(candidateDir, []keys.Statement{f.statement, statementB}, f.log(t, []index.Entry{e1}, []index.Entry{e2}))
	candidateHash := f.seedIndex(candidateDir, 3, keyB)
	candidate, err := index.VerifyDirectory(f.address, candidateDir, index.VerifyDirectoryOptions{Now: f.clock.Now()})
	if err != nil {
		t.Fatalf("candidate does not verify: %v", err)
	}
	_ = verification
	if err := f.follow.checkCandidateKeys(&candidate); err == nil {
		t.Fatal("candidate key history was accepted despite the known fork")
	}

	result, err := f.follow.CheckOnce(ctx)
	if err == nil || !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("error = %v, want ErrCandidateRejected", err)
	}
	if !result.Rejected {
		t.Fatal("candidate that settled a key-history fork was not rejected")
	}
	if got, _, _ := f.store.ReadCurrentIndex(f.address.String()); got == infoHashText(candidateHash) {
		t.Fatal("fork-settling candidate became current")
	}
	if !f.follow.keySet.Forked {
		t.Fatal("follower did not retain the fork")
	}

	// A candidate that moves the fork to sequence 1 is a different
	// history and must not pass.
	xKey, err := keys.NewFromSeed(bytes.Repeat([]byte{0x85}, 32))
	if err != nil {
		t.Fatal(err)
	}
	xStatement, err := keys.NewFeedKeyStatement(f.root.StatementID(), 1, f.root.StatementID(), xKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	xStatement = xStatement.AddSignature(f.operator)
	xDir := t.TempDir()
	f.writeIndexVersion(xDir, []keys.Statement{f.statement, xStatement, statementB, statementC}, f.log(t, []index.Entry{e1}))
	xCandidate, err := index.VerifyDirectory(f.address, xDir, index.VerifyDirectoryOptions{Now: f.clock.Now()})
	if err != nil {
		t.Fatalf("sequence-1 fork candidate does not verify: %v", err)
	}
	if err := f.follow.checkCandidateKeys(&xCandidate); err == nil {
		t.Fatal("candidate with a different fork sequence was accepted")
	}

	// A candidate carrying both alternatives does not settle the fork and
	// may be adopted: the preserved key history is complete.
	bothDir := t.TempDir()
	f.writeIndexVersion(bothDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1}))
	f.writeIndexVersion(bothDir, []keys.Statement{f.statement, statementB, statementC}, f.log(t, []index.Entry{e1}, []index.Entry{e2}))
	bothHash := f.seedIndex(bothDir, 4, keyB)
	result, err = f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("candidate carrying both fork alternatives: %v", err)
	}
	if !result.Adopted || f.follow.heldInfoHash != bothHash {
		t.Fatalf("both-alternative candidate was not adopted: result=%+v", result)
	}
}

func TestCandidateCannotReplaceConflictingTrusteeStatement(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	baseDir := t.TempDir()
	f.publishIndex(baseDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1}), 1, f.feedKey)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}

	newTrustee := func(fill byte) keys.Key {
		key, err := keys.NewFromSeed(bytes.Repeat([]byte{fill}, 32))
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	statementX, err := keys.NewTrusteeStatement(f.root.StatementID(), 2, f.statement.StatementID(), newTrustee(0x7d).PublicKey(), f.trustees[0].PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statementY, err := keys.NewTrusteeStatement(f.root.StatementID(), 2, f.statement.StatementID(), newTrustee(0x7e).PublicKey(), f.trustees[0].PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	for _, trustee := range f.trustees[:3] {
		statementX = statementX.AddSignature(trustee)
		statementY = statementY.AddSignature(trustee)
	}

	// Both valid statements arrive through the DHT under one transport
	// target. The follower keeps both even though only the latest is in the
	// DHT, and the resolver treats them as a fork.
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewTrustee)
	if err != nil {
		t.Fatal(err)
	}
	putTransport := func(sequence int64, statement keys.Statement) {
		value := feed.EncodeStatementValue(statement.Encode())
		signature := f.trustees[0].Sign(swarm.SigningBytes(salt, sequence, value))
		var sig [keys.SignatureSize]byte
		copy(sig[:], signature)
		item := feed.Item{Salt: salt, Sequence: sequence, Value: value, Signature: sig}
		copy(item.Key[:], f.trustees[0].PublicKey())
		if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
			t.Fatal(err)
		}
	}
	putTransport(2, statementX)
	if err := f.follow.refreshKeys(ctx, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	putTransport(3, statementY)
	if err := f.follow.refreshKeys(ctx, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if !f.follow.keySet.Forked {
		t.Fatal("conflicting trustee statements did not produce a fork")
	}

	candidateDir := t.TempDir()
	f.writeIndexVersion(candidateDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1}))
	f.writeIndexVersion(candidateDir, []keys.Statement{f.statement, statementY}, f.log(t, []index.Entry{e1}))
	candidateHash := f.seedIndex(candidateDir, 3, f.feedKey)
	candidate, err := index.VerifyDirectory(f.address, candidateDir, index.VerifyDirectoryOptions{Now: f.clock.Now()})
	if err != nil {
		t.Fatalf("candidate does not verify: %v", err)
	}
	if err := f.follow.checkCandidateKeys(&candidate); err == nil {
		t.Fatal("candidate key history was accepted despite the known conflicting statement")
	}

	result, err := f.follow.CheckOnce(ctx)
	if err == nil || !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("error = %v, want ErrCandidateRejected", err)
	}
	if !result.Rejected {
		t.Fatal("candidate replacing a key-history side statement was not rejected")
	}
	if got, _, _ := f.store.ReadCurrentIndex(f.address.String()); got == infoHashText(candidateHash) {
		t.Fatal("side-statement-replacing candidate became current")
	}
}

func TestStaleRecordSequenceIsIgnored(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	newer, err := feed.SignRecord(f.address.RootHash, infoHash, 10, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, newer.Item); err != nil {
		t.Fatal(err)
	}
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	stale, err := feed.SignRecord(f.address.RootHash, infoHash, 9, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	f.follow.opts.Client = &recordConflictClient{Client: f.client, root: f.address.RootHash, item: stale.Item}

	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("stale record failed the check: %v", err)
	}
	if result.Adopted {
		t.Fatal("stale record adopted an index")
	}
	if result.Record == nil || result.Record.Sequence() != 10 {
		t.Fatalf("result record = %+v, want held sequence 10", result.Record)
	}
}

func TestUnknownFetchFailureIsRetried(t *testing.T) {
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

	failing := &failingFetchClient{Client: f.client, err: errors.New("temporary client failure")}
	f.follow.opts.Client = failing
	if _, err := f.follow.CheckOnce(ctx); err == nil {
		t.Fatal("transient fetch failure returned no error")
	}
	if _, rejected := f.follow.rejected[secondHash]; rejected {
		t.Fatal("unknown transient error was remembered as a candidate rejection")
	}
	if _, err := f.follow.CheckOnce(ctx); err == nil {
		t.Fatal("transient fetch failure was not retried")
	}
	if failing.fetches != 2 {
		t.Fatalf("fetches = %d, want 2", failing.fetches)
	}
}

func TestOneShotRefusesDestinationInsideHeldIndex(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(f.currentDir(t), "sub")
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted a destination inside the held index")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("one-shot created a recursive destination: %v", err)
	}
}

func TestEventCallbackMayCallFollower(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	var follower *Follower
	opts := f.opts
	opts.OnEvent = func(Event) {
		if follower != nil {
			_, _ = follower.CurrentIndex()
		}
	}
	follower, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := follower.CheckOnce(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("CheckOnce with re-entrant callback: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event callback deadlocked the follower")
	}
}

func TestOneShotRejectsSymlinkDestinationWithTrailingSlash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symlink needs extra privilege on Windows")
	}
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := f.follow.OneShot(ctx, link+string(filepath.Separator)); err == nil {
		t.Fatal("one-shot accepted a symbolic-link destination")
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("one-shot wrote through the symbolic-link destination")
	}
}

func TestOneShotUsesHeldIndexWhenDHTOffline(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	f.dht.SetFault(errors.New("DHT offline"))
	destination := filepath.Join(t.TempDir(), "offline-copy")
	result, err := f.follow.OneShot(ctx, destination)
	if err != nil {
		t.Fatalf("one-shot with verified held index and DHT outage: %v", err)
	}
	if result.IndexInfoHash != infoHash || len(result.Log.Entries) != 1 {
		t.Fatalf("one-shot result = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(destination, index.IndexRootFile)); err != nil {
		t.Fatalf("offline one-shot did not copy the held index: %v", err)
	}
}

func TestOneShotIgnoresStaleRecordCacheWhenPointerIsNewer(t *testing.T) {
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
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}

	staleRecord, err := feed.SignRecord(f.address.RootHash, firstHash, 1, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	recordPath, err := f.store.DHTRecordPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveRecord(recordPath, staleRecord); err != nil {
		t.Fatal(err)
	}
	f.dht.SetFault(errors.New("DHT offline"))

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "current")
	result, err := fresh.OneShot(ctx, destination)
	if err != nil {
		t.Fatalf("one-shot with stale record cache: %v", err)
	}
	if result.IndexInfoHash != secondHash {
		t.Fatalf("one-shot used stale index %x, want current %x", result.IndexInfoHash, secondHash)
	}
}

func TestOneShotRefusesCorruptPadding(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	current := f.currentDir(t)
	padding := filepath.Join(current, index.IndexPaddingDirectory, "1-1")
	data, err := os.ReadFile(padding)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("empty padding file")
	}
	data[0] ^= 0xff
	if err := os.WriteFile(padding, data, 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "corrupt")
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted corrupt padding")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed one-shot left its destination behind: %v", err)
	}
}

func TestSequenceOneForkKeepsReturningFollowersFeedKey(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	otherKey, err := keys.NewFromSeed(bytes.Repeat([]byte{0x7f}, 32))
	if err != nil {
		t.Fatal(err)
	}
	alternative, err := keys.NewFeedKeyStatement(f.root.StatementID(), 1, f.root.StatementID(), otherKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	alternative = alternative.AddSignature(f.operator)
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	value := feed.EncodeStatementValue(alternative.Encode())
	signature := f.operator.Sign(swarm.SigningBytes(salt, 2, value))
	var sig [keys.SignatureSize]byte
	copy(sig[:], signature)
	item := feed.Item{Salt: salt, Sequence: 2, Value: value, Signature: sig}
	copy(item.Key[:], f.operator.PublicKey())
	if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
		t.Fatal(err)
	}

	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("sequence-1 fork stopped the follower: %v", err)
	}
	if result.Adopted {
		t.Fatal("fork check adopted an index")
	}
	if !f.follow.keySet.Forked || !f.follow.keySet.HasFeedKey() {
		t.Fatalf("key set = %+v, want preserved feed key and fork", f.follow.keySet)
	}
	if !bytes.Equal(f.follow.keySet.FeedKey, f.feedKey.PublicKey()) {
		t.Fatalf("feed key = %s, want held key %s", f.follow.keySet.FeedKeyStatus(), f.feedKey.PublicKeyText())
	}
}

func TestCandidateWithDifferentSegmentBoundariesReusesOnlyMatchingFiles(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	firstDir := t.TempDir()
	f.publish(firstDir, f.log(t, []index.Entry{e1}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	e2 := f.entry(e1.Hash(), 2)
	candidateDir := t.TempDir()
	candidateHash := f.publishIndex(candidateDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1, e2}), 2, f.feedKey)

	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("candidate with different segment boundaries: %v", err)
	}
	if !result.Adopted || f.follow.heldInfoHash != candidateHash {
		t.Fatalf("candidate was not adopted: result=%+v", result)
	}
	if len(result.Log.Entries) != 2 {
		t.Fatalf("log entries = %d, want 2", len(result.Log.Entries))
	}
}

func TestOneShotWithStrayFileUsesNetworkIndex(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.currentDir(t), ".DS_Store"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "network-copy")
	result, err := f.follow.OneShot(ctx, destination)
	if err != nil {
		t.Fatalf("one-shot with stray local file: %v", err)
	}
	if result.IndexInfoHash != infoHash {
		t.Fatalf("one-shot index = %x, want %x", result.IndexInfoHash, infoHash)
	}
	if _, err := os.Stat(filepath.Join(destination, index.IndexRootFile)); err != nil {
		t.Fatalf("one-shot did not fetch a clean copy: %v", err)
	}
}

func TestSameLengthDamageIsRefetchedBeforeRejection(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	segment := filepath.Join(f.currentDir(t), index.IndexSegmentsDirectory, "000001")
	data, err := os.ReadFile(segment)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 2 {
		t.Fatal("segment too short")
	}
	data[len(data)-2] ^= 0x01
	if err := os.WriteFile(segment, data, 0o600); err != nil {
		t.Fatal(err)
	}

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	result, err := fresh.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("same-length damaged index was not repaired: %v", err)
	}
	if !result.Adopted || fresh.heldInfoHash != infoHash {
		t.Fatalf("repair result = %+v", result)
	}
	verify := f.verifyCurrent(t)
	if len(verify.Log.Entries) != 1 {
		t.Fatalf("repaired log has %d entries, want 1", len(verify.Log.Entries))
	}
}

func TestOneShotReportsRecordConflict(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	conflict, err := feed.SignRecord(f.address.RootHash, [20]byte{0x43}, 1, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.currentDir(t), ".DS_Store"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.follow.opts.Client = &recordConflictClient{Client: f.client, root: f.address.RootHash, item: conflict.Item}
	destination := filepath.Join(t.TempDir(), "conflict")
	if _, err := f.follow.OneShot(ctx, destination); !errors.Is(err, feed.ErrSequenceConflict) {
		t.Fatalf("error = %v, want ErrSequenceConflict", err)
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("conflicting one-shot created its destination: %v", err)
	}
}

func TestOneShotRejectsSymlinkedAncestorOfMissingDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symlink needs extra privilege on Windows")
	}
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(f.currentDir(t), link); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(link, "new", "child")
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted a destination under a symlinked ancestor")
	}
	if _, err := os.Lstat(filepath.Join(f.currentDir(t), "new")); !os.IsNotExist(err) {
		t.Fatalf("one-shot created a directory through the symlinked ancestor: %v", err)
	}
}

func TestMalformedRecordItemIsIgnored(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	salt := feed.RecordSalt(f.address.RootHash)
	value := []byte("not a record")
	signature := f.feedKey.Sign(swarm.SigningBytes(salt, 2, value))
	var sig [keys.SignatureSize]byte
	copy(sig[:], signature)
	item := feed.Item{Salt: salt, Sequence: 2, Value: value, Signature: sig}
	copy(item.Key[:], f.feedKey.PublicKey())
	f.follow.opts.Client = &recordConflictClient{Client: f.client, root: f.address.RootHash, item: item}

	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("malformed record item failed the check: %v", err)
	}
	if result.Adopted {
		t.Fatal("malformed record item adopted an index")
	}
}

func TestOneShotRepairsFirstSeenLossOnRunningFollower(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	path, err := f.store.FirstSeenPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Hour)
	want := time.Unix(f.clock.Now().Unix(), 0)
	destination := filepath.Join(t.TempDir(), "after-loss")
	if _, err := f.follow.OneShot(ctx, destination); err != nil {
		t.Fatalf("OneShot after first-seen loss: %v", err)
	}
	entrySeen, ok, err := f.store.FirstSeen(store.FirstSeenEntry, entry.Hash())
	if err != nil || !ok || !entrySeen.Equal(want) {
		t.Fatalf("entry first-seen = %v, ok=%v err=%v, want %v", entrySeen, ok, err, want)
	}
	statementSeen, ok, err := f.store.FirstSeen(store.FirstSeenStatement, f.statement.StatementID())
	if err != nil || !ok || !statementSeen.Equal(want) {
		t.Fatalf("statement first-seen = %v, ok=%v err=%v, want %v", statementSeen, ok, err, want)
	}
}

func TestOneShotWithStrayFileStillRejectsRewrittenHistory(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.currentDir(t), ".DS_Store"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := f.entry(f.root.StatementID(), 2)
	f.publish(t.TempDir(), f.log(t, []index.Entry{other}), 2)
	client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.store.Root(), Port: 44041, IP: "127.0.0.41"})
	opts := f.opts
	opts.Client = client
	fresh, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "rewrite")
	if _, err := fresh.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted a rewritten history")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("rewritten one-shot left a destination: %v", err)
	}
}

func TestOneShotWithSequenceOneForkDoesNotUseBaseline(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	otherKey, err := keys.NewFromSeed(bytes.Repeat([]byte{0x80}, 32))
	if err != nil {
		t.Fatal(err)
	}
	alternative, err := keys.NewFeedKeyStatement(f.root.StatementID(), 1, f.root.StatementID(), otherKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	alternative = alternative.AddSignature(f.operator)
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	value := feed.EncodeStatementValue(alternative.Encode())
	signature := f.operator.Sign(swarm.SigningBytes(salt, 2, value))
	var sig [keys.SignatureSize]byte
	copy(sig[:], signature)
	item := feed.Item{Salt: salt, Sequence: 2, Value: value, Signature: sig}
	copy(item.Key[:], f.operator.PublicKey())
	if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
		t.Fatal(err)
	}

	client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.store.Root(), Port: 44042, IP: "127.0.0.42"})
	opts := f.opts
	opts.Client = client
	fresh, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "fork")
	if _, err := fresh.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot used an unforked baseline to settle a fork")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("forked one-shot left a destination: %v", err)
	}
}

func TestSequenceOneForkKeepsLaterKeyHistory(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	keyK2, err := keys.NewFromSeed(bytes.Repeat([]byte{0x81}, 32))
	if err != nil {
		t.Fatal(err)
	}
	statementK2, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), keyK2.PublicKey(), e1.Hash())
	if err != nil {
		t.Fatal(err)
	}
	statementK2 = statementK2.AddSignature(f.operator)
	baseDir := t.TempDir()
	baseHash := f.publishIndex(baseDir, []keys.Statement{f.statement, statementK2}, f.log(t, []index.Entry{e1}), 1, f.feedKey)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.follow.keySet.FeedKey, keyK2.PublicKey()) {
		t.Fatalf("feed key = %s, want K2", f.follow.keySet.FeedKeyStatus())
	}
	recordK2, err := feed.SignRecord(f.address.RootHash, baseHash, 2, keyK2)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, recordK2.Item); err != nil {
		t.Fatal(err)
	}

	alternativeKey, err := keys.NewFromSeed(bytes.Repeat([]byte{0x82}, 32))
	if err != nil {
		t.Fatal(err)
	}
	alternative, err := keys.NewFeedKeyStatement(f.root.StatementID(), 1, f.root.StatementID(), alternativeKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	alternative = alternative.AddSignature(f.operator)
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	value := feed.EncodeStatementValue(alternative.Encode())
	signature := f.operator.Sign(swarm.SigningBytes(salt, 2, value))
	var sig [keys.SignatureSize]byte
	copy(sig[:], signature)
	item := feed.Item{Salt: salt, Sequence: 2, Value: value, Signature: sig}
	copy(item.Key[:], f.operator.PublicKey())
	if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
		t.Fatal(err)
	}

	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("sequence-1 fork discarded later key history: %v", err)
	}
	if result.Adopted {
		t.Fatal("fork check adopted an index")
	}
	if !f.follow.keySet.Forked || !f.follow.keySet.HasFeedKey() {
		t.Fatalf("key set = %+v, want fork and preserved K2", f.follow.keySet)
	}
	if !bytes.Equal(f.follow.keySet.FeedKey, keyK2.PublicKey()) {
		t.Fatalf("feed key = %s, want K2", f.follow.keySet.FeedKeyStatus())
	}
	if len(f.follow.keySet.KeyHistoryStatements) != 3 {
		t.Fatalf("key history has %d statements, want K1, K2 and the fork alternative", len(f.follow.keySet.KeyHistoryStatements))
	}

	candidateDir := t.TempDir()
	f.writeIndexVersion(candidateDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1}))
	f.writeIndexVersion(candidateDir, []keys.Statement{f.statement, statementK2, alternative}, f.log(t, []index.Entry{e1}))
	candidateHash := f.seedIndex(candidateDir, 3, keyK2)
	result, err = f.follow.CheckOnce(ctx)
	if err == nil || !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("fork-carrying candidate error = %v, want ErrCandidateRejected", err)
	}
	if result.Adopted || f.follow.heldInfoHash == candidateHash {
		t.Fatalf("no-feed-key fork candidate became current: result=%+v", result)
	}
	if !bytes.Equal(f.follow.keySet.FeedKey, keyK2.PublicKey()) {
		t.Fatalf("rejected fork candidate rolled back to %s", f.follow.keySet.FeedKeyStatus())
	}
}

func TestOneShotRejectsSymlinkedParentRedirect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symlink needs extra privilege on Windows")
	}
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	outside := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(link, "new")
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted a destination reached through a symlink")
	}
	if _, err := os.Lstat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Fatalf("one-shot wrote through the symlinked parent: %v", err)
	}
}

func TestOneShotRefusesUnreadablePointer(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pointer, err := f.store.CurrentIndexPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointer, []byte("corrupt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.store.Root(), Port: 44043, IP: "127.0.0.43"})
	opts := f.opts
	opts.Client = client
	fresh, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "pointer")
	if _, err := fresh.OneShot(ctx, destination); !errors.Is(err, ErrUnverifiedIndex) {
		t.Fatalf("error = %v, want ErrUnverifiedIndex", err)
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed one-shot created its destination: %v", err)
	}
}

type recordFaultClient struct {
	swarm.Client
	root [32]byte
	err  error
}

func (c *recordFaultClient) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if bytes.Equal(salt, feed.RecordSalt(c.root)) {
		return nil, 0, [64]byte{}, c.err
	}
	return c.Client.GetMutable(ctx, publicKey, salt)
}

func TestOneShotUsesBaselineOnRecordLookupOutage(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	f.follow.opts.Client = &recordFaultClient{Client: f.client, root: f.address.RootHash, err: errors.New("record lookup failed")}
	destination := filepath.Join(t.TempDir(), "record-outage")
	result, err := f.follow.OneShot(ctx, destination)
	if err != nil {
		t.Fatalf("one-shot with record-only outage: %v", err)
	}
	if result.IndexInfoHash != infoHash {
		t.Fatalf("one-shot index = %x, want %x", result.IndexInfoHash, infoHash)
	}
}

func TestOneShotBaselineMustExtendHeldLog(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{first}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	other := f.entry(f.root.StatementID(), 2)
	otherHash := f.publish(t.TempDir(), f.log(t, []index.Entry{other}), 2)
	if err := f.store.WriteCurrentIndex(f.address.String(), infoHashText(otherHash)); err != nil {
		t.Fatal(err)
	}
	f.dht.SetFault(errors.New("DHT offline"))
	destination := filepath.Join(t.TempDir(), "rewrite")
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted a pointer that rewrote the held log")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("rewritten baseline left a destination: %v", err)
	}
}

func TestHeldIndexWithoutRecordCacheIsNotAnError(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	recordPath, err := f.store.DHTRecordPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(recordPath); err != nil {
		t.Fatal(err)
	}
	f.dht.LoseAll()
	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.CheckOnce(ctx); err != nil {
		t.Fatalf("held index with no record returned an error: %v", err)
	}
	if !fresh.hasHeld {
		t.Fatal("verified held index was lost")
	}
}

func TestDeletedPointerIsRecoveredFromTheVersionOnDisk(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pointer, err := f.store.CurrentIndexPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(pointer); err != nil {
		t.Fatal(err)
	}
	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.load(ctx, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if fresh.pointerHash != infoHashText(infoHash) || fresh.pointerUnverified {
		t.Fatalf("pointer state after recovery: hash=%q unverified=%v", fresh.pointerHash, fresh.pointerUnverified)
	}
}

func TestFailedOneShotInvalidatesRunningHeldIndex(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(f.currentDir(t), index.IndexRootFile)
	if err := os.WriteFile(root, []byte("damaged root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "damaged")
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted the damaged held index")
	}
	if f.follow.hasHeld || f.follow.seeded {
		t.Fatalf("one-shot left unverified held state: hasHeld=%v seeded=%v", f.follow.hasHeld, f.follow.seeded)
	}
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatalf("check after one-shot damage did not repair: %v", err)
	}
	if !f.follow.hasHeld || !f.follow.seeded {
		t.Fatalf("repair did not restore held seeding: hasHeld=%v seeded=%v", f.follow.hasHeld, f.follow.seeded)
	}
}

func TestOneShotRejectsDanglingSymlinkAncestor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symlink needs extra privilege on Windows")
	}
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{entry}), 1)
	parent := t.TempDir()
	link := filepath.Join(parent, "link")
	target := filepath.Join(parent, "new-target")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(link, "child")
	if _, err := f.follow.OneShot(ctx, destination); err == nil {
		t.Fatal("one-shot accepted a dangling symlink ancestor")
	}
	if _, err := os.Lstat(filepath.Join(target, "child")); !os.IsNotExist(err) {
		t.Fatalf("one-shot wrote through the dangling symlink: %v", err)
	}
}

func TestForkAfterKeyRotationKeepsRotatedKey(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	keyK2, err := keys.NewFromSeed(bytes.Repeat([]byte{0x83}, 32))
	if err != nil {
		t.Fatal(err)
	}
	statementK2, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), keyK2.PublicKey(), e1.Hash())
	if err != nil {
		t.Fatal(err)
	}
	statementK2 = statementK2.AddSignature(f.operator)
	baseDir := t.TempDir()
	baseHash := f.publishIndex(baseDir, []keys.Statement{f.statement, statementK2}, f.log(t, []index.Entry{e1}), 1, f.feedKey)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	recordK2, err := feed.SignRecord(f.address.RootHash, baseHash, 2, keyK2)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, recordK2.Item); err != nil {
		t.Fatal(err)
	}

	alternativeKey, err := keys.NewFromSeed(bytes.Repeat([]byte{0x84}, 32))
	if err != nil {
		t.Fatal(err)
	}
	alternative, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), alternativeKey.PublicKey(), e1.Hash())
	if err != nil {
		t.Fatal(err)
	}
	alternative = alternative.AddSignature(f.operator)
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	value := feed.EncodeStatementValue(alternative.Encode())
	signature := f.operator.Sign(swarm.SigningBytes(salt, 3, value))
	var sig [keys.SignatureSize]byte
	copy(sig[:], signature)
	item := feed.Item{Salt: salt, Sequence: 3, Value: value, Signature: sig}
	copy(item.Key[:], f.operator.PublicKey())
	if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
		t.Fatal(err)
	}

	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatalf("fork after rotation: %v", err)
	}
	if !f.follow.keySet.Forked || !f.follow.keySet.HasFeedKey() {
		t.Fatalf("key set = %+v, want preserved rotated key", f.follow.keySet)
	}
	if !bytes.Equal(f.follow.keySet.FeedKey, keyK2.PublicKey()) {
		t.Fatalf("feed key = %s, want rotated K2", f.follow.keySet.FeedKeyStatus())
	}
	if len(f.follow.keySet.KeyHistoryStatements) != 3 {
		t.Fatalf("key history has %d statements, want K1, K2 and the fork alternative", len(f.follow.keySet.KeyHistoryStatements))
	}

	candidateDir := t.TempDir()
	f.writeIndexVersion(candidateDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1}))
	f.writeIndexVersion(candidateDir, []keys.Statement{f.statement, statementK2, alternative}, f.log(t, []index.Entry{e1}))
	candidateHash := f.seedIndex(candidateDir, 3, keyK2)
	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatalf("adopting the fork-carrying index: %v", err)
	}
	if !result.Adopted || f.follow.heldInfoHash != candidateHash {
		t.Fatalf("fork-carrying index was not adopted: result=%+v", result)
	}
	if !bytes.Equal(f.follow.keySet.FeedKey, keyK2.PublicKey()) {
		t.Fatalf("adopting the fork rolled back to %s", f.follow.keySet.FeedKeyStatus())
	}
	if !f.follow.keySet.Forked {
		t.Fatal("adopted fork did not stay marked as forked")
	}
}

func TestForkAfterTwoRotationsUsesNewestResolverKey(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	baseDir := t.TempDir()
	f.publishIndex(baseDir, []keys.Statement{f.statement}, f.log(t, []index.Entry{e1}), 1, f.feedKey)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	keyK2, err := keys.NewFromSeed(bytes.Repeat([]byte{0x86}, 32))
	if err != nil {
		t.Fatal(err)
	}
	keyK3, err := keys.NewFromSeed(bytes.Repeat([]byte{0x87}, 32))
	if err != nil {
		t.Fatal(err)
	}
	e2 := f.entry(e1.Hash(), 2)
	k2, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), keyK2.PublicKey(), e1.Hash())
	if err != nil {
		t.Fatal(err)
	}
	k2 = k2.AddSignature(f.operator)
	k3, err := keys.NewFeedKeyStatement(f.root.StatementID(), 3, k2.StatementID(), keyK3.PublicKey(), e2.Hash())
	if err != nil {
		t.Fatal(err)
	}
	k3 = k3.AddSignature(f.operator)
	alternativeKey, err := keys.NewFromSeed(bytes.Repeat([]byte{0x88}, 32))
	if err != nil {
		t.Fatal(err)
	}
	alternative, err := keys.NewFeedKeyStatement(f.root.StatementID(), 3, k2.StatementID(), alternativeKey.PublicKey(), e2.Hash())
	if err != nil {
		t.Fatal(err)
	}
	alternative = alternative.AddSignature(f.operator)
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	put := func(sequence int64, statement keys.Statement) {
		value := feed.EncodeStatementValue(statement.Encode())
		signature := f.operator.Sign(swarm.SigningBytes(salt, sequence, value))
		var sig [keys.SignatureSize]byte
		copy(sig[:], signature)
		item := feed.Item{Salt: salt, Sequence: sequence, Value: value, Signature: sig}
		copy(item.Key[:], f.operator.PublicKey())
		if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
			t.Fatal(err)
		}
	}
	// The follower holds K1 only; K2 and K3 arrived while it was offline.
	f.follow.statements[k2.StatementID()] = k2
	f.follow.statements[k3.StatementID()] = k3
	put(4, alternative)
	if err := f.follow.refreshKeys(ctx, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if !f.follow.keySet.Forked || !f.follow.keySet.HasFeedKey() {
		t.Fatalf("key set = %+v, want fork with K2", f.follow.keySet)
	}
	if !bytes.Equal(f.follow.keySet.FeedKey, keyK2.PublicKey()) {
		t.Fatalf("feed key = %s, want K2", f.follow.keySet.FeedKeyStatus())
	}
}

func TestCandidateWithUnknownLayoutFileRejected(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	entry := f.entry(f.root.StatementID(), 1)
	dir := t.TempDir()
	written := f.writeIndexVersion(dir, []keys.Statement{f.statement}, f.log(t, []index.Entry{entry}))
	if err := os.WriteFile(filepath.Join(dir, "junk.txt"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := append(append([]string(nil), written.Files...), "junk.txt")
	staged := f.stageSource(dir)
	metadata, err := swarm.BuildOrderedTorrent(ctx, staged, "trumpet-index-"+f.root.StatementID(), index.IndexPieceSize, files)
	if err != nil {
		t.Fatal(err)
	}
	torrent, err := f.source.SeedTorrent(ctx, metadata.Metadata, staged)
	if err != nil {
		t.Fatal(err)
	}
	record, err := feed.SignRecord(f.address.RootHash, torrent.InfoHash, 1, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, record.Item); err != nil {
		t.Fatal(err)
	}

	result, err := f.follow.CheckOnce(ctx)
	if err == nil || !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("error = %v, want ErrCandidateRejected", err)
	}
	if !result.Rejected {
		t.Fatal("unknown layout file was not reported as rejected")
	}
}

func TestFreshFollowerStopsAtFork(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{e1}), 1)
	keyB, err := keys.NewFromSeed(bytes.Repeat([]byte{0x89}, 32))
	if err != nil {
		t.Fatal(err)
	}
	keyC, err := keys.NewFromSeed(bytes.Repeat([]byte{0x8a}, 32))
	if err != nil {
		t.Fatal(err)
	}
	statementB, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), keyB.PublicKey(), e1.Hash())
	if err != nil {
		t.Fatal(err)
	}
	statementB = statementB.AddSignature(f.operator)
	statementC, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), keyC.PublicKey(), e1.Hash())
	if err != nil {
		t.Fatal(err)
	}
	statementC = statementC.AddSignature(f.operator)

	fresh, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	fresh.loadCaches(f.clock.Now())
	fresh.statements[statementB.StatementID()] = statementB
	fresh.statements[statementC.StatementID()] = statementC
	if _, err := fresh.CheckOnce(ctx); !errors.Is(err, ErrForkedKeyHistory) {
		t.Fatalf("error = %v, want ErrForkedKeyHistory", err)
	}
	if _, found, _ := f.store.ReadCurrentIndex(f.address.String()); found {
		t.Fatal("fresh follower adopted an index while key history was forked")
	}
}

// putRotation puts a new-feed-key statement for sequence 2 in the DHT, and
// nowhere else, and returns the key it names and the statement.
func (f *fixture) rotation(after string) (keys.Key, keys.Statement) {
	f.t.Helper()
	next, err := keys.NewFromSeed(bytes.Repeat([]byte{0x91}, 32))
	if err != nil {
		f.t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), next.PublicKey(), after)
	if err != nil {
		f.t.Fatal(err)
	}
	return next, statement.AddSignature(f.operator)
}

func (f *fixture) putRotation(after string) (keys.Key, keys.Statement) {
	f.t.Helper()
	next, statement := f.rotation(after)
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		f.t.Fatal(err)
	}
	value := feed.EncodeStatementValue(statement.Encode())
	item := feed.Item{Salt: salt, Sequence: 2, Value: value}
	copy(item.Signature[:], f.operator.Sign(swarm.SigningBytes(salt, 2, value)))
	copy(item.Key[:], f.operator.PublicKey())
	if err := feed.PutStatementItem(context.Background(), f.dht, item); err != nil {
		f.t.Fatal(err)
	}
	return next, statement
}

// checkOnlyFirstAuthorized requires e1 to count and e2 to be ignored, in the
// log and in every field of the verification that repeats its statuses.
func checkOnlyFirstAuthorized(t *testing.T, name string, log index.Log, verification *index.DirectoryVerification, feedKey keys.Key) {
	t.Helper()
	if !log.OK() || len(log.EntryInfo) != 2 {
		t.Fatalf("%s: log ok=%v err=%v with %d statuses", name, log.OK(), log.Err, len(log.EntryInfo))
	}
	if !log.EntryInfo[0].OK() || log.EntryInfo[1].OK() {
		t.Fatalf("%s: e1 ok=%v, e2 ok=%v; want only e1", name, log.EntryInfo[0].OK(), log.EntryInfo[1].OK())
	}
	if len(verification.VerifiedLog.AuthorizedEntries()) != 1 || len(verification.IgnoredEntries) != 1 ||
		len(verification.Ignored) != 1 || len(verification.AllIgnored) != 1 {
		t.Fatalf("%s: verification still reports the old statuses", name)
	}
	if !bytes.Equal(verification.KeySet.FeedKey, feedKey.PublicKey()) {
		t.Fatalf("%s: verification feed key = %s, want K2", name, verification.KeySet.FeedKeyStatus())
	}
}

func TestRotationAnchorInsideHeldLogReauthorizesIt(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	e2 := f.entry(e1.Hash(), 2)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{e1, e2}), 1)
	before, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Log.AuthorizedEntries()) != 2 {
		t.Fatal("both entries should count under K1")
	}

	keyK2, statementK2 := f.putRotation(e1.Hash())
	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkOnlyFirstAuthorized(t, "CheckOnce", result.Log, result.Verification, keyK2)
	current, ok := f.follow.CurrentIndex()
	if !ok {
		t.Fatal("held index was dropped")
	}
	checkOnlyFirstAuthorized(t, "CurrentIndex", current.Log, &current, keyK2)
	if len(before.Log.AuthorizedEntries()) != 2 || len(before.Verification.Log.AuthorizedEntries()) != 2 {
		t.Fatal("the rotation changed an earlier result")
	}

	// The new key's record still names the held index, which does not carry
	// the statement. A one-shot copy must use the rotated keys too.
	record, err := feed.SignRecord(f.address.RootHash, infoHash, 2, keyK2)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, record.Item); err != nil {
		t.Fatal(err)
	}
	copied, err := f.follow.OneShot(ctx, filepath.Join(t.TempDir(), "copy"))
	if err != nil {
		t.Fatal(err)
	}
	checkOnlyFirstAuthorized(t, "OneShot", copied.Log, copied.Verification, keyK2)

	// A restart loads the index with its own K1 history, then learns K2.
	restarted, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	result, err = restarted.CheckOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkOnlyFirstAuthorized(t, "restart", result.Log, result.Verification, keyK2)

	// An index that carries the statement replaces the re-authorized view.
	e3, err := index.NewAdd(e2.Hash(), strings.Repeat("3", 40), "data-000003", 1003, "data", 1, keyK2)
	if err != nil {
		t.Fatal(err)
	}
	next := f.publishIndex(t.TempDir(), []keys.Statement{f.statement, statementK2}, f.log(t, []index.Entry{e1, e2}, []index.Entry{e3}), 3, keyK2)
	result, err = restarted.CheckOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Adopted || result.IndexInfoHash != next || len(result.Log.EntryInfo) != 3 ||
		result.Log.EntryInfo[1].OK() || !result.Log.EntryInfo[2].OK() {
		t.Fatalf("index after the rotation: adopted=%v statuses=%+v", result.Adopted, result.Log.EntryInfo)
	}
}

func TestRotationAnchorAheadOfHeldLogKeepsHeldEntries(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	e2 := f.entry(e1.Hash(), 2)
	f.publish(t.TempDir(), f.log(t, []index.Entry{e1}), 1)
	if _, err := f.follow.CheckOnce(ctx); err != nil {
		t.Fatal(err)
	}
	keyK2, _ := f.putRotation(e2.Hash())
	result, err := f.follow.CheckOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Log.OK() || len(result.Log.AuthorizedEntries()) != 1 {
		t.Fatalf("held entry lost its effect: ok=%v err=%v", result.Log.OK(), result.Log.Err)
	}
	if !bytes.Equal(result.KeySet.FeedKey, keyK2.PublicKey()) {
		t.Fatalf("feed key = %s, want K2", result.KeySet.FeedKeyStatus())
	}
}

// heldBehindRotation returns a follower that holds an index with e1 only and
// knows a rotation to K2 anchored at e2, which that index does not have. A
// record signed by K2 names the held index.
func heldBehindRotation(t *testing.T) (f *fixture, e1, e2 index.Entry, keyK2 keys.Key, statementK2 keys.Statement) {
	t.Helper()
	f = newFixture(t)
	e1 = f.entry(f.root.StatementID(), 1)
	e2 = f.entry(e1.Hash(), 2)
	infoHash := f.publish(t.TempDir(), f.log(t, []index.Entry{e1}), 1)
	mustCheck(t, f.follow)
	keyK2, statementK2 = f.putRotation(e2.Hash())
	record, err := feed.SignRecord(f.address.RootHash, infoHash, 2, keyK2)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(context.Background(), f.dht, record.Item); err != nil {
		t.Fatal(err)
	}
	mustCheck(t, f.follow)
	return f, e1, e2, keyK2, statementK2
}

// checkSameAsCurrent requires log and verification to authorize exactly the
// entries CurrentIndex does, which must be e1 alone, under K2's key set.
func checkSameAsCurrent(t *testing.T, follower *Follower, log index.Log, verification *index.DirectoryVerification, e1 index.Entry, keyK2 keys.Key) {
	t.Helper()
	current, ok := follower.CurrentIndex()
	if !ok {
		t.Fatal("held index was dropped")
	}
	for name, got := range map[string]index.Log{"CurrentIndex": current.Log, "log": log, "verification": verification.VerifiedLog} {
		entries := got.AuthorizedEntries()
		if !got.OK() || len(entries) != 1 || entries[0].Hash() != e1.Hash() {
			t.Fatalf("%s: ok=%v err=%v with %d authorized entries, want e1 alone", name, got.OK(), got.Err, len(entries))
		}
	}
	if !bytes.Equal(verification.KeySet.FeedKey, keyK2.PublicKey()) {
		t.Fatalf("feed key = %s, want K2", verification.KeySet.FeedKeyStatus())
	}
}

func TestOneShotCopiesHeldIndexBehindRotationAnchor(t *testing.T) {
	f, e1, _, keyK2, _ := heldBehindRotation(t)
	copied, err := f.follow.OneShot(context.Background(), filepath.Join(t.TempDir(), "copy"))
	if err != nil {
		t.Fatal(err)
	}
	checkSameAsCurrent(t, f.follow, copied.Log, copied.Verification, e1, keyK2)

	// The baseline copy follows the same rule.
	ctx := context.Background()
	metadata, err := f.follow.metadataForInfoHash(ctx, f.follow.heldInfoHash)
	if err != nil {
		t.Fatal(err)
	}
	copied, err = f.follow.copyVerifiedOneShot(ctx, filepath.Join(t.TempDir(), "baseline"), false, f.clock.Now(), Result{}, f.follow.heldDir, f.follow.heldInfoHash, metadata)
	if err != nil {
		t.Fatal(err)
	}
	checkSameAsCurrent(t, f.follow, copied.Log, copied.Verification, e1, keyK2)
}

func TestRepairOfHeldIndexBehindRotationAnchor(t *testing.T) {
	f, e1, _, keyK2, _ := heldBehindRotation(t)
	damageFile(t, filepath.Join(f.currentDir(t), "segments", "000001"))
	f.clock.Advance(SelfCheckCycle)
	var kinds []EventKind
	f.follow.opts.OnEvent = func(event Event) { kinds = append(kinds, event.Kind) }
	result := mustCheck(t, f.follow)
	if !slices.Contains(kinds, EventIndexRepaired) {
		t.Fatalf("events = %v, want a repair", kinds)
	}
	checkSameAsCurrent(t, f.follow, result.Log, result.Verification, e1, keyK2)
	// The repaired version keeps the keys it carries, as a loaded one does.
	if len(f.follow.held.KeySet.FeedKeyHistory) != 1 {
		t.Fatal("the repaired index claims a key statement it does not carry")
	}
	copied, err := f.follow.OneShot(context.Background(), filepath.Join(t.TempDir(), "copy"))
	if err != nil {
		t.Fatal(err)
	}
	checkSameAsCurrent(t, f.follow, copied.Log, copied.Verification, e1, keyK2)
}

func TestCandidateWithoutRotationAnchorIsStillRefused(t *testing.T) {
	ctx := context.Background()
	f, e1, _, keyK2, statementK2 := heldBehindRotation(t)
	other := f.entry(e1.Hash(), 3)
	f.publishIndex(t.TempDir(), []keys.Statement{f.statement, statementK2}, f.log(t, []index.Entry{e1}, []index.Entry{other}), 3, keyK2)
	destination := filepath.Join(t.TempDir(), "copy")
	if _, err := f.follow.OneShot(ctx, destination); !errors.Is(err, ErrCandidateRejected) || !strings.Contains(err.Error(), "anchor is not an entry in this log") {
		t.Fatalf("one-shot error = %v, want a rejected anchor", err)
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("rejected candidate left a destination: %v", err)
	}
	result, err := f.follow.CheckOnce(ctx)
	if result.Adopted || !result.Rejected {
		t.Fatalf("adopted=%v rejected=%v err=%v, want a rejection", result.Adopted, result.Rejected, err)
	}
	checkSameAsCurrent(t, f.follow, result.Log, result.Verification, e1, keyK2)
}

func TestCurrentIndexReportsKeySetWithoutRecheckingEntries(t *testing.T) {
	f := newFixture(t)
	e1 := f.entry(f.root.StatementID(), 1)
	f.publish(t.TempDir(), f.log(t, []index.Entry{e1}), 1)
	if _, err := f.follow.CheckOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A change that moves no feed-key term, such as a fork after the last one.
	f.follow.keySet.Forked = true
	current, ok := f.follow.CurrentIndex()
	if !ok || !current.KeySet.Forked || !current.Keys.Forked {
		t.Fatalf("current index hides the current key set: ok=%v", ok)
	}
	if &current.Log.EntryInfo[0] != &f.follow.held.Log.EntryInfo[0] {
		t.Fatal("entries were checked again although no deciding key changed")
	}
}
