package follow

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// member is one running follower with its own clock, so the test decides whose
// feed check comes next.
type member struct {
	*Follower
	clock  *fakeClock
	client *memberClient
	store  *store.Store
	events func() []EventKind
	done   chan error // what Run returned, then closed
}

// memberClient can lose the DHT and the link to one peer.
type memberClient struct {
	*loopClient
	dhtErr error
	cut    string
	hints  []string
}

func (c *memberClient) change(change func(*memberClient)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

func (c *memberClient) down() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dhtErr
}

func (c *memberClient) GetMutable(ctx context.Context, key [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if err := c.down(); err != nil {
		return nil, 0, [64]byte{}, err
	}
	return c.loopClient.GetMutable(ctx, key, salt)
}

func (c *memberClient) PutMutable(ctx context.Context, key [32]byte, salt []byte, sequence int64, value []byte, signature [64]byte) error {
	if err := c.down(); err != nil {
		return err
	}
	return c.loopClient.PutMutable(ctx, key, salt, sequence, value, signature)
}

func (c *memberClient) SendMessage(infoHash [20]byte, name, peer string, payload []byte) error {
	c.mu.Lock()
	cut := c.cut == peer
	c.mu.Unlock()
	if cut {
		return nil
	}
	return c.loopClient.SendMessage(infoHash, name, peer, payload)
}

func (c *memberClient) HintPeers(_ [20]byte, peers []string) {
	c.change(func(c *memberClient) { c.hints = append(c.hints, peers...) })
}

// startMember runs a follower at ip:43002 and waits for its first check. before
// is called ahead of Run.
func (f *fixture) startMember(t *testing.T, ip string, before ...func(*Follower)) *member {
	t.Helper()
	dataStore, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	fake := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: dataStore.Root(), Port: 43002, IP: ip})
	client := &memberClient{loopClient: &loopClient{FollowerClient: fake, puts: make(map[string]int), fetches: make(map[[20]byte]int)}}
	clock := newFakeClock(f.clock.Now())
	var mu sync.Mutex
	var events []EventKind
	opts := f.opts
	opts.Store, opts.Client, opts.Clock = dataStore, client, clock
	opts.OnEvent = func(event Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event.Kind)
	}
	follower, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range before {
		call(follower)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- follower.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		dataStore.Close()
	})
	clock.waitPending(t, DefaultCheckInterval)
	return &member{Follower: follower, clock: clock, client: client, store: dataStore, done: done, events: func() []EventKind {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}}
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
	}
}

func (m *member) holds(infoHash [20]byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasHeld && m.heldInfoHash == infoHash
}

