package swarm

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

const testMessage = "tr_dht_record"

type messageEvent struct {
	peer    string
	payload []byte // nil for a connection
}

func recordEvents(t *testing.T, client FollowerClient, infoHash [20]byte) chan messageEvent {
	t.Helper()
	events := make(chan messageEvent, 16)
	if err := client.HandleMessages(infoHash, testMessage, &MessageHandler{
		Connected: func(peer string) { events <- messageEvent{peer: peer} },
		Received:  func(peer string, payload []byte) { events <- messageEvent{peer: peer, payload: payload} },
	}); err != nil {
		t.Fatal(err)
	}
	return events
}

func nextEvent(t *testing.T, events chan messageEvent) messageEvent {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for an extension message event")
		return messageEvent{}
	}
}

// TestRealMessageEndToEnd sends one message each way between two real clients
// on the loopback interface. Neither has a DHT node, so the second client
// finds the first only through the hint.
func TestRealMessageEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	seederDir, fetcherDir := t.TempDir(), t.TempDir()
	// TCP reports a closed connection at once. uTP leaves it to a timeout.
	tcpOnly := func(cfg *torrent.ClientConfig) { cfg.DisableUTP = true }
	seeder, fetcher := newTestReal(t, seederDir, tcpOnly), newTestReal(t, fetcherDir, tcpOnly)
	source := filepath.Join(seederDir, "payload")
	writeFakeFile(t, source, "a.bin", fakeTestBytes(realTestPieceLength, 1))
	created, err := seeder.Create(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	seederEvents := recordEvents(t, seeder, created.InfoHash)
	fetcherEvents := recordEvents(t, fetcher, created.InfoHash)
	if _, err := seeder.SeedTorrent(ctx, created.Metadata, source); err != nil {
		t.Fatal(err)
	}
	fetcher.HintPeers(created.InfoHash, []string{realPeerAddr(t, seeder)})
	if err := fetcher.Fetch(ctx, created.InfoHash, filepath.Join(fetcherDir, "copy"), nil, nil); err != nil {
		t.Fatalf("fetch from a hinted peer: %v", err)
	}

	// Each side names the other by the address it listens on, also the side
	// that was dialled from another port.
	if peer := nextEvent(t, seederEvents); peer.payload != nil || peer.peer != realPeerAddr(t, fetcher) {
		t.Fatalf("seeder's first event = %+v, want a connection from %s", peer, realPeerAddr(t, fetcher))
	}
	if peer := nextEvent(t, fetcherEvents); peer.payload != nil || peer.peer != realPeerAddr(t, seeder) {
		t.Fatalf("fetcher's first event = %+v, want a connection to %s", peer, realPeerAddr(t, seeder))
	}
	if peers := seeder.MessagePeers(created.InfoHash, testMessage); !slices.Equal(peers, []string{realPeerAddr(t, fetcher)}) {
		t.Fatalf("seeder's message peers = %v", peers)
	}
	for _, direction := range []struct {
		from, to *Real
		events   chan messageEvent
	}{{seeder, fetcher, fetcherEvents}, {fetcher, seeder, seederEvents}} {
		payload := bytes.Repeat([]byte{0, 0xff, 'e'}, 400)
		if err := direction.from.SendMessage(created.InfoHash, testMessage, realPeerAddr(t, direction.to), payload); err != nil {
			t.Fatal(err)
		}
		got := nextEvent(t, direction.events)
		if got.peer != realPeerAddr(t, direction.from) || !bytes.Equal(got.payload, payload) {
			t.Fatalf("received %d bytes from %s", len(got.payload), got.peer)
		}
	}

	if err := seeder.SendMessage(created.InfoHash, "tr_stats", realPeerAddr(t, fetcher), nil); !errors.Is(err, ErrNoMessagePeer) {
		t.Fatalf("sending an unregistered message: %v", err)
	}
	fetcher.Close()
	for deadline := time.Now().Add(20 * time.Second); len(seeder.MessagePeers(created.InfoHash, testMessage)) != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a closed peer is still listed")
		}
	}
}

