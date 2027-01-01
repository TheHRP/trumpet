package follow

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// absentCutoff is an entry hash that is in no log here.
const absentCutoff = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaq"

// freezeAfter is a freeze by the first signers trustees. A cutoff that is "" leaves
// its key out.
func (f *fixture) freezeAfter(feedAfter, operatorAfter string, signers int) keys.Statement {
	f.t.Helper()
	var feedKey, operator ed25519.PublicKey
	if feedAfter != "" {
		feedKey = f.feedKey.PublicKey()
	}
	if operatorAfter != "" {
		operator = f.operator.PublicKey()
	}
	statement, err := keys.NewFreezeStatement(f.root.StatementID(), 2, f.statement.StatementID(), feedKey, feedAfter, operator, operatorAfter)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, trustee := range f.trustees[:signers] {
		statement = statement.AddSignature(trustee)
	}
	return statement
}

// putFreeze puts a freeze into the DHT under each of its signers.
func (f *fixture) putFreeze(freeze keys.Statement) {
	f.t.Helper()
	for i, trustee := range f.trustees[:len(freeze.Signatures)] {
		f.putStatement(f.t, signedItem(f.t, freeze, trustee, int64(i+1)))
	}
}

func (f *orderFixture) freeze(feedAfter, operatorAfter string, signers int) {
	f.t.Helper()
	f.statements = append(f.statements, f.keys.freezeAfter(feedAfter, operatorAfter, signers))
}

func (v *volunteer) wantNothingErased() {
	v.f.t.Helper()
	if got := v.reasons(EventDatasetErased); len(got) != 0 {
		v.f.t.Errorf("erased: %v", got)
	}
}

func TestAFreezeUndoesALaterDelete(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	cutoff := f.head()
	f.delete(id)
	v.apply(f)
	v.wantQuarantined(id)

	// Two of five trustees are too few.
	f.freeze("", cutoff, 2)
	f.clock.Advance(10 * day)
	v.apply(f)
	v.wantQuarantined(id)

	f.freeze("", cutoff, 3)
	f.source.Close()
	v.client.fetched, v.client.hashed = nil, nil
	v.apply(f)
	v.wantHeld(id)
	if len(v.client.fetched) != 0 || !slices.Equal(v.client.hashed, []string{id}) {
		t.Errorf("fetched %v and hashed %v, want a piece check and no download", v.client.fetched, v.client.hashed)
	}
	f.clock.Advance(60 * day)
	v.apply(f)
	v.wantHeld(id)
	v.wantNothingErased()
}

func TestADeleteBeforeTheCutoffKeepsItsQuarantine(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	cutoff := f.delete(id)
	v.apply(f)
	f.clock.Advance(20 * day)
	f.freeze("", cutoff, 3)
	v.apply(f)
	// The freeze neither shortens the wait nor starts it again.
	f.clock.Advance(10*day - time.Second)
	v.apply(f)
	v.wantQuarantined(id)
	v.wantNothingErased()
	f.clock.Advance(time.Second)
	v.apply(f)
	if v.onDisk(id) {
		t.Error("the dataset is still on disk after its 30 days")
	}
}

// ARCHITECTURE.md, "Threats and known weaknesses", three trustees collude: "A false
// freeze blocks takedowns but erases nothing".
func TestAFalseFreezeBlocksTakedownsAndErasesNothing(t *testing.T) {
	f := newOrderFixture(t, 3)
	ids := idsOf(f.datasets)
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	// It freezes the honest operator key, and the feed key, from the last add on.
	f.freeze(f.head(), f.head(), 3)
	v.apply(f)
	f.delete(ids[0])
	f.void(f.entries[1].Hash())
	for range 3 {
		v.apply(f)
		f.clock.Advance(31 * day)
	}
	v.wantHeld(ids...)
	v.wantNothingErased()
	if v.count(EventDatasetQuarantined) != 0 {
		t.Errorf("a blocked takedown stopped a dataset: %v", v.reasons(EventDatasetQuarantined))
	}
}

func TestAFreezeOfTheFeedKeyStopsJunk(t *testing.T) {
	f := newOrderFixture(t, 2)
	honest := f.datasets[0].DatasetID
	// The second dataset is junk, and so is what comes later.
	cutoff, junk := f.entries[0].Hash(), f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	v.wantHeld(honest, junk)

	f.freeze(cutoff, "", 3)
	later := f.add("data")
	f.list(later)
	v.client.fetched = nil
	for range 3 {
		v.apply(f)
		f.clock.Advance(31 * day)
	}
	// The junk that is here is held and served, but not wanted. That is what lets an
	// eviction take it, and nothing else does.
	v.wantHeld(honest, junk)
	v.wantNothingErased()
	if len(v.client.fetched) != 0 || v.holder.wanted[junk] || v.holder.wanted[later.DatasetID] || !v.holder.wanted[honest] {
		t.Errorf("fetched %v, wanted %v", v.client.fetched, v.holder.wanted)
	}
	// After a restart it is served again.
	v.restart()
	v.apply(f)
	v.wantHeld(honest, junk)
}

// The operator takes junk down, and then the trustees freeze the key that listed
// it. The delete still counts, although nothing lists the dataset any more.
func TestADeleteOfJunkOutlivesTheFreeze(t *testing.T) {
	f := newOrderFixture(t, 2)
	cutoff, junk := f.entries[0].Hash(), f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.delete(junk)
	v.apply(f)
	f.freeze(cutoff, "", 3)
	v.apply(f)
	v.wantQuarantined(junk)
	f.clock.Advance(30*day - time.Second)
	v.apply(f)
	v.wantQuarantined(junk)
	f.clock.Advance(time.Second)
	v.apply(f)
	if v.onDisk(junk) {
		t.Error("the deleted junk is still on disk after its 30 days")
	}
}

func TestAFreezeStopsADownloadOfJunk(t *testing.T) {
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
	before, err := v.store.DiskUsage()
	f.check(err)
	f.freeze(f.keys.root.StatementID(), "", 3)
	v.events = nil
	v.apply(f) // returns only because the download ended
	after, err := v.store.DiskUsage()
	f.check(err)
	if after.Partials[id] == 0 || after.Partials[id] != before.Partials[id] {
		t.Errorf("the partial download went from %d to %d bytes", before.Partials[id], after.Partials[id])
	}
	if len(v.holder.active) != 0 || v.count(EventDatasetStalled) != 0 {
		t.Errorf("active %v, events %+v", v.holder.active, v.events)
	}
	v.wantNothingErased()
}

