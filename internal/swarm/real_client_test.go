package swarm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	peer_store "github.com/anacrolix/dht/v2/peer-store"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
	"github.com/anacrolix/torrent/storage"
)

const realTestPieceLength = 64 << 10

func newTestReal(t *testing.T, dataDir string, tune func(*torrent.ClientConfig)) *Real {
	t.Helper()
	real, err := newRealClient(Config{DataDir: dataDir}, func(cfg *torrent.ClientConfig) {
		cfg.ListenHost = torrent.LoopbackListenHost
		cfg.ListenPort = 0
		cfg.NoDefaultPortForwarding = true
		cfg.DisableTrackers = true
		cfg.DisablePEX = true
		cfg.DisableIPv6 = true
		cfg.DhtStartingNodes = func(string) dht.StartingNodesGetter {
			return func() ([]dht.Addr, error) { return nil, nil }
		}
		if tune != nil {
			tune(cfg)
		}
	})
	if err != nil {
		t.Fatalf("starting real client: %v", err)
	}
	t.Cleanup(real.Close)
	return real
}

func realPeerAddr(t *testing.T, real *Real) string {
	t.Helper()
	for _, addr := range real.torrent.ListenAddrs() {
		if addr != nil {
			return addr.String()
		}
	}
	t.Fatal("real client has no listen address")
	return ""
}

func addRealPeer(t *testing.T, real *Real, infoHash [20]byte, address string) {
	t.Helper()
	tr, ok := real.torrent.Torrent(metainfo.Hash(infoHash))
	if !ok {
		t.Fatalf("torrent %x is not in the client", infoHash)
	}
	addr, err := net.ResolveTCPAddr("tcp", address)
	if err != nil {
		t.Fatalf("resolving peer address %q: %v", address, err)
	}
	tr.AddPeers([]torrent.PeerInfo{{Addr: addr, Trusted: true}})
}

