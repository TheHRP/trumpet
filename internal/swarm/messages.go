package swarm

import (
	"bytes"
	"cmp"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sort"
	"sync"

	"github.com/anacrolix/torrent"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

// MessageHandler receives what happens to one BEP 10 extension message on one
// torrent. A peer is named by the IP:port it can be dialled at: for an
// incoming connection that is the listen port the peer states, not the
// connection's own port. It names the same client on every torrent.
//
// The functions run inside the swarm client. They must return quickly and
// must not call the client back.
type MessageHandler struct {
	// Connected is called when a peer has said that it supports the message,
	// so it can be sent one. For a peer that supports several, the calls come in
	// the order the messages were registered in.
	Connected func(peer string)
	// Received is called with each payload, which the handler may keep. The
	// payload is whatever the peer sent: it has been checked for nothing.
	Received func(peer string, payload []byte)

	order int // of registration on the torrent
}

// messageConn is one open connection on a torrent with a registered message.
type messageConn struct {
	infoHash [20]byte
	// peer is empty until the extension handshake, and fixed after it, so a
	// peer cannot take another name on the same connection.
	peer  string
	names map[string]bool
	// opened orders the connections by age.
	opened int
}

// extensionMessages is Real's extension message state. The library calls it
// with its own client lock held, so mu is never held while calling the
// library.
type extensionMessages struct {
	mu       sync.Mutex
	handlers map[[20]byte]map[string]MessageHandler
	conns    map[*torrent.PeerConn]*messageConn
	hints    map[[20]byte][]string
	opened   int
}

func newExtensionMessages() *extensionMessages {
	return &extensionMessages{
		handlers: make(map[[20]byte]map[string]MessageHandler),
		conns:    make(map[*torrent.PeerConn]*messageConn),
		hints:    make(map[[20]byte][]string),
	}
}

func (m *extensionMessages) install(callbacks *torrent.Callbacks) {
	callbacks.PeerConnAdded = append(callbacks.PeerConnAdded, m.added)
	callbacks.PeerConnReadExtensionMessage = append(callbacks.PeerConnReadExtensionMessage, m.read)
	callbacks.ReadExtendedHandshake = m.handshake
	callbacks.PeerConnClosed = m.closed
}

// added advertises the torrent's registered messages on a new connection.
func (m *extensionMessages) added(pc *torrent.PeerConn) {
	infoHash := [20]byte(pc.Torrent().InfoHash())
	m.mu.Lock()
	defer m.mu.Unlock()
	handlers := m.handlers[infoHash]
	if len(handlers) == 0 {
		return
	}
	// The library's map is shared by every connection, so extend a copy.
	protocols := *pc.LocalLtepProtocolMap
	protocols.Index = append([]pp.ExtensionName(nil), protocols.Index...)
	for name := range handlers {
		protocols.AddUserProtocol(pp.ExtensionName(name))
	}
	pc.LocalLtepProtocolMap = &protocols
	m.opened++
	m.conns[pc] = &messageConn{infoHash: infoHash, names: make(map[string]bool), opened: m.opened}
}

func (m *extensionMessages) closed(pc *torrent.PeerConn) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.conns, pc)
}

func (m *extensionMessages) handshake(pc *torrent.PeerConn, message *pp.ExtendedHandshakeMessage) {
	m.mu.Lock()
	conn := m.conns[pc]
	if conn == nil {
		m.mu.Unlock()
		return
	}
	if conn.peer == "" {
		conn.peer = dialAddress(pc, message.Port)
	}
	var connected []func(string)
	for _, name := range registered(m.handlers[conn.infoHash]) {
		id, stated := message.M[pp.ExtensionName(name)]
		if !stated {
			continue
		}
		if id != 0 && !conn.names[name] {
			connected = append(connected, m.handlers[conn.infoHash][name].Connected)
		}
		conn.names[name] = id != 0
	}
	m.mu.Unlock()
	for _, call := range connected {
		call(conn.peer)
	}
}

// dialAddress is the address a peer accepts connections at.
func dialAddress(pc *torrent.PeerConn, listenPort int) string {
	address := pc.RemoteAddr.String()
	if pc.Discovery != torrent.PeerSourceIncoming || listenPort < 1 || listenPort > 65535 {
		return address
	}
	remote, err := netip.ParseAddrPort(address)
	if err != nil {
		return address
	}
	return netip.AddrPortFrom(remote.Addr(), uint16(listenPort)).String()
}