// versions returns the info hashes of the index versions on disk.
func (m *member) versions(t *testing.T) []string {
	t.Helper()
	versions, err := m.store.IndexVersionHashes(m.StoreAddress())
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

// holding returns the index and the record a member keeps, by path.
func (m *member) holding(t *testing.T) map[string]string {
	t.Helper()
	files := make(map[string]string)
	indexDir, err := m.store.IndexDir(m.StoreAddress())
	if err != nil {
		t.Fatal(err)
	}
	recordPath, err := m.store.DHTRecordPath(m.StoreAddress())
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{indexDir, recordPath} {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			name, _ := filepath.Rel(m.store.Root(), path)
			files[name] = string(data)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// TestRecordReachesAClientWithoutTheDHT is the threat table's "DHT lookups
// blocked for a client". A hears of version 2 from the DHT, B from A, and C,
// which has no DHT and no link to A, from B. C must end up holding what a
// client with a working DHT holds.
func TestRecordReachesAClientWithoutTheDHT(t *testing.T) {
	scenario := func(t *testing.T, blocked bool) map[string]string {
		f := newFixture(t)
		first := f.entry(f.root.StatementID(), 1)
		firstHash := f.publish(f.versionDir(1), f.log(t, []index.Entry{first}), 1)
		a, b, c := f.startMember(t, "10.0.0.1"), f.startMember(t, "10.0.0.2"), f.startMember(t, "10.0.0.3")
		for _, m := range []*member{a, b, c} {
			if !m.holds(firstHash) {
				t.Fatal("version 1 was not adopted")
			}
			m.clock.Advance(2 * RecordMessageInterval)
		}
		a.client.change(func(client *memberClient) { client.cut = "10.0.0.3:43002" })
		outage := errors.New("DHT blocked")
		if blocked {
			c.client.change(func(client *memberClient) { client.dhtErr = outage })
		}

		secondHash := f.publishTwo(t, first)
		if blocked {
			// A check while the DHT is down fails and changes nothing.
			c.clock.Advance(DefaultCheckInterval)
			eventually(t, "C's failed check", func() bool { return slices.Contains(c.events(), EventCheckFailed) })
			if !c.holds(firstHash) {
				t.Fatal("C moved without hearing of a new version")
			}
			a.clock.Advance(DefaultCheckInterval)
			eventually(t, "A adopts from the DHT", func() bool { return a.holds(secondHash) })
			eventually(t, "B adopts from A's message", func() bool { return b.holds(secondHash) })
		} else {
			c.clock.Advance(DefaultCheckInterval)
		}
		eventually(t, "C adopts", func() bool { return c.holds(secondHash) })
		if blocked {
			c.client.change(func(client *memberClient) {
				// Without the DHT the sender is the only known peer.
				if !slices.Equal(client.hints, []string{"10.0.0.2:43002"}) {
					t.Errorf("C was told to download from %v, want B", client.hints)
				}
			})
			// The old version waits for peers that are still on it, then goes.
			if len(c.versions(t)) != 2 {
				t.Fatalf("versions right after the adoption = %v", c.versions(t))
			}
		}
		eventually(t, "C removes version 1", func() bool {
			// Again if the loop set its timer after the clock moved.
			c.clock.Advance(RetireDelay)
			return slices.Equal(c.versions(t), []string{infoHashText(secondHash)})
		})
		if !slices.Contains(c.events(), EventIndexAdopted) {
			t.Fatal("the adoption was not reported")
		}

		// The same record from the DHT afterwards causes no second download.
		// The clock may have moved far enough above to start a check.
		c.clock.waitPending(t, DefaultCheckInterval)
		c.client.change(func(client *memberClient) { client.dhtErr = nil; client.gets = 0 })
		c.clock.Advance(DefaultCheckInterval)
		eventually(t, "C's next check", func() bool {
			c.client.mu.Lock()
			defer c.client.mu.Unlock()
			return c.client.gets >= 12
		})
		if _, held := c.CurrentIndex(); !held {
			t.Fatal("C gave up its index")
		}
		for name, m := range map[string]*member{"A": a, "B": b, "C": c} {
			if n := m.client.fetchCount(secondHash); n > 1 {
				t.Fatalf("%s downloaded version 2 %d times", name, n)
			}
		}
		return c.holding(t)
	}
	var working, blocked map[string]string
	t.Run("DHT working", func(t *testing.T) { working = scenario(t, false) })
	t.Run("DHT blocked", func(t *testing.T) { blocked = scenario(t, true) })
	if len(working) == 0 || !maps.Equal(working, blocked) {
		t.Fatalf("C holds %d files without the DHT and %d with it, or their bytes differ", len(blocked), len(working))
	}
}

// TestPeerRecordIsKeptUntilItsIndexArrives fails the first download. The
// record must survive to the next check although the DHT is still down.
// TestRecordReachesAClientThatCheckedBeforeRun covers `trumpet follow`, which
// opens the index in a single check and calls Run only after the class gate.
func TestRecordReachesAClientThatCheckedBeforeRun(t *testing.T) {
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	f.publish(f.versionDir(1), f.log(t, []index.Entry{first}), 1)
	a := f.startMember(t, "10.0.0.1")
	b := f.startMember(t, "10.0.0.2", func(follower *Follower) {
		follower.PassRecords()
		if _, err := follower.CheckOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	for _, m := range []*member{a, b} {
		m.clock.Advance(2 * RecordMessageInterval)
	}
	b.client.change(func(client *memberClient) { client.dhtErr = errors.New("DHT blocked") })
	secondHash := f.publishTwo(t, first)
	a.clock.Advance(DefaultCheckInterval)
	eventually(t, "B adopts version 2 from A", func() bool { return b.holds(secondHash) })
}

func TestPeerRecordIsKeptUntilItsIndexArrives(t *testing.T) {
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	f.publish(f.versionDir(1), f.log(t, []index.Entry{first}), 1)
	a, c := f.startMember(t, "10.0.0.1"), f.startMember(t, "10.0.0.3")
	c.client.change(func(client *memberClient) {
		client.dhtErr = errors.New("DHT blocked")
		client.metadataErr = errors.New("peer did not answer")
	})
	c.clock.Advance(RecordMessageInterval)
	secondHash := f.publishTwo(t, first)
	a.clock.Advance(DefaultCheckInterval)
	eventually(t, "C's failed download", func() bool { return slices.Contains(c.events(), EventCheckFailed) })
	if c.holds(secondHash) {
		t.Fatal("C adopted an index it could not download")
	}
	c.client.change(func(client *memberClient) { client.metadataErr = nil })
	c.clock.Advance(DefaultCheckInterval)
	eventually(t, "C adopts at the next check", func() bool { return c.holds(secondHash) })
}

// TestPeerRecordStopsRunWhenTheDataDirectoryIsGone removes C's folder between
// checks. The next record must end Run at once and not recreate the folder.
func TestPeerRecordStopsRunWhenTheDataDirectoryIsGone(t *testing.T) {
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	f.publish(f.versionDir(1), f.log(t, []index.Entry{first}), 1)
	a, c := f.startMember(t, "10.0.0.1"), f.startMember(t, "10.0.0.3")
	c.clock.Advance(RecordMessageInterval)
	if err := os.RemoveAll(c.store.Root()); err != nil {
		t.Fatal(err)
	}
	f.publishTwo(t, first)
	a.clock.Advance(DefaultCheckInterval)
	select {
	case err := <-c.done:
		if !errors.Is(err, store.ErrDirectoryGone) {
			t.Fatalf("Run returned %v, want ErrDirectoryGone", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run went on without its data directory")
	}
	if _, err := os.Lstat(c.store.Root()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the data directory was recreated: %v", err)
	}
}

// TestNewPeerReceivesTheCurrentRecord connects a bare client to a follower.
func TestNewPeerReceivesTheCurrentRecord(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstHash := f.publish(f.versionDir(1), f.log(t, []index.Entry{first}), 1)
	a := f.startMember(t, "10.0.0.1")

	dir := t.TempDir()
	peer := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: dir, Port: 43002, IP: "10.0.0.9"})
	received := make(chan int64, 16)
	handler := &swarm.MessageHandler{
		Connected: func(string) {},
		Received: func(_ string, payload []byte) {
			item, err := feed.DecodeRecordMessage(payload)
			if err == nil {
				_, err = feed.AcceptRecord(item, f.address.RootHash, f.feedKey.PublicKey(), nil)
			}
			if err != nil {
				t.Errorf("received a bad message: %v", err)
			}
			received <- item.Sequence
		},
	}
	join := func() {
		t.Helper()
		if err := peer.HandleMessages(firstHash, feed.RecordMessageName, handler); err != nil {
			t.Fatal(err)
		}
		if err := peer.Fetch(ctx, firstHash, filepath.Join(dir, "copy"), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	next := func(want int64) {
		t.Helper()
		select {
		case got := <-received:
			if got != want {
				t.Fatalf("received record %d, want %d", got, want)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("record %d was not sent", want)
		}
	}
	join()
	next(1)

	// Connecting again inside the interval waits for it to end.
	if err := peer.Remove(firstHash); err != nil {
		t.Fatal(err)
	}
	join()
	a.clock.waitPending(t, recordSendInterval)
	if len(received) != 0 {
		t.Fatal("two messages were sent inside the interval")
	}
	a.clock.Advance(recordSendInterval)
	next(1)

	// An unchanged record is not sent at every check, a new one is.
	a.client.set(func(c *loopClient) { c.gets = 0 })
	a.clock.Advance(DefaultCheckInterval)
	eventually(t, "A's check", func() bool {
		a.client.mu.Lock()
		defer a.client.mu.Unlock()
		return a.client.gets == 18
	})
	// Move the clock once, and only between checks. A jump during a check
	// times out its lookups, and one right after the adoption closes version 1
	// before the message is sent on it.
	a.clock.waitPending(t, DefaultCheckInterval)
	f.publishTwo(t, first)
	a.clock.Advance(DefaultCheckInterval)
	next(2)
	if n := a.client.fetchCount(firstHash); n != 1 {
		t.Fatalf("A downloaded version 1 %d times", n)
	}
}

// messageFixture is one recordMessages without a running loop, with record 2
// held.
type messageFixture struct {
	*recordMessages
	f    *fixture
	set  keys.KeySet
	held feed.Record
}

func newMessageFixture(t *testing.T) *messageFixture {
	t.Helper()
	f := newFixture(t)
	m := &messageFixture{f: f, recordMessages: newRecordMessages(f.client, f.clock, f.address.RootHash)}
	m.set = keys.KeySet{
		FeedKey: f.feedKey.PublicKey(),
		FeedKeyHistory: []keys.FeedKeyTerm{
			{FeedKey: f.trustees[0].PublicKey()}, // stands in for an earlier feed key
			{FeedKey: f.feedKey.PublicKey()},
		},
	}
	m.held = m.record(t, 2, 2, f.feedKey)
	m.update(m.set, &m.held, &m.held, nil)
	return m
}

func (m *messageFixture) record(t *testing.T, sequence int64, infoHash byte, key keys.Key) feed.Record {
	t.Helper()
	record, err := feed.SignRecord(m.f.address.RootHash, [20]byte{infoHash}, sequence, key)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func encodeRecord(t *testing.T, record feed.Record) []byte {
	t.Helper()
	payload, err := feed.EncodeRecordMessage(record.Item)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

// deliver passes one payload through the limits and, if it was queued, through
// the check. It reports whether it was queued.
func (m *messageFixture) deliver(peer string, payload []byte) bool {
	m.received(peer, payload)
	select {
	case message := <-m.queue:
		m.check(message)
		return true
	default:
		return false
	}
}

func (m *messageFixture) invalidCount(peer string) int { return len(m.peers[peer].invalid) }

func TestOnlyANewerAcceptedRecordBecomesTheCandidate(t *testing.T) {
	m := newMessageFixture(t)
	badSignature := m.record(t, 3, 3, m.f.feedKey)
	badSignature.Item.Signature[0] ^= 1
	otherFeed, err := feed.SignRecord([32]byte{1}, [20]byte{3}, 3, m.f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	forgedOldKey := m.record(t, 3, 3, m.f.trustees[0])
	forgedOldKey.Item.Signature[0] ^= 1
	for _, test := range []struct {
		name    string
		payload []byte
		invalid int
	}{
		{"forged with another key", encodeRecord(t, m.record(t, 3, 3, m.f.trustees[1])), 1},
		{"bad signature", encodeRecord(t, badSignature), 1},
		{"another feed", encodeRecord(t, otherFeed), 1},
		{"forged under an earlier feed key", encodeRecord(t, forgedOldKey), 1},
		{"not bencode", []byte("hello"), 1},
		{"replayed older record", encodeRecord(t, m.record(t, 1, 1, m.f.feedKey)), 0},
		{"the held record", encodeRecord(t, m.held), 0},
		{"held sequence, other index", encodeRecord(t, m.record(t, 2, 9, m.f.feedKey)), 0},
		{"earlier feed key", encodeRecord(t, m.record(t, 9, 9, m.f.trustees[0])), 0},
	} {
		if !m.deliver(test.name, test.payload) {
			t.Fatalf("%s: not checked", test.name)
		}
		if got := m.invalidCount(test.name); got != test.invalid {
			t.Errorf("%s: counted %d invalid, want %d", test.name, got, test.invalid)
		}
		if m.candidate != nil {
			t.Fatalf("%s: became the candidate", test.name)
		}
	}

	three := encodeRecord(t, m.record(t, 3, 3, m.f.feedKey))
	m.deliver("p1", three)
	m.deliver("p2", three)
	record, sources := m.newest()
	if record == nil || record.Sequence() != 3 || !slices.Equal(sources, []string{"p1", "p2"}) {
		t.Fatalf("candidate = %v from %v", record, sources)
	}
	m.deliver("p3", encodeRecord(t, m.record(t, 4, 4, m.f.feedKey)))
	m.settle(record) // a slower check must not forget the newer one
	record, sources = m.newest()
	if record == nil || record.Sequence() != 4 || !slices.Equal(sources, []string{"p3"}) {
		t.Fatalf("newer candidate = %v from %v", record, sources)
	}
}

func TestInvalidMessagesGetAPeerIgnoredForAnHour(t *testing.T) {
	m := newMessageFixture(t)
	oversize := append(encodeRecord(t, m.record(t, 3, 3, m.f.feedKey)), make([]byte, feed.MaxRecordMessageSize)...)
	forged := encodeRecord(t, m.record(t, 3, 3, m.f.trustees[1]))
	valid := encodeRecord(t, m.record(t, 3, 3, m.f.feedKey))

	if m.deliver("p", oversize) {
		t.Fatal("an oversize payload was parsed")
	}
	if m.invalidCount("p") != 1 {
		t.Fatal("an oversize payload was not counted")
	}
	for range 2 {
		m.f.clock.Advance(RecordMessageInterval)
		if !m.deliver("p", forged) {
			t.Fatal("a message inside the limits was dropped")
		}
	}
	m.f.clock.Advance(InvalidIgnore - time.Second)
	if m.deliver("p", valid) {
		t.Fatal("the peer was not ignored for an hour")
	}
	if !m.deliver("other", valid) {
		t.Fatal("another peer was ignored too")
	}
	m.f.clock.Advance(time.Second)
	if !m.deliver("p", valid) || m.candidate == nil {
		t.Fatal("the peer is still ignored after an hour")
	}

	// Two in the window and one long after are not three.
	for _, wait := range []time.Duration{0, RecordMessageInterval, MessageStrikeWindow} {
		m.f.clock.Advance(wait)
		m.deliver("slow", forged)
	}
	m.f.clock.Advance(RecordMessageInterval)
	if !m.deliver("slow", valid) {
		t.Fatal("old invalid messages still count")
	}
}

func TestAFloodingPeerIsRateLimited(t *testing.T) {
	m := newMessageFixture(t)
	forged := encodeRecord(t, m.record(t, 3, 3, m.f.trustees[1]))
	valid := encodeRecord(t, m.record(t, 3, 3, m.f.feedKey))
	checked := 0
	for range 1000 {
		if m.deliver("p", forged) {
			checked++
		}
	}
	if checked != 1 {
		t.Fatalf("%d of 1000 messages were checked, want 1", checked)
	}
	m.f.clock.Advance(RateIgnore - time.Second)
	if m.deliver("p", valid) {
		t.Fatal("the peer was not ignored for ten minutes")
	}
	m.f.clock.Advance(time.Second)
	if !m.deliver("p", valid) || m.candidate == nil {
		t.Fatal("the peer is still ignored after ten minutes")
	}

	// Peers not heard from for longer than any limit are forgotten.
	m.f.clock.Advance(InvalidIgnore + time.Second)
	m.deliver("new", valid)
	if len(m.peers) != 1 {
		t.Fatalf("%d peers remembered, want 1", len(m.peers))
	}
}

func TestSendsAreSpacedAndCarryTheNewestRecord(t *testing.T) {
	m := newMessageFixture(t)
	var infoHash [20]byte
	copy(infoHash[:], bytes.Repeat([]byte{7}, 20))
	m.swarms[infoHash] = true
	m.connected([20]byte{8}, "stranger")
	if len(m.peers) != 0 {
		t.Fatal("a peer of a torrent that was not adopted was made due")
	}
	m.connected(infoHash, "p")
	if _, waiting := m.sendDue(); waiting || m.peers["p"].sent != m.clock.Now() {
		t.Fatal("the first message was not sent at once")
	}
	m.f.clock.Advance(10 * time.Second)
	m.connected(infoHash, "p")
	m.connected(infoHash, "p")
	if wait, waiting := m.sendDue(); !waiting || wait != recordSendInterval-10*time.Second {
		t.Fatalf("wait = %v, %v", wait, waiting)
	}
	m.f.clock.Advance(recordSendInterval - 10*time.Second)
	if _, waiting := m.sendDue(); waiting || m.peers["p"].due {
		t.Fatal("the coalesced message was not sent when the interval ended")
	}
}
