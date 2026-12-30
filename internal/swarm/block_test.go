package swarm

import (
	"bytes"
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
)

func TestFakeRequestBlockReachesOnlyNamedPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fakeSwarm := NewFakeSwarm()
	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()
	a := fakeSwarm.NewClient(FakeClientConfig{DataDir: dirA, Port: 4311, IP: "10.0.1.1"})
	b := fakeSwarm.NewClient(FakeClientConfig{DataDir: dirB, Port: 4312, IP: "10.0.1.2"})
	c := fakeSwarm.NewClient(FakeClientConfig{DataDir: dirC, Port: 4313, IP: "10.0.1.3"})
	t.Cleanup(func() { a.Close(); b.Close(); c.Close() })

	data := fakeTestBytes(fakeTestPieceLength+123, 21)
	for _, dir := range []string{dirA, dirB, dirC} {
		writeFakeFile(t, filepath.Join(dir, "payload"), "data.bin", data)
	}
	seeded, err := a.Seed(ctx, filepath.Join(dirA, "payload"), fakeTestPieceLength)
	if err != nil {
		t.Fatalf("seed a: %v", err)
	}
	if _, err := b.Seed(ctx, filepath.Join(dirB, "payload"), fakeTestPieceLength); err != nil {
		t.Fatalf("seed b: %v", err)
	}
	if _, err := c.Seed(ctx, filepath.Join(dirC, "payload"), fakeTestPieceLength); err != nil {
		t.Fatalf("seed c: %v", err)
	}

	block, err := b.RequestBlock(ctx, seeded.InfoHash, "10.0.1.1:4311", 1, 0, 123)
	if err != nil {
		t.Fatalf("honest request: %v", err)
	}
	want := data[fakeTestPieceLength:]
	if !bytes.Equal(block, want) {
		t.Fatal("honest peer returned the wrong bytes")
	}
	if got := len(a.BlockRequests()); got != 1 {
		t.Fatalf("named peer received %d requests, want 1", got)
	}
	if got := len(b.BlockRequests()); got != 0 {
		t.Fatalf("requester received %d requests, want 0", got)
	}
	if got := len(c.BlockRequests()); got != 0 {
		t.Fatalf("unrelated peer received %d requests, want 0", got)
	}

	a.SetBlockBehavior(FakeBlockWrongBytes)
	block, err = b.RequestBlock(ctx, seeded.InfoHash, "10.0.1.1:4311", 1, 0, 123)
	if err != nil {
		t.Fatalf("wrong-bytes request: %v", err)
	}
	if bytes.Equal(block, want) {
		t.Fatal("wrong-bytes peer returned the honest bytes")
	}
	if len(block) != len(want) {
		t.Fatalf("wrong-bytes length = %d, want %d", len(block), len(want))
	}

	a.SetBlockBehavior(FakeBlockSilent)
	if _, err := b.RequestBlock(ctx, seeded.InfoHash, "10.0.1.1:4311", 1, 0, 123); !errors.Is(err, ErrNoBlockAnswer) {
		t.Fatalf("silent error = %v, want ErrNoBlockAnswer", err)
	}

	a.SetBlockBehavior(FakeBlockMissingPiece)
	if _, err := b.RequestBlock(ctx, seeded.InfoHash, "10.0.1.1:4311", 1, 0, 123); !errors.Is(err, ErrPeerLacksPiece) {
		t.Fatalf("missing-piece error = %v, want ErrPeerLacksPiece", err)
	}

	if _, err := b.RequestBlock(ctx, seeded.InfoHash, "10.0.1.1:4311", 0, fakeTestPieceLength-1, 2); !errors.Is(err, ErrInvalidBlock) {
		t.Fatalf("out-of-range error = %v, want ErrInvalidBlock", err)
	}
}

func TestRealRequestBlockFromOnePeer(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := newTestReal(t, dirA, nil)
	b := newTestReal(t, dirB, nil)

	data := fakeTestBytes(realTestPieceLength*2+321, 22)
	writeFakeFile(t, filepath.Join(dirA, "payload"), "data.bin", data)
	writeFakeFile(t, filepath.Join(dirB, "payload"), "data.bin", data)
	seededA, err := a.Seed(ctx, filepath.Join(dirA, "payload"), realTestPieceLength)
	if err != nil {
		t.Fatalf("seed a: %v", err)
	}
	seededB, err := b.Seed(ctx, filepath.Join(dirB, "payload"), realTestPieceLength)
	if err != nil {
		t.Fatalf("seed b: %v", err)
	}
	if seededA.InfoHash != seededB.InfoHash {
		t.Fatalf("info hashes differ: %x != %x", seededA.InfoHash, seededB.InfoHash)
	}

	peer := realPeerAddr(t, a)
	block, err := b.RequestBlock(ctx, seededA.InfoHash, peer, 1, 100, 321)
	if err != nil {
		t.Fatalf("request block: %v", err)
	}
	start := realTestPieceLength + 100
	want := data[start : start+321]
	if !bytes.Equal(block, want) {
		t.Fatal("requested block differs from the seeded bytes")
	}

	if _, err := b.RequestBlock(ctx, seededA.InfoHash, peer, 3, 0, 1); !errors.Is(err, ErrInvalidBlock) {
		t.Fatalf("out-of-range error = %v, want ErrInvalidBlock", err)
	}
}

