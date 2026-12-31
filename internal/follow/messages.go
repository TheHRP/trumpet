package follow

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// The approved limits of the index-swarm messages. They bound parsing
// and traffic only; nothing else in the client may read them.
const (
	// RecordMessageInterval is the least time between two messages from one
	// peer address.
	RecordMessageInterval = 30 * time.Second
	// MessageStrikeWindow is how far back rate drops and invalid messages
	// count.
	MessageStrikeWindow = 10 * time.Minute
	// MessageStrikes is the number of either that gets a peer ignored.
	MessageStrikes = 3
	// RateIgnore is how long a peer that sent too fast is ignored.
	RateIgnore = 10 * time.Minute
	// InvalidIgnore is how long a peer that sent invalid messages is ignored.
	InvalidIgnore = time.Hour
	// RetireDelay is how long a replaced index version stays open for peers
	// that support the message. A peer that was sent one just before the
	// adoption can be sent the next inside it, with time left to deliver.
	RetireDelay = time.Minute
	// StatementMessages is how many key-statement messages one peer address can
	// have checked in a StatementWindow, without those this client already
	// holds: a peer that restarted sends everything again. StatementCopies is
	// the limit with them. The rest are dropped.
	StatementMessages = 64
	StatementCopies   = 4 * StatementMessages
	StatementWindow   = 10 * time.Minute

	// recordSendInterval leaves a second for network jitter, so a message sent
	// on time does not arrive early and get dropped.
	recordSendInterval = RecordMessageInterval + time.Second
	// maxQueuedMessages bounds messages that wait for the first check to end.
	maxQueuedMessages = 64
	// maxQueuedStatements does the same for key-statement messages, both before
	// their check and between it and the store. A client restarts among several
	// peers that each send everything they hold.
	maxQueuedStatements = 16 * StatementCopies
	// maxUnknownStatements bounds the messages kept of one peer for signers that
	// may be named later.
	maxUnknownStatements = 16
	// maxCandidateSources bounds the peers dialled for one candidate.
	maxCandidateSources = 8
)

// recordMessages passes the DHT record and the key statements between the peers
// of one feed's index swarm. It decides nothing about the feed: a record that
// passes feed.AcceptRecord becomes the candidate, and Follower.checkPeerRecord
// treats that as it would one from the DHT. A statement item that passes
// feed.AcceptStatementItem is passed on, and goes to Follower.acceptStatements
// like one from the DHT.
//
// The swarm client calls connected and received with its own locks held, so
// mu is never held while calling the client.
type recordMessages struct {
	client swarm.FollowerClient
	clock  Clock
	root   [32]byte
	queue  chan receivedMessage
	wake   chan struct{} // something for run to do
	found  chan struct{} // a new candidate for Follower.Run

	mu      sync.Mutex
	ready   bool // the key set is resolved, so records can be checked
	feedKey ed25519.PublicKey
	oldKeys []ed25519.PublicKey
	history map[string]bool // the Statement IDs of the key history
	held    *feed.Record
	payload []byte
	// swarms has every torrent with a registered handler. The value is true
	// for an adopted index, the only kind a record is sent on.
	swarms    map[[20]byte]bool
	peers     map[string]*messagePeer
	candidate *feed.Record
	sources   []string

	statementQueue chan receivedMessage
	signers        feed.StatementSigners
	// items has the key-statement item of each target to pass on: the
	// follower's own choice, and until it has one, the first that came.
	items map[string]feed.StatementItem
	// verified has the items from peers that Follower.Run has yet to store, and
	// taken the batch it took last. They are passed on too, whichever the
	// follower then chooses for their target.
	verified, taken []peerStatement
	// keysMayChange is set from when a feed check starts or a statement is
	// verified until update brings the resulting key set. early has the last
	// records by an unknown key that came meanwhile, to be checked again then.
	keysMayChange bool
	early         []receivedMessage
}

type receivedMessage struct {
	peer    string
	payload []byte
	at      time.Time
	counted bool // against StatementMessages
}

