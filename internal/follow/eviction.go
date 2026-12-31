package follow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/auditround"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// A victim that fails its stop-and-check gets the next one after a random
	// wait between these.
	minEvictionRetry = 24 * time.Hour
	maxEvictionRetry = 7 * 24 * time.Hour
	// creditEpochBlock is how long a new eviction-credit epoch blocks eviction.
	creditEpochBlock = 7 * 24 * time.Hour
	// A replacement is given up after this many tries in a row with no new verified
	// piece. Each completed feed check allows one try, so this is about a day.
	replacementTries = int64(24 * time.Hour / DefaultCheckInterval)
	// replacementPause is how long a replacement that was given up is passed over.
	replacementPause = 7 * 24 * time.Hour
	// replacementWait is how long a complete replacement that is not wanted is kept for
	// a newer index. Without a limit, a record whose index nobody serves would block
	// every eviction.
	replacementWait = 24 * time.Hour
)

// stopCheck is the stop-and-check of one victim. It lives in memory only, so a
// restart serves the victim again and needs a new one.
type stopCheck struct {
	// by is the feed that wants to evict the victim.
	by      *holder
	dataset index.Dataset
	// ledger holds only audits that started after this client stopped serving the
	// victim. Nil until the round has ended.
	ledger *audit.Ledger
}

// evictionBatch is what the gate needs to know about the victims already evicted
// for one replacement. A restart or a failed check ends it, and the victims that
// are left are a new batch.
type evictionBatch struct {
	replacement         string
	bytes, used, credit int64
	evicted             []place.EvictionRecord
}

// evictionLimits are the allowance facts of this feed.
type evictionLimits struct {
	entries      []place.EvictionRecord
	credit       int64
	hasCredit    bool
	blockedUntil time.Time
}

