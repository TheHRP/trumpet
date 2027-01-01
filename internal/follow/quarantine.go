package follow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/store"
)

// DefaultQuarantine is how long a deleted or voided dataset stays on disk,
// unseeded, before it is erased.
const DefaultQuarantine = 30 * 24 * time.Hour

// heldLog is what the hold step needs from the verified index.
type heldLog struct {
	datasets []index.Dataset
	// orders maps each deleted or voided dataset to the hash of the delete or
	// void in force. Its first-seen time starts the quarantine.
	orders map[string]string
	// paused holds the datasets whose order rests on a key with a freeze whose
	// cutoff is not in the log. Nobody knows whether the order counts, so the
	// quarantine goes on.
	paused map[string]bool
	// frozen holds the datasets that no entry lists any more because of a freeze.
	// They look retired in datasets.
	frozen map[string]bool
	// stopped has the orders that a freeze ignores but that still have a time.
	stopped []store.FirstSeenKey
	// checked is when the last feed check started, if it completed. It is zero
	// after any other check, and then nothing is erased.
	checked time.Time
	// outdated reports whether a newer index has arrived since. The hold step
	// runs beside the feed loop, so that can happen in the middle of it.
	outdated func() bool
	// rekeyed reports whether the keys that decide what counts have changed since,
	// for example by a freeze. The log as they read it then follows at once.
	rekeyed func() bool
	// maybeOutdated is outdated for a plan that can come at any time: it does not
	// wait for a feed check that is running, but then answers yes.
	maybeOutdated func() bool
	// byID holds datasets by ID, once holder.byID has made it.
	byID map[string]index.Dataset
}

// newHeldLog reports false for a log whose entries the current keys could not
// authorize. A fold would take every entry of such a log as valid, also a delete
// that the operator never signed.
func newHeldLog(log index.Log, checked time.Time) (heldLog, bool) {
	if !log.OK() || len(log.EntryInfo) != len(log.Entries) {
		return heldLog{}, false
	}
	held := heldLog{datasets: index.FoldLog(log).Datasets, orders: make(map[string]string), paused: make(map[string]bool), frozen: make(map[string]bool), checked: checked}
	for _, dataset := range index.FrozenDatasets(log) {
		held.datasets = append(held.datasets, dataset)
		held.frozen[dataset.DatasetID] = true
	}
	for _, dataset := range held.datasets {
		if takenDown(dataset.Status) {
			position := max(dataset.DeletePosition, dataset.VoidPosition)
			held.orders[dataset.DatasetID] = log.Entries[position-1].Hash()
			held.paused[dataset.DatasetID] = log.RestsOnUnplacedFreeze(position)
		}
	}
	return held, true
}

// takenDown reports whether a status stops seeding. A retired dataset keeps
// being seeded. A co-signed delete is an ordinary one until TOOT-73.
func takenDown(status index.DatasetStatus) bool {
	return status == index.StatusDeleted || status == index.StatusVoided
}

type orderAction int

const (
	keepSeeding orderAction = iota
	resumeSeeding
	waitToErase
	eraseNow
)

// decideOrder says what to do with a dataset on disk. seen is the first-seen
// time of the delete or void in force, and checked the start of the last
// completed feed check, or zero. An erase needs the full quarantine to have
// passed both now and when that check started, so that the check could still
// have found a later entry that lists the dataset again. until is the earliest
// time of the erase. A seen time in the future counts as no time passed, so a
// clock that was set back never shortens the wait.
func decideOrder(status index.DatasetStatus, quarantined bool, seen, checked, now time.Time, quarantine time.Duration) (action orderAction, until time.Time) {
	if !takenDown(status) {
		if quarantined {
			return resumeSeeding, time.Time{}
		}
		return keepSeeding, time.Time{}
	}
	until = seen.Add(quarantine)
	if !checked.IsZero() && store.ElapsedSince(seen, checked) >= quarantine && store.ElapsedSince(seen, now) >= quarantine {
		return eraseNow, until
	}
	return waitToErase, until
}