// peerStatement is a verified key-statement item from a peer, and when it came.
type peerStatement struct {
	item feed.StatementItem
	at   time.Time
}

// messagePeer is what is remembered about one peer address.
type messagePeer struct {
	due          bool
	sent         time.Time
	received     time.Time
	rateDrops    []time.Time
	invalid      []time.Time
	ignoredUntil time.Time
	touched      time.Time

	// passed has the signatures of the key-statement items this peer already
	// has. It is nil until the peer says that it takes them.
	passed map[[64]byte]bool
	// refused is set when the last send of an item failed.
	refused       bool
	copiesIn      []time.Time
	statementsIn  []time.Time
	statementsOut []time.Time
	// unknown has the peer's last messages whose signer this client had not
	// heard of. The statement that names the signer can come right behind.
	unknown []receivedMessage
}

func newRecordMessages(client swarm.FollowerClient, clock Clock, root [32]byte) *recordMessages {
	return &recordMessages{
		client: client,
		clock:  clock,
		root:   root,
		queue:  make(chan receivedMessage, maxQueuedMessages),
		wake:   make(chan struct{}, 1),
		found:  make(chan struct{}, 1),
		swarms: make(map[[20]byte]bool),
		peers:  make(map[string]*messagePeer),

		statementQueue: make(chan receivedMessage, maxQueuedStatements),
		items:          make(map[string]feed.StatementItem),
	}
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// run sends what is due and checks what arrived until ctx is cancelled. It is
// separate from the feed check, so a slow check does not hold up a send.
func (m *recordMessages) run(ctx context.Context) {
	for {
		var timer <-chan time.Time
		// A record is refused by a peer that has not heard of its key.
		wait, waiting := m.sendStatements()
		if left, limited := m.sendDue(); limited && (!waiting || left < wait) {
			wait, waiting = left, true
		}
		if waiting {
			timer = m.clock.After(wait)
		}
		m.mu.Lock()
		var queue, statementQueue chan receivedMessage
		if m.ready {
			queue, statementQueue = m.queue, m.statementQueue
		}
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-timer:
		case <-m.wake:
		case message := <-queue:
			// A statement that came before the record can replace its key.
			for waiting := true; waiting; {
				select {
				case statement := <-statementQueue:
					m.checkStatement(statement)
				default:
					waiting = false
				}
			}
			m.check(message)
		case message := <-statementQueue:
			m.checkStatement(message)
		}
	}
}

// listen registers both messages on an index torrent that is about to open.
func (m *recordMessages) listen(infoHash [20]byte) {
	m.mu.Lock()
	_, listening := m.swarms[infoHash]
	if !listening {
		m.swarms[infoHash] = false
	}
	m.mu.Unlock()
	if !listening {
		// In this order, so that a peer is known to take statements before a
		// record is due to it.
		_ = m.client.HandleMessages(infoHash, feed.StatementMessageName, &swarm.MessageHandler{
			Connected: func(peer string) { m.takesStatements(infoHash, peer, true) },
			Received:  m.receivedStatement,
		})
		_ = m.client.HandleMessages(infoHash, feed.RecordMessageName, &swarm.MessageHandler{
			Connected: func(peer string) { m.connected(infoHash, peer) },
			Received:  m.received,
		})
	}
}

func (m *recordMessages) stopListening(infoHash [20]byte) {
	_ = m.client.HandleMessages(infoHash, feed.RecordMessageName, nil)
	_ = m.client.HandleMessages(infoHash, feed.StatementMessageName, nil)
}

// close removes every registration.
func (m *recordMessages) close() {
	m.mu.Lock()
	swarms := m.swarms
	m.swarms = make(map[[20]byte]bool)
	m.mu.Unlock()
	for infoHash := range swarms {
		m.stopListening(infoHash)
	}
}

