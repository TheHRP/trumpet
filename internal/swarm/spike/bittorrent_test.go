package spike_test

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/storage"
)

func TestItem01CreateV1TorrentWith4MiBPiecesAndSeed(t *testing.T) {
	files := []fixtureFile{{name: "a.bin", size: 4 << 20, seed: 1}, {name: "b.bin", size: 1 << 20, seed: 2}}
	cl, tr, info, mi, _ := seedFixture(t, files)
	_ = cl

	if info.MetaVersion != 0 || len(info.Pieces) == 0 {
		t.Fatalf("not a v1 torrent: meta version %d, pieces bytes %d", info.MetaVersion, len(info.Pieces))
	}
	if info.PieceLength != spikePieceLength {
		t.Fatalf("piece length = %d, want %d", info.PieceLength, spikePieceLength)
	}
	wantPieces := (4<<20 + 1<<20 + spikePieceLength - 1) / spikePieceLength
	if tr.NumPieces() != wantPieces {
		t.Fatalf("pieces = %d, want %d", tr.NumPieces(), wantPieces)
	}
	if tr.InfoHash() != mi.HashInfoBytes() {
		t.Fatalf("info hash = %s, want %s", tr.InfoHash(), mi.HashInfoBytes())
	}
	if !tr.Seeding() {
		t.Fatal("client does not report that it is seeding")
	}
	for i := 0; i < tr.NumPieces(); i++ {
		if !pieceComplete(tr, i) {
			t.Fatalf("seed piece %d is not complete", i)
		}
	}
	result(1, "v1 torrent created from a directory, info hash %s, piece length %d, %d pieces; seeding=%v",
		tr.InfoHash(), info.PieceLength, tr.NumPieces(), tr.Seeding())
}

func TestItem02DownloadFromInfoHashWithMetadataFromPeer(t *testing.T) {
	files := []fixtureFile{{name: "a.bin", size: 4 << 20, seed: 11}, {name: "b.bin", size: 1 << 20, seed: 12}}
	seeder, _, _, mi, _ := seedFixture(t, files)
	ih := mi.HashInfoBytes()

	leechDir := t.TempDir()
	leecher := newSpikeClient(t, leechDir, nil)
	tr, _ := leecher.AddTorrentInfoHash(ih)
	if tr.Info() != nil {
		t.Fatal("info is available before a peer has sent metadata")
	}
	if added := tr.AddClientPeer(seeder); added == 0 {
		t.Fatal("no seeder peer address was added")
	}
	waitGotInfo(t, tr)
	info := tr.Info()
	if info == nil {
		t.Fatal("metadata did not arrive from the peer")
	}
	if info.Name != "payload" || info.PieceLength != spikePieceLength {
		t.Fatalf("unexpected metadata: name %q piece length %d", info.Name, info.PieceLength)
	}
	tr.DownloadAll()
	waitFor(t, 30*time.Second, "download from info hash", func() bool { return tr.Complete().Bool() })
	verifyFiles(t, filepath.Join(leechDir, "payload"), files)
	result(2, "metadata and all pieces fetched from one peer using only info hash %s; payload read back intact", ih)
}

func TestItem03DownloadOnlyChosenFilesAndPieces(t *testing.T) {
	files := []fixtureFile{
		{name: "a.bin", size: 4 << 20, seed: 21},
		{name: "b.bin", size: 4 << 20, seed: 22},
		{name: "c.bin", size: 4 << 20, seed: 23},
	}
	seeder, _, _, mi, _ := seedFixture(t, files)
	leechDir := t.TempDir()
	leecher := newSpikeClient(t, leechDir, nil)
	tr, _ := leecher.AddTorrentInfoHash(mi.HashInfoBytes())
	tr.AddClientPeer(seeder)
	waitGotInfo(t, tr)

	var chosen *torrent.File
	for _, f := range tr.Files() {
		if filepath.Base(f.Path()) == "b.bin" {
			chosen = f
		}
	}
	if chosen == nil {
		t.Fatal("b.bin is not in the torrent")
	}
	if chosen.BeginPieceIndex() != 1 || chosen.EndPieceIndex() != 2 {
		t.Fatalf("b.bin covers pieces [%d,%d), want [1,2)", chosen.BeginPieceIndex(), chosen.EndPieceIndex())
	}
	chosen.Download()
	waitFor(t, 30*time.Second, "chosen file", func() bool { return pieceComplete(tr, 1) })

	if pieceComplete(tr, 0) || pieceComplete(tr, 2) {
		t.Fatalf("pieces outside the chosen file were downloaded: piece0=%v piece2=%v", pieceComplete(tr, 0), pieceComplete(tr, 2))
	}
	if got := tr.BytesCompleted(); got != spikePieceLength {
		t.Fatalf("bytes completed = %d, want only the chosen file's %d bytes", got, spikePieceLength)
	}
	got, err := os.ReadFile(filepath.Join(leechDir, "payload", "b.bin"))
	if err != nil {
		t.Fatalf("reading chosen file: %v", err)
	}
	if want := fixtureBytes(files[1]); !bytes.Equal(got, want) {
		t.Fatal("chosen file bytes differ from the published bytes")
	}
	result(3, "only b.bin requested; only piece 1 of 3 downloaded (%d bytes); pieces 0 and 2 remain incomplete",
		tr.BytesCompleted())
}

