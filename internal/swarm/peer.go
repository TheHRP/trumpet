package swarm

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

const (
	peerMetadataTimeout  = 30 * time.Second
	pieceResponseTimeout = 120 * time.Second
	requestBlockLength   = 16 << 10
	// requestsInFlight is how many blocks are asked for before the first answer.
	// Common clients queue at least 250.
	requestsInFlight = 32
	// maxMetadataSize is the BitTorrent library's own limit.
	maxMetadataSize = 16 << 20
	// ownMetadataID is the extension number this client asks peers to use for
	// ut_metadata messages.
	ownMetadataID pp.ExtensionNumber = 1
)

// ErrBadPiece means a peer sent a piece that does not match its hash.
var ErrBadPiece = errors.New("swarm: the peer's piece does not match its hash")

// PeerMetadata downloads the .torrent metadata of infoHash from one peer, over
// a connection of its own (BEP 9). It returns only metadata whose info
// dictionary hashes to infoHash. The torrent need not be open here, and it is
// not opened.
func (r *Real) PeerMetadata(ctx context.Context, infoHash [20]byte, peer string) ([]byte, error) {
	own, err := r.peerID()
	if err != nil {
		return nil, err
	}
	exchange, err := dialPeer(ctx, own, infoHash, peer)
	if err != nil {
		return nil, err
	}
	defer exchange.close()
	if err := exchange.conn.SetDeadline(stageDeadline(ctx, peerMetadataTimeout)); err != nil {
		return nil, err
	}
	info, err := exchange.readInfo()
	if err != nil {
		return nil, fmt.Errorf("%w: metadata from %s: %v", ErrNoBlockAnswer, peer, err)
	}
	if sha1.Sum(info) != infoHash {
		return nil, fmt.Errorf("%w: metadata from %s", ErrInfoHashMismatch, peer)
	}
	return bencode.Marshal(metainfo.MetaInfo{InfoBytes: info})
}

// readInfo asks for the info dictionary and reads it. Its hash is not checked.
func (e *peerExchange) readInfo() ([]byte, error) {
	handshake, err := bencode.Marshal(pp.ExtendedHandshakeMessage{
		M: map[pp.ExtensionName]pp.ExtensionNumber{pp.ExtensionNameMetadata: ownMetadataID},
	})
	if err != nil {
		return nil, err
	}
	if err := writePeerMessage(e.conn, pp.Message{Type: pp.Extended, ExtendedID: pp.HandshakeExtendedID, ExtendedPayload: handshake}); err != nil {
		return nil, err
	}
	var info []byte
	var got []bool
	remaining := 0
	for {
		msg := new(pp.Message)
		if err := e.decoder.Decode(msg); err != nil {
			return nil, err
		}
		if msg.Keepalive || msg.Type != pp.Extended {
			continue
		}
		switch msg.ExtendedID {
		case pp.HandshakeExtendedID:
			if info != nil {
				continue
			}
			var theirs pp.ExtendedHandshakeMessage
			if err := unmarshalPrefix(msg.ExtendedPayload, &theirs); err != nil {
				return nil, err
			}
			id := theirs.M[pp.ExtensionNameMetadata]
			if id == 0 || theirs.MetadataSize <= 0 || theirs.MetadataSize > maxMetadataSize {
				return nil, fmt.Errorf("the peer offers no usable metadata (%d bytes)", theirs.MetadataSize)
			}
			info = make([]byte, theirs.MetadataSize)
			got = make([]bool, (len(info)+requestBlockLength-1)/requestBlockLength)
			remaining = len(got)
			// At most 1,024 requests of about 50 bytes.
			for piece := range got {
				if err := writePeerMessage(e.conn, pp.MetadataExtensionRequestMsg(id, piece)); err != nil {
					return nil, err
				}
			}
		case pp.ExtensionNumber(ownMetadataID):
			var answer pp.ExtendedMetadataRequestMsg
			if err := unmarshalPrefix(msg.ExtendedPayload, &answer); err != nil {
				return nil, err
			}
			if answer.Type == pp.RejectMetadataExtensionMsgType {
				return nil, errors.New("the peer refused to send its metadata")
			}
			// A peer may also ask this client for the metadata.
			if answer.Type != pp.DataMetadataExtensionMsgType ||
				answer.Piece < 0 || answer.Piece >= len(got) || got[answer.Piece] {
				continue
			}
			target := info[answer.Piece*requestBlockLength:]
			target = target[:min(len(target), requestBlockLength)]
			// The bytes follow the bencoded header.
			if len(msg.ExtendedPayload) < len(target) {
				return nil, errors.New("the peer sent a short metadata piece")
			}
			copy(target, msg.ExtendedPayload[len(msg.ExtendedPayload)-len(target):])
			got[answer.Piece] = true
			if remaining--; remaining == 0 {
				return info, nil
			}
		}
	}
}