// update takes the follower's state after a check. usable is the record to
// pass on, or nil. adopted lists the open index torrents that were adopted;
// any other torrent is no longer listened to. A record that was not passed on
// before is sent to every connected peer.
func (m *recordMessages) update(set keys.KeySet, held, usable *feed.Record, adopted [][20]byte) {
	var payload []byte
	if usable != nil {
		payload, _ = feed.EncodeRecordMessage(usable.Item)
	}
	m.mu.Lock()
	changed := payload != nil && !bytes.Equal(payload, m.payload)
	m.ready = true
	if !bytes.Equal(m.feedKey, set.FeedKey) {
		// Its key is replaced, and the sequence of the new key's records starts
		// again.
		m.candidate, m.sources = nil, nil
	}
	m.feedKey = set.FeedKey
	m.oldKeys = nil
	for _, term := range set.FeedKeyHistory {
		m.oldKeys = append(m.oldKeys, term.FeedKey)
	}
	m.history = make(map[string]bool)
	for _, statement := range set.KeyHistoryStatements {
		m.history[statement.StatementID()] = true
	}
	m.keysMayChange = len(m.verified) > 0
	m.held = held
	m.payload = payload
	for _, message := range m.early {
		select {
		case m.queue <- message:
		default:
		}
	}
	m.early = nil
	var closed [][20]byte
	for infoHash := range m.swarms {
		if !slices.Contains(adopted, infoHash) {
			delete(m.swarms, infoHash)
			closed = append(closed, infoHash)
		}
	}
	for _, infoHash := range adopted {
		if _, listening := m.swarms[infoHash]; listening {
			m.swarms[infoHash] = true
		}
	}
	m.mu.Unlock()
	for _, infoHash := range closed {
		m.stopListening(infoHash)
	}
	for _, infoHash := range adopted {
		for _, peer := range m.client.MessagePeers(infoHash, feed.StatementMessageName) {
			m.takesStatements(infoHash, peer, false)
		}
	}
	if changed {
		for _, infoHash := range adopted {
			for _, peer := range m.client.MessagePeers(infoHash, feed.RecordMessageName) {
				m.connected(infoHash, peer)
			}
		}
	}
	signal(m.wake)
}

// expectKeys notes that a feed check, which can change the key set, starts.
func (m *recordMessages) expectKeys() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keysMayChange = true
}

// updateStatements takes the items the follower holds and the keys that count
// as signers, and has the messages by unknown signers checked again. Call it
// before update.
func (m *recordMessages) updateStatements(items map[string]feed.StatementItem, signers feed.StatementSigners) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.signers = signers
	maps.Copy(m.items, items)
	for _, peer := range m.peers {
		for _, message := range peer.unknown {
			select {
			case m.statementQueue <- message:
			default:
			}
		}
		peer.unknown = nil
	}
}

func sameItem(a, b feed.Item) bool {
	return a.Key == b.Key && a.Sequence == b.Sequence && a.Signature == b.Signature &&
		bytes.Equal(a.Salt, b.Salt) && bytes.Equal(a.Value, b.Value)
}

// takesStatements notes that a peer of an adopted index takes key-statement
// messages. A new connection is sent everything again, because nothing says
// that the client there still has it.
func (m *recordMessages) takesStatements(infoHash [20]byte, address string, connected bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.swarms[infoHash] {
		// update looks for the connected peers once the index is adopted. What
		// the address was sent before can have gone to a client that restarted.
		if peer := m.peers[address]; connected && peer != nil && peer.passed != nil {
			peer.passed = make(map[[64]byte]bool)
			signal(m.wake)
		}
		return
	}
	peer := m.peer(address, m.clock.Now())
	if connected || peer.passed == nil {
		peer.passed = make(map[[64]byte]bool)
		signal(m.wake)
	}
}

// heldItems returns the items to pass on, those of the slots first. The caller
// holds mu.
func (m *recordMessages) heldItems() []feed.StatementItem {
	items := slices.Collect(maps.Values(m.items))
	for _, received := range slices.Concat(m.taken, m.verified) {
		items = append(items, received.item)
	}
	return items
}

