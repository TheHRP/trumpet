//go:build e2e

// This file is in no release. `make e2e` builds the binary with the e2e tag to
// run a whole swarm on one computer.

package swarm

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	peer_store "github.com/anacrolix/dht/v2/peer-store"
	"github.com/anacrolix/torrent"
)

// E2EClient is a Real on 127.0.0.1 that knows only a private DHT. All its
// traffic goes to 127.0.0.1, but it shows its caller each peer as 45.x.y.1, with
// x and y from the peer's port. The callers count holders by network group and
// count no loopback address, so peers that differ only in their port would
// otherwise be no holders at all.
type E2EClient struct{ *Real }

var loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// NewE2EClient starts a client whose only DHT bootstrap node is bootstrap.
func NewE2EClient(cfg Config, bootstrap netip.AddrPort) (E2EClient, error) {
	cfg.Loopback = true
	client, err := newRealClient(cfg, func(torrentConfig *torrent.ClientConfig) {
		torrentConfig.DhtStartingNodes = func(string) dht.StartingNodesGetter {
			return func() ([]dht.Addr, error) {
				return []dht.Addr{dht.NewAddr(net.UDPAddrFromAddrPort(bootstrap))}, nil
			}
		}
		torrentConfig.ConfigureAnacrolixDhtServer = configureE2EDHT
	})
	return E2EClient{client}, err
}

// NewE2ENode starts a DHT node on 127.0.0.1 that knows no other node.
func NewE2ENode() (address netip.AddrPort, stop func(), err error) {
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return address, nil, err
	}
	config := &dht.ServerConfig{
		Conn:          conn,
		Exp:           2 * time.Hour,
		StartingNodes: func() ([]dht.Addr, error) { return nil, nil },
	}
	configureE2EDHT(config)
	// It names only nodes that have answered it, as a public bootstrap node does,
	// so it asks everyone who asks it. Otherwise a new process would know this
	// node only, and this node misses some puts, as any node does.
	var server *dht.Server
	config.OnQuery = func(query *krpc.Msg, source net.Addr) bool {
		if address, ok := source.(*net.UDPAddr); ok && !query.ReadOnly {
			go server.Ping(address)
		}
		return true
	}
	server, err = dht.NewServer(config)
	if err != nil {
		conn.Close()
		return address, nil, err
	}
	return conn.LocalAddr().(*net.UDPAddr).AddrPort(), server.Close, nil
}

func configureE2EDHT(config *dht.ServerConfig) {
	// Node IDs are derived from the IP address, which all nodes share.
	config.NoSecurity = true
	// A process that starts again on its port is the same node, not one more
	// beside a dead one.
	config.NodeId = dht.MakeDeterministicNodeID(config.Conn.LocalAddr())
	config.PeerStore = &portPeerStore{peers: make(map[peer_store.InfoHash]map[netip.AddrPort]krpc.NodeAddr)}
	// How long a query waits for its answer: the library sends each query once.
	// Shorter, and a busy machine loses the answers of running nodes. Longer, and
	// a few stopped nodes use up a lookup's whole time limit, which is a second.
	config.QueryResendDelay = func() time.Duration { return 250 * time.Millisecond }
	// The timers run thousands of times faster, and so do the queries.
	dht.DefaultSendLimiter.SetLimit(100_000)
	dht.DefaultSendLimiter.SetBurst(1_000)
}

// portPeerStore keeps every port of an IP address. The library's own store
// keeps one peer for each IP address.
type portPeerStore struct {
	mu    sync.Mutex
	peers map[peer_store.InfoHash]map[netip.AddrPort]krpc.NodeAddr
}

func (s *portPeerStore) AddPeer(infoHash peer_store.InfoHash, peer krpc.NodeAddr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peers[infoHash] == nil {
		s.peers[infoHash] = make(map[netip.AddrPort]krpc.NodeAddr)
	}
	s.peers[infoHash][peer.UDP().AddrPort()] = peer
}

func (s *portPeerStore) GetPeers(infoHash peer_store.InfoHash) (peers []krpc.NodeAddr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, peer := range s.peers[infoHash] {
		peers = append(peers, peer)
	}
	return peers
}

// shown is the address the caller sees for a peer on 127.0.0.1.
func shown(peer string) string {
	parsed, err := netip.ParseAddrPort(peer)
	if err != nil || parsed.Addr().Unmap() != loopback {
		return peer
	}
	port := parsed.Port()
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{45, byte(port >> 8), byte(port), 1}), port).String()
}

// dialed is the address behind one that shown returned.
func dialed(peer string) string {
	parsed, err := netip.ParseAddrPort(peer)
	if err != nil || shown(netip.AddrPortFrom(loopback, parsed.Port()).String()) != peer {
		return peer
	}
	return netip.AddrPortFrom(loopback, parsed.Port()).String()
}

func (c E2EClient) FindPeers(ctx context.Context, infoHash [20]byte) ([]string, error) {
	peers, err := c.Real.FindPeers(ctx, infoHash)
	for i := range peers {
		peers[i] = shown(peers[i])
	}
	return peers, err
}

func (c E2EClient) Peers(infoHash [20]byte) ([]Peer, error) {
	peers, err := c.Real.Peers(infoHash)
	for i := range peers {
		peers[i].Address = shown(peers[i].Address)
	}
	return peers, err
}

func (c E2EClient) RequestBlock(ctx context.Context, infoHash [20]byte, peer string, index, begin, length int) ([]byte, error) {
	return c.Real.RequestBlock(ctx, infoHash, dialed(peer), index, begin, length)
}

func (c E2EClient) ClaimsAll(ctx context.Context, infoHash [20]byte, peer string, pieces int) (bool, error) {
	return c.Real.ClaimsAll(ctx, infoHash, dialed(peer), pieces)
}

func (c E2EClient) PeerMetadata(ctx context.Context, infoHash [20]byte, peer string) ([]byte, error) {
	return c.Real.PeerMetadata(ctx, infoHash, dialed(peer))
}

func (c E2EClient) RequestPiece(ctx context.Context, metadata []byte, peer string, index int) ([]byte, error) {
	return c.Real.RequestPiece(ctx, metadata, dialed(peer), index)
}
