package swarm

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/dht/v2/exts/getput"
	"github.com/anacrolix/dht/v2/krpc"
	peer_store "github.com/anacrolix/dht/v2/peer-store"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

var (
	newDHTServer = dht.NewServer
	putBEP44     = getput.Put
	getBEP44     = getput.Get
)

// readOnlyLookupInterval is the time between two peer lookups of a read-only
// client for one download.
const readOnlyLookupInterval = 30 * time.Second

// Config configures a Client. Port 0 uses DefaultPort.
type Config struct {
	// DataDir is the client's one data directory. It must exist. Every file
	// the client writes is inside it.
	DataDir string
	// Port is the BitTorrent and DHT port. The same number is used for TCP
	// and UDP.
	Port int
	// Loopback confines the client to 127.0.0.1 for tests: no public DHT
	// bootstrap, tracker, peer exchange, IPv6, uTP or router port mapping.
	// Port 0 still selects DefaultPort; callers choose a free port.
	Loopback bool
	// ReadOnly makes a client for a survey: it announces nothing to the DHT,
	// uploads nothing and asks the router for no port mapping. Port 0 selects
	// any free port, so it runs beside another client on the same computer.
	ReadOnly bool
}

// Real is a Client backed by anacrolix/dht and anacrolix/torrent.
type Real struct {
	server     *dht.Server
	ownsServer bool

	mu             sync.Mutex
	torrent        *torrent.Client
	dataDir        string
	dataDirInfo    os.FileInfo
	defaultStorage storage.ClientImplCloser
	dirs           map[[20]byte]string
	storages       map[[20]byte]storage.ClientImplCloser
	messages       *extensionMessages
	readOnly       bool
	seedMu         sync.Mutex
	closed         bool
}

var (
	_ Client         = (*Real)(nil)
	_ FollowerClient = (*Real)(nil)
	_ DHT            = (*Real)(nil)
)

// New starts a standalone DHT node, bootstraps it from the public routers and
// returns a Real backed by it. The caller closes it with Close.
//
// New is the DHT-only path, for `trumpet publish --put-item` and the network
// test. A full client, with BitTorrent and DHT on one port, is NewClient.
func New(ctx context.Context) (*Real, error) {
	server, err := newDHTServer(nil)
	if err != nil {
		return nil, err
	}
	if _, err := server.BootstrapContext(ctx); err != nil {
		server.Close()
		return nil, err
	}
	return &Real{server: server, ownsServer: true}, nil
}

// NewClient starts a client bound to one data directory and one port. The
// BitTorrent TCP listener and the DHT UDP socket share the port number. The
// client asks the router for a port mapping unless the library is configured
// otherwise.
func NewClient(cfg Config) (*Real, error) {
	return newRealClient(cfg, nil)
}

