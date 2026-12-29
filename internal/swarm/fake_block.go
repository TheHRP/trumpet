package swarm

import (
	"context"
	"errors"
	"slices"
)

// FakeBlockBehavior decides how a fake peer answers a block request. It is
// the fake counterpart of an honest, lying, silent, or incomplete real peer.
type FakeBlockBehavior int

const (
	// FakeBlockHonest returns the requested bytes from the peer's own copy.
	FakeBlockHonest FakeBlockBehavior = iota
	// FakeBlockWrongBytes returns bytes of the requested length that differ
	// from the peer's copy.
	FakeBlockWrongBytes
	// FakeBlockSilent returns no answer, as if the request timed out.
	FakeBlockSilent
	// FakeBlockMissingPiece answers that the piece is not held.
	FakeBlockMissingPiece
)

// SetBlockBehavior sets how this fake client answers block requests for every
// torrent. The default is FakeBlockHonest.
func (c *FakeClient) SetBlockBehavior(behavior FakeBlockBehavior) {
	c.mu.Lock()
	c.blockBehavior = behavior
	c.mu.Unlock()
}

// BlockRequests returns the block requests this fake client has received as
// the named peer, in arrival order. It is how a test proves that a request
// reached only the peer it named.
func (c *FakeClient) BlockRequests() []BlockRequest {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]BlockRequest(nil), c.blockRequests...)
}

// RequestBlock answers from the named fake peer only. It never falls back to
// another peer in the fake swarm.
func (c *FakeClient) RequestBlock(ctx context.Context, infoHash [20]byte, peer string, index, begin, length int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	if index < 0 || begin < 0 || length <= 0 {
		return nil, ErrInvalidBlock
	}

	// Like the real client, validate against the requester's own torrent
	// before opening anything to the peer.
	c.mu.RLock()
	requesterTorrent := c.torrents[infoHash]
	var layout torrentLayout
	if requesterTorrent != nil {
		layout = *requesterTorrent.layout
	}
	c.mu.RUnlock()
	if requesterTorrent == nil {
		return nil, ErrTorrentNotFound
	}
	if index >= len(layout.pieces) {
		return nil, ErrInvalidBlock
	}
	pieceStart := int64(index) * layout.pieceLength
	pieceEnd := min(pieceStart+layout.pieceLength, layout.total)
	if int64(begin)+int64(length) > pieceEnd-pieceStart {
		return nil, ErrInvalidBlock
	}

	target := c.swarm.clientAt(peer)
	if target == nil {
		return nil, ErrNoPeer
	}
	if target == c {
		return nil, ErrOwnAddress
	}
	target.mu.Lock()
	target.blockRequests = append(target.blockRequests, BlockRequest{
		InfoHash: infoHash,
		Index:    index,
		Begin:    begin,
		Length:   length,
	})
	behavior := target.blockBehavior
	target.mu.Unlock()

	switch behavior {
	case FakeBlockSilent:
		return nil, ErrNoBlockAnswer
	case FakeBlockMissingPiece:
		return nil, ErrPeerLacksPiece
	}

	target.mu.RLock()
	targetTorrent := target.torrents[infoHash]
	target.mu.RUnlock()
	if targetTorrent == nil {
		return nil, ErrNoPeer
	}
	data, err := target.pieceBytes(infoHash, index)
	if err != nil {
		return nil, err
	}
	if begin > len(data) || length > len(data)-begin {
		return nil, ErrInvalidBlock
	}
	block := append([]byte(nil), data[begin:begin+length]...)
	if behavior == FakeBlockWrongBytes && len(block) > 0 {
		block[0] ^= 0xff
	}
	if behavior != FakeBlockHonest && behavior != FakeBlockWrongBytes {
		return nil, errors.New("swarm: unknown fake block behavior")
	}
	return block, nil
}

// ClaimsAll reports whether the named fake peer has every piece. The fake reads
// the piece count from the peer's own torrent.
func (c *FakeClient) ClaimsAll(ctx context.Context, infoHash [20]byte, peer string, _ int) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := c.checkOpen(); err != nil {
		return false, err
	}
	target := c.swarm.clientAt(peer)
	if target == nil {
		return false, ErrNoPeer
	}
	target.mu.RLock()
	defer target.mu.RUnlock()
	torrent := target.torrents[infoHash]
	return target != c && torrent != nil && !slices.Contains(torrent.pieces, false), nil
}

func (s *FakeSwarm) clientAt(address string) *FakeClient {
	s.mu.RLock()
	clients := make([]*FakeClient, 0, len(s.clients))
	for client := range s.clients {
		clients = append(clients, client)
	}
	s.mu.RUnlock()
	for _, client := range clients {
		client.mu.RLock()
		closed := client.closed
		clientAddress := joinFakeAddress(client.ip, client.port)
		client.mu.RUnlock()
		if !closed && clientAddress == address {
			return client
		}
	}
	return nil
}
