package follow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeClockTimer
}

type fakeClockTimer struct {
	at    time.Time
	ch    chan time.Time
	fired bool
	after time.Duration
}

func newFakeClock(now time.Time) *fakeClock { return &fakeClock{now: now} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, &fakeClockTimer{at: c.now.Add(d), ch: ch, after: d})
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var due []chan time.Time
	for _, timer := range c.timers {
		if !timer.fired && !timer.at.After(now) {
			timer.fired = true
			due = append(due, timer.ch)
		}
	}
	c.mu.Unlock()
	for _, ch := range due {
		ch <- now
	}
}

type fixture struct {
	t            *testing.T
	clock        *fakeClock
	swarm        *swarm.FakeSwarm
	dht          *swarm.Fake
	source       *swarm.FakeClient
	sourceRoot   string
	publishCount int
	client       *swarm.FakeClient
	store        *store.Store
	opts         Options
	follow       *Follower
	root         keys.RootStatement
	address      keys.FeedAddress
	feedKey      keys.Key
	hint         keys.Key
	operator     keys.Key
	trustees     []keys.Key
	statement    keys.Statement
	policy       []byte
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	seedKey := func(fill byte) keys.Key {
		key, err := keys.NewFromSeed(bytes.Repeat([]byte{fill}, 32))
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	operator := seedKey(1)
	feedKey := seedKey(2)
	trustees := make([]keys.Key, 5)
	trusteePublic := make([]ed25519.PublicKey, 5)
	for i := range trustees {
		trustees[i] = seedKey(byte(0x10 + i))
		trusteePublic[i] = trustees[i].PublicKey()
	}
	policy := []byte("Carry public-domain and openly licensed works only.\n")
	policyHash := sha256.Sum256(policy)
	root, err := keys.NewRootStatement(trusteePublic, operator.PublicKey(), "open", policyHash[:])
	if err != nil {
		t.Fatal(err)
	}
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), feedKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statement = statement.AddSignature(operator)

	fakeSwarm := swarm.NewFakeSwarm()
	sourceRoot := t.TempDir()
	source := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: sourceRoot, Port: 43001, IP: "127.0.0.1"})
	dataStore, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dataStore.Close() })
	client := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: dataStore.Root(), Port: 43002, IP: "127.0.0.2"})
	clock := newFakeClock(time.Unix(1700000000, 0).UTC())
	opts := Options{
		Address:       address.String(),
		Client:        client,
		Store:         dataStore,
		Clock:         clock,
		IndexTimeout:  DefaultIndexTimeout,
		MaxIndexBytes: DefaultMaxIndexBytes,
	}
	follower, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		t:          t,
		clock:      clock,
		swarm:      fakeSwarm,
		dht:        fakeSwarm.DHT,
		source:     source,
		sourceRoot: sourceRoot,
		client:     client,
		store:      dataStore,
		opts:       opts,
		follow:     follower,
		root:       root,
		address:    address,
		feedKey:    feedKey,
		hint:       feedKey,
		operator:   operator,
		trustees:   trustees,
		statement:  statement,
		policy:     policy,
	}
	f.putBootstrap(context.Background())
	return f
}

func (f *fixture) putBootstrap(ctx context.Context) {
	f.t.Helper()
	rootItem, err := feed.SignRootItem(f.address, f.root, f.hint)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := feed.PutRootItem(ctx, f.dht, rootItem); err != nil {
		f.t.Fatal(err)
	}
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	if err != nil {
		f.t.Fatal(err)
	}
	value := feed.EncodeStatementValue(f.statement.Encode())
	signature := f.operator.Sign(swarm.SigningBytes(salt, 1, value))
	var sig [keys.SignatureSize]byte
	copy(sig[:], signature)
	item := feed.Item{Salt: salt, Sequence: 1, Value: value, Signature: sig}
	copy(item.Key[:], f.operator.PublicKey())
	if err := feed.PutStatementItem(ctx, f.dht, item); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) log(t *testing.T, segments ...[]index.Entry) index.Log {
	t.Helper()
	rootID := f.root.StatementID()
	log := index.Log{RootID: rootID, StartingHash: rootID, Head: rootID, Valid: true}
	for i, entries := range segments {
		segment := index.LogSegment{
			Number:        i + 1,
			FirstPosition: len(log.Entries) + 1,
			Entries:       append([]index.Entry(nil), entries...),
		}
		log.Segments = append(log.Segments, segment)
		log.Entries = append(log.Entries, entries...)
	}
	if len(log.Entries) > 0 {
		log.Head = log.Entries[len(log.Entries)-1].Hash()
	}
	return log
}

func (f *fixture) writeIndex(dir string, log index.Log) index.DirectoryVerification {
	f.t.Helper()
	written, err := index.WriteDirectoryResult(dir, f.root, []keys.Statement{f.statement}, f.policy, log)
	if err != nil {
		f.t.Fatalf("WriteDirectory: %v", err)
	}
	return written
}