// A retired replacement that is still staged is given up and erased. A frozen one
// is not: a freeze erases nothing.
func TestAFreezeKeepsAStagedReplacement(t *testing.T) {
	t.Parallel()
	frozen := func(v *volunteer, f *holdFixture, id string) {
		f.datasets[slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == id })].Status = index.StatusRetired
		v.holder.check(context.Background(), heldLog{datasets: f.datasets, frozen: map[string]bool{id: true}, checked: f.clock.Now(), outdated: func() bool { return false }, maybeOutdated: func() bool { return false }})
		v.settle()
	}
	t.Run("partial", func(t *testing.T) {
		f := newHoldFixture(t, 14)
		f.peers(6)
		v, _ := f.full(evictionBudget)
		better := f.better(holdSize)
		v.client.cut = 3
		v.follow(f.datasets)
		v.client.cut = 0
		frozen(v, f, better.DatasetID)
		if partials, err := v.store.PartialDatasets(); err != nil || !slices.Equal(partials, []string{better.DatasetID}) || v.holder.state.Replacement("feed") != "" {
			t.Errorf("partial downloads = %v, %v; staged %q", partials, err, v.holder.state.Replacement("feed"))
		}
	})
	t.Run("complete", func(t *testing.T) {
		f, v, _, better := stagedReplacement(t)
		frozen(v, f, better.DatasetID)
		if !slices.Contains(v.folders(), better.DatasetID) || v.holder.state.Replacement("feed") != "" {
			t.Errorf("on disk %v, staged %q", v.folders(), v.holder.state.Replacement("feed"))
		}
		v.wantNothingErased()
	})
	// The keys changed while the hold step worked on a log in which it is retired.
	t.Run("new keys", func(t *testing.T) {
		f, v, _, better := stagedReplacement(t)
		f.datasets[slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == better.DatasetID })].Status = index.StatusRetired
		no := func() bool { return false }
		v.holder.check(context.Background(), heldLog{datasets: f.datasets, checked: f.clock.Now(), outdated: no, maybeOutdated: no, rekeyed: func() bool { return true }})
		v.settle()
		if !slices.Contains(v.folders(), better.DatasetID) || v.holder.state.Replacement("feed") != better.DatasetID {
			t.Errorf("on disk %v, staged %q", v.folders(), v.holder.state.Replacement("feed"))
		}
		v.wantNothingErased()
	})
}

func TestAMissingCutoffPausesTheQuarantine(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.delete(id)
	v.apply(f)
	f.freeze("", absentCutoff, 3)
	for range 3 {
		f.clock.Advance(40 * day)
		v.apply(f)
		v.wantQuarantined(id)
	}
	v.wantNothingErased()
}

// A follower that holds two adds and reads a delete. The freezes below are put into
// the DHT by hand.
func newFreezeFixture(t *testing.T) (f *fixture, entries []index.Entry, deleted index.Entry) {
	t.Helper()
	f = newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	second := f.entry(first.Hash(), 2)
	deleted, err := index.NewDelete(second.Hash(), first.DatasetID, f.operator)
	if err != nil {
		t.Fatal(err)
	}
	return f, []index.Entry{first, second}, deleted
}

func statusOf(t *testing.T, follower *Follower, id string) index.DatasetStatus {
	t.Helper()
	held, ok := follower.CurrentIndex()
	if !ok || !held.Log.OK() {
		t.Fatalf("held = %v, %v", ok, held.Log.Err)
	}
	dataset, _ := held.Log.State().Dataset(id)
	return dataset.Status
}

// The freeze and the entries it covers give the same state in either order, in one
// check or two, and after a restart without the DHT.
func TestAFreezeInAnyOrder(t *testing.T) {
	for _, order := range []string{"freeze first", "delete first", "both at once"} {
		t.Run(order, func(t *testing.T) {
			f, entries, deleted := newFreezeFixture(t)
			id := entries[0].DatasetID
			freeze := f.freezeAfter("", entries[1].Hash(), 3)
			f.publish(f.versionDir(1), f.log(t, entries), 1)
			mustCheck(t, f.follow)
			publishDelete := func() {
				copyTree(t, f.versionDir(1), f.versionDir(2))
				f.publish(f.versionDir(2), f.log(t, entries, []index.Entry{deleted}), 2)
			}
			if order != "delete first" {
				f.putFreeze(freeze)
			} else {
				publishDelete()
			}
			if order != "both at once" {
				mustCheck(t, f.follow)
			}
			if order == "delete first" {
				if got := statusOf(t, f.follow, id); got != index.StatusDeleted {
					t.Fatalf("before the freeze the dataset is %q", got)
				}
				f.putFreeze(freeze)
			} else {
				publishDelete()
			}
			mustCheck(t, f.follow)
			check := func(name string, follower *Follower) {
				t.Helper()
				held, _ := follower.CurrentIndex()
				if got := statusOf(t, follower, id); got != index.StatusListed || len(held.Log.Entries) != 3 || !held.Log.EntryInfo[2].Frozen || len(held.IgnoredEntries) != 1 {
					t.Fatalf("%s: the dataset is %q, %d entries, ignored %v", name, got, len(held.Log.Entries), held.IgnoredEntries)
				}
			}
			check("running", f.follow)
			f.dht.SetFault(errors.New("the DHT is out of reach"))
			follower, _ := f.restart(t)
			if _, ok := follower.LoadHeld(context.Background()); !ok {
				t.Fatal("no index is held after the restart")
			}
			check("restarted", follower)
		})
	}
}

func TestAFreezeIsReportedOnce(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	var reports []FreezeReport
	f.follow.opts.OnEvent = func(event Event) {
		if event.Kind == EventFreezeApplied {
			reports = append(reports, event.Freeze)
		}
	}
	f.publish(f.versionDir(1), f.log(t, append(entries, deleted)), 1)
	mustCheck(t, f.follow)
	f.putFreeze(f.freezeAfter("", entries[1].Hash(), 2))
	mustCheck(t, f.follow)
	if len(reports) != 0 {
		t.Fatalf("a freeze with two signatures was reported: %+v", reports)
	}
	freeze := f.freezeAfter("", entries[1].Hash(), 3)
	f.putStatement(t, signedItem(t, freeze, f.trustees[2], 1))
	mustCheck(t, f.follow)
	mustCheck(t, f.follow)
	if len(reports) != 1 {
		t.Fatalf("%d reports, want 1", len(reports))
	}
	got := reports[0]
	want := StatusChange{DatasetID: entries[0].DatasetID, Name: entries[0].Name, Before: index.StatusDeleted, After: index.StatusListed}
	if len(got.Keys) != 1 || !got.Keys[0].Operator || got.Keys[0].After != entries[1].Hash() || got.Ignored != 1 || got.CutoffMissing || !slices.Equal(got.Changed, []StatusChange{want}) {
		t.Fatalf("report = %+v", got)
	}
}

// The first freeze takes away the add of a dataset whose delete still counts, and the
// second one that delete.
func TestAFreezeThatUndoesADeleteOfJunkIsReported(t *testing.T) {
	f, entries, _ := newFreezeFixture(t)
	junk := entries[1]
	deleted, err := index.NewDelete(junk.Hash(), junk.DatasetID, f.operator)
	if err != nil {
		t.Fatal(err)
	}
	var changed [][]StatusChange
	f.follow.opts.OnEvent = func(event Event) {
		if event.Kind == EventFreezeApplied {
			changed = append(changed, event.Freeze.Changed)
		}
	}
	f.publish(f.versionDir(1), f.log(t, append(entries, deleted)), 1)
	mustCheck(t, f.follow)
	f.putFreeze(f.freezeAfter(entries[0].Hash(), "", 3))
	mustCheck(t, f.follow)
	second := f.freezeAfter("", junk.Hash(), 3)
	for _, trustee := range f.trustees[:3] {
		f.putStatement(t, signedItem(t, second, trustee, 9))
	}
	mustCheck(t, f.follow)
	want := StatusChange{DatasetID: junk.DatasetID, Name: junk.Name, Before: index.StatusDeleted}
	if len(changed) != 2 || len(changed[0]) != 0 || !slices.Equal(changed[1], []StatusChange{want}) {
		t.Fatalf("changes = %+v", changed)
	}
}