// historyItems returns the signatures of the items of the key history that a
// peer needs before it can accept a record: one for each signer of a statement,
// or a signer could hold records back with ever new items. The caller holds mu.
func (m *recordMessages) historyItems() map[[64]byte]bool {
	needed := make(map[[64]byte]bool)
	seen := make(map[string]bool)
	for _, item := range m.heldItems() {
		id := item.Statement.StatementID()
		if one := statementItemKey(item.Item) + id; m.history[id] && !seen[one] {
			seen[one] = true
			needed[item.Item.Signature] = true
		}
	}
	return needed
}

// sendStatements sends each peer the held items it was not sent yet, inside the
// number a receiver accepts: those of the key history first, then freezes and
// vetoes. It returns the wait until the next is allowed.
func (m *recordMessages) sendStatements() (wait time.Duration, waiting bool) {
	type outgoing struct {
		address   string
		signature [64]byte
		payload   []byte
	}
	var allowed []outgoing
	// As in sendDue, a second more than the receiver's window for jitter.
	const window = StatementWindow + time.Second
	m.mu.Lock()
	now := m.clock.Now()
	items := m.heldItems()
	needed := m.historyItems()
	rank := func(item feed.StatementItem) int {
		switch {
		case needed[item.Item.Signature]:
			return 0
		case item.Kind.Side():
			return 1
		}
		return 2
	}
	slices.SortFunc(items, func(a, b feed.StatementItem) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), bytes.Compare(a.Item.Signature[:], b.Item.Signature[:]))
	})
	for address, peer := range m.peers {
		if peer.passed == nil {
			continue
		}
		for i, at := range peer.statementsOut {
			if at.After(now) {
				// The clock was set back. The receiver's was not, so these still
				// count.
				peer.statementsOut[i] = now
			}
		}
		recent(&peer.statementsOut, now, window)
		peer.refused = false
		for _, item := range items {
			if peer.passed[item.Item.Signature] {
				continue
			}
			if len(peer.statementsOut) >= StatementMessages {
				if left := window - now.Sub(peer.statementsOut[0]); !waiting || left < wait {
					wait, waiting = left, true
				}
				break
			}
			peer.passed[item.Item.Signature] = true
			if payload, err := feed.EncodeRecordMessage(item.Item); err == nil {
				peer.statementsOut = append(peer.statementsOut, now)
				allowed = append(allowed, outgoing{address, item.Item.Signature, payload})
			}
		}
	}
	adopted := m.adopted()
	m.mu.Unlock()
	for _, message := range allowed {
		if m.send(adopted, feed.StatementMessageName, message.address, message.payload) {
			continue
		}
		// Not sent, so it is due again. A new connection or the next update
		// wakes run.
		m.mu.Lock()
		if peer := m.peers[message.address]; peer != nil {
			delete(peer.passed, message.signature)
			peer.refused = true
			if n := len(peer.statementsOut); n > 0 {
				peer.statementsOut = peer.statementsOut[:n-1]
			}
		}
		m.mu.Unlock()
	}
	return wait, waiting
}

// adopted returns the open index torrents that were adopted, always in one
// order, so that both messages to a peer take the same connection. The caller
// holds mu.
func (m *recordMessages) adopted() [][20]byte {
	var adopted [][20]byte
	for infoHash, isAdopted := range m.swarms {
		if isAdopted {
			adopted = append(adopted, infoHash)
		}
	}
	slices.SortFunc(adopted, func(a, b [20]byte) int { return bytes.Compare(a[:], b[:]) })
	return adopted
}

// send sends one message to a peer. One peer can be in the old and the new
// index swarm, and one message is enough. A peer in neither has gone, and gets
// one if it comes back. It reports whether the message was queued.
func (m *recordMessages) send(adopted [][20]byte, name, address string, payload []byte) bool {
	for _, infoHash := range adopted {
		if m.client.SendMessage(infoHash, name, address, payload) == nil {
			return true
		}
	}
	return false
}

// connected makes the current record due to a peer of an adopted index.
func (m *recordMessages) connected(infoHash [20]byte, address string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.payload == nil || !m.swarms[infoHash] {
		// update sends to everyone connected once there is a record to send.
		return
	}
	m.peer(address, m.clock.Now()).due = true
	signal(m.wake)
}