// unmarshalPrefix decodes the bencoded value that payload starts with.
func unmarshalPrefix(payload []byte, value any) error {
	err := bencode.Unmarshal(payload, value)
	var trailing bencode.ErrUnusedTrailingBytes
	if errors.As(err, &trailing) {
		return nil
	}
	return err
}

// RequestPiece downloads one whole piece from one full-claim peer, over a
// connection of its own, and returns it only when it matches its hash in
// metadata. The caller has verified metadata against the dataset ID. The
// torrent need not be open here, and nothing is written to disk.
func (r *Real) RequestPiece(ctx context.Context, metadata []byte, peer string, index int) ([]byte, error) {
	own, err := r.peerID()
	if err != nil {
		return nil, err
	}
	infoHash, layout, err := layoutOf(metadata)
	if err != nil {
		return nil, err
	}
	size, err := layout.pieceSize(index)
	if err != nil {
		return nil, err
	}
	exchange, err := openPeer(ctx, own, infoHash, peer, len(layout.pieces))
	if err != nil {
		return nil, err
	}
	defer exchange.close()
	if err := exchange.unchoke(ctx, peer); err != nil {
		return nil, err
	}
	if err := exchange.conn.SetDeadline(stageDeadline(ctx, pieceResponseTimeout)); err != nil {
		return nil, err
	}
	data, err := exchange.readPiece(index, size)
	if err != nil {
		return nil, fmt.Errorf("%w: piece from %s: %v", ErrNoBlockAnswer, peer, err)
	}
	if sha1.Sum(data) != layout.pieces[index] {
		return nil, fmt.Errorf("%w: piece %d from %s", ErrBadPiece, index, peer)
	}
	return data, nil
}

// readPiece asks for every block of a piece of size bytes and reads them.
func (e *peerExchange) readPiece(index int, size int64) ([]byte, error) {
	data := make([]byte, size)
	block := func(i int) []byte {
		rest := data[i*requestBlockLength:]
		return rest[:min(len(rest), requestBlockLength)]
	}
	got := make([]bool, (len(data)+requestBlockLength-1)/requestBlockLength)
	asked, received := 0, 0
	for received < len(got) {
		for ; asked < len(got) && asked-received < requestsInFlight; asked++ {
			if err := writePeerMessage(e.conn, pp.Message{
				Type:   pp.Request,
				Index:  pp.Integer(index),
				Begin:  pp.Integer(asked * requestBlockLength),
				Length: pp.Integer(len(block(asked))),
			}); err != nil {
				return nil, err
			}
		}
		msg := new(pp.Message)
		if err := e.decoder.Decode(msg); err != nil {
			return nil, err
		}
		if msg.Keepalive {
			continue
		}
		switch msg.Type {
		case pp.Choke:
			return nil, errors.New("the peer choked the request")
		case pp.Reject:
			return nil, errors.New("the peer rejected the request")
		case pp.Piece:
			// Unsigned, because a large offset is negative as a 32-bit int.
			begin := msg.Begin.Uint64()
			if msg.Index.Uint64() != uint64(index) || begin%requestBlockLength != 0 || begin/requestBlockLength >= uint64(asked) {
				continue
			}
			i := int(begin / requestBlockLength)
			if got[i] {
				continue
			}
			if len(msg.Piece) != len(block(i)) {
				return nil, errors.New("the peer sent a block of the wrong length")
			}
			copy(block(i), msg.Piece)
			got[i] = true
			received++
		}
	}
	return data, nil
}