// applyOrders applies the operator's entries to every dataset on disk: a
// deleted or voided one stops being seeded and moves to quarantine/, one listed
// or retired again moves back, and one whose quarantine is over is erased. A
// partial download is never seeded, so it stays where it is and is erased at
// the same time as a complete copy would be. An error means that quarantine/
// could not be read, so a dataset there may look absent.
//
// Only the logs of followed feeds decide. This is the rule for a fork too: while it
// is followed and lists a dataset that the old feed deleted, the dataset leaves
// quarantine, and the old delete can no longer erase it. A dataset that no log knows
// stays where it is.
func (h *holder) applyOrders(ctx context.Context, dropsBlocked bool) error {
	quarantined := make(map[string]bool)
	onDisk := make(map[string]bool)
	// active holds the datasets that may still be seeded or have to be moved.
	active := maps.Clone(h.seeding)
	folders, activeErr := h.store.ActiveDatasets()
	if activeErr != nil {
		h.problemOnce("", fmt.Errorf("list the dataset folders: %w", activeErr))
	}
	for _, id := range folders {
		active[id] = true
	}
	maps.Copy(onDisk, active)
	ids, listErr := h.store.QuarantinedDatasets()
	if listErr != nil {
		h.problemOnce("", fmt.Errorf("nothing is downloaded while the quarantined datasets cannot be listed: %w", listErr))
	}
	for _, id := range ids {
		quarantined[id], onDisk[id] = true, true
	}
	ids, err := h.store.PartialDatasets()
	if err != nil {
		h.problemOnce("", fmt.Errorf("list the partial downloads: %w", err))
	}
	for _, id := range ids {
		onDisk[id] = true
	}

	for _, dataset := range h.log.datasets {
		id := dataset.DatasetID
		if ctx.Err() != nil {
			return ctx.Err()
		}
		cancel := h.jobs[id]
		if !onDisk[id] && cancel == nil {
			continue
		}
		delete(onDisk, id)
		if takenDown(dataset.Status) {
			if h.listedElsewhere(id) {
				continue // the copy stays for that feed
			}
			if cancel != nil {
				// finish plans again when the job has ended.
				h.takenDown[id] = true
				cancel()
				continue
			}
			if err := h.takeDown(dataset, active[id]); err != nil {
				h.problemOnce(id, fmt.Errorf("%s in this feed's index: %w", dataset.Status, err))
			}
			continue
		}
		if h.log.frozen[id] && h.active[id] > 0 && !h.damaged[id] {
			// No longer wanted. What it has so far stays in partial/.
			h.takenDown[id] = true
			cancel()
			continue
		}
		_, dropped := h.drops[id]
		if !quarantined[id] || dropped || dropsBlocked || activeErr != nil || h.tried[id] == h.round {
			continue
		}
		if active[id] {
			// Not from this client. The active copy is seeded as usual.
			h.problemOnce(id, errors.New("listed again, but a copy is still in quarantine, because the dataset folder exists too; that copy is left alone"))
			if _, err := h.store.PlainDatasetDir(id); err != nil {
				// A file or a link, which a download could not replace either.
				h.tried[id] = h.round
			}
			continue
		}
		if err := h.restore(id); err != nil {
			// Not fetched in this round either: the copy is still here.
			h.tried[id] = h.round
			h.problemOnce(id, fmt.Errorf("listed again, but still in quarantine: %w", err))
			continue
		}
		h.emit(datasetEvent(EventDatasetRestored, dataset, nil))
	}
	for id := range onDisk {
		if quarantined[id] && !h.maybeListedElsewhere(id) {
			h.problemOnce(id, errors.New("in quarantine, but not in this feed's index; left alone, not seeded and not erased"))
		}
	}
	return listErr
}

// takeDown stops seeding a deleted or voided dataset and moves it to
// quarantine/ if it is active, and erases it when its time has come.
func (h *holder) takeDown(dataset index.Dataset, active bool) error {
	id := dataset.DatasetID
	// A failed move does not hold back the erase: that takes every copy.
	var moveErr error
	if active {
		if err := h.stopSeeding(id); err != nil {
			return err
		}
		if err := h.store.QuarantineDataset(id); err != nil {
			moveErr = fmt.Errorf("not seeded, but not moved to quarantine: %w", err)
		} else {
			// Not saved for each one: a rescan forgets a folder that has moved.
			h.forget(id)
		}
	}
	action, until, err := h.decide(dataset)
	if err != nil {
		return err
	}
	if action == eraseNow {
		return h.erase(dataset)
	}
	// Reported again when the date moves, as after a lost first-seen record.
	if key := fmt.Sprint(id, h.log.orders[id], until.Unix()); !h.reported[key] {
		h.reported[key] = true
		event := datasetEvent(EventDatasetQuarantined, dataset, nil)
		event.Until = until
		event.Reason = "deleted by the operator key"
		if dataset.Status == index.StatusVoided {
			event.Reason = "its add entry was voided by the operator key"
		}
		h.emit(event)
	}
	return moveErr
}

