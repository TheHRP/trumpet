package follow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const day = 24 * time.Hour

func TestDecideOrder(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	never := time.Time{}
	for _, test := range []struct {
		name          string
		status        index.DatasetStatus
		quarantined   bool
		seen, checked time.Time
		want          orderAction
		until         time.Time
	}{
		{"listed", index.StatusListed, false, never, now, keepSeeding, never},
		{"retired", index.StatusRetired, false, never, now, keepSeeding, never},
		{"listed again", index.StatusListed, true, never, never, resumeSeeding, never},
		{"retired again", index.StatusRetired, true, never, never, resumeSeeding, never},
		{"deleted now", index.StatusDeleted, false, now, now, waitToErase, now.Add(30 * day)},
		{"deleted, a second early", index.StatusDeleted, true, ago(30*day - time.Second), now, waitToErase, now.Add(time.Second)},
		{"deleted, on the day", index.StatusDeleted, true, ago(30 * day), now, eraseNow, now},
		{"voided, a second early", index.StatusVoided, true, ago(30*day - time.Second), now, waitToErase, now.Add(time.Second)},
		{"voided, on the day", index.StatusVoided, true, ago(30 * day), now, eraseNow, now},
		{"no completed check", index.StatusDeleted, true, ago(90 * day), never, waitToErase, ago(60 * day)},
		{"the check started too early", index.StatusDeleted, true, ago(30 * day), ago(time.Second), waitToErase, now},
		{"the clock was set back after the check", index.StatusDeleted, true, ago(20 * day), now.Add(20 * day), waitToErase, now.Add(10 * day)},
		{"first seen in the future", index.StatusDeleted, true, now.Add(10 * day), now, waitToErase, now.Add(40 * day)},
	} {
		t.Run(test.name, func(t *testing.T) {
			action, until := decideOrder(test.status, test.quarantined, test.seen, test.checked, now, DefaultQuarantine)
			if action != test.want || !until.Equal(test.until) {
				t.Errorf("got %v until %v, want %v until %v", action, until, test.want, test.until)
			}
		})
	}
}

// orderFixture is a holdFixture whose datasets are listed by a signed log.
type orderFixture struct {
	*holdFixture
	keys    *fixture
	entries []index.Entry
	// statements are the ones besides the first feed key's.
	statements []keys.Statement
}

func newOrderFixture(t *testing.T, count int) *orderFixture {
	t.Helper()
	f := &orderFixture{holdFixture: newHoldFixture(t, count), keys: newFixture(t)}
	for _, dataset := range f.datasets {
		f.list(dataset)
	}
	return f
}

func (f *orderFixture) append(entry index.Entry, err error) string {
	f.t.Helper()
	f.check(err)
	f.entries = append(f.entries, entry)
	return entry.Hash()
}

func (f *orderFixture) head() string {
	if len(f.entries) == 0 {
		return f.keys.root.StatementID()
	}
	return f.entries[len(f.entries)-1].Hash()
}

func (f *orderFixture) list(d index.Dataset) string {
	f.t.Helper()
	return f.append(index.NewAdd(f.head(), d.DatasetID, d.Name, d.Size, d.Collection, d.Weight, f.keys.feedKey))
}

func (f *orderFixture) retire(id string) string {
	f.t.Helper()
	return f.append(index.NewRetire(f.head(), id, f.keys.operator))
}

func (f *orderFixture) delete(id string, signers ...keys.Key) string {
	f.t.Helper()
	if len(signers) == 0 {
		signers = []keys.Key{f.keys.operator}
	}
	return f.append(index.NewDelete(f.head(), id, signers...))
}

func (f *orderFixture) void(target string) string {
	f.t.Helper()
	return f.append(index.NewVoid(f.head(), target, f.keys.operator))
}

// log is the whole log so far, with every signature checked.
func (f *orderFixture) log() index.Log {
	f.t.Helper()
	log := f.keys.log(f.t, f.entries)
	observed := []keys.ObservedStatement{{Statement: f.keys.statement, FirstSeen: f.clock.Now()}}
	for _, statement := range f.statements {
		observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: f.clock.Now()})
	}
	set := keys.ResolveKeySet(f.keys.root, observed, f.clock.Now())
	f.check(index.VerifyAuthorization(&log, set))
	return log
}

func (f *orderFixture) held(checked time.Time) heldLog {
	f.t.Helper()
	held, ok := newHeldLog(f.log(), checked)
	if !ok {
		f.t.Fatal("the log is not authorized")
	}
	held.outdated = func() bool { return false }
	held.maybeOutdated = held.outdated
	return held
}

