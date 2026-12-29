package follow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// DropCheckInterval is how often a running client looks for local drops.
	DropCheckInterval = time.Second
	// dropEraseTries is how many failed erases, at least one interval apart, it
	// takes to report the failure. An upload that just ended can hold a file open
	// for a moment on Windows.
	dropEraseTries = 3
	// dropAnswerTime is how long the result of an erase is kept, at least, for the
	// commands that asked for it. A drop is in the list a moment before its request
	// is written, so the erase, and the answer to another command, can come first.
	// The first look for drops after this time still answers from it, then forgets
	// it: a later command did not cause that erase.
	dropAnswerTime = DropCheckInterval
)

// eraseResult is the answer about one dropped dataset, and when it was last
// erased or, while that fails, when a failed try was last counted.
type eraseResult struct {
	store.DropAnswer
	at time.Time
}

// WatchDrops applies local drops until stop is called. It is for the time
// before Run, which does it too: a client that still waits for its feed must
// also erase what its volunteer drops.
func (f *Follower) WatchDrops(ctx context.Context) (stop func()) {
	_, stop = f.startHold(ctx, nil)
	return stop
}

// applyDrops stops and erases every dataset in the local drop list that is
// still here, and answers the commands that wait for it. Only the drop list
// decides what is erased, so a drop whose command is gone, or that an earlier
// client could not finish, is applied all the same.
func (h *holder) applyDrops(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	drops, _, err := h.store.LoadDrops(h.clock.Now())
	if err != nil {
		h.problemOnce("", fmt.Errorf("read the local drop list: %w", err))
		return
	}
	h.drops = drops
	for id, cancel := range h.jobs {
		if _, dropped := drops[id]; dropped {
			cancel() // its result brings the holder back here
		}
	}
	onDisk, err := h.store.DroppedOnDisk(drops)
	if err != nil {
		h.problemOnce("", fmt.Errorf("look for dropped datasets: %w", err))
		return
	}
	for _, id := range onDisk {
		if h.jobs[id] == nil {
			h.eraseDropped(id)
		}
	}
	// What stopped an erase may be gone together with the files.
	for id, answer := range h.erased {
		if answer.Problem != "" && !slices.Contains(onDisk, id) {
			answer.Problem, answer.at = "", h.clock.Now()
			h.erased[id] = answer
			delete(h.eraseTries, id)
		}
	}
	h.answerDrops()
}

func (h *holder) eraseDropped(id string) {
	err := h.stopSeeding(id)
	freed, found, eraseErr := h.store.EraseDataset(id)
	answer := h.erased[id]
	answer.Found = answer.Found || found
	answer.Freed += freed
	now := h.clock.Now()
	if err = errors.Join(err, eraseErr); err != nil {
		answer.Problem = err.Error()
		// Every job that ends tries again at once. Those tries do not count, or
		// a few jobs ending together would use them all up.
		if h.eraseTries[id] == 0 || now.Sub(answer.at) >= DropCheckInterval {
			h.eraseTries[id]++
			answer.at = now
		}
		if h.eraseTries[id] >= dropEraseTries {
			h.problemOnce(id, fmt.Errorf("dropped, but not erased yet: %w", err))
		}
	} else {
		answer.Problem, answer.at = "", now
		delete(h.eraseTries, id)
		if h.state != nil && h.state.RemoveRecord("dataset", id) {
			h.saveState()
		}
		h.emit(Event{Kind: EventDatasetErased, DatasetID: id, Bytes: answer.Freed})
	}
	h.erased[id] = answer
}

// stopSeeding closes a dataset's torrent, so that no file of it is served or
// open when it is moved or erased.
func (h *holder) stopSeeding(id string) error {
	// First without a path, so that a folder replaced by a link cannot keep the
	// upload going.
	err := h.client.StopSeeding(datasetInfoHash(id))
	if err == nil || errors.Is(err, swarm.ErrTorrentNotFound) {
		delete(h.seeding, id)
		var dir string
		if dir, err = h.store.DatasetDir(id); err == nil {
			err = h.client.Release(datasetInfoHash(id), dir)
		}
	}
	if err != nil && !errors.Is(err, swarm.ErrTorrentNotFound) {
		return fmt.Errorf("stop seeding: %w", err)
	}
	return nil
}

func (h *holder) answerDrops() {
	requests, err := h.store.DropRequests()
	if err != nil {
		h.problemOnce("", fmt.Errorf("read the waiting drops: %w", err))
		return
	}
	waiting := make(map[string]bool)
	for _, request := range requests {
		id := request.DatasetID
		if _, dropped := h.drops[id]; !dropped || h.jobs[id] != nil {
			continue
		}
		answer := h.erased[id]
		if answer.Problem != "" && h.eraseTries[id] < dropEraseTries {
			continue
		}
		if err := h.store.AnswerDrop(request, answer.DropAnswer); err != nil {
			h.problemOnce(id, fmt.Errorf("answer the waiting drop: %w", err))
			waiting[id] = true
		}
	}
	// Several commands can drop the same dataset at once, so an answer to one
	// does not make the client forget the erase.
	for id, answer := range h.erased {
		old := h.clock.Now().Sub(answer.at) >= dropAnswerTime
		if answer.Problem == "" && !waiting[id] && old {
			delete(h.erased, id)
		}
	}
}
