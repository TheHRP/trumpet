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
	"syscall"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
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

// localAddresses returns the addresses of this computer's interfaces.
func localAddresses() ([]netip.Addr, error) {
	addresses, err := net.InterfaceAddrs()
	var own []netip.Addr
	for _, address := range addresses {
		if prefix, err := netip.ParsePrefix(address.String()); err == nil {
			own = append(own, prefix.Addr())
		}
	}
	return own, err
}

// held returns the complete datasets of this feed that are not deleted or
// voided, with their scores. A retired dataset counts: it leaves only by the
// ordinary eviction. A dataset of empty files does not: it has no block to audit,
// and eviction frees nothing with it.
func (h *holder) held() []audit.Held {
	var held []audit.Held
	for _, dataset := range h.log.datasets {
		if record, ok := h.state.Dataset(dataset.DatasetID); !ok || !record.Complete || record.Bytes <= 0 || takenDown(dataset.Status) {
			continue
		}
		id := datasetInfoHash(dataset.DatasetID)
		if score, err := place.Score(h.opts.ClientID, id, float64(dataset.Weight)); err == nil {
			held = append(held, audit.Held{DatasetID: id, Score: score, Wanted: h.wanted[dataset.DatasetID]})
		}
	}
	return held
}

// updateLedger tells the ledger the time and this computer's own addresses,
// before anything reads it. The reader must use the same now: a later one could
// change the ledger again, and that would not be saved. It reports false when the addresses are unknown: a
// peer in one of those network groups could then count as another holder.
func (h *holder) updateLedger(now time.Time) bool {
	changed := h.ledger.See(now)
	own, err := h.ownAddresses()
	for _, address := range own {
		changed = h.ledger.AddOwn(address) || changed
	}
	if changed {
		h.saveLedger()
	}
	if err != nil {
		h.problemOnce("", fmt.Errorf("no audits while this computer's addresses are unknown: %w", err))
	}
	return err == nil
}

// startAudits starts the audit round that is due, if there is one. Rounds run
// one at a time, beside the downloads.
func (h *holder) startAudits(ctx context.Context) {
	if h.auditing || h.state == nil || ctx.Err() != nil {
		return
	}
	now := h.clock.Now()
	// After a failed save, the loop repeats it before it looks for a round again.
	if !h.updateLedger(now) || h.unsaved {
		return
	}
	held := slices.DeleteFunc(h.held(), func(dataset audit.Held) bool {
		id := infoHashText(dataset.DatasetID)
		_, dropped := h.drops[id]
		return dropped || !h.seeding[id] || h.refused[id] || h.jobs[id] != nil
	})
	round, due := audit.NextRound(held, h.ledger, now)
	if !due {
		return
	}
	// Saved before the first audit, so a client that keeps restarting does not
	// audit more often. A round whose start is not saved has not started.
	before := h.ledger.Clone()
	h.ledger.Start(round, now)
	if !h.saveLedger() {
		h.ledger = before
		if err := h.state.SetAuditLedger(before); err != nil {
			h.problem("", fmt.Errorf("record the audits: %w", err))
		}
		return
	}
	h.auditing = true
	// The round is the dataset's job, so a drop, delete or void ends it before
	// the files are moved or erased.
	id := infoHashText(round.DatasetID)
	ctx = h.startJob(ctx, id)
	go func() {
		err := h.auditRound(ctx, round)
		h.results <- holdResult{kind: roundDone, dataset: index.Dataset{DatasetID: id}, err: err}
	}()
}