func (m *extensionMessages) read(event torrent.PeerConnReadExtensionMessageEvent) {
	name, builtin, err := event.PeerConn.LocalLtepProtocolMap.LookupId(event.ExtensionNumber)
	if err != nil || builtin {
		return
	}
	m.mu.Lock()
	conn := m.conns[event.PeerConn]
	if conn == nil || conn.peer == "" {
		m.mu.Unlock()
		return
	}
	handler, registered := m.handlers[conn.infoHash][string(name)]
	m.mu.Unlock()
	if registered {
		handler.Received(conn.peer, bytes.Clone(event.Payload))
	}
}

func (m *extensionMessages) handle(infoHash [20]byte, name string, handler *MessageHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	setHandler(m.handlers, infoHash, name, handler)
}

func setHandler(handlers map[[20]byte]map[string]MessageHandler, infoHash [20]byte, name string, handler *MessageHandler) {
	if handler == nil {
		delete(handlers[infoHash], name)
		if len(handlers[infoHash]) == 0 {
			delete(handlers, infoHash)
		}
		return
	}
	if handlers[infoHash] == nil {
		handlers[infoHash] = make(map[string]MessageHandler)
	}
	added := *handler
	added.order = len(handlers[infoHash])
	handlers[infoHash][name] = added
}

// registered lists the messages of one torrent in the order of registration.
func registered(handlers map[string]MessageHandler) []string {
	return slices.SortedFunc(maps.Keys(handlers), func(a, b string) int {
		return cmp.Compare(handlers[a].order, handlers[b].order)
	})
}

// supporting returns the open connections of a torrent whose peer supports
// the message, by peer. A peer that connected again has its newest connection
// listed: the library can take minutes to notice that a uTP connection died.
func (m *extensionMessages) supporting(infoHash [20]byte, name string) map[string]*torrent.PeerConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := make(map[string]*torrent.PeerConn)
	for pc, conn := range m.conns {
		if conn.infoHash != infoHash || !conn.names[name] {
			continue
		}
		if other := found[conn.peer]; other == nil || m.conns[other].opened < conn.opened {
			found[conn.peer] = pc
		}
	}
	return found
}

func (m *extensionMessages) setHints(infoHash [20]byte, peers []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(peers) == 0 {
		delete(m.hints, infoHash)
		return
	}
	m.hints[infoHash] = append([]string(nil), peers...)
}

func (m *extensionMessages) hinted(infoHash [20]byte) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hints[infoHash]
}

// HandleMessages registers an extension message on one torrent.
func (r *Real) HandleMessages(infoHash [20]byte, name string, handler *MessageHandler) error {
	if r.messages == nil {
		return errors.New("swarm: client is not running")
	}
	r.messages.handle(infoHash, name, handler)
	return nil
}

// MessagePeers lists the connected peers that support a message.
func (r *Real) MessagePeers(infoHash [20]byte, name string) []string {
	if r.messages == nil {
		return nil
	}
	peers := []string{}
	for peer := range r.messages.supporting(infoHash, name) {
		peers = append(peers, peer)
	}
	sort.Strings(peers)
	return peers
}

// SendMessage queues one message for one connected peer.
func (r *Real) SendMessage(infoHash [20]byte, name, peer string, payload []byte) error {
	if r.messages == nil {
		return errors.New("swarm: client is not running")
	}
	pc := r.messages.supporting(infoHash, name)[peer]
	if pc == nil {
		return ErrNoMessagePeer
	}
	return pc.WriteExtendedMessage(pp.ExtensionName(name), payload)
}

// HintPeers names peers to dial for a torrent that is fetched later.
func (r *Real) HintPeers(infoHash [20]byte, peers []string) {
	if r.messages != nil {
		r.messages.setHints(infoHash, peers)
	}
}

func addPeerAddresses(tr *torrent.Torrent, addresses []string) {
	peers := make([]torrent.PeerInfo, 0, len(addresses))
	for _, address := range addresses {
		addr, err := net.ResolveTCPAddr("tcp", address)
		if err != nil {
			continue
		}
		peers = append(peers, torrent.PeerInfo{Addr: addr})
	}
	tr.AddPeers(peers)
}
