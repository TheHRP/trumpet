package swarm

import (
	"bufio"
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

// The audit exchange's starting timeouts. They bound one block request; the
// caller's context can make any of them shorter.
const (
	blockDialTimeout      = 10 * time.Second
	blockHandshakeTimeout = 10 * time.Second
	blockUnchokeTimeout   = 10 * time.Second
	blockResponseTimeout  = 30 * time.Second
	maxPeerMessageLength  = 4 << 20
)

// RequestBlock asks one peer for one block of a torrent. It opens a dedicated
// peer-protocol connection to peer, checks that the peer has the whole piece
// set, and reads the one requested block. It never adds the peer to the
// high-level client, never asks another peer, and never writes the block to
// the torrent's storage.
func (r *Real) RequestBlock(ctx context.Context, infoHash [20]byte, peer string, index, begin, length int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if index < 0 || begin < 0 || length <= 0 {
		return nil, ErrInvalidBlock
	}
	tr, err := r.torrentFor(infoHash)
	if err != nil {
		return nil, err
	}
	info := tr.Info()
	if info == nil {
		return nil, errors.New("swarm: torrent metadata is unavailable")
	}
	layout, err := newTorrentLayout(info)
	if err != nil {
		return nil, err
	}
	if index >= len(layout.pieces) {
		return nil, ErrInvalidBlock
	}
	pieceStart := int64(index) * layout.pieceLength
	pieceEnd := min(pieceStart+layout.pieceLength, layout.total)
	if int64(begin)+int64(length) > pieceEnd-pieceStart {
		return nil, ErrInvalidBlock
	}

	exchange, err := openPeer(ctx, r.torrent.PeerID(), infoHash, peer, len(layout.pieces))
	if err != nil {
		return nil, err
	}
	defer exchange.close()
	conn, decoder := exchange.conn, exchange.decoder
	if err := exchange.unchoke(ctx, peer); err != nil {
		return nil, err
	}

	if err := conn.SetDeadline(stageDeadline(ctx, blockResponseTimeout)); err != nil {
		return nil, err
	}
	if err := writePeerMessage(conn, pp.Message{
		Type:   pp.Request,
		Index:  pp.Integer(index),
		Begin:  pp.Integer(begin),
		Length: pp.Integer(length),
	}); err != nil {
		return nil, fmt.Errorf("%w: request to %s: %v", ErrNoBlockAnswer, peer, err)
	}
	return readRequestedBlock(conn, decoder, peer, index, begin)
}

// ClaimsAll opens a dedicated connection to peer, as an audit does, and reads
// its piece set. It asks for no block.
func (r *Real) ClaimsAll(ctx context.Context, infoHash [20]byte, peer string, pieces int) (bool, error) {
	own, err := r.peerID()
	if err != nil {
		return false, err
	}
	exchange, err := openPeer(ctx, own, infoHash, peer, pieces)
	if errors.Is(err, ErrOwnAddress) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	exchange.close()
	return true, nil
}

// peerExchange is a dedicated connection to one peer.
type peerExchange struct {
	conn    net.Conn
	decoder *pp.Decoder
	close   func()
	// handshakeDeadline bounds the handshake and the piece set together.
	handshakeDeadline time.Time
}

// unchoke says that this client wants data and waits until the peer allows it.
func (e *peerExchange) unchoke(ctx context.Context, peer string) error {
	if err := e.conn.SetDeadline(stageDeadline(ctx, blockUnchokeTimeout)); err != nil {
		return err
	}
	if err := writePeerMessage(e.conn, pp.Message{Type: pp.Interested}); err != nil {
		return fmt.Errorf("%w: interested to %s: %v", ErrNoBlockAnswer, peer, err)
	}
	return waitForUnchoke(e.conn, e.decoder, peer)
}

// openPeer is dialPeer for a peer that claims every piece: it reads the peer's
// piece set too. A set that stays incomplete is an error.
func openPeer(ctx context.Context, own, infoHash [20]byte, peer string, pieces int) (*peerExchange, error) {
	exchange, err := dialPeer(ctx, own, infoHash, peer)
	if err != nil {
		return nil, err
	}
	full, err := readPieceSet(exchange.conn, exchange.decoder, pieces, exchange.handshakeDeadline)
	if err != nil {
		exchange.close()
		return nil, fmt.Errorf("%w: piece set from %s: %v", ErrNoBlockAnswer, peer, err)
	}
	if !full {
		exchange.close()
		return nil, fmt.Errorf("%w: %s claims an incomplete piece set", ErrPeerLacksPiece, peer)
	}
	return exchange, nil
}

// dialPeer connects to one peer and shakes hands for infoHash. A peer that
// answers with own, this client's peer ID, is an error.
func dialPeer(ctx context.Context, own, infoHash [20]byte, peer string) (_ *peerExchange, err error) {
	dialer := net.Dialer{Timeout: blockDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", peer)
	if err != nil {
		return nil, fmt.Errorf("%w: dial %s: %v", ErrNoBlockAnswer, peer, err)
	}
	// The library's decoder and handshake do not all take a context. Make
	// cancellation interrupt the current read or write; the stage deadlines
	// below then bound each wait.
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	closeConn := func() {
		stopCancel()
		_ = conn.Close()
	}
	defer func() {
		if err != nil {
			closeConn()
		}
	}()

	hash := metainfo.Hash(infoHash)
	handshakeDeadline := stageDeadline(ctx, blockHandshakeTimeout)
	if err := conn.SetDeadline(handshakeDeadline); err != nil {
		return nil, err
	}
	handshakeCtx, cancelHandshake := context.WithDeadline(ctx, handshakeDeadline)
	handshake, err := pp.Handshake(handshakeCtx, conn, &hash, newBlockPeerID(), pp.NewPeerExtensionBytes(pp.ExtensionBitFast, pp.ExtensionBitLtep))
	cancelHandshake()
	if err != nil {
		return nil, fmt.Errorf("%w: handshake with %s: %v", ErrNoBlockAnswer, peer, err)
	}
	if handshake.Hash != hash {
		return nil, fmt.Errorf("%w: %s answered for a different info hash", ErrNoBlockAnswer, peer)
	}
	if handshake.PeerID == own {
		return nil, fmt.Errorf("%w: %s", ErrOwnAddress, peer)
	}

	decoder := &pp.Decoder{R: bufio.NewReader(conn), MaxLength: maxPeerMessageLength}
	return &peerExchange{conn: conn, decoder: decoder, close: closeConn, handshakeDeadline: handshakeDeadline}, nil
}

func newBlockPeerID() [20]byte {
	var id [20]byte
	copy(id[:], "-TR0001-")
	if _, err := cryptorand.Read(id[8:]); err != nil {
		// The peer ID is not a security input. Keep the connection unique
		// enough even if the system random source fails.
		for i := 8; i < len(id); i++ {
			id[i] = byte(time.Now().UnixNano() >> uint(i))
		}
	}
	return id
}

func stageDeadline(ctx context.Context, d time.Duration) time.Time {
	deadline := time.Now().Add(d)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		return ctxDeadline
	}
	return deadline
}

func writePeerMessage(conn net.Conn, msg pp.Message) error {
	encoded, err := msg.MarshalBinary()
	if err != nil {
		return err
	}
	_, err = conn.Write(encoded)
	return err
}

// readPieceSet waits until the peer's bitfield and have messages cover every
// piece. A full claim only nominates the peer for an audit; it is not proof.
func readPieceSet(conn net.Conn, decoder *pp.Decoder, pieces int, deadline time.Time) (bool, error) {
	have := make([]bool, pieces)
	remaining := pieces
	for {
		if err := conn.SetReadDeadline(deadline); err != nil {
			return false, err
		}
		msg := new(pp.Message)
		if err := decoder.Decode(msg); err != nil {
			return false, err
		}
		if msg.Keepalive {
			continue
		}
		switch msg.Type {
		case pp.HaveAll:
			return true, nil
		case pp.HaveNone:
			// Keep listening: the exchange counts have messages received
			// during this window too.
		case pp.Bitfield:
			for i := 0; i < len(have) && i < len(msg.Bitfield); i++ {
				if msg.Bitfield[i] && !have[i] {
					have[i] = true
					remaining--
				}
			}
		case pp.Have:
			i := int(msg.Index)
			if i >= 0 && i < len(have) && !have[i] {
				have[i] = true
				remaining--
			}
		}
		if remaining == 0 {
			return true, nil
		}
	}
}

func waitForUnchoke(conn net.Conn, decoder *pp.Decoder, peer string) error {
	for {
		msg := new(pp.Message)
		if err := decoder.Decode(msg); err != nil {
			return fmt.Errorf("%w: waiting for unchoke from %s: %v", ErrNoBlockAnswer, peer, err)
		}
		if msg.Keepalive {
			continue
		}
		switch msg.Type {
		case pp.Unchoke:
			return nil
		case pp.Choke:
			return fmt.Errorf("%w: %s choked the request", ErrNoBlockAnswer, peer)
		}
	}
}

func readRequestedBlock(conn net.Conn, decoder *pp.Decoder, peer string, index, begin int) ([]byte, error) {
	for {
		msg := new(pp.Message)
		if err := decoder.Decode(msg); err != nil {
			return nil, fmt.Errorf("%w: reading block from %s: %v", ErrNoBlockAnswer, peer, err)
		}
		if msg.Keepalive {
			continue
		}
		switch msg.Type {
		case pp.Piece:
			if int(msg.Index) == index && int(msg.Begin) == begin {
				return bytes.Clone(msg.Piece), nil
			}
		case pp.Reject:
			if int(msg.Index) == index && int(msg.Begin) == begin {
				return nil, fmt.Errorf("%w: %s rejected the request", ErrNoBlockAnswer, peer)
			}
		case pp.Choke:
			return nil, fmt.Errorf("%w: %s choked the request", ErrNoBlockAnswer, peer)
		}
	}
}
