package follow

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/holderestimate"
	"github.com/TheHRP/trumpet/internal/place"
)

// upkeep runs one round of announces and samples to its end.
func (v *volunteer) upkeep() {
	v.f.t.Helper()
	v.holder.swarmUpkeep(context.Background())
	v.settle()
}

// days runs a round every hour for a number of days.
func (v *volunteer) days(n int) {
	v.f.t.Helper()
	for range n * 24 {
		v.upkeep()
		v.f.clock.Advance(time.Hour)
	}
}

// nearClient returns a client that samples the first dataset daily. Its ID is
// the first such one from the given number on.
func (f *holdFixture) nearClient(from byte, budget int64) *volunteer {
	f.t.Helper()
	for id := from; id != 0; id++ {
		if place.U(place.ClientID{id}, datasetInfoHash(f.datasets[0].DatasetID)) <= holderestimate.NearRamp {
			return f.volunteer(id, budget)
		}
	}
	f.t.Fatal("no client ID is near this dataset")
	return nil
}

func TestHolderEstimateFromTheSwarm(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	f.check(f.source.Announce(t.Context(), datasetInfoHash(id)))
	holding, watching := f.nearClient(1, roomForAll), f.nearClient(100, holdSize) // too small to hold it
	holding.follow(f.datasets)
	watching.follow(f.datasets)

	for range 6 * 24 {
		holding.upkeep()
		watching.upkeep()
		f.clock.Advance(time.Hour)
	}
	for _, v := range []*volunteer{holding, watching} {
		if v.holder.holderEstimate(id).Known() {
			t.Error("six days are enough for an estimate")
		}
	}
	for range 24 {
		holding.upkeep()
		watching.upkeep()
		f.clock.Advance(time.Hour)
	}
	// The holding client counts the archive and itself. The other counts both
	// of them. Neither counts the archive's address twice.
	for name, v := range map[string]*volunteer{"holding": holding, "watching": watching} {
		if got := v.holder.holderEstimate(id); !got.Known() || got.Mean() != 2 || !got.BelowFloor() {
			t.Errorf("the %s client's estimate = %+v, want 2", name, got)
		}
		v.follow(f.datasets)
		if got := v.summary(); got.Estimated != 1 || got.BelowFloor != 1 {
			t.Errorf("the %s client's summary = %+v", name, got)
		}
	}

	// Samples outlive a restart, but not the loss of the state file.
	watching.restart()
	watching.follow(f.datasets)
	if !watching.holder.holderEstimate(id).Known() {
		t.Error("a restart lost the samples")
	}
	f.check(os.Remove(filepath.Join(watching.dir, "state")))
	watching.restart()
	watching.follow(f.datasets)
	if got := watching.holder.holderEstimate(id); got != (holderestimate.Estimate{}) {
		t.Errorf("without samples the estimate = %+v, want not enough observations", got)
	}

	// A dataset that is no candidate any more has no samples.
	holding.holder.opts.Skip = []string{"data"}
	holding.upkeep()
	if got := holding.holder.state.HolderSamples(id); !got.Start.IsZero() {
		t.Errorf("samples of a skipped dataset = %+v", got)
	}
}

// A held dataset is not counted without this client: not while it is checked
// after the state file was lost, and not when it was completed mid-round.
func TestHolderSampleIncludesThisClient(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.nearClient(1, roomForAll)
	v.follow(f.datasets)
	f.check(os.Remove(filepath.Join(v.dir, "state")))
	v.restart()
	v.holder.check(t.Context(), heldLog{datasets: f.datasets})
	v.holder.swarmUpkeep(t.Context())
	if !v.holder.checking || v.holder.sampling {
		t.Errorf("checking = %v, sampling = %v, want no sample during the check", v.holder.checking, v.holder.sampling)
	}
	v.settle()
	v.upkeep()
	if got := v.holder.state.HolderSamples(id).Counts; !slices.Equal(got, []int{1}) {
		t.Errorf("counts after the check = %v, want this client", got)
	}

	late := f.nearClient(100, holdSize)
	late.follow(f.datasets)
	late.holder.swarmUpkeep(t.Context())
	late.holder.seeding[id] = true
	late.settle()
	if got := late.holder.state.HolderSamples(id).Counts; !slices.Equal(got, []int{2}) {
		t.Errorf("counts = %v, want the first client and this one, which finished during the round", got)
	}
}

