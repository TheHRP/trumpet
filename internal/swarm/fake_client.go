package swarm

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"

	"github.com/anacrolix/torrent/metainfo"
)

// FakeClientConfig configures one fake client in a FakeSwarm.
type FakeClientConfig struct {
	// DataDir is the client's data directory. Every file the client writes
	// is inside it.
	DataDir string
	// Port is the client's BitTorrent and DHT port. 0 uses DefaultPort.
	Port int
	// IP is the address other fake clients see for this one. The default is
	// 127.0.0.1. It is settable so tests can model distinct network
	// addresses.
	IP string
}

type fakeConn struct {
	infoHash [20]byte
	a        *FakeClient
	b        *FakeClient
}

type fakeSwarmTorrent struct {
	metadata []byte
	info     *metainfo.Info
	layout   *torrentLayout
	sources  map[*FakeClient]struct{}
}

// FakeSwarm is an in-memory swarm. Several fake clients created from one
// FakeSwarm share torrents, see each other as peers and share a BEP 44 DHT.
// It uses no network.
type FakeSwarm struct {
	// DHT is the shared BEP 44 store.
	DHT *Fake

	mu       sync.RWMutex
	clients  map[*FakeClient]struct{}
	torrents map[[20]byte]*fakeSwarmTorrent
	dhtPeers map[[20]byte]map[string]struct{}
	conns    map[fakeConn]struct{}
	links    map[fakeLink]struct{}
}

// NewFakeSwarm returns an empty in-memory swarm.
func NewFakeSwarm() *FakeSwarm {
	s := &FakeSwarm{
		DHT:      NewFake(),
		clients:  make(map[*FakeClient]struct{}),
		torrents: make(map[[20]byte]*fakeSwarmTorrent),
		dhtPeers: make(map[[20]byte]map[string]struct{}),
		conns:    make(map[fakeConn]struct{}),
		links:    make(map[fakeLink]struct{}),
	}
	s.DHT.swarmOnce.Do(func() { s.DHT.swarmNet = s })
	return s
}

// NewClient creates and starts a fake client in this swarm.
func (s *FakeSwarm) NewClient(cfg FakeClientConfig) *FakeClient {
	port := cfg.Port
	if port == 0 {
		port = DefaultPort
	}
	ip := cfg.IP
	if ip == "" {
		ip = "127.0.0.1"
	}
	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = "."
	}
	client := &FakeClient{
		Fake:          s.DHT,
		swarm:         s,
		dataDir:       dataDir,
		port:          port,
		ip:            ip,
		torrents:      make(map[[20]byte]*fakeClientTorrent),
		fetchedPieces: make(map[[20]byte]int),
		handlers:      make(map[[20]byte]map[string]MessageHandler),
	}
	s.mu.Lock()
	s.clients[client] = struct{}{}
	s.mu.Unlock()
	return client
}

// FakeClient is one in-memory client. It embeds the shared Fake, so all BEP
// 44 operations are available and share the swarm's DHT.
type FakeClient struct {
	*Fake

	swarm *FakeSwarm

	mu       sync.RWMutex
	dataDir  string
	port     int
	ip       string
	closed   bool
	torrents map[[20]byte]*fakeClientTorrent

	blockBehavior FakeBlockBehavior
	blockRequests []BlockRequest
	seedMu        sync.Mutex
	fetchedPieces map[[20]byte]int
	handlers      map[[20]byte]map[string]MessageHandler
}

type fakeClientTorrent struct {
	metadata []byte
	layout   *torrentLayout
	dir      string
	seeding  bool
	pieces   []bool
}

var (
	_ Client         = (*FakeClient)(nil)
	_ FollowerClient = (*FakeClient)(nil)
)

// PiecesFetched returns how many piece payloads this client downloaded from
// peers for infoHash. Pieces already present and verified on disk are not
// counted, which lets tests prove that immutable index bytes were reused.
func (c *FakeClient) PiecesFetched(infoHash [20]byte) int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fetchedPieces[infoHash]
}