// apply runs the hold step after a completed feed check.
func (v *volunteer) apply(f *orderFixture) {
	f.t.Helper()
	v.holder.check(context.Background(), f.held(f.clock.Now()))
	v.settle()
}

// wantQuarantined checks that a dataset is not seeded and its files are exactly
// as published.
func (v *volunteer) wantQuarantined(id string) {
	v.f.t.Helper()
	dir, err := v.store.QuarantineDir(id)
	v.f.check(err)
	for _, published := range v.f.datasets {
		if published.DatasetID != id {
			continue
		}
		for _, name := range []string{"manifest", filepath.Join("ab", "file")} {
			want, err := os.ReadFile(filepath.Join(v.f.root, published.Name, name))
			v.f.check(err)
			if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !slices.Equal(got, want) {
				v.f.t.Errorf("%s changed in quarantine: %v", name, err)
			}
		}
	}
	if _, known, _ := v.client.Metadata(datasetInfoHash(id)); known {
		v.f.t.Errorf("deleted dataset %s is still open in the swarm client", id)
	}
}

func (v *volunteer) onDisk(id string) bool {
	v.f.t.Helper()
	for _, parent := range []string{"", "quarantine", "partial"} {
		if _, err := os.Stat(filepath.Join(v.dir, parent, id)); err == nil {
			return true
		} else if !errors.Is(err, os.ErrNotExist) {
			v.f.t.Error(err)
		}
	}
	return false
}

func (v *volunteer) count(kind EventKind) int { return len(v.reasons(kind)) }

func TestDeleteStopsSeedingAndErasesAfterThirtyDays(t *testing.T) {
	f := newOrderFixture(t, 2)
	gone, kept := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	v.wantHeld(gone, kept)

	f.delete(gone)
	start := f.clock.Now()
	v.apply(f)
	v.wantHeld(kept)
	v.wantQuarantined(gone)
	wantReason(t, v.reasons(EventDatasetQuarantined), gone, "deleted by the operator key")
	if last := v.events[len(v.events)-2]; !last.Until.Equal(start.Add(30 * day)) {
		t.Errorf("the report gives %v, want 30 days after %v", last.Until, start)
	}
	if got := v.summary(); got.Held != 1 || got.Used < 2*holdSize {
		t.Errorf("summary = %+v; a quarantined dataset is not held but still uses the budget", got)
	}

	f.clock.Advance(29 * day)
	v.apply(f)
	v.wantQuarantined(gone)

	// On day 30 a check that did not complete could have missed a void.
	f.clock.Advance(day)
	v.holder.check(context.Background(), f.held(time.Time{}))
	v.settle()
	v.wantQuarantined(gone)
	if v.count(EventDatasetErased) != 0 {
		t.Error("an erase was reported early")
	}

	v.apply(f)
	v.apply(f)
	v.wantHeld(kept)
	if v.onDisk(gone) || v.count(EventDatasetErased) != 1 || v.count(EventDatasetQuarantined) != 1 {
		t.Errorf("on disk after 30 days: %v; events: %+v", v.onDisk(gone), v.events)
	}
	if len(v.client.fetched) != 2 {
		t.Errorf("fetched %v, want each dataset once", v.client.fetched)
	}
}

func TestEntriesThatUndoADeleteRestoreFromDisk(t *testing.T) {
	for name, undo := range map[string]func(f *orderFixture, id, deleted string){
		"void the delete": func(f *orderFixture, _, deleted string) { f.void(deleted) },
		"add it again":    func(f *orderFixture, _, _ string) { f.list(f.datasets[0]) },
	} {
		for _, retired := range []bool{false, true} {
			if retired && name != "void the delete" {
				continue
			}
			t.Run(name, func(t *testing.T) {
				f := newOrderFixture(t, 1)
				id := f.datasets[0].DatasetID
				v := f.volunteer(1, roomForAll)
				v.apply(f)
				if retired {
					// The void then restores retired, which is seeded too.
					f.retire(id)
				}
				deleted := f.delete(id)
				v.apply(f)
				v.wantQuarantined(id)

				f.clock.Advance(10 * day)
				f.source.Close()
				undo(f, id, deleted)
				v.client.fetched, v.client.hashed = nil, nil
				v.apply(f)
				v.wantHeld(id)
				if len(v.client.fetched) != 0 || !slices.Equal(v.client.hashed, []string{id}) {
					t.Errorf("fetched %v and hashed %v, want a piece check and no download", v.client.fetched, v.client.hashed)
				}
				if v.count(EventDatasetRestored) != 1 {
					t.Errorf("events: %+v", v.events)
				}
				f.clock.Advance(60 * day)
				v.apply(f)
				v.wantHeld(id)
			})
		}
	}
}

