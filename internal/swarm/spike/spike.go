// Package spike holds the TOOT-15 BEP 44 spike. It is temporary and may be
// deleted when internal/swarm grows its real interface.
package spike

import (
	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/dht/v2/exts/getput"
)

var (
	newDHTServer = dht.NewServer
	newBEP44Item = bep44.NewItem
	putBEP44     = getput.Put
)

// Linked keeps the DHT and BEP 44 stack reachable from cmd/trumpet. The
// network test is the real user of these packages; this anchor exists so the
// binaries built by make check link them too, which is what makes the
// cross-compiles prove that a static build can carry the dependency.
func Linked() bool {
	return newDHTServer != nil && newBEP44Item != nil && putBEP44 != nil
}
