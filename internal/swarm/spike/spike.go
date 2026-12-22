// Package spike holds the TOOT-16 BitTorrent spike. It is temporary and may
// be deleted when internal/swarm grows its BitTorrent interface. TOOT-17
// removed the TOOT-15 DHT spike.
package spike

import (
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
	"github.com/anacrolix/torrent/storage"
)

var (
	newTorrentClient  = torrent.NewClient
	newTorrentStorage = storage.NewFile
	hashTorrentInfo   = metainfo.HashBytes
	peerWireProtocol  = pp.Protocol
)

// Linked keeps the BitTorrent stack reachable from cmd/trumpet. The
// loopback tests are the real users of these packages; this anchor exists so
// the binaries built by make check link them too, which is what makes the
// cross-compiles prove that a static build can carry the dependencies.
func Linked() bool {
	return newTorrentClient != nil && newTorrentStorage != nil && hashTorrentInfo != nil &&
		peerWireProtocol != ""
}