// Each case tries to end the quarantine early on day 15. wait is how long the
// client then still has to keep the files.
func TestNothingShortensTheQuarantine(t *testing.T) {
	for _, test := range []struct {
		name   string
		meddle func(v *volunteer)
		wait   time.Duration
	}{
		{"restart", func(v *volunteer) { v.restart() }, 15 * day},
		{"state file deleted", func(v *volunteer) {
			v.stop()
			v.f.check(os.Remove(filepath.Join(v.dir, "state")))
			v.start()
		}, 15 * day},
		{"first-seen log lost", func(v *volunteer) {
			v.stop()
			v.f.check(os.Remove(filepath.Join(v.dir, "first-seen")))
			v.start()
		}, 30 * day},
		{"first-seen log lost while running", func(v *volunteer) {
			v.f.check(os.Remove(filepath.Join(v.dir, "first-seen")))
		}, 30 * day},
		{"clock set back 10 days", func(v *volunteer) { v.f.clock.Advance(-10 * day) }, 25 * day},
		{"clock set back 40 days", func(v *volunteer) { v.f.clock.Advance(-40 * day) }, 55 * day},
		{"deleted again", func(v *volunteer) {}, 30 * day},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newOrderFixture(t, 1)
			id := f.datasets[0].DatasetID
			v := f.volunteer(1, roomForAll)
			v.apply(f)
			f.delete(id)
			v.apply(f)
			f.clock.Advance(15 * day)
			test.meddle(v)
			if test.name == "deleted again" {
				f.delete(id)
			}
			v.apply(f)
			v.wantQuarantined(id)
			// The date in the last report is the date of the erase.
			var until time.Time
			for _, event := range v.events {
				if event.Kind == EventDatasetQuarantined {
					until = event.Until
				}
			}
			if want := f.clock.Now().Add(test.wait); !until.Equal(want) {
				t.Errorf("the last report names %v, want %v", until, want)
			}
			f.clock.Advance(test.wait - time.Second)
			v.apply(f)
			v.wantQuarantined(id)
			f.clock.Advance(time.Second)
			v.apply(f)
			if v.onDisk(id) || v.count(EventDatasetErased) != 1 {
				t.Errorf("still on disk; events: %+v", v.events)
			}
		})
	}
}

// The wait is each client's own: it runs while the client is off, and starts in
// full on a client that meets an old delete today.
func TestQuarantineRunsOnThisClientsClock(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	early, late := f.volunteer(1, roomForAll), f.volunteer(2, roomForAll)
	early.apply(f)
	late.apply(f)
	f.delete(id)
	early.apply(f)
	early.stop()
	f.clock.Advance(40 * day)
	early.start()
	early.apply(f)
	if early.onDisk(id) {
		t.Error("a client that was off for 40 days did not erase at its first completed check")
	}
	late.apply(f)
	late.wantQuarantined(id)
	f.clock.Advance(30*day - time.Second)
	late.apply(f)
	late.wantQuarantined(id)
}

func TestDeleteOfADatasetNeverHeld(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	f.delete(id)
	v := f.volunteer(1, roomForAll)
	for range 3 {
		v.apply(f)
		f.clock.Advance(20 * day)
	}
	if v.onDisk(id) || len(v.client.fetched) != 0 || len(v.events) != v.count(EventHoldSummary) {
		t.Errorf("fetched %v; events: %+v", v.client.fetched, v.events)
	}
}

func TestDeleteStopsADownload(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.client.cut = 5
	v.apply(f) // leaves half of it in partial/
	v.client.cut, v.client.hang = 0, true
	v.holder.check(context.Background(), f.held(f.clock.Now()))
	if v.holder.active[id] == 0 {
		t.Fatal("the download is not running")
	}
	usage, err := v.store.DiskUsage()
	f.check(err)

	f.delete(id)
	v.events = nil
	v.apply(f) // returns only because the download ended
	after, err := v.store.DiskUsage()
	f.check(err)
	if after.Partials[id] == 0 || after.Partials[id] != usage.Partials[id] {
		t.Errorf("the partial download went from %d to %d bytes", usage.Partials[id], after.Partials[id])
	}
	if v.count(EventDatasetStalled) != 0 || v.count(EventDatasetQuarantined) != 1 {
		t.Errorf("events: %+v", v.events)
	}
	f.clock.Advance(30*day - time.Second)
	v.apply(f)
	if !v.onDisk(id) {
		t.Error("the partial download was erased early")
	}
	f.clock.Advance(time.Second)
	v.apply(f)
	if v.onDisk(id) {
		t.Error("the partial download was not erased")
	}
}