// sendDue sends the newest record to each peer that is due one and was not
// sent one in the last interval. It returns the wait until the next is allowed.
// A record waits for the items of the key history that sendStatements could not
// send yet, unless the peer does not take them.
func (m *recordMessages) sendDue() (wait time.Duration, waiting bool) {
	m.mu.Lock()
	now := m.clock.Now()
	payload := m.payload
	needed := m.historyItems()
	var allowed []string
	for address, peer := range m.peers {
		if !peer.due {
			continue
		}
		if peer.passed != nil && !peer.refused {
			behind := false
			for signature := range needed {
				behind = behind || !peer.passed[signature]
			}
			if behind {
				continue
			}
		}
		if left := recordSendInterval - now.Sub(peer.sent); payload != nil && left > 0 && left <= recordSendInterval {
			if !waiting || left < wait {
				wait, waiting = left, true
			}
			continue
		}
		peer.due = false
		if payload != nil {
			peer.sent = now
			allowed = append(allowed, address)
		}
	}
	adopted := m.adopted()
	m.mu.Unlock()
	for _, address := range allowed {
		m.send(adopted, feed.RecordMessageName, address, payload)
	}
	return wait, waiting
}

// received applies the size and rate limits and queues the message. Nothing in
// the payload is read here.
func (m *recordMessages) received(address string, payload []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock.Now()
	peer := m.peer(address, now)
	if now.Before(peer.ignoredUntil) {
		return
	}
	if len(payload) > feed.MaxRecordMessageSize {
		peer.received = now
		peer.countInvalid(now)
		return
	}
	if since := now.Sub(peer.received); since >= 0 && since < RecordMessageInterval {
		if strike(&peer.rateDrops, now) {
			peer.ignoredUntil = now.Add(RateIgnore)
		}
		return
	}
	peer.received = now
	select {
	case m.queue <- receivedMessage{peer: address, payload: payload}:
	default:
		// Too many peers at once. Another message or the DHT will do.
	}
}

// receivedStatement is received for a key-statement message.
func (m *recordMessages) receivedStatement(address string, payload []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock.Now()
	peer := m.peer(address, now)
	if now.Before(peer.ignoredUntil) {
		return
	}
	if recent(&peer.copiesIn, now, StatementWindow); len(peer.copiesIn) >= StatementCopies {
		return
	}
	peer.copiesIn = append(peer.copiesIn, now)
	if len(payload) > feed.MaxRecordMessageSize {
		peer.countInvalid(now)
		return
	}
	select {
	case m.statementQueue <- receivedMessage{peer: address, payload: payload, at: now}:
	default:
	}
}

// checkStatement decodes one key-statement message and runs the acceptance
// check of an item from the DHT on it. An accepted one is passed on, and left
// for Follower.Run to store.
func (m *recordMessages) checkStatement(message receivedMessage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock.Now()
	peer := m.peer(message.peer, now)
	item, err := feed.DecodeRecordMessage(message.payload)
	if err == nil {
		waiting := func(p peerStatement) bool { return sameItem(p.item.Item, item) }
		if sameItem(m.items[statementItemKey(item)].Item, item) || slices.ContainsFunc(m.verified, waiting) {
			if peer.passed != nil {
				peer.passed[item.Signature] = true
			}
			return
		}
	}
	if !message.counted {
		// By the time it came: the first check can hold up the queue for longer
		// than a window.
		if recent(&peer.statementsIn, message.at, StatementWindow); len(peer.statementsIn) >= StatementMessages {
			return
		}
		peer.statementsIn = append(peer.statementsIn, message.at)
		message.counted = true
	}
	var accepted feed.StatementItem
	if err == nil {
		accepted, err = feed.AcceptStatementItem(item, m.root, m.signers)
	}
	if err != nil {
		// An honest peer can know a trustee this client has not heard of, or a
		// newer statement format.
		if errors.Is(err, feed.ErrUnknownSigner) {
			peer.unknown = append(peer.unknown, message)
			peer.unknown = peer.unknown[max(0, len(peer.unknown)-maxUnknownStatements):]
		} else if !errors.Is(err, keys.ErrStatementVersion) {
			peer.countInvalid(now)
		}
		return
	}
	if len(m.verified) >= maxQueuedStatements {
		// Only the holder of a named key can fill this. The item is not passed
		// on either, so a peer never gets one this client has not kept.
		return
	}
	if target := statementItemKey(accepted.Item); m.items[target].Item.Value == nil {
		m.items[target] = accepted
	}
	if peer.passed != nil {
		peer.passed[item.Signature] = true
	}
	m.verified = append(m.verified, peerStatement{item: accepted, at: message.at})
	m.keysMayChange = true
	signal(m.found)
}

