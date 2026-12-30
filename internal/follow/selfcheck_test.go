package follow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var selfCheckStart = time.Unix(1_800_000_000, 0)

// runSelfChecks does every check that falls due until end and returns the times
// of each dataset's checks.
func runSelfChecks(held []selfChecked, started, end time.Time) map[string][]time.Time {
	checks := make(map[string][]time.Time)
	for now := started; ; {
		id, due := nextSelfCheck(held, started, now, SelfCheckCycle)
		if due.After(now) {
			now = due
		}
		if id == "" || !now.Before(end) {
			return checks
		}
		checks[id] = append(checks[id], now)
		held[slices.IndexFunc(held, func(d selfChecked) bool { return d.id == id })].last = now
	}
}

func TestSelfCheckSpreadsTheWork(t *testing.T) {
	for name, last := range map[string]func(int) time.Time{
		"all arrived together": func(int) time.Time { return selfCheckStart },
		"times lost":           func(int) time.Time { return time.Time{} },
		"off for two months":   func(n int) time.Time { return selfCheckStart.Add(-60*day - time.Duration(n)*time.Hour) },
		"clock was set back":   func(int) time.Time { return selfCheckStart.Add(400 * day) },
	} {
		t.Run(name, func(t *testing.T) {
			var held []selfChecked
			for n := range 30 {
				held = append(held, selfChecked{fmt.Sprintf("%02d", n), last(n)})
			}
			// The first period ends just after the last check that may be due.
			checks := runSelfChecks(held, selfCheckStart, selfCheckStart.Add(30*day+time.Second))
			perDay := make(map[int]int)
			total := 0
			for id, times := range checks {
				if len(times) > 2 {
					t.Errorf("dataset %s was checked at %v", id, times)
				}
				for _, at := range times {
					perDay[int(at.Sub(selfCheckStart)/day)]++
					total++
				}
			}
			if len(checks) != 30 || total > 31 {
				t.Errorf("%d checks of %d datasets, want one each", total, len(checks))
			}
			for number, count := range perDay {
				if count > 1 {
					t.Errorf("%d checks on day %d, want about one", count, number)
				}
			}
		})
	}
}

func TestSelfCheckTakesANeverCheckedDatasetFirst(t *testing.T) {
	held := []selfChecked{{id: "new"}}
	for n := range 29 {
		held = append(held, selfChecked{fmt.Sprint(n), selfCheckStart.Add(-time.Duration(n)*day - time.Hour)})
	}
	if id, due := nextSelfCheck(held, selfCheckStart, selfCheckStart, SelfCheckCycle); id != "new" || due.After(selfCheckStart) {
		t.Errorf("next = %q at %v, want the new dataset now", id, due)
	}
	// One that is due at the very start is not put off.
	held = []selfChecked{{"a", selfCheckStart.Add(-SelfCheckCycle)}, {"b", selfCheckStart.Add(-SelfCheckCycle)}}
	held[0].last = selfCheckStart
	if id, due := nextSelfCheck(held, selfCheckStart, selfCheckStart, SelfCheckCycle); id != "b" || due.After(selfCheckStart) {
		t.Errorf("next = %q at %v, want b now", id, due)
	}
	if id, _ := nextSelfCheck(nil, selfCheckStart, selfCheckStart, SelfCheckCycle); id != "" {
		t.Errorf("next of nothing = %q", id)
	}
}

