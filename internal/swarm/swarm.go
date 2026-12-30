// Package swarm keeps the BitTorrent and DHT libraries behind one interface.
//
// The DHT interface carries BEP 44 items. A value is the bencoded form of the
// BEP 44 v field, not the decoded Go value. Callers sign mutable items; this
// package never holds a private key.
package swarm

import (
	"context"
	"errors"
)

const (
	// MaxValueSize is BEP 44's limit on the bencoded v field.
	MaxValueSize = 1000
	// MaxSaltSize is BEP 44's limit on the salt field.
	MaxSaltSize = 64
)

var (
	// ErrNotFound means no item is stored at the requested target.
	ErrNotFound = errors.New("swarm: item not found")
	// ErrInvalidSignature means a BEP 44 signature does not verify for the
	// public key, salt, sequence number and value it came with.
	ErrInvalidSignature = errors.New("swarm: invalid BEP 44 signature")
	// ErrValueTooBig means a bencoded v field is larger than MaxValueSize.
	ErrValueTooBig = errors.New("swarm: bencoded value exceeds 1000 bytes")
	// ErrSaltTooBig means a salt is larger than MaxSaltSize.
	ErrSaltTooBig = errors.New("swarm: salt exceeds 64 bytes")
	// ErrSequenceNotNewer means a mutable item did not replace a stored item
	// with the same or a higher sequence number.
	ErrSequenceNotNewer = errors.New("swarm: sequence number does not advance the stored item")
	// ErrPieceMismatch means the files on disk do not match the torrent
	// metadata a seed was asked to use. No upload is enabled for it.
	ErrPieceMismatch = errors.New("swarm: seeded files do not match the torrent")
	// ErrNoDHTAnswer means no DHT node answered a peer lookup, so it says
	// nothing about the peers.
	ErrNoDHTAnswer = errors.New("swarm: no DHT node answered")
	// ErrNoMessagePeer means no connected peer of the torrent has that
	// address and supports the extension message.
	ErrNoMessagePeer = errors.New("swarm: no connected peer supports the message")
)

// DHT is the BEP 44 item store. Implementations verify mutable-item
// signatures on both put and get; an item whose signature does not verify is
// never returned.
//
// The value arguments and results are bencoded v fields. A mutable item's
// target is derived from its public key and salt; an immutable item's target
// is the SHA-1 of its bencoded value.
type DHT interface {
	// PutMutable stores a mutable item signed by publicKey. The caller signs
	// SigningBytes(salt, seq, value) and passes the signature.
	PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error

	// GetMutable returns the mutable item with the highest sequence number
	// stored for publicKey and salt.
	GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) (value []byte, seq int64, signature [64]byte, err error)

	// PutImmutable stores an immutable item and returns its target.
	PutImmutable(ctx context.Context, value []byte) (target [20]byte, err error)

	// GetImmutable returns the immutable item stored at target.
	GetImmutable(ctx context.Context, target [20]byte) (value []byte, err error)
}