// The held index lacks the freeze. Fetched again after damage, it is still read with it.
func TestARepairedIndexKeepsTheFreeze(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, append(entries, deleted)), 1)
	mustCheck(t, f.follow)
	f.putFreeze(f.freezeAfter("", entries[1].Hash(), 3))
	mustCheck(t, f.follow)
	damageFile(t, filepath.Join(f.currentDir(t), "segments", "000001"))
	f.clock.Advance(SelfCheckCycle)
	repaired := false
	f.follow.opts.OnEvent = func(event Event) { repaired = repaired || event.Kind == EventIndexRepaired }
	mustCheck(t, f.follow)
	if got := statusOf(t, f.follow, entries[0].DatasetID); !repaired || got != index.StatusListed {
		t.Fatalf("repaired = %v, and the dataset is %q", repaired, got)
	}
}

// After a freeze of the feed key no record counts. The client keeps what it holds,
// its checks still complete, and a new feed key ends the pause.
func TestAFreezeOfTheFeedKeyEndsItsRecords(t *testing.T) {
	f, entries, _ := newFreezeFixture(t)
	infoHash := f.publish(f.versionDir(1), f.log(t, entries[:1]), 1)
	mustCheck(t, f.follow)
	freeze := f.freezeAfter(entries[0].Hash(), "", 3)
	f.putFreeze(freeze)
	// The thief publishes one more version.
	copyTree(t, f.versionDir(1), f.versionDir(2))
	f.publish(f.versionDir(2), f.log(t, entries[:1], entries[1:]), 2)
	f.dht.LoseAll()
	f.putBootstrap(context.Background())
	f.putFreeze(freeze)
	follower, client := f.restart(t)
	f.clock.Advance(RepublishInterval)
	result := mustCheck(t, follower)
	requireHeld(t, follower, infoHash)
	if got := completedCheck(result, nil, infoHash); !got.Equal(result.Now) {
		t.Errorf("the check completed at %v, want %v", got, result.Now)
	}
	if follower.keySet.HasFeedKey() || follower.usableRecord() != nil {
		t.Error("the frozen feed key is still in use")
	}
	recordSalt := string(feed.RecordSalt(f.address.RootHash))
	client.set(func(c *loopClient) {
		for slot := range c.puts {
			if strings.Contains(slot, recordSalt) {
				t.Error("the record under the frozen key was put again")
			}
		}
	})
	if _, _, _, err := f.dht.GetMutable(context.Background(), [32]byte(f.feedKey.PublicKey()), feed.RecordSalt(f.address.RootHash)); !errors.Is(err, swarm.ErrNotFound) {
		t.Errorf("the record under the frozen key is in the DHT again: %v", err)
	}

	newKey, rotation := f.putRotation(entries[0].Hash())
	copyTree(t, f.versionDir(1), f.versionDir(3))
	next, err := index.NewAdd(entries[0].Hash(), entries[1].DatasetID, entries[1].Name, entries[1].Size, entries[1].Collection, entries[1].Weight, newKey)
	if err != nil {
		t.Fatal(err)
	}
	renewed := f.publishIndex(f.versionDir(3), []keys.Statement{f.statement, freeze, rotation}, f.log(t, entries[:1], []index.Entry{next}), 1, newKey)
	mustCheck(t, follower)
	requireHeld(t, follower, renewed)
	if got := statusOf(t, follower, next.DatasetID); got != index.StatusListed {
		t.Errorf("the dataset by the new feed key is %q", got)
	}
}

// A thief with the operator key names their own feed key and publishes under it.
// The freeze takes both back, on a client that followed the thief and after a
// restart.
func TestAFreezeTakesBackAStolenFeedKeyStatement(t *testing.T) {
	f, entries, _ := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, entries[:1]), 1)
	mustCheck(t, f.follow)
	thief, rotation := f.putRotation(entries[0].Hash())
	junk, err := index.NewAdd(entries[0].Hash(), entries[1].DatasetID, "data-000009", 4096, "data", 1, thief)
	if err != nil {
		t.Fatal(err)
	}
	copyTree(t, f.versionDir(1), f.versionDir(2))
	held := f.publishIndex(f.versionDir(2), []keys.Statement{f.statement, rotation}, f.log(t, entries[:1], []index.Entry{junk}), 1, thief)
	mustCheck(t, f.follow)
	requireHeld(t, f.follow, held)
	if got := statusOf(t, f.follow, junk.DatasetID); got != index.StatusListed {
		t.Fatalf("the thief's dataset is %q before the freeze", got)
	}

	f.putFreeze(f.freezeAfter("", entries[0].Hash(), 3))
	check := func(follower *Follower) {
		t.Helper()
		// The record under the first feed key names an index that does not extend the
		// held one, so it is refused, and what is held stays.
		if _, err := follower.CheckOnce(context.Background()); err != nil && !errors.Is(err, ErrCandidateRejected) {
			t.Fatal(err)
		}
		requireHeld(t, follower, held)
		if !slices.Equal(follower.keySet.FeedKey, f.feedKey.PublicKey()) {
			t.Fatalf("the feed key is %s, want the first one", follower.keySet.FeedKeyStatus())
		}
		if first, second := statusOf(t, follower, entries[0].DatasetID), statusOf(t, follower, junk.DatasetID); first != index.StatusListed || second != "" {
			t.Fatalf("the datasets are %q and %q, want listed and not listed", first, second)
		}
		// A copy of the thief's dataset is still managed.
		current, _ := follower.CurrentIndex()
		if log, ok := newHeldLog(current.Log, time.Time{}); !ok || !log.frozen[junk.DatasetID] {
			t.Fatal("the hold step does not know the thief's dataset")
		}
	}
	check(f.follow)
	follower, _ := f.restart(t)
	check(follower)
}

// An index can lack a freeze that the client holds, and can carry one that it has
// not seen. The freeze counts either way.
func TestAFreezeAndTheIndexThatCarriesIt(t *testing.T) {
	t.Run("lacks it", func(t *testing.T) {
		f, entries, deleted := newFreezeFixture(t)
		f.putFreeze(f.freezeAfter("", entries[1].Hash(), 3))
		f.publish(f.versionDir(1), f.log(t, append(entries, deleted)), 1)
		mustCheck(t, f.follow)
		if got := statusOf(t, f.follow, entries[0].DatasetID); got != index.StatusListed {
			t.Errorf("the dataset is %q", got)
		}
	})
	t.Run("carries it", func(t *testing.T) {
		f, entries, deleted := newFreezeFixture(t)
		freeze := f.freezeAfter("", entries[1].Hash(), 3)
		f.publishIndex(f.versionDir(1), []keys.Statement{f.statement, freeze}, f.log(t, append(entries, deleted)), 1, f.feedKey)
		mustCheck(t, f.follow)
		if got := statusOf(t, f.follow, entries[0].DatasetID); got != index.StatusListed {
			t.Errorf("the dataset is %q", got)
		}
	})
	t.Run("carries one of its own feed key", func(t *testing.T) {
		f, entries, _ := newFreezeFixture(t)
		held := f.publish(f.versionDir(1), f.log(t, entries[:1]), 1)
		mustCheck(t, f.follow)
		copyTree(t, f.versionDir(1), f.versionDir(2))
		freeze := f.freezeAfter(entries[0].Hash(), "", 3)
		f.publishIndex(f.versionDir(2), []keys.Statement{f.statement, freeze}, f.log(t, entries[:1], entries[1:]), 2, f.feedKey)
		if _, err := f.follow.CheckOnce(context.Background()); !errors.Is(err, ErrCandidateRejected) {
			t.Fatalf("CheckOnce = %v, want the index refused", err)
		}
		requireHeld(t, f.follow, held)
		if f.follow.keySet.HasFeedKey() || len(f.follow.keySet.Freezes) != 1 {
			t.Error("the freeze in the refused index does not count")
		}
		mustCheck(t, f.follow)
	})
}

