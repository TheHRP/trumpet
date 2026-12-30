package follow

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
)

// roomForRescue holds two datasets outside the reserve, and a third only with
// the reserve.
const roomForRescue = 34_000

// rescuer returns a client whose u for the dataset is in (low, high] and whose
// fill does not want it. It sees two holders of that dataset and five of every
// other one.
func (f *holdFixture) rescuer(id string, low, high float64, budget int64) *volunteer {
	f.t.Helper()
	for n := range 1 << 16 {
		client := place.ClientID{byte(n), byte(n >> 8)}
		if u := place.U(client, datasetInfoHash(id)); u <= low || u > high || slices.Contains(f.ranked(client)[:2], id) {
			continue
		}
		v := f.volunteerWithID(client, budget)
		v.see(id, 2)
		return v
	}
	f.t.Fatal("no client ID has such a u")
	return nil
}

// see makes the DHT show this many holders of one dataset, and five of the rest.
func (v *volunteer) see(id string, holders int) {
	v.client.holders = make(map[string]int)
	for _, dataset := range v.f.datasets {
		v.client.holders[dataset.DatasetID] = 5
	}
	v.client.holders[id] = holders
}

// live runs the hold step and the samples twice a day, and ends with a
// feed check at the end of the last day.
func (v *volunteer) live(days int, datasets []index.Dataset) {
	v.f.t.Helper()
	for range 2 * days {
		v.follow(datasets)
		v.upkeep()
		v.f.clock.Advance(12 * time.Hour)
	}
	v.follow(datasets)
}

func (v *volunteer) joined() (ids []string) {
	for _, event := range v.events {
		if event.Kind == EventRescueJoined {
			ids = append(ids, event.DatasetID)
		}
	}
	return ids
}

func TestRescueJoinsOnItsDayAndIsKept(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 4)
	id := f.datasets[0].DatasetID
	v := f.rescuer(id, 0.03, 0.04, roomForRescue)
	best := f.ranked(v.opts.ClientID)[:2]
	v.live(6, f.datasets)
	if got := v.summary(); got.RescuesLater != 0 {
		t.Errorf("after six days: %+v, want no rescue", got)
	}
	v.live(1, f.datasets)
	if got := v.summary(); got.RescuesLater != 1 || got.BelowFloor != 1 {
		t.Errorf("after seven days: %+v, want one rescue that waits", got)
	}
	// Day 1 has begun. A restart does not change the day.
	v.live(1, f.datasets)
	v.restart()
	v.see(id, 2)
	v.live(1, f.datasets)
	v.wantHeld(best...)
	wanted := v.holder.wanted
	v.live(1, f.datasets)
	v.wantHeld(append(best, id)...)
	if got := v.joined(); !slices.Equal(got, []string{id}) {
		t.Errorf("joined %v, want the rescue once", got)
	}
	for _, event := range v.events {
		if event.Kind == EventRescueJoined && event.Holders != 2 {
			t.Errorf("the rescue was joined with %v holders, want 2", event.Holders)
		}
	}
	v.follow(f.datasets)
	if got := v.summary(); got.RescuesLater != 0 || got.RescuesNoRoom != 0 || got.Held != 3 {
		t.Errorf("summary after joining = %+v", got)
	}

	// Its folder goes away: the same rescue is not joined twice.
	v.holder.state.RemoveRecord("dataset", id)
	f.check(os.Rename(filepath.Join(v.dir, id), filepath.Join(f.t.TempDir(), "away")))
	fetched := len(v.client.fetched)
	v.live(1, f.datasets)
	if len(v.client.fetched) != fetched || len(v.joined()) != 1 {
		t.Errorf("the rescue was joined again: %v", v.client.fetched)
	}
	if len(v.holder.wanted) != len(wanted) || v.holder.wanted[id] {
		t.Errorf("the rescue changed what fill wants: %v, before %v", v.holder.wanted, wanted)
	}
}

func TestRescueIsOverAtTheFloor(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 4)
	id := f.datasets[0].DatasetID
	joins, waits := f.rescuer(id, 0, 0.01, roomForRescue), f.rescuer(id, 0.05, 0.06, roomForRescue)
	for range 7 {
		joins.live(1, f.datasets)
		f.clock.Advance(-24 * time.Hour)
		waits.live(1, f.datasets)
	}
	joins.follow(f.datasets)
	held := append(f.ranked(joins.opts.ClientID)[:2], id)
	joins.wantHeld(held...)
	// The mean reaches 3 two days later.
	for range 2 {
		joins.see(id, 7)
		waits.see(id, 7)
		joins.live(1, f.datasets)
		f.clock.Advance(-24 * time.Hour)
		waits.live(1, f.datasets)
	}
	for _, v := range []*volunteer{joins, waits} {
		if got := v.holder.state.Rescue(id); got != (store.Rescue{DatasetID: id}) {
			t.Errorf("after the end the rescue is %+v", got)
		}
		if got := v.summary(); got.RescuesLater != 0 || got.BelowFloor != 0 {
			t.Errorf("summary after the end = %+v", got)
		}
	}
	joins.live(3, f.datasets)
	joins.wantHeld(held...)
	waits.live(3, f.datasets)
	waits.wantHeld(f.ranked(waits.opts.ClientID)[:2]...)
}