// Client is one running swarm client: the BEP 44 DHT and BitTorrent on one
// port, bound to one data directory. No library type appears in this
// interface, so the BitTorrent library can be replaced.
//
// A peer is a BitTorrent peer. It is a holder only when it holds a whole
// dataset; this interface reports piece claims, not holder status.
type Client interface {
	DHT

	// Close stops the client and releases its port. It does not delete
	// files.
	Close()

	// Create builds a public BitTorrent v1 torrent from dir with the given
	// piece length and returns its info hash and .torrent metadata. It does
	// not seed the torrent. The info dictionary's name is dir's base name.
	Create(ctx context.Context, dir string, pieceLength int64) (Torrent, error)

	// CreateNamed is Create with the info dictionary's name set to name.
	// name is one path component, not a path. The torrent's file list and
	// every other field are built exactly as Create builds them.
	CreateNamed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error)

	// Seed builds a public v1 torrent from dir, adds it to the client and
	// seeds it. dir must be inside the client's data directory.
	Seed(ctx context.Context, dir string, pieceLength int64) (Torrent, error)

	// SeedNamed is Seed with the info dictionary's name set to name. It is
	// the seeding counterpart of CreateNamed, so a dataset directory whose
	// on-disk base name differs from its torrent name still has one ID.
	SeedNamed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error)

	// Fetch downloads the torrent named by infoHash into dir. If files is
	// empty it fetches every file; otherwise it fetches only the named
	// slash-separated file paths. File paths are relative to the torrent's
	// root and are written directly under dir: the torrent name is not added
	// as another directory. dir must be inside the client's data directory.
	// The progress callback is called as bytes arrive and once more on
	// completion.
	Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(FetchProgress)) error

	// FetchMetadata downloads only the torrent metadata for infoHash. It
	// writes no data file and returns the metadata only after its info
	// dictionary hashes to infoHash, so a caller can trust the torrent name,
	// file list and piece hashes before selecting any file.
	FetchMetadata(ctx context.Context, infoHash [20]byte) (Torrent, error)

	// StopSeeding stops uploading the torrent, answers to audits included, and
	// closes its connections. It keeps its files, and the torrent stays open.
	StopSeeding(infoHash [20]byte) error

	// Remove stops the torrent and deletes its files from the directory it
	// was seeded or fetched into.
	Remove(infoHash [20]byte) error

	// Peers lists the torrent's connected peers.
	Peers(infoHash [20]byte) ([]Peer, error)

	// RequestBlock asks one given peer for one block of a torrent and returns
	// the bytes. index is the piece index, begin the byte offset inside that
	// piece, and length the number of bytes. The context bounds the exchange;
	// the real implementation also applies the audit timeouts from
	// ARCHITECTURE.md when the context has no earlier deadline. It uses a
	// dedicated BitTorrent peer-protocol connection to that peer only: it
	// never asks another peer for the block and never writes the block to disk.
	// It returns ErrOwnAddress when the peer turns out to be this client.
	RequestBlock(ctx context.Context, infoHash [20]byte, peer string, index, begin, length int) ([]byte, error)

	// ClaimsAll asks one peer, over a connection of its own, whether it is a
	// full-claim peer of infoHash. pieces is the torrent's piece count; the
	// torrent need not be open here. It is false for this client itself. A
	// claim is not proof: only an audit is.
	ClaimsAll(ctx context.Context, infoHash [20]byte, peer string, pieces int) (bool, error)

	// FindPeers looks up peers for infoHash in the DHT and returns their
	// IP:port addresses. No address means that the DHT knows of no peer. When
	// no DHT node answered, the error is ErrNoDHTAnswer.
	FindPeers(ctx context.Context, infoHash [20]byte) ([]string, error)

	// Announce announces infoHash to the DHT.
	Announce(ctx context.Context, infoHash [20]byte) error

	// Verify re-hashes the torrent's pieces and returns the indexes that
	// are incomplete or failed their hash.
	Verify(ctx context.Context, infoHash [20]byte) ([]int, error)
}

// FollowerClient is the optional part of a Client that a follower uses to
// keep an index version. It is separate from Client so a caller that only
// fetches or audits datasets does not have to implement index-specific
// operations. Real, FakeClient and OfflineClient implement it.
//
// Every operation that names a directory confines the torrent to that exact
// directory and returns ErrTorrentNotFound when the torrent is open in a
// different one. Metadata and SeedTorrent never expose a library type.
type FollowerClient interface {
	Client

	// Metadata returns the public .torrent metadata for a torrent the client
	// already knows. found is false when the info hash is unknown. The
	// metadata is for the caller to verify against the info hash.
	Metadata(infoHash [20]byte) (torrent Torrent, found bool, err error)

	// SeedTorrent adds a torrent from its public .torrent metadata and seeds
	// the files already present in dir. Unlike Seed, it does not rebuild the
	// info dictionary from dir, so a torrent whose file order is part of its
	// format keeps the same info hash. dir must be inside the client's data
	// directory. Every piece is verified before the torrent becomes a
	// source; a mismatch returns ErrPieceMismatch and leaves no source
	// behind for a newly added torrent.
	SeedTorrent(ctx context.Context, metadata []byte, dir string) (Torrent, error)

	// ResumeSeeding is SeedTorrent for files the caller already knows passed
	// a full piece check, so a restart does not read every byte again. It
	// checks only that every file is there with its full size; a missing or
	// short one returns ErrPieceMismatch and leaves no source behind.
	ResumeSeeding(ctx context.Context, metadata []byte, dir string) (Torrent, error)

	// StopSeedingFrom stops uploading a torrent only when it is open in dir.
	StopSeedingFrom(infoHash [20]byte, dir string) error

	// RemoveFrom stops a torrent and deletes its files only when it is open
	// in dir.
	RemoveFrom(infoHash [20]byte, dir string) error

	// Release drops a torrent from the client but keeps its files, only when
	// it is open in dir.
	Release(infoHash [20]byte, dir string) error

	// HandleMessages registers the BEP 10 extension message name on one
	// torrent. It applies to connections made after the call, so register
	// before the torrent is opened. The registration outlives the torrent;
	// a nil handler removes it.
	HandleMessages(infoHash [20]byte, name string, handler *MessageHandler) error

	// MessagePeers lists the torrent's connected peers that support the
	// message, by the address MessageHandler describes.
	MessagePeers(infoHash [20]byte, name string) []string

	// SendMessage queues payload for one of MessagePeers. It returns
	// ErrNoMessagePeer when that peer is not connected. A nil error does not
	// prove delivery.
	SendMessage(infoHash [20]byte, name, peer string, payload []byte) error

	// HintPeers names peers that Fetch and FetchMetadata dial for infoHash as
	// well as those the DHT returns. It replaces earlier hints; an empty list
	// removes them.
	HintPeers(infoHash [20]byte, peers []string)
}