// A client that was off for half a cycle meets its deadlines without catching up
// in one go.
func TestSelfCheckCatchesUpSlowly(t *testing.T) {
	var held []selfChecked
	for n := range 20 {
		held = append(held, selfChecked{fmt.Sprintf("%02d", n), selfCheckStart.Add(-15 * day)})
	}
	perDay := make(map[int]int)
	checks := runSelfChecks(held, selfCheckStart, selfCheckStart.Add(15*day+time.Second))
	for id, times := range checks {
		if len(times) != 1 {
			t.Errorf("dataset %s was checked at %v, want once", id, times)
		}
		perDay[int(times[0].Sub(selfCheckStart)/day)]++
	}
	if len(checks) != 20 || perDay[0] == 0 {
		t.Errorf("%d datasets checked before the deadline, %d on the first day; want 20, and one at once", len(checks), perDay[0])
	}
	for number, count := range perDay {
		if count > 2 {
			t.Errorf("%d checks on day %d, want at most 2", count, number)
		}
	}
}

// A last check from after the clock was set back is forgotten on disk too, or a
// restart would believe it once the clock gets there.
func TestHoldForgetsAFutureCheckOnDisk(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	f.clock.Advance(-60 * day)
	v.client.verifyErr = errors.New("too many open files")
	v.follow(f.datasets)
	state, err := v.store.LoadState()
	f.check(err)
	if record, _ := state.Dataset(f.datasets[0].DatasetID); record.LastCheck.After(f.clock.Now()) {
		t.Errorf("the saved last check is still %v", record.LastCheck)
	}
}

// A client that runs for a moment once in a while still reaches every dataset.
func TestSelfCheckReachesEveryDatasetInShortRuns(t *testing.T) {
	var held []selfChecked
	for n := range 5 {
		held = append(held, selfChecked{id: fmt.Sprint(n)})
	}
	checked := make(map[string]bool)
	for run := range 5 {
		start := selfCheckStart.Add(time.Duration(run) * 31 * day)
		for id := range runSelfChecks(held, start, start.Add(time.Hour)) {
			checked[id] = true
		}
	}
	if len(checked) != 5 {
		t.Errorf("five short runs checked only %v", checked)
	}
}

// Whatever arrives and leaves, no dataset waits longer than a cycle.
func TestSelfCheckMeetsEveryDeadline(t *testing.T) {
	random := rand.New(rand.NewPCG(52, 52))
	for range 200 {
		var held []selfChecked
		by := make(map[string]time.Time) // each dataset's deadline
		add := func(now, last time.Time) {
			id := fmt.Sprintf("%04d", len(by))
			held = append(held, selfChecked{id, last})
			by[id] = now.Add(SelfCheckCycle)
			if !last.IsZero() {
				by[id] = last.Add(SelfCheckCycle)
			}
		}
		hours := func(limit int) time.Duration { return time.Duration(random.IntN(limit)) * time.Hour }
		for range random.IntN(40) {
			last := time.Time{}
			if random.IntN(4) > 0 {
				last = selfCheckStart.Add(-hours(30 * 24))
			}
			add(selfCheckStart, last)
		}
		change := selfCheckStart.Add(hours(100))
		for now := selfCheckStart; now.Before(selfCheckStart.Add(150 * day)); {
			id, due := nextSelfCheck(held, selfCheckStart, now, SelfCheckCycle)
			if id == "" || change.Before(due) && change.After(now) {
				now = change
				change = change.Add(hours(100) + time.Hour)
				switch {
				case len(held) > 0 && random.IntN(4) == 0:
					held = slices.Delete(held, 0, 1)
				case random.IntN(4) == 0:
					add(now, time.Time{})
				default:
					add(now, now)
				}
				continue
			}
			if due.After(now) {
				now = due
			}
			if now.After(by[id]) {
				t.Fatalf("dataset %s was checked at %v, after its deadline %v", id, now, by[id])
			}
			by[id] = now.Add(SelfCheckCycle)
			held[slices.IndexFunc(held, func(d selfChecked) bool { return d.id == id })].last = now
		}
		for _, dataset := range held {
			if by[dataset.id].Before(selfCheckStart.Add(150 * day)) {
				t.Fatalf("dataset %s missed its deadline %v", dataset.id, by[dataset.id])
			}
		}
	}
}