// takeStatements returns the verified items from peers and forgets them.
func (m *recordMessages) takeStatements() []peerStatement {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.verified) == 0 {
		return nil
	}
	m.taken, m.verified = m.verified, nil
	return m.taken
}

// check decodes one message and runs the acceptance check of a record from
// the DHT on it. Only an accepted record newer than the held one becomes the
// candidate.
func (m *recordMessages) check(message receivedMessage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, err := feed.DecodeRecordMessage(message.payload)
	var record feed.Record
	if err == nil {
		record, err = feed.AcceptRecord(item, m.root, m.feedKey, m.held)
	}
	if err != nil {
		if m.keysMayChange && errors.Is(err, feed.ErrWrongKey) && !m.staleRecord(item, err) {
			m.early = append(m.early, message)
			m.early = m.early[max(0, len(m.early)-maxQueuedMessages):]
			return
		}
		if !m.staleRecord(item, err) {
			now := m.clock.Now()
			m.peer(message.peer, now).countInvalid(now)
		}
		return
	}
	if m.held != nil && record.Sequence() == m.held.Sequence() {
		return
	}
	switch {
	case m.candidate == nil || record.Sequence() > m.candidate.Sequence():
		m.candidate = &record
		m.sources = []string{message.peer}
	case record.IndexInfoHash == m.candidate.IndexInfoHash && len(m.sources) < maxCandidateSources && !slices.Contains(m.sources, message.peer):
		// Another peer to download from, in case the first did not answer.
		m.sources = append(m.sources, message.peer)
	default:
		return
	}
	signal(m.found)
}

// staleRecord reports whether a refused record is one an honest peer can send:
// it is correctly signed, but older than the held one, in conflict with it, or
// under an earlier feed key.
func (m *recordMessages) staleRecord(item feed.Item, err error) bool {
	if errors.Is(err, feed.ErrSequenceRollback) || errors.Is(err, feed.ErrSequenceConflict) {
		return true
	}
	if !errors.Is(err, feed.ErrWrongKey) || !slices.ContainsFunc(m.oldKeys, func(key ed25519.PublicKey) bool {
		return bytes.Equal(key, item.Key[:])
	}) {
		return false
	}
	_, err = feed.AcceptRecord(item, m.root, item.Key[:], nil)
	return err == nil
}

// newest returns the candidate and the peers that sent it.
func (m *recordMessages) newest() (*feed.Record, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.candidate, slices.Clone(m.sources)
}

// settle forgets a candidate that was adopted or can never be.
func (m *recordMessages) settle(record *feed.Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.candidate == record {
		m.candidate = nil
		m.sources = nil
	}
}

// peer returns what is remembered about an address. Addresses not heard from
// for longer than any limit lasts are forgotten first.
//
// ponytail: scans every address on each new one; use a queue if one client
// ever meets many thousands of peers an hour.
func (m *recordMessages) peer(address string, now time.Time) *messagePeer {
	peer := m.peers[address]
	if peer == nil {
		for other, state := range m.peers {
			if now.Sub(state.touched) > InvalidIgnore {
				delete(m.peers, other)
			}
		}
		peer = &messagePeer{}
		m.peers[address] = peer
	}
	peer.touched = now
	return peer
}

func (p *messagePeer) countInvalid(now time.Time) {
	if strike(&p.invalid, now) {
		p.ignoredUntil = now.Add(InvalidIgnore)
	}
}