func (f *fixture) entry(previous string, n int) index.Entry {
	f.t.Helper()
	entry, err := index.NewAdd(
		previous,
		fmt.Sprintf("%040x", n),
		fmt.Sprintf("data-%06d", n),
		int64(1000+n),
		"data",
		1,
		f.feedKey,
	)
	if err != nil {
		f.t.Fatal(err)
	}
	return entry
}

func (f *fixture) stageSource(dir string) string {
	f.t.Helper()
	f.publishCount++
	target := filepath.Join(f.sourceRoot, fmt.Sprintf("index-%d", f.publishCount))
	copyTree(f.t, dir, target)
	return target
}

func (f *fixture) publish(dir string, log index.Log, sequence int64) [20]byte {
	f.t.Helper()
	return f.publishWritten(dir, f.writeIndex(dir, log), sequence)
}

// publishWritten serves an index already in dir and puts its record.
func (f *fixture) publishWritten(dir string, written index.DirectoryVerification, sequence int64) [20]byte {
	f.t.Helper()
	ctx := context.Background()
	staged := f.stageSource(dir)
	metadata, err := swarm.BuildOrderedTorrent(ctx, staged, "trumpet-index-"+f.root.StatementID(), index.IndexPieceSize, written.Files)
	if err != nil {
		f.t.Fatalf("BuildOrderedTorrent: %v", err)
	}
	torrent, err := f.source.SeedTorrent(ctx, metadata.Metadata, staged)
	if err != nil {
		f.t.Fatalf("SeedTorrent: %v", err)
	}
	record, err := feed.SignRecord(f.address.RootHash, torrent.InfoHash, sequence, f.feedKey)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, record.Item); err != nil {
		f.t.Fatal(err)
	}
	return torrent.InfoHash
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(to, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		source := filepath.Join(from, entry.Name())
		destination := filepath.Join(to, entry.Name())
		if entry.IsDir() {
			copyTree(t, source, destination)
			continue
		}
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) currentDir(t *testing.T) string {
	t.Helper()
	infoHash, found, err := f.store.ReadCurrentIndex(f.address.String())
	if err != nil || !found {
		t.Fatalf("ReadCurrentIndex: found=%v err=%v", found, err)
	}
	dir, err := f.store.IndexVersionDir(f.address.String(), infoHash)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func (f *fixture) verifyCurrent(t *testing.T) index.DirectoryVerification {
	t.Helper()
	verified, err := index.VerifyDirectory(f.address, f.currentDir(t), index.VerifyDirectoryOptions{Now: f.clock.Now()})
	if err != nil {
		t.Fatalf("held index does not verify: %v", err)
	}
	return verified
}

func (f *fixture) newPeer(t *testing.T, port int) (*Follower, *swarm.FakeClient, *store.Store) {
	t.Helper()
	dataStore, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dataStore.Close() })
	client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: dataStore.Root(), Port: port, IP: "127.0.0.3"})
	opts := f.opts
	opts.Store = dataStore
	opts.Client = client
	follower, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return follower, client, dataStore
}

func (f *fixture) writeIndexVersion(dir string, statements []keys.Statement, log index.Log) index.DirectoryVerification {
	f.t.Helper()
	written, err := index.WriteDirectoryResult(dir, f.root, statements, f.policy, log)
	if err != nil {
		f.t.Fatalf("WriteDirectory: %v", err)
	}
	return written
}

func (f *fixture) seedIndex(dir string, sequence int64, signer keys.Key) [20]byte {
	f.t.Helper()
	ctx := context.Background()
	files, err := index.DirectoryFileOrder(dir)
	if err != nil {
		f.t.Fatalf("DirectoryFileOrder: %v", err)
	}
	staged := f.stageSource(dir)
	metadata, err := swarm.BuildOrderedTorrent(ctx, staged, "trumpet-index-"+f.root.StatementID(), index.IndexPieceSize, files)
	if err != nil {
		f.t.Fatalf("BuildOrderedTorrent: %v", err)
	}
	torrent, err := f.source.SeedTorrent(ctx, metadata.Metadata, staged)
	if err != nil {
		f.t.Fatalf("SeedTorrent: %v", err)
	}
	record, err := feed.SignRecord(f.address.RootHash, torrent.InfoHash, sequence, signer)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := feed.PutRecord(ctx, f.dht, record.Item); err != nil {
		f.t.Fatal(err)
	}
	return torrent.InfoHash
}

func (f *fixture) publishIndex(dir string, statements []keys.Statement, log index.Log, sequence int64, signer keys.Key) [20]byte {
	f.t.Helper()
	f.writeIndexVersion(dir, statements, log)
	return f.seedIndex(dir, sequence, signer)
}