// newRealClient is NewClient with a hook for the loopback tests. The hook may
// adjust the library configuration after the production defaults are set.
func newRealClient(cfg Config, tune func(*torrent.ClientConfig)) (*Real, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("swarm: data directory is empty")
	}
	port := cfg.Port
	if port == 0 && !cfg.ReadOnly {
		port = DefaultPort
	}
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("swarm: invalid port %d", port)
	}
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	dataDirInfo, err := os.Stat(dataDir)
	if err != nil {
		return nil, fmt.Errorf("swarm: data directory: %w", err)
	}
	// On Windows the file's identity is read at the first comparison. Read it
	// now, while the folder is certainly the right one.
	os.SameFile(dataDirInfo, dataDirInfo)

	torrentConfig := torrent.NewDefaultClientConfig()
	torrentConfig.DataDir = dataDir
	torrentConfig.ListenPort = port
	torrentConfig.NoDHT = false
	torrentConfig.DisableTrackers = true
	torrentConfig.DisablePEX = true
	torrentConfig.NoDefaultPortForwarding = false
	torrentConfig.DisableUTP = false
	torrentConfig.Seed = true
	torrentConfig.DropMutuallyCompletePeers = false
	// The library's DHT announcer performs get_peers and announces seeded
	// torrents; Announce forces an immediate announce when the caller wants
	// one.
	torrentConfig.PeriodicallyAnnounceTorrentsToDht = true
	if cfg.ReadOnly {
		torrentConfig.PeriodicallyAnnounceTorrentsToDht = false
		torrentConfig.Seed = false
		torrentConfig.NoUpload = true
		torrentConfig.NoDefaultPortForwarding = true
	}
	if cfg.Loopback {
		torrentConfig.ListenHost = torrent.LoopbackListenHost
		torrentConfig.NoDefaultPortForwarding = true
		torrentConfig.DisableTrackers = true
		torrentConfig.DisablePEX = true
		torrentConfig.DisableIPv6 = true
		torrentConfig.DisableUTP = true
		torrentConfig.DhtStartingNodes = func(string) dht.StartingNodesGetter {
			return func() ([]dht.Addr, error) { return nil, nil }
		}
	}
	defaultStorage := newFileStorage(dataDir)
	torrentConfig.DefaultStorage = defaultStorage
	if tune != nil {
		tune(torrentConfig)
	}
	messages := newExtensionMessages()
	messages.install(&torrentConfig.Callbacks)
	configureDHT := torrentConfig.ConfigureAnacrolixDhtServer
	torrentConfig.ConfigureAnacrolixDhtServer = func(serverConfig *dht.ServerConfig) {
		if configureDHT != nil {
			configureDHT(serverConfig)
		}
		// anacrolix/dht has no default peer store. Without one, get_peers
		// returns no token and no announce can be stored.
		if serverConfig.PeerStore == nil {
			serverConfig.PeerStore = &peer_store.InMemory{}
		}
		// Left at zero, every stored BEP 44 item would expire at once.
		serverConfig.Exp = 2 * time.Hour
	}

	client, err := torrent.NewClient(torrentConfig)
	if err != nil {
		_ = defaultStorage.Close()
		return nil, err
	}
	var server *dht.Server
	for _, candidate := range client.DhtServers() {
		switch wrapped := candidate.(type) {
		case torrent.AnacrolixDhtServerWrapper:
			server = wrapped.Server
		case *torrent.AnacrolixDhtServerWrapper:
			server = wrapped.Server
		}
		if server != nil {
			break
		}
	}
	if server == nil {
		client.Close()
		_ = defaultStorage.Close()
		return nil, errors.New("swarm: the DHT did not start")
	}
	return &Real{
		server:         server,
		torrent:        client,
		dataDir:        dataDir,
		dataDirInfo:    dataDirInfo,
		defaultStorage: defaultStorage,
		dirs:           make(map[[20]byte]string),
		storages:       make(map[[20]byte]storage.ClientImplCloser),
		messages:       messages,
		readOnly:       cfg.ReadOnly,
	}, nil
}

// ListeningPort returns the BitTorrent TCP/DHT UDP port the client is
// using, or 0 when the client is not running.
func (r *Real) ListeningPort() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.torrent == nil {
		return 0
	}
	return r.torrent.LocalPort()
}

// Close stops the client and releases its port. Files stay on disk.
func (r *Real) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	client := r.torrent
	ownsServer := r.ownsServer
	server := r.server
	storages := r.storages
	defaultStorage := r.defaultStorage
	r.mu.Unlock()

	if client != nil {
		client.Close()
	}
	if ownsServer && server != nil {
		server.Close()
	}
	for _, storage := range storages {
		if storage != nil {
			_ = storage.Close()
		}
	}
	if defaultStorage != nil {
		_ = defaultStorage.Close()
	}
}

// Create builds a public v1 torrent from dir. It does not add the torrent to
// the client.
func (r *Real) Create(ctx context.Context, dir string, pieceLength int64) (Torrent, error) {
	return r.create(ctx, dir, "", pieceLength)
}

// CreateNamed builds a public v1 torrent from dir with name as the info
// dictionary's name. It does not add the torrent to the client.
func (r *Real) CreateNamed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if name == "" {
		return Torrent{}, errors.New("swarm: torrent name is empty")
	}
	return r.create(ctx, dir, name, pieceLength)
}

func (r *Real) create(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if err := ctx.Err(); err != nil {
		return Torrent{}, err
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return Torrent{}, errors.New("swarm: client is not running")
	}
	t, _, err := buildNamedTorrent(dir, name, pieceLength)
	return t, err
}

// Seed builds a public v1 torrent from dir, adds it and seeds it.
func (r *Real) Seed(ctx context.Context, dir string, pieceLength int64) (Torrent, error) {
	return r.seed(ctx, dir, "", pieceLength)
}

// SeedNamed builds a public v1 torrent from dir with name as the info
// dictionary's name, adds it and seeds it.
func (r *Real) SeedNamed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if name == "" {
		return Torrent{}, errors.New("swarm: torrent name is empty")
	}
	return r.seed(ctx, dir, name, pieceLength)
}