// A DHT that does not answer is a missed slot, not a dataset without holders.
func TestHolderLookupTimeoutIsAMissedSlot(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.nearClient(1, holdSize)
	v.follow(f.datasets)
	v.days(3)
	if got := v.holder.state.HolderSamples(id).Counts; !slices.Equal(got, []int{0, 0, 0}) {
		t.Fatalf("counts = %v, want three samples", got)
	}
	v.client.hangLookups = true
	v.holder.swarmUpkeep(t.Context())
	f.clock.waitPending(t, DHTTimeout)
	f.clock.Advance(DHTTimeout)
	v.settle()
	if got := v.holder.state.HolderSamples(id); len(got.Counts) != 0 || got.Start.IsZero() {
		t.Errorf("samples after a timeout = %+v, want one missed slot", got)
	}
	lookups := v.client.lookups
	f.clock.Advance(22 * time.Hour)
	v.upkeep()
	if v.client.lookups != lookups {
		t.Error("the lookup was tried again in its slot")
	}

	// A client that stops during a lookup has not missed the slot.
	f.clock.Advance(2 * time.Hour)
	before := v.holder.state.HolderSamples(id)
	ctx, cancel := context.WithCancel(t.Context())
	v.holder.swarmUpkeep(ctx)
	cancel()
	for v.holder.running > 0 {
		v.holder.finish(ctx, <-v.holder.results)
	}
	if v.client.lookups != lookups+1 || !v.holder.state.HolderSamples(id).Start.Equal(before.Start) {
		t.Errorf("stopping changed the samples from %+v to %+v", before, v.holder.state.HolderSamples(id))
	}
}

func TestHeldDatasetsAreAnnouncedOnSchedule(t *testing.T) {
	f := newHoldFixture(t, 2)
	held, partial := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets[:1])
	v.client.cut = 5
	v.follow(f.datasets)
	if usage, err := v.store.DiskUsage(); err != nil || usage.Partials[partial] == 0 {
		t.Fatalf("the second dataset is not partly downloaded: %+v, %v", usage, err)
	}
	for minute := range 46 {
		v.upkeep()
		if want := minute/15 + 1; v.client.announces[held] != want {
			t.Fatalf("after %d minutes the held dataset was announced %d times, want %d", minute, v.client.announces[held], want)
		}
		f.clock.Advance(time.Minute)
	}
	if v.client.announces[partial] != 0 {
		t.Error("a partly downloaded dataset was announced")
	}
	v.restart()
	v.follow(f.datasets[:1])
	v.upkeep()
	if v.client.announces[held] != 1 {
		t.Errorf("a restart announced the held dataset %d times, want once", v.client.announces[held])
	}
}

// The hold loop itself runs the rounds, on the injected clock.
func TestHoldLoopRunsTheRounds(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.nearClient(1, roomForAll)
	// Held already, so that no download can stall on the racing clock.
	v.follow(f.datasets)
	v.restart()
	announced := make(chan string, 1)
	v.client.onAnnounce = announced
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		v.holder.run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	v.holder.do(ctx, func(ctx context.Context) {
		v.holder.check(ctx, heldLog{datasets: f.datasets})
		v.holder.swarmUpkeep(ctx)
	})
	for deadline := time.Now().Add(30 * time.Second); ; {
		select {
		case id := <-announced:
			if id != f.datasets[0].DatasetID {
				t.Errorf("announced %s", id)
			}
			return
		default:
			if time.Now().After(deadline) {
				t.Fatal("nothing was announced")
			}
			f.clock.Advance(swarmRound)
			runtime.Gosched()
		}
	}
}