// evict moves the eviction cycle on by one step. It handles one replacement and
// one victim at a time: it stages the replacement, stops and checks the worst
// victim, and evicts it. free is the space outside the reserve after everything
// that is planned, and waiting holds the wanted datasets that do not fit. It
// returns the replacement if that is to be downloaded now.
func (h *holder) evict(ctx context.Context, usage store.DiskUsage, fill place.FillResult, waiting []index.Dataset, free int64) (fetch index.Dataset, ok bool) {
	now := h.clock.Now()
	limits, err := h.evictionLimits(now)
	if err != nil {
		h.problemOnce("", fmt.Errorf("no eviction: %w", err))
		return fetch, false
	}
	if ctx.Err() != nil || len(h.evicting) > 0 || h.stopped != nil && (h.stopped.by != h || h.stopped.ledger == nil) {
		return fetch, false // one eviction at a time
	}
	if h.stopped == nil && h.awaitsFeeds() {
		return fetch, false // a feed that comes back may want the victim
	}
	h.victims = nil

	id := h.state.Replacement(h.feed)
	replacement, staged := h.byID()[id]
	if h.takenDown[id] || !h.replacementWaits.IsZero() {
		return fetch, false // releaseReplacement gives it up when its download or its wait has ended
	}
	staged = staged && h.wanted[id] && !h.refused[id]
	record, _ := h.state.Dataset(replacement.DatasetID)
	if staged && record.Complete && (free >= 0 || h.checkReplacementSize(replacement) != nil) {
		// The reserve is free again, or nothing may be evicted for it. Either way it
		// is an ordinary dataset from now on.
		h.setReplacement("")
		staged = false
	}
	if h.checking && (!staged || record.Complete) {
		return fetch, false // the worst may be among those still to be served after a start
	}
	unwanted := h.evictable(fill.HeldButNotWanted)
	needed := -free
	if !staged {
		if replacement, needed, ok = h.planReplacement(usage, fill, waiting, unwanted, free, now); !ok {
			return fetch, false
		}
	}

	victims, total := h.chooseVictims(replacement, unwanted, usage, needed)
	if total >= needed {
		h.victims = make(map[string]bool)
		for _, victim := range victims {
			h.victims[victim.DatasetID] = true
		}
	}
	if staged && !record.Complete {
		// Planned before. Every rule is checked again when it is here. One that is
		// in its folder already waits for its piece check or a repair.
		_, here := usage.Datasets[replacement.DatasetID]
		return replacement, !here
	}
	if total < needed {
		h.evictionWaits(replacement.DatasetID, "", "too few victims", tooFewVictims(replacement.DatasetID, needed, total))
		return fetch, false
	}
	if len(victims) == 0 || !h.updateLedger(now) {
		return fetch, false
	}

	// gate asks the rules function about one victim. Before the replacement is
	// staged it answers as if that were verified: it then decides only whether to
	// download.
	batch := h.batchFor(replacement.DatasetID, victims, limits, now)
	gate := func(victim index.Dataset, count audit.VerifiedHolderCount) place.EvictionDecision {
		pair := place.PlanEviction(h.opts.ClientID, []index.Dataset{replacement}, []index.Dataset{victim})
		inWindow, _ := place.EvictedBytesInWindow(batch.evicted, now, place.DefaultEvictionWindow)
		return place.MayEvict(place.EvictionInput{
			Candidate:            pair.Candidate,
			SpaceNeeded:          pair.OK && needed > 0,
			CandidateIsWorst:     h.victims[victim.DatasetID], // chooseVictims takes the worst that is left
			ReplacementVerified:  !staged || h.replacementVerified(replacement),
			VerifiedHolders:      count,
			Evictions:            limits.entries,
			BatchBytes:           batch.bytes,
			BatchEvicted:         sumBytes(batch.evicted),
			BatchEvictedInWindow: inWindow,
			BatchUsed:            batch.used,
			BatchCredit:          batch.credit,
			Credit:               limits.credit,
			HasCredit:            limits.hasCredit,
			BlockedUntil:         limits.blockedUntil,
			Budget:               h.opts.Budget,
			Now:                  now,
		})
	}

	worst := victims[0]
	stopped := h.stopped != nil && h.stopped.dataset.DatasetID == worst.DatasetID
	for i, victim := range victims {
		if i == 0 && stopped {
			continue // its post-stop count decides, below
		}
		count, _ := h.ledger.VerifiedHolders(datasetInfoHash(victim.DatasetID), now)
		if decision := gate(victim, count); !decision.Allow {
			h.refusedEviction(replacement, victim, decision, "")
			return fetch, false
		}
	}
	switch {
	case !staged:
		if err := h.checkReplacementSize(replacement); err != nil {
			h.refuse(replacement, err)
			return fetch, false
		}
		if !h.setReplacement(replacement.DatasetID) {
			return fetch, false // unsaved, a restart would not know why the reserve is used
		}
		return replacement, true
	case h.stopped != nil && !stopped:
		return fetch, false // the plan has changed; finishStopCheck serves the old victim first
	case !stopped:
		if h.outdated() {
			return fetch, false // a newer index may want the victim
		}
		// A wait longer than the longest comes from a clock that was set back.
		if wait := h.state.EvictionRetry(worst.DatasetID).Sub(now); wait <= 0 || wait > maxEvictionRetry {
			h.stopAndCheck(ctx, worst, now)
		}
		return fetch, false
	}

	count, _ := h.stopped.ledger.VerifiedHolders(datasetInfoHash(worst.DatasetID), now)
	decision := gate(worst, count)
	if !decision.Allow {
		h.batch = nil
		note := ""
		if decision.Reason == place.ReasonTooFewVerifiedHolders {
			retry := now.Add(minEvictionRetry + rand.N(maxEvictionRetry-minEvictionRetry))
			if err := h.state.SetEvictionRetry(worst.DatasetID, retry); err != nil {
				h.problem(worst.DatasetID, fmt.Errorf("record the next stop-and-check: %w", err))
			}
			h.saveState()
			note = " while this client did not serve it; it is served again, and the next check is after " + retry.UTC().Format("2006-01-02 15:04 UTC")
		}
		h.refusedEviction(replacement, worst, decision, note)
		return fetch, false
	}
	if h.awaitsFeeds() || h.outdated() || h.othersOutdated() {
		return fetch, false // the victim is served again, and the next plan knows more
	}
	if h.commitEviction(worst, now) {
		batch.evicted = append(batch.evicted, place.EvictionRecord{Time: now, Bytes: worst.Size})
		h.batch = batch
		used, _ := place.EvictedBytesInWindow(append(limits.entries, place.EvictionRecord{Time: now, Bytes: worst.Size}), now, place.DefaultEvictionWindow)
		h.emit(Event{Kind: EventEviction, DatasetID: worst.DatasetID, Name: worst.Name, Bytes: worst.Size, Reason: fmt.Sprintf(
			"replaced dataset %s (score rank worst) with dataset %s; %d other verified holders; %d of %d bytes of the weekly allowance used",
			worst.DatasetID, replacement.DatasetID, count.Int(), used, place.EvictionWeeklyAllowance(h.opts.Budget, place.EvictionParams{}))})
	}
	return fetch, false
}