// A rescue takes free space only, and nothing makes room for it.
func TestRescueNeedsFreeSpace(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 5)
	id := f.datasets[0].DatasetID
	v := f.rescuer(id, 0, 0.01, roomForTwo)
	v.live(8, f.datasets)
	best := f.ranked(v.opts.ClientID)[:2]
	v.wantHeld(best...)
	if got := v.summary(); got.RescuesNoRoom != 1 || got.RescuesLater != 0 || len(v.joined()) != 0 {
		t.Errorf("summary = %+v, joined %v; want one rescue without room", got, v.joined())
	}

	// With room for one of two rescues, one is joined.
	v.opts.Budget, v.holder.opts.Budget = roomForRescue, roomForRescue
	other := f.ranked(v.opts.ClientID)[2]
	if other == id {
		other = f.ranked(v.opts.ClientID)[3]
	}
	f.check(v.holder.state.SetRescue(store.Rescue{DatasetID: other, Joined: store.RescueJoining}))
	v.follow(f.datasets)
	v.wantHeld(append(best, other)...)
	if got := v.summary(); got.RescuesNoRoom != 1 {
		t.Errorf("summary = %+v, want the other rescue without room", got)
	}
}

func TestRescueOfNoCandidate(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 4)
	id := f.datasets[0].DatasetID
	with := func(status index.DatasetStatus) []index.Dataset {
		datasets := slices.Clone(f.datasets)
		datasets[0].Status = status
		return datasets
	}
	skipped := slices.Clone(f.datasets)
	skipped[0].Collection = "music"
	for name, test := range map[string]struct {
		datasets []index.Dataset
		change   func(*volunteer)
	}{
		"dropped": {f.datasets, func(v *volunteer) { f.check(v.store.RecordDrop(id, f.clock.Now())) }},
		"retired": {with(index.StatusRetired), nil},
		"deleted": {with(index.StatusDeleted), nil},
		"voided":  {with(index.StatusVoided), nil},
		"skipped": {skipped, func(v *volunteer) { v.holder.opts.Skip = []string{"music"} }},
	} {
		t.Run(name, func(t *testing.T) {
			v := f.rescuer(id, 0.01, 0.02, roomForRescue)
			v.live(7, f.datasets)
			if v.holder.state.Rescue(id).Start.IsZero() {
				t.Fatal("there is no rescue")
			}
			if test.change != nil {
				test.change(v)
			}
			v.live(9, test.datasets)
			if slices.Contains(v.client.fetched, id) || len(v.joined()) != 0 {
				t.Errorf("fetched %v", v.client.fetched)
			}
			if got := v.holder.state.Rescue(id); !got.Start.IsZero() {
				t.Errorf("the rescue goes on: %+v", got)
			}
		})
	}
}

// Losing what the client knew makes a rescue later, never sooner.
func TestLostRescueRecordRestartsTheDays(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 4)
	id := f.datasets[0].DatasetID
	v := f.rescuer(id, 0.02, 0.03, roomForRescue)
	v.live(8, f.datasets) // day 2
	v.holder.state.RemoveRecord("rescue", id)
	v.live(1, f.datasets)
	if len(v.joined()) != 0 {
		t.Error("joined on the lost day 3")
	}
	v.live(1, f.datasets)
	if len(v.joined()) != 1 {
		t.Errorf("not joined on the third day of the new count: %+v", v.holder.state.Rescue(id))
	}

	v = f.rescuer(id, 0, 0.01, roomForRescue)
	v.live(6, f.datasets)
	v.stop()
	f.check(os.Remove(filepath.Join(v.dir, "state")))
	v.start()
	v.see(id, 2)
	v.live(6, f.datasets)
	if v.summary().Estimated != 0 || len(v.joined()) != 0 {
		t.Errorf("without the samples: %+v, joined %v", v.summary(), v.joined())
	}
	// A missed slot ends the count too.
	f.clock.Advance(48 * time.Hour)
	v.live(6, f.datasets)
	if len(v.joined()) != 0 {
		t.Error("joined after a missed slot")
	}
	v.live(1, f.datasets)
	if len(v.joined()) != 1 {
		t.Error("not joined after seven new days")
	}
}