// auditRound runs one round and reports each peer's result. It returns an error
// only when this client could not audit.
func (h *holder) auditRound(ctx context.Context, round audit.Round) error {
	local, err := h.openLocal(round.DatasetID)
	if err != nil {
		return err
	}
	defer local.root.Close()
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
		case err == nil && result.Outcome == audit.LocalCopyUnusable:
			return result, result.Err
		case err == nil && (result.Outcome != audit.NoAnswer || errors.Is(result.Err, swarm.ErrOwnAddress)):
			// An answer counts, also when the client is stopping.
		case ctx.Err() != nil:
			return result, ctx.Err()
		case err != nil:
			return result, err
		}
		if _, known := h.lastBlock[key]; !known && len(h.lastBlock) >= maxLastBlocks {
			for other := range h.lastBlock {
				delete(h.lastBlock, other)
				break
			}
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
				h.ledger.LearnOwn(peer.Addr())
			}
		} else if _, here := h.state.Dataset(infoHashText(result.audit.DatasetID)); here {
			// Not after its folder has gone, or the ledger would cover it again.
			h.ledger.Record(result.audit)
		}
		h.saveLedger()
		return
	}
	h.auditing = false
	id := result.dataset.DatasetID
	h.endJob(id)
	stopped := h.takenDown[id]
	delete(h.takenDown, id)
	// Damage is recorded also when the client is stopping, or the next start
	// would vouch for the copy.
	damage := errors.Is(result.err, swarm.ErrPieceMismatch)
	if ctx.Err() != nil && !damage {
		return
	}
	// A round that a drop, delete or void ended is no problem. Damage found before
	// it ended still counts: the dataset may be listed again by now.
	_, dropped := h.drops[id]
	_, folderErr := h.store.PlainDatasetDir(id)
	// A link may have been made during the round, also one that passed.
	err := errors.Join(result.err, folderErr)
	switch {
	case damage && folderErr == nil && (dropped || !h.seeding[id]):
		// The erase may fail, and the old record would then vouch for the copy.
		h.outOfService(id)
	case err == nil || dropped || !h.seeding[id] || stopped && !damage && folderErr == nil:
	case h.store.CheckPresent() != nil:
		h.problemOnce(id, fmt.Errorf("not audited: %w", err))
	case errors.Is(folderErr, fs.ErrNotExist):
		// Not refused, so that fill may fetch it again.
		h.outOfService(id)
	case hopeless(err):
		h.withdraw(result.dataset, fmt.Errorf("left alone and not seeded: %w", err))
	case damage:
		dataset := result.dataset
		if listed, known := h.byID()[id]; known {
			dataset = listed
		}
		h.damage(dataset)
	default:
		h.problemOnce(id, fmt.Errorf("not audited: %w", err))
	}
	h.applyDrops(ctx)
	if stopped || h.damaged[id] {
		h.replan(ctx)
	}
	h.startAudits(ctx)
}

// withdraw refuses a dataset and takes it out of service.
func (h *holder) withdraw(dataset index.Dataset, reason error) {
	h.refuse(dataset, reason)
	h.outOfService(dataset.DatasetID)
}

// outOfService records a dataset as not complete and stops seeding it.
func (h *holder) outOfService(id string) {
	h.record(id, false)
	if h.seeding[id] {
		if err := h.stopSeeding(id); err != nil {
			h.problem(id, err)
		}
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
	root *os.Root
	info swarm.MetadataInfo
	size int64
}

func (h *holder) openLocal(datasetID [20]byte) (*localCopy, error) {
	id := infoHashText(datasetID)
	dir, err := h.store.PlainDatasetDir(id)
	if err != nil {
		return nil, err
	}
	// From the open torrent, because the file in torrents/ is a cache.
	torrent, found, err := h.client.Metadata(datasetID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, swarm.ErrTorrentNotFound
	}
	local := new(localCopy)
	if local.info, err = swarm.ReadMetadata(torrent.Metadata); err != nil {
		return nil, err
	}
	if local.info.InfoHash != datasetID {
		return nil, swarm.ErrInfoHashMismatch
	}
	if local.root, err = openFolder(dir); err != nil {
		return nil, err
	}
	for _, size := range local.info.FileSizes {
		local.size += size
	}
	return local, nil
}

// openFolder opens a dataset folder for a whole round, so that a link put in its
// place later leads nowhere. It refuses one put there since the folder was
// checked.
func openFolder(dir string) (*os.Root, error) {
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
