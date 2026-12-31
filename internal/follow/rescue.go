package follow

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/TheHRP/trumpet/internal/holderestimate"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
)

var rescueRules = place.RescueRules{Floor: holderestimate.Floor, Step: place.RescueStep}

// rescue is a dataset that this client joins as a rescue.
type rescue struct {
	dataset index.Dataset
	record  store.Rescue
	// holders is the estimate, and u this client's u for the dataset.
	holders, u float64
}

// rescues applies the rescue rules to every candidate, records what changed and
// returns the rescues to download now. They fit together in the budget, the
// reserve included, beside what fill fetches. A rescue removes nothing.
func (h *holder) rescues(usage store.DiskUsage, fill place.FillResult, drops map[string]struct{}, summary *HoldSummary) []rescue {
	candidates := h.candidates(drops)
	elsewhere := make(map[string]bool)
	for _, other := range h.others() {
		for id := range other.candidates(drops) {
			elsewhere[id] = true
		}
	}
	changed := h.state.KeepRescues(func(id string) bool {
		_, ok := candidates[id]
		return ok || elsewhere[id] || !h.listed(id)
	})
	now := h.clock.Now()
	var joining []rescue
	for id, dataset := range candidates {
		estimate := h.holderEstimate(id)
		if estimate.Known() {
			summary.Estimated++
		}
		if estimate.BelowFloor() {
			summary.BelowFloor++
		}
		record := h.state.Rescue(id)
		_, dropped := drops[id]
		decision := place.DecideRescue(place.RescueInput{
			Rules: rescueRules, ClientID: h.opts.ClientID,
			Dataset: dataset, Only: h.opts.Only, Skip: h.opts.Skip, Dropped: dropped,
			Known: estimate.Known(), Holders: estimate.Mean(), WindowEnd: estimate.Ended(),
			Start: record.Start, Now: now,
		})
		onDisk, _ := h.state.Dataset(id)
		next := store.Rescue{DatasetID: id, Start: decision.Start, Joined: record.Joined}
		// A client that joined completes its download, also after the rescue. It
		// joins once in each rescue.
		joins := next.Joined == store.RescueJoining ||
			next.Joined == store.RescueNotJoined && decision.State == place.RescueJoinNow
		if joins && onDisk.Complete {
			joins, next.Joined = false, store.RescueDone
		}
		if decision.State == place.RescueWaiting && !joins && !onDisk.Complete && next.Joined == store.RescueNotJoined {
			summary.RescuesLater++
		}
		if next.Start.IsZero() && next.Joined != store.RescueJoining {
			changed = h.state.RemoveRecord("rescue", id) || changed
		} else if !next.Start.Equal(record.Start) || next.Joined != record.Joined {
			if err := h.state.SetRescue(next); err != nil {
				h.problem(id, fmt.Errorf("record the rescue: %w", err))
			}
			changed = true
		}
		if joins {
			u := place.U(h.opts.ClientID, datasetInfoHash(id))
			joining = append(joining, rescue{dataset, next, estimate.Mean(), u})
		}
	}
	if changed {
		h.saveState()
	}
	// What has begun goes first.
	slices.SortFunc(joining, func(a, b rescue) int {
		return cmp.Or(-cmp.Compare(a.record.Joined, b.record.Joined), cmp.Compare(a.u, b.u), cmp.Compare(a.dataset.DatasetID, b.dataset.DatasetID))
	})

	// Fill has charged every byte on disk and every running download in full.
	room := fill.FreeNow + fill.Reserve
	// The staged replacement has its room already, and evict downloads it.
	planned := map[string]bool{h.state.Replacement(h.feed): true}
	for _, dataset := range fill.ToFetchNow {
		room -= dataset.Size
		planned[dataset.DatasetID] = true
	}
	// A paused download holds its room until its job has ended, so nothing below
	// may use it.
	short := -room
	for _, r := range slices.Backward(joining) {
		if id := r.dataset.DatasetID; short > 0 && r.record.Joined == store.RescueJoining && h.active[id] > 0 && !h.damaged[id] {
			// Its partial files stay. finish plans again when the job has ended.
			h.takenDown[id] = true
			h.jobs[id]()
			short -= max(0, h.active[id]-usage.Partials[id])
			h.problemOnce(id, errors.New("this rescue is paused, because the budget has no room for the rest of it"))
		}
	}
	downloads := h.downloads()
	return slices.DeleteFunc(joining, func(r rescue) bool {
		id := r.dataset.DatasetID
		_, exists := usage.Datasets[id]
		_, running := downloads[id]
		if exists || running || planned[id] {
			return true
		}
		missing := max(0, r.dataset.Size-usage.Partials[id])
		if missing > room {
			summary.RescuesNoRoom++
			return true
		}
		room -= missing
		return false
	})
}

// join records that the download of a rescue starts.
func (h *holder) join(r rescue) {
	if r.record.Joined == store.RescueJoining {
		return
	}
	r.record.Joined = store.RescueJoining
	if err := h.state.SetRescue(r.record); err != nil {
		h.problem(r.dataset.DatasetID, fmt.Errorf("record the rescue: %w", err))
	}
	h.saveState()
	event := datasetEvent(EventRescueJoined, r.dataset, nil)
	event.Holders = r.holders
	h.emit(event)
}