// A dataset that is being opened when its delete arrives must not end up seeded.
func TestDeleteStopsAPieceCheck(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	v.restart()
	v.holder.check(context.Background(), f.held(f.clock.Now()))
	if !v.holder.checking {
		t.Fatal("the dataset is not being opened")
	}
	f.delete(id)
	v.apply(f)
	v.wantHeld()
	v.wantQuarantined(id)
}

// A delete during the piece checks after a restart takes down what waits for its
// check at once, and the dataset that was just opened as soon as its result is in.
func TestDeleteDuringPieceChecks(t *testing.T) {
	f := newOrderFixture(t, 3)
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	v.restart()
	v.holder.check(context.Background(), f.held(f.clock.Now()))
	result := <-v.holder.results
	if !result.seeding {
		t.Fatalf("the first dataset was not opened: %v", result.err)
	}
	opened := result.dataset.DatasetID
	others := slices.DeleteFunc(idsOf(f.datasets), func(id string) bool { return id == opened })
	waiting, kept := others[0], others[1]
	f.delete(opened)
	f.delete(waiting)
	v.holder.check(context.Background(), f.held(f.clock.Now()))
	v.wantQuarantined(waiting)
	v.holder.finish(context.Background(), result)
	v.wantQuarantined(opened)
	v.settle()
	v.wantHeld(kept)
	if problems := v.reasons(EventHoldProblem); len(problems) != 0 {
		t.Errorf("problems = %q, want none", problems)
	}
}

func TestRetireAndVoidFollowTheTable(t *testing.T) {
	f := newOrderFixture(t, 3)
	retired, voided, junk := f.datasets[0].DatasetID, f.datasets[1].DatasetID, f.datasets[2].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)

	// Retire: held copies go on, also after a restart, and nothing new comes.
	order := f.retire(retired)
	v.apply(f)
	v.restart()
	v.apply(f)
	v.wantHeld(retired, voided, junk)
	other := f.volunteer(2, roomForAll)
	other.apply(f)
	other.wantHeld(voided, junk)
	f.void(order)
	v.apply(f)
	v.wantHeld(retired, voided, junk)

	// A void of the add is an ordinary delete, timed from the void.
	f.clock.Advance(100 * day)
	f.void(f.entries[1].Hash())
	v.apply(f)
	v.wantHeld(retired, junk)
	v.wantQuarantined(voided)
	wantReason(t, v.reasons(EventDatasetQuarantined), voided, "voided by the operator key")

	// A retired dataset whose add was voided shows as voided only once the
	// retire is voided too, so the wait starts there.
	order = f.retire(junk)
	f.void(f.entries[2].Hash())
	v.apply(f)
	v.wantHeld(retired, junk)
	f.clock.Advance(30 * day)
	f.void(order)
	v.apply(f)
	v.wantHeld(retired)
	v.wantQuarantined(junk)
	if v.onDisk(voided) {
		t.Error("the voided dataset is still on disk after 30 days")
	}
	f.clock.Advance(30 * day)
	v.apply(f)
	if v.onDisk(junk) {
		t.Error("the dataset is still on disk 30 days after it became voided")
	}
	v.wantHeld(retired)
}

func TestOnlyTheOperatorKeyDeletes(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.delete(id, f.keys.feedKey)
	f.delete(id, f.keys.trustees[:3]...)
	for range 3 {
		v.apply(f)
		v.wantHeld(id)
		f.clock.Advance(20 * day)
	}
	// Co-signed, it is still an ordinary delete in this build.
	f.delete(id, f.keys.operator, f.keys.trustees[0], f.keys.trustees[1], f.keys.trustees[2])
	v.apply(f)
	v.wantQuarantined(id)
	f.clock.Advance(29 * day)
	v.apply(f)
	v.wantQuarantined(id)
}

// When the keys cannot authorize a log, a fold would take every entry as valid.
func TestAnUnauthorizedLogGivesNoOrders(t *testing.T) {
	f := newOrderFixture(t, 1)
	f.delete(f.datasets[0].DatasetID, f.keys.feedKey)
	log := f.log()
	unread := log
	unread.EntryInfo = nil
	if held, ok := newHeldLog(unread, f.clock.Now()); ok {
		t.Errorf("got %+v from a log that nobody authorized", held)
	}
	if err := index.VerifyAuthorization(&log, keys.KeySet{Err: errors.New("no keys")}); err == nil {
		t.Fatal("the log was authorized without keys")
	}
	if held, ok := newHeldLog(log, f.clock.Now()); ok {
		t.Errorf("got %+v from a log that is not authorized", held)
	}
}

