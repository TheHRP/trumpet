// Package auditround runs the rounds that internal/audit schedules. It asks each
// peer of a round for one block, once more when there is no answer, and compares
// the block with this client's own copy on disk.
package auditround

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// maxLastBlocks bounds the memory of which block each peer was asked for. When it
// is full, a new peer takes the place of any other.
const maxLastBlocks = 10_000

// auditedPeer names one peer of one dataset.
type auditedPeer struct {
	datasetID [20]byte
	peer      netip.AddrPort
}

// Clock is the runner's time source.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// Runner runs one round at a time. It remembers the block each peer was last
// asked for.
type Runner struct {
	Client    swarm.Client
	Clock     Clock
	lastBlock map[auditedPeer]audit.Block
}

// LocalAddresses returns the addresses of this computer's interfaces.
func LocalAddresses() ([]netip.Addr, error) {
	addresses, err := net.InterfaceAddrs()
	var own []netip.Addr
	for _, address := range addresses {
		if prefix, err := netip.ParsePrefix(address.String()); err == nil {
			own = append(own, prefix.Addr())
		}
	}
	return own, err
}

// Run runs one round against local and reports each peer's result. It returns an
// error only when this client could not audit.
func (r *Runner) Run(ctx context.Context, round *audit.Round, local *Copy, report func(audit.Result)) error {
	ask := func(peers []netip.AddrPort) error {
		for _, peer := range peers {
			if round.Done() {
				break
			}
			result, err := r.Audit(ctx, local, peer)
			if err != nil {
				return err
			}
			round.Took(peer, result.Outcome)
			report(result)
		}
		return nil
	}
	if err := ask(round.Refresh); err != nil || !round.LookUp() {
		return err
	}
	lookup, cancel := context.WithCancel(ctx)
	timeout := r.Clock.After(audit.LookupTimeout)
	go func() {
		select {
		case <-timeout:
			cancel()
		case <-lookup.Done():
		}
	}()
	addresses, err := r.Client.FindPeers(lookup, round.DatasetID)
	cancel()
	if err != nil {
		return nil // The round has no peers. The next one looks again.
	}
	return ask(round.Choose(addresses, rand.Shuffle))
}