// evictable returns the datasets that an eviction may take, from those fill does
// not want, worst score first. One that is damaged, dropped or refused is not a
// copy this client holds, one in quarantine is not in a dataset folder, and one that
// is not served cannot be stopped for its check. One that another feed wants, or may
// want, stays for that feed.
func (h *holder) evictable(unwanted []index.Dataset) []index.Dataset {
	byID := make(map[string]index.Dataset)
	for _, dataset := range unwanted {
		byID[dataset.DatasetID] = dataset
	}
	var result []index.Dataset
	for _, held := range slices.SortedFunc(slices.Values(h.held()), audit.WorstFirst) {
		id := infoHashText(held.DatasetID)
		_, dropped := h.drops[id]
		served := h.seeding[id] || h.stopped != nil && h.stopped.dataset.DatasetID == id
		if dataset, ok := byID[id]; ok && served && !dropped && !h.refused[id] && !h.damaged[id] && !h.wantedElsewhere(id) {
			result = append(result, dataset)
		}
	}
	return result
}

// chooseVictims takes datasets from evictable until their folders free the bytes
// needed. A folder can be smaller than the size in the add entry, which is what the
// allowance counts. Each must score worse than the replacement.
func (h *holder) chooseVictims(replacement index.Dataset, unwanted []index.Dataset, usage store.DiskUsage, needed int64) (victims []index.Dataset, total int64) {
	for i, victim := range unwanted {
		if total >= needed || !place.PlanEviction(h.opts.ClientID, []index.Dataset{replacement}, unwanted[i:i+1]).OK {
			break
		}
		victims = append(victims, victim)
		total += usage.Datasets[victim.DatasetID]
	}
	return victims, total
}

// batchFor returns the batch in progress, or a new one when the plan is not the
// rest of it.
func (h *holder) batchFor(replacement string, victims []index.Dataset, limits evictionLimits, now time.Time) *evictionBatch {
	left := int64(0)
	for _, victim := range victims {
		left += victim.Size
	}
	if b := h.batch; b != nil && b.replacement == replacement && b.bytes == left+sumBytes(b.evicted) {
		return b
	}
	h.batch = nil
	used, _ := place.EvictedBytesInWindow(limits.entries, now, place.DefaultEvictionWindow)
	return &evictionBatch{replacement: replacement, bytes: left, used: used, credit: limits.credit}
}

func sumBytes(entries []place.EvictionRecord) (total int64) {
	for _, entry := range entries {
		total += entry.Bytes
	}
	return total
}

// replacementVerified reports whether every piece of the replacement has passed
// its check, it is known to have the size in its add entry, and it is served.
func (h *holder) replacementVerified(replacement index.Dataset) bool {
	id := replacement.DatasetID
	record, _ := h.state.Dataset(id)
	if !record.Complete || !h.seeding[id] || h.damaged[id] {
		return false
	}
	size, err := h.torrentSize(id)
	return err == nil && size == replacement.Size
}