func (h *holder) decide(dataset index.Dataset) (orderAction, time.Time, error) {
	seen, err := h.orderSeen(h.log.orders[dataset.DatasetID])
	if err != nil {
		return waitToErase, time.Time{}, fmt.Errorf("read when its takedown was first seen: %w", err)
	}
	action, until := decideOrder(dataset.Status, true, seen, h.log.checked, h.clock.Now(), h.opts.Quarantine)
	if h.log.paused[dataset.DatasetID] {
		action = waitToErase
	}
	// The latest wait of all feeds that took it down counts, and each needs a
	// completed check of its own.
	if h.othersOutdated() {
		action = waitToErase
	}
	for _, other := range h.others() {
		theirs, exists := other.byID()[dataset.DatasetID]
		if !exists {
			continue
		}
		if seen, err = h.orderSeen(other.log.orders[dataset.DatasetID]); err != nil {
			return waitToErase, time.Time{}, fmt.Errorf("read when its takedown in another feed was first seen: %w", err)
		}
		next, end := decideOrder(theirs.Status, true, seen, other.completed, h.clock.Now(), other.opts.Quarantine)
		if end.After(until) {
			until = end
		}
		if next != eraseNow || other.log.paused[dataset.DatasetID] {
			action = waitToErase
		}
	}
	if action == eraseNow && h.awaitsFeeds() {
		action = waitToErase
	}
	return action, until, nil
}

// orderSeen returns when this client first saw an entry. A lost record starts
// again from now, which can only delay an erase.
func (h *holder) orderSeen(hash string) (time.Time, error) {
	now := h.clock.Now()
	records, _, err := h.store.LoadFirstSeenSnapshot(now)
	if err != nil {
		return time.Time{}, err
	}
	if seen, ok := records[entryFirstSeenKey(hash)]; ok {
		return seen, nil
	}
	seen, _, err := h.store.ObserveFirstSeen(store.FirstSeenEntry, hash, now)
	return seen, err
}

// erase is the only code that erases a dataset after a delete or void. It reads
// the first-seen time and the clock again, and asks whether the log is still the
// newest, so nothing is erased on an old decision. This is not an eviction: the operator asked for it, so it needs no
// verified holders and uses none of the eviction allowance.
func (h *holder) erase(dataset index.Dataset) error {
	if action, _, err := h.decide(dataset); err != nil || action != eraseNow || h.log.outdated() {
		return err
	}
	// Behind a link in the place of quarantine/ or partial/, a copy would look
	// erased already.
	_, quarantineErr := h.store.QuarantinedDatasets()
	_, partialErr := h.store.PartialDatasets()
	if err := errors.Join(quarantineErr, partialErr); err != nil {
		return fmt.Errorf("erase after quarantine: %w", err)
	}
	freed, _, err := h.store.EraseDataset(dataset.DatasetID)
	if err != nil {
		return fmt.Errorf("erase after quarantine: %w", err)
	}
	h.forget(dataset.DatasetID)
	for _, feed := range h.feeds {
		delete(feed.refused, dataset.DatasetID)
	}
	event := datasetEvent(EventDatasetErased, dataset, nil)
	event.Bytes, event.Reason = freed, "its quarantine ended"
	h.emit(event)
	return nil
}

// restore moves a quarantined dataset back. It is recorded as unchecked, so
// every piece is checked before it is seeded. The state file must have lost its
// old record first: after a crash that would vouch for the files unread.
func (h *holder) restore(id string) error {
	h.forget(id)
	if err := h.writeState(); err != nil {
		return err
	}
	if err := h.store.RestoreDataset(id); err != nil {
		return err
	}
	// Its files are checked anew, also after an earlier check that failed.
	delete(h.refused, id)
	h.record(id, false)
	return nil
}