func (r *Real) seed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	r.mu.Lock()
	client := r.torrent
	dataDir := r.dataDir
	closed := r.closed
	r.mu.Unlock()
	if closed || client == nil {
		return Torrent{}, errors.New("swarm: client is not running")
	}
	r.seedMu.Lock()
	defer r.seedMu.Unlock()
	target, err := confineDir(dataDir, dir)
	if err != nil {
		return Torrent{}, err
	}
	t, info, err := buildNamedTorrent(target, name, pieceLength)
	if err != nil {
		return Torrent{}, err
	}
	if _, err := newTorrentLayout(info); err != nil {
		return Torrent{}, err
	}
	infoBytes, err := metadataInfoBytes(t.Metadata)
	if err != nil {
		return Torrent{}, err
	}

	torrentStorage := r.newStorage(target)
	tr, isNew := client.AddTorrentOpt(torrent.AddTorrentOpts{
		InfoHash:  metainfo.Hash(t.InfoHash),
		InfoBytes: infoBytes,
		Storage:   torrentStorage,
	})
	if !isNew {
		_ = torrentStorage.Close()
		r.mu.Lock()
		existingDir := r.dirs[t.InfoHash]
		r.mu.Unlock()
		if existingDir != "" && existingDir != target {
			return Torrent{}, fmt.Errorf("swarm: torrent is already open in %s", existingDir)
		}
		tr.AllowDataUpload()
		return t, nil
	}
	r.track(t.InfoHash, target, torrentStorage)

	if err := tr.VerifyDataContext(ctx); err != nil {
		return t, err
	}
	if err := settlePieces(ctx, tr); err != nil {
		return t, err
	}
	if !tr.Complete().Bool() {
		return t, ErrPieceMismatch
	}
	tr.AllowDataUpload()
	return t, nil
}

// Metadata returns the public .torrent metadata for a torrent this client
// already knows. The returned metadata is rebuilt from the exact info
// dictionary, so it hashes to infoHash.
func (r *Real) Metadata(infoHash [20]byte) (Torrent, bool, error) {
	r.mu.Lock()
	client := r.torrent
	closed := r.closed
	r.mu.Unlock()
	if closed || client == nil {
		return Torrent{}, false, errors.New("swarm: client is not running")
	}
	tr, ok := client.Torrent(metainfo.Hash(infoHash))
	if !ok {
		return Torrent{}, false, nil
	}
	mi := tr.Metainfo()
	if len(mi.InfoBytes) == 0 {
		return Torrent{}, false, errors.New("swarm: torrent has no info dictionary")
	}
	// The info hash covers InfoBytes only. Rebuild a minimal metainfo file so
	// no tracker, node or other outer field is exposed or needed.
	metadata, err := bencode.Marshal(metainfo.MetaInfo{InfoBytes: mi.InfoBytes})
	if err != nil {
		return Torrent{}, false, err
	}
	if err := VerifyMetadata(metadata, infoHash); err != nil {
		return Torrent{}, false, err
	}
	return Torrent{InfoHash: infoHash, Metadata: metadata}, true, nil
}

// SeedTorrent adds a torrent from its public .torrent metadata and seeds the
// files already in dir. It does not rebuild the info dictionary, so a format
// whose file order is part of its info hash keeps the same identity. Every
// piece is verified before upload is enabled.
func (r *Real) SeedTorrent(ctx context.Context, metadata []byte, dir string) (Torrent, error) {
	return r.seedTorrent(ctx, metadata, dir, verifyTorrentPieces)
}

// ResumeSeeding is SeedTorrent without reading the pieces. The library's file
// storage takes a file with its final name and full size as complete, but only
// when it opens the torrent, so an open one has its files looked at again.
func (r *Real) ResumeSeeding(ctx context.Context, metadata []byte, dir string) (Torrent, error) {
	return r.seedTorrent(ctx, metadata, dir, func(ctx context.Context, tr *torrent.Torrent) error {
		if err := requireComplete(ctx, tr); err != nil {
			return err
		}
		for _, file := range tr.Files() {
			if _, ready := fileProgress(dir, file); !ready {
				return ErrPieceMismatch
			}
		}
		return nil
	})
}