// With an unknown cutoff, what was held before the freeze keeps its effect and what
// comes after it has none.
func TestAMissingCutoffIgnoresOnlyNewEntries(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, append(slices.Clone(entries), deleted)), 1)
	mustCheck(t, f.follow)
	f.clock.Advance(time.Hour)
	f.putFreeze(f.freezeAfter("", absentCutoff, 3))
	mustCheck(t, f.follow)
	f.clock.Advance(time.Hour)
	later, err := index.NewDelete(deleted.Hash(), entries[1].DatasetID, f.operator)
	if err != nil {
		t.Fatal(err)
	}
	copyTree(t, f.versionDir(1), f.versionDir(2))
	f.publish(f.versionDir(2), f.log(t, append(slices.Clone(entries), deleted), []index.Entry{later}), 2)
	mustCheck(t, f.follow)
	check := func(follower *Follower) {
		t.Helper()
		if first, second := statusOf(t, follower, entries[0].DatasetID), statusOf(t, follower, entries[1].DatasetID); first != index.StatusDeleted || second != index.StatusListed {
			t.Errorf("the datasets are %q and %q, want deleted and listed", first, second)
		}
		held, _ := follower.CurrentIndex()
		if log, ok := newHeldLog(held.Log, f.clock.Now()); !ok || !log.paused[entries[0].DatasetID] {
			t.Error("the quarantine that rests on the frozen key is not paused")
		}
	}
	check(f.follow)
	follower, _ := f.restart(t)
	mustCheck(t, follower)
	check(follower)
}

// A freeze counts from its third signature. A delete that arrived between the second
// and the third had its effect by then, and keeps it.
func TestADeleteBeforeTheLastSignatureKeepsItsEffect(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, entries), 1)
	f.putFreeze(f.freezeAfter("", absentCutoff, 2))
	mustCheck(t, f.follow)
	f.clock.Advance(time.Hour)
	copyTree(t, f.versionDir(1), f.versionDir(2))
	f.publish(f.versionDir(2), f.log(t, entries, []index.Entry{deleted}), 2)
	mustCheck(t, f.follow)
	f.clock.Advance(time.Hour)
	f.putStatement(t, signedItem(t, f.freezeAfter("", absentCutoff, 3), f.trustees[2], 1))
	mustCheck(t, f.follow)
	if got := statusOf(t, f.follow, entries[0].DatasetID); len(f.follow.keySet.Freezes) != 1 || got != index.StatusDeleted {
		t.Fatalf("%d freezes, and the dataset is %q", len(f.follow.keySet.Freezes), got)
	}
}