// A delete finds a dataset that the state cache has lost, seeded or not.
func TestDeleteWithoutAStateRecord(t *testing.T) {
	for _, seeded := range []bool{true, false} {
		f := newOrderFixture(t, 1)
		id := f.datasets[0].DatasetID
		v := f.volunteer(1, roomForAll)
		v.apply(f)
		v.holder.state.RemoveRecord("dataset", id)
		if !seeded {
			delete(v.holder.seeding, id)
		}
		f.delete(id)
		v.apply(f)
		v.wantQuarantined(id)
		f.clock.Advance(30 * day)
		v.apply(f)
		if v.onDisk(id) {
			t.Errorf("seeded=%v: still on disk after 30 days", seeded)
		}
	}
}

// A dataset folder replaced by a link is not touched, but the upload stops.
func TestDeleteStopsSeedingBehindALink(t *testing.T) {
	for _, inside := range []bool{true, false} {
		f := newOrderFixture(t, 1)
		id := f.datasets[0].DatasetID
		v := f.volunteer(1, roomForAll)
		v.apply(f)
		target := filepath.Join(v.dir, "elsewhere")
		if !inside {
			target = filepath.Join(t.TempDir(), "elsewhere")
		}
		f.check(os.Rename(filepath.Join(v.dir, id), target))
		f.check(os.Symlink(target, filepath.Join(v.dir, id)))
		f.check(f.source.StopSeeding(datasetInfoHash(id)))
		f.delete(id)
		v.apply(f)
		reader := f.volunteer(9, roomForAll)
		fetch := func() error {
			return reader.client.FakeClient.Fetch(context.Background(), datasetInfoHash(id), filepath.Join(reader.dir, "fetched"), nil, nil)
		}
		if err := fetch(); !errors.Is(err, swarm.ErrNoPeer) {
			t.Errorf("inside=%v: fetching the deleted dataset: %v, want no peer", inside, err)
		}
		if _, err := os.Stat(filepath.Join(target, "manifest")); err != nil {
			t.Errorf("inside=%v: %v", inside, err)
		}
		// Put back and listed again, it is seeded again without a restart.
		f.check(os.Remove(filepath.Join(v.dir, id)))
		f.check(os.Rename(target, filepath.Join(v.dir, id)))
		f.list(f.datasets[0])
		v.apply(f)
		if err := fetch(); err != nil {
			t.Errorf("inside=%v: not uploaded again: %v", inside, err)
		}
		v.wantHeld(id)
	}
}

// Only what is seeded is announced: a retired dataset, but not a deleted one.
func TestADeletedDatasetIsNotAnnounced(t *testing.T) {
	f := newOrderFixture(t, 2)
	deleted, retired := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	v.upkeep()
	f.delete(deleted)
	f.retire(retired)
	v.apply(f)
	f.clock.Advance(AnnounceInterval)
	v.upkeep()
	if v.client.announces[deleted] != 1 || v.client.announces[retired] != 2 {
		t.Errorf("announces = %v, want the deleted dataset once and the retired one twice", v.client.announces)
	}
}

// Without a delete entry to time it, a quarantined dataset is left alone.
func TestQuarantineOfAnUnknownDatasetIsLeftAlone(t *testing.T) {
	f := newOrderFixture(t, 2)
	id := f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.delete(id)
	v.apply(f)
	f.entries = f.entries[:1]
	for range 2 {
		f.clock.Advance(40 * day)
		v.apply(f)
		v.wantQuarantined(id)
	}
	wantReason(t, v.reasons(EventHoldProblem), id, "not erased")
}