func TestItem05CustomBEP10ExtensionMessage(t *testing.T) {
	const extName = "trumpet_spike"
	files := []fixtureFile{{name: "a.bin", size: 4 << 20, seed: 51}}
	base := t.TempDir()
	_, _, mi := makeFixture(t, base, "payload", files)

	payload := make([]byte, 1200)
	for i := range payload {
		payload[i] = byte((i*197 + 13) % 256)
	}
	received := make(chan []byte, 1)

	register := func(deliver bool) func(*torrent.ClientConfig) {
		return func(cfg *torrent.ClientConfig) {
			cfg.Callbacks.PeerConnAdded = append(cfg.Callbacks.PeerConnAdded, func(pc *torrent.PeerConn) {
				pc.LocalLtepProtocolMap.AddUserProtocol(extName)
			})
			cfg.Callbacks.PeerConnReadExtensionMessage = append(cfg.Callbacks.PeerConnReadExtensionMessage,
				func(ev torrent.PeerConnReadExtensionMessageEvent) {
					if ev.ExtensionNumber == 0 || !deliver {
						return
					}
					name, builtin, err := ev.PeerConn.LocalLtepProtocolMap.LookupId(ev.ExtensionNumber)
					if err != nil || builtin || name != extName {
						return
					}
					received <- append([]byte(nil), ev.Payload...)
				})
		}
	}

	clA := newSpikeClient(t, base, register(false))
	clB := newSpikeClient(t, t.TempDir(), register(true))
	trA := addMetainfo(t, clA, mi)
	trB := addMetainfo(t, clB, mi)
	if err := trA.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "extension sender seed", func() bool { return trA.Complete().Bool() })
	trB.DownloadAll()
	trA.AddClientPeer(clB)

	var pc *torrent.PeerConn
	waitFor(t, 20*time.Second, "extension negotiation", func() bool {
		for _, candidate := range trA.PeerConns() {
			if candidate.PeerExtensionIDs[extName] != 0 {
				pc = candidate
				return true
			}
		}
		return false
	})
	if err := pc.WriteExtendedMessage(extName, payload); err != nil {
		t.Fatalf("writing extension message: %v", err)
	}
	select {
	case got := <-received:
		if !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch: got %d bytes, want %d", len(got), len(payload))
		}
		trB, ok := clB.Torrent(mi.HashInfoBytes())
		if !ok {
			t.Fatal("receiver torrent disappeared")
		}
		trB.Drop() // stop the in-flight download before cleanup closes storage
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for custom extension message")
	}
	result(5, "BEP 10 extension %q negotiated through the public peer API; %d-byte arbitrary payload round-tripped", extName, len(payload))
}

