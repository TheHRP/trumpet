package follow

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/TheHRP/trumpet/internal/holderestimate"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
)

const (
	// AnnounceInterval is the time between two DHT announces of one held
	// dataset. DHT nodes commonly forget a peer after 30 minutes.
	AnnounceInterval = 15 * time.Minute
	// swarmRound is how often the hold step looks for datasets to announce and
	// to sample.
	swarmRound = time.Minute
	// samplesPerRound limits the rate of holder lookups.
	samplesPerRound = 60
	samplesAtOnce   = 4
	announcesAtOnce = 16
	// sampleConnections is how many peers all samples together connect to at
	// once.
	sampleConnections = 32
)

// swarmUpkeep starts a round of announces and one of holder samples, unless the
// last one is still running.
func (h *holder) swarmUpkeep(ctx context.Context) {
	if h.state == nil || ctx.Err() != nil {
		return
	}
	h.announceHeld(ctx)
	h.sampleHolders(ctx)
}

// announceHeld announces the complete datasets this client seeds, because the
// holder counts of other clients start from the DHT.
func (h *holder) announceHeld(ctx context.Context) {
	if h.announcing {
		return
	}
	now := h.clock.Now()
	var due []string
	for id := range h.seeding {
		last, announced := h.announced[id]
		if !announced || now.Before(last) || now.Sub(last) >= AnnounceInterval {
			h.announced[id] = now
			due = append(due, id)
		}
	}
	if len(due) == 0 {
		return
	}
	h.announcing = true
	h.running++
	go func() {
		var mu sync.Mutex
		var failed error
		failures := 0
		eachAtOnce(due, announcesAtOnce, func(id string) {
			announceCtx, cancel := withTimeout(ctx, h.clock, DHTTimeout, ErrDHTTimeout)
			defer cancel(nil)
			if err := h.client.Announce(announceCtx, datasetInfoHash(id)); err != nil {
				mu.Lock()
				defer mu.Unlock()
				failures++
				failed = dhtError(announceCtx, err)
			}
		})
		if failed != nil {
			failed = fmt.Errorf("announce %d of %d held datasets: %w", failures, len(due), failed)
		}
		h.report(holdResult{kind: announced, err: failed})
	}()
}

// sampleHolders runs the sampling plan for the datasets that fill may hold for
// any feed. The samples of a dataset that no feed lists stay: its feed may not
// have been followed again yet after a restart. A lookup
// that fails is a missed slot and is not tried again in it.
func (h *holder) sampleHolders(ctx context.Context) {
	if h.sampling {
		return
	}
	drops, _, err := h.store.LoadDrops(h.clock.Now())
	if err != nil {
		h.problemOnce("", fmt.Errorf("read the local drop list: %w", err))
		return
	}
	candidates := make(map[string]index.Dataset)
	var clientID place.ClientID // the same for every feed; the base holder has none
	for _, feed := range h.feeds {
		clientID = feed.opts.ClientID
		for id, dataset := range feed.candidates(drops) {
			if _, exists := candidates[id]; !exists {
				candidates[id] = dataset
			}
		}
	}
	h.state.KeepHolderSamples(func(id string) bool {
		_, ok := candidates[id]
		return ok || !h.listed(id)
	})
	var datasets []holderestimate.Dataset
	for id := range candidates {
		if h.evicting[id] {
			continue // still on disk, but no longer a copy
		}
		if _, onDisk := h.state.Dataset(id); onDisk && !h.seeding[id] && (h.anyChecking() || h.stopped != nil && h.stopped.dataset.DatasetID == id) {
			continue // about to be seeded again; a count now would leave this client out
		}
		datasets = append(datasets, holderestimate.Dataset{
			ID: id, U: place.U(clientID, datasetInfoHash(id)), Samples: h.state.HolderSamples(id),
		})
	}
	due := holderestimate.Plan(datasets, h.clock.Now())
	if len(due) == 0 {
		return
	}
	var jobs []holdResult
	for _, dataset := range due[:min(len(due), samplesPerRound)] {
		jobs = append(jobs, holdResult{kind: sampled, dataset: candidates[dataset.ID]})
	}
	h.sampling = true
	h.running++
	go func() {
		connections := make(chan struct{}, sampleConnections)
		eachAtOnce(jobs, samplesAtOnce, func(job holdResult) {
			job.at = h.clock.Now()
			job.holders, job.err = h.countHolders(ctx, job.dataset, connections)
			h.report(job)
		})
		h.report(holdResult{kind: samplingDone})
	}()
}

// countHolders counts the other holders of a dataset.
func (h *holder) countHolders(ctx context.Context, dataset index.Dataset, connections chan struct{}) (int, error) {
	id := datasetInfoHash(dataset.DatasetID)
	lookupCtx, cancel := withTimeout(ctx, h.clock, DHTTimeout, ErrDHTTimeout)
	addresses, err := h.client.FindPeers(lookupCtx, id)
	cancel(nil)
	if err != nil {
		return 0, err
	}
	return holderestimate.Count(ctx, h.client, id, dataset.Size, addresses, connections)
}

// recordSample puts one sample, or a missed one, in the state cache. It adds
// this client to the count here, because a download may have ended since the
// round was planned.
func (h *holder) recordSample(ctx context.Context, result holdResult) {
	if result.err != nil && ctx.Err() != nil {
		return // the client is stopping; the slot is not missed yet
	}
	samples := h.state.HolderSamples(result.dataset.DatasetID)
	if result.err != nil {
		samples = holderestimate.Miss(samples, result.at)
	} else {
		if h.seeding[result.dataset.DatasetID] {
			result.holders++
		}
		samples = holderestimate.Record(samples, result.at, result.holders)
	}
	if err := h.state.SetHolderSamples(samples); err != nil {
		h.problem(result.dataset.DatasetID, fmt.Errorf("record the holder sample: %w", err))
	}
}

// holderEstimate returns the holder estimate of one dataset. A rescue may read
// it. An eviction must not: see AGENTS.md, rule 6.
func (h *holder) holderEstimate(id string) holderestimate.Estimate {
	return holderestimate.Of(h.state.HolderSamples(id), h.clock.Now())
}

// candidates returns the datasets this client may hold, by ID.
func (h *holder) candidates(drops map[string]struct{}) map[string]index.Dataset {
	candidates := make(map[string]index.Dataset)
	for _, dataset := range h.log.datasets {
		_, dropped := drops[dataset.DatasetID]
		if !dropped && !h.refused[dataset.DatasetID] && place.IsCandidate(dataset, h.opts.Only, h.opts.Skip) {
			candidates[dataset.DatasetID] = dataset
		}
	}
	return candidates
}

// eachAtOnce calls do for every item, at most limit at once, and waits.
func eachAtOnce[T any](items []T, limit int, do func(T)) {
	places := make(chan struct{}, limit)
	var wait sync.WaitGroup
	for _, item := range items {
		places <- struct{}{}
		wait.Go(func() {
			defer func() { <-places }()
			do(item)
		})
	}
	wait.Wait()
}
