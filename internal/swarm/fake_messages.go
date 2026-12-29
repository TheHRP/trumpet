package swarm

import (
	"bytes"
	"sort"
)

// fakeLink is one connection between two fake clients that both support one
// extension message on one torrent.
type fakeLink struct {
	infoHash [20]byte
	name     string
	a        *FakeClient
	b        *FakeClient
}

// handler returns the client's handler for a message, when the client is
// running, has the torrent open and registered the message.
func (c *FakeClient) handler(infoHash [20]byte, name string) (MessageHandler, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	handler, found := c.handlers[infoHash][name]
	return handler, found && !c.closed && c.torrents[infoHash] != nil
}

// meet connects this client to every other one that has the torrent open. As
// in the real client, only messages both sides registered before they opened
// the torrent are supported on the connection.
func (c *FakeClient) meet(infoHash [20]byte) {
	c.mu.RLock()
	var names []string
	for name := range c.handlers[infoHash] {
		names = append(names, name)
	}
	c.mu.RUnlock()
	c.swarm.mu.RLock()
	var others []*FakeClient
	for other := range c.swarm.clients {
		if other != c {
			others = append(others, other)
		}
	}
	c.swarm.mu.RUnlock()
	for _, other := range others {
		for _, name := range names {
			mine, open := c.handler(infoHash, name)
			theirs, otherOpen := other.handler(infoHash, name)
			if !open || !otherOpen {
				continue
			}
			link := fakeLink{infoHash: infoHash, name: name, a: c, b: other}
			back := fakeLink{infoHash: infoHash, name: name, a: other, b: c}
			c.swarm.mu.Lock()
			_, linked := c.swarm.links[link]
			_, linkedBack := c.swarm.links[back]
			if !linked && !linkedBack {
				c.swarm.links[link] = struct{}{}
			}
			c.swarm.mu.Unlock()
			if !linked && !linkedBack {
				mine.Connected(other.address())
				theirs.Connected(c.address())
			}
		}
	}
}

// linked returns the clients connected to this one that support a message, by
// address.
func (c *FakeClient) linked(infoHash [20]byte, name string) map[string]*FakeClient {
	c.swarm.mu.RLock()
	var others []*FakeClient
	for link := range c.swarm.links {
		if link.infoHash != infoHash || link.name != name {
			continue
		}
		if link.a == c {
			others = append(others, link.b)
		} else if link.b == c {
			others = append(others, link.a)
		}
	}
	c.swarm.mu.RUnlock()
	peers := make(map[string]*FakeClient, len(others))
	for _, other := range others {
		peers[other.address()] = other
	}
	return peers
}

// HandleMessages registers an extension message on one torrent. It supports
// only connections made afterwards, as the real client does.
func (c *FakeClient) HandleMessages(infoHash [20]byte, name string, handler *MessageHandler) error {
	if err := c.checkOpen(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	setHandler(c.handlers, infoHash, name, handler)
	return nil
}

// MessagePeers lists the connected fake clients that support a message.
func (c *FakeClient) MessagePeers(infoHash [20]byte, name string) []string {
	peers := []string{}
	for peer := range c.linked(infoHash, name) {
		peers = append(peers, peer)
	}
	sort.Strings(peers)
	return peers
}

// SendMessage delivers one message before it returns.
func (c *FakeClient) SendMessage(infoHash [20]byte, name, peer string, payload []byte) error {
	other := c.linked(infoHash, name)[peer]
	if other == nil {
		return ErrNoMessagePeer
	}
	if handler, found := other.handler(infoHash, name); found {
		handler.Received(c.address(), bytes.Clone(payload))
	}
	return nil
}

// HintPeers does nothing: a fake fetch already sees every client in the swarm.
func (c *FakeClient) HintPeers([20]byte, []string) {}
