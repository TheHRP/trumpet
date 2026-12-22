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
