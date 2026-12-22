package swarm

import (
	"bytes"
	"context"
	"crypto/sha1"
	"sync"
)

type fakeMutableItem struct {
	seq       int64
	value     []byte
	signature [64]byte
}

// Fake is an in-memory DHT for tests. It enforces the BEP 44 rules the real
// implementation relies on: a bencoded value is at most 1000 bytes, a mutable
// item's signature must verify, and a lower sequence number never replaces a
// higher one.
//
// LoseAll simulates an item lapsing from the DHT. SetFault simulates an
// outage.
type Fake struct {
	mu        sync.RWMutex
	mutable   map[[sha1.Size]byte]fakeMutableItem
	immutable map[[sha1.Size]byte][]byte
	fault     error

	swarmOnce sync.Once
	swarmNet  *FakeSwarm
}

// NewFake returns an empty Fake.
func NewFake() *Fake {
	return &Fake{
		mutable:   make(map[[sha1.Size]byte]fakeMutableItem),
		immutable: make(map[[sha1.Size]byte][]byte),
	}
}

var _ DHT = (*Fake)(nil)

// LoseAll forgets every stored item, as if BEP 44's two-hour expiry passed
// with no re-put.
func (f *Fake) LoseAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mutable = make(map[[sha1.Size]byte]fakeMutableItem)
	f.immutable = make(map[[sha1.Size]byte][]byte)
}

// SetFault makes every operation fail with err until SetFault(nil) clears it.
func (f *Fake) SetFault(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fault = err
}

// PutMutable stores a mutable item if its signature verifies and its sequence
// number is not lower than the stored one. An equal sequence number refreshes
// the stored item only when the value is identical.
func (f *Fake) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.RLock()
	fault := f.fault
	f.mu.RUnlock()
	if fault != nil {
		return fault
	}
	if err := checkMutable(publicKey, salt, seq, value, signature); err != nil {
		return err
	}
	target := mutableTarget(publicKey, salt)

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fault != nil {
		return f.fault
	}
	if stored, ok := f.mutable[target]; ok {
		if stored.seq > seq || (stored.seq == seq && !bytes.Equal(stored.value, value)) {
			return ErrSequenceNotNewer
		}
	}
	f.mutable[target] = fakeMutableItem{
		seq:       seq,
		value:     bytes.Clone(value),
		signature: signature,
	}
	return nil
}

// GetMutable returns the mutable item stored for publicKey and salt. It
// verifies the stored signature before returning it.
func (f *Fake) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, [64]byte{}, err
	}
	target := mutableTarget(publicKey, salt)

	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.fault != nil {
		return nil, 0, [64]byte{}, f.fault
	}
	stored, ok := f.mutable[target]
	if !ok {
		return nil, 0, [64]byte{}, ErrNotFound
	}
	if !verifyMutable(publicKey, salt, stored.seq, stored.value, stored.signature) {
		return nil, 0, [64]byte{}, ErrInvalidSignature
	}
	return bytes.Clone(stored.value), stored.seq, stored.signature, nil
}

// PutImmutable stores an immutable item and returns its target.
func (f *Fake) PutImmutable(ctx context.Context, value []byte) ([20]byte, error) {
	if err := ctx.Err(); err != nil {
		return [20]byte{}, err
	}
	f.mu.RLock()
	fault := f.fault
	f.mu.RUnlock()
	if fault != nil {
		return [20]byte{}, fault
	}
	if len(value) > MaxValueSize {
		return [20]byte{}, ErrValueTooBig
	}
	target := sha1.Sum(value)

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fault != nil {
		return [20]byte{}, f.fault
	}
	f.immutable[target] = bytes.Clone(value)
	return target, nil
}

// GetImmutable returns the immutable item stored at target.
func (f *Fake) GetImmutable(ctx context.Context, target [20]byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.fault != nil {
		return nil, f.fault
	}
	value, ok := f.immutable[target]
	if !ok {
		return nil, ErrNotFound
	}
	return bytes.Clone(value), nil
}