// strike adds one to the strikes still in the window and reports whether that
// makes enough of them.
func strike(strikes *[]time.Time, now time.Time) bool {
	recent(strikes, now, MessageStrikeWindow)
	*strikes = append(*strikes, now)
	return len(*strikes) >= MessageStrikes
}

// recent drops the times that are no longer in the window before now. A time
// after now is from before the clock was set back.
func recent(times *[]time.Time, now time.Time, window time.Duration) {
	*times = slices.DeleteFunc(*times, func(at time.Time) bool {
		elapsed := now.Sub(at)
		return elapsed < 0 || elapsed >= window
	})
}

// PassRecords registers the record and key-statement messages on every index torrent opened from
// now on. Run does this itself. Call it before a CheckOnce that Run will
// follow: a connection made before the registration never carries the message.
// Nothing is sent or read until Run starts.
func (f *Follower) PassRecords() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.passRecords()
}

func (f *Follower) passRecords() *recordMessages {
	if f.messages == nil {
		f.messages = newRecordMessages(f.opts.Client.(swarm.FollowerClient), f.clock, f.address.RootHash)
	}
	return f.messages
}

// startMessages begins passing records and returns the function that stops it.
func (f *Follower) startMessages(ctx context.Context) (*recordMessages, func()) {
	f.mu.Lock()
	messages := f.passRecords()
	if f.hasHeld {
		// Opened by an earlier single check.
		messages.listen(f.heldInfoHash)
	}
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	running.Go(func() { messages.run(ctx) })
	return messages, func() {
		cancel()
		running.Wait()
		f.mu.Lock()
		f.messages = nil
		f.mu.Unlock()
		messages.close()
	}
}

// listen registers the messages on an index torrent before it opens.
// One-shot checks, and single checks without PassRecords, pass no records.
func (f *Follower) listen(infoHash [20]byte) {
	if f.messages != nil {
		f.messages.listen(infoHash)
	}
}

// syncMessages gives the message side the state a check ended with.
func (f *Follower) syncMessages() {
	if f.messages == nil || !f.haveKeySet || !f.keySet.HasFeedKey() {
		return
	}
	var adopted [][20]byte
	if f.hasHeld {
		adopted = append(adopted, f.heldInfoHash)
	}
	for infoHash := range f.retiring {
		adopted = append(adopted, infoHash)
	}
	f.messages.updateStatements(f.statementItems, feed.SignersOf(f.root, f.keySet))
	f.messages.update(f.keySet, f.keyCurrentRecord(), f.usableRecord(), adopted)
}

// storePeerStatements stores the verified statements that peers sent, each with
// the time it arrived, and resolves the key set again, so that a record signed by
// a key they replace is refused. A running check can hold it up; the statements
// were already passed on by then.
func (f *Follower) storePeerStatements(messages *recordMessages) {
	f.mu.Lock()
	arrived := messages.takeStatements()
	if len(arrived) > 0 {
		// A held statement whose time was lost must not get an earlier one.
		f.emitUpkeep("record a key statement", f.acceptStatements(nil, nil, f.now()))
	}
	// Statements first, each with its own time, then the items together, because
	// the key history decides which item keeps its slot.
	var items []feed.StatementItem
	for _, received := range arrived {
		f.emitUpkeep("record a key statement", f.acceptStatements(nil, []keys.Statement{received.item.Statement}, received.at))
		items = append(items, received.item)
	}
	if len(arrived) > 0 {
		f.emitUpkeep("record a key statement", f.acceptStatements(items, nil, f.now()))
	}
	if len(arrived) > 0 && f.haveRoot {
		if set := keys.ResolveKeySet(f.root, f.heldObserved(), f.now()); set.OK() {
			f.applyKeySet(set)
			f.syncMessages()
		}
	}
	f.mu.Unlock()
	f.flushEvents()
}