// torrentSize returns the total size of the files that a dataset's torrent names.
// The file in torrents/ is a cache: when it is lost, the open torrent answers.
func (h *holder) torrentSize(id string) (int64, error) {
	if metadata, err := h.store.LoadDatasetTorrent(id); err == nil {
		if size, err := store.CheckDatasetTorrent(id, metadata); err == nil {
			return size, nil
		}
	}
	torrent, found, err := h.client.Metadata(datasetInfoHash(id))
	if err == nil && !found {
		err = swarm.ErrTorrentNotFound
	}
	if err != nil {
		return 0, err
	}
	return store.CheckDatasetTorrent(id, torrent.Metadata)
}

// checkReplacementSize refuses a replacement that is smaller than its add entry
// says: more would be evicted than it needs. A larger one is no dataset of the
// feed at all. The error is nil also while its metadata is not here yet, so nil
// does not verify a replacement.
func (h *holder) checkReplacementSize(replacement index.Dataset) error {
	if size, err := h.torrentSize(replacement.DatasetID); err == nil && size != replacement.Size {
		return fmt.Errorf("%w: it holds %d bytes, not the %d in its add entry, so nothing is evicted for it", errBadTorrent, size, replacement.Size)
	}
	return nil
}

// releaseReplacement gives up the staged replacement when fill no longer wants it,
// when it no longer fits the budget, or when replacementTries tries in a row brought
// nothing new. It is then erased at once, complete or not: the reserve is only a
// place to stage. This is no eviction, so no eviction rule applies. A complete one
// that no longer needs the reserve, or that has too few holders, is an ordinary held
// dataset instead, and one that a newer index may still want waits for that index, up to
// replacementWait. released asks for a new fill.
func (h *holder) releaseReplacement(usage store.DiskUsage, fill place.FillResult) (released bool) {
	now, since := h.clock.Now(), h.replacementWaits
	h.replacementWaits = time.Time{}
	if since.IsZero() {
		since = now
	}
	id := h.state.Replacement(h.feed)
	if id == "" {
		return false
	}
	replacement, listed := h.byID()[id]
	// A freeze erases nothing, not even a staged copy.
	listed = listed && !h.log.frozen[id]
	wanted := listed && slices.Contains(fill.WantedIDs, id)
	tries, _ := h.state.ReplacementTries(h.feed)
	stalled := tries >= replacementTries
	bytes, here := usage.Datasets[id]
	record, _ := h.state.Dataset(id)
	complete := record.Complete && !h.damaged[id]
	_, dropped := h.drops[id]
	switch {
	case here && (h.refused[id] || dropped || takenDown(replacement.Status)):
		return false // left alone, or applyDrops or applyOrders has it
	case here && wanted && (!stalled || h.seeding[id]):
		return false
	case here && listed && !complete && !h.damaged[id] && h.tried[id] != h.round:
		return false // its piece check has not ended, for example after a start
	case here && (!listed || h.listedElsewhere(id) || complete && (fill.FreeNow >= 0 || h.holderEstimate(id).BelowFloor())):
		// Another feed lists it, or may, it has left the reserve, or a rescue would only
		// fetch it again.
		h.setReplacement("")
		return false
	case here && complete && !wanted && now.Sub(since) < replacementWait && (!h.logChecked || h.log.maybeOutdated()):
		h.replacementWaits = since
		return false
	case !here && wanted:
		if err := h.checkReplacementSize(replacement); err != nil {
			h.refuse(replacement, err)
		} else if fill.FreeNow+fill.Reserve >= 0 && !stalled {
			return false
		}
	}
	if h.log.rekeyed != nil && h.log.rekeyed() {
		// A freeze may have undone what gives it up. The log as the new keys read it
		// is on its way.
		h.replacementWaits = since
		return false
	}
	if h.awaitsFeeds() || h.othersOutdated() {
		h.replacementWaits = since // another feed may list it by now
		return false
	}
	_, own := h.active[id]
	if cancel := h.jobs[id]; cancel != nil && (own || !h.listedElsewhere(id)) {
		h.takenDown[id] = true     // finish plans again when the job has ended
		h.replacementWaits = since // or a wait that is over would start again
		cancel()
		return false
	}
	switch {
	case here:
		// After a start it may still wait to be opened.
		h.queue = slices.DeleteFunc(h.queue, func(next queuedOpen) bool { return next.dataset.DatasetID == id })
		err := h.stopSeeding(id)
		if err == nil {
			err = h.store.DeleteDataset(id)
		}
		if err != nil {
			// Not served again. The next start tries again, unless another replacement
			// has been staged by then.
			h.withdraw(replacement, fmt.Errorf("erase the replacement that was given up: %w", err))
			return true
		}
		h.forget(id)
		event := datasetEvent(EventDatasetErased, replacement, nil)
		event.Bytes, event.Reason = bytes, "it was staged in the reserve as a replacement, and is given up"
		h.emit(event)
	// The partial download of a deleted dataset follows the quarantine clock, one
	// that another feed lists is not this feed's to discard, and a rescue goes on
	// with its own.
	case listed && !takenDown(replacement.Status) && !h.listedElsewhere(id) && h.state.Rescue(id).Joined != store.RescueJoining:
		if err := h.store.DiscardPartial(id); err != nil {
			// Not tried again before a restart, so it does not block the next one.
			h.refuse(replacement, fmt.Errorf("discard the partial download: %w", err))
		}
	}
	// One that is refused is not tried again before a restart, and then at once.
	if listed && !dropped && !h.refused[id] && !takenDown(replacement.Status) {
		if err := h.state.SetReplacementGivenUp(id, now); err != nil {
			h.problem(id, fmt.Errorf("record that it was given up: %w", err))
		} else if wanted && stalled {
			h.emit(Event{Kind: EventEvictionWaits, Reason: fmt.Sprintf(
				"dataset %s is given up as a replacement, because no holder sent anything new at %d feed checks in a row; others go first for %d days",
				id, tries, replacementPause/(24*time.Hour))})
		}
	}
	h.setReplacement("")
	return true
}

