// Package spike holds the TOOT-15 DHT and TOOT-16 BitTorrent spikes. It is
// temporary and may be deleted when internal/swarm grows its real interface.
package spike

import (
	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/dht/v2/exts/getput"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
	"github.com/anacrolix/torrent/storage"
)

var (
	newDHTServer = dht.NewServer
	newBEP44Item = bep44.NewItem
	putBEP44     = getput.Put

	newTorrentClient  = torrent.NewClient
	newTorrentStorage = storage.NewFile
	hashTorrentInfo   = metainfo.HashBytes
	peerWireProtocol  = pp.Protocol
)

// Linked keeps the DHT/BEP 44 and BitTorrent stacks reachable from
// cmd/trumpet. The loopback tests are the real users of these packages; this
// anchor exists so the binaries built by make check link them too, which is
// what makes the cross-compiles prove that a static build can carry the
// dependencies.
func Linked() bool {
	return newDHTServer != nil && newBEP44Item != nil && putBEP44 != nil &&
		newTorrentClient != nil && newTorrentStorage != nil && hashTorrentInfo != nil &&
		peerWireProtocol != ""
}