// NewClient creates a fake client that shares f's BEP 44 store and the same
// in-memory swarm as every other client made from f.
func (f *Fake) NewClient(cfg FakeClientConfig) *FakeClient {
	f.swarmOnce.Do(func() {
		f.swarmNet = NewFakeSwarm()
		f.swarmNet.DHT = f
	})
	return f.swarmNet.NewClient(cfg)
}

// SetIP changes the address other fake clients see for this one.
func (c *FakeClient) SetIP(ip string) {
	c.mu.Lock()
	c.ip = ip
	c.mu.Unlock()
}

// Close stops the fake client. Files stay on disk.
func (c *FakeClient) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()

	c.swarm.mu.Lock()
	delete(c.swarm.clients, c)
	for conn := range c.swarm.conns {
		if conn.a == c || conn.b == c {
			delete(c.swarm.conns, conn)
		}
	}
	for link := range c.swarm.links {
		if link.a == c || link.b == c {
			delete(c.swarm.links, link)
		}
	}
	for _, torrent := range c.swarm.torrents {
		delete(torrent.sources, c)
	}
	c.swarm.mu.Unlock()
}

// ListeningPort returns the fake client's configured port.
func (c *FakeClient) ListeningPort() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.port
}

func (c *FakeClient) checkOpen() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return errors.New("swarm: client is closed")
	}
	return nil
}

func (c *FakeClient) address() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return joinFakeAddress(c.ip, c.port)
}

func joinFakeAddress(ip string, port int) string {
	if ip == "" {
		ip = "127.0.0.1"
	}
	if port == 0 {
		port = DefaultPort
	}
	return net.JoinHostPort(ip, strconv.Itoa(port))
}

// Create builds a public v1 torrent from dir.
func (c *FakeClient) Create(ctx context.Context, dir string, pieceLength int64) (Torrent, error) {
	return c.create(ctx, dir, "", pieceLength)
}

// CreateNamed builds a public v1 torrent from dir with name as the info
// dictionary's name.
func (c *FakeClient) CreateNamed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if name == "" {
		return Torrent{}, errors.New("swarm: torrent name is empty")
	}
	return c.create(ctx, dir, name, pieceLength)
}

func (c *FakeClient) create(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if err := ctx.Err(); err != nil {
		return Torrent{}, err
	}
	if err := c.checkOpen(); err != nil {
		return Torrent{}, err
	}
	t, _, err := buildNamedTorrent(dir, name, pieceLength)
	return t, err
}

// Seed builds a public v1 torrent from dir and seeds it from dir.
func (c *FakeClient) Seed(ctx context.Context, dir string, pieceLength int64) (Torrent, error) {
	return c.seed(ctx, dir, "", pieceLength)
}

// SeedNamed builds a public v1 torrent from dir with name as the info
// dictionary's name and seeds it from dir.
func (c *FakeClient) SeedNamed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if name == "" {
		return Torrent{}, errors.New("swarm: torrent name is empty")
	}
	return c.seed(ctx, dir, name, pieceLength)
}

func (c *FakeClient) seed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if err := ctx.Err(); err != nil {
		return Torrent{}, err
	}
	if err := c.checkOpen(); err != nil {
		return Torrent{}, err
	}
	c.seedMu.Lock()
	defer c.seedMu.Unlock()
	target, err := confineDir(c.dataDir, dir)
	if err != nil {
		return Torrent{}, err
	}
	t, info, err := buildNamedTorrent(target, name, pieceLength)
	if err != nil {
		return Torrent{}, err
	}
	layout, err := newTorrentLayout(info)
	if err != nil {
		return Torrent{}, err
	}
	pieces := make([]bool, len(layout.pieces))
	for i := range pieces {
		pieces[i] = true
	}
	if err := c.register(t, info, layout, target, pieces, true); err != nil {
		return Torrent{}, err
	}
	return t, nil
}