func (v *volunteer) corrupt(id string, piece int) {
	v.f.t.Helper()
	v.f.check(v.client.Corrupt(datasetInfoHash(id), piece))
}

func (v *volunteer) stateComplete(id string) bool {
	v.f.t.Helper()
	state, err := v.store.LoadState()
	v.f.check(err)
	record, _ := state.Dataset(id)
	return record.Complete
}

// cycle runs one feed check a day.
func (v *volunteer) cycle(days int) {
	v.f.t.Helper()
	for range days {
		v.f.clock.Advance(day)
		v.follow(v.f.datasets)
	}
}

func TestHoldChecksEveryDatasetOncePerCycle(t *testing.T) {
	f := newHoldFixture(t, 5)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	// The last check times outlive a restart, and so does the cycle.
	v.cycle(15)
	first := v.reasons(EventDatasetChecked)
	v.restart()
	v.cycle(15)
	checked := append(first, v.reasons(EventDatasetChecked)...)
	if len(first) != 2 || len(checked) != 5 || len(slices.Compact(slices.Sorted(slices.Values(checked)))) != 5 {
		t.Errorf("checked %q, then %q; want each of 5 datasets once", first, checked[len(first):])
	}
	if len(v.client.fetched)+len(v.client.hashed) != 0 {
		t.Errorf("the checks fetched %v and hashed %v again", v.client.fetched, v.client.hashed)
	}
	v.wantHeld(idsOf(f.datasets)...)
}

// Setting the clock back does not stop the checks until it catches up, and does
// not run them all at once.
func TestHoldChecksAfterTheClockIsSetBack(t *testing.T) {
	f := newHoldFixture(t, 5)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	setBack := func(by time.Duration) {
		t.Helper()
		v.events = nil
		f.clock.Advance(-by)
		v.follow(f.datasets)
		if got := len(v.reasons(EventDatasetChecked)); got != 1 {
			t.Errorf("%d checks when the clock was set back, want 1", got)
		}
		v.cycle(29)
		if checked := v.reasons(EventDatasetChecked); len(checked) != 5 || len(slices.Compact(slices.Sorted(slices.Values(checked)))) != 5 {
			t.Errorf("checked %q in the new cycle, want each of 5 datasets once", checked)
		}
	}
	setBack(60 * day) // to before the start
	v.cycle(40)
	setBack(35 * day) // to after the start, but before every check
}

// A computer that wakes after a long sleep does not read everything at once.
func TestHoldSpreadsTheChecksAfterASleep(t *testing.T) {
	f := newHoldFixture(t, 5)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	f.clock.Advance(100 * day)
	v.follow(f.datasets)
	if got := len(v.reasons(EventDatasetChecked)); got != 1 {
		t.Errorf("%d checks after the sleep, want 1", got)
	}
	v.cycle(29)
	if checked := v.reasons(EventDatasetChecked); len(slices.Compact(slices.Sorted(slices.Values(checked)))) != 5 {
		t.Errorf("checked %q in the new cycle, want each of 5 datasets", checked)
	}
}