// The freeze hangs from a key statement that only the refused index has.
func TestAFreezeInARefusedIndexBringsItsKeyStatement(t *testing.T) {
	f, entries, _ := newFreezeFixture(t)
	held := f.publish(f.versionDir(1), f.log(t, entries[:1]), 1)
	mustCheck(t, f.follow)
	next, second := f.rotation(entries[0].Hash())
	freeze, err := keys.NewFreezeStatement(f.root.StatementID(), 3, second.StatementID(), next.PublicKey(), entries[0].Hash(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, trustee := range f.trustees[:3] {
		freeze = freeze.AddSignature(trustee)
	}
	copyTree(t, f.versionDir(1), f.versionDir(2))
	f.publishIndex(f.versionDir(2), []keys.Statement{f.statement, second, freeze}, f.log(t, entries[:1]), 2, f.feedKey)
	if _, err := f.follow.CheckOnce(context.Background()); !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("CheckOnce = %v, want a refusal", err)
	}
	check := func(follower *Follower) {
		t.Helper()
		requireHeld(t, follower, held)
		if len(follower.keySet.Freezes) != 1 || follower.keySet.HasFeedKey() {
			t.Fatalf("%d freezes, feed key %s", len(follower.keySet.Freezes), follower.keySet.FeedKeyStatus())
		}
	}
	check(f.follow)
	follower, _ := f.restart(t)
	mustCheck(t, follower)
	check(follower)
}

// An index can lack the cut key statement that a held freeze hangs from. The freeze
// still counts for it.
func TestAnIndexWithoutTheStatementAFreezeHangsFrom(t *testing.T) {
	f, entries, _ := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, entries), 1)
	mustCheck(t, f.follow)
	_, second := f.rotation(entries[1].Hash())
	cuts := f.freezeAfter("", entries[1].Hash(), 3)
	feedKey, err := keys.NewFreezeStatement(f.root.StatementID(), 3, second.StatementID(), f.feedKey.PublicKey(), entries[0].Hash(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, trustee := range f.trustees[:3] {
		feedKey = feedKey.AddSignature(trustee)
	}
	if err := f.follow.acceptStatements(nil, []keys.Statement{second, cuts}, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	f.follow.resolveHeld()
	if err := f.follow.acceptStatements(nil, []keys.Statement{feedKey}, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	f.follow.resolveHeld()
	verification, err := index.VerifyDirectory(f.address, f.versionDir(1), f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.follow.shareFreezes(&verification); err != nil {
		t.Fatal(err)
	}
	if len(verification.KeySet.Freezes) != 2 || verification.KeySet.HasFeedKey() {
		t.Fatalf("%d freezes, feed key %s", len(verification.KeySet.Freezes), verification.KeySet.FeedKeyStatus())
	}
}

// After a start the held freeze goes to the hold step before the check goes on.
func TestAFreezeFoundAtTheStartEndsTheFirstCheck(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, append(entries, deleted)), 1)
	f.putFreeze(f.freezeAfter("", entries[1].Hash(), 3))
	mustCheck(t, f.follow)
	follower, _ := f.restart(t)
	follower.following = true
	if first, second := mustCheck(t, follower), mustCheck(t, follower); !first.again || second.again {
		t.Fatalf("again = %v, then %v", first.again, second.again)
	}
}

// A delete that waits for a cutoff starts its 30 days when the cutoff arrives and
// it first counts, however long that takes.
func TestADeleteHeldBackByAFreezeGetsItsFullQuarantine(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	last := f.entry(deleted.Hash(), 3)
	f.publish(f.versionDir(1), f.log(t, entries), 1)
	mustCheck(t, f.follow)
	f.putFreeze(f.freezeAfter("", last.Hash(), 3))
	mustCheck(t, f.follow)
	copyTree(t, f.versionDir(1), f.versionDir(2))
	f.publish(f.versionDir(2), f.log(t, entries, []index.Entry{deleted}), 2)
	f.clock.Advance(time.Hour)
	mustCheck(t, f.follow)
	follower, _ := f.restart(t)
	mustCheck(t, follower)
	if got := statusOf(t, follower, entries[0].DatasetID); got != index.StatusListed {
		t.Fatalf("the dataset is %q while nobody knows whether the delete counts", got)
	}

	f.clock.Advance(40 * day)
	copyTree(t, f.versionDir(2), f.versionDir(3))
	f.publish(f.versionDir(3), f.log(t, entries, []index.Entry{deleted}, []index.Entry{last}), 3)
	mustCheck(t, follower)
	if got := statusOf(t, follower, entries[0].DatasetID); got != index.StatusDeleted {
		t.Fatalf("the dataset is %q, but the delete is before the cutoff", got)
	}
	seen, _, err := f.store.LoadFirstSeenSnapshot(f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if at := seen[entryFirstSeenKey(deleted.Hash())]; !at.Equal(f.clock.Now()) {
		t.Fatalf("the 30 days run from %v, want from now, %v", at, f.clock.Now())
	}
}

// One trustee's freeze slot has an item that the trustee did not sign. The check
// goes on, but it cannot end a quarantine.
type forgingClient struct {
	swarm.FollowerClient
	key  [32]byte
	salt string
}

func (c forgingClient) GetMutable(ctx context.Context, key [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if key == c.key && string(salt) == c.salt {
		return []byte("1:x"), 1, [64]byte{1}, nil
	}
	return c.FollowerClient.GetMutable(ctx, key, salt)
}

func TestEveryFreezeSlotMustAnswer(t *testing.T) {
	f := newFixture(t)
	_, infoHash, _ := f.adoptOne(t)
	last := [32]byte(f.trustees[4].PublicKey())
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindFreeze)
	if err != nil {
		t.Fatal(err)
	}
	completed := func(client swarm.Client) (time.Time, time.Time) {
		t.Helper()
		f.clock.Advance(DefaultCheckInterval)
		f.follow.opts.Client = client
		result, err := f.follow.CheckOnce(context.Background())
		return completedCheck(result, err, infoHash), result.Now
	}
	good := f.follow.opts.Client
	if got, now := completed(good); !got.Equal(now) {
		t.Fatalf("an ordinary check completed at %v, want %v", got, now)
	}
	if got, _ := completed(deafClient{f.client, last}); !got.IsZero() {
		t.Errorf("a check without an answer completed at %v", got)
	}
	if got, _ := completed(forgingClient{f.client, last, string(salt)}); !got.IsZero() {
		t.Errorf("a check with a forged answer completed at %v", got)
	}
	// Junk that the trustee signed is an answer: that trustee has no freeze there.
	junk := feed.Item{Salt: salt, Sequence: 9, Value: []byte("1:x")}
	copy(junk.Key[:], last[:])
	copy(junk.Signature[:], f.trustees[4].Sign(swarm.SigningBytes(salt, 9, junk.Value)))
	if err := f.dht.PutMutable(context.Background(), junk.Key, salt, 9, junk.Value, junk.Signature); err != nil {
		t.Fatal(err)
	}
	if got, now := completed(good); !got.Equal(now) {
		t.Errorf("a check with signed junk completed at %v, want %v", got, now)
	}
	// The slot of a replaced trustee takes turns, so its answer can be older.
	_, now := completed(good)
	current, replaced := f.follow.keySet.TrusteeKeys, string(last[:])
	f.follow.keySet.TrusteeKeys = current[:4]
	f.follow.freezeAnswers[replaced] = now.Add(-time.Hour)
	if got := f.follow.freezesAsked(now); !got.Equal(now.Add(-time.Hour)) {
		t.Errorf("with an older answer of a replaced trustee the slots were asked since %v", got)
	}
	delete(f.follow.freezeAnswers, replaced)
	if got := f.follow.freezesAsked(now); !got.IsZero() {
		t.Errorf("without an answer of a replaced trustee the slots were asked since %v", got)
	}
	f.follow.keySet.TrusteeKeys = current
	// After a restart nothing has been asked yet.
	follower, _ := f.restart(t)
	if _, ok := follower.LoadHeld(context.Background()); !ok || !follower.freezesAsked(now).IsZero() {
		t.Error("a client that has asked no slot says that all of them answered")
	}
}

// The computer sleeps past day 30, and meanwhile the trustees freeze the key that
// signed the delete. The first check finds the freeze, and nothing is erased. The
// freeze takes effect in that same check.
func TestASleepingClientFindsTheFreezeInTime(t *testing.T) {
	f := newOrderFixture(t, 1)
	k := f.keys
	id := f.datasets[0].DatasetID
	k.follow.opts.Hold = &HoldOptions{Budget: 1_000_000}
	source := k.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.root, Port: 43009, IP: "127.0.0.9"})
	_, err := source.Seed(context.Background(), filepath.Join(f.root, f.datasets[0].Name), holdPiece)
	f.check(err)
	events := make(chan Event, 1000)
	k.follow.opts.OnEvent = func(event Event) { events <- event }
	next := func(kind EventKind) (kinds []EventKind) {
		t.Helper()
		for {
			select {
			case event := <-events:
				if event.Kind == EventDatasetErased {
					t.Fatalf("erased: %+v", event)
				}
				if kinds = append(kinds, event.Kind); event.Kind == kind {
					return kinds
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("no %s event after %v", kind, kinds)
			}
		}
	}
	cutoff := f.head()
	f.delete(id)
	k.publish(k.versionDir(1), k.log(t, f.entries[:1]), 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = k.follow.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	next(EventDatasetCompleted)
	copyTree(t, k.versionDir(1), k.versionDir(2))
	k.publish(k.versionDir(2), k.log(t, f.entries[:1], f.entries[1:]), 2)
	k.clock.waitPending(t, DefaultCheckInterval)
	k.clock.Advance(DefaultCheckInterval)
	next(EventDatasetQuarantined)

	k.putFreeze(k.freezeAfter("", cutoff, 3))
	k.clock.waitPending(t, DefaultCheckInterval)
	at := k.clock.Now().Add(40 * day)
	k.clock.Advance(40 * day)
	next(EventFreezeApplied)
	next(EventDatasetRestored)
	if !k.clock.Now().Equal(at) {
		t.Fatal("the clock moved on before the freeze took effect")
	}
	k.clock.waitPending(t, DefaultCheckInterval)
	k.clock.Advance(40 * day)
	next(EventHoldSummary)
	next(EventHoldSummary)
	if _, err := os.Stat(filepath.Join(k.store.Root(), id)); err != nil {
		t.Errorf("the dataset is not in its folder: %v", err)
	}
}

// A freeze from a peer counts at once, without the DHT and before the next check.
func TestAFreezeFromAPeerCountsAtOnce(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, append(slices.Clone(entries), deleted)), 1)
	a, b := f.startMember(t, "10.0.0.1"), f.startMember(t, "10.0.0.2")
	b.client.change(func(client *memberClient) { client.dhtErr = errors.New("DHT blocked") })
	at := b.clock.Now()
	f.putFreeze(f.freezeAfter("", entries[1].Hash(), 3))
	a.clock.Advance(DefaultCheckInterval)
	for _, m := range []*member{a, b} {
		eventually(t, "the delete is undone", func() bool { return statusOf(t, m.Follower, entries[0].DatasetID) == index.StatusListed })
	}
	if !b.clock.Now().Equal(at) {
		t.Fatal("B waited for its next check")
	}
}

// What was read before the freeze is still there to copy. A new client has no feed
// key to find an index with.
func TestOneShotUnderAFrozenFeedKey(t *testing.T) {
	f, entries, _ := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, entries), 1)
	mustCheck(t, f.follow)
	f.putFreeze(f.freezeAfter(entries[0].Hash(), "", 3))
	result, err := f.follow.OneShot(context.Background(), filepath.Join(t.TempDir(), "copy"))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Log.EntryInfo) != 2 || !result.Log.EntryInfo[0].OK() || !result.Log.EntryInfo[1].Frozen {
		t.Fatalf("statuses = %+v", result.Log.EntryInfo)
	}

	// A newer index that lacks a freeze of the operator key is read with it too.
	g, more, deleted := newFreezeFixture(t)
	g.publish(g.versionDir(1), g.log(t, more), 1)
	mustCheck(t, g.follow)
	copyTree(t, g.versionDir(1), g.versionDir(2))
	g.publish(g.versionDir(2), g.log(t, more, []index.Entry{deleted}), 2)
	g.putFreeze(g.freezeAfter("", more[1].Hash(), 3))
	if result, err = g.follow.OneShot(context.Background(), filepath.Join(t.TempDir(), "copy")); err != nil {
		t.Fatal(err)
	}
	if len(result.Log.EntryInfo) != 3 || !result.Log.EntryInfo[2].Frozen {
		t.Fatalf("statuses = %+v", result.Log.EntryInfo)
	}

	late, _, _ := f.newPeer(t, 43003)
	if _, err := late.OneShot(context.Background(), filepath.Join(t.TempDir(), "copy")); !errors.Is(err, feed.ErrFeedKeyFrozen) {
		t.Fatalf("OneShot = %v, want ErrFeedKeyFrozen", err)
	}
	if _, err := late.CheckOnce(context.Background()); !errors.Is(err, feed.ErrFeedKeyFrozen) {
		t.Fatalf("CheckOnce = %v, want ErrFeedKeyFrozen", err)
	}
}