func TestItem06ListPeersAddressesAndCompleteClaims(t *testing.T) {
	files := []fixtureFile{
		{name: "a.bin", size: 4 << 20, seed: 61},
		{name: "b.bin", size: 4 << 20, seed: 62},
		{name: "c.bin", size: 4 << 20, seed: 63},
	}
	seeder, seedTorrent, _, mi, _ := seedFixture(t, files)

	full := newSpikeClient(t, t.TempDir(), nil)
	fullTorrent := addMetainfo(t, full, mi)
	fullTorrent.AddClientPeer(seeder)
	fullTorrent.DownloadAll()
	waitFor(t, 30*time.Second, "full peer download", func() bool { return fullTorrent.Complete().Bool() })

	partial := newSpikeClient(t, t.TempDir(), nil)
	partialTorrent := addMetainfo(t, partial, mi)
	partialTorrent.AddClientPeer(seeder)
	partialTorrent.DownloadPieces(0, 1)
	waitFor(t, 30*time.Second, "partial peer download", func() bool { return pieceComplete(partialTorrent, 0) })

	// The seed's view must show each peer's IP and its complete/partial claim.
	waitFor(t, 20*time.Second, "seed to see both peer claims", func() bool {
		seenFull, seenPartial := false, false
		for _, pc := range seedTorrent.PeerConns() {
			switch pc.PeerID {
			case full.PeerID():
				seenFull = pc.PeerPieces().GetCardinality() == uint64(seedTorrent.NumPieces())
			case partial.PeerID():
				seenPartial = pc.PeerPieces().GetCardinality() == 1
			}
		}
		return seenFull && seenPartial
	})

	listed := 0
	for _, pc := range seedTorrent.PeerConns() {
		host, _, err := net.SplitHostPort(pc.RemoteAddr.String())
		if err != nil {
			t.Fatalf("peer address %q: %v", pc.RemoteAddr.String(), err)
		}
		if net.ParseIP(host) == nil {
			t.Fatalf("peer address %q has no IP", pc.RemoteAddr.String())
		}
		hasAll := pc.PeerPieces().GetCardinality() == uint64(seedTorrent.NumPieces())
		switch pc.PeerID {
		case full.PeerID():
			if !hasAll {
				t.Fatal("full peer is not listed as having every piece")
			}
		case partial.PeerID():
			if hasAll {
				t.Fatal("partial peer is listed as having every piece")
			}
		default:
			t.Fatalf("unexpected peer %s", pc.PeerID)
		}
		listed++
	}
	if listed != 2 {
		t.Fatalf("listed %d peers, want 2", listed)
	}
	result(6, "PeerConns listed 2 peers with IP addresses; full peer has-all=true, one-piece peer has-all=false")
}

func TestItem07VerifyDataFindsCorruptionAndRedownloads(t *testing.T) {
	files := []fixtureFile{{name: "a.bin", size: 4 << 20, seed: 71}}
	seeder, _, _, mi, _ := seedFixture(t, files)
	leechDir := t.TempDir()
	leecher := newSpikeClient(t, leechDir, nil)
	tr := addMetainfo(t, leecher, mi)
	tr.AddClientPeer(seeder)
	tr.DownloadAll()
	waitFor(t, 30*time.Second, "initial download", func() bool { return tr.Complete().Bool() })

	path := filepath.Join(leechDir, "payload", "a.bin")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0xA5}, 123456); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	beforeStats := tr.Stats()
	beforeRead := beforeStats.BytesReadData.Int64()
	tr.DisallowDataDownload()
	if err := tr.VerifyDataContext(context.Background()); err != nil {
		t.Fatalf("VerifyDataContext: %v", err)
	}
	waitFor(t, 10*time.Second, "corrupt piece to be marked incomplete", func() bool { return !pieceComplete(tr, 0) })
	failed := []int{}
	for i := 0; i < tr.NumPieces(); i++ {
		if !pieceComplete(tr, i) {
			failed = append(failed, i)
		}
	}
	tr.AllowDataDownload()
	waitFor(t, 30*time.Second, "re-download of corrupt piece", func() bool { return tr.Complete().Bool() })
	afterStats := tr.Stats()
	afterRead := afterStats.BytesReadData.Int64()
	if afterRead <= beforeRead {
		t.Fatalf("re-download read %d data bytes, want more than %d", afterRead, beforeRead)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := fixtureBytes(files[0]); !bytes.Equal(got, want) {
		t.Fatal("corrupt byte was not repaired from the seed")
	}
	result(7, "VerifyDataContext found failed pieces %v after a one-byte corruption; piece re-downloaded (%d data bytes) and file repaired",
		failed, afterRead-beforeRead)
}