func TestHoldRepairsDamageInPlace(t *testing.T) {
	f := newHoldFixture(t, 2)
	id, other := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	before, err := os.Stat(filepath.Join(v.dir, id, "ab", "file"))
	f.check(err)
	v.corrupt(id, 0) // only in the manifest
	fetched := v.client.PiecesFetched(datasetInfoHash(id))

	// With nobody to repair from, the copy is not held, and each feed check
	// tries again.
	f.check(f.source.StopSeeding(datasetInfoHash(id)))
	v.cycle(31) // one more, so that a summary follows the last check
	if v.stateComplete(id) || !v.stateComplete(other) || v.summary().Held != 1 {
		t.Fatalf("a damaged dataset counts as held: %+v", v.summary())
	}
	if peers, err := f.source.Peers(datasetInfoHash(id)); err != nil || len(peers) != 0 {
		t.Errorf("the damaged dataset is still open: %v, %v", peers, err)
	}
	tries := len(v.reasons(EventDatasetDamaged))
	v.cycle(3)
	damaged := v.reasons(EventDatasetDamaged)
	if len(damaged) != tries+3 {
		t.Errorf("%d tries in three feed checks, want 3", len(damaged)-tries)
	}
	wantReason(t, damaged, id, "could not be repaired yet")
	usage, err := v.store.DiskUsage()
	f.check(err)
	if usage.Datasets[id] != holdSize || len(usage.Partials) != 0 {
		t.Errorf("disk use = %+v, want the damaged copy left in its folder", usage)
	}

	_, err = f.source.Seed(context.Background(), filepath.Join(f.root, f.datasets[0].Name), holdPiece)
	f.check(err)
	v.cycle(1)
	v.wantHeld(id, other)
	if got := v.reasons(EventDatasetRepaired); len(got) != 1 {
		t.Errorf("repaired %q, want one report", got)
	}
	if got := v.client.PiecesFetched(datasetInfoHash(id)) - fetched; got != 1 {
		t.Errorf("the repair downloaded %d pieces, want the bad one", got)
	}
	after, err := os.Stat(filepath.Join(v.dir, id, "ab", "file"))
	f.check(err)
	if !os.SameFile(before, after) {
		t.Error("the repair replaced a file, want it repaired in place")
	}
	v.follow(f.datasets)
	if v.summary().Held != 2 {
		t.Errorf("summary = %+v, want both held", v.summary())
	}
}

// Damage found just before a stop is not forgotten by the restart, and is
// repaired when the check at the start finds it.
func TestHoldRepairsDamageAfterARestart(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.corrupt(id, 3)
	f.check(f.source.StopSeeding(datasetInfoHash(id)))
	v.cycle(30)
	v.restart()
	if v.stateComplete(id) {
		t.Fatal("the damage was not saved")
	}
	_, err := f.source.Seed(context.Background(), filepath.Join(f.root, f.datasets[0].Name), holdPiece)
	f.check(err)
	v.follow(f.datasets)
	v.wantHeld(id)
}

// A damaged dataset keeps its full size in the budget while a file is short.
func TestHoldKeepsTheSpaceOfADamagedDataset(t *testing.T) {
	f := newHoldFixture(t, 3)
	v := f.volunteer(1, roomForTwo)
	v.follow(f.datasets)
	best := f.ranked(v.opts.ClientID)[0]
	file := filepath.Join(v.dir, best, "ab", "file")
	f.check(os.Truncate(file, 10))
	f.check(f.source.StopSeeding(datasetInfoHash(best)))
	v.cycle(31)
	usage, err := v.store.DiskUsage()
	f.check(err)
	if v.stateComplete(best) || v.summary().Held != 1 {
		t.Fatalf("summary = %+v, want one held", v.summary())
	}
	if len(usage.Datasets) != 2 || len(usage.Partials) != 0 {
		t.Fatalf("disk use = %+v, want the third dataset kept out of the damaged one's space", usage)
	}

	// A budget lowered since then is not exceeded by the repair.
	index := slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == best })
	_, err = f.source.Seed(context.Background(), filepath.Join(f.root, f.datasets[index].Name), holdPiece)
	f.check(err)
	v.holder.opts.Budget, v.opts.Budget = usage.Total+100, usage.Total+100
	v.cycle(1)
	if v.stateComplete(best) {
		t.Error("a repair took more than the budget")
	}
	wantReason(t, v.reasons(EventHoldProblem), best, "no room to repair")
	v.holder.opts.Budget, v.opts.Budget = roomForTwo, roomForTwo
	v.cycle(1)
	if !v.stateComplete(best) {
		t.Error("the short file was not repaired")
	}
}