// The archive's last check depends on this: a peer that is connected when the
// torrent stops, or connects later, gets nothing until it is resumed.
func TestRealStoppedTorrentAnswersNoAudit(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()
	holderDir, askerDir := t.TempDir(), t.TempDir()
	holder, asker := newTestReal(t, holderDir, nil), newTestReal(t, askerDir, nil)
	folder := filepath.Join(holderDir, "payload")
	writeFakeFile(t, folder, "data.bin", fakeTestBytes(realTestPieceLength*2+321, 24))
	torrent, err := holder.Seed(ctx, folder, realTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	peer := realPeerAddr(t, holder)
	ask := func(wait time.Duration) error {
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		_, err := asker.RequestBlock(ctx, torrent.InfoHash, peer, 0, 0, 100)
		return err
	}
	writeFakeFile(t, filepath.Join(askerDir, "payload"), "data.bin", fakeTestBytes(realTestPieceLength*2+321, 24))
	if _, err := asker.Seed(ctx, filepath.Join(askerDir, "payload"), realTestPieceLength); err != nil {
		t.Fatal(err)
	}
	if err := ask(20 * time.Second); err != nil {
		t.Fatalf("before the stop: %v", err)
	}

	// A connection that stays open, as a downloader's does.
	tr, err := holder.torrentFor(torrent.InfoHash)
	if err != nil {
		t.Fatal(err)
	}
	addRealPeer(t, asker, torrent.InfoHash, peer)
	for len(tr.PeerConns()) == 0 {
		if ctx.Err() != nil {
			t.Fatal("no connection to close")
		}
		time.Sleep(10 * time.Millisecond)
	}
	open := tr.PeerConns()[0]
	if err := holder.StopSeeding(torrent.InfoHash); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(tr.PeerConns(), open) {
		t.Error("the stop left a connection open")
	}
	if err := ask(3 * time.Second); err == nil {
		t.Error("a stopped torrent answered an audit")
	}
	if _, err := holder.ResumeSeeding(ctx, torrent.Metadata, folder); err != nil {
		t.Fatal(err)
	}
	if err := ask(20 * time.Second); err != nil {
		t.Errorf("after the resume: %v", err)
	}
}

func TestRequestBlockRecognisesItself(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()
	dir := t.TempDir()
	writeFakeFile(t, filepath.Join(dir, "payload"), "data.bin", fakeTestBytes(100, 1))
	real := newTestReal(t, dir, nil)
	fake := NewFakeSwarm().NewClient(FakeClientConfig{DataDir: dir, Port: 7000, IP: "45.33.1.1"})
	for address, client := range map[string]Client{realPeerAddr(t, real): real, "45.33.1.1:7000": fake} {
		torrent, err := client.Seed(ctx, filepath.Join(dir, "payload"), 64)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.RequestBlock(ctx, torrent.InfoHash, address, 0, 0, 64); !errors.Is(err, ErrOwnAddress) {
			t.Errorf("%T asked itself: %v, want ErrOwnAddress", client, err)
		}
	}
}

func TestRealClaimsAll(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()
	holderDir := t.TempDir()
	holder, asker := newTestReal(t, holderDir, nil), newTestReal(t, t.TempDir(), nil)
	writeFakeFile(t, filepath.Join(holderDir, "payload"), "data.bin", fakeTestBytes(realTestPieceLength*2+321, 23))
	seeded, err := holder.Seed(ctx, filepath.Join(holderDir, "payload"), realTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	// The asking client does not have the torrent open.
	peer := realPeerAddr(t, holder)
	if all, err := asker.ClaimsAll(ctx, seeded.InfoHash, peer, 3); err != nil || !all {
		t.Errorf("a holder: %v, %v", all, err)
	}
	if all, err := holder.ClaimsAll(ctx, seeded.InfoHash, peer, 3); err != nil || all {
		t.Errorf("this client itself: %v, %v, want no claim", all, err)
	}
	if all, err := asker.ClaimsAll(ctx, [20]byte{1}, peer, 3); err == nil || all {
		t.Errorf("a peer without the torrent: %v, %v", all, err)
	}
}

// A client that is offline must not take silence for a swarm without peers.
func TestRealFindPeersNeedsAnAnswer(t *testing.T) {
	t.Parallel()
	ctx, cancel := testContext(t)
	defer cancel()
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	client := newTestReal(t, t.TempDir(), func(cfg *torrent.ClientConfig) {
		cfg.DhtStartingNodes = func(string) dht.StartingNodesGetter {
			return func() ([]dht.Addr, error) { return []dht.Addr{dht.NewAddr(silent.LocalAddr())}, nil }
		}
	})
	if peers, err := client.FindPeers(ctx, [20]byte{1}); !errors.Is(err, ErrNoDHTAnswer) {
		t.Errorf("FindPeers = %v, %v, want ErrNoDHTAnswer", peers, err)
	}
}