func TestFakeMessagesNeedRegistrationBeforeTheTorrentOpens(t *testing.T) {
	ctx := context.Background()
	fakeSwarm := NewFakeSwarm()
	dir := t.TempDir()
	seeder := fakeSwarm.NewClient(FakeClientConfig{DataDir: dir, Port: 1})
	source := filepath.Join(dir, "payload")
	writeFakeFile(t, source, "a.bin", fakeTestBytes(100, 1))
	created, err := seeder.Create(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	seederEvents := recordEvents(t, seeder, created.InfoHash)
	if _, err := seeder.SeedTorrent(ctx, created.Metadata, source); err != nil {
		t.Fatal(err)
	}
	fetch := func(port int, register bool) (*FakeClient, chan messageEvent) {
		dir := t.TempDir()
		client := fakeSwarm.NewClient(FakeClientConfig{DataDir: dir, Port: port})
		var events chan messageEvent
		if register {
			events = recordEvents(t, client, created.InfoHash)
		}
		if err := client.Fetch(ctx, created.InfoHash, filepath.Join(dir, "copy"), nil, nil); err != nil {
			t.Fatal(err)
		}
		return client, events
	}
	late, _ := fetch(2, false)
	recordEvents(t, late, created.InfoHash)
	if peers := seeder.MessagePeers(created.InfoHash, testMessage); len(peers) != 0 {
		t.Fatalf("a late registration connected: %v", peers)
	}
	late.Close()
	early, events := fetch(3, true)
	if got := nextEvent(t, seederEvents); got.peer != "127.0.0.1:3" {
		t.Fatalf("seeder met %q", got.peer)
	}
	if got := nextEvent(t, events); got.peer != "127.0.0.1:1" {
		t.Fatalf("fetcher met %q", got.peer)
	}
	if err := seeder.SendMessage(created.InfoHash, testMessage, "127.0.0.1:3", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if got := nextEvent(t, events); string(got.payload) != "hello" || got.peer != "127.0.0.1:1" {
		t.Fatalf("received %q from %q", got.payload, got.peer)
	}
	if err := early.Remove(created.InfoHash); err != nil {
		t.Fatal(err)
	}
	if err := seeder.SendMessage(created.InfoHash, testMessage, "127.0.0.1:3", nil); !errors.Is(err, ErrNoMessagePeer) {
		t.Fatalf("sending to a peer that left: %v", err)
	}
}

func TestMessagesUseAPeersNewestConnection(t *testing.T) {
	m := newExtensionMessages()
	infoHash := [20]byte{1}
	var newest *torrent.PeerConn
	for opened := 1; opened <= 20; opened++ {
		newest = new(torrent.PeerConn)
		m.conns[newest] = &messageConn{infoHash: infoHash, peer: "p", names: map[string]bool{testMessage: true}, opened: opened}
	}
	if found := m.supporting(infoHash, testMessage); len(found) != 1 || found["p"] != newest {
		t.Fatal("an older connection was chosen")
	}
}

// The follower needs one message's peer to be known before the other's.
func TestConnectedIsCalledInTheOrderOfRegistration(t *testing.T) {
	infoHash := [20]byte{1}
	want := []string{"c", "a", "d", "b", "e"}
	for range 20 {
		m := newExtensionMessages()
		var got []string
		message := &pp.ExtendedHandshakeMessage{M: make(map[pp.ExtensionName]pp.ExtensionNumber)}
		for i, name := range want {
			m.handle(infoHash, name, &MessageHandler{Connected: func(string) { got = append(got, name) }})
			message.M[pp.ExtensionName(name)] = pp.ExtensionNumber(i + 1)
		}
		pc := new(torrent.PeerConn)
		m.conns[pc] = &messageConn{infoHash: infoHash, peer: "p", names: make(map[string]bool)}
		if m.handshake(pc, message); !slices.Equal(got, want) {
			t.Fatalf("Connected was called for %q, want %q", got, want)
		}
	}
}