// A damaged dataset that nobody can repair does not keep the room of the budget
// from one that can be repaired. Files that are not the dataset's do not count
// as part of it.
func TestHoldRepairsWithinALoweredBudget(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	stuck, id := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	f.check(f.source.StopSeeding(datasetInfoHash(stuck)))
	const short = holdSize - 700
	for _, id := range []string{stuck, id} {
		f.check(os.Remove(filepath.Join(v.dir, id, "ab", "file")))
		f.check(os.WriteFile(filepath.Join(v.dir, id, "note"), make([]byte, short), 0o600))
	}
	usage, err := v.store.DiskUsage()
	f.check(err)
	lower := func(room int64) {
		v.opts.Budget = usage.Total + room
		v.holder.opts.Budget = v.opts.Budget
	}
	lower(short / 2)
	v.cycle(30)
	if v.stateComplete(id) {
		t.Error("a repair took more than the budget")
	}
	wantReason(t, v.reasons(EventHoldProblem), id, "no room to repair")
	lower(short + 2000) // the state file grows a little
	v.cycle(1)
	if !v.stateComplete(id) || v.stateComplete(stuck) {
		t.Errorf("complete: %v and %v, want only the one with a holder repaired", v.stateComplete(id), v.stateComplete(stuck))
	}
}

// New datasets do not hold back a repair, nor repairs the last download place.
func TestHoldRepairsBesideNewDownloads(t *testing.T) {
	f := newHoldFixture(t, 3)
	v := f.volunteer(1, roomForAll)
	v.holder.opts.MaxDownloads = 2
	v.follow(f.datasets)
	for _, id := range idsOf(f.datasets) {
		v.corrupt(id, 1)
		f.check(f.source.StopSeeding(datasetInfoHash(id)))
	}
	v.cycle(30)
	if len(v.holder.damaged) != 3 {
		t.Fatalf("damaged = %v, want all three", v.holder.damaged)
	}
	for range 3 {
		f.add("data")
	}
	v.holder.check(context.Background(), heldLog{datasets: f.datasets})
	repairs := 0
	for id := range v.holder.active {
		if v.holder.damaged[id] {
			repairs++
		}
	}
	if repairs != 1 || len(v.holder.active) != 2 {
		t.Errorf("%d repairs among %d active downloads, want 1 of 2", repairs, len(v.holder.active))
	}
	v.settle()
}

// A repair does not use a partial download of the same dataset, so both count.
func TestHoldChargesAPartialBesideARepair(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	id, other := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	v.holder.opts.Budget = 100 // with the reserve of 10, fill may use 90 bytes
	v.holder.log.datasets = []index.Dataset{
		{DatasetID: id, Size: 60, Collection: "data", Weight: 1, Status: index.StatusListed},
		{DatasetID: other, Size: 30, Collection: "data", Weight: 1, Status: index.StatusListed},
	}
	v.holder.record(id, false)
	v.holder.damaged[id] = true
	v.holder.active = map[string]int64{id: 60}
	usage := store.DiskUsage{Total: 40, Datasets: map[string]int64{id: 40}, Partials: map[string]int64{}}
	if result, _ := v.holder.fill(usage, nil); !slices.Equal(idsOf(result.ToFetchNow), []string{other}) {
		t.Errorf("without a partial, fetch %v, want %s", idsOf(result.ToFetchNow), other)
	}
	usage.Total, usage.Partials[id] = 60, 20
	if result, _ := v.holder.fill(usage, nil); len(result.ToFetchNow) != 0 {
		t.Errorf("fetch %v, which does not fit beside the partial", idsOf(result.ToFetchNow))
	}
}

