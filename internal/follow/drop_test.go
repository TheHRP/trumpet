package follow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/store"
)

func (v *volunteer) requestDrop(id string) *store.DropHandoff {
	v.f.t.Helper()
	handoff, err := store.RequestDrop(v.dir, id)
	v.f.check(err)
	v.f.t.Cleanup(func() { handoff.Close() })
	return handoff
}

func (v *volunteer) wantAnswer(handoff *store.DropHandoff, want store.DropAnswer) {
	v.f.t.Helper()
	if got, ok, err := handoff.Answer(); err != nil || !ok || got != want {
		v.f.t.Errorf("answer = %+v, %v, %v; want %+v", got, ok, err, want)
	}
}

// The best-scoring dataset is dropped while it is seeded. Ten more checks do
// not bring it back, and neither does a restart without the state file.
func TestDropErasesForGood(t *testing.T) {
	f := newHoldFixture(t, 4)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	ranked := f.ranked(v.opts.ClientID)
	best, rest := ranked[0], ranked[1:]

	first, second := v.requestDrop(best), v.requestDrop(best)
	v.holder.applyDrops(context.Background())
	for _, handoff := range []*store.DropHandoff{first, second} {
		v.wantAnswer(handoff, store.DropAnswer{Found: true, Freed: holdSize})
	}
	if _, found, err := v.client.Metadata(datasetInfoHash(best)); err != nil || found {
		t.Errorf("the dropped dataset is still open: %v, %v", found, err)
	}
	v.wantHeld(rest...)

	fetched := len(v.client.fetched)
	for range 10 {
		v.follow(f.datasets)
	}
	v.wantHeld(rest...)
	if len(v.client.fetched) != fetched {
		t.Errorf("fetched again after a drop: %v", v.client.fetched[fetched:])
	}
	if got := v.reasons(EventDatasetErased); len(got) != 1 {
		t.Errorf("erased events = %q, want one", got)
	}

	f.check(os.Remove(filepath.Join(v.dir, "state")))
	v.restart()
	v.follow(f.datasets)
	v.wantHeld(rest...)

	again := v.requestDrop(best)
	v.holder.applyDrops(context.Background())
	v.wantAnswer(again, store.DropAnswer{})
}

// A drop ends a running download and erases what it left, and the answer waits
// for both.
func TestDropEndsADownload(t *testing.T) {
	f := newHoldFixture(t, 2)
	dropped, other := f.datasets[0], f.datasets[1]
	v := f.volunteer(1, roomForAll)
	torrent, err := f.source.FetchMetadata(context.Background(), datasetInfoHash(dropped.DatasetID))
	f.check(err)
	f.check(v.store.SaveDatasetTorrent(dropped.DatasetID, torrent.Metadata))
	v.client.hang = true
	v.holder.check(context.Background(), heldLog{datasets: []index.Dataset{dropped}})
	f.clock.waitPending(t, DatasetStallTimeout)
	partial, err := v.store.PartialDir(dropped.DatasetID)
	f.check(err)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(partial); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	f.check(os.WriteFile(filepath.Join(partial, "piece"), make([]byte, 9), 0o600))

	handoff := v.requestDrop(dropped.DatasetID)
	v.holder.applyDrops(context.Background())
	if _, ok, err := handoff.Answer(); ok || err != nil {
		t.Errorf("answered while the download was still ending: %v, %v", ok, err)
	}
	v.settle()
	v.wantAnswer(handoff, store.DropAnswer{Found: true, Freed: 9})
	if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the partial download is still there: %v", err)
	}
	if got := v.reasons(EventDatasetStalled); len(got) != 0 {
		t.Errorf("a dropped download was reported as stalled: %q", got)
	}
	v.client.hang = false
	v.follow([]index.Dataset{dropped, other})
	v.wantHeld(other.DatasetID)
}

