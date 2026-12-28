package swarm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFakeMetadataAndSeedFromMetadata(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	swarm := NewFakeSwarm()
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := swarm.NewClient(FakeClientConfig{DataDir: dirA, Port: 4301, IP: "10.0.1.1"})
	b := swarm.NewClient(FakeClientConfig{DataDir: dirB, Port: 4302, IP: "10.0.1.2"})
	t.Cleanup(func() {
		a.Close()
		b.Close()
	})

	source := filepath.Join(dirA, "payload")
	files := map[string][]byte{
		"root.txt":   []byte("root"),
		"segments/1": fakeTestBytes(1000, 1),
	}
	for name, data := range files {
		writeFakeFile(t, source, name, data)
	}
	seeded, err := a.Seed(ctx, source, fakeTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	metadata, found, err := a.Metadata(seeded.InfoHash)
	if err != nil || !found {
		t.Fatalf("Metadata: found=%v err=%v", found, err)
	}
	if err := VerifyMetadata(metadata.Metadata, seeded.InfoHash); err != nil {
		t.Fatalf("metadata does not verify: %v", err)
	}
	if _, found, err := a.Metadata([20]byte{0x42}); err != nil || found {
		t.Fatalf("unknown metadata: found=%v err=%v", found, err)
	}

	target := filepath.Join(dirB, "restored")
	for name, data := range files {
		writeFakeFile(t, target, name, data)
	}
	fromMetadata, err := b.SeedTorrent(ctx, metadata.Metadata, target)
	if err != nil {
		t.Fatalf("SeedTorrent: %v", err)
	}
	if fromMetadata.InfoHash != seeded.InfoHash {
		t.Fatalf("SeedTorrent info hash = %x, want %x", fromMetadata.InfoHash, seeded.InfoHash)
	}
	failed, err := b.Verify(ctx, seeded.InfoHash)
	if err != nil || len(failed) != 0 {
		t.Fatalf("Verify = %v, %v; want no failed pieces", failed, err)
	}
	if _, found, err := b.Metadata(seeded.InfoHash); err != nil || !found {
		t.Fatalf("metadata after SeedTorrent: found=%v err=%v", found, err)
	}
}

func TestFakeSeedTorrentVerifiesPiecesBeforeServing(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	swarm := NewFakeSwarm()
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := swarm.NewClient(FakeClientConfig{DataDir: dirA, Port: 4311, IP: "10.0.2.1"})
	b := swarm.NewClient(FakeClientConfig{DataDir: dirB, Port: 4312, IP: "10.0.2.2"})
	t.Cleanup(func() {
		a.Close()
		b.Close()
	})
	source := filepath.Join(dirA, "payload")
	writeFakeFile(t, source, "a.bin", []byte("correct"))
	created, err := a.Create(ctx, source, fakeTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dirB, "payload")
	writeFakeFile(t, target, "a.bin", []byte("corrupt"))
	if _, err := b.SeedTorrent(ctx, created.Metadata, target); !errors.Is(err, ErrPieceMismatch) {
		t.Fatalf("SeedTorrent with bad piece = %v, want ErrPieceMismatch", err)
	}
	if _, found, err := b.Metadata(created.InfoHash); err != nil || found {
		t.Fatalf("failed seed left metadata: found=%v err=%v", found, err)
	}
	swarm.mu.RLock()
	swarmTorrent := swarm.torrents[created.InfoHash]
	isSource := false
	if swarmTorrent != nil {
		_, isSource = swarmTorrent.sources[b]
	}
	swarm.mu.RUnlock()
	if isSource {
		t.Fatal("failed seed became a source")
	}

	writeFakeFile(t, target, "a.bin", []byte("correct"))
	if _, err := b.SeedTorrent(ctx, created.Metadata, target); err != nil {
		t.Fatalf("retry after repair: %v", err)
	}
	swarm.mu.RLock()
	_, isSource = swarm.torrents[created.InfoHash].sources[b]
	swarm.mu.RUnlock()
	if !isSource {
		t.Fatal("repaired seed did not become a source")
	}

	other := filepath.Join(dirB, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SeedTorrent(ctx, created.Metadata, other); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("SeedTorrent in a different open directory = %v, want ErrTorrentNotFound", err)
	}
}

func TestFakeDirectoryScopedCleanup(t *testing.T) {
	ctx, cancel := fakeTestContext(t)
	defer cancel()
	swarm := NewFakeSwarm()
	dir := t.TempDir()
	client := swarm.NewClient(FakeClientConfig{DataDir: dir, Port: 4321, IP: "10.0.3.1"})
	t.Cleanup(client.Close)

	payload := filepath.Join(dir, "payload")
	writeFakeFile(t, payload, "a.bin", []byte("a"))
	seeded, err := client.Seed(ctx, payload, fakeTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := client.Release(seeded.InfoHash, other); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("Release in wrong directory = %v, want ErrTorrentNotFound", err)
	}
	if err := client.RemoveFrom(seeded.InfoHash, other); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("RemoveFrom in wrong directory = %v, want ErrTorrentNotFound", err)
	}
	if err := client.StopSeedingFrom(seeded.InfoHash, other); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("StopSeedingFrom in wrong directory = %v, want ErrTorrentNotFound", err)
	}

	if err := client.StopSeedingFrom(seeded.InfoHash, payload); err != nil {
		t.Fatal(err)
	}
	swarm.mu.RLock()
	_, isSource := swarm.torrents[seeded.InfoHash].sources[client]
	swarm.mu.RUnlock()
	if isSource {
		t.Fatal("StopSeedingFrom left the torrent as a source")
	}
	if _, err := os.Stat(filepath.Join(payload, "a.bin")); err != nil {
		t.Fatalf("StopSeedingFrom removed files: %v", err)
	}

	metadata, found, err := client.Metadata(seeded.InfoHash)
	if err != nil || !found {
		t.Fatalf("Metadata after stop: found=%v err=%v", found, err)
	}
	if _, err := client.SeedTorrent(ctx, metadata.Metadata, payload); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	if err := client.Release(seeded.InfoHash, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(payload, "a.bin")); err != nil {
		t.Fatalf("Release removed files: %v", err)
	}
	if _, found, err := client.Metadata(seeded.InfoHash); err != nil || found {
		t.Fatalf("Release left metadata: found=%v err=%v", found, err)
	}

	if _, err := client.SeedTorrent(ctx, metadata.Metadata, payload); err != nil {
		t.Fatalf("seed after release: %v", err)
	}
	if err := client.RemoveFrom(seeded.InfoHash, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(payload, "a.bin")); !os.IsNotExist(err) {
		t.Fatalf("RemoveFrom did not remove files: %v", err)
	}
	if _, found, err := client.Metadata(seeded.InfoHash); err != nil || found {
		t.Fatalf("RemoveFrom left metadata: found=%v err=%v", found, err)
	}
}

func TestRealMetadataAndDirectoryScopedCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dataDir := t.TempDir()
	real := newTestReal(t, dataDir, nil)
	payload := filepath.Join(dataDir, "payload")
	writeFakeFile(t, payload, "a.bin", []byte("a"))
	seeded, err := real.Seed(ctx, payload, realTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	metadata, found, err := real.Metadata(seeded.InfoHash)
	if err != nil || !found {
		t.Fatalf("Metadata: found=%v err=%v", found, err)
	}
	if err := VerifyMetadata(metadata.Metadata, seeded.InfoHash); err != nil {
		t.Fatalf("metadata does not verify: %v", err)
	}
	if _, found, err := real.Metadata([20]byte{0x42}); err != nil || found {
		t.Fatalf("unknown metadata: found=%v err=%v", found, err)
	}

	other := filepath.Join(dataDir, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := real.Release(seeded.InfoHash, other); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("Release in wrong directory = %v, want ErrTorrentNotFound", err)
	}
	if err := real.RemoveFrom(seeded.InfoHash, other); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("RemoveFrom in wrong directory = %v, want ErrTorrentNotFound", err)
	}
	if err := real.StopSeedingFrom(seeded.InfoHash, other); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("StopSeedingFrom in wrong directory = %v, want ErrTorrentNotFound", err)
	}
	if _, err := os.Stat(filepath.Join(payload, "a.bin")); err != nil {
		t.Fatalf("wrong-directory calls changed the payload: %v", err)
	}
	if err := real.StopSeedingFrom(seeded.InfoHash, payload); err != nil {
		t.Fatal(err)
	}
	if err := real.Release(seeded.InfoHash, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(payload, "a.bin")); err != nil {
		t.Fatalf("Release removed the payload: %v", err)
	}
	if _, found, err := real.Metadata(seeded.InfoHash); err != nil || found {
		t.Fatalf("metadata after Release: found=%v err=%v", found, err)
	}

	if _, err := real.Seed(ctx, payload, realTestPieceLength); err != nil {
		t.Fatal(err)
	}
	if err := real.RemoveFrom(seeded.InfoHash, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(payload, "a.bin")); !os.IsNotExist(err) {
		t.Fatalf("RemoveFrom did not remove its own payload: %v", err)
	}
	if err := real.RemoveFrom([20]byte{0x42}, payload); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("RemoveFrom for an unknown torrent = %v, want ErrTorrentNotFound", err)
	}
}