func (r *Real) seedTorrent(ctx context.Context, metadata []byte, dir string, check func(context.Context, *torrent.Torrent) error) (Torrent, error) {
	if err := ctx.Err(); err != nil {
		return Torrent{}, err
	}
	r.mu.Lock()
	client := r.torrent
	dataDir := r.dataDir
	closed := r.closed
	r.mu.Unlock()
	if closed || client == nil {
		return Torrent{}, errors.New("swarm: client is not running")
	}
	r.seedMu.Lock()
	defer r.seedMu.Unlock()

	target, err := confineDir(dataDir, dir)
	if err != nil {
		return Torrent{}, err
	}
	mi, err := metainfo.Load(bytes.NewReader(metadata))
	if err != nil {
		return Torrent{}, err
	}
	if len(mi.InfoBytes) == 0 {
		return Torrent{}, errors.New("swarm: torrent has no info dictionary")
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return Torrent{}, err
	}
	if !info.HasV1() || info.HasV2() {
		return Torrent{}, errors.New("swarm: torrent is not a BitTorrent v1 torrent")
	}
	if err := validateTorrentInfo(&info); err != nil {
		return Torrent{}, err
	}
	if _, err := newTorrentLayout(&info); err != nil {
		return Torrent{}, err
	}
	infoHash := mi.HashInfoBytes()
	result := Torrent{InfoHash: infoHash, Metadata: bytes.Clone(metadata)}

	r.mu.Lock()
	existingDir := r.dirs[infoHash]
	r.mu.Unlock()
	if existingDir != "" && existingDir != target {
		return Torrent{}, fmt.Errorf("%w: torrent is already open in %s", ErrTorrentNotFound, existingDir)
	}

	torrentStorage := r.newStorage(target)
	tr, isNew := client.AddTorrentOpt(torrent.AddTorrentOpts{
		InfoHash:  infoHash,
		InfoBytes: mi.InfoBytes,
		Storage:   torrentStorage,
	})
	if !isNew {
		_ = torrentStorage.Close()
		if existingDir == "" {
			return Torrent{}, errors.New("swarm: torrent is already open without a directory")
		}
		if err := check(ctx, tr); err != nil {
			tr.DisallowDataUpload()
			return result, err
		}
		tr.AllowDataUpload()
		return result, nil
	}
	r.track(infoHash, target, torrentStorage)
	if err := check(ctx, tr); err != nil {
		tr.Drop()
		r.forget(infoHash)
		return result, err
	}
	tr.AllowDataUpload()
	return result, nil
}

func verifyTorrentPieces(ctx context.Context, tr *torrent.Torrent) error {
	if err := tr.VerifyDataContext(ctx); err != nil {
		return err
	}
	return requireComplete(ctx, tr)
}

func requireComplete(ctx context.Context, tr *torrent.Torrent) error {
	if err := settlePieces(ctx, tr); err != nil {
		return err
	}
	if !tr.Complete().Bool() {
		return ErrPieceMismatch
	}
	return nil
}

// Fetch downloads a torrent by info hash into dir. The torrent's metadata is
// checked before storage is opened, so a hostile file list cannot write
// outside dir.
func (r *Real) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(FetchProgress)) error {
	r.mu.Lock()
	client := r.torrent
	dataDir := r.dataDir
	closed := r.closed
	existingDir := r.dirs[infoHash]
	r.mu.Unlock()
	if closed || client == nil {
		return errors.New("swarm: client is not running")
	}
	target, err := confineDir(dataDir, dir)
	if err != nil {
		return err
	}
	if existingDir != "" && existingDir != target {
		return fmt.Errorf("swarm: torrent is already open in %s", existingDir)
	}

	torrentStorage := r.newStorage(target)
	tr, isNew := client.AddTorrentOpt(torrent.AddTorrentOpts{
		InfoHash:         metainfo.Hash(infoHash),
		Storage:          torrentStorage,
		DeferStorageOpen: true,
	})
	if !isNew {
		_ = torrentStorage.Close()
	} else {
		r.track(infoHash, target, torrentStorage)
	}

	if isNew {
		// The library announces in the background, but a fetch needs peers
		// before it can obtain metadata. Look them up now; a DHT error is
		// not fatal because the library keeps trying in the background.
		lookupCtx, cancelLookup := context.WithCancel(ctx)
		defer cancelLookup()
		go func() {
			r.addPeersFromDHT(lookupCtx, tr, infoHash)
		}()
	}
	addPeerAddresses(tr, r.messages.hinted(infoHash))

	select {
	case <-tr.GotInfo():
	case <-ctx.Done():
		return ctx.Err()
	}
	info := tr.Info()
	if info == nil {
		return errors.New("swarm: torrent metadata is unavailable")
	}
	if _, err := newTorrentLayout(info); err != nil {
		if isNew {
			tr.Drop()
			r.forget(infoHash)
		}
		return err
	}
	if isNew {
		if err := tr.OpenStorage(ctx, torrentStorage); err != nil {
			return err
		}
	}

	selected, err := selectTorrentFiles(tr, files)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		tr.DownloadAll()
	} else {
		for _, file := range selected {
			file.Download()
		}
	}
	return waitForFiles(ctx, target, selected, progress)
}

