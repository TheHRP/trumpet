package swarm

import (
	"context"
	"crypto/sha1"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/dht/v2/exts/getput"
	"github.com/anacrolix/torrent/bencode"
)

var (
	newDHTServer = dht.NewServer
	putBEP44     = getput.Put
	getBEP44     = getput.Get
)

// Real is a DHT backed by an anacrolix/dht server.
type Real struct {
	server *dht.Server
}

var _ DHT = (*Real)(nil)

// New starts a DHT node, bootstraps it from the public routers and returns a
// Real backed by it. The caller closes it with Close.
func New(ctx context.Context) (*Real, error) {
	server, err := newDHTServer(nil)
	if err != nil {
		return nil, err
	}
	if _, err := server.BootstrapContext(ctx); err != nil {
		server.Close()
		return nil, err
	}
	return &Real{server: server}, nil
}

// Close shuts down the DHT node.
func (r *Real) Close() {
	r.server.Close()
}

// Linked reports whether the DHT library is linked into the binary. The
// cmd/trumpet anchor calls it so make cross proves the static build carries
// the dependency.
func Linked() bool {
	return newDHTServer != nil && putBEP44 != nil && getBEP44 != nil
}

// PutMutable stores a mutable item. The caller has signed
// SigningBytes(salt, seq, value) with the private half of publicKey.
func (r *Real) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	if err := checkMutable(publicKey, salt, seq, value, signature); err != nil {
		return err
	}
	target := bep44.MakeMutableTarget(publicKey, salt)
	p := bep44.Put{
		V:    bencode.Bytes(value),
		K:    &publicKey,
		Salt: salt,
		Seq:  seq,
		Sig:  signature,
	}
	_, err := putBEP44(ctx, target, r.server, salt, func(int64) bep44.Put { return p })
	return err
}

// GetMutable returns the highest-sequence mutable item stored for publicKey
// and salt. An item whose signature does not verify is not returned.
func (r *Real) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	target := bep44.MakeMutableTarget(publicKey, salt)
	res, _, err := getBEP44(ctx, target, r.server, nil, salt)
	if err != nil {
		return nil, 0, [64]byte{}, getError(err)
	}
	if !res.Mutable {
		return nil, 0, [64]byte{}, ErrNotFound
	}
	if !verifyMutable(publicKey, salt, res.Seq, res.V, res.Sig) {
		return nil, 0, [64]byte{}, ErrInvalidSignature
	}
	return res.V, res.Seq, res.Sig, nil
}

// PutImmutable stores an immutable item and returns its target.
func (r *Real) PutImmutable(ctx context.Context, value []byte) ([20]byte, error) {
	if len(value) > MaxValueSize {
		return [20]byte{}, ErrValueTooBig
	}
	target := sha1.Sum(value)
	p := bep44.Put{V: bencode.Bytes(value)}
	_, err := putBEP44(ctx, target, r.server, nil, func(int64) bep44.Put { return p })
	return target, err
}

// GetImmutable returns the immutable item stored at target.
func (r *Real) GetImmutable(ctx context.Context, target [20]byte) ([]byte, error) {
	res, _, err := getBEP44(ctx, target, r.server, nil, nil)
	if err != nil {
		return nil, getError(err)
	}
	if res.Mutable || sha1.Sum(res.V) != target {
		return nil, ErrNotFound
	}
	return res.V, nil
}

// getError maps the library's plain "value not found" error to ErrNotFound and
// leaves transport and context errors alone.
func getError(err error) error {
	if err.Error() == "value not found" {
		return ErrNotFound
	}
	return err
}
