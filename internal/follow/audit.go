package follow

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
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// auditTick is how often the hold step looks for a due audit round.
	auditTick = time.Minute
	// maxLastBlocks bounds the memory of which block each peer was asked for.
	maxLastBlocks = 10_000
)

// auditedPeer names one peer of one dataset.
type auditedPeer struct {
	datasetID [20]byte
	peer      netip.AddrPort
}

// localAddresses returns the addresses of this computer's interfaces.
func localAddresses() []netip.Addr {
	// Without the list, nothing is known to be this client's own. A request
	// that reaches the client itself is still recognised.
	addresses, _ := net.InterfaceAddrs()
	var own []netip.Addr
	for _, address := range addresses {
		if prefix, err := netip.ParsePrefix(address.String()); err == nil {
			own = append(own, prefix.Addr())
		}
	}
	return own
}

// held returns the complete datasets this feed lists, with their scores.
func (h *holder) held() []audit.Held {
	var held []audit.Held
	for _, dataset := range h.datasets {
		if record, ok := h.state.Dataset(dataset.DatasetID); !ok || !record.Complete || dataset.Status != index.StatusListed {
			continue
		}
		id := datasetInfoHash(dataset.DatasetID)
		if score, err := place.Score(h.opts.ClientID, id, float64(dataset.Weight)); err == nil {
			held = append(held, audit.Held{DatasetID: id, Score: score})
		}
	}
	return held
}

// startAudits starts the audit round that is due, if there is one. Rounds run
// one at a time, beside the downloads.
func (h *holder) startAudits(ctx context.Context) {
	if h.auditing || h.state == nil || ctx.Err() != nil {
		return
	}
	for _, address := range h.ownAddresses() {
		h.ledger.AddOwn(address)
	}
	held := slices.DeleteFunc(h.held(), func(dataset audit.Held) bool {
		id := infoHashText(dataset.DatasetID)
		return !h.seeding[id] || h.refused[id]
	})
	now := h.clock.Now()
	round, due := audit.NextRound(held, h.ledger, now)
	if !due {
		return
	}
	// Saved before the first audit, so a client that keeps restarting does not
	// audit more often.
	h.ledger.Start(round, now)
	if !h.saveLedger() {
		return
	}
	h.auditing = true
	h.running++
	go func() {
		err := h.auditRound(ctx, round)
		h.results <- holdResult{kind: roundDone, dataset: index.Dataset{DatasetID: infoHashText(round.DatasetID)}, err: err}
	}()
}

// auditRound runs one round and reports each peer's result. It returns an error
// only when this client could not audit.
func (h *holder) auditRound(ctx context.Context, round audit.Round) error {
	local, err := h.openLocal(round.DatasetID)
	if err != nil {
		return err
	}
	ask := func(peers []netip.AddrPort) error {
		for _, peer := range peers {
			if round.Done() {
				break
			}
			result, err := h.auditPeer(ctx, local, peer)
			if err != nil {
				return err
			}
			round.Took(peer, result.Outcome)
			h.results <- holdResult{kind: audited, audit: result}
		}
		return nil
	}
	if err := ask(round.Refresh); err != nil || !round.LookUp() {
		return err
	}
	lookup, cancel := withTimeout(ctx, h.clock, audit.LookupTimeout, ErrDHTTimeout)
	addresses, err := h.client.FindPeers(lookup, round.DatasetID)
	cancel(nil)
	if err != nil {
		return nil // The round has no peers. The next one looks again.
	}
	return ask(round.Choose(addresses, rand.Shuffle))
}