// FetchMetadata downloads only the torrent metadata for infoHash. It opens
// no data storage and writes no data file. A newly added torrent is dropped
// before returning; an already open torrent is left alone.
func (r *Real) FetchMetadata(ctx context.Context, infoHash [20]byte) (Torrent, error) {
	r.mu.Lock()
	client := r.torrent
	closed := r.closed
	r.mu.Unlock()
	if closed || client == nil {
		return Torrent{}, errors.New("swarm: client is not running")
	}

	tr, isNew := client.AddTorrentOpt(torrent.AddTorrentOpts{
		InfoHash:         metainfo.Hash(infoHash),
		DeferStorageOpen: true,
	})
	if isNew {
		defer tr.Drop()
		tr.DisallowDataDownload()
		lookupCtx, cancelLookup := context.WithCancel(ctx)
		defer cancelLookup()
		go r.addPeersFromDHT(lookupCtx, tr, infoHash)
	}
	addPeerAddresses(tr, r.messages.hinted(infoHash))

	select {
	case <-tr.GotInfo():
	case <-ctx.Done():
		return Torrent{}, ctx.Err()
	}
	mi := tr.Metainfo()
	if len(mi.InfoBytes) == 0 {
		return Torrent{}, errors.New("swarm: torrent metadata is unavailable")
	}
	metadata, err := bencode.Marshal(mi)
	if err != nil {
		return Torrent{}, fmt.Errorf("swarm: encode torrent metadata: %w", err)
	}
	if err := VerifyMetadata(metadata, infoHash); err != nil {
		return Torrent{}, err
	}
	result := Torrent{Metadata: metadata}
	copy(result.InfoHash[:], infoHash[:])
	return result, nil
}

// StopSeeding stops uploading a torrent and closes its connections, but keeps
// its files. A peer that connects again stays choked.
func (r *Real) StopSeeding(infoHash [20]byte) error {
	tr, err := r.torrentFor(infoHash)
	if err != nil {
		return err
	}
	tr.DisallowDataUpload()
	tr.SetMaxEstablishedConns(tr.SetMaxEstablishedConns(0))
	return nil
}

// StopSeedingFrom stops uploading a torrent only when it is open in dir.
func (r *Real) StopSeedingFrom(infoHash [20]byte, dir string) error {
	r.mu.Lock()
	client := r.torrent
	dataDir := r.dataDir
	recorded := r.dirs[infoHash]
	closed := r.closed
	r.mu.Unlock()
	if closed || client == nil {
		return errors.New("swarm: client is not running")
	}
	target, err := confineDir(dataDir, dir)
	if err != nil {
		return err
	}
	if recorded == "" || recorded != target {
		return ErrTorrentNotFound
	}
	tr, ok := client.Torrent(metainfo.Hash(infoHash))
	if !ok {
		return ErrTorrentNotFound
	}
	tr.DisallowDataUpload()
	return nil
}

// Remove drops a torrent and deletes its files from the directory it was
// seeded or fetched into.
func (r *Real) Remove(infoHash [20]byte) error {
	return r.removeAt(infoHash, "", false)
}

// RemoveFrom drops a torrent and deletes its files only when it is open in
// dir.
func (r *Real) RemoveFrom(infoHash [20]byte, dir string) error {
	r.mu.Lock()
	dataDir := r.dataDir
	r.mu.Unlock()
	target, err := confineDir(dataDir, dir)
	if err != nil {
		return err
	}
	return r.removeAt(infoHash, target, true)
}

func (r *Real) removeAt(infoHash [20]byte, dir string, requireDir bool) error {
	r.mu.Lock()
	client := r.torrent
	recorded := r.dirs[infoHash]
	closed := r.closed
	r.mu.Unlock()
	if closed || client == nil {
		return errors.New("swarm: client is not running")
	}
	tr, ok := client.Torrent(metainfo.Hash(infoHash))
	if !ok {
		return ErrTorrentNotFound
	}
	if recorded == "" {
		if requireDir {
			return ErrTorrentNotFound
		}
		return errors.New("swarm: no directory is recorded for this torrent")
	}
	if requireDir && recorded != dir {
		return ErrTorrentNotFound
	}
	info := tr.Info()
	if info == nil {
		return errors.New("swarm: torrent metadata is unavailable")
	}
	layout, err := newTorrentLayout(info)
	if err != nil {
		return err
	}
	tr.Drop()
	err = removeTorrentFiles(recorded, layout)
	r.forget(infoHash)
	return err
}

// Release drops a torrent from the client but keeps its files, only when it
// is open in dir.
func (r *Real) Release(infoHash [20]byte, dir string) error {
	r.mu.Lock()
	client := r.torrent
	dataDir := r.dataDir
	recorded := r.dirs[infoHash]
	closed := r.closed
	r.mu.Unlock()
	if closed || client == nil {
		return errors.New("swarm: client is not running")
	}
	target, err := confineDir(dataDir, dir)
	if err != nil {
		return err
	}
	if recorded == "" || recorded != target {
		return ErrTorrentNotFound
	}
	tr, ok := client.Torrent(metainfo.Hash(infoHash))
	if !ok {
		return ErrTorrentNotFound
	}
	tr.Drop()
	r.forget(infoHash)
	return nil
}