func (r *Real) peerID() ([20]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.torrent == nil {
		return [20]byte{}, errors.New("swarm: client is not running")
	}
	return r.torrent.PeerID(), nil
}

func layoutOf(metadata []byte) (infoHash [20]byte, layout *torrentLayout, err error) {
	if infoHash, err = MetadataInfoHash(metadata); err != nil {
		return infoHash, nil, err
	}
	info, err := parseMetadata(metadata)
	if err != nil {
		return infoHash, nil, err
	}
	layout, err = newTorrentLayout(info)
	return infoHash, layout, err
}

// pieceSize returns the length of one piece; the last can be shorter.
func (l *torrentLayout) pieceSize(index int) (int64, error) {
	if index < 0 || index >= len(l.pieces) {
		return 0, ErrInvalidBlock
	}
	return min(l.pieceLength, l.total-int64(index)*l.pieceLength), nil
}

// WriteFiles writes the named files of a torrent into dir, which the caller
// owns and which holds no other version of them. It calls piece for each piece the files need, in order; piece returns
// bytes that match their hash, as RequestPiece does. A piece can also bring
// bytes of a neighbouring file.
func WriteFiles(metadata []byte, dir string, files []string, piece func(index int) ([]byte, error)) error {
	_, layout, err := layoutOf(metadata)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	selected, err := layout.selectedFiles(files)
	if err != nil {
		return err
	}
	for _, i := range selected {
		if layout.files[i].length != 0 {
			continue // written with its pieces
		}
		path, err := resolveTorrentPath(dir, layout.files[i].path)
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
	for _, index := range layout.neededPieces(selected) {
		data, err := piece(index)
		if err != nil {
			return err
		}
		if err := writePiece(layout, dir, index, data); err != nil {
			return err
		}
	}
	return nil
}

// PeerMetadata returns the metadata the named fake peer has.
func (c *FakeClient) PeerMetadata(ctx context.Context, infoHash [20]byte, peer string) ([]byte, error) {
	target, err := c.askPeer(ctx, infoHash, peer)
	if err != nil {
		return nil, err
	}
	target.mu.RLock()
	defer target.mu.RUnlock()
	if target.blockBehavior == FakeBlockSilent {
		return nil, ErrNoBlockAnswer
	}
	return bytes.Clone(target.torrents[infoHash].metadata), nil
}

// RequestPiece answers from the named fake peer only, as its block behavior
// says, and checks the hash as the real client does.
func (c *FakeClient) RequestPiece(ctx context.Context, metadata []byte, peer string, index int) ([]byte, error) {
	infoHash, layout, err := layoutOf(metadata)
	if err != nil {
		return nil, err
	}
	size, err := layout.pieceSize(index)
	if err != nil {
		return nil, err
	}
	target, err := c.askPeer(ctx, infoHash, peer)
	if err != nil {
		return nil, err
	}
	if full, err := c.ClaimsAll(ctx, infoHash, peer, len(layout.pieces)); err != nil || !full {
		return nil, errors.Join(ErrPeerLacksPiece, err)
	}
	target.mu.Lock()
	target.blockRequests = append(target.blockRequests, BlockRequest{InfoHash: infoHash, Index: index, Length: int(size)})
	behavior := target.blockBehavior
	target.mu.Unlock()
	switch behavior {
	case FakeBlockSilent:
		return nil, ErrNoBlockAnswer
	case FakeBlockMissingPiece:
		return nil, ErrPeerLacksPiece
	case FakeBlockWrongBytes:
		return nil, ErrBadPiece
	}
	data, err := target.pieceBytes(infoHash, index)
	if err == nil && sha1.Sum(data) != layout.pieces[index] {
		err = ErrBadPiece
	}
	return data, err
}

// askPeer returns the named fake peer when it has the torrent.
func (c *FakeClient) askPeer(ctx context.Context, infoHash [20]byte, peer string) (*FakeClient, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	target := c.swarm.clientAt(peer)
	if target == nil {
		return nil, ErrNoPeer
	}
	if target == c {
		return nil, ErrOwnAddress
	}
	target.mu.RLock()
	defer target.mu.RUnlock()
	if target.torrents[infoHash] == nil {
		return nil, ErrNoPeer
	}
	return target, nil
}