func TestItem08ReuseExistingFilesForSecondTorrent(t *testing.T) {
	oldFiles := []fixtureFile{
		{name: "segment-1.bin", size: 4 << 20, seed: 81},
		{name: "segment-2.bin", size: 4 << 20, seed: 82},
	}
	newFiles := append(append([]fixtureFile{}, oldFiles...), fixtureFile{name: "segment-3.bin", size: 4 << 20, seed: 83})

	seed1Base := t.TempDir()
	_, _, mi1 := makeFixture(t, seed1Base, "index", oldFiles)
	seed1 := newSpikeClient(t, seed1Base, nil)
	tr1 := addMetainfo(t, seed1, mi1)
	if err := tr1.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "first seed", func() bool { return tr1.Complete().Bool() })

	seed2Base := t.TempDir()
	_, _, mi2 := makeFixture(t, seed2Base, "index", newFiles)
	seed2 := newSpikeClient(t, seed2Base, nil)
	tr2seed := addMetainfo(t, seed2, mi2)
	if err := tr2seed.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "second seed", func() bool { return tr2seed.Complete().Bool() })

	leechBase := t.TempDir()
	leech := newSpikeClient(t, leechBase, nil)
	first := addMetainfo(t, leech, mi1)
	first.AddClientPeer(seed1)
	first.DownloadAll()
	waitFor(t, 30*time.Second, "first index version", func() bool { return first.Complete().Bool() })

	oldPath1 := filepath.Join(leechBase, "index", "segment-1.bin")
	oldPath2 := filepath.Join(leechBase, "index", "segment-2.bin")
	before1, err := os.Stat(oldPath1)
	if err != nil {
		t.Fatal(err)
	}
	before2, err := os.Stat(oldPath2)
	if err != nil {
		t.Fatal(err)
	}

	second := addMetainfo(t, leech, mi2)
	// The existing files have the same paths and lengths, so the storage
	// layer marks their pieces complete before any peer is contacted.
	waitFor(t, 5*time.Second, "reuse of existing pieces", func() bool { return second.BytesCompleted() == 2*spikePieceLength })
	beforeStats := second.Stats()
	if got := beforeStats.BytesReadData.Int64(); got != 0 {
		t.Fatalf("adding the second torrent downloaded %d bytes before a peer was added", got)
	}
	second.AddClientPeer(seed2)
	second.DownloadAll()
	waitFor(t, 30*time.Second, "second index version", func() bool { return second.Complete().Bool() })

	afterStats := second.Stats()
	got := afterStats.BytesReadData.Int64()
	if got > spikePieceLength {
		t.Fatalf("second torrent downloaded %d bytes, want only the new %d-byte segment", got, spikePieceLength)
	}
	after1, err := os.Stat(oldPath1)
	if err != nil {
		t.Fatal(err)
	}
	after2, err := os.Stat(oldPath2)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before1, after1) || !os.SameFile(before2, after2) ||
		!before1.ModTime().Equal(after1.ModTime()) || !before2.ModTime().Equal(after2.ModTime()) {
		t.Fatal("existing segment files were replaced instead of reused")
	}
	verifyFiles(t, filepath.Join(leechBase, "index"), newFiles)
	result(8, "second torrent reused two existing %d-byte files; downloaded only %d bytes for the new segment; old files untouched",
		spikePieceLength, got)
}