func TestCompletedCheck(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	other := errors.New("lookup failed")
	for _, test := range []struct {
		name     string
		rejected bool
		err      error
		want     time.Time
	}{
		{"no error", false, nil, now},
		{"an index refused", true, ErrCandidateRejected, now},
		{"an index refused before", true, nil, now},
		{"a lookup failed", false, other, time.Time{}},
		{"a damaged held index could not be replaced", false, errors.Join(ErrHeldIndexDamaged, ErrCandidateRejected), time.Time{}},
		{"a lookup failed and the index was refused before", true, other, time.Time{}},
	} {
		result := Result{Now: now, Rejected: test.rejected, IndexInfoHash: [20]byte{1}, freezesAsked: now.Add(time.Second)}
		if got := completedCheck(result, test.err, [20]byte{1}); !got.Equal(test.want) {
			t.Errorf("%s: got %v, want %v", test.name, got, test.want)
		}
		if got := completedCheck(result, test.err, [20]byte{2}); !got.IsZero() {
			t.Errorf("%s, then another index from a peer: got %v", test.name, got)
		}
		// A freeze slot that last answered an hour ago holds the time back, and one
		// that never answered leaves none.
		result.freezesAsked = now.Add(-time.Hour)
		if got := completedCheck(result, test.err, [20]byte{1}); !test.want.IsZero() && !got.Equal(now.Add(-time.Hour)) || test.want.IsZero() && !got.IsZero() {
			t.Errorf("%s, with an old answer: got %v", test.name, got)
		}
		result.freezesAsked = time.Time{}
		if got := completedCheck(result, test.err, [20]byte{1}); !got.IsZero() {
			t.Errorf("%s, with a freeze slot that gave no answer: got %v", test.name, got)
		}
	}
}

// TestFollowAppliesADelete is the whole path: the loop reads a signed delete
// from the feed, and only a completed check 30 days later erases the dataset.
func TestFollowAppliesADelete(t *testing.T) {
	f := newOrderFixture(t, 2)
	k := f.keys
	id, relisted := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	k.follow.opts.Hold = &HoldOptions{Budget: 1_000_000}
	source := k.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.root, Port: 43009, IP: "127.0.0.9"})
	for _, dataset := range f.datasets {
		_, err := source.Seed(context.Background(), filepath.Join(f.root, dataset.Name), holdPiece)
		f.check(err)
	}
	events := make(chan Event, 1000)
	goOn := make(chan struct{})
	k.follow.opts.OnEvent = func(event Event) {
		events <- event
		if event.Kind == EventDatasetErased {
			<-goOn
		}
	}
	// next returns the kinds reported up to and including kind.
	next := func(kind EventKind) []EventKind {
		t.Helper()
		var kinds []EventKind
		for {
			select {
			case event := <-events:
				if kinds = append(kinds, event.Kind); event.Kind == kind {
					return kinds
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("no %s event after %v", kind, kinds)
			}
		}
	}

	k.publish(k.versionDir(1), k.log(t, f.entries), 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = k.follow.Run(ctx)
	}()
	release := sync.OnceFunc(func() { close(goOn) })
	defer func() {
		cancel()
		release()
		<-done
	}()
	next(EventDatasetCompleted)
	next(EventDatasetCompleted)

	advance := func(d time.Duration) {
		t.Helper()
		k.clock.waitPending(t, DefaultCheckInterval)
		k.clock.Advance(d)
	}
	f.delete(id)
	f.delete(relisted)
	copyTree(t, k.versionDir(1), k.versionDir(2))
	k.publish(k.versionDir(2), k.log(t, f.entries[:2], f.entries[2:]), 2)
	advance(DefaultCheckInterval)
	next(EventDatasetQuarantined)
	next(EventHoldSummary)

	k.dht.SetFault(errors.New("the DHT is out of reach"))
	advance(31 * day)
	if kinds := next(EventHoldSummary); slices.Contains(kinds, EventDatasetErased) {
		t.Fatalf("a check that did not complete ended the quarantine: %v", kinds)
	}
	quarantine, err := k.store.QuarantineDir(id)
	f.check(err)
	if _, err := os.Stat(quarantine); err != nil {
		t.Fatal(err)
	}
	k.dht.SetFault(nil)
	advance(DefaultCheckInterval)
	next(EventDatasetErased)
	if _, err := os.Stat(quarantine); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the dataset is still in quarantine: %v", err)
	}

	// The hold step is between the two erases when an index arrives that lists
	// the second dataset again. It must see that in time.
	f.list(f.datasets[1])
	copyTree(t, k.versionDir(2), k.versionDir(3))
	k.publish(k.versionDir(3), k.log(t, f.entries[:2], f.entries[2:4], f.entries[4:]), 3)
	_, err = k.follow.CheckOnce(ctx)
	release()
	f.check(err)
	if kinds := next(EventHoldSummary); slices.Contains(kinds, EventDatasetErased) {
		t.Fatal("a dataset was erased although a newer index lists it again")
	}
	advance(DefaultCheckInterval)
	next(EventDatasetRestored)
}

