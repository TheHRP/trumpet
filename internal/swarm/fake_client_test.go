package swarm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

const fakeTestPieceLength = 64 << 10

func fakeTestContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 30*time.Second)
}

func writeFakeFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func fakeTestBytes(n int, seed byte) []byte {
	data := make([]byte, n)
	for i := range data {
		data[i] = seed + byte(i)
	}
	return data
}

func newFakePair(t *testing.T) (swarm *FakeSwarm, a, b *FakeClient, source, destination string) {
	t.Helper()
	swarm = NewFakeSwarm()
	dirA := t.TempDir()
	dirB := t.TempDir()
	a = swarm.NewClient(FakeClientConfig{DataDir: dirA, Port: 4201, IP: "10.0.0.1"})
	b = swarm.NewClient(FakeClientConfig{DataDir: dirB, Port: 4202, IP: "10.0.0.2"})
	t.Cleanup(func() {
		a.Close()
		b.Close()
	})
	return swarm, a, b, filepath.Join(dirA, "payload"), filepath.Join(dirB, "incoming")
}

func TestFakeRoundTrip(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	_, a, b, source, destination := newFakePair(t)

	files := map[string][]byte{
		"a.bin":     fakeTestBytes(fakeTestPieceLength, 1),
		"sub/b.bin": fakeTestBytes(30000, 2),
		"empty":     {},
	}
	for name, data := range files {
		writeFakeFile(t, source, name, data)
	}

	created, err := a.Create(ctx, source, fakeTestPieceLength)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.InfoHash == ([20]byte{}) {
		t.Fatal("create returned a zero info hash")
	}
	info, err := parseMetadata(created.Metadata)
	if err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}
	if info.PieceLength != fakeTestPieceLength {
		t.Fatalf("piece length = %d, want %d", info.PieceLength, fakeTestPieceLength)
	}
	if info.Private != nil {
		t.Fatal("torrent is private")
	}
	mi, err := metainfo.Load(bytes.NewReader(created.Metadata))
	if err != nil {
		t.Fatal(err)
	}
	if mi.Announce != "" || len(mi.UrlList) != 0 {
		t.Fatalf("torrent has an announce URL or web seed: %q %v", mi.Announce, mi.UrlList)
	}

	seeded, err := a.Seed(ctx, source, fakeTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if seeded.InfoHash != created.InfoHash {
		t.Fatalf("seed info hash = %x, create = %x", seeded.InfoHash, created.InfoHash)
	}

	var progress []FetchProgress
	if err := b.Fetch(ctx, seeded.InfoHash, destination, nil, func(p FetchProgress) {
		progress = append(progress, p)
	}); err != nil {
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
	if len(progress) == 0 {
		t.Fatal("no progress was reported")
	}
	last := progress[len(progress)-1]
	if last.BytesCompleted != last.BytesTotal || last.BytesTotal == 0 {
		t.Fatalf("final progress = %+v, want a completed non-empty total", last)
	}

	if failed, err := a.Verify(ctx, seeded.InfoHash); err != nil || len(failed) != 0 {
		t.Fatalf("seed verify = %v, %v; want no failed pieces", failed, err)
	}
	if failed, err := b.Verify(ctx, seeded.InfoHash); err != nil || len(failed) != 0 {
		t.Fatalf("fetched verify = %v, %v; want no failed pieces", failed, err)
	}
}

func TestFakePartialFetch(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	_, a, b, source, destination := newFakePair(t)

	for name, seed := range map[string]byte{"a.bin": 1, "b.bin": 2, "c.bin": 3} {
		writeFakeFile(t, source, name, fakeTestBytes(fakeTestPieceLength, seed))
	}
	seeded, err := a.Seed(ctx, source, fakeTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.Fetch(ctx, seeded.InfoHash, destination, []string{"b.bin"}, nil); err != nil {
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
	if err != nil {
		t.Fatalf("peers: %v", err)
	}
	if len(peers) != 1 || peers[0].Address != "10.0.0.1:4201" || !peers[0].ClaimsAll {
		t.Fatalf("peers after partial fetch = %+v, want a full-claim peer at 10.0.0.1:4201", peers)
	}
	peers, err = a.Peers(seeded.InfoHash)
	if err != nil {
		t.Fatalf("seed peers: %v", err)
	}
	if len(peers) != 1 || peers[0].Address != "10.0.0.2:4202" || peers[0].ClaimsAll {
		t.Fatalf("seed peers = %+v, want a partial claim from 10.0.0.2:4202", peers)
	}

	if failed, err := b.Verify(ctx, seeded.InfoHash); err != nil {
		t.Fatalf("verify: %v", err)
	} else if len(failed) != 2 || failed[0] != 0 || failed[1] != 2 {
		t.Fatalf("partial verify failed = %v, want [0 2]", failed)
	}
}

func TestFakeVerifyFindsAndRepairsCorruption(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	_, a, b, source, destination := newFakePair(t)

	data := fakeTestBytes(fakeTestPieceLength, 7)
	writeFakeFile(t, source, "a.bin", data)
	seeded, err := a.Seed(ctx, source, fakeTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.Fetch(ctx, seeded.InfoHash, destination, nil, nil); err != nil {
		t.Fatalf("fetch: %v", err)
	}

	path := filepath.Join(destination, "a.bin")
	if err := b.Corrupt(seeded.InfoHash, 0); err != nil {
		t.Fatalf("injecting corruption: %v", err)
	}
	failed, err := b.Verify(ctx, seeded.InfoHash)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(failed) != 1 || failed[0] != 0 {
		t.Fatalf("failed = %v, want [0]", failed)
	}

	if err := b.Fetch(ctx, seeded.InfoHash, destination, nil, nil); err != nil {
		t.Fatalf("repair fetch: %v", err)
	}
	failed, err = b.Verify(ctx, seeded.InfoHash)
	if err != nil || len(failed) != 0 {
		t.Fatalf("verify after repair = %v, %v; want no failed pieces", failed, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("repair did not restore the seeded bytes")
	}
}

func TestFakeStopSeedingAndRemove(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	_, a, b, source, destination := newFakePair(t)

	writeFakeFile(t, source, "a.bin", fakeTestBytes(1000, 4))
	seeded, err := a.Seed(ctx, source, fakeTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.Fetch(ctx, seeded.InfoHash, destination, nil, nil); err != nil {
		t.Fatalf("fetch: %v", err)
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
	if _, err := b.Peers(seeded.InfoHash); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("peers after remove: error = %v, want ErrTorrentNotFound", err)
	}
}

func TestFakePeerAddressesAndDHTLookups(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	_, a, b, source, destination := newFakePair(t)

	writeFakeFile(t, source, "a.bin", fakeTestBytes(1000, 5))
	seeded, err := a.Seed(ctx, source, fakeTestPieceLength)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := a.Announce(ctx, seeded.InfoHash); err != nil {
		t.Fatalf("announce: %v", err)
	}
	addresses, err := b.FindPeers(ctx, seeded.InfoHash)
	if err != nil {
		t.Fatalf("find peers: %v", err)
	}
	if len(addresses) != 1 || addresses[0] != "10.0.0.1:4201" {
		t.Fatalf("addresses = %v, want [10.0.0.1:4201]", addresses)
	}

	a.SetIP("10.0.0.9")
	if err := a.Announce(ctx, seeded.InfoHash); err != nil {
		t.Fatalf("announce after SetIP: %v", err)
	}
	addresses, err = b.FindPeers(ctx, seeded.InfoHash)
	if err != nil {
		t.Fatalf("find peers after SetIP: %v", err)
	}
	found := false
	for _, address := range addresses {
		if address == "10.0.0.9:4201" {
			found = true
		}
	}
	if !found {
		t.Fatalf("addresses = %v, want the new IP", addresses)
	}

	if err := b.Fetch(ctx, seeded.InfoHash, destination, nil, nil); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	peers, err := b.Peers(seeded.InfoHash)
	if err != nil || len(peers) != 1 || peers[0].Address != "10.0.0.9:4201" || !peers[0].ClaimsAll {
		t.Fatalf("peers = %+v, %v; want one full-claim peer at 10.0.0.9:4201", peers, err)
	}
}

func TestFakeClientsShareDHT(t *testing.T) {
	fake := NewFake()
	a := fake.NewClient(FakeClientConfig{DataDir: t.TempDir()})
	b := fake.NewClient(FakeClientConfig{DataDir: t.TempDir()})
	t.Cleanup(func() { a.Close(); b.Close() })

	key, publicKey := newTestKey(t)
	salt := []byte("fake-client-shared-dht")
	value := testValue("shared")
	if err := putTestMutable(t, a, key, publicKey, salt, 1, value); err != nil {
		t.Fatalf("put: %v", err)
	}
	checkTestMutable(t, b, publicKey, salt, 1, value)
}

func hostileMetadata(t *testing.T, path []string, payload []byte) []byte {
	t.Helper()
	info := &metainfo.Info{
		PieceLength: fakeTestPieceLength,
		Name:        "hostile",
		Files: []metainfo.FileInfo{{
			Path:   path,
			Length: int64(len(payload)),
		}},
	}
	if err := info.GeneratePieces(func(metainfo.FileInfo) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}); err != nil {
		t.Fatalf("generating pieces: %v", err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := bencode.Marshal(metainfo.MetaInfo{InfoBytes: infoBytes})
	if err != nil {
		t.Fatal(err)
	}
	return metadata
}

func TestFakeSwarmDHTMakesClientsInSameSwarm(t *testing.T) {
	swarm := NewFakeSwarm()
	a := swarm.NewClient(FakeClientConfig{DataDir: t.TempDir(), IP: "10.0.0.1", Port: 1})
	b := swarm.DHT.NewClient(FakeClientConfig{DataDir: t.TempDir(), IP: "10.0.0.2", Port: 2})
	t.Cleanup(func() { a.Close(); b.Close() })

	key, publicKey := newTestKey(t)
	salt := []byte("fake-swarm-dht")
	value := testValue("shared swarm")
	if err := putTestMutable(t, a, key, publicKey, salt, 1, value); err != nil {
		t.Fatalf("put: %v", err)
	}
	checkTestMutable(t, b, publicKey, salt, 1, value)

	if err := a.Announce(t.Context(), [20]byte{1}); err != nil {
		t.Fatalf("announce: %v", err)
	}
	addresses, err := b.FindPeers(t.Context(), [20]byte{1})
	if err != nil || len(addresses) != 1 || addresses[0] != "10.0.0.1:1" {
		t.Fatalf("addresses = %v, %v; want the client made from the swarm's DHT in the same swarm", addresses, err)
	}
}

func TestFakeRefusesHostilePaths(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	for _, path := range [][]string{{"..", "escape.txt"}, {"/tmp/escape.txt"}, {"sub", "..", "escape.txt"}} {
		t.Run(filepath.Join(path...), func(t *testing.T) {
			swarm := NewFakeSwarm()
			dataDir := t.TempDir()
			client := swarm.NewClient(FakeClientConfig{DataDir: dataDir})
			t.Cleanup(client.Close)
			metadata := hostileMetadata(t, path, []byte("hostile"))
			infoHash, _ := swarm.addFakeTorrent(metadata)
			destination := filepath.Join(dataDir, "incoming")
			err := client.Fetch(ctx, infoHash, destination, nil, nil)
			if !errors.Is(err, ErrUnsafePath) {
				t.Fatalf("fetch error = %v, want ErrUnsafePath", err)
			}
			if _, err := os.Stat(filepath.Join(dataDir, "escape.txt")); !os.IsNotExist(err) {
				t.Fatal("hostile path wrote a file")
			}
			if _, err := os.Stat(filepath.Join(dataDir, "incoming", "escape.txt")); !os.IsNotExist(err) {
				t.Fatal("hostile path wrote inside the destination")
			}
		})
	}
}