// A dataset that waits behind another one's piece check is erased at once.
func TestDropDoesNotWaitForAnotherPieceCheck(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	f.check(os.Remove(filepath.Join(v.dir, "state")))
	v.restart()
	v.holder.check(context.Background(), heldLog{datasets: f.datasets}) // opens the first of the two
	if len(v.holder.queue) != 1 || len(v.holder.jobs) != 1 {
		t.Fatalf("queue = %+v with %d jobs, want one of each", v.holder.queue, len(v.holder.jobs))
	}
	waiting := v.holder.queue[0].dataset.DatasetID
	handoff := v.requestDrop(waiting)
	v.holder.applyDrops(context.Background())
	v.wantAnswer(handoff, store.DropAnswer{Found: true, Freed: holdSize})
	v.settle()
	v.wantHeld(slices.DeleteFunc(idsOf(f.datasets), func(id string) bool { return id == waiting })...)
	if got := v.reasons(EventHoldProblem); len(got) != 0 {
		t.Errorf("problems = %q", got)
	}
}

// The drop list alone is enough: a start finishes an erase that a crash or a
// file in use left undone, before any feed is found.
func TestDropIsFinishedAtTheNextStart(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	id := f.datasets[0].DatasetID
	f.check(v.store.RecordDrop(id, f.clock.Now()))
	v.restart()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		v.holder.run(ctx, nil)
	}()
	f.clock.waitPending(t, DropCheckInterval)

	// A later drop is noticed at the next look, without a restart.
	handoff := v.requestDrop(f.datasets[1].DatasetID)
	f.clock.Advance(DropCheckInterval)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, ok, _ := handoff.Answer(); ok || time.Now().After(deadline) {
			break
		}
	}
	v.wantAnswer(handoff, store.DropAnswer{Found: true, Freed: holdSize})
	cancel()
	<-done
	if usage, err := v.store.DiskUsage(); err != nil || len(usage.Datasets) != 0 {
		t.Errorf("left on disk: %v, %v", usage.Datasets, err)
	}
}

// An erase that cannot work is retried, then reported, and never claimed.
func TestDropReportsAFailedErase(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	id := f.datasets[0].DatasetID
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(v.dir, id)); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	handoff := v.requestDrop(id)
	// Jobs that end within one interval try again, but count as one try.
	for range dropEraseTries {
		v.holder.applyDrops(context.Background())
	}
	for try := 2; try <= dropEraseTries; try++ {
		if _, ok, err := handoff.Answer(); ok || err != nil {
			t.Fatalf("answered before try %d: %v, %v", try, ok, err)
		}
		f.clock.Advance(DropCheckInterval)
		v.holder.applyDrops(context.Background())
	}
	answer, ok, err := handoff.Answer()
	if err != nil || !ok || answer.Problem == "" {
		t.Errorf("answer = %+v, %v, %v; want a problem", answer, ok, err)
	}
	wantReason(t, v.reasons(EventHoldProblem), id, "not erased yet")
	if _, err := os.Stat(target); err != nil {
		t.Errorf("the link's target was touched: %v", err)
	}

	// Once the volunteer removes the link, the same drop succeeds.
	f.check(os.Remove(filepath.Join(v.dir, id)))
	again := v.requestDrop(id)
	v.holder.applyDrops(context.Background())
	v.wantAnswer(again, store.DropAnswer{Found: true})
}

// When one of two waiting commands cannot be told, the other's answer must not
// make the next one say that nothing was held.
func TestDropKeepsTheAnswerForACommandStillWaiting(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	id := f.datasets[0].DatasetID
	handoffs := []*store.DropHandoff{v.requestDrop(id), v.requestDrop(id)}
	requests, err := v.store.DropRequests()
	f.check(err)
	// A folder where the answer has to go makes its write fail.
	blocked := filepath.Join(v.dir, "control", requests[1].Token+".ack")
	f.check(os.MkdirAll(filepath.Join(blocked, "x"), 0o700))
	v.holder.applyDrops(context.Background())
	f.check(os.RemoveAll(blocked))
	v.holder.applyDrops(context.Background())
	// A third command's request comes just after the others were answered.
	handoffs = append(handoffs, v.requestDrop(id))
	v.holder.applyDrops(context.Background())
	for _, handoff := range handoffs {
		v.wantAnswer(handoff, store.DropAnswer{Found: true, Freed: holdSize})
	}
}