// A check whose result cannot be recorded is not repeated without a pause.
func TestHoldDoesNotRepeatACheckItCannotRecord(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folder permissions that hold")
	}
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	folder := filepath.Join(v.dir, f.datasets[0].DatasetID, "ab")
	defer os.Chmod(folder, 0o700)
	checks := 0
	v.client.verifying = func() {
		checks++
		mode := os.FileMode(0o300) // its files still open, but it cannot be listed
		if checks == 3 {
			mode = 0o700 // ends the loop this test is about
		}
		f.check(os.Chmod(folder, mode))
	}
	v.holder.emit = func(Event) {} // the usual one measures the folder
	f.clock.Advance(SelfCheckCycle)
	v.follow(f.datasets)
	if checks != 1 {
		t.Errorf("%d checks in one feed check, want 1", checks)
	}
}

// While one dataset is checked, it and the others are served.
func TestHoldSeedsDuringACheck(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	f.source.Close()
	checks := 0
	v.client.verifying = func() {
		checks++
		dir := t.TempDir()
		reader := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: dir, Port: 43900 + checks, IP: "10.0.0.9"})
		defer reader.Close()
		for _, id := range idsOf(f.datasets) {
			if err := reader.Fetch(context.Background(), datasetInfoHash(id), filepath.Join(dir, id), nil, nil); err != nil {
				t.Errorf("dataset %s is not served during a check: %v", id, err)
			}
		}
	}
	v.cycle(30)
	if checks != 2 {
		t.Errorf("%d checks, want 2", checks)
	}
}

func TestHoldDoesNotCheckAQuarantinedDataset(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	id := f.datasets[0].DatasetID
	v.stop()
	f.check(os.MkdirAll(filepath.Join(v.dir, "quarantine"), 0o700))
	f.check(os.Rename(filepath.Join(v.dir, id), filepath.Join(v.dir, "quarantine", id)))
	v.start()
	f.datasets[0].Status = index.StatusDeleted
	v.cycle(30)
	if got := v.reasons(EventDatasetChecked); len(got) != 1 || !bytes.HasPrefix([]byte(got[0]), []byte(f.datasets[1].DatasetID)) {
		t.Errorf("checked %q, want only the active dataset", got)
	}
}

// A check that cannot finish proves nothing about the data.
func TestHoldKeepsADatasetWhoseCheckFails(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.client.verifyErr = errors.New("too many open files")
	v.cycle(30)
	id := f.datasets[0].DatasetID
	wantReason(t, v.reasons(EventHoldProblem), id, "did not finish")
	if len(v.reasons(EventDatasetDamaged)) != 0 {
		t.Errorf("events = %+v", v.events)
	}
	v.wantHeld(id)
	v.client.verifyErr = nil
	v.cycle(1)
	if len(v.reasons(EventDatasetChecked)) != 1 {
		t.Error("the check was not tried again")
	}
}

func TestIndexIsCheckedOncePerCycle(t *testing.T) {
	f := newFixture(t)
	_, infoHash, dir := f.adoptOne(t)
	follower := f.follow
	var kinds []EventKind
	follower.opts.OnEvent = func(event Event) { kinds = append(kinds, event.Kind) }
	f.clock.Advance(SelfCheckCycle - time.Second)
	mustCheck(t, follower)
	if len(kinds) != 0 {
		t.Fatalf("events before the cycle ends = %v", kinds)
	}
	f.clock.Advance(time.Second)
	mustCheck(t, follower)
	mustCheck(t, follower)
	if want := []EventKind{EventIndexChecked}; !slices.Equal(kinds, want) {
		t.Fatalf("events = %v, want %v", kinds, want)
	}

	damageFile(t, filepath.Join(dir, "segments", "000001"))
	kinds = nil
	f.clock.Advance(SelfCheckCycle)
	mustCheck(t, follower)
	if want := []EventKind{EventIndexRepaired}; !slices.Equal(kinds, want) {
		t.Fatalf("events = %v, want %v", kinds, want)
	}
	f.requireOnlyVersion(t, infoHash)
	f.verifyCurrent(t)
}