func TestOutdated(t *testing.T) {
	o := newOrderFixture(t, 1)
	f := o.keys
	f.publish(f.versionDir(1), f.log(t, o.entries), 1)
	result, err := f.follow.CheckOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checks := result.check
	held, _ := f.follow.CurrentIndex()
	if f.follow.outdated(held, checks, &recordMessages{}) {
		t.Error("the held index is outdated by itself")
	}
	if !f.follow.outdated(held, checks, &recordMessages{candidate: &feed.Record{}}) {
		t.Error("a newer record from a peer does not count")
	}
	// A record that arrives while a feed check holds the index back counts. The
	// pause only gives a wrong order of the two reads time to show.
	messages := &recordMessages{}
	outdated := make(chan bool)
	f.follow.mu.Lock()
	go func() { outdated <- f.follow.outdated(held, checks, messages) }()
	time.Sleep(20 * time.Millisecond)
	messages.mu.Lock()
	messages.candidate = &feed.Record{}
	messages.mu.Unlock()
	f.follow.mu.Unlock()
	if !<-outdated {
		t.Error("a record that arrived during the read does not count")
	}
	// So does a later check that failed: it may have found a newer index in the
	// DHT that it could not fetch.
	f.dht.SetFault(errors.New("the DHT is out of reach"))
	if _, err := f.follow.CheckOnce(context.Background()); err == nil {
		t.Fatal("the check did not fail")
	}
	if !f.follow.outdated(held, checks, &recordMessages{}) {
		t.Error("a later check does not count")
	}
	checks = f.follow.checks
	held.Log.Head = "older"
	if !f.follow.outdated(held, checks, &recordMessages{}) {
		t.Error("a newer held index does not count")
	}
}

// A dataset that was refused gets a new piece check when it is restored, and one
// restored during a piece check does not wait for the next feed check.
func TestARestoredDatasetIsCheckedAnew(t *testing.T) {
	f := newOrderFixture(t, 2)
	refused, other := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	deleted := f.delete(refused)
	v.apply(f)
	v.restart()
	v.holder.refused[refused] = true
	v.holder.check(context.Background(), f.held(f.clock.Now()))
	if !v.holder.checking {
		t.Fatal("the other dataset is not being opened")
	}
	f.void(deleted)
	v.apply(f)
	v.wantHeld(refused, other)
}

// A deleted dataset whose erase had to be skipped waits for the next completed
// check. A download that ends in between must not erase it on the old one.
func TestAnEraseIsNotMadeUpForBetweenChecks(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.delete(id)
	v.apply(f)
	f.clock.Advance(30 * day)

	// For one check quarantine/ cannot be read. Nothing is downloaded either,
	// because a dataset in there would look absent.
	quarantine, aside := filepath.Join(v.dir, "quarantine"), filepath.Join(v.dir, "aside")
	f.check(os.Rename(quarantine, aside))
	f.check(os.WriteFile(quarantine, nil, 0o600))
	added := f.add("data")
	f.list(added)
	v.apply(f)
	if len(v.client.fetched) != 1 {
		t.Errorf("fetched %v without knowing what is in quarantine", v.client.fetched)
	}
	f.check(os.Remove(quarantine))
	f.check(os.Rename(aside, quarantine))

	v.holder.replan(context.Background())
	v.settle()
	v.wantHeld(added.DatasetID)
	v.wantQuarantined(id)
	v.apply(f)
	if v.onDisk(id) {
		t.Error("the next completed check did not erase it")
	}
}

// Another folder in the way stops a move, but neither the end of the quarantine
// nor the piece check after a restore.
func TestAFolderInTheWayOfAMove(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	deleted := f.delete(id)
	v.apply(f)
	f.check(os.Mkdir(filepath.Join(v.dir, id), 0o700))
	f.check(f.source.StopSeeding(datasetInfoHash(id))) // or the folder in the way would be repaired
	f.void(deleted)
	v.apply(f)
	wantReason(t, v.reasons(EventHoldProblem), id, "still in quarantine")
	v.wantQuarantined(id)

	f.delete(id)
	v.restart()
	v.apply(f)
	wantReason(t, v.reasons(EventHoldProblem), id, "not moved to quarantine")
	f.clock.Advance(30*day - time.Second)
	v.apply(f)
	v.wantQuarantined(id)
	f.clock.Advance(time.Second)
	v.apply(f)
	if v.onDisk(id) {
		t.Error("a copy is still on disk after 30 days")
	}
}