// checkPeerRecord stores the statements that peers sent, and then adopts the
// index named by the newest record a peer sent. The record passes the same
// acceptance check, and the index the same verification, as in a feed check;
// only the DHT lookups are left out, so an unreachable DHT does not matter. A
// failed download keeps the candidate for the next check.
func (f *Follower) checkPeerRecord(ctx context.Context, messages *recordMessages) {
	// In this order, every statement that was checked before the record is
	// applied before it.
	record, sources := messages.newest()
	f.storePeerStatements(messages)
	if record == nil || ctx.Err() != nil {
		return
	}
	f.mu.Lock()
	settled, err := f.adoptPeerRecord(ctx, record, sources)
	if settled {
		messages.settle(record)
	}
	if ctx.Err() == nil {
		if err != nil && !errors.Is(err, ErrCandidateRejected) {
			f.emit(Event{Kind: EventCheckFailed, Reason: err.Error(), Err: err})
		}
		f.syncMessages()
		f.cleanupVersions()
	}
	f.mu.Unlock()
	f.flushEvents()
}

// adoptPeerRecord reports whether the record is settled: adopted, or never to
// be adopted by this follower.
func (f *Follower) adoptPeerRecord(ctx context.Context, record *feed.Record, sources []string) (bool, error) {
	if !f.hasHeld || f.pointerUnverified || !f.haveKeySet {
		return false, nil
	}
	held := f.keyCurrentRecord()
	accepted, err := feed.AcceptRecord(record.Item, f.address.RootHash, f.keySet.FeedKey, held)
	if err != nil || held != nil && accepted.Sequence() == held.Sequence() {
		// The keys or the held record have moved on since it arrived.
		return true, nil
	}
	if accepted.IndexInfoHash == f.heldInfoHash {
		f.record = &accepted
		f.saveRecord()
		return true, nil
	}
	if _, rejected := f.rejected[accepted.IndexInfoHash]; rejected {
		return true, nil
	}
	client := f.opts.Client.(swarm.FollowerClient)
	client.HintPeers(accepted.IndexInfoHash, sources)
	defer client.HintPeers(accepted.IndexInfoHash, nil)
	_, err = f.adoptRecord(ctx, &accepted, f.now())
	return err == nil || errors.Is(err, ErrCandidateRejected), err
}

// retiringIndex is a replaced index version that is still open.
type retiringIndex struct {
	dir   string
	until time.Time
}

// retire closes a replaced index version and removes its files. If peers that
// support the record message are connected to it, that waits: a peer still on
// the old version hears of the new one only there.
func (f *Follower) retire(infoHash [20]byte, dir string) {
	_ = f.stopSeedingFrom(infoHash, dir)
	if f.messages != nil && len(f.messages.client.MessagePeers(infoHash, feed.RecordMessageName)) > 0 {
		f.retiring[infoHash] = retiringIndex{dir: dir, until: f.now().Add(RetireDelay)}
		return
	}
	f.closeRetired(infoHash, dir)
}

func (f *Follower) closeRetired(infoHash [20]byte, dir string) {
	delete(f.retiring, infoHash)
	_ = f.removeFrom(infoHash, dir)
	_ = f.opts.Store.RemoveIndexVersion(f.storeAddress, infoHashText(infoHash))
}

// closeDue closes the retiring versions whose time has come.
func (f *Follower) closeDue() {
	now := f.now()
	closed := false
	for infoHash, retired := range f.retiring {
		// A clock that was set back must not keep one open for longer.
		if left := retired.until.Sub(now); left <= 0 || left > RetireDelay {
			f.closeRetired(infoHash, retired.dir)
			closed = true
		}
	}
	if closed {
		f.syncMessages()
	}
}

// nextRetirement returns a channel that fires when a retiring version is to be
// closed, or nil. While the held version is in doubt nothing is closed, so
// there is nothing to wait for before the next check.
func (f *Follower) nextRetirement() <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.retiring) == 0 || !f.mayCleanUp() {
		return nil
	}
	now := f.now()
	next := RetireDelay
	for _, retired := range f.retiring {
		next = min(next, retired.until.Sub(now))
	}
	return f.clock.After(next)
}