// fetchReal runs Fetch and adds the seeder as a peer as soon as the torrent
// exists. The production interface finds peers through the DHT; the loopback
// tests do not need a DHT just to move bytes.
func fetchReal(t *testing.T, ctx context.Context, real *Real, infoHash [20]byte, dir string, files []string, seeder *Real) error {
	t.Helper()
	result := make(chan error, 1)
	go func() {
		result <- real.Fetch(ctx, infoHash, dir, files, nil)
	}()
	if seeder != nil {
		address := realPeerAddr(t, seeder)
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, ok := real.torrent.Torrent(metainfo.Hash(infoHash)); ok {
				addRealPeer(t, real, infoHash, address)
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for the fetching client to add the torrent")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	select {
	case err := <-result:
		return err
	case <-time.After(45 * time.Second):
		t.Fatal("timed out waiting for Fetch")
		return nil
	}
}

// TestWaitForFilesWaitsForFinalPath covers the .part promotion race: a
// completed piece can report its full byte count before anacrolix renames the
// part file to its final name. Fetch must not return while a caller that opens
// the final path would still find nothing.
func TestWaitForFilesWaitsForFinalPath(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dataDir := t.TempDir()
	real := newTestReal(t, dataDir, nil)
	source := filepath.Join(dataDir, "payload")
	destination := filepath.Join(dataDir, "incoming")
	data := fakeTestBytes(realTestPieceLength, 1)
	writeFakeFile(t, source, "a.bin", data)
	seeded, err := real.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	tr, ok := real.torrent.Torrent(metainfo.Hash(seeded.InfoHash))
	if !ok {
		t.Fatal("seeded torrent is not in the client")
	}
	files := tr.Files()
	if len(files) != 1 {
		t.Fatalf("seeded files = %d, want 1", len(files))
	}

	var last FetchProgress
	result := make(chan error, 1)
	go func() {
		result <- waitForFiles(ctx, destination, files, func(p FetchProgress) { last = p })
	}()
	select {
	case err := <-result:
		t.Fatalf("waitForFiles returned before the final file existed: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	writeFakeFile(t, destination, "a.bin", data)
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("waitForFiles after the final file appeared: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waitForFiles did not return after the final file appeared")
	}
	if want := int64(len(data)); last.BytesCompleted != want || last.BytesTotal != want {
		t.Fatalf("last progress = %+v, want %d of %d", last, want, want)
	}
}

func TestRealCreateUsesV1AndTheRequestedPieceSize(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dataDir := t.TempDir()
	real := newTestReal(t, dataDir, nil)
	source := filepath.Join(dataDir, "payload")
	writeFakeFile(t, source, "a.bin", fakeTestBytes(1000, 1))

	created, err := real.Create(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	info, err := parseMetadata(created.Metadata)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if info.PieceLength != realTestPieceLength {
		t.Fatalf("piece length = %d, want %d", info.PieceLength, realTestPieceLength)
	}
	mi, err := metainfo.Load(bytes.NewReader(created.Metadata))
	if err != nil {
		t.Fatal(err)
	}
	if mi.Announce != "" || len(mi.UrlList) != 0 {
		t.Fatalf("torrent has announce %q or web seeds %v", mi.Announce, mi.UrlList)
	}
	if info.Private != nil {
		t.Fatal("torrent is private")
	}
	if got := mi.HashInfoBytes(); [20]byte(got) != created.InfoHash {
		t.Fatalf("info hash = %x, metadata hash = %x", created.InfoHash, got)
	}
	again, err := real.Create(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("second create: %v", err)
	}
	if again.InfoHash != created.InfoHash || !bytes.Equal(again.Metadata, created.Metadata) {
		t.Fatal("creating the same directory twice gave different metadata")
	}

	withDefault, err := real.Create(ctx, source, 0)
	if err != nil {
		t.Fatalf("create with default piece size: %v", err)
	}
	defaultInfo, err := parseMetadata(withDefault.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	if defaultInfo.PieceLength != DefaultPieceLength {
		t.Fatalf("default piece length = %d, want %d", defaultInfo.PieceLength, DefaultPieceLength)
	}
}

func TestRealSeedFetchAndPeers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := newTestReal(t, dirA, nil)
	b := newTestReal(t, dirB, nil)
	source := filepath.Join(dirA, "payload")
	destination := filepath.Join(dirB, "incoming")

	files := map[string][]byte{
		"a.bin":     fakeTestBytes(realTestPieceLength, 1),
		"sub/b.bin": fakeTestBytes(30000, 2),
		"empty":     {},
	}
	for name, data := range files {
		writeFakeFile(t, source, name, data)
	}
	seeded, err := a.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := fetchReal(t, ctx, b, seeded.InfoHash, destination, nil, a); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(destination, filepath.FromSlash(name)))
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s does not match the seeded bytes", name)
		}
	}
	if failed, err := a.Verify(ctx, seeded.InfoHash); err != nil || len(failed) != 0 {
		t.Fatalf("seed verify = %v, %v", failed, err)
	}
	if failed, err := b.Verify(ctx, seeded.InfoHash); err != nil || len(failed) != 0 {
		t.Fatalf("fetched verify = %v, %v", failed, err)
	}

	peers, err := b.Peers(seeded.InfoHash)
	if err != nil {
		t.Fatalf("peers: %v", err)
	}
	if len(peers) != 1 || !peers[0].ClaimsAll {
		t.Fatalf("peers = %+v, want one full-claim peer", peers)
	}
	if host, _, err := net.SplitHostPort(peers[0].Address); err != nil || host != "127.0.0.1" {
		t.Fatalf("peer address = %q, want a loopback address", peers[0].Address)
	}
	peers, err = a.Peers(seeded.InfoHash)
	if err != nil {
		t.Fatalf("seed peers: %v", err)
	}
	if len(peers) != 1 || !peers[0].ClaimsAll {
		t.Fatalf("seed peers = %+v, want one full-claim peer", peers)
	}
	if host, _, err := net.SplitHostPort(peers[0].Address); err != nil || host != "127.0.0.1" {
		t.Fatalf("seed peer address = %q, want a loopback address", peers[0].Address)
	}

	path := filepath.Join(destination, "a.bin")
	if err := b.StopSeeding(seeded.InfoHash); err != nil {
		t.Fatalf("stop seeding: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stop seeding removed the files: %v", err)
	}
	if err := b.Remove(seeded.InfoHash); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("remove left the data file behind: %v", err)
	}
}