// countReplacementTry counts a failed try to download, repair or open the
// replacement. One that brought a new verified piece starts the count again. One with
// no completed feed check since the try before it does not count: the client may be
// offline, which says nothing about the holders.
func (h *holder) countReplacementTry(verified int64) {
	tries, most := h.state.ReplacementTries(h.feed)
	switch {
	case verified > most:
		tries, most = 0, verified
	case h.tryCounts:
		tries++
	default:
		return
	}
	h.tryCounts = false
	if err := h.state.SetReplacementTries(h.feed, tries, most); err != nil {
		h.problem("", fmt.Errorf("record the tries of the replacement: %w", err))
	}
	h.saveState()
}

// planReplacement returns the best waiting dataset that can be staged now, and the
// bytes that its victims must free. One that does not fit, or needs more victims than
// there are, does not hold back the next. One that was given up is passed over for
// replacementPause, and then comes after every dataset that was never given up or was
// given up longer ago. So a feed full of datasets that nobody serves delays the others,
// but cannot keep them out.
func (h *holder) planReplacement(usage store.DiskUsage, fill place.FillResult, waiting, unwanted []index.Dataset, free int64, now time.Time) (replacement index.Dataset, needed int64, ok bool) {
	if len(unwanted) == 0 {
		return replacement, 0, false
	}
	givenUp := make(map[string]int64)
	for _, dataset := range waiting {
		at := h.state.ReplacementGivenUp(dataset.DatasetID)
		// A time in the future comes from a clock that was set back.
		if since := now.Sub(at); since < 0 || since >= replacementPause {
			givenUp[dataset.DatasetID] = at.Unix() // the zero time is the first
		}
	}
	// Fill's order is the score order.
	queue := slices.DeleteFunc(slices.Clone(fill.Wanted), func(dataset index.Dataset) bool {
		_, waits := givenUp[dataset.DatasetID]
		return !waits
	})
	slices.SortStableFunc(queue, func(a, b index.Dataset) int {
		return cmp.Compare(givenUp[a.DatasetID], givenUp[b.DatasetID])
	})
	reported := false
	report := func(id, reason, text string) {
		if !reported { // the first is enough
			h.evictionWaits(id, "", reason, text)
		}
		reported = true
	}
	for _, next := range queue {
		id := next.DatasetID
		if !place.PlanEviction(h.opts.ClientID, []index.Dataset{next}, unwanted[:1]).OK {
			continue // it scores worse than every victim
		}
		plan := place.CheckStaging(place.StagingInput{
			Budget: fill.Budget, Reserve: fill.Reserve, X: fill.Budget - fill.Reserve - free - usage.Partials[id], Size: next.Size,
		})
		if plan.Refused {
			report(id, "no room to stage", fmt.Sprintf(
				"dataset %s has %d bytes and must be downloaded before anything is evicted, but only %d bytes are free (%d outside the reserve of %d): %d too few",
				id, plan.Size, plan.H, plan.F, plan.R, plan.Shortfall))
		}
		if !plan.Eviction {
			continue
		}
		if _, total := h.chooseVictims(next, unwanted, usage, plan.VictimBytes); total < plan.VictimBytes {
			report(id, "too few victims", tooFewVictims(id, plan.VictimBytes, total))
			continue
		}
		return next, plan.VictimBytes, true
	}
	return replacement, 0, false
}