// Peers lists the torrent's connected peers.
func (r *Real) Peers(infoHash [20]byte) ([]Peer, error) {
	tr, err := r.torrentFor(infoHash)
	if err != nil {
		return nil, err
	}
	info := tr.Info()
	claims := make(map[string]bool)
	for _, peerConn := range tr.PeerConns() {
		// Without the metadata, the number of pieces is unknown, and asking for it panics.
		all := false
		if info != nil {
			pieces := peerConn.PeerPieces()
			all = pieces != nil && pieces.GetCardinality() == uint64(tr.NumPieces())
		}
		address := peerConn.RemoteAddr.String()
		claims[address] = claims[address] || all
	}
	peers := make([]Peer, 0, len(claims))
	for address, all := range claims {
		peers = append(peers, Peer{Address: address, ClaimsAll: all})
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].Address < peers[j].Address })
	return peers, nil
}

// FindPeers looks up peers for infoHash in the DHT.
func (r *Real) FindPeers(ctx context.Context, infoHash [20]byte) ([]string, error) {
	r.mu.Lock()
	server := r.server
	closed := r.closed
	r.mu.Unlock()
	if closed || server == nil {
		return nil, errors.New("swarm: DHT is not running")
	}
	traversal, err := server.AnnounceTraversal(infoHash)
	if err != nil {
		return nil, err
	}
	defer traversal.Close()

	addresses := make(map[string]bool)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case values, ok := <-traversal.Peers:
			if !ok {
				if traversal.TraversalStats().NumResponses == 0 {
					return nil, ErrNoDHTAnswer
				}
				return sortedStrings(addresses), nil
			}
			for _, peer := range values.Peers {
				addresses[peer.String()] = true
			}
		}
	}
}

// Announce announces infoHash to the DHT.
func (r *Real) Announce(ctx context.Context, infoHash [20]byte) error {
	r.mu.Lock()
	server := r.server
	client := r.torrent
	closed := r.closed
	r.mu.Unlock()
	if closed || server == nil || client == nil {
		return errors.New("swarm: client is not running")
	}
	port := client.LocalPort()
	if port == 0 {
		return errors.New("swarm: client has no listen port")
	}
	traversal, err := server.AnnounceTraversal(infoHash, dht.AnnouncePeer(dht.AnnouncePeerOpts{Port: port}))
	if err != nil {
		return err
	}
	defer traversal.Close()
	// The traversal writes peer values to an unbuffered channel. Drain it
	// so the traversal can finish and announce to the closest nodes.
	go func() {
		for range traversal.Peers {
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-traversal.Finished():
		return nil
	}
}

// Verify re-hashes every piece and returns the indexes that are incomplete or
// failed their hash.
func (r *Real) Verify(ctx context.Context, infoHash [20]byte) ([]int, error) {
	tr, err := r.torrentFor(infoHash)
	if err != nil {
		return nil, err
	}
	if tr.Info() == nil {
		return nil, errors.New("swarm: torrent metadata is unavailable")
	}
	tr.DisallowDataDownload()
	defer tr.AllowDataDownload()
	if err := tr.VerifyDataContext(ctx); err != nil {
		return nil, err
	}
	if err := settlePieces(ctx, tr); err != nil {
		return nil, err
	}
	var failed []int
	for i := 0; i < tr.NumPieces(); i++ {
		state := tr.PieceState(i)
		if !state.Ok || !state.Complete {
			failed = append(failed, i)
		}
	}
	return failed, nil
}

// addPeersFromDHT looks a torrent's peers up once. The library's announcer looks
// again later. A read-only client has no announcer, so it repeats the lookup here
// until ctx ends.
func (r *Real) addPeersFromDHT(ctx context.Context, tr *torrent.Torrent, infoHash [20]byte) {
	for {
		addresses, err := r.FindPeers(ctx, infoHash)
		if err == nil {
			addPeerAddresses(tr, addresses)
		}
		if !r.readOnly {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(readOnlyLookupInterval):
		}
	}
}

func (r *Real) torrentFor(infoHash [20]byte) (*torrent.Torrent, error) {
	r.mu.Lock()
	client := r.torrent
	closed := r.closed
	r.mu.Unlock()
	if closed || client == nil {
		return nil, errors.New("swarm: client is not running")
	}
	tr, ok := client.Torrent(metainfo.Hash(infoHash))
	if !ok {
		return nil, ErrTorrentNotFound
	}
	return tr, nil
}

func (r *Real) track(infoHash [20]byte, dir string, storage storage.ClientImplCloser) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dirs[infoHash] = dir
	r.storages[infoHash] = storage
}