// Peers can only report whether a peer claims every piece once the torrent has
// its metadata. Before then, the piece count is unknown, and asking the
// torrent for it panics. A connected have-all peer on an info-hash-only torrent must come
// back without claiming all pieces.
func TestRealPeersBeforeMetadata(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dirA := t.TempDir()
	// Without the extension protocol, the seeder never offers metadata, so the
	// torrent stays info-hash-only while the peer connection is up. Fast stays
	// on, so the seeder announces every piece.
	seeder := newTestReal(t, dirA, func(cfg *torrent.ClientConfig) {
		cfg.Extensions = pp.NewPeerExtensionBytes(pp.ExtensionBitDht, pp.ExtensionBitFast)
	})
	client := newTestReal(t, t.TempDir(), nil)
	source := filepath.Join(dirA, "payload")
	writeFakeFile(t, source, "a.bin", fakeTestBytes(realTestPieceLength, 3))
	seeded, err := seeder.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	tr, _ := client.torrent.AddTorrentOpt(torrent.AddTorrentOpts{
		InfoHash:         metainfo.Hash(seeded.InfoHash),
		DeferStorageOpen: true,
	})
	defer tr.Drop()
	addRealPeer(t, client, seeded.InfoHash, realPeerAddr(t, seeder))
	deadline := time.Now().Add(15 * time.Second)
	for {
		if tr.Info() != nil {
			t.Fatal("metadata arrived before Peers was called")
		}
		if len(tr.PeerConns()) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for a connected peer without metadata")
		}
		time.Sleep(5 * time.Millisecond)
	}

	peers, err := client.Peers(seeded.InfoHash)
	if err != nil {
		t.Fatalf("peers: %v", err)
	}
	if len(peers) != 1 || peers[0].ClaimsAll {
		t.Fatalf("peers = %+v, want one peer that does not claim all pieces", peers)
	}
	if host, _, err := net.SplitHostPort(peers[0].Address); err != nil || host != "127.0.0.1" {
		t.Fatalf("peer address = %q, want a loopback address", peers[0].Address)
	}
}

// Small files share one piece in an index torrent. Each must count only its
// own bytes, or it never becomes ready and Fetch never returns.
func TestRealFetchCountsOnlyEachFilesBytes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := newTestReal(t, dirA, nil)
	b := newTestReal(t, dirB, nil)
	source := filepath.Join(dirA, "payload")
	destination := filepath.Join(dirB, "incoming")
	writeFakeFile(t, source, "a.bin", fakeTestBytes(1000, 1))
	writeFakeFile(t, source, "b.bin", fakeTestBytes(30000, 2))
	seeded, err := a.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := fetchReal(t, ctx, b, seeded.InfoHash, destination, nil, a); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	// The torrent is complete now, so a second Fetch only reports progress.
	var last FetchProgress
	if err := b.Fetch(ctx, seeded.InfoHash, destination, nil, func(p FetchProgress) { last = p }); err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if last.BytesCompleted != 31000 || last.BytesTotal != 31000 {
		t.Fatalf("progress = %+v, want 31000 of 31000", last)
	}
}