// Metadata returns the public .torrent metadata for a torrent this fake
// client already knows.
func (c *FakeClient) Metadata(infoHash [20]byte) (Torrent, bool, error) {
	if err := c.checkOpen(); err != nil {
		return Torrent{}, false, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	local := c.torrents[infoHash]
	if local == nil {
		return Torrent{}, false, nil
	}
	return Torrent{InfoHash: infoHash, Metadata: bytes.Clone(local.metadata)}, true, nil
}

// SeedTorrent adds a torrent from its public .torrent metadata and seeds the
// files already present in dir. It verifies every piece before becoming a
// source, so a corrupted copy is never served.
func (c *FakeClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (Torrent, error) {
	return c.seedTorrent(ctx, metadata, dir, true)
}

// ResumeSeeding is SeedTorrent without hashing the pieces.
func (c *FakeClient) ResumeSeeding(ctx context.Context, metadata []byte, dir string) (Torrent, error) {
	return c.seedTorrent(ctx, metadata, dir, false)
}

func (c *FakeClient) seedTorrent(ctx context.Context, metadata []byte, dir string, hash bool) (Torrent, error) {
	if err := ctx.Err(); err != nil {
		return Torrent{}, err
	}
	if err := c.checkOpen(); err != nil {
		return Torrent{}, err
	}
	c.seedMu.Lock()
	defer c.seedMu.Unlock()

	target, err := confineDir(c.dataDir, dir)
	if err != nil {
		return Torrent{}, err
	}
	info, err := parseMetadata(metadata)
	if err != nil {
		return Torrent{}, err
	}
	layout, err := newTorrentLayout(info)
	if err != nil {
		return Torrent{}, err
	}
	infoHash, err := MetadataInfoHash(metadata)
	if err != nil {
		return Torrent{}, err
	}

	c.mu.RLock()
	existing := c.torrents[infoHash]
	c.mu.RUnlock()
	if existing != nil && existing.dir != target {
		return Torrent{}, fmt.Errorf("%w: torrent is already open in %s", ErrTorrentNotFound, existing.dir)
	}

	pieces := make([]bool, len(layout.pieces))
	for piece := range layout.pieces {
		if err := ctx.Err(); err != nil {
			return Torrent{}, err
		}
		data, err := readPiece(layout, target, piece)
		if err != nil || hash && sha1.Sum(data) != layout.pieces[piece] {
			if existing != nil {
				c.swarm.mu.Lock()
				if swarmTorrent := c.swarm.torrents[infoHash]; swarmTorrent != nil {
					delete(swarmTorrent.sources, c)
				}
				c.swarm.mu.Unlock()
				c.mu.Lock()
				if local := c.torrents[infoHash]; local != nil {
					local.seeding = false
					if piece < len(local.pieces) {
						local.pieces[piece] = false
					}
				}
				c.mu.Unlock()
			}
			return Torrent{}, ErrPieceMismatch
		}
		pieces[piece] = true
	}
	torrent := Torrent{InfoHash: infoHash, Metadata: bytes.Clone(metadata)}
	if err := c.register(torrent, info, layout, target, pieces, true); err != nil {
		return Torrent{}, err
	}
	return torrent, nil
}

func (c *FakeClient) register(t Torrent, info *metainfo.Info, layout *torrentLayout, dir string, pieces []bool, seeding bool) error {
	c.swarm.mu.Lock()
	swarmTorrent := c.swarm.torrents[t.InfoHash]
	if swarmTorrent == nil {
		swarmTorrent = &fakeSwarmTorrent{
			metadata: bytes.Clone(t.Metadata),
			info:     info,
			layout:   layout,
			sources:  make(map[*FakeClient]struct{}),
		}
		c.swarm.torrents[t.InfoHash] = swarmTorrent
	} else if !bytes.Equal(swarmTorrent.metadata, t.Metadata) {
		c.swarm.mu.Unlock()
		return errors.New("swarm: info hash collision in the fake swarm")
	}
	if seeding {
		swarmTorrent.sources[c] = struct{}{}
	}
	c.swarm.mu.Unlock()

	c.mu.Lock()
	if existing := c.torrents[t.InfoHash]; existing != nil {
		existing.metadata = bytes.Clone(t.Metadata)
		existing.layout = layout
		existing.dir = dir
		existing.pieces = pieces
		existing.seeding = seeding
	} else {
		c.torrents[t.InfoHash] = &fakeClientTorrent{
			metadata: bytes.Clone(t.Metadata),
			layout:   layout,
			dir:      dir,
			seeding:  seeding,
			pieces:   pieces,
		}
	}
	c.mu.Unlock()
	c.meet(t.InfoHash)
	return nil
}

// Fetch downloads a torrent into dir. The fake copies pieces from the fake
// clients that seed them and verifies every piece against the metadata.
func (c *FakeClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(FetchProgress)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.checkOpen(); err != nil {
		return err
	}
	target, err := confineDir(c.dataDir, dir)
	if err != nil {
		return err
	}

	c.swarm.mu.RLock()
	swarmTorrent := c.swarm.torrents[infoHash]
	var sources []*FakeClient
	if swarmTorrent != nil {
		for source := range swarmTorrent.sources {
			if source != c {
				sources = append(sources, source)
			}
		}
	}
	c.swarm.mu.RUnlock()
	if swarmTorrent == nil {
		return ErrTorrentNotFound
	}
	layout, err := newTorrentLayout(swarmTorrent.info)
	if err != nil {
		return err
	}
	selected, err := layout.selectedFiles(files)
	if err != nil {
		return err
	}
	total := layout.selectedBytes(selected)

	c.mu.Lock()
	local := c.torrents[infoHash]
	if local != nil && local.dir != target {
		c.mu.Unlock()
		return fmt.Errorf("swarm: torrent is already open in %s", local.dir)
	}
	if local == nil {
		local = &fakeClientTorrent{
			metadata: bytes.Clone(swarmTorrent.metadata),
			layout:   layout,
			dir:      target,
			seeding:  true,
			pieces:   make([]bool, len(layout.pieces)),
		}
		c.torrents[infoHash] = local
	} else {
		local.layout = layout
		local.seeding = true
	}
	c.mu.Unlock()
	c.meet(infoHash)

	report := func() {
		if progress == nil {
			return
		}
		c.mu.RLock()
		pieces := append([]bool(nil), local.pieces...)
		c.mu.RUnlock()
		progress(FetchProgress{
			BytesCompleted: layout.completedBytes(pieces, selected),
			BytesTotal:     total,
		})
	}

	// The library creates zero-length files when it opens storage. Do the
	// same before any piece is written.
	for _, i := range selected {
		if layout.files[i].length != 0 {
			continue
		}
		path, err := resolveTorrentPath(target, layout.files[i].path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			return err
		}
	}

	needed := layout.neededPieces(selected)
	// A caller may have placed bytes in dir before fetching (the follower
	// copies the previous index version's immutable files). Mark a piece
	// complete when the bytes on disk already match its hash, so they are not
	// fetched again. The real library reuses by path and length; the fake
	// checks content as well.
	for _, piece := range needed {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.mu.RLock()
		have := piece < len(local.pieces) && local.pieces[piece]
		c.mu.RUnlock()
		if have {
			continue
		}
		data, err := readPiece(layout, target, piece)
		if err != nil || sha1.Sum(data) != layout.pieces[piece] {
			continue
		}
		c.mu.Lock()
		local.pieces[piece] = true
		c.mu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	report()

	for _, piece := range needed {
		c.mu.RLock()
		have := piece < len(local.pieces) && local.pieces[piece]
		c.mu.RUnlock()
		if have {
			continue
		}
		var data []byte
		var source *FakeClient
		for _, candidate := range sources {
			pieceBytes, err := candidate.pieceBytes(infoHash, piece)
			if err == nil {
				data = pieceBytes
				source = candidate
				break
			}
		}
		if source == nil {
			return ErrNoPeer
		}
		if err := writePiece(layout, target, piece, data); err != nil {
			return err
		}
		c.mu.Lock()
		local.pieces[piece] = true
		if c.fetchedPieces == nil {
			c.fetchedPieces = make(map[[20]byte]int)
		}
		c.fetchedPieces[infoHash]++
		c.mu.Unlock()
		c.connect(infoHash, source)
		report()
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	c.swarm.mu.Lock()
	if swarmTorrent = c.swarm.torrents[infoHash]; swarmTorrent != nil {
		swarmTorrent.sources[c] = struct{}{}
	}
	c.swarm.mu.Unlock()
	if progress != nil {
		progress(FetchProgress{BytesCompleted: total, BytesTotal: total})
	}
	return nil
}

// FetchMetadata returns the metadata the fake swarm holds for infoHash. It
// writes nothing. The metadata is verified against infoHash before it is
// returned, as in the real client.
func (c *FakeClient) FetchMetadata(ctx context.Context, infoHash [20]byte) (Torrent, error) {
	if err := ctx.Err(); err != nil {
		return Torrent{}, err
	}
	if err := c.checkOpen(); err != nil {
		return Torrent{}, err
	}
	c.swarm.mu.RLock()
	swarmTorrent := c.swarm.torrents[infoHash]
	var metadata []byte
	if swarmTorrent != nil {
		metadata = bytes.Clone(swarmTorrent.metadata)
	}
	c.swarm.mu.RUnlock()
	if swarmTorrent == nil {
		return Torrent{}, ErrTorrentNotFound
	}
	if err := VerifyMetadata(metadata, infoHash); err != nil {
		return Torrent{}, err
	}
	result := Torrent{Metadata: metadata}
	copy(result.InfoHash[:], infoHash[:])
	return result, nil
}

// StopSeeding stops serving a torrent but keeps its files.
func (c *FakeClient) StopSeeding(infoHash [20]byte) error {
	if err := c.checkOpen(); err != nil {
		return err
	}
	c.mu.Lock()
	local := c.torrents[infoHash]
	if local != nil {
		local.seeding = false
	}
	c.mu.Unlock()
	if local == nil {
		return ErrTorrentNotFound
	}
	c.stopSource(infoHash)
	return nil
}

// StopSeedingFrom stops serving a torrent only when it is open in dir.
func (c *FakeClient) StopSeedingFrom(infoHash [20]byte, dir string) error {
	if err := c.checkOpen(); err != nil {
		return err
	}
	target, err := confineDir(c.dataDir, dir)
	if err != nil {
		return err
	}
	c.mu.Lock()
	local := c.torrents[infoHash]
	if local == nil || local.dir != target {
		c.mu.Unlock()
		return ErrTorrentNotFound
	}
	local.seeding = false
	c.mu.Unlock()
	c.stopSource(infoHash)
	return nil
}

// Remove drops a torrent and deletes its files.
func (c *FakeClient) Remove(infoHash [20]byte) error {
	return c.removeAt(infoHash, "", false)
}

// RemoveFrom drops a torrent and deletes its files only when it is open in
// dir.
func (c *FakeClient) RemoveFrom(infoHash [20]byte, dir string) error {
	target, err := confineDir(c.dataDir, dir)
	if err != nil {
		return err
	}
	return c.removeAt(infoHash, target, true)
}

func (c *FakeClient) removeAt(infoHash [20]byte, dir string, requireDir bool) error {
	if err := c.checkOpen(); err != nil {
		return err
	}
	c.mu.Lock()
	local := c.torrents[infoHash]
	if local == nil || (requireDir && local.dir != dir) {
		c.mu.Unlock()
		return ErrTorrentNotFound
	}
	delete(c.torrents, infoHash)
	c.mu.Unlock()
	c.detach(infoHash)
	info, err := parseMetadata(local.metadata)
	if err != nil {
		return err
	}
	layout, err := newTorrentLayout(info)
	if err != nil {
		return err
	}
	return removeTorrentFiles(local.dir, layout)
}

// Release drops a torrent from the client but keeps its files, only when it
// is open in dir.
func (c *FakeClient) Release(infoHash [20]byte, dir string) error {
	if err := c.checkOpen(); err != nil {
		return err
	}
	target, err := confineDir(c.dataDir, dir)
	if err != nil {
		return err
	}
	c.mu.Lock()
	local := c.torrents[infoHash]
	if local == nil || local.dir != target {
		c.mu.Unlock()
		return ErrTorrentNotFound
	}
	delete(c.torrents, infoHash)
	c.mu.Unlock()
	c.detach(infoHash)
	return nil
}

func (c *FakeClient) stopSource(infoHash [20]byte) {
	c.swarm.mu.Lock()
	if swarmTorrent := c.swarm.torrents[infoHash]; swarmTorrent != nil {
		delete(swarmTorrent.sources, c)
	}
	c.swarm.mu.Unlock()
}

func (c *FakeClient) detach(infoHash [20]byte) {
	c.swarm.mu.Lock()
	if swarmTorrent := c.swarm.torrents[infoHash]; swarmTorrent != nil {
		delete(swarmTorrent.sources, c)
	}
	for conn := range c.swarm.conns {
		if conn.infoHash == infoHash && (conn.a == c || conn.b == c) {
			delete(c.swarm.conns, conn)
		}
	}
	for link := range c.swarm.links {
		if link.infoHash == infoHash && (link.a == c || link.b == c) {
			delete(c.swarm.links, link)
		}
	}
	c.swarm.mu.Unlock()
}

// Peers lists the fake clients connected to this one for the torrent.
func (c *FakeClient) Peers(infoHash [20]byte) ([]Peer, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	c.mu.RLock()
	local := c.torrents[infoHash]
	c.mu.RUnlock()
	if local == nil {
		return nil, ErrTorrentNotFound
	}

	c.swarm.mu.RLock()
	othersSet := make(map[*FakeClient]bool)
	for conn := range c.swarm.conns {
		if conn.infoHash != infoHash {
			continue
		}
		if conn.a == c {
			othersSet[conn.b] = true
		}
		if conn.b == c {
			othersSet[conn.a] = true
		}
	}
	// In an in-memory swarm, two clients that hold the same torrent are
	// visible to each other even before a transfer.
	for client := range c.swarm.clients {
		if client != c {
			othersSet[client] = true
		}
	}
	c.swarm.mu.RUnlock()

	seen := make(map[string]bool)
	for other := range othersSet {
		other.mu.RLock()
		remote := other.torrents[infoHash]
		closed := other.closed
		ip := other.ip
		port := other.port
		all := false
		if remote != nil {
			all = len(remote.pieces) > 0
			for _, complete := range remote.pieces {
				if !complete {
					all = false
					break
				}
			}
		}
		other.mu.RUnlock()
		if !closed && remote != nil {
			address := joinFakeAddress(ip, port)
			seen[address] = seen[address] || all
		}
	}
	peers := make([]Peer, 0, len(seen))
	for address, all := range seen {
		peers = append(peers, Peer{Address: address, ClaimsAll: all})
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].Address < peers[j].Address })
	return peers, nil
}

// FindPeers returns the addresses announced for infoHash in the fake DHT.
func (c *FakeClient) FindPeers(ctx context.Context, infoHash [20]byte) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	c.swarm.mu.RLock()
	set := c.swarm.dhtPeers[infoHash]
	addresses := make(map[string]bool, len(set))
	for address := range set {
		addresses[address] = true
	}
	c.swarm.mu.RUnlock()
	return sortedStrings(addresses), nil
}

// Announce announces this fake client's address for infoHash.
func (c *FakeClient) Announce(ctx context.Context, infoHash [20]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.checkOpen(); err != nil {
		return err
	}
	address := c.address()
	c.swarm.mu.Lock()
	if c.swarm.dhtPeers[infoHash] == nil {
		c.swarm.dhtPeers[infoHash] = make(map[string]struct{})
	}
	c.swarm.dhtPeers[infoHash][address] = struct{}{}
	c.swarm.mu.Unlock()
	return nil
}

// Corrupt flips one byte in the client's stored copy of a piece. It is the
// fake's fault-injection hook: Verify will report the piece until the bytes
// are fetched again.
func (c *FakeClient) Corrupt(infoHash [20]byte, piece int) error {
	if err := c.checkOpen(); err != nil {
		return err
	}
	c.mu.RLock()
	local := c.torrents[infoHash]
	c.mu.RUnlock()
	if local == nil {
		return ErrTorrentNotFound
	}
	data, err := readPiece(local.layout, local.dir, piece)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("swarm: cannot corrupt an empty piece")
	}
	data[0] ^= 0xff
	return writePiece(local.layout, local.dir, piece, data)
}