// Audit audits one peer, and once more after RetryDelay if it gave no
// answer.
func (r *Runner) Audit(ctx context.Context, local *Copy, peer netip.AddrPort) (audit.Result, error) {
	auditor := audit.New(r.Client, nil, r.Clock.Now)
	key := auditedPeer{local.info.InfoHash, peer}
	request := audit.Request{
		Peer: peer.String(), DatasetID: local.info.InfoHash,
		Size: local.size, PieceLength: local.info.PieceLength, Local: local,
	}
	for retried := false; ; retried = true {
		request.PreviousBlock = nil
		if block, ok := r.lastBlock[key]; ok {
			request.PreviousBlock = &block
		}
		result, err := auditor.Audit(ctx, request)
		if errors.Is(err, audit.ErrNoAlternativeBlock) {
			// The dataset is one block, so there is nothing else to ask for.
			request.PreviousBlock = nil
			result, err = auditor.Audit(ctx, request)
		}
		switch {
		case err == nil && result.Outcome == audit.LocalCopyUnusable:
			return result, result.Err
		case err == nil && (result.Outcome != audit.NoAnswer || errors.Is(result.Err, swarm.ErrOwnAddress)):
			// An answer counts, also when the client is stopping.
		case ctx.Err() != nil:
			return result, ctx.Err()
		case err != nil:
			return result, err
		}
		r.remember(key, result.Block)
		if result.Outcome != audit.NoAnswer || errors.Is(result.Err, swarm.ErrOwnAddress) || retried {
			return result, nil
		}
		select {
		case <-r.Clock.After(audit.RetryDelay):
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
}

func (r *Runner) remember(key auditedPeer, block audit.Block) {
	if r.lastBlock == nil {
		r.lastBlock = make(map[auditedPeer]audit.Block)
	}
	if _, known := r.lastBlock[key]; !known && len(r.lastBlock) >= maxLastBlocks {
		for other := range r.lastBlock {
			delete(r.lastBlock, other)
			break
		}
	}
	r.lastBlock[key] = block
}

// Copy reads blocks of a dataset this client holds complete.
type Copy struct {
	root *os.Root
	info swarm.MetadataInfo
	size int64
}

// OpenCopy opens the complete dataset in dir, whose torrent client has open. The
// caller closes the copy.
func OpenCopy(client swarm.FollowerClient, datasetID [20]byte, dir string) (*Copy, error) {
	// From the open torrent, because the file in torrents/ is a cache.
	torrent, found, err := client.Metadata(datasetID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, swarm.ErrTorrentNotFound
	}
	local := new(Copy)
	if local.info, err = swarm.ReadMetadata(torrent.Metadata); err != nil {
		return nil, err
	}
	if local.info.InfoHash != datasetID {
		return nil, swarm.ErrInfoHashMismatch
	}
	if local.root, err = OpenFolder(dir); err != nil {
		return nil, err
	}
	for _, size := range local.info.FileSizes {
		local.size += size
	}
	return local, nil
}

// Close closes the dataset folder.
func (c *Copy) Close() error { return c.root.Close() }

// OpenFolder opens a dataset folder for a whole round, so that a link put in its
// place later leads nowhere. It refuses one put there since the folder was
// checked.
func OpenFolder(dir string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	opened, openedErr := root.Stat(".")
	named, namedErr := os.Lstat(dir)
	err = errors.Join(openedErr, namedErr)
	if err == nil && !os.SameFile(opened, named) {
		err = fmt.Errorf("%w: %s is a link", store.ErrOutside, dir)
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

// Complete is true: only a complete, verified dataset gets an audit round.
func (c *Copy) Complete() bool { return true }

// ReadBlock reads part of a piece from the files it covers.
func (c *Copy) ReadBlock(piece, begin, length int) ([]byte, error) {
	var block bytes.Buffer
	err := c.copyTo(&block, int64(piece)*c.info.PieceLength+int64(begin), int64(length))
	return block.Bytes(), err
}

// CheckBlock hashes the piece that holds the block.
func (c *Copy) CheckBlock(piece, _, _ int) error {
	start := int64(piece) * c.info.PieceLength
	hash := sha1.New()
	if err := c.copyTo(hash, start, min(c.info.PieceLength, c.size-start)); err != nil {
		return err
	}
	if !bytes.Equal(hash.Sum(nil), c.info.PieceHashes[piece*sha1.Size:][:sha1.Size]) {
		return fmt.Errorf("%w: piece %d", swarm.ErrPieceMismatch, piece)
	}
	return nil
}

// copyTo writes length bytes of the dataset, starting at from, to w.
func (c *Copy) copyTo(w io.Writer, from, length int64) error {
	for i, name := range c.info.Files {
		size := c.info.FileSizes[i]
		if from >= size {
			from -= size
			continue
		}
		part := min(length, size-from)
		if err := copyFilePart(w, c.root, name, from, part); err != nil {
			return err
		}
		if length -= part; length == 0 {
			return nil
		}
		from = 0
	}
	return io.ErrUnexpectedEOF
}

// copyFilePart returns ErrPieceMismatch for a file that is missing, too short or
// not a file.
// Any other error may pass, and does not show that the copy is damaged.
func copyFilePart(w io.Writer, root *os.Root, name string, from, length int64) error {
	// O_NONBLOCK keeps a FIFO put in the file's place from blocking the open.
	file, err := root.OpenFile(filepath.FromSlash(name), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer file.Close()
		if info, err := file.Stat(); err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("%w: %s is not a file", swarm.ErrPieceMismatch, name)
		}
		_, err = io.CopyN(w, io.NewSectionReader(file, from, length), length)
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: read %s: %w", swarm.ErrPieceMismatch, name, err)
	}
	return err
}