func TestRealPartialFetch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := newTestReal(t, dirA, nil)
	b := newTestReal(t, dirB, nil)
	source := filepath.Join(dirA, "payload")
	destination := filepath.Join(dirB, "incoming")
	for name, seed := range map[string]byte{"a.bin": 1, "b.bin": 2, "c.bin": 3} {
		writeFakeFile(t, source, name, fakeTestBytes(realTestPieceLength, seed))
	}
	seeded, err := a.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := fetchReal(t, ctx, b, seeded.InfoHash, destination, []string{"b.bin"}, a); err != nil {
		t.Fatalf("partial fetch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destination, "b.bin")); err != nil {
		t.Fatalf("b.bin was not fetched: %v", err)
	}
	for _, name := range []string{"a.bin", "c.bin"} {
		if _, err := os.Stat(filepath.Join(destination, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was written by a partial fetch", name)
		}
	}
	peers, err := b.Peers(seeded.InfoHash)
	if len(peers) != 1 || !peers[0].ClaimsAll {
		t.Fatalf("peers = %+v, %v; want one full-claim peer", peers, err)
	}
	if host, _, err := net.SplitHostPort(peers[0].Address); err != nil || host != "127.0.0.1" {
		t.Fatalf("peer address = %q, want a loopback address", peers[0].Address)
	}
	failed, err := b.Verify(ctx, seeded.InfoHash)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(failed) != 2 || failed[0] != 0 || failed[1] != 2 {
		t.Fatalf("failed = %v, want [0 2]", failed)
	}
}

func TestRealVerifyFindsAndRepairsCorruption(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := newTestReal(t, dirA, nil)
	b := newTestReal(t, dirB, nil)
	source := filepath.Join(dirA, "payload")
	destination := filepath.Join(dirB, "incoming")
	data := fakeTestBytes(realTestPieceLength, 9)
	writeFakeFile(t, source, "a.bin", data)
	seeded, err := a.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := fetchReal(t, ctx, b, seeded.InfoHash, destination, nil, a); err != nil {
		t.Fatalf("fetch: %v", err)
	}

	path := filepath.Join(destination, "a.bin")
	corrupt := append([]byte(nil), data...)
	corrupt[123] ^= 0xff
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	failed, err := b.Verify(ctx, seeded.InfoHash)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(failed) != 1 || failed[0] != 0 {
		t.Fatalf("failed = %v, want [0]", failed)
	}
	if err := fetchReal(t, ctx, b, seeded.InfoHash, destination, nil, a); err != nil {
		t.Fatalf("repair fetch: %v", err)
	}
	failed, err = b.Verify(ctx, seeded.InfoHash)
	if err != nil || len(failed) != 0 {
		t.Fatalf("verify after repair = %v, %v", failed, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("repair did not restore the seeded bytes")
	}
}

// TestRealRepairsAHeldFolderInPlace covers the follower's repair: a check finds
// the bad piece, the torrent is closed, and a new Fetch into the same folder
// downloads that piece only. The library leaves finished files read-only.
func TestRealRepairsAHeldFolderInPlace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sourceRoot, dataDir := t.TempDir(), t.TempDir()
	seeder, client := newTestReal(t, sourceRoot, nil), newTestReal(t, dataDir, nil)
	source, dir := filepath.Join(sourceRoot, "payload"), filepath.Join(dataDir, "held")
	data := fakeTestBytes(4*realTestPieceLength, 1)
	writeFakeFile(t, source, "a.bin", data)
	writeFakeFile(t, source, "d/b.bin", fakeTestBytes(2*realTestPieceLength, 2))
	seeded, err := seeder.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	if err := fetchReal(t, ctx, client, seeded.InfoHash, dir, nil, seeder); err != nil {
		t.Fatal(err)
	}
	// As the follower does. A torrent that has just downloaded still wants every
	// piece, so it could replace the bad one before it is closed.
	if err := client.Release(seeded.InfoHash, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ResumeSeeding(ctx, seeded.Metadata, dir); err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(dir, "a.bin")
	bad := bytes.Clone(data)
	bad[realTestPieceLength] ^= 0xff
	if err := errors.Join(os.Chmod(file, 0o600), os.WriteFile(file, bad, 0o600), os.Chmod(file, 0o400)); err != nil {
		t.Fatal(err)
	}
	if failed, err := client.Verify(ctx, seeded.InfoHash); err != nil || len(failed) != 1 || failed[0] != 1 {
		t.Fatalf("Verify = %v, %v, want piece 1", failed, err)
	}
	if err := client.Release(seeded.InfoHash, dir); err != nil {
		t.Fatal(err)
	}
	if err := fetchReal(t, ctx, client, seeded.InfoHash, dir, nil, seeder); err != nil {
		t.Fatal(err)
	}
	tr, _ := client.torrent.Torrent(metainfo.Hash(seeded.InfoHash))
	stats := tr.Stats()
	if got := stats.BytesReadUsefulData.Int64(); got != realTestPieceLength {
		t.Errorf("the repair read %d bytes, want one piece of %d", got, realTestPieceLength)
	}
	if failed, err := client.Verify(ctx, seeded.InfoHash); err != nil || len(failed) != 0 {
		t.Fatalf("Verify after the repair = %v, %v", failed, err)
	}
	if err := client.Release(seeded.InfoHash, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ResumeSeeding(ctx, seeded.Metadata, dir); err != nil {
		t.Fatalf("ResumeSeeding: %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, data) {
		t.Errorf("the file was not restored: %v", err)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	for range 20 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		listener.Close()
		packet, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		packet.Close()
		return port
	}
	t.Fatal("could not find a free TCP/UDP port")
	return 0
}

func TestRealClientUsesOnePortForBitTorrentAndDHT(t *testing.T) {
	port := freePort(t)
	real, err := newRealClient(Config{DataDir: t.TempDir(), Port: port}, func(cfg *torrent.ClientConfig) {
		cfg.ListenHost = torrent.LoopbackListenHost
		cfg.NoDefaultPortForwarding = true
		cfg.DisableTrackers = true
		cfg.DisablePEX = true
		cfg.DisableIPv6 = true
		cfg.DhtStartingNodes = func(string) dht.StartingNodesGetter {
			return func() ([]dht.Addr, error) { return nil, nil }
		}
	})
	if err != nil {
		t.Fatalf("starting client: %v", err)
	}
	t.Cleanup(real.Close)

	if got := real.torrent.LocalPort(); got != port {
		t.Fatalf("BitTorrent port = %d, want %d", got, port)
	}
	servers := real.torrent.DhtServers()
	if len(servers) == 0 {
		t.Fatal("DHT did not start")
	}
	for _, server := range servers {
		udp, ok := server.Addr().(*net.UDPAddr)
		if !ok {
			t.Fatalf("DHT address %T is not UDP", server.Addr())
		}
		if udp.Port != port {
			t.Fatalf("DHT port = %d, want %d", udp.Port, port)
		}
	}
}

func TestRealFindPeersAndAnnounce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// The DHT send limiter is process-wide and drops a reply when it has no
	// token, for example just after another test. Wait for a token instead.
	bootstrap, err := dht.NewServer(&dht.ServerConfig{
		Conn:        conn,
		NoSecurity:  true,
		WaitToReply: true,
		PeerStore:   &peer_store.InMemory{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bootstrap.Close)

	tune := func(cfg *torrent.ClientConfig) {
		cfg.ConfigureAnacrolixDhtServer = func(serverConfig *dht.ServerConfig) {
			serverConfig.NoSecurity = true
			serverConfig.WaitToReply = true
		}
		cfg.DhtStartingNodes = func(string) dht.StartingNodesGetter {
			return func() ([]dht.Addr, error) {
				return []dht.Addr{dht.NewAddr(bootstrap.Addr())}, nil
			}
		}
	}
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := newTestReal(t, dirA, tune)
	b := newTestReal(t, dirB, tune)
	source := filepath.Join(dirA, "payload")
	writeFakeFile(t, source, "a.bin", fakeTestBytes(1000, 3))
	seeded, err := a.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	announceUntilFound(t, a, b, seeded.InfoHash)
	announceUntilFound(t, b, a, seeded.InfoHash)
}

// announceUntilFound announces infoHash from one client until the other finds
// it. A busy machine can lose any datagram, so each round announces again: one
// lost announce would otherwise never be found, however long the finder looks.
func announceUntilFound(t *testing.T, announcer, finder *Real, infoHash [20]byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	want := fmt.Sprintf("127.0.0.1:%d", announcer.torrent.LocalPort())
	for {
		if err := announcer.Announce(ctx, infoHash); err != nil {
			t.Fatalf("announce %s: %v", want, err)
		}
		addresses, err := finder.FindPeers(ctx, infoHash)
		if err != nil && !errors.Is(err, ErrNoDHTAnswer) {
			t.Fatalf("find peers, looking for %s: %v", want, err)
		}
		if slices.Contains(addresses, want) {
			return
		}
		t.Logf("%s not found yet: addresses %v, error %v", want, addresses, err)
		time.Sleep(100 * time.Millisecond)
	}
}

func newRawSeeder(t *testing.T, dir string, metadata []byte, payload []byte) (*torrent.Client, [20]byte) {
	t.Helper()
	infoBytes, err := metadataInfoBytes(metadata)
	if err != nil {
		t.Fatal(err)
	}
	mi, err := metainfo.Load(bytes.NewReader(metadata))
	if err != nil {
		t.Fatal(err)
	}
	ih := mi.HashInfoBytes()
	var infoHash [20]byte
	copy(infoHash[:], ih[:])

	storageDir := filepath.Join(dir, "storage")
	if err := os.MkdirAll(storageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storageDir, "payload.bin"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	torrentStorage := storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir: storageDir,
		FilePathMaker: func(storage.FilePathMakerOpts) string {
			return "payload.bin"
		},
	})
	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenHost = torrent.LoopbackListenHost
	cfg.ListenPort = 0
	cfg.NoDHT = true
	cfg.DisableTrackers = true
	cfg.NoDefaultPortForwarding = true
	cfg.DisablePEX = true
	cfg.DisableIPv6 = true
	cfg.DataDir = storageDir
	cfg.DefaultStorage = torrentStorage
	cfg.Seed = true
	client, err := torrent.NewClient(cfg)
	if err != nil {
		t.Fatalf("starting raw seeder: %v", err)
	}
	t.Cleanup(func() {
		client.Close()
		torrentStorage.Close()
	})
	tr, _ := client.AddTorrentOpt(torrent.AddTorrentOpts{
		InfoHash:  metainfo.Hash(infoHash),
		InfoBytes: infoBytes,
		Storage:   torrentStorage,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := tr.VerifyDataContext(ctx); err != nil {
		t.Fatalf("verifying raw seeder: %v", err)
	}
	for !tr.Complete().Bool() {
		select {
		case <-ctx.Done():
			t.Fatal("raw seeder did not complete")
		case <-time.After(10 * time.Millisecond):
		}
	}
	tr.AllowDataUpload()
	return client, infoHash
}

func TestRealFetchDiscoversPeerThroughDHT(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// The DHT send limiter is process-wide, so with other tests running a
	// loopback reply can be dropped and a lookup waits for a retry that the
	// test's short deadline never reaches. Wait for a token instead.
	bootstrap, err := dht.NewServer(&dht.ServerConfig{
		Conn:        conn,
		NoSecurity:  true,
		WaitToReply: true,
		PeerStore:   &peer_store.InMemory{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bootstrap.Close)
	tune := func(cfg *torrent.ClientConfig) {
		cfg.ConfigureAnacrolixDhtServer = func(serverConfig *dht.ServerConfig) {
			serverConfig.NoSecurity = true
			serverConfig.WaitToReply = true
		}
		cfg.DhtStartingNodes = func(string) dht.StartingNodesGetter {
			return func() ([]dht.Addr, error) {
				return []dht.Addr{dht.NewAddr(bootstrap.Addr())}, nil
			}
		}
	}
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := newTestReal(t, dirA, tune)
	b := newTestReal(t, dirB, tune)
	source := filepath.Join(dirA, "payload")
	destination := filepath.Join(dirB, "incoming")
	data := fakeTestBytes(1000, 6)
	writeFakeFile(t, source, "a.bin", data)
	seeded, err := a.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := a.Announce(ctx, seeded.InfoHash); err != nil {
		t.Fatalf("announce: %v", err)
	}
	wantA := fmt.Sprintf("127.0.0.1:%d", a.torrent.LocalPort())
	deadline := time.Now().Add(45 * time.Second)
	for {
		addresses, err := b.FindPeers(ctx, seeded.InfoHash)
		if err != nil {
			t.Fatalf("find peers: %v", err)
		}
		found := false
		for _, address := range addresses {
			if address == wantA {
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the DHT never returned the seed at %s", wantA)
		}
		if err := a.Announce(ctx, seeded.InfoHash); err != nil {
			t.Fatalf("announce: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := b.Fetch(ctx, seeded.InfoHash, destination, nil, nil); err != nil {
		t.Fatalf("fetch through the DHT: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(destination, "a.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("fetched bytes differ from the seeded bytes")
	}
}

func TestRealRefusesHostilePathsBeforeWriting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, test := range []struct {
		name string
		path []string
	}{
		{name: "parent", path: []string{"..", "escape.txt"}},
		{name: "nested parent", path: []string{"sub", "..", "escape.txt"}},
		{name: "absolute", path: []string{"/tmp/trumpet-escape.txt"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := []byte("hostile")
			metadata := hostileMetadata(t, test.path, payload)
			raw, infoHash := newRawSeeder(t, t.TempDir(), metadata, payload)
			rawAddress := raw.ListenAddrs()[0].String()

			dataDir := t.TempDir()
			real := newTestReal(t, dataDir, nil)
			destination := filepath.Join(dataDir, "incoming")
			result := make(chan error, 1)
			go func() {
				result <- real.Fetch(ctx, infoHash, destination, nil, nil)
			}()
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, ok := real.torrent.Torrent(metainfo.Hash(infoHash)); ok {
					addRealPeer(t, real, infoHash, rawAddress)
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("timed out waiting for the hostile torrent to be added")
				}
				time.Sleep(5 * time.Millisecond)
			}
			select {
			case err := <-result:
				if !errors.Is(err, ErrUnsafePath) {
					t.Fatalf("fetch error = %v, want ErrUnsafePath", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("timed out waiting for hostile fetch")
			}
			if _, err := os.Stat(filepath.Join(dataDir, "escape.txt")); !os.IsNotExist(err) {
				t.Fatal("hostile torrent wrote outside its destination")
			}
			if _, err := os.Stat(filepath.Join(destination, "escape.txt")); !os.IsNotExist(err) {
				t.Fatal("hostile torrent wrote a file in its destination")
			}
		})
	}
}

func TestRealStorageDoesNotRecreateTheDataDirectory(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	real := newTestReal(t, dataDir, nil)
	info := &metainfo.Info{
		Name:        "payload",
		PieceLength: realTestPieceLength,
		Pieces:      make([]byte, metainfo.HashSize),
		Files:       []metainfo.FileInfo{{Path: []string{"file"}, Length: 4}},
	}
	target := filepath.Join(dataDir, "incoming")
	opened, err := real.newStorage(target).OpenTorrent(context.Background(), info, metainfo.Hash{1})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if err := os.RemoveAll(dataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Piece(info.Piece(0)).WriteAt([]byte("data"), 0); err == nil {
		t.Fatal("a block was written without a data directory")
	}
	if _, err := real.newStorage(target).OpenTorrent(context.Background(), info, metainfo.Hash{1}); err == nil {
		t.Fatal("storage was opened without a data directory")
	}
	if _, err := os.Lstat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("the data directory was recreated: %v", err)
	}
}

// TestRealResumeMoveAndSeed is what follow does with a dataset: a cut download
// goes on from its .part files, and the finished folder is moved and seeded
// from its new place without being read again.
func TestRealResumeMoveAndSeed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sourceRoot, dataDir := t.TempDir(), t.TempDir()
	seeder := newTestReal(t, sourceRoot, nil)
	source := filepath.Join(sourceRoot, "payload")
	writeFakeFile(t, source, "a.bin", fakeTestBytes(3*realTestPieceLength+100, 1))
	writeFakeFile(t, source, "d/b.bin", fakeTestBytes(2*realTestPieceLength, 2))
	seeded, err := seeder.Seed(ctx, source, realTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}

	partial, final := filepath.Join(dataDir, "partial"), filepath.Join(dataDir, "final")
	first := newTestReal(t, dataDir, nil)
	if err := fetchReal(t, ctx, first, seeded.InfoHash, partial, []string{"a.bin"}, seeder); err != nil {
		t.Fatal(err)
	}
	if err := first.Release(seeded.InfoHash, partial); err != nil {
		t.Fatal(err)
	}
	first.Close()

	second := newTestReal(t, dataDir, nil)
	if err := fetchReal(t, ctx, second, seeded.InfoHash, partial, nil, seeder); err != nil {
		t.Fatal(err)
	}
	tr, _ := second.torrent.Torrent(metainfo.Hash(seeded.InfoHash))
	stats := tr.Stats()
	if got, limit := stats.BytesReadUsefulData.Int64(), int64(3*realTestPieceLength); got == 0 || got > limit {
		t.Errorf("the resumed download read %d bytes, want at most %d", got, limit)
	}
	if bad, err := second.Verify(ctx, seeded.InfoHash); err != nil || len(bad) != 0 {
		t.Fatalf("Verify = %v, %v", bad, err)
	}
	if err := second.Release(seeded.InfoHash, partial); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(partial, final); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ResumeSeeding(ctx, seeded.Metadata, final); err != nil {
		t.Fatalf("ResumeSeeding: %v", err)
	}
	seeder.Close()

	third := newTestReal(t, t.TempDir(), nil)
	if err := fetchReal(t, ctx, third, seeded.InfoHash, filepath.Join(third.dataDir, "copy"), nil, second); err != nil {
		t.Fatalf("fetching from the resumed holder: %v", err)
	}

	// Damage that keeps the size is not seen, which shows nothing was read. The
	// client that already seeds the folder does see a file that has gone.
	file, aside := filepath.Join(final, "a.bin"), filepath.Join(dataDir, "aside")
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Rename(file, aside), os.WriteFile(file, make([]byte, len(good)), 0o600)); err != nil {
		t.Fatal(err)
	}
	fourth := newTestReal(t, dataDir, nil)
	if _, err := fourth.ResumeSeeding(ctx, seeded.Metadata, final); err != nil {
		t.Errorf("ResumeSeeding read the files: %v", err)
	}
	if err := fourth.Release(seeded.InfoHash, final); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ResumeSeeding(ctx, seeded.Metadata, final); !errors.Is(err, ErrPieceMismatch) {
		t.Errorf("ResumeSeeding of an open torrent with a missing file = %v, want ErrPieceMismatch", err)
	}
	if err := os.Rename(aside, file); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func() error{
		"missing": func() error { return nil },
		"short":   func() error { return os.WriteFile(file, []byte("short"), 0o600) },
	} {
		if err := errors.Join(os.Rename(file, aside), spoil()); err != nil {
			t.Fatal(err)
		}
		if _, err := fourth.ResumeSeeding(ctx, seeded.Metadata, final); !errors.Is(err, ErrPieceMismatch) {
			t.Errorf("ResumeSeeding with a %s file = %v, want ErrPieceMismatch", name, err)
		}
		// The library gives a short file its .part name again.
		if err := errors.Join(os.RemoveAll(file+".part"), os.Rename(aside, file)); err != nil {
			t.Fatal(err)
		}
	}
}

// newLoopbackDHT returns a DHT-only client on 127.0.0.1 that knows only nodes.
func newLoopbackDHT(t *testing.T, nodes ...dht.Addr) *Real {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := dht.NewDefaultServerConfig()
	cfg.Conn = conn
	cfg.StartingNodes = func() ([]dht.Addr, error) { return nodes, nil }
	server, err := dht.NewServer(cfg)
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	return &Real{server: server}
}

func TestRealPutRefusedForSequence(t *testing.T) {
	// Every server in the process shares one send limit, and a reply over it
	// is dropped, which would time the put out.
	limit := dht.DefaultSendLimiter.Limit()
	dht.DefaultSendLimiter.SetLimit(math.MaxFloat64)
	t.Cleanup(func() { dht.DefaultSendLimiter.SetLimit(limit) })

	storage := newLoopbackDHT(t)
	address := dht.NewAddr(storage.server.Addr())
	writer, stale := newLoopbackDHT(t, address), newLoopbackDHT(t, address)
	key, publicKey := newTestKey(t)
	salt := []byte("toot-129")
	if err := putTestMutable(t, writer, key, publicKey, salt, 2, testValue("new")); err != nil {
		t.Fatalf("put sequence 2: %v", err)
	}
	// The writer's own store refuses; for stale, the remote storage node does.
	for name, client := range map[string]*Real{"own store": writer, "remote node": stale} {
		if err := putTestMutable(t, client, key, publicKey, salt, 1, testValue("old")); !errors.Is(err, ErrSequenceNotNewer) {
			t.Errorf("%s: put sequence 1 = %v, want ErrSequenceNotNewer", name, err)
		}
	}
	checkTestMutable(t, stale, publicKey, salt, 2, testValue("new"))
}

func TestSequenceRefusedMixedErrors(t *testing.T) {
	refused := &krpc.Error{Code: krpc.ErrorCodeSequenceNumberLessThanCurrent}
	other := &krpc.Error{Code: krpc.ErrorCodeProtocolError}
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"accepted", nil, false},
		{"every node refused", errors.Join(refused, refused), true},
		{"refusal after other errors", errors.Join(other, dht.TransactionTimeout, refused), true},
		{"wrapped mix", fmt.Errorf("put: %w", errors.Join(other, refused)), true},
		{"no refusal", errors.Join(other, dht.TransactionTimeout), false},
		{"no eligible node", errors.New("no token-eligible nodes found"), false},
	} {
		if got := sequenceRefused(test.err); got != test.want {
			t.Errorf("%s: sequenceRefused = %v, want %v", test.name, got, test.want)
		}
	}
}