// auditPeer audits one peer, and once more after RetryDelay if it gave no
// answer.
func (h *holder) auditPeer(ctx context.Context, local *localCopy, peer netip.AddrPort) (audit.Result, error) {
	auditor := audit.New(h.client, nil, h.clock.Now)
	key := auditedPeer{local.info.InfoHash, peer}
	request := audit.Request{
		Peer: peer.String(), DatasetID: local.info.InfoHash,
		Size: local.size, PieceLength: local.info.PieceLength, Local: local,
	}
	for retried := false; ; retried = true {
		request.PreviousBlock = nil
		if block, ok := h.lastBlock[key]; ok {
			request.PreviousBlock = &block
		}
		result, err := auditor.Audit(ctx, request)
		if errors.Is(err, audit.ErrNoAlternativeBlock) {
			// The dataset is one block, so there is nothing else to ask for.
			request.PreviousBlock = nil
			result, err = auditor.Audit(ctx, request)
		}
		switch {
		case ctx.Err() != nil:
			return result, ctx.Err()
		case err != nil:
			return result, err
		case result.Outcome == audit.LocalCopyUnusable:
			return result, result.Err
		}
		if len(h.lastBlock) >= maxLastBlocks {
			clear(h.lastBlock)
		}
		h.lastBlock[key] = result.Block
		if result.Outcome != audit.NoAnswer || errors.Is(result.Err, swarm.ErrOwnAddress) || retried {
			return result, nil
		}
		select {
		case <-h.clock.After(audit.RetryDelay):
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
}

// finishAudit takes one audit result, or the end of a round.
func (h *holder) finishAudit(ctx context.Context, result holdResult) {
	if result.kind == audited {
		if errors.Is(result.audit.Err, swarm.ErrOwnAddress) {
			if peer, err := netip.ParseAddrPort(result.audit.Peer); err == nil {
				h.ledger.AddOwn(peer.Addr())
			}
		} else {
			h.ledger.Record(result.audit)
		}
		h.saveLedger()
		return
	}
	h.auditing = false
	h.running--
	id := result.dataset.DatasetID
	switch {
	case ctx.Err() != nil:
		return
	case errors.Is(result.err, swarm.ErrPieceMismatch) && h.store.CheckPresent() == nil:
		h.damaged(result.dataset)
	case result.err != nil:
		h.problemOnce(id, fmt.Errorf("not audited: %w", result.err))
	}
	h.startAudits(ctx)
}

// damaged takes a dataset whose copy failed a piece check out of service.
func (h *holder) damaged(dataset index.Dataset) {
	id := dataset.DatasetID
	h.record(id, false)
	h.refuse(dataset, errors.New("the copy on disk is damaged; left alone and not seeded"))
	if !h.seeding[id] {
		return
	}
	delete(h.seeding, id)
	dir, err := h.store.DatasetDir(id)
	if err == nil {
		err = h.client.StopSeedingFrom(datasetInfoHash(id), dir)
	}
	if err != nil {
		h.problem(id, fmt.Errorf("stop seeding: %w", err))
	}
}

func (h *holder) saveLedger() bool {
	if err := h.state.SetAuditLedger(h.ledger); err != nil {
		h.problem("", fmt.Errorf("record the audits: %w", err))
		return false
	}
	return h.saveState()
}

// localCopy reads blocks of a dataset this client holds complete.
type localCopy struct {
	dir  string
	info swarm.MetadataInfo
	size int64
}

func (h *holder) openLocal(datasetID [20]byte) (*localCopy, error) {
	id := infoHashText(datasetID)
	dir, err := h.store.PlainDatasetDir(id)
	if err != nil {
		return nil, err
	}
	metadata, err := h.store.LoadDatasetTorrent(id)
	if err != nil {
		return nil, err
	}
	local := &localCopy{dir: dir}
	if local.info, err = swarm.ReadMetadata(metadata); err != nil {
		return nil, err
	}
	if local.info.InfoHash != datasetID {
		return nil, swarm.ErrInfoHashMismatch
	}
	for _, size := range local.info.FileSizes {
		local.size += size
	}
	return local, nil
}

// Complete is true: only a complete, verified dataset gets an audit round.
func (c *localCopy) Complete() bool { return true }

// ReadBlock reads part of a piece from the files it covers.
func (c *localCopy) ReadBlock(piece, begin, length int) ([]byte, error) {
	var block bytes.Buffer
	err := c.copyTo(&block, int64(piece)*c.info.PieceLength+int64(begin), int64(length))
	return block.Bytes(), err
}

// CheckBlock hashes the piece that holds the block.
func (c *localCopy) CheckBlock(piece, _, _ int) error {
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
func (c *localCopy) copyTo(w io.Writer, from, length int64) error {
	for i, name := range c.info.Files {
		size := c.info.FileSizes[i]
		if from >= size {
			from -= size
			continue
		}
		part := min(length, size-from)
		if err := copyFilePart(w, c.dir, name, from, part); err != nil {
			return err
		}
		if length -= part; length == 0 {
			return nil
		}
		from = 0
	}
	return io.ErrUnexpectedEOF
}

// copyFilePart returns ErrPieceMismatch for a file that is missing or too short.
// Any other error may pass, and does not show that the copy is damaged.
func copyFilePart(w io.Writer, dir, name string, from, length int64) error {
	file, err := os.OpenInRoot(dir, filepath.FromSlash(name))
	if err == nil {
		defer file.Close()
		_, err = io.CopyN(w, io.NewSectionReader(file, from, length), length)
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: read %s: %w", swarm.ErrPieceMismatch, name, err)
	}
	return err
}