// Verify re-hashes every piece from the fake client's files.
func (c *FakeClient) Verify(ctx context.Context, infoHash [20]byte) ([]int, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	c.mu.RLock()
	local := c.torrents[infoHash]
	c.mu.RUnlock()
	if local == nil {
		return nil, ErrTorrentNotFound
	}
	failed := []int{}
	for piece := range local.layout.pieces {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := readPiece(local.layout, local.dir, piece)
		ok := err == nil && sha1.Sum(data) == local.layout.pieces[piece]
		c.mu.Lock()
		local.pieces[piece] = ok
		c.mu.Unlock()
		if !ok {
			failed = append(failed, piece)
		}
	}
	return failed, nil
}

func (c *FakeClient) pieceBytes(infoHash [20]byte, piece int) ([]byte, error) {
	c.mu.RLock()
	local := c.torrents[infoHash]
	if local == nil || c.closed || !local.seeding || piece >= len(local.pieces) || !local.pieces[piece] {
		c.mu.RUnlock()
		return nil, ErrNoPeer
	}
	layout := local.layout
	dir := local.dir
	c.mu.RUnlock()
	data, err := readPiece(layout, dir, piece)
	if err != nil {
		return nil, err
	}
	if sha1.Sum(data) != layout.pieces[piece] {
		return nil, errors.New("swarm: stored piece does not match the torrent")
	}
	return data, nil
}