// Forged high counts delay a rescue and change nothing else.
func TestForgedCountsOnlyDelayARescue(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 4)
	id := f.datasets[0].DatasetID
	v := f.rescuer(id, 0, 0.01, roomForRescue)
	v.see(id, 60)
	v.follow(f.datasets)
	held, wanted := f.ranked(v.opts.ClientID)[:2], v.holder.wanted
	v.live(20, f.datasets)
	v.wantHeld(held...)
	if len(v.joined()) != 0 || v.summary().BelowFloor != 0 {
		t.Errorf("joined %v, summary %+v", v.joined(), v.summary())
	}
	for _, id := range held {
		if !wanted[id] || !v.holder.wanted[id] || len(wanted) != 2 || len(v.holder.wanted) != 2 {
			t.Errorf("wanted %v, then %v; want %v", wanted, v.holder.wanted, held)
		}
	}
	v.see(id, 0)
	v.live(8, f.datasets)
	v.wantHeld(append(held, id)...)
}

// A download that has begun is completed, also when the rescue is over.
func TestRescueDownloadIsCompleted(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 4)
	id := f.datasets[0].DatasetID
	v := f.rescuer(id, 0, 0.01, roomForRescue)
	v.live(6, f.datasets)
	v.client.cut = 5
	v.live(1, f.datasets)
	usage, err := v.store.DiskUsage()
	f.check(err)
	if usage.Partials[id] == 0 || len(v.joined()) != 1 {
		t.Fatalf("the rescue is not partly downloaded: %+v, joined %v", usage, v.joined())
	}
	f.clock.Advance(3 * 24 * time.Hour) // offline, so the rescue ends
	v.restart()
	v.see(id, 5)
	v.follow(f.datasets)
	v.wantHeld(append(f.ranked(v.opts.ClientID)[:2], id)...)
	if got := v.holder.state.Rescue(id); got != (store.Rescue{DatasetID: id}) || len(v.joined()) != 0 {
		t.Errorf("the rescue is %+v, joined %v", got, v.joined())
	}
}

// When other bytes take the room of a running rescue it stops, and its partial
// files stay.
func TestRescueIsPausedWithoutRoom(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 4)
	id := f.datasets[0].DatasetID
	v := f.rescuer(id, 0, 0.01, roomForRescue)
	v.live(6, f.datasets)
	v.client.cut = 5
	v.live(1, f.datasets)
	v.client.cut, v.client.hang = 0, true
	v.holder.check(context.Background(), heldLog{datasets: f.datasets})
	if _, running := v.holder.active[id]; !running {
		t.Fatal("the rescue is not downloading")
	}
	v.holder.opts.Budget = roomForTwo
	v.follow(f.datasets) // returns only when the download has ended
	usage, err := v.store.DiskUsage()
	f.check(err)
	if usage.Partials[id] == 0 {
		t.Errorf("the partial files are gone: %+v", usage)
	}
	wantReason(t, v.reasons(EventHoldProblem), id, "paused")
	v.follow(f.datasets)
	if got := v.summary(); got.RescuesNoRoom != 1 {
		t.Errorf("summary = %+v, want the paused rescue without room", got)
	}

	v.client.hang = false
	v.holder.opts.Budget = roomForRescue
	v.follow(f.datasets)
	v.wantHeld(append(f.ranked(v.opts.ClientID)[:2], id)...)
}

// The room of a paused rescue is not free before its download has ended.
func TestPausedRescueKeepsItsRoom(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 4)
	id := f.datasets[0].DatasetID
	v := f.rescuer(id, 0, 0.01, roomForRescue)
	v.live(6, f.datasets)
	v.client.cut = 1
	v.live(1, f.datasets)
	v.client.cut, v.client.hang = 0, true
	// A second rescue. It is too large for fill, but it would fit in what the
	// first one has not used yet.
	other := slices.DeleteFunc(f.ranked(v.opts.ClientID)[2:], func(ranked string) bool { return ranked == id })[0]
	datasets := slices.Clone(f.datasets)
	for i := range datasets {
		if datasets[i].DatasetID == other {
			datasets[i].Size = 8_700
		}
	}
	f.check(v.holder.state.SetRescue(store.Rescue{DatasetID: other, Joined: store.RescueJoining}))
	v.holder.check(t.Context(), heldLog{datasets: datasets})
	v.holder.opts.Budget = 32_500
	v.holder.check(t.Context(), heldLog{datasets: datasets})
	wantReason(t, v.reasons(EventHoldProblem), id, "paused")
	if _, running := v.holder.active[id]; !running {
		t.Fatal("the paused download has ended already")
	}
	if _, running := v.holder.active[other]; running {
		t.Error("the other rescue uses the room of the paused one")
	}
	v.settle()
}