// The request can come just after the erase. A command that comes later erased
// nothing and must not say that it did.
func TestDropAnswersOnlyTheCommandThatErased(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	for i, want := range []store.DropAnswer{{Found: true, Freed: holdSize}, {}} {
		id := f.datasets[i].DatasetID
		f.check(v.store.RecordDrop(id, f.clock.Now()))
		v.holder.applyDrops(context.Background())
		if i == 1 {
			f.clock.Advance(dropAnswerTime)
			v.holder.applyDrops(context.Background())
		}
		handoff := v.requestDrop(id)
		v.holder.applyDrops(context.Background())
		v.wantAnswer(handoff, want)
	}
}

// The client looks for drops only once per interval, so a later command's
// request can be there before the client next looks at how old the erase is.
func TestDropForgetsAnEraseBeforeALaterCommandAsks(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	id := f.datasets[0].DatasetID
	f.check(v.store.RecordDrop(id, f.clock.Now()))
	v.holder.applyDrops(context.Background()) // a job ended between two ticks
	for _, wait := range []time.Duration{DropCheckInterval / 2, DropCheckInterval} {
		f.clock.Advance(wait)
		v.holder.applyDrops(context.Background())
	}
	handoff := v.requestDrop(id)
	f.clock.Advance(DropCheckInterval)
	v.holder.applyDrops(context.Background())
	v.wantAnswer(handoff, store.DropAnswer{})
}

// A dataset folder that disappears is fetched again, also while the dataset
// waits to be opened, and is neither opened twice nor given two jobs at once.
func TestHoldFetchesADatasetWhoseFolderIsGone(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	id := f.datasets[0].DatasetID
	f.check(os.RemoveAll(filepath.Join(v.dir, id)))
	v.follow(f.datasets)
	v.wantHeld(idsOf(f.datasets)...)

	for _, first := range []holdKind{opened, downloaded} {
		f.check(os.Remove(filepath.Join(v.dir, "state")))
		v.restart()
		v.holder.check(context.Background(), heldLog{datasets: f.datasets}) // opens the first of the two
		waiting := v.holder.queue[0].dataset.DatasetID
		f.check(os.RemoveAll(filepath.Join(v.dir, waiting)))
		_, err := v.holder.plan(context.Background())
		f.check(err)
		results := []holdResult{<-v.holder.results, <-v.holder.results}
		if results[0].kind != first {
			slices.Reverse(results)
		}
		for _, result := range results {
			v.holder.finish(context.Background(), result)
		}
		v.settle()
		v.wantHeld(idsOf(f.datasets)...)
		if slices.Contains(v.client.hashed, waiting) {
			t.Errorf("result %d first: the downloaded dataset was opened again", first)
		}
	}
}

// A folder that was away for one look at the disk is held again without a
// restart.
func TestHoldSeedsADatasetWhoseFolderCameBack(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	id := f.datasets[0].DatasetID
	folder, away := filepath.Join(v.dir, id), filepath.Join(t.TempDir(), id)
	f.check(os.Rename(folder, away))
	usage, err := v.store.DiskUsage()
	f.check(err)
	v.holder.openHeld(context.Background(), usage)
	if v.holder.seeding[id] {
		t.Error("a dataset that is not on disk is seeded")
	}
	f.check(os.Rename(away, folder))
	v.follow(f.datasets) // opens it
	v.follow(f.datasets) // counts it
	v.wantHeld(id)
	if !v.holder.seeding[id] || v.summary().Held != 1 {
		t.Errorf("seeding = %v, summary = %+v", v.holder.seeding, v.summary())
	}
}

// A holder sample names a dataset, but it is not that dataset's job.
func TestHolderSampleLeavesTheJobRunning(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	ctx := v.holder.startJob(context.Background(), f.datasets[0].DatasetID)
	v.holder.finish(context.Background(), holdResult{kind: sampled, dataset: f.datasets[0], at: f.clock.Now()})
	if ctx.Err() != nil || v.holder.running != 1 {
		t.Errorf("the job ended: %v, running = %d", ctx.Err(), v.holder.running)
	}
	v.holder.endJob(f.datasets[0].DatasetID)
}