// A drop or a delete ends the self-check or the repair of its dataset, and
// nothing brings the copy back.
func TestTakingADatasetAwayEndsItsSelfCheck(t *testing.T) {
	for _, during := range []string{"check", "repair"} {
		for _, how := range []string{"drop", "delete"} {
			t.Run(how+" during a "+during, func(t *testing.T) {
				f := newOrderFixture(t, 1)
				id := f.datasets[0].DatasetID
				v := f.volunteer(1, roomForAll)
				v.apply(f)
				f.clock.Advance(SelfCheckCycle)
				started, proceed := make(chan struct{}), make(chan struct{})
				hold := func() {
					v.client.verifying = func() {
						v.client.verifying = nil
						close(started)
						<-proceed
					}
				}
				if during == "check" {
					hold()
				}
				v.holder.check(context.Background(), f.held(f.clock.Now()))
				if during == "repair" {
					// The check has ended by the time damage is handled here.
					<-v.holder.results
					v.holder.selfChecking = false
					hold()
					v.holder.endJob(id)
					v.holder.damage(f.datasets[0])
					v.holder.replan(context.Background())
				}
				<-started
				var handoff *store.DropHandoff
				if how == "drop" {
					handoff = v.requestDrop(id)
					v.holder.applyDrops(context.Background())
				} else {
					f.delete(id)
					v.holder.check(context.Background(), f.held(f.clock.Now()))
				}
				close(proceed)
				v.settle()
				v.apply(f)
				if how == "drop" {
					v.wantAnswer(handoff, store.DropAnswer{Found: true, Freed: holdSize})
					if v.onDisk(id) {
						t.Error("the dropped dataset is still on disk")
					}
				} else {
					v.wantQuarantined(id)
				}
				if v.holder.seeding[id] || v.holder.damaged[id] || v.holder.selfChecking || len(v.holder.jobs) != 0 {
					t.Errorf("seeding %v, damaged %v, checking %v, jobs %v", v.holder.seeding, v.holder.damaged, v.holder.selfChecking, v.holder.jobs)
				}
				if got := v.reasons(EventHoldProblem); len(got) != 0 {
					t.Errorf("problems = %q", got)
				}
			})
		}
	}
}

// A retired dataset is still held, so it is checked and repaired too.
func TestHoldRepairsARetiredDataset(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.retire(id)
	v.corrupt(id, 1)
	f.clock.Advance(SelfCheckCycle)
	v.apply(f)
	if got := v.reasons(EventDatasetRepaired); len(got) != 1 {
		t.Errorf("repaired %q, want one report", got)
	}
	v.wantHeld(id)
}

type failingVerify struct {
	*loopClient
	err error
}

func (c *failingVerify) Verify(ctx context.Context, infoHash [20]byte) ([]int, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.loopClient.Verify(ctx, infoHash)
}

// An error during the index's self-check proves nothing, so the index is served
// all the same, and the check is tried again.
func TestIndexIsServedWhenItsCheckFails(t *testing.T) {
	f := newFixture(t)
	f.adoptOne(t)
	follower, loop := f.restart(t)
	mustCheck(t, follower)
	client := &failingVerify{loop, errors.New("too many open files")}
	follower.opts.Client = client
	// SeedTorrent stops the upload when it fails, so the check must not use it.
	loop.set(func(c *loopClient) { c.seedErr = errors.New("seeded again") })
	checked := 0
	follower.opts.OnEvent = func(event Event) {
		if event.Kind == EventIndexChecked {
			checked++
		}
	}
	f.clock.Advance(SelfCheckCycle)
	if _, err := follower.CheckOnce(context.Background()); !errors.Is(err, client.err) {
		t.Errorf("error = %v, want %v", err, client.err)
	}
	if !follower.hasHeld || !follower.seeded || checked != 0 {
		t.Errorf("held %v, seeded %v, %d checks reported", follower.hasHeld, follower.seeded, checked)
	}
	client.err = nil
	mustCheck(t, follower)
	if checked != 1 {
		t.Errorf("%d checks reported, want 1", checked)
	}
}
