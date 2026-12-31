package follow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// freeze is a freeze of the operator key that three trustees signed. It changes
// neither the keys in force nor an add.
func (f *fixture) freeze(t *testing.T) keys.Statement {
	t.Helper()
	statement, err := keys.NewFreezeStatement(f.root.StatementID(), 2, f.statement.StatementID(), nil, "", f.operator.PublicKey(), f.root.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	for _, trustee := range f.trustees[:3] {
		statement = statement.AddSignature(trustee)
	}
	return statement
}

// unknownKind is a statement of a kind this version does not know.
func (f *fixture) unknownKind(t *testing.T, signer keys.Key) keys.Statement {
	t.Helper()
	statement, err := keys.NewStatement("future-kind", f.root.StatementID(), 2, f.statement.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	return statement.AddSignature(signer)
}

func signedItem(t *testing.T, statement keys.Statement, signer keys.Key, sequence int64) feed.Item {
	t.Helper()
	item, err := feed.SignStatementItem(statement, signer, sequence)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

// rawItem is an item with any kind code, for a statement of an unknown kind or
// one that its signer did not sign.
func (f *fixture) rawItem(statement keys.Statement, code byte, signer keys.Key, sequence int64) feed.Item {
	salt := append([]byte(feed.StatementSaltPrefix), f.address.RootHash[:]...)
	item := feed.Item{Salt: append(salt, code), Sequence: sequence, Value: feed.EncodeStatementValue(statement.Encode())}
	copy(item.Key[:], signer.PublicKey())
	copy(item.Signature[:], signer.Sign(swarm.SigningBytes(item.Salt, sequence, item.Value)))
	return item
}

func statementPayload(t *testing.T, item feed.Item) []byte {
	t.Helper()
	payload, err := feed.EncodeRecordMessage(item)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func (f *fixture) putStatement(t *testing.T, item feed.Item) {
	t.Helper()
	if err := feed.PutStatementItem(context.Background(), f.dht, item); err != nil {
		t.Fatal(err)
	}
}

// recordedTimes returns the times that the first-seen file has for a statement,
// one for each line.
func recordedTimes(t *testing.T, follower *Follower, id string) (times []string) {
	t.Helper()
	path, err := follower.opts.Store.FirstSeenPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		if strings.Contains(line, id) {
			times = append(times, line)
		}
	}
	return times
}

// requireStored checks that a statement is on disk, was first seen once, at the
// time given, and changed nothing in the key set but the reasons.
func (f *fixture) requireStored(t *testing.T, follower *Follower, statement keys.Statement, at time.Time) {
	t.Helper()
	follower.mu.Lock()
	defer follower.mu.Unlock()
	id := statement.StatementID()
	if held, ok := follower.statements[id]; !ok || len(held.Signatures) != len(statement.Signatures) {
		t.Fatalf("%s is held = %v with %d signatures, want %d", statement.Kind, ok, len(held.Signatures), len(statement.Signatures))
	}
	if lines := recordedTimes(t, follower, id); len(lines) != 1 {
		t.Fatalf("first-seen has %d lines for the %s, want 1: %q", len(lines), statement.Kind, lines)
	}
	if seen := follower.firstSeen[statementFirstSeenKey(id)]; !seen.Equal(at) {
		t.Fatalf("%s first seen at %v, want %v", statement.Kind, seen, at)
	}
	data, err := os.ReadFile(filepath.Join(follower.opts.Store.Root(), "feeds", follower.storeAddress, "key-statements", id))
	if err != nil || string(data) != string(follower.statements[id].Encode()) {
		t.Fatalf("stored %s = %q, %v", statement.Kind, data, err)
	}

	want := keys.ResolveKeySet(f.root, []keys.ObservedStatement{{Statement: f.statement, FirstSeen: at}}, at)
	got := follower.keySet
	if got.Err != nil || !slices.Equal(got.FeedKey, want.FeedKey) || !slices.Equal(got.OperatorKey, want.OperatorKey) ||
		len(got.TrusteeKeys) != len(want.TrusteeKeys) || len(got.KeyHistoryStatements) != 1 || got.Forked {
		t.Fatalf("the %s changed the key set: %+v", statement.Kind, got)
	}
}

// Three trustees put one freeze under their own keys. A finds it in the DHT, B,
// whose DHT is blocked, gets it from A, and neither sees it as new again.
func TestFreezeReachesFollowersByDHTAndByPeer(t *testing.T) {
	f := newFixture(t)
	infoHash := f.publish(f.versionDir(1), f.log(t, []index.Entry{f.entry(f.root.StatementID(), 1)}), 1)
	a, b := f.startMember(t, "10.0.0.1"), f.startMember(t, "10.0.0.2")
	b.client.change(func(client *memberClient) { client.dhtErr = errors.New("DHT blocked") })
	b.clock.Advance(time.Minute)
	seenByB := b.clock.Now()

	freeze := f.freeze(t)
	for i, trustee := range f.trustees[:3] {
		f.putStatement(t, signedItem(t, freeze, trustee, int64(i+1)))
	}
	a.clock.Advance(DefaultCheckInterval)
	seenByA := a.clock.Now()
	holds := func(m *member) func() bool {
		return func() bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			_, held := m.statements[freeze.StatementID()]
			_, seen := m.firstSeen[statementFirstSeenKey(freeze.StatementID())]
			return held && seen && len(m.statementItems) == 4
		}
	}
	eventually(t, "A finds the freeze in the DHT", holds(a))
	f.requireStored(t, a.Follower, freeze, seenByA)
	eventually(t, "B hears of the freeze from A", holds(b))
	f.requireStored(t, b.Follower, freeze, seenByB)

	// The DHT returns the same items later.
	b.client.change(func(client *memberClient) { client.dhtErr = nil; client.gets = 0 })
	b.clock.waitPending(t, DefaultCheckInterval)
	b.clock.Advance(DefaultCheckInterval)
	eventually(t, "B's next check", func() bool {
		b.client.mu.Lock()
		defer b.client.mu.Unlock()
		return b.client.gets >= 18
	})
	b.clock.waitPending(t, DefaultCheckInterval)
	f.requireStored(t, b.Follower, freeze, seenByB)
	for _, m := range []*member{a, b} {
		if n := m.client.fetchCount(infoHash); n != 1 || !m.holds(infoHash) {
			t.Fatalf("the index was downloaded %d times", n)
		}
	}
}

// The items lapse from the DHT, and one follower brings them back.
func TestHeldItemsArePutAgain(t *testing.T) {
	for _, kind := range []keys.StatementKind{keys.KindFreeze, keys.KindVeto, "future-kind"} {
		t.Run(string(kind), func(t *testing.T) { testHeldItemIsPutAgain(t, kind) })
	}
}

func testHeldItemIsPutAgain(t *testing.T, kind keys.StatementKind) {
	f := newFixture(t)
	f.adoptOne(t)
	freeze := f.freeze(t)
	item := signedItem(t, freeze, f.trustees[0], 5)
	switch kind {
	case keys.KindVeto:
		veto, err := keys.NewVetoStatement(f.statement)
		if err != nil {
			t.Fatal(err)
		}
		freeze = veto.AddSignature(f.operator)
		item = signedItem(t, freeze, f.operator, 5)
	case "future-kind":
		// No lookup asks for a kind it does not know, so a peer brings it.
		freeze = f.unknownKind(t, f.trustees[1])
		item = f.rawItem(freeze, 9, f.trustees[1], 5)
		if err := f.follow.acceptStatements([]feed.StatementItem{{Item: item}}, nil, f.clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	f.putStatement(t, item)
	mustCheck(t, f.follow)
	seen := f.clock.Now()
	f.requireStored(t, f.follow, freeze, seen)

	f.dht.LoseAll()
	f.clock.Advance(RepublishInterval)
	// A restart loads the freeze and its item from disk.
	follower, _ := f.restart(t)
	_, _ = follower.CheckOnce(context.Background())
	value, sequence, _, err := f.dht.GetMutable(context.Background(), item.Key, item.Salt)
	if err != nil || sequence != item.Sequence || string(value) != string(item.Value) {
		t.Fatalf("after the lapse the DHT has sequence %d, %v; want the freeze again", sequence, err)
	}
	f.requireStored(t, follower, freeze, seen)
}

// A client that arrives when no item is left finds the statements in the index.
// One that already had the freeze keeps its own time.
func TestStatementsInTheIndexAreStored(t *testing.T) {
	f := newFixture(t)
	first, _, _ := f.adoptOne(t)
	freeze, unknown := f.freeze(t), f.unknownKind(t, f.trustees[4])
	f.putStatement(t, signedItem(t, freeze, f.trustees[1], 1))
	mustCheck(t, f.follow)
	early := f.clock.Now()

	f.clock.Advance(DefaultCheckInterval)
	copyTree(t, f.versionDir(1), f.versionDir(2))
	infoHash := f.publishIndex(f.versionDir(2), []keys.Statement{f.statement, freeze, unknown}, f.log(t, []index.Entry{first}), 2, f.feedKey)
	f.dht.LoseAll()
	f.putBootstrap(context.Background())
	record, err := feed.SignRecord(f.address.RootHash, infoHash, 2, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutRecord(context.Background(), f.dht, record.Item); err != nil {
		t.Fatal(err)
	}
	mustCheck(t, f.follow)
	requireHeld(t, f.follow, infoHash)
	f.requireStored(t, f.follow, freeze, early)
	f.requireStored(t, f.follow, unknown, f.clock.Now())

	late, _, _ := f.newPeer(t, 43003)
	mustCheck(t, late)
	requireHeld(t, late, infoHash)
	f.requireStored(t, late, freeze, f.clock.Now())
	f.requireStored(t, late, unknown, f.clock.Now())
}

// A statement whose file could not be written is written at the next check,
// with one first-seen time.
func TestFailedStatementWriteIsRetried(t *testing.T) {
	f := newFixture(t)
	first, _, _ := f.adoptOne(t)
	freeze := f.freeze(t)
	path := filepath.Join(f.store.Root(), "feeds", f.follow.storeAddress, "key-statements", freeze.StatementID())
	// A folder in the file's place makes the write fail, whoever runs the test.
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.putStatement(t, signedItem(t, freeze, f.trustees[0], 1))
	// The index is adopted all the same.
	infoHash := f.publishTwo(t, first)
	mustCheck(t, f.follow)
	requireHeld(t, f.follow, infoHash)
	seen := f.clock.Now()
	if !f.follow.unsavedStatements[freeze.StatementID()] {
		t.Fatal("the failed write is not remembered")
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(DefaultCheckInterval)
	mustCheck(t, f.follow)
	f.requireStored(t, f.follow, freeze, seen)

	// A file that is missing at a start is written again, from the item.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.dht.LoseAll()
	follower, _ := f.restart(t)
	_, _ = follower.CheckOnce(context.Background())
	f.requireStored(t, follower, freeze, seen)
}

// An operator item that does not fit the key history, with a later transport
// sequence, does not stop the one that does from being kept and put.
func TestItemOutsideHistoryDoesNotTakeTheSlot(t *testing.T) {
	f := newFixture(t)
	f.adoptOne(t)
	stray, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.root.StatementID(), f.trustees[0].PublicKey(), f.root.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	stray = stray.AddSignature(f.operator)
	item := signedItem(t, stray, f.operator, 50)
	target := statementItemKey(item)
	path, err := f.store.KeyStatementItemPath(f.follow.storeAddress, target)
	if err != nil {
		t.Fatal(err)
	}
	// The stray item is there first, and its file is in the slot's place.
	right := f.follow.statementItems[target]
	f.follow.statementItems[target] = feed.StatementItem{Item: item, Statement: stray, Signer: item.Key[:], Kind: stray.Kind}
	f.follow.rememberStatement(stray)
	if err := feed.SaveItem(path, item); err != nil {
		t.Fatal(err)
	}
	mustCheck(t, f.follow)
	if !sameItem(f.follow.statementItems[target].Item, right.Item) {
		t.Fatal("the item of the key history did not take its slot back")
	}
	f.putStatement(t, item)
	mustCheck(t, f.follow)
	if _, held := f.follow.statements[stray.StatementID()]; !held {
		t.Fatal("the stray statement was not stored")
	}
	saved, err := feed.LoadItem(path)
	if err != nil || !sameItem(saved, f.follow.statementItems[target].Item) || f.follow.statementItems[target].Statement.StatementID() != f.statement.StatementID() {
		t.Fatalf("the slot has transport sequence %d, %v; want the item of the key history", saved.Sequence, err)
	}
}

// A freeze by a trustee this client has not heard of is checked again once the
// trustee is named. The same waiting item is queued once.
func TestStatementByANewSignerIsCheckedAgain(t *testing.T) {
	m := newStatementFixture(t)
	f := m.f
	trustee, err := keys.NewFromSeed(bytes.Repeat([]byte{0x92}, 32))
	if err != nil {
		t.Fatal(err)
	}
	item := signedItem(t, f.freeze(t).AddSignature(trustee), trustee, 1)
	m.deliverStatement("p", statementPayload(t, item))
	// Another peer cannot push it out.
	for i := range int64(2 * maxUnknownStatements) {
		m.deliverStatement("flood", statementPayload(t, signedItem(t, f.freeze(t).AddSignature(f.feedKey), f.feedKey, i+1)))
	}
	if len(m.takeStatements()) != 0 || m.invalidCount("p") != 0 {
		t.Fatal("a freeze by an unknown signer was stored, or is a strike")
	}
	m.updateStatements(nil, feed.SignersOf(f.root, keys.KeySet{
		OperatorKey: f.root.OperatorKey, TrusteeKeys: f.root.TrusteeKeys,
		KeyHistoryStatements: []keys.Statement{{Kind: keys.KindNewTrustee, Trustee: trustee.PublicKey()}},
	}))
	for len(m.statementQueue) > 0 {
		m.checkStatement(<-m.statementQueue)
	}
	if _, held := m.items[statementItemKey(item)]; !held {
		t.Fatal("the freeze was not checked again")
	}
	older := signedItem(t, f.freeze(t), f.trustees[0], 1)
	for _, next := range []feed.Item{signedItem(t, f.freeze(t), f.trustees[0], 2), older, older} {
		m.deliverStatement("p", statementPayload(t, next))
	}
	if stored := m.takeStatements(); len(stored) != 3 {
		t.Fatalf("%d statements wait to be stored, want 3", len(stored))
	}
}

// A record by the new feed key that comes right behind the statement that names
// it waits for that statement, and is not a strike.
func TestRecordByANewKeyFromAPeerWaitsForItsStatement(t *testing.T) {
	f := newFixture(t)
	first, _, _ := f.adoptOne(t)
	m := &messageFixture{f: f, recordMessages: newRecordMessages(f.client, f.clock, f.address.RootHash)}
	f.follow.messages = m.recordMessages
	f.follow.syncMessages()
	newKey, rotation := f.putRotation(first.Hash())
	// A record by the old key, with a higher sequence, came before both.
	m.deliver("old", encodeRecord(t, m.record(t, 50, 8, f.feedKey)))
	if !m.deliverStatement("p", statementPayload(t, signedItem(t, rotation, f.operator, 2))) ||
		!m.deliver("p", encodeRecord(t, m.record(t, 2, 9, newKey))) {
		t.Fatal("a message was not checked")
	}
	if candidate, _ := m.newest(); candidate == nil || candidate.IndexInfoHash != [20]byte{8} || m.invalidCount("p") != 0 {
		t.Fatalf("candidate %v and %d strikes before the statement is applied", candidate, m.invalidCount("p"))
	}
	f.follow.checkPeerRecord(context.Background(), m.recordMessages)
	m.check(<-m.queue)
	if candidate, _ := m.newest(); candidate == nil || candidate.IndexInfoHash != [20]byte{9} || m.invalidCount("p") != 0 {
		t.Fatalf("candidate %v and %d strikes, want the record", candidate, m.invalidCount("p"))
	}
	// Later, a record by an unknown key is a strike again.
	f.clock.Advance(2 * RecordMessageInterval)
	m.deliver("p", encodeRecord(t, m.record(t, 3, 9, f.trustees[0])))
	if m.invalidCount("p") != 1 {
		t.Fatalf("%d strikes, want 1", m.invalidCount("p"))
	}
	// But not while a feed check can still find that key.
	m.expectKeys()
	f.clock.Advance(2 * RecordMessageInterval)
	m.deliver("p", encodeRecord(t, m.record(t, 3, 9, f.trustees[0])))
	if m.invalidCount("p") != 1 || len(m.early) != 1 {
		t.Fatalf("%d strikes and %d records wait, want 1 and 1", m.invalidCount("p"), len(m.early))
	}
	f.follow.syncMessages()
	if m.check(<-m.queue); m.invalidCount("p") != 2 {
		t.Fatalf("%d strikes after the check, want 2", m.invalidCount("p"))
	}
}

// Two linked statements in one slot arrive from a peer in the wrong order. The
// item of the later one is kept.
func TestLinkedStatementsFromAPeerInAnyOrder(t *testing.T) {
	// The signer can have numbered the later statement's item too low.
	for _, transport := range []int64{3, 1} {
		for _, lastFirst := range []bool{true, false} {
			testLinkedStatementsFromAPeer(t, transport, lastFirst)
		}
	}
}

func testLinkedStatementsFromAPeer(t *testing.T, transport int64, lastFirst bool) {
	f := newFixture(t)
	first, _, _ := f.adoptOne(t)
	m := &messageFixture{f: f, recordMessages: newRecordMessages(f.client, f.clock, f.address.RootHash)}
	f.follow.messages = m.recordMessages
	f.follow.syncMessages()
	_, second := f.putRotation(first.Hash())
	third, err := keys.NewFeedKeyStatement(f.root.StatementID(), 3, second.StatementID(), f.trustees[0].PublicKey(), first.Hash())
	if err != nil {
		t.Fatal(err)
	}
	last := signedItem(t, third.AddSignature(f.operator), f.operator, transport)
	arriving := []feed.Item{last, signedItem(t, second, f.operator, 2)}
	if !lastFirst {
		slices.Reverse(arriving)
	}
	for _, item := range arriving {
		m.deliverStatement("p", statementPayload(t, item))
		if !lastFirst {
			// Each in its own batch.
			f.follow.checkPeerRecord(context.Background(), m.recordMessages)
		}
	}
	f.follow.checkPeerRecord(context.Background(), m.recordMessages)
	if held := f.follow.statementItems[statementItemKey(last)]; !sameItem(held.Item, last) {
		t.Fatalf("the slot has transport sequence %d, want %d", held.Item.Sequence, transport)
	}
}

// An item outside the key history, with a later transport sequence, is passed on
// but does not stop the valid one of its slot from being passed on too.
func TestStrayItemFromAPeerDoesNotHideTheValidOne(t *testing.T) {
	f := newFixture(t)
	_, infoHash, _ := f.adoptOne(t)
	m := &messageFixture{f: f, recordMessages: newRecordMessages(f.client, f.clock, f.address.RootHash)}
	f.follow.messages = m.recordMessages
	f.follow.syncMessages()
	m.client = connectedClient{m.client}
	m.swarms[infoHash] = true
	stray, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.root.StatementID(), f.trustees[0].PublicKey(), f.root.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	item := signedItem(t, stray.AddSignature(f.operator), f.operator, 50)
	target := statementItemKey(item)
	valid := f.follow.statementItems[target].Item
	for _, stored := range []bool{false, true} {
		if stored {
			f.follow.checkPeerRecord(context.Background(), m.recordMessages)
		} else {
			m.deliverStatement("p", statementPayload(t, item))
		}
		name := fmt.Sprint("new peer, stored = ", stored)
		m.takesStatements(infoHash, name, true)
		m.sendStatements()
		if passed := m.peers[name].passed; !passed[valid.Signature] || !passed[item.Signature] {
			t.Fatalf("%s: got the valid item = %v, the stray = %v; want both", name, passed[valid.Signature], passed[item.Signature])
		}
		if !sameItem(m.items[target].Item, valid) {
			t.Fatalf("%s: the stray item took the slot", name)
		}
	}
}

// deafClient has no answer for one key.
type deafClient struct {
	swarm.FollowerClient
	key [32]byte
}

func (c deafClient) GetMutable(ctx context.Context, key [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if key == c.key {
		return nil, 0, [64]byte{}, errors.New("no answer")
	}
	return c.FollowerClient.GetMutable(ctx, key, salt)
}

// What a refresh found before a lookup failed is stored and applied.
func TestStatementsBeforeAFailedLookupCount(t *testing.T) {
	f := newFixture(t)
	first, _, _ := f.adoptOne(t)
	newKey, _ := f.putRotation(first.Hash())
	freeze := f.freeze(t)
	freeze.Signatures = freeze.Signatures[:1] // or it would cut the new key's statement
	f.putStatement(t, signedItem(t, freeze, f.trustees[0], 1))
	f.follow.opts.Client = deafClient{f.client, [32]byte(f.trustees[4].PublicKey())}
	if _, err := f.follow.CheckOnce(context.Background()); !errors.Is(err, feed.ErrDHTUnavailable) {
		t.Fatalf("CheckOnce = %v, want a failed lookup", err)
	}
	if !bytes.Equal(f.follow.keySet.FeedKey, newKey.PublicKey()) {
		t.Fatalf("the feed key is %s, want the new one", f.follow.keySet.FeedKeyStatus())
	}
	if _, held := f.follow.statements[freeze.StatementID()]; !held || len(recordedTimes(t, f.follow, freeze.StatementID())) != 0 {
		t.Fatal("the freeze is not stored, or has a time before it has enough signatures")
	}
}

// A stored item that peers would count as malformed is not used.
func TestBadStoredItemIsNotPassedOn(t *testing.T) {
	f := newFixture(t)
	f.adoptOne(t)
	bad := f.rawItem(f.freeze(t), 4, f.trustees[4], 7)
	dir, err := f.store.KeyStatementItemsDir(f.follow.storeAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveItem(filepath.Join(dir, "bad.dht-item"), bad); err != nil {
		t.Fatal(err)
	}
	follower, _ := f.restart(t)
	mustCheck(t, follower)
	if _, held := follower.statementItems[statementItemKey(bad)]; held || len(follower.statementItems) != 1 {
		t.Fatalf("%d items are held, the bad one = %v", len(follower.statementItems), held)
	}
}

func TestEachRefreshTakesTheNextTurn(t *testing.T) {
	f := newFixture(t)
	f.adoptOne(t)
	mustCheck(t, f.follow)
	// The first check was a bootstrap, which is turn 0.
	if f.follow.keyTurns != 2 {
		t.Fatalf("the next turn is %d, want 2", f.follow.keyTurns)
	}
}

// After a peer sends a new feed key, a record by the old one is not adopted.
func TestKeyStatementFromAPeerIsAppliedBeforeARecord(t *testing.T) {
	f := newFixture(t)
	first, held, _ := f.adoptOne(t)
	m := &messageFixture{f: f, recordMessages: newRecordMessages(f.client, f.clock, f.address.RootHash)}
	f.follow.messages = m.recordMessages
	f.follow.syncMessages()

	second := f.publishTwo(t, first)
	record, err := feed.SignRecord(f.address.RootHash, second, 2, f.feedKey)
	if err != nil {
		t.Fatal(err)
	}
	newKey, rotation := f.putRotation(first.Hash())
	// Both wait. The statement came first, so it is checked first.
	m.receivedStatement("p", statementPayload(t, signedItem(t, rotation, f.operator, 2)))
	m.received("p", encodeRecord(t, record))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.run(ctx) }()
	eventually(t, "the record is a candidate", func() bool { candidate, _ := m.newest(); return candidate != nil })
	cancel()
	<-done
	f.follow.checkPeerRecord(context.Background(), m.recordMessages)
	if !bytes.Equal(f.follow.keySet.FeedKey, newKey.PublicKey()) || !bytes.Equal(m.feedKey, newKey.PublicKey()) {
		t.Fatalf("the feed key is %s, want the new one", f.follow.keySet.FeedKeyStatus())
	}
	requireHeld(t, f.follow, held)
}

// deliverStatement passes one payload through the limits and, if it was queued,
// through the check. It reports whether it was queued.
func (m *messageFixture) deliverStatement(peer string, payload []byte) bool {
	m.receivedStatement(peer, payload)
	select {
	case message := <-m.statementQueue:
		m.checkStatement(message)
		return true
	default:
		return false
	}
}

func newStatementFixture(t *testing.T) *messageFixture {
	m := newMessageFixture(t)
	m.updateStatements(nil, feed.SignersOf(m.f.root))
	return m
}

func TestOnlyVerifiedStatementsArePassedOn(t *testing.T) {
	m := newStatementFixture(t)
	f := m.f
	freeze := f.freeze(t)
	good := signedItem(t, freeze, f.trustees[0], 7)

	badSignature := good.Clone()
	badSignature.Signature[0] ^= 1
	otherRoot, err := keys.NewRootStatement(f.root.TrusteeKeys, f.root.OperatorKey, "open", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := keys.NewFreezeStatement(otherRoot.StatementID(), 2, otherRoot.StatementID(), f.feedKey.PublicKey(), otherRoot.StatementID(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	foreign = foreign.AddSignature(f.trustees[0])
	stranger := freeze.AddSignature(f.feedKey)
	veto, err := keys.NewVetoStatement(f.statement)
	if err != nil {
		t.Fatal(err)
	}

	newer := good.Clone()
	newer.Value = feed.EncodeStatementValue(bytes.Replace(freeze.Encode(), []byte("trumpet-statement 1"), []byte("trumpet-statement 2"), 1))
	copy(newer.Signature[:], f.trustees[0].Sign(swarm.SigningBytes(newer.Salt, newer.Sequence, newer.Value)))

	for _, test := range []struct {
		name    string
		item    feed.Item
		strikes int
		held    bool
	}{
		{"bad item signature", badSignature, 1, false},
		{"another feed's salt", signedItem(t, foreign, f.trustees[0], 7), 1, false},
		{"another feed's statement", f.rawItem(foreign, 4, f.trustees[0], 7), 1, false},
		{"wrong kind code", f.rawItem(freeze, 5, f.trustees[0], 7), 1, false},
		{"known code for an unknown kind", f.rawItem(f.unknownKind(t, f.trustees[0]), 4, f.trustees[0], 7), 1, false},
		{"signer of the item did not sign the statement", f.rawItem(freeze, 4, f.trustees[4], 7), 1, false},
		{"freeze by a key the feed does not name", signedItem(t, stranger, f.feedKey, 7), 0, false},
		{"veto by a trustee", signedItem(t, veto.AddSignature(f.trustees[0]), f.trustees[0], 7), 0, false},
		{"newer statement version", newer, 0, false},
		{"freeze", good, 0, true},
		{"veto", signedItem(t, veto.AddSignature(f.operator), f.operator, 7), 0, true},
		{"unknown kind", f.rawItem(f.unknownKind(t, f.trustees[1]), 9, f.trustees[1], 7), 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := len(m.items)
			if !m.deliverStatement(test.name, statementPayload(t, test.item)) {
				t.Fatal("the message was not checked")
			}
			_, held := m.items[statementItemKey(test.item)]
			stored := m.takeStatements()
			if held != test.held || len(stored) != len(m.items)-before || (len(stored) == 1) != test.held {
				t.Fatalf("passed on = %v, stored = %d; want %v", held, len(stored), test.held)
			}
			if got := m.invalidCount(test.name); got != test.strikes {
				t.Fatalf("%d strikes, want %d", got, test.strikes)
			}
			// The same item again is not new.
			if m.deliverStatement(test.name, statementPayload(t, test.item)); test.held && len(m.takeStatements()) != 0 {
				t.Fatal("a held item was stored twice")
			}
		})
	}
	if m.deliverStatement("large", make([]byte, feed.MaxRecordMessageSize+1)) || m.invalidCount("large") != 1 {
		t.Fatal("an oversize payload was parsed or not counted")
	}
}

// connectedClient takes a message for any peer.
type connectedClient struct{ swarm.FollowerClient }

func (connectedClient) SendMessage([20]byte, string, string, []byte) error { return nil }

func TestStatementMessagesAreLimited(t *testing.T) {
	m := newStatementFixture(t)
	f := m.f
	freeze := f.freeze(t)
	deliver := func(peer string, transport int) (accepted bool) {
		before := len(m.verified)
		m.deliverStatement(peer, statementPayload(t, signedItem(t, freeze, f.trustees[0], int64(transport))))
		return len(m.verified) > before
	}
	for i := range 3 * StatementMessages {
		deliver("p", i+1)
	}
	if len(m.verified) != StatementMessages {
		t.Fatalf("%d messages were accepted, want %d", len(m.verified), StatementMessages)
	}
	if !deliver("other", 1000) {
		t.Fatal("one peer used up another's limit")
	}
	f.clock.Advance(StatementWindow - time.Second)
	if deliver("p", 1001) {
		t.Fatal("the limit ended early")
	}
	f.clock.Advance(time.Second)
	if !deliver("p", 1001) || m.invalidCount("p") != 0 {
		t.Fatal("the peer is still limited after the window, or has a strike")
	}

	// A peer that restarts sends everything again. What this client has already
	// does not count, so the new statement still gets in, up to a limit.
	for range 3 {
		for i := range StatementMessages {
			deliver("restarted", i+1)
		}
	}
	if !deliver("restarted", 1002) {
		t.Fatal("the statement of a peer that restarted was dropped")
	}
	for range StatementCopies {
		deliver("restarted", 1)
	}
	if deliver("restarted", 1003) || len(m.peers["restarted"].copiesIn) != StatementCopies {
		t.Fatal("copies are not limited")
	}

	// The first check can hold the queue up for longer than a window. The
	// messages count for when they came.
	for i := range StatementMessages {
		m.receivedStatement("early", statementPayload(t, signedItem(t, freeze, f.trustees[0], int64(2000+i))))
	}
	f.clock.Advance(StatementWindow - time.Second)
	for range StatementMessages {
		m.checkStatement(<-m.statementQueue)
	}
	f.clock.Advance(time.Second)
	if !deliver("early", 3000) {
		t.Fatal("messages count from when they were checked")
	}

	// The sender keeps inside that limit, and freezes and vetoes go first.
	sender := newStatementFixture(t)
	items := make(map[string]feed.StatementItem)
	add := func(kind keys.StatementKind, n byte) [64]byte {
		item := feed.StatementItem{Kind: kind, Item: signedItem(t, freeze, f.trustees[0], 1)}
		item.Item.Signature[0], item.Item.Key[0] = n, n
		items[statementItemKey(item.Item)] = item
		return item.Item.Signature
	}
	for i := range byte(StatementMessages) {
		add(keys.KindNewTrustee, i)
	}
	side := add(keys.KindFreeze, 255)
	sender.updateStatements(items, feed.SignersOf(f.root))
	infoHash := [20]byte{7}
	sender.takesStatements(infoHash, "p", true)
	if len(sender.peers) != 0 {
		t.Fatal("a peer of a torrent that was not adopted is sent statements")
	}
	sender.swarms[infoHash] = true
	sender.takesStatements(infoHash, "p", true)
	peer := sender.peers["p"]
	// What could not be sent stays due and does not count.
	if _, waiting := sender.sendStatements(); !waiting || len(peer.passed) != 0 || len(peer.statementsOut) != 0 {
		t.Fatalf("%d unsent items are marked as sent, %d count", len(peer.passed), len(peer.statementsOut))
	}
	sender.client = connectedClient{sender.client}
	wait, waiting := sender.sendStatements()
	if !waiting || wait != StatementWindow+time.Second || len(peer.passed) != StatementMessages || !peer.passed[side] {
		t.Fatalf("sent %d, freeze first = %v, wait %v %v", len(peer.passed), peer.passed[side], wait, waiting)
	}
	// Setting the clock back does not make room for more.
	sender.f.clock.Advance(-StatementWindow / 2)
	if wait, waiting := sender.sendStatements(); !waiting || wait != StatementWindow+time.Second || len(peer.passed) != StatementMessages {
		t.Fatalf("sent %d after the clock was set back, wait %v %v", len(peer.passed), wait, waiting)
	}
	sender.f.clock.Advance(wait)
	if _, waiting := sender.sendStatements(); waiting || len(peer.passed) != StatementMessages+1 {
		t.Fatalf("sent %d after the window, want all", len(peer.passed))
	}

	// The peer restarts and connects on an index that is adopted only later. It
	// is sent everything again.
	sender.f.clock.Advance(wait)
	later := [20]byte{8}
	sender.takesStatements(later, "p", true)
	sender.swarms = map[[20]byte]bool{later: true}
	sender.takesStatements(later, "p", false)
	if len(peer.passed) != 0 {
		t.Fatalf("%d items still count as sent to the restarted client", len(peer.passed))
	}
	if sender.sendStatements(); len(peer.passed) != StatementMessages {
		t.Fatalf("sent %d to the restarted client, want %d", len(peer.passed), StatementMessages)
	}
}

// recordingClient takes messages for any peer and notes their names. It refuses
// key-statement messages when refuse is set.
type recordingClient struct {
	swarm.FollowerClient
	refuse bool

	mu    sync.Mutex
	names []string
}

func (c *recordingClient) SendMessage(_ [20]byte, name, _ string, _ []byte) error {
	if c.refuse && name == feed.StatementMessageName {
		return swarm.ErrNoMessagePeer
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.names = append(c.names, name)
	return nil
}

// A peer refuses a record by a key it has not heard of, and is not sent it
// again. So the items of the key history go first, and the record waits for them.
func TestARecordWaitsForTheKeyHistoryItems(t *testing.T) {
	f := newFixture(t)
	f.adoptOne(t)
	client := &recordingClient{FollowerClient: f.client}
	m := newRecordMessages(client, f.clock, f.address.RootHash)
	f.follow.messages = m
	infoHash := f.follow.heldInfoHash
	m.swarms[infoHash] = false
	f.follow.syncMessages()
	if len(m.historyItems()) != 1 {
		t.Fatalf("%d items of the key history, want 1", len(m.historyItems()))
	}
	for i := range StatementMessages {
		item := feed.StatementItem{Kind: keys.KindFreeze}
		item.Item.Key[0], item.Item.Key[1] = byte(i), 1
		item.Item.Signature[1] = byte(i + 1)
		item.Item.Salt, item.Item.Value = []byte{4}, []byte{1}
		m.items[statementItemKey(item.Item)] = item
	}
	// connect is what a new connection does, and turn what run does next.
	connect := func() *messagePeer {
		client.names = nil
		m.takesStatements(infoHash, "p", true)
		m.connected(infoHash, "p")
		return m.peers["p"]
	}
	turn := func() { m.sendStatements(); m.sendDue() }

	peer := connect()
	peer.statementsOut = slices.Repeat([]time.Time{f.clock.Now()}, StatementMessages)
	if turn(); len(client.names) != 0 || !peer.due {
		t.Fatalf("sent %q before there was room for the statement", client.names)
	}
	f.clock.Advance(StatementWindow + time.Second)
	turn()
	if len(client.names) != StatementMessages+1 || client.names[StatementMessages] != feed.RecordMessageName || peer.due {
		t.Fatalf("%d messages were sent, want the statements and then the record", len(client.names))
	}
	for signature := range m.historyItems() {
		if !peer.passed[signature] {
			t.Fatal("freezes went before the statement the record needs")
		}
	}

	// An item from a peer that is not stored yet counts too, but only one for
	// each signer of a statement.
	third, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), f.trustees[0].PublicKey(), f.root.StatementID())
	if err != nil {
		t.Fatal(err)
	}
	third = third.AddSignature(f.operator)
	m.history[third.StatementID()] = true
	for _, taken := range []bool{false, true} {
		m.verified, m.taken = nil, nil
		for i := range 3 {
			payload := statementPayload(t, signedItem(t, third, f.operator, int64(10+i)))
			m.checkStatement(receivedMessage{peer: "q", payload: payload, at: f.clock.Now()})
		}
		if len(m.verified) != 3 {
			t.Fatalf("%d items were accepted, want 3", len(m.verified))
		}
		waiting := m.verified[0].item.Item.Signature
		if taken {
			m.takeStatements()
		}
		if len(m.historyItems()) != 2 {
			t.Fatalf("%d items of the key history, want 2", len(m.historyItems()))
		}
		f.clock.Advance(StatementWindow + time.Second)
		peer := connect()
		peer.statementsOut = slices.Repeat([]time.Time{f.clock.Now()}, StatementMessages-1)
		if turn(); slices.Contains(client.names, feed.RecordMessageName) {
			t.Fatal("the record went before a statement that is not stored yet")
		}
		f.clock.Advance(StatementWindow + time.Second)
		if turn(); !peer.passed[waiting] || !slices.Contains(client.names, feed.RecordMessageName) {
			t.Fatal("the statement or the record was not sent when there was room")
		}
	}

	// A peer that no longer takes statements gets the record all the same.
	f.clock.Advance(StatementWindow + time.Second)
	client.refuse = true
	connect()
	if turn(); !slices.Equal(client.names, []string{feed.RecordMessageName}) {
		t.Fatalf("sent %q, want the record", client.names)
	}

	// One turn of run is enough: nothing else may come to wake it.
	f.clock.Advance(StatementWindow + time.Second)
	client.refuse = false
	connect().refused = false
	<-m.wake
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.run(ctx) }()
	eventually(t, "the record is sent", func() bool {
		client.mu.Lock()
		defer client.mu.Unlock()
		return slices.Contains(client.names, feed.RecordMessageName)
	})
	cancel()
	<-done
}

// B cannot reach the DHT. It hears of the new feed key, and of the first record
// under it, from A alone.
func TestNewFeedKeyReachesAClientWithoutTheDHT(t *testing.T) {
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstHash := f.publish(f.versionDir(1), f.log(t, []index.Entry{first}), 1)
	a, b := f.startMember(t, "10.0.0.1"), f.startMember(t, "10.0.0.2")
	for _, m := range []*member{a, b} {
		if !m.holds(firstHash) {
			t.Fatal("version 1 was not adopted")
		}
		m.clock.Advance(2 * RecordMessageInterval)
	}
	b.client.change(func(client *memberClient) { client.dhtErr = errors.New("DHT blocked") })

	newKey, rotation := f.putRotation(first.Hash())
	second, err := index.NewAdd(first.Hash(), strings.Repeat("2", 40), "data-000002", 1002, "data", 1, newKey)
	if err != nil {
		t.Fatal(err)
	}
	copyTree(t, f.versionDir(1), f.versionDir(2))
	secondHash := f.publishIndex(f.versionDir(2), []keys.Statement{f.statement, rotation}, f.log(t, []index.Entry{first}, []index.Entry{second}), 1, newKey)
	a.clock.Advance(DefaultCheckInterval)
	eventually(t, "A adopts from the DHT", func() bool { return a.holds(secondHash) })
	eventually(t, "B adopts from A's messages", func() bool { return b.holds(secondHash) })
}