func TestRealSeedTorrentVerifiesPiecesBeforeServing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dataDir := t.TempDir()
	real := newTestReal(t, dataDir, nil)
	source := filepath.Join(dataDir, "source")
	writeFakeFile(t, source, "a.bin", []byte("correct"))
	torrent, err := BuildOrderedTorrent(ctx, source, "index", realTestPieceLength, []string{"a.bin"})
	if err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dataDir, "target")
	writeFakeFile(t, target, "a.bin", []byte("corrupt"))
	if _, err := real.SeedTorrent(ctx, torrent.Metadata, target); !errors.Is(err, ErrPieceMismatch) {
		t.Fatalf("SeedTorrent with bad piece = %v, want ErrPieceMismatch", err)
	}
	if _, found, err := real.Metadata(torrent.InfoHash); err != nil || found {
		t.Fatalf("failed seed left metadata: found=%v err=%v", found, err)
	}
	// The failed verification may leave the library's .part files. Remove
	// the candidate directory before retrying, as a caller replacing a
	// failed download would.
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	writeFakeFile(t, target, "a.bin", []byte("correct"))
	seeded, err := real.SeedTorrent(ctx, torrent.Metadata, target)
	if err != nil {
		t.Fatalf("retry after repair: %v", err)
	}
	if seeded.InfoHash != torrent.InfoHash {
		t.Fatalf("seeded info hash = %x, want %x", seeded.InfoHash, torrent.InfoHash)
	}
	other := filepath.Join(dataDir, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := real.SeedTorrent(ctx, torrent.Metadata, other); !errors.Is(err, ErrTorrentNotFound) {
		t.Fatalf("SeedTorrent in a different open directory = %v, want ErrTorrentNotFound", err)
	}
	failed, err := real.Verify(ctx, torrent.InfoHash)
	if err != nil || len(failed) != 0 {
		t.Fatalf("Verify = %v, %v; want no failed pieces", failed, err)
	}
	if !bytes.Equal(seeded.Metadata, torrent.Metadata) {
		t.Fatal("SeedTorrent did not return the supplied metadata")
	}
}

func TestOfflineFollowerClient(t *testing.T) {
	var client FollowerClient = NewOfflineClient()
	if _, _, err := client.Metadata([20]byte{}); !errors.Is(err, ErrOffline) {
		t.Fatalf("Metadata error = %v, want ErrOffline", err)
	}
	if _, err := client.SeedTorrent(context.Background(), nil, "dir"); !errors.Is(err, ErrOffline) {
		t.Fatalf("SeedTorrent error = %v, want ErrOffline", err)
	}
	if err := client.StopSeedingFrom([20]byte{}, "dir"); !errors.Is(err, ErrOffline) {
		t.Fatalf("StopSeedingFrom error = %v, want ErrOffline", err)
	}
	if err := client.RemoveFrom([20]byte{}, "dir"); !errors.Is(err, ErrOffline) {
		t.Fatalf("RemoveFrom error = %v, want ErrOffline", err)
	}
	if err := client.Release([20]byte{}, "dir"); !errors.Is(err, ErrOffline) {
		t.Fatalf("Release error = %v, want ErrOffline", err)
	}
}

func TestFakeFetchReusesMatchingPiecesAlreadyOnDisk(t *testing.T) {
	ctx := context.Background()
	swarm := NewFakeSwarm()
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	source := swarm.NewClient(FakeClientConfig{DataDir: sourceDir, Port: 4331, IP: "10.0.4.1"})
	destination := swarm.NewClient(FakeClientConfig{DataDir: destinationDir, Port: 4332, IP: "10.0.4.2"})
	t.Cleanup(func() {
		source.Close()
		destination.Close()
	})

	a := fakeTestBytes(16, 1)
	b := fakeTestBytes(16, 2)
	if err := os.WriteFile(filepath.Join(sourceDir, "a"), a, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "b"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	torrent, err := BuildOrderedTorrent(ctx, sourceDir, "reuse", 16, []string{"a", "b"})
	if err != nil {
		t.Fatalf("BuildOrderedTorrent: %v", err)
	}
	if _, err := source.SeedTorrent(ctx, torrent.Metadata, sourceDir); err != nil {
		t.Fatalf("SeedTorrent: %v", err)
	}

	// One of the two pieces is already present and correct. It must not be
	// downloaded again, and its bytes must be left alone.
	if err := os.WriteFile(filepath.Join(destinationDir, "a"), a, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := destination.Fetch(ctx, torrent.InfoHash, destinationDir, nil, nil); err != nil {
		t.Fatalf("Fetch with one existing piece: %v", err)
	}
	if got := destination.PiecesFetched(torrent.InfoHash); got != 1 {
		t.Fatalf("PiecesFetched = %d, want 1", got)
	}
	gotA, err := os.ReadFile(filepath.Join(destinationDir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotA, a) {
		t.Fatal("the pre-existing piece's bytes were changed")
	}

	// A corrupt copy does not count as reuse: only the corrupt piece is
	// fetched again.
	secondDir := t.TempDir()
	second := swarm.NewClient(FakeClientConfig{DataDir: secondDir, Port: 4333, IP: "10.0.4.3"})
	t.Cleanup(second.Close)
	corrupt := append([]byte(nil), a...)
	corrupt[0] ^= 0xff
	if err := os.WriteFile(filepath.Join(secondDir, "a"), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secondDir, "b"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := second.Fetch(ctx, torrent.InfoHash, secondDir, nil, nil); err != nil {
		t.Fatalf("Fetch with a corrupt piece: %v", err)
	}
	if got := second.PiecesFetched(torrent.InfoHash); got != 1 {
		t.Fatalf("PiecesFetched with corrupt copy = %d, want 1", got)
	}
	gotA, err = os.ReadFile(filepath.Join(secondDir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotA, a) {
		t.Fatal("the corrupt piece was not repaired from the swarm")
	}
}