func tooFewVictims(id string, needed, total int64) string {
	return fmt.Sprintf("dataset %s needs %d bytes, and the datasets held but not wanted that score worse have only %d", id, needed, total)
}

func (h *holder) setReplacement(id string) bool {
	h.batch = nil
	if err := h.state.SetReplacement(h.feed, id); err != nil {
		h.problem(id, fmt.Errorf("record the replacement: %w", err))
		return false
	}
	return h.saveState()
}

// stopAndCheck stops serving a victim, audit answers included, and audits its
// other holders again. The victim is not served until finishStopCheck.
func (h *holder) stopAndCheck(ctx context.Context, victim index.Dataset, now time.Time) {
	id, infoHash := victim.DatasetID, datasetInfoHash(victim.DatasetID)
	if !h.seeding[id] || h.jobs[id] != nil {
		return // the next plan looks again
	}
	round, due := h.ledger.StopCheckRound(infoHash, now)
	if !due {
		return // the clock is not set
	}
	h.stopped = &stopCheck{by: h, dataset: victim}
	// The torrent stays open, because the audits compare with this copy.
	err := h.client.StopSeeding(infoHash)
	delete(h.seeding, id)
	if err != nil {
		h.problem(id, fmt.Errorf("stop serving it for an eviction: %w", err))
		h.resume(ctx)
		return
	}
	ctx = h.startJob(ctx, id)
	go func() {
		result := holdResult{kind: stopChecked, dataset: victim}
		var local *auditround.Copy
		if local, result.err = h.openLocal(infoHash); result.err == nil {
			defer local.Close()
			// Its own runner: an ordinary round of another dataset may be running.
			runner := auditround.Runner{Client: h.client, Clock: h.clock}
			result.err = runner.Run(ctx, &round, local, func(r audit.Result) { result.audits = append(result.audits, r) })
		}
		h.report(result)
	}()
}

// finishStopCheck takes the results of the audits after the stop, and plans with
// them. The plan evicts the victim or leaves it, and then it is served again.
func (h *holder) finishStopCheck(ctx context.Context, result holdResult) {
	id, check := result.dataset.DatasetID, h.stopped
	h.endJob(id)
	stopped := h.takenDown[id]
	delete(h.takenDown, id)
	for _, r := range result.audits {
		h.recordAudit(h.ledger, r)
	}
	h.saveLedger()
	if errors.Is(result.err, swarm.ErrPieceMismatch) {
		// Recorded also when the client is stopping, as after any audit.
		h.stopped = nil
		if _, here := h.state.Dataset(id); here {
			h.damage(result.dataset)
		}
	}
	if ctx.Err() != nil {
		return // not evicted; the next start serves it again
	}
	_, dropped := h.drops[id]
	if result.err != nil && h.stopped != nil && !stopped && !dropped {
		h.problem(id, fmt.Errorf("the check before its eviction did not finish: %w", result.err))
	}
	if h.stopped != nil {
		// Nothing counts after a round that ended with an error, or without this
		// computer's addresses.
		h.stopped.ledger = audit.NewLedger(nil, nil)
		if h.updateLedger(h.clock.Now()) && result.err == nil {
			h.stopped.ledger = h.ledger.Fresh()
			for _, r := range result.audits {
				h.recordAudit(h.stopped.ledger, r)
			}
		}
	}
	h.applyDrops(ctx)
	h.replan(ctx)
	switch h.stopped {
	case nil:
		h.replan(ctx) // the disk has changed, and the batch may go on
	case check:
		h.resume(ctx)
	default: // this victim is damaged, and the plan has just stopped another
	}
}

