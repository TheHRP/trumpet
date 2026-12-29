package swarm

import (
	"context"
	"errors"
)

// ErrOffline marks an operation that would need the network. An
// OfflineClient only builds torrents from local directories; it never opens
// a socket.
var ErrOffline = errors.New("swarm: offline client has no network")

// OfflineClient is the network-free half of Client. It creates deterministic
// public torrents from a local directory and refuses every operation that
// would touch the DHT, a peer or a listening socket. `publish --no-seed`
// uses it, so an offline publish cannot announce or seed anything.
//
// The zero value is ready to use.
type OfflineClient struct{}

var (
	_ Client         = (*OfflineClient)(nil)
	_ FollowerClient = (*OfflineClient)(nil)
)

// NewOfflineClient returns a Client whose network operations all fail with
// ErrOffline.
func NewOfflineClient() *OfflineClient { return &OfflineClient{} }

// LocalClient is an alias for OfflineClient.
type LocalClient = OfflineClient

// NewLocalClient is an alias for NewOfflineClient.
func NewLocalClient() *OfflineClient { return NewOfflineClient() }

// Create builds a public v1 torrent from dir without seeding it.
func (c *OfflineClient) Create(ctx context.Context, dir string, pieceLength int64) (Torrent, error) {
	return c.create(ctx, dir, "", pieceLength)
}

// CreateNamed is Create with the info dictionary's name set to name.
func (c *OfflineClient) CreateNamed(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if name == "" {
		return Torrent{}, errors.New("swarm: torrent name is empty")
	}
	return c.create(ctx, dir, name, pieceLength)
}

func (c *OfflineClient) create(ctx context.Context, dir, name string, pieceLength int64) (Torrent, error) {
	if err := ctx.Err(); err != nil {
		return Torrent{}, err
	}
	torrent, _, err := buildNamedTorrent(dir, name, pieceLength)
	return torrent, err
}

// ListeningPort returns 0: an offline client has no socket.
func (c *OfflineClient) ListeningPort() int { return 0 }

// Close is a no-op: an OfflineClient holds no resources.
func (c *OfflineClient) Close() {}

// Seed refuses: seeding would open the network.
func (c *OfflineClient) Seed(context.Context, string, int64) (Torrent, error) {
	return Torrent{}, ErrOffline
}

// SeedNamed refuses: seeding would open the network.
func (c *OfflineClient) SeedNamed(context.Context, string, string, int64) (Torrent, error) {
	return Torrent{}, ErrOffline
}

// Fetch refuses: fetching would open the network.
func (c *OfflineClient) Fetch(context.Context, [20]byte, string, []string, func(FetchProgress)) error {
	return ErrOffline
}

// FetchMetadata refuses: fetching metadata would open the network.
func (c *OfflineClient) FetchMetadata(context.Context, [20]byte) (Torrent, error) {
	return Torrent{}, ErrOffline
}

// StopSeeding refuses: there is no local seeding session.
func (c *OfflineClient) StopSeeding([20]byte) error { return ErrOffline }

// Remove refuses: there is no local seeding session.
func (c *OfflineClient) Remove([20]byte) error { return ErrOffline }

// Peers refuses: there is no local peer session.
func (c *OfflineClient) Peers([20]byte) ([]Peer, error) { return nil, ErrOffline }

// RequestBlock refuses: asking a peer would open the network.
func (c *OfflineClient) RequestBlock(context.Context, [20]byte, string, int, int, int) ([]byte, error) {
	return nil, ErrOffline
}

// ClaimsAll refuses: asking a peer would open the network.
func (c *OfflineClient) ClaimsAll(context.Context, [20]byte, string, int) (bool, error) {
	return false, ErrOffline
}

// FindPeers refuses: a DHT lookup would open the network.
func (c *OfflineClient) FindPeers(context.Context, [20]byte) ([]string, error) {
	return nil, ErrOffline
}

// Announce refuses: announcing would open the network.
func (c *OfflineClient) Announce(context.Context, [20]byte) error { return ErrOffline }

// Verify refuses: verification belongs to a seeding client.
func (c *OfflineClient) Verify(context.Context, [20]byte) ([]int, error) { return nil, ErrOffline }

// PutMutable refuses: a DHT put would open the network.
func (c *OfflineClient) PutMutable(context.Context, [32]byte, []byte, int64, []byte, [64]byte) error {
	return ErrOffline
}

// GetMutable refuses: a DHT get would open the network.
func (c *OfflineClient) GetMutable(context.Context, [32]byte, []byte) ([]byte, int64, [64]byte, error) {
	return nil, 0, [64]byte{}, ErrOffline
}

// PutImmutable refuses: a DHT put would open the network.
func (c *OfflineClient) PutImmutable(context.Context, []byte) ([20]byte, error) {
	return [20]byte{}, ErrOffline
}

// GetImmutable refuses: a DHT get would open the network.
func (c *OfflineClient) GetImmutable(context.Context, [20]byte) ([]byte, error) {
	return nil, ErrOffline
}

// Metadata refuses: metadata belongs to a running client.
func (c *OfflineClient) Metadata([20]byte) (Torrent, bool, error) {
	return Torrent{}, false, ErrOffline
}

// SeedTorrent refuses: seeding would open the network.
func (c *OfflineClient) SeedTorrent(context.Context, []byte, string) (Torrent, error) {
	return Torrent{}, ErrOffline
}

// ResumeSeeding refuses: seeding would open the network.
func (c *OfflineClient) ResumeSeeding(context.Context, []byte, string) (Torrent, error) {
	return Torrent{}, ErrOffline
}

// StopSeedingFrom refuses: there is no local seeding session.
func (c *OfflineClient) StopSeedingFrom([20]byte, string) error { return ErrOffline }

// RemoveFrom refuses: there is no local seeding session.
func (c *OfflineClient) RemoveFrom([20]byte, string) error { return ErrOffline }

// Release refuses: there is no local seeding session.
func (c *OfflineClient) Release([20]byte, string) error { return ErrOffline }

// HandleMessages refuses: messages need connected peers.
func (c *OfflineClient) HandleMessages([20]byte, string, *MessageHandler) error { return ErrOffline }

// MessagePeers returns nothing: there are no connected peers.
func (c *OfflineClient) MessagePeers([20]byte, string) []string { return nil }

// SendMessage refuses: a message would open the network.
func (c *OfflineClient) SendMessage([20]byte, string, string, []byte) error { return ErrOffline }

// HintPeers does nothing: there is no fetch to help.
func (c *OfflineClient) HintPeers([20]byte, []string) {}