// freezeFromTheRoot freezes the operator key from the root statement on, so it also
// cuts the statement that named the first feed key.
func (f *fixture) freezeFromTheRoot(after string) keys.Statement {
	f.t.Helper()
	freeze, err := keys.NewFreezeStatement(f.root.StatementID(), 1, f.root.StatementID(), nil, "", f.operator.PublicKey(), after)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, trustee := range f.trustees[:3] {
		freeze = freeze.AddSignature(trustee)
	}
	return freeze
}

// No feed key is left then. An index on disk, which lacks the freeze, must not bring
// one back: not in a one-shot copy, not in a check, and not when a fork is compared.
func TestAFreezeThatCutsTheFirstFeedKeyIsKept(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	infoHash := f.publish(f.versionDir(1), f.log(t, append(entries, deleted)), 1)
	mustCheck(t, f.follow)
	f.putFreeze(f.freezeFromTheRoot(entries[1].Hash()))
	nothingCounts := func(what string, log index.Log) {
		t.Helper()
		if len(log.EntryInfo) != 3 {
			t.Fatalf("%s: %d entries, want 3", what, len(log.EntryInfo))
		}
		for _, entry := range log.EntryInfo {
			if entry.OK() || !entry.Frozen {
				t.Errorf("%s: entry %d counts = %v, frozen = %v", what, entry.Position, entry.OK(), entry.Frozen)
			}
		}
	}
	follower, _ := f.restart(t)
	result, err := follower.OneShot(context.Background(), filepath.Join(t.TempDir(), "copy"))
	if err != nil {
		t.Fatal(err)
	}
	nothingCounts("one-shot copy", result.Log)

	result = mustCheck(t, follower)
	requireHeld(t, follower, infoHash)
	if got := completedCheck(result, nil, infoHash); !got.Equal(result.Now) {
		t.Errorf("the check completed at %v, want %v", got, result.Now)
	}
	held, _ := follower.CurrentIndex()
	nothingCounts("held index", held.Log)

	old, err := follower.readHeldFeed(f.address.String(), f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	nothingCounts("old feed of a fork", old.Log)

	// Without the DHT the stored freeze is enough.
	f.dht.SetFault(errors.New("the DHT is out of reach"))
	follower, _ = f.restart(t)
	if result, err = follower.OneShot(context.Background(), filepath.Join(t.TempDir(), "copy")); err != nil {
		t.Fatal(err)
	}
	nothingCounts("one-shot copy without the DHT", result.Log)
}

// A held feed whose key history forked is read with its freezes too.
func TestAForkedOldFeedIsReadWithItsFreeze(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, append(entries, deleted)), 1)
	mustCheck(t, f.follow)
	_, second := f.rotation(entries[0].Hash())
	rival, err := keys.NewFeedKeyStatement(f.root.StatementID(), 2, f.statement.StatementID(), f.trustees[0].PublicKey(), entries[1].Hash())
	if err != nil {
		t.Fatal(err)
	}
	freeze, err := keys.NewFreezeStatement(f.root.StatementID(), 3, second.StatementID(), nil, "", f.operator.PublicKey(), entries[1].Hash())
	if err != nil {
		t.Fatal(err)
	}
	for _, trustee := range f.trustees[:3] {
		freeze = freeze.AddSignature(trustee)
	}
	if err := f.follow.acceptStatements(nil, []keys.Statement{second, rival.AddSignature(f.operator), freeze}, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	old, err := f.follow.readHeldFeed(f.address.String(), f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if entry := old.Log.EntryInfo[2]; entry.OK() || !entry.Frozen {
		t.Fatalf("the frozen delete counts = %v, frozen = %v", entry.OK(), entry.Frozen)
	}
}

// The client follows two feeds. Feed B deletes a dataset that feed A lists only with
// an add by A's frozen feed key.
func TestAFrozenAddAndTheDeleteOfAnotherFeed(t *testing.T) {
	setup := func(t *testing.T) (f *orderFixture, v *volunteer, b *holder, junk index.Dataset, hold func(*Follower) heldLog) {
		f = newOrderFixture(t, 2) // the second add is the thief's
		v = f.volunteer(1, roomForAll)
		b = v.second(roomForAll)
		return f, v, b, f.datasets[1], func(follower *Follower) heldLog {
			t.Helper()
			held, ok := follower.CurrentIndex()
			if !ok {
				t.Fatal("no index is held")
			}
			follower.settle(&held)
			log, ok := newHeldLog(held.Log, f.clock.Now())
			if !ok {
				t.Fatal("the log is not authorized")
			}
			log.outdated = func() bool { return false }
			log.maybeOutdated = log.outdated
			return log
		}
	}
	checked := func(f *orderFixture, status index.DatasetStatus, dataset index.Dataset) heldLog {
		log := withStatus(status, dataset)
		log.checked = f.clock.Now()
		return log
	}

	t.Run("an add that never counted has no effect", func(t *testing.T) {
		f, v, b, junk, hold := setup(t)
		k := f.keys
		cutoff := f.entries[0].Hash()
		k.publish(k.versionDir(1), k.log(t, f.entries[:1]), 1)
		mustCheck(t, k.follow)
		k.clock.Advance(time.Hour)
		k.putFreeze(k.freezeAfter(cutoff, "", 3))
		mustCheck(t, k.follow)
		// In the same second, as when a new client gets both at once, the archive goes on from its head
		// with a new feed key, and the ignored add stays.
		next, second := k.putRotation(f.entries[1].Hash())
		copyTree(t, k.versionDir(1), k.versionDir(2))
		k.publishIndex(k.versionDir(2), []keys.Statement{k.statement, second}, k.log(t, f.entries[:1], f.entries[1:]), 1, next)
		mustCheck(t, k.follow)

		v.checkFeed(v.holder, withStatus(index.StatusListed))
		v.checkFeed(b, checked(f, index.StatusListed, junk))
		v.wantHeld(junk.DatasetID)
		deleted := checked(f, index.StatusDeleted, junk)
		v.checkFeed(b, deleted)
		v.wantQuarantined(junk.DatasetID)
		held, _ := k.follow.CurrentIndex()
		if entry := held.Log.EntryInfo[1]; !entry.Frozen {
			t.Fatal("feed A's index does not have the frozen add")
		}
		v.checkFeed(v.holder, hold(k.follow))
		if v.count(EventDatasetRestored) != 0 {
			t.Error("the frozen add brought the dataset back")
		}
		f.clock.Advance(30 * day)
		v.checkFeed(v.holder, hold(k.follow))
		v.checkFeed(b, checked(f, index.StatusDeleted, junk))
		if v.onDisk(junk.DatasetID) || v.count(EventDatasetRestored) != 0 {
			t.Errorf("feed B's delete did not end; events: %+v", v.events)
		}
	})

	// The add is in the held index before the statement that names its key arrives.
	t.Run("a copy of an add that began to count late stays", func(t *testing.T) {
		f, v, b, _, hold := setup(t)
		k := f.keys
		next, second := k.rotation(f.entries[0].Hash())
		junk := f.datasets[1]
		add, err := index.NewAdd(f.entries[0].Hash(), junk.DatasetID, junk.Name, junk.Size, junk.Collection, junk.Weight, next)
		if err != nil {
			t.Fatal(err)
		}
		k.publish(k.versionDir(1), k.log(t, f.entries[:1], []index.Entry{add}), 1)
		mustCheck(t, k.follow)
		v.checkFeed(b, withStatus(index.StatusListed))
		v.checkFeed(v.holder, hold(k.follow))
		v.wantHeld(f.datasets[0].DatasetID)
		k.clock.Advance(time.Hour)
		k.putRotation(f.entries[0].Hash())
		mustCheck(t, k.follow)
		v.checkFeed(v.holder, hold(k.follow))
		v.wantHeld(f.datasets[0].DatasetID, junk.DatasetID)
		deleted := checked(f, index.StatusDeleted, junk)
		v.sees(deleted, junk.DatasetID)
		v.checkFeed(b, deleted)
		f.clock.Advance(40 * day)
		k.clock.Advance(time.Hour)
		freeze, err := keys.NewFreezeStatement(k.root.StatementID(), 3, second.StatementID(), next.PublicKey(), f.entries[0].Hash(), nil, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, trustee := range k.trustees[:3] {
			freeze = freeze.AddSignature(trustee)
		}
		k.putFreeze(freeze)
		mustCheck(t, k.follow)
		v.checkFeed(v.holder, hold(k.follow))
		v.checkFeed(b, checked(f, index.StatusDeleted, junk))
		v.wantHeld(f.datasets[0].DatasetID, junk.DatasetID)
		v.wantNothingErased()
	})

	t.Run("a copy from before the freeze stays", func(t *testing.T) {
		f, v, b, junk, hold := setup(t)
		k := f.keys
		k.publish(k.versionDir(1), k.log(t, f.entries), 1)
		mustCheck(t, k.follow)
		v.checkFeed(b, withStatus(index.StatusListed))
		v.checkFeed(v.holder, hold(k.follow))
		v.wantHeld(f.datasets[0].DatasetID, junk.DatasetID)
		deleted := checked(f, index.StatusDeleted, junk)
		v.sees(deleted, junk.DatasetID)
		v.checkFeed(b, deleted)
		f.clock.Advance(40 * day) // B's wait is long over when the freeze arrives
		k.clock.Advance(time.Hour)
		k.putFreeze(k.freezeAfter(f.entries[0].Hash(), "", 3))
		mustCheck(t, k.follow)
		v.checkFeed(v.holder, hold(k.follow))
		v.checkFeed(b, checked(f, index.StatusDeleted, junk))
		v.wantHeld(f.datasets[0].DatasetID, junk.DatasetID)
		v.wantNothingErased()
	})
}

// orderTime returns when an entry began to count here, and false when it does not.
func orderTime(t *testing.T, f *fixture, entry index.Entry) (time.Time, bool) {
	t.Helper()
	at, counts, err := f.store.FirstSeen(store.FirstSeenEntry, entry.Hash())
	if err != nil {
		t.Fatal(err)
	}
	return at, counts
}

// A freeze can arrive long before the key statement that it hangs from, and counts
// only then. A delete that counted meanwhile goes on counting while the cutoff is
// missing, so it stays in quarantine from its first day, and is not erased early.
func TestAFreezeThatArrivesBeforeItsKeyStatement(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	last := f.entry(deleted.Hash(), 3)
	next, second := f.rotation(last.Hash())
	freeze, err := keys.NewFreezeStatement(f.root.StatementID(), 3, second.StatementID(), nil, "", f.operator.PublicKey(), last.Hash())
	if err != nil {
		t.Fatal(err)
	}
	for _, trustee := range f.trustees[:3] {
		freeze = freeze.AddSignature(trustee)
	}
	f.publish(f.versionDir(1), f.log(t, entries), 1)
	f.putFreeze(freeze)
	mustCheck(t, f.follow)
	f.clock.Advance(10 * day)
	copyTree(t, f.versionDir(1), f.versionDir(2))
	f.publish(f.versionDir(2), f.log(t, entries, []index.Entry{deleted}), 2)
	mustCheck(t, f.follow)
	began := f.clock.Now()
	check := func(what string, freezes int, paused bool) {
		t.Helper()
		held, _ := f.follow.CurrentIndex()
		f.follow.settle(&held)
		log, ok := newHeldLog(held.Log, f.clock.Now())
		at, counts := orderTime(t, f, deleted)
		if !ok || len(f.follow.keySet.Freezes) != freezes || log.orders[entries[0].DatasetID] != deleted.Hash() || log.paused[entries[0].DatasetID] != paused || !counts || !at.Equal(began) {
			t.Fatalf("%s: %d freezes, orders %v, paused %v, counts since %v (%v), want %v", what, len(f.follow.keySet.Freezes), log.orders, log.paused, at, counts, began)
		}
	}
	check("before the key statement", 0, false)

	f.clock.Advance(10 * day)
	if err := f.follow.acceptStatements(nil, []keys.Statement{second}, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	f.follow.resolveHeld()
	check("with the key statement", 1, true)

	f.clock.Advance(30 * day)
	copyTree(t, f.versionDir(2), f.versionDir(3))
	f.publishIndex(f.versionDir(3), []keys.Statement{f.statement, second}, f.log(t, entries, []index.Entry{deleted}, []index.Entry{last}), 1, next)
	mustCheck(t, f.follow)
	check("with the cutoff", 1, false)
}

// An order that a freeze ignores loses its time. If it ever counts again, as in a
// fork without the freeze, its 30 days run again in full.
func TestAnOrderThatStopsCountingLosesItsTime(t *testing.T) {
	f, entries, deleted := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, append(entries, deleted)), 1)
	mustCheck(t, f.follow)
	counting, _ := f.follow.CurrentIndex()
	f.clock.Advance(40 * day)
	f.putFreeze(f.freezeAfter("", entries[1].Hash(), 3))
	mustCheck(t, f.follow)
	held, _ := f.follow.CurrentIndex()
	h := newHoldFixture(t, 1)
	v := h.volunteer(1, roomForAll)
	v.holder.store, v.holder.log = f.store, heldLog{stopped: f.follow.settle(&held)}
	// Another followed feed, such as a fork without the freeze, can count the delete.
	// It keeps its time then.
	other := v.second(roomForAll)
	other.ready, other.log = true, heldLog{orders: map[string]string{entries[0].DatasetID: deleted.Hash()}}
	v.holder.forgetStopped()
	if _, counts := orderTime(t, f, deleted); !counts {
		t.Fatal("the delete lost its time, but it counts in another feed")
	}
	other.ready, other.log = false, heldLog{} // not read yet
	v.holder.forgetStopped()
	if at, counts := orderTime(t, f, deleted); counts {
		t.Fatalf("the frozen delete still counts since %v", at)
	}
	if _, counts := orderTime(t, f, entries[0]); !counts {
		t.Fatal("an add that counts has no time")
	}
	if err := f.follow.recordCandidateFirstSeen(&counting, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if at, _ := orderTime(t, f, deleted); !at.Equal(f.clock.Now()) {
		t.Fatalf("the delete counts since %v, want now", at)
	}
}

// A delete that a freeze ignores in one feed waits its full 30 days in a fork that
// counts it later, whether or not the fork was read when the freeze came.
func TestAFrozenDeleteWaitsInFullInAFork(t *testing.T) {
	for _, read := range []bool{true, false} {
		t.Run(fmt.Sprintf("fork read before the freeze: %v", read), func(t *testing.T) {
			f := newHoldFixture(t, 1)
			id := f.datasets[0].DatasetID
			v := f.volunteer(1, roomForAll)
			f.clock.Advance(FeedReturnWait)
			with := func(status index.DatasetStatus) heldLog {
				log := withStatus(status, f.datasets...)
				log.checked = f.clock.Now()
				return log
			}
			v.checkFeed(v.holder, with(index.StatusListed))
			deleted := with(index.StatusDeleted)
			v.checkFeed(v.holder, deleted)
			v.wantQuarantined(id)
			fork := v.second(roomForAll)
			if read {
				v.checkFeed(fork, with(index.StatusListed))
			}
			f.clock.Advance(40 * day)
			frozen := with(index.StatusListed) // the freeze undoes the delete
			frozen.stopped = []store.FirstSeenKey{entryFirstSeenKey(deleted.orders[id])}
			v.checkFeed(v.holder, frozen)
			v.holder.leave()
			for range 30 {
				v.checkFeed(fork, with(index.StatusDeleted))
				if !v.onDisk(id) {
					t.Fatal("erased before the delete had counted in the fork for 30 days")
				}
				f.clock.Advance(day)
			}
			v.checkFeed(fork, with(index.StatusDeleted))
			if v.onDisk(id) {
				t.Fatal("not erased after 30 days")
			}
		})
	}
}

// The hold step sees a frozen add only if it counted here once, whatever froze it and
// in whatever order.
func TestOnlyAnAddThatCountedIsHeldAfterAFreeze(t *testing.T) {
	f, entries, _ := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, entries[:1]), 1)
	mustCheck(t, f.follow)
	signed := func(freeze keys.Statement, err error) keys.Statement {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for _, trustee := range f.trustees[:3] {
			freeze = freeze.AddSignature(trustee)
		}
		return freeze
	}
	add := func(previous string, number byte, key keys.Key) index.Entry {
		t.Helper()
		entry, err := index.NewAdd(previous, strings.Repeat("0", 39)+string('0'+number), "data-00000"+string('0'+number), 4096, "data", 1, key)
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	root, first := entries[0].Hash(), f.statement.StatementID()
	thief, _ := f.rotation(root)
	early := add(root, 5, thief) // before the thief's key may sign
	between := add(early.Hash(), 6, f.feedKey)
	_, afterBetween := f.rotation(between.Hash())
	_, afterRoot := f.rotation(root)
	junk := add(root, 7, thief)
	cut := func(after string) keys.Statement {
		return signed(keys.NewFreezeStatement(f.root.StatementID(), 2, first, nil, "", f.operator.PublicKey(), after))
	}
	frozen := signed(keys.NewFreezeStatement(f.root.StatementID(), 3, afterRoot.StatementID(), thief.PublicKey(), root, nil, ""))
	for _, test := range []struct {
		name   string
		log    []index.Entry
		entry  index.Entry
		stages [][]keys.Statement // the log is adopted with the first, then the rest arrive
		held   bool
	}{
		{"signed before its key may sign", []index.Entry{entries[0], early, between}, early, [][]keys.Statement{{afterBetween}, {cut(between.Hash())}}, false},
		{"its key was frozen already", []index.Entry{entries[0], junk}, junk, [][]keys.Statement{{afterRoot, frozen}, {cut(root)}}, false},
		{"it counted before both freezes", []index.Entry{entries[0], junk}, junk, [][]keys.Statement{{afterRoot}, {frozen}, {cut(root)}}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := f.store.ForgetFirstSeen([]store.FirstSeenKey{entryFirstSeenKey(test.entry.Hash())}, f.clock.Now()); err != nil {
				t.Fatal(err)
			}
			observed := []keys.ObservedStatement{{Statement: f.statement, FirstSeen: f.clock.Now()}}
			var held index.DirectoryVerification
			for n, stage := range test.stages {
				for _, statement := range stage {
					observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: f.clock.Now()})
				}
				set := keys.ResolveKeySet(f.root, observed, f.clock.Now())
				held = index.DirectoryVerification{Root: f.root, KeySet: set, Log: f.log(t, test.log)}
				if err := index.VerifyAuthorization(&held.Log, set); err != nil {
					t.Fatal(err)
				}
				if n == 0 {
					if err := f.follow.recordCandidateFirstSeen(&held, f.clock.Now()); err != nil {
						t.Fatal(err)
					}
				}
				f.clock.Advance(time.Hour)
			}
			if entry := held.Log.EntryInfo[len(test.log)-1]; test.entry.Hash() == entry.Hash && !entry.Frozen {
				t.Fatal("the add is not frozen")
			}
			f.follow.settle(&held)
			log, ok := newHeldLog(held.Log, f.clock.Now())
			if got := log.frozen[test.entry.DatasetID]; !ok || got != test.held {
				t.Errorf("held = %v (%v), want %v", got, ok, test.held)
			}
		})
	}
}