// resume serves a stopped victim again. Its next eviction needs a new
// stop-and-check.
func (h *holder) resume(ctx context.Context) {
	id := h.stopped.dataset.DatasetID
	h.stopped = nil
	_, dropped := h.drops[id]
	_, deleted := h.log.orders[id]
	if record, _ := h.state.Dataset(id); !record.Complete || dropped || deleted || !h.live(id) {
		return
	}
	torrent, found, err := h.client.Metadata(datasetInfoHash(id))
	if err == nil && !found {
		err = swarm.ErrTorrentNotFound
	}
	if err == nil {
		err = h.seed(ctx, id, torrent.Metadata, h.client.ResumeSeeding)
	}
	if err != nil {
		h.problem(id, fmt.Errorf("not served again yet: %w", err)) // openHeld tries again
		return
	}
	h.seeding[id] = true
}

// commitEviction writes an allowed eviction to the ledger and erases the victim.
// Only evict calls it, right after the rules function allowed the eviction with the
// post-stop count. It reports whether the ledger holds the eviction. When the entry
// cannot be written, h.stopped stays set and the victim is served again.
func (h *holder) commitEviction(victim index.Dataset, now time.Time) (committed bool) {
	id := victim.DatasetID
	// Set before the ledger is read again: if that fails too, the entry may be
	// there, and a committed victim is never served.
	h.evicting[id] = true
	if err := h.store.RecordEviction(h.feed, id, victim.Size, now); err != nil {
		h.problem(id, fmt.Errorf("record its eviction: %w", err))
	}
	known := h.finishEvictions()
	_, here := h.state.Dataset(id)
	committed = known && (h.evicting[id] || !here)
	if committed || !known {
		h.stopped = nil
	}
	return committed
}

// finishEvictions erases every victim whose eviction the ledger holds, and is the
// only code that erases for an eviction. commitEviction calls it right after an
// allowed eviction is in the ledger. At a start it completes the erase that a crash
// cut short, before anything is served. It reports false when the ledger cannot be
// read.
func (h *holder) finishEvictions() bool {
	now := h.clock.Now()
	unfinished, err := h.store.UnfinishedEvictions(now)
	if err != nil {
		h.problemOnce("", fmt.Errorf("read the eviction ledger: %w", err))
		return false
	}
	clear(h.evicting)
	for _, eviction := range unfinished {
		id := eviction.DatasetID
		h.evicting[id] = true
		delete(h.seeding, id) // also when stopSeeding fails
		err := h.stopSeeding(id)
		if err == nil {
			err = h.store.DeleteDataset(id)
		}
		if err == nil {
			h.forget(id)
			err = h.store.FinishEviction(eviction, now)
		}
		if err != nil {
			h.problemOnce(id, fmt.Errorf("evicted, but its erase is not complete yet: %w", err))
			continue
		}
		delete(h.evicting, id)
	}
	if len(unfinished) > 0 {
		h.saveState()
	}
	return true
}