func (r *Real) forget(infoHash [20]byte) {
	r.mu.Lock()
	storage := r.storages[infoHash]
	delete(r.dirs, infoHash)
	delete(r.storages, infoHash)
	r.mu.Unlock()
	if storage != nil {
		_ = storage.Close()
	}
}

// newStorage is newFileStorage for a folder inside the data directory. The
// library creates missing folders as it writes, so every write first checks
// that the data directory is still the one the client started with.
func (r *Real) newStorage(dir string) storage.ClientImplCloser {
	return presentStorage{newFileStorage(dir), r.checkDataDir}
}

func (r *Real) checkDataDir() error {
	info, err := os.Stat(r.dataDir)
	if err != nil {
		return fmt.Errorf("swarm: data directory has disappeared: %w", err)
	}
	if !os.SameFile(info, r.dataDirInfo) {
		return fmt.Errorf("swarm: data directory %s was replaced", r.dataDir)
	}
	return nil
}

type presentStorage struct {
	storage.ClientImplCloser
	check func() error
}

func (s presentStorage) OpenTorrent(ctx context.Context, info *metainfo.Info, infoHash metainfo.Hash) (storage.TorrentImpl, error) {
	if err := s.check(); err != nil {
		return storage.TorrentImpl{}, err
	}
	opened, err := s.ClientImplCloser.OpenTorrent(ctx, info, infoHash)
	if err != nil {
		return opened, err
	}
	piece := opened.Piece
	opened.Piece = func(p metainfo.Piece) storage.PieceImpl {
		return presentPiece{piece(p).(filePiece), s.check}
	}
	return opened, nil
}

// filePiece is what the library's file storage returns. WriterTo is its
// optional fast path for hashing.
type filePiece interface {
	storage.PieceImpl
	io.WriterTo
}

type presentPiece struct {
	filePiece
	check func() error
}

func (p presentPiece) WriteAt(data []byte, offset int64) (int, error) {
	if err := p.check(); err != nil {
		return 0, err
	}
	return p.filePiece.WriteAt(data, offset)
}

func newFileStorage(dir string) storage.ClientImplCloser {
	return storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir: dir,
		FilePathMaker: func(opts storage.FilePathMakerOpts) string {
			if len(opts.Info.Files) == 0 {
				return opts.Info.BestName()
			}
			return filepath.Join(opts.File.BestPath()...)
		},
	})
}

func selectTorrentFiles(tr *torrent.Torrent, names []string) ([]*torrent.File, error) {
	all := tr.Files()
	if len(names) == 0 {
		return all, nil
	}
	byName := make(map[string]*torrent.File, len(all))
	for _, file := range all {
		byName[file.DisplayPath()] = file
	}
	if info := tr.Info(); info != nil && len(info.Files) > 0 {
		for _, file := range all {
			key := info.BestName() + "/" + file.DisplayPath()
			if _, exists := byName[key]; !exists {
				byName[key] = file
			}
		}
	}
	selected := make([]*torrent.File, 0, len(names))
	seen := make(map[*torrent.File]bool, len(names))
	for _, name := range names {
		file := byName[name]
		if file == nil {
			return nil, fmt.Errorf("swarm: file %q is not in the torrent", name)
		}
		if !seen[file] {
			selected = append(selected, file)
			seen[file] = true
		}
	}
	return selected, nil
}