// One index brings the freeze and the add that it ignores, and the check of that index
// takes a while.
func TestAnIndexThatBringsAFreezeAndAFrozenAdd(t *testing.T) {
	f, entries, _ := newFreezeFixture(t)
	f.publish(f.versionDir(1), f.log(t, entries[:1]), 1)
	mustCheck(t, f.follow)
	f.clock.Advance(time.Hour)
	next, second := f.rotation(entries[1].Hash())
	copyTree(t, f.versionDir(1), f.versionDir(2))
	f.publishIndex(f.versionDir(2), []keys.Statement{f.statement, second, f.freezeAfter(entries[0].Hash(), "", 3)}, f.log(t, entries[:1], entries[1:]), 1, next)
	ended := f.clock.Now() // the download
	f.clock.Advance(3 * time.Second)
	verification, err := index.VerifyDirectory(f.address, f.versionDir(2), ended)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.follow.shareFreezes(&verification); err != nil {
		t.Fatal(err)
	}
	if err := f.follow.reauthorizeVerification(&verification); err != nil {
		t.Fatal(err)
	}
	if err := f.follow.recordCandidateFirstSeen(&verification, ended); err != nil {
		t.Fatal(err)
	}
	f.follow.settle(&verification)
	if log, ok := newHeldLog(verification.Log, ended); !ok || log.frozen[entries[1].DatasetID] {
		t.Fatal("the hold step sees an add that never counted")
	}
}