// evictionLimits reads the ledger and replays the eviction credit. It starts a new
// credit epoch when there is none, when the budget has changed or when the ledger
// was lost. That blocks eviction for seven days: a first start looks the same as a
// lost state file. An epoch that starts while the clock is behind an earlier reading
// starts again when the clock has caught up, or correcting it would end the block.
func (h *holder) evictionLimits(now time.Time) (limits evictionLimits, err error) {
	ledger, status, err := h.store.LoadEvictions(now)
	if err != nil {
		return limits, err
	}
	client, err := h.store.LoadClientID(now)
	if err != nil {
		return limits, err
	}
	for _, entry := range ledger {
		if entry.Feed == h.feed {
			limits.entries = append(limits.entries, place.EvictionRecord{Time: entry.Time, Bytes: entry.Bytes})
		}
	}
	start := time.Unix(now.Unix(), 0)
	epoch, known := h.state.EvictionCredit(h.feed)
	known = known && epoch.Budget == h.opts.Budget && epoch.Entries <= len(limits.entries) &&
		epoch.Loss.Equal(status.BlockedUntil) && (!epoch.Behind || start.Before(epoch.Clock))
	switch {
	case !known:
		until := start.Add(creditEpochBlock)
		if err := h.store.BlockEvictions(h.feed, until, now); err != nil {
			return limits, err
		}
		if status.FeedBlockedUntil[h.feed].Before(until) {
			status.FeedBlockedUntil[h.feed] = until
		}
		epoch = store.EvictionCredit{
			Start: start, Budget: h.opts.Budget, Entries: len(limits.entries),
			Loss: status.BlockedUntil, Clock: epoch.Clock, Behind: start.Before(epoch.Clock),
		}
		h.batch = nil // it was approved with the old credit
		if !epoch.Behind {
			epoch.Clock = start
		}
	case start.Sub(epoch.Clock) >= time.Hour:
		epoch.Clock = start
	default:
		start = time.Time{} // nothing to record
	}
	if !start.IsZero() {
		if err := h.state.SetEvictionCredit(h.feed, epoch); err != nil {
			return limits, err
		}
		h.saveState()
	}
	limits.credit, limits.hasCredit = place.EvictionCreditFrom(limits.entries, epoch.Entries, epoch.Start, h.opts.Budget, now, place.EvictionParams{})
	limits.blockedUntil = status.BlockedUntil
	for _, until := range []time.Time{status.FeedBlockedUntil[h.feed], client.EvictionBlockedUntil()} {
		if until.After(limits.blockedUntil) {
			limits.blockedUntil = until
		}
	}
	return limits, nil
}

// refusedEviction reports why the rules function refused a victim.
func (h *holder) refusedEviction(replacement, victim index.Dataset, decision place.EvictionDecision, note string) {
	text := string(decision.Reason)
	switch decision.Reason {
	case place.ReasonTooFewVerifiedHolders:
		text += fmt.Sprintf(" (%d)", decision.VerifiedHolders)
	case place.ReasonWeeklyLimitReached:
		text += fmt.Sprintf(" (%d of %d bytes used)", decision.BytesUsed, decision.BytesAllowed)
		if !decision.RetryAt.IsZero() {
			text += "; possible after " + decision.RetryAt.UTC().Format("2006-01-02 15:04 UTC")
		}
	}
	h.evictionWaits(replacement.DatasetID, victim.DatasetID, string(decision.Reason)+note, fmt.Sprintf(
		"dataset %s stays, and dataset %s waits for its space: %s", victim.DatasetID, replacement.DatasetID, text+note))
}

// evictionWaits reports each distinct reason for one pair once.
func (h *holder) evictionWaits(replacement, victim, reason, text string) {
	if key := fmt.Sprint("eviction ", replacement, " ", victim, " ", reason); !h.reported[key] {
		h.reported[key] = true
		h.emit(Event{Kind: EventEvictionWaits, DatasetID: victim, Reason: text})
	}
}

// downloading maps each download that has its full size reserved to that size: the
// running ones that this feed is charged for, and a staged replacement also while it is idle.
func (h *holder) downloading(usage store.DiskUsage, listed map[string]index.Dataset) map[string]int64 {
	sizes := h.downloads()
	id := h.state.Replacement(h.feed)
	_, here := usage.Datasets[id]
	if dataset, ok := listed[id]; ok && !here && sizes[id] == 0 && !h.refused[id] && !takenDown(dataset.Status) {
		sizes[id] = dataset.Size
	}
	return sizes
}