func waitForFiles(ctx context.Context, dir string, files []*torrent.File, progress func(FetchProgress)) error {
	var total int64
	for _, file := range files {
		total += file.Length()
	}
	if progress != nil {
		progress(FetchProgress{BytesTotal: total})
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var completed int64
		done := true
		for _, file := range files {
			verified, ready := fileProgress(dir, file)
			completed += verified
			done = done && ready
		}
		if progress != nil {
			progress(FetchProgress{BytesCompleted: completed, BytesTotal: total})
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// fileProgress returns the bytes of file in pieces that passed their hash
// check, and whether every piece covering file is complete and storage has
// promoted the file from its .part name to the final path. It does not use the
// library's BytesCompleted, which also counts chunks not yet checked.
func fileProgress(dir string, file *torrent.File) (verified int64, ready bool) {
	for _, piece := range file.State() {
		if piece.Ok && piece.Complete {
			// Bytes is only the part of the piece that lies in this file.
			verified += piece.Bytes
		}
	}
	if verified != file.Length() {
		return verified, false
	}
	path := filepath.Join(dir, filepath.FromSlash(file.DisplayPath()))
	info, err := os.Stat(path)
	return verified, err == nil && info.Mode().IsRegular() && info.Size() == file.Length()
}

func settlePieces(ctx context.Context, tr *torrent.Torrent) error {
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	var quiet time.Time
	for {
		pending := false
		for i := 0; i < tr.NumPieces(); i++ {
			state := tr.PieceState(i)
			if state.Checking || state.Hashing || state.QueuedForHash || state.Marking {
				pending = true
				break
			}
		}
		if pending {
			quiet = time.Time{}
		} else {
			if quiet.IsZero() {
				quiet = time.Now()
			}
			if time.Since(quiet) >= 20*time.Millisecond {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func removeTorrentFiles(dir string, layout *torrentLayout) error {
	var firstErr error
	directories := make(map[string]bool)
	for _, file := range layout.files {
		path, err := resolveTorrentPath(dir, file.path)
		if err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
		if err := os.Remove(path + ".part"); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
		directories[filepath.Dir(path)] = true
	}
	list := make([]string, 0, len(directories))
	for directory := range directories {
		if directory != dir && pathInside(dir, directory) {
			list = append(list, directory)
		}
	}
	sort.Slice(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	for _, directory := range list {
		_ = os.Remove(directory)
	}
	return firstErr
}

func sortedStrings(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// PutMutable stores a mutable item. The caller has signed
// SigningBytes(salt, seq, value) with the private half of publicKey.
func (r *Real) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	if err := checkMutable(publicKey, salt, seq, value, signature); err != nil {
		return err
	}
	if r.server == nil {
		return errors.New("swarm: DHT is not running")
	}
	target := bep44.MakeMutableTarget(publicKey, salt)
	p := bep44.Put{
		V:    bencode.Bytes(value),
		K:    &publicKey,
		Salt: salt,
		Seq:  seq,
		Sig:  signature,
	}
	_, err := putBEP44(ctx, target, r.server, salt, func(int64) bep44.Put { return p })
	if sequenceRefused(err) {
		return fmt.Errorf("%w: %w", ErrSequenceNotNewer, err)
	}
	return err
}

// sequenceRefused reports whether a put that no storage node accepted was
// refused by at least one of them for its sequence number. The library joins
// one error per node. One refusal is enough, because the other nodes may
// only have timed out. The put still failed, so callers must not count it as
// one that succeeded.
func sequenceRefused(err error) bool {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		return slices.ContainsFunc(joined.Unwrap(), sequenceRefused)
	}
	// A remote node's refusal is a pointer; the library's own store, which it
	// checks before it sends, returns a value.
	var remote *krpc.Error
	if errors.As(err, &remote) {
		return remote.Code == krpc.ErrorCodeSequenceNumberLessThanCurrent
	}
	var local krpc.Error
	return errors.As(err, &local) && local.Code == krpc.ErrorCodeSequenceNumberLessThanCurrent
}

// GetMutable returns the highest-sequence mutable item stored for publicKey
// and salt. An item whose signature does not verify is not returned.
func (r *Real) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if r.server == nil {
		return nil, 0, [64]byte{}, errors.New("swarm: DHT is not running")
	}
	target := bep44.MakeMutableTarget(publicKey, salt)
	res, _, err := getBEP44(ctx, target, r.server, nil, salt)
	if err != nil {
		return nil, 0, [64]byte{}, getError(err)
	}
	if !res.Mutable {
		return nil, 0, [64]byte{}, ErrNotFound
	}
	if !verifyMutable(publicKey, salt, res.Seq, res.V, res.Sig) {
		return nil, 0, [64]byte{}, ErrInvalidSignature
	}
	return res.V, res.Seq, res.Sig, nil
}

// PutImmutable stores an immutable item and returns its target.
func (r *Real) PutImmutable(ctx context.Context, value []byte) ([20]byte, error) {
	if len(value) > MaxValueSize {
		return [20]byte{}, ErrValueTooBig
	}
	if r.server == nil {
		return [20]byte{}, errors.New("swarm: DHT is not running")
	}
	target := sha1.Sum(value)
	p := bep44.Put{V: bencode.Bytes(value)}
	_, err := putBEP44(ctx, target, r.server, nil, func(int64) bep44.Put { return p })
	return target, err
}

// GetImmutable returns the immutable item stored at target.
func (r *Real) GetImmutable(ctx context.Context, target [20]byte) ([]byte, error) {
	if r.server == nil {
		return nil, errors.New("swarm: DHT is not running")
	}
	res, _, err := getBEP44(ctx, target, r.server, nil, nil)
	if err != nil {
		return nil, getError(err)
	}
	if res.Mutable || sha1.Sum(res.V) != target {
		return nil, ErrNotFound
	}
	return res.V, nil
}

// getError maps the library's plain "value not found" error to ErrNotFound and
// leaves transport and context errors alone.
func getError(err error) error {
	if err.Error() == "value not found" {
		return ErrNotFound
	}
	return err
}