func (c *FakeClient) connect(infoHash [20]byte, other *FakeClient) {
	c.swarm.mu.Lock()
	c.swarm.conns[fakeConn{infoHash: infoHash, a: c, b: other}] = struct{}{}
	c.swarm.mu.Unlock()
}

func readPiece(layout *torrentLayout, dir string, piece int) ([]byte, error) {
	if piece < 0 || piece >= len(layout.pieces) {
		return nil, fmt.Errorf("swarm: piece %d is out of range", piece)
	}
	start := int64(piece) * layout.pieceLength
	end := start + layout.pieceLength
	if end > layout.total {
		end = layout.total
	}
	data := make([]byte, end-start)
	for _, file := range layout.files {
		fileStart := file.offset
		fileEnd := file.offset + file.length
		if fileEnd <= start || fileStart >= end {
			continue
		}
		from := max(start, fileStart)
		to := min(end, fileEnd)
		path, err := resolveTorrentPath(dir, file.path)
		if err != nil {
			return nil, err
		}
		handle, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		segment := data[from-start : to-start]
		n, readErr := handle.ReadAt(segment, from-fileStart)
		closeErr := handle.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		if n != len(segment) {
			return nil, io.ErrUnexpectedEOF
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	return data, nil
}

func writePiece(layout *torrentLayout, dir string, piece int, data []byte) error {
	if piece < 0 || piece >= len(layout.pieces) {
		return fmt.Errorf("swarm: piece %d is out of range", piece)
	}
	start := int64(piece) * layout.pieceLength
	end := start + int64(len(data))
	for _, file := range layout.files {
		fileStart := file.offset
		fileEnd := file.offset + file.length
		if fileEnd <= start || fileStart >= end {
			continue
		}
		from := max(start, fileStart)
		to := min(end, fileEnd)
		path, err := resolveTorrentPath(dir, file.path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		handle, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, writeErr := handle.WriteAt(data[from-start:to-start], from-fileStart)
		closeErr := handle.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// addFakeTorrent injects metadata into the fake swarm for a test. The caller
// decides which fake clients seed it.
func (s *FakeSwarm) addFakeTorrent(metadata []byte) ([20]byte, error) {
	info, err := parseMetadata(metadata)
	if err != nil {
		return [20]byte{}, err
	}
	layout, layoutErr := newTorrentLayout(info)
	mi, err := metainfo.Load(bytes.NewReader(metadata))
	if err != nil {
		return [20]byte{}, err
	}
	ih := mi.HashInfoBytes()
	var infoHash [20]byte
	copy(infoHash[:], ih[:])
	s.mu.Lock()
	s.torrents[infoHash] = &fakeSwarmTorrent{
		metadata: bytes.Clone(metadata),
		info:     info,
		layout:   layout,
		sources:  make(map[*FakeClient]struct{}),
	}
	s.mu.Unlock()
	return infoHash, layoutErr
}
