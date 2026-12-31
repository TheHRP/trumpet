package follow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/auditround"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/swarm"
)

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
			held = append(held, audit.Held{DatasetID: id, Score: score, Wanted: h.wanted[dataset.DatasetID], Victim: h.victims[dataset.DatasetID]})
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

// startAudits starts the audit round that is due for the datasets of any feed, if
// there is one. Rounds run one at a time, beside the downloads.
func (h *holder) startAudits(ctx context.Context) {
	if h.auditing || h.state == nil || ctx.Err() != nil {
		return
	}
	now := h.clock.Now()
	// After a failed save, the loop repeats it before it looks for a round again.
	if !h.updateLedger(now) || h.unsaved {
		return
	}
	var held []audit.Held
	at := make(map[[20]byte]int)
	owners := make(map[[20]byte]*holder)
	for _, feed := range h.feeds {
		for _, dataset := range feed.held() {
			id := infoHashText(dataset.DatasetID)
			if _, dropped := h.drops[id]; dropped || !h.seeding[id] || feed.refused[id] || h.jobs[id] != nil {
				continue
			}
			if i, exists := at[dataset.DatasetID]; exists {
				held[i].Wanted = held[i].Wanted || dataset.Wanted
				held[i].Victim = held[i].Victim || dataset.Victim
				continue
			}
			at[dataset.DatasetID], owners[dataset.DatasetID] = len(held), feed
			held = append(held, dataset)
		}
	}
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
	owner := owners[round.DatasetID]
	ctx = owner.startJob(ctx, id)
	go func() {
		err := owner.auditRound(ctx, round)
		owner.report(holdResult{kind: roundDone, dataset: index.Dataset{DatasetID: id}, err: err})
	}()
}

// auditRound runs one round and reports each peer's result. It returns an error
// only when this client could not audit.
func (h *holder) auditRound(ctx context.Context, round audit.Round) error {
	local, err := h.openLocal(round.DatasetID)
	if err != nil {
		return err
	}
	defer local.Close()
	h.auditor.Client = h.client
	return h.auditor.Run(ctx, &round, local, func(result audit.Result) {
		h.report(holdResult{kind: audited, audit: result})
	})
}

// finishAudit takes one audit result, or the end of a round.
func (h *holder) finishAudit(ctx context.Context, result holdResult) {
	if result.kind == audited {
		h.recordAudit(h.ledger, result.audit)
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

// recordAudit puts one audit result in a ledger.
func (h *holder) recordAudit(ledger *audit.Ledger, result audit.Result) {
	if errors.Is(result.Err, swarm.ErrOwnAddress) {
		if peer, err := netip.ParseAddrPort(result.Peer); err == nil {
			ledger.LearnOwn(peer.Addr())
		}
	} else if _, here := h.state.Dataset(infoHashText(result.DatasetID)); here {
		// Not after its folder has gone, or the ledger would cover it again.
		ledger.Record(result)
	}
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

// openLocal opens a dataset that this client holds complete, to compare with.
func (h *holder) openLocal(datasetID [20]byte) (*auditround.Copy, error) {
	dir, err := h.store.PlainDatasetDir(infoHashText(datasetID))
	if err != nil {
		return nil, err
	}
	return auditround.OpenCopy(h.client, datasetID, dir)
}