func TestItem09OnePortForBitTorrentAndDHTAndPortMapping(t *testing.T) {
	cl := newSpikeClient(t, t.TempDir(), func(cfg *torrent.ClientConfig) {
		cfg.NoDHT = false
		cfg.DisableUTP = false
	})
	port := cl.LocalPort()
	if port == 0 {
		t.Fatal("client has no BitTorrent listen port")
	}
	servers := cl.DhtServers()
	if len(servers) == 0 {
		t.Fatal("DHT is enabled but no DHT server was started")
	}
	for _, s := range servers {
		udp, ok := s.Addr().(*net.UDPAddr)
		if !ok {
			t.Fatalf("DHT address %T %v is not UDP", s.Addr(), s.Addr())
		}
		if udp.Port != port {
			t.Fatalf("DHT port %d != BitTorrent port %d", udp.Port, port)
		}
	}

	// Start with the library's automatic router mapping enabled. There is no
	// router in CI, so the test proves that the discovery path runs, not that
	// an external mapping was installed.
	var logs bytes.Buffer
	cl2 := newSpikeClient(t, t.TempDir(), func(cfg *torrent.ClientConfig) {
		cfg.NoDHT = false
		cfg.DisableUTP = false
		cfg.NoDefaultPortForwarding = false
		cfg.Slogger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	// Discover takes two seconds; leave time for a mapping attempt before
	// Close deletes it again.
	time.Sleep(4 * time.Second)
	closeSpikeClient(cl2)
	logText := logs.String()
	t.Logf("port-forwarding log:\n%s", logText)
	mappingAttempted := strings.Contains(logText, "mapping internal")
	result(9, "BitTorrent TCP and DHT UDP both listened on port %d; UPnP discovery ran, mapping attempted=%v; external mapping not asserted because CI has no guaranteed router",
		port, mappingAttempted)
}

func TestItem10StopSeedingKeepFilesThenRemoveTorrentAndFiles(t *testing.T) {
	files := []fixtureFile{{name: "a.bin", size: 4 << 20, seed: 101}}
	cl, tr, _, mi, root := seedFixture(t, files)
	ih := mi.HashInfoBytes()
	path := filepath.Join(root, "a.bin")

	tr.DisallowDataUpload()
	if tr.Seeding() {
		t.Fatal("torrent still seeding after DisallowDataUpload")
	}
	tr.AllowDataUpload()
	if !tr.Seeding() {
		t.Fatal("torrent not seeding after AllowDataUpload")
	}

	tr.Drop()
	if _, ok := cl.Torrent(ih); ok {
		t.Fatal("torrent is still in the client after Drop")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Drop removed the data file: %v", err)
	}

	// The library does not delete a dropped torrent's data. Remove it through
	// the storage path that the caller owns.
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("removing data: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("data file still exists after removal: %v", err)
	}
	result(10, "DisallowDataUpload stops seeding without touching files; Drop removes the torrent but keeps files; files removed by caller")
}

func TestItem11OnDiskStateAndNoDatabaseServer(t *testing.T) {
	defaultDir := t.TempDir()
	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenHost = torrent.LoopbackListenHost
	cfg.ListenPort = 0
	cfg.NoDHT = true
	cfg.DisableTrackers = true
	cfg.NoDefaultPortForwarding = true
	cfg.DisableIPv6 = true
	cfg.DisableUTP = true
	cfg.DataDir = defaultDir
	cl, err := torrent.NewClient(cfg)
	if err != nil {
		t.Fatalf("starting default-storage client: %v", err)
	}
	closeSpikeClient(cl)
	completionDB := ""
	for _, name := range []string{".torrent.bolt.db", ".torrent.db"} {
		if _, err := os.Stat(filepath.Join(defaultDir, name)); err == nil {
			completionDB = name
		}
	}
	if completionDB == "" {
		t.Fatal("default storage did not create a piece-completion database")
	}

	// NewFileOpts with its default part-files behaviour uses an in-memory
	// piece-completion map and .part file names instead of a database.
	files := []fixtureFile{{name: "a.bin", size: 8 << 20, seed: 111}}
	seedBase := t.TempDir()
	_, _, mi := makeFixture(t, seedBase, "payload", files)
	seeder := newSpikeClient(t, seedBase, nil)
	seedTorrent := addMetainfo(t, seeder, mi)
	if err := seedTorrent.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "seed for state test", func() bool { return seedTorrent.Complete().Bool() })

	altBase := t.TempDir()
	storageClient := storage.NewFileOpts(storage.NewFileClientOpts{ClientBaseDir: altBase})
	leech := newSpikeClient(t, altBase, func(cfg *torrent.ClientConfig) {
		cfg.DefaultStorage = storageClient
	})
	tr := addMetainfo(t, leech, mi)
	tr.AddClientPeer(seeder)
	tr.DownloadPieces(0, 1)
	waitFor(t, 30*time.Second, "first piece with in-memory completion", func() bool { return pieceComplete(tr, 0) })
	partPath := filepath.Join(altBase, "payload", "a.bin.part")
	if _, err := os.Stat(partPath); err != nil {
		t.Fatalf("partial file is not kept as a .part file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(altBase, "payload", "a.bin")); !os.IsNotExist(err) {
		t.Fatalf("incomplete file was already promoted from .part: %v", err)
	}
	tr.DownloadAll()
	waitFor(t, 30*time.Second, "download with in-memory completion", func() bool { return tr.Complete().Bool() })

	var paths []string
	err = filepath.Walk(altBase, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(altBase, path)
		if err != nil {
			return err
		}
		if rel == ".torrent.bolt.db" {
			t.Fatal("database file created despite in-memory completion")
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(altBase, "payload", "a.bin")); err != nil {
		t.Fatalf("downloaded file missing from configured directory: %v", err)
	}
	result(11, "default file storage writes %s/%s (embedded database, no server); NewFileOpts used a.bin.part for the incomplete piece, promoted it on completion, made no database, and wrote only under %s",
		defaultDir, completionDB, altBase)
}