// A quarantine copy beside a good active copy, as a volunteer's own restore can
// leave, does not keep the active one from being seeded.
func TestACopyInQuarantineBesideTheActiveOne(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	v.stop()
	copyTree(t, filepath.Join(v.dir, id), filepath.Join(v.dir, "quarantine", id))
	v.start()
	v.apply(f)
	// Nothing is moved, or forgotten, while the dataset folders cannot be listed.
	f.check(v.holder.stopSeeding(id))
	emit := v.holder.emit
	v.holder.emit = func(Event) {}
	v.holder.log = f.held(f.clock.Now())
	f.check(os.Chmod(v.dir, 0o300))
	_ = v.holder.applyOrders(context.Background(), false)
	f.check(os.Chmod(v.dir, 0o700))
	v.holder.emit = emit
	v.apply(f)
	dir, err := v.store.DatasetDir(id)
	f.check(err)
	if err := v.client.StopSeedingFrom(datasetInfoHash(id), dir); err != nil {
		t.Errorf("the active copy is not seeded: %v", err)
	}
	wantReason(t, v.reasons(EventHoldProblem), id, "still in quarantine")
}

// A file in the place of the dataset folder blocks a restore, and a download that
// could only fail is not started.
func TestAFileInTheWayOfARestore(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	deleted := f.delete(id)
	v.apply(f)
	file := filepath.Join(v.dir, id)
	f.check(os.WriteFile(file, nil, 0o600))
	f.void(deleted)
	v.apply(f)
	v.wantQuarantined(id)
	wantReason(t, v.reasons(EventHoldProblem), id, "still in quarantine")
	if started := v.count(EventDatasetStarted); started != 1 {
		t.Errorf("%d downloads started, want only the first one", started)
	}
	f.check(os.Remove(file))
	v.apply(f)
	v.wantHeld(id)
}

// With a link in the place of quarantine/ a copy looks erased. No erase is
// reported then.
func TestNoEraseBehindALinkedQuarantineFolder(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.delete(id)
	v.apply(f)
	folder := filepath.Join(v.dir, "quarantine")
	f.check(os.Rename(folder, filepath.Join(v.dir, "aside")))
	f.check(os.Symlink(t.TempDir(), folder))
	f.check(os.MkdirAll(filepath.Join(v.dir, "partial", id), 0o700))
	f.clock.Advance(30 * day)
	v.apply(f)
	wantReason(t, v.reasons(EventHoldProblem), id, "erase after quarantine")
	if v.count(EventDatasetErased) != 0 {
		t.Error("an erase was reported")
	}
}

// The volunteer's own drop does not wait for the end of the quarantine.
func TestADropErasesFromQuarantine(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.delete(id)
	v.apply(f)
	f.check(v.store.RecordDrop(id, f.clock.Now()))
	v.holder.applyDrops(context.Background())
	if v.onDisk(id) {
		t.Error("the dropped dataset is still on disk")
	}
	f.clock.Advance(30 * day)
	v.apply(f)
	if v.count(EventDatasetErased) != 1 {
		t.Errorf("%d erases reported, want the drop only", v.count(EventDatasetErased))
	}
}

// The volunteer's own drop wins over an entry that lists the dataset again.
func TestADroppedDatasetStaysInQuarantine(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.delete(id)
	v.apply(f)
	f.check(v.store.RecordDrop(id, f.clock.Now()))
	f.list(f.datasets[0])
	v.apply(f)
	v.wantHeld()
	v.wantQuarantined(id)
	// Without the drop list the client cannot know, so it stays too.
	f.check(os.Remove(filepath.Join(v.dir, "drops")))
	v.apply(f)
	v.wantHeld()
	v.wantQuarantined(id)
}

// A quarantine copy replaced by a link is reported, both when it should come back
// and when it should be erased, and no second copy is fetched.
func TestALinkedQuarantineCopyIsReported(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	deleted := f.delete(id)
	v.apply(f)
	held, moved := filepath.Join(v.dir, "quarantine", id), filepath.Join(t.TempDir(), "moved")
	f.check(os.Rename(held, moved))
	f.check(os.Symlink(moved, held))
	f.void(deleted)
	v.apply(f)
	v.wantHeld()
	wantReason(t, v.reasons(EventHoldProblem), id, "still in quarantine")
	// A crash just after a move must not find the old record.
	state, err := v.store.LoadState()
	f.check(err)
	if record, ok := state.Dataset(id); ok {
		t.Errorf("the state file still vouches for the dataset: %+v", record)
	}
	f.delete(id)
	v.apply(f)
	f.clock.Advance(30 * day)
	v.apply(f)
	wantReason(t, v.reasons(EventHoldProblem), id, "erase after quarantine")
	if _, err := os.Stat(filepath.Join(moved, "manifest")); err != nil {
		t.Errorf("the link's target was touched: %v", err)
	}
}
