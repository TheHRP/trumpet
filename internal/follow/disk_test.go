package follow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/holderestimate"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
)

// second adds another feed to the volunteer's hold step.
func (v *volunteer) second(budget int64) *holder {
	h := v.holder.newHolder("second", HoldOptions{ClientID: v.opts.ClientID, Budget: budget}, func(event Event) {
		v.events = append(v.events, event)
	})
	v.holder.feeds = append(v.holder.feeds, h)
	return h
}

func (v *volunteer) checkFeed(h *holder, log heldLog) {
	v.f.t.Helper()
	h.check(context.Background(), log)
	v.settle()
}

func withStatus(status index.DatasetStatus, datasets ...index.Dataset) heldLog {
	log := heldLog{orders: make(map[string]string), outdated: func() bool { return false }, maybeOutdated: func() bool { return false }}
	for _, dataset := range datasets {
		dataset.Status = status
		log.datasets = append(log.datasets, dataset)
		if takenDown(status) {
			log.orders[dataset.DatasetID] = dataset.DatasetID + "000000000000000000000000"
		}
	}
	return log
}

// sees records when a delete was first seen, as a follower does when it adopts an index.
func (v *volunteer) sees(log heldLog, id string) {
	v.f.t.Helper()
	_, err := v.holder.orderSeen(log.orders[id])
	v.f.check(err)
}

// A copy stays while any followed feed lists the dataset, and is erased after the
// wait of the feed that took it down last.
func TestADeleteInOneFeedLeavesTheCopyOfAnother(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	other := v.second(roomForAll)
	checked := func(log heldLog) heldLog { log.checked = f.clock.Now(); return log }
	listed, deleted := withStatus(index.StatusListed, f.datasets...), withStatus(index.StatusDeleted, f.datasets...)

	// Until the other feed's index is known, it may list everything.
	v.checkFeed(v.holder, checked(listed))
	v.checkFeed(v.holder, checked(deleted))
	v.wantHeld(id)

	v.checkFeed(other, checked(listed))
	v.sees(deleted, id)
	v.checkFeed(v.holder, checked(deleted))
	f.clock.Advance(40 * day)
	v.checkFeed(v.holder, checked(deleted))
	v.wantHeld(id)
	if v.count(EventDatasetQuarantined) != 0 || len(v.client.fetched) != 1 {
		t.Errorf("fetched %v; events: %+v", v.client.fetched, v.events)
	}

	// The other feed deletes it too. This feed's wait is long over, the other's is not.
	second := withStatus(index.StatusDeleted, f.datasets...)
	second.orders[id] = "1" + second.orders[id][1:]
	v.checkFeed(other, checked(second))
	v.wantQuarantined(id)
	f.clock.Advance(29 * day)
	v.checkFeed(v.holder, checked(deleted))
	v.wantQuarantined(id)
	f.clock.Advance(day)
	// The other feed has not completed a check since its wait ended.
	v.checkFeed(v.holder, checked(deleted))
	v.wantQuarantined(id)
	// Nor does one count that a newer check has overtaken.
	stale := checked(second)
	stale.outdated = func() bool { return true }
	stale.maybeOutdated = stale.outdated
	v.checkFeed(other, stale)
	v.checkFeed(v.holder, checked(deleted))
	v.wantQuarantined(id)
	v.checkFeed(other, checked(second))
	if v.onDisk(id) || v.count(EventDatasetErased) != 1 {
		t.Errorf("still on disk; events: %+v", v.events)
	}
}

// A dataset that is deleted in one feed comes back from quarantine for a feed that
// lists it.
func TestAnotherFeedRestoresAQuarantinedDataset(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.checkFeed(v.holder, withStatus(index.StatusListed, f.datasets...))
	v.checkFeed(v.holder, withStatus(index.StatusDeleted, f.datasets...))
	v.wantQuarantined(id)
	v.checkFeed(v.second(roomForAll), withStatus(index.StatusListed, f.datasets...))
	v.wantHeld(id)
	v.checkFeed(v.holder, withStatus(index.StatusDeleted, f.datasets...))
	v.wantHeld(id)
	if len(v.client.fetched) != 1 {
		t.Errorf("fetched %v, want one download", v.client.fetched)
	}
}

// After a restart, a feed whose command has not been given again has an hour to come
// back before a delete in another feed erases what it lists.
func TestAnEraseWaitsForAFeedToComeBack(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	deleted := withStatus(index.StatusDeleted, f.datasets...)
	checked := func() heldLog { deleted.checked = f.clock.Now(); return deleted }
	for _, feed := range []string{"feed", "second"} {
		f.check(os.MkdirAll(filepath.Join(v.dir, "feeds", feed), 0o700))
	}
	other := v.second(roomForAll)
	v.checkFeed(v.holder, withStatus(index.StatusListed, f.datasets...))
	v.checkFeed(other, withStatus(index.StatusListed, f.datasets...))
	v.sees(deleted, id)
	v.checkFeed(v.holder, checked())
	f.clock.Advance(40 * day)
	v.checkFeed(v.holder, checked())
	v.wantHeld(id)

	// The first feed alone. Its 30 days are long over.
	v.restart()
	v.checkFeed(v.holder, checked())
	v.wantQuarantined(id)
	f.clock.Advance(FeedReturnWait - time.Second)
	v.checkFeed(v.holder, checked())
	v.wantQuarantined(id)
	v.checkFeed(v.second(roomForAll), withStatus(index.StatusListed, f.datasets...))
	v.wantHeld(id)

	// When it does not come back, the erase goes on.
	v.restart()
	v.checkFeed(v.holder, checked())
	v.wantQuarantined(id)
	f.clock.Advance(FeedReturnWait)
	v.checkFeed(v.holder, checked())
	if v.onDisk(id) {
		t.Error("still on disk")
	}
	if len(v.client.fetched) != 0 {
		t.Errorf("fetched %v again", v.client.fetched)
	}
}

// A dataset that no other feed's log knows is not erased while one of them is looked
// up, or may have a newer index that lists it. Its seeding stops at once all the same.
func TestAnEraseWaitsForWhatOtherFeedsMayList(t *testing.T) {
	f := newHoldFixture(t, 2)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	deleted := withStatus(index.StatusDeleted, f.datasets[0])
	check := func() { deleted.checked = f.clock.Now(); v.checkFeed(v.holder, deleted) }
	other := v.second(roomForAll)
	v.checkFeed(other, withStatus(index.StatusListed, f.datasets[1]))
	v.checkFeed(v.holder, withStatus(index.StatusListed, f.datasets[0]))
	v.sees(deleted, id)
	f.clock.Advance(40 * day)

	v.holder.expected.Add(1)
	check()
	v.wantQuarantined(id)
	v.holder.expected.Add(-1)
	outdated := true
	other.log.maybeOutdated = func() bool { return outdated }
	check()
	v.wantQuarantined(id)
	outdated = false
	check()
	if v.onDisk(id) || !v.onDisk(f.datasets[1].DatasetID) {
		t.Errorf("events: %+v", v.events)
	}
}

// The minute's sampling belongs to no feed, but uses the client ID all the same.
func TestSharedSamplingUsesTheClientID(t *testing.T) {
	f := newHoldFixture(t, 40)
	far := func(id place.ClientID, dataset index.Dataset) bool {
		return place.U(id, datasetInfoHash(dataset.DatasetID)) > holderestimate.NearRamp
	}
	client := place.ClientID{1}
	i := slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return far(place.ClientID{}, d) && !far(client, d) })
	if i < 0 {
		t.Fatal("no dataset is near this client only")
	}
	f.datasets = f.datasets[i : i+1]
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, holdSize) // too small to hold it
	v.client.holders = map[string]int{id: 10}
	v.follow(f.datasets)
	base := NewDisk(DiskOptions{Client: v.client, Store: v.store, Clock: f.clock}).base
	base.Disk = v.holder.Disk
	for range 3 {
		base.sampleHolders(t.Context())
		v.settle()
		f.clock.Advance(day)
	}
	if got := v.holder.state.HolderSamples(id).Counts; len(got) != 3 {
		t.Errorf("counts = %v, want one a day", got)
	}
}

// A feed that is looked up while a victim is stopped, or while a replacement is given
// up, may list either.
func TestAFeedThatIsLookedUpKeepsWhatIsAboutToGo(t *testing.T) {
	t.Parallel()
	t.Run("victim", func(t *testing.T) {
		f := newHoldFixture(t, 14)
		f.peers(5)
		v, worst := f.full(evictionBudget)
		better := f.better(holdSize)
		gate := make(chan struct{})
		v.untilStopped(gate)
		v.holder.expected.Add(1)
		close(gate)
		v.settle()
		v.wantWaiting(worst, better.DatasetID)
		v.holder.expected.Add(-1)
		v.follow(f.datasets)
		if got := v.evictions(); !slices.Equal(got, []string{worst}) {
			t.Errorf("evicted %v afterwards, want %s", got, worst)
		}
	})
	t.Run("replacement", func(t *testing.T) {
		f, v, worst, better := stagedReplacement(t)
		i := slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == better.DatasetID })
		f.datasets[i].Status = index.StatusRetired
		v.holder.expected.Add(1)
		v.feedCheck()
		v.wantWaiting(worst, better.DatasetID)
		v.holder.expected.Add(-1)
		v.feedCheck()
		if slices.Contains(v.folders(), better.DatasetID) {
			t.Error("it is still held afterwards")
		}
	})
}

// A feed that has left takes no part any more, and holds back no delete. What only it
// listed stays on disk, but is not served.
func TestAFeedThatLeaves(t *testing.T) {
	f := newHoldFixture(t, 3)
	id, only, opening := f.datasets[0].DatasetID, f.datasets[1].DatasetID, f.datasets[2].DatasetID
	v := f.volunteer(1, roomForAll)
	other := v.second(roomForAll)
	v.checkFeed(v.holder, withStatus(index.StatusListed, f.datasets[0]))
	v.checkFeed(other, withStatus(index.StatusListed, f.datasets[:2]...))
	other.check(context.Background(), withStatus(index.StatusListed, f.datasets...))
	other.leave()
	v.settle()
	if !v.holder.seeding[id] || v.holder.seeding[only] || v.holder.seeding[opening] || !v.onDisk(only) {
		t.Errorf("seeding %v, and %s on disk: %v", v.holder.seeding, only, v.onDisk(only))
	}
	v.checkFeed(v.holder, withStatus(index.StatusDeleted, f.datasets[0]))
	v.wantQuarantined(id)
	if len(v.holder.feeds) != 1 {
		t.Errorf("%d feeds", len(v.holder.feeds))
	}
}

// What the remaining feed has taken down is not served for the feed that has left.
func TestAFeedThatLeavesADatasetDeletedElsewhere(t *testing.T) {
	f := newHoldFixture(t, 2)
	served, opening := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	other := v.second(roomForAll)
	v.checkFeed(other, withStatus(index.StatusListed, f.datasets[0]))
	v.checkFeed(v.holder, withStatus(index.StatusDeleted, f.datasets...))
	other.check(context.Background(), withStatus(index.StatusListed, f.datasets...))
	if !v.holder.seeding[served] || v.holder.jobs[opening] == nil {
		t.Fatalf("seeding %v, jobs %v", v.holder.seeding, v.holder.jobs)
	}
	other.leave()
	if v.holder.seeding[served] {
		t.Error("the deleted dataset is still served")
	}
	// The job ends after the feed has left, and had already begun to serve.
	v.holder.finish(context.Background(), holdResult{kind: opened, dataset: f.datasets[1], seeding: true, by: other})
	if v.holder.seeding[opening] {
		t.Error("the deleted dataset that was being opened is served")
	}
}

// A feed whose start is cancelled does not hold back every erase from then on.
func TestAFeedThatNeverStarts(t *testing.T) {
	f := newFixture(t)
	disk := NewDisk(DiskOptions{Client: f.client, Store: f.store, Clock: f.clock})
	f.opts.Disk, f.opts.Hold = disk, &HoldOptions{Budget: 1_000_000}
	follower, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	follower.startHold(ctx, nil) // nothing takes its call
	if got := disk.expected.Load(); got != 0 {
		t.Errorf("%d feeds are still being looked up", got)
	}
}

// Each feed fills its own budget. A shared dataset is stored once and counts in
// both, and what only one feed lists counts in that feed alone.
func TestEachFeedHasItsOwnBudget(t *testing.T) {
	f := newHoldFixture(t, 5)
	v := f.volunteer(1, roomForAll)
	shared := f.datasets[0]
	other := v.second(roomForTwo)
	v.checkFeed(v.holder, withStatus(index.StatusListed, f.datasets[:3]...))
	v.checkFeed(other, withStatus(index.StatusListed, shared, f.datasets[3], f.datasets[4]))

	held := v.folders()
	if len(held) != 4 || !slices.Contains(held, shared.DatasetID) || len(v.client.fetched) != 4 {
		t.Fatalf("held %v after fetching %v, want the three of the first feed and one more", held, v.client.fetched)
	}
	usage, err := v.store.DiskUsage()
	f.check(err)
	mine, theirs := v.holder.charged(usage), other.charged(usage)
	if len(mine.Datasets) != 3 || len(theirs.Datasets) != 2 || theirs.Total > roomForTwo || mine.Total != usage.Total-holdSize-usage.Metadata[v.only(theirs, mine)] {
		t.Errorf("of %d bytes, the first feed is charged %d and the second %d", usage.Total, mine.Total, theirs.Total)
	}

	// The folder of a followed feed counts in that feed only, and one of a feed that
	// is not followed counts in both.
	usage.Feeds["feed"], usage.Feeds["second"], usage.Feeds["gone"] = 10, 200, 3000
	usage.Total += 3210
	if got, want := v.holder.charged(usage).Total, mine.Total+3010; got != want {
		t.Errorf("the first feed is charged %d, want %d", got, want)
	}

	// The first feed's checks change nothing for the other.
	v.checkFeed(v.holder, withStatus(index.StatusListed, f.datasets[:3]...))
	if got := v.folders(); !slices.Equal(got, held) {
		t.Errorf("held %v, then %v", held, got)
	}
}

// only returns the dataset that is in a and not in b.
func (v *volunteer) only(a, b store.DiskUsage) string {
	for id := range a.Datasets {
		if _, exists := b.Datasets[id]; !exists {
			return id
		}
	}
	return ""
}

// The size in one feed's add entry must not refuse a dataset of another feed.
func TestABadEntryInOneFeedDoesNotRefuseAnothersDataset(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	bad := f.datasets[0]
	bad.Size = 1
	v.checkFeed(v.holder, withStatus(index.StatusListed, bad))
	if len(v.folders()) != 0 {
		t.Fatalf("held %v", v.folders())
	}
	v.checkFeed(v.second(roomForAll), withStatus(index.StatusListed, f.datasets...))
	v.wantHeld(f.datasets[0].DatasetID)
}

// A feed may not evict what another one wants, or may want.
func TestEvictionSparesWhatAnotherFeedWants(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		known bool
		wants bool
		then  func(v *volunteer, other *holder)
		evict bool
	}{
		{"not planned yet", false, false, nil, false},
		{"wanted", true, true, nil, false},
		{"not back after a start", true, false, func(v *volunteer, _ *holder) {
			v.holder.began = v.f.clock.Now()
			v.f.check(os.MkdirAll(filepath.Join(v.dir, "feeds", "third"), 0o700))
		}, false},
		{"being looked up", true, false, func(v *volunteer, _ *holder) { v.holder.expected.Add(1) }, false},
		{"may have a newer index", true, false, func(_ *volunteer, other *holder) {
			other.log.maybeOutdated = func() bool { return true }
		}, false},
		{"listed but not wanted", true, false, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newHoldFixture(t, 14)
			f.peers(5)
			v, worst := f.full(evictionBudget)
			other := v.second(roomForAll)
			dataset := f.datasets[slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == worst })]
			if !test.wants {
				other.opts.Skip = []string{"data"}
			}
			if test.known {
				v.checkFeed(other, withStatus(index.StatusListed, dataset))
			}
			if test.then != nil {
				test.then(v, other)
			}
			f.better(holdSize)
			v.follow(f.datasets)
			if got := slices.Contains(v.evictions(), worst); got != test.evict {
				t.Errorf("evicted %v, want %s among them: %v\nevents: %+v", v.evictions(), worst, test.evict, v.events)
			}
		})
	}
}

// A feed whose own index may be out of date evicts nothing: the newer one may want
// the victim.
func TestEvictionWaitsForTheFeedsOwnIndex(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("found out after the stop: %v", late), func(t *testing.T) {
			f := newHoldFixture(t, 14)
			f.peers(5)
			v, worst := f.full(evictionBudget)
			better := f.better(holdSize)
			outdated := heldLog{datasets: f.datasets, maybeOutdated: func() bool { return true }}
			if late {
				gate := make(chan struct{})
				v.untilStopped(gate)
				v.holder.log.maybeOutdated = outdated.maybeOutdated
				close(gate)
				v.settle()
			} else {
				v.client.onBlock = func(string, string) {
					if v.holder.stopped != nil {
						t.Error("the victim was stopped")
					}
				}
				v.checkFeed(v.holder, outdated)
				v.client.onBlock = nil
			}
			v.wantWaiting(worst, better.DatasetID)
			if late {
				v.follow(f.datasets)
			} else {
				// A newer index that nobody serves does not block evictions for good.
				f.clock.Advance(replacementWait - time.Minute)
				v.checkFeed(v.holder, outdated)
				v.wantWaiting(worst, better.DatasetID)
				f.clock.Advance(time.Minute)
				v.checkFeed(v.holder, outdated)
			}
			if got := v.evictions(); !slices.Equal(got, []string{worst}) {
				t.Errorf("evicted %v afterwards, want %s\nevents: %+v", got, worst, v.events)
			}
		})
	}
}

// After a restart the feeds come back one by one. Until then the records of the
// others stay.
func TestAFeedKeepsTheRecordsOfOthers(t *testing.T) {
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, roomForAll)
	v.checkFeed(v.holder, withStatus(index.StatusListed, f.datasets[0]))
	later := f.datasets[1].DatasetID
	start := time.Unix(f.clock.Now().Unix()/86400*86400, 0)
	f.check(v.holder.state.SetHolderSamples(store.HolderSamples{DatasetID: later, Start: start, Counts: []int{1}}))
	f.check(v.holder.state.SetRescue(store.Rescue{DatasetID: later, Start: start, Joined: store.RescueDone}))
	v.checkFeed(v.holder, withStatus(index.StatusListed, f.datasets[0]))
	v.holder.sampleHolders(context.Background())
	v.settle()
	if samples := v.holder.state.HolderSamples(later); len(samples.Counts) != 1 {
		t.Errorf("samples = %+v", samples)
	}
	if rescue := v.holder.state.Rescue(later); rescue.Joined != store.RescueDone {
		t.Errorf("rescue = %+v", rescue)
	}
}

func TestSetHoldChangesTheBudgetOfARunningFeed(t *testing.T) {
	f := newFixture(t)
	f.publish(f.versionDir(1), f.log(t, []index.Entry{f.entry(f.root.StatementID(), 1)}), 1)
	summaries := make(chan HoldSummary, 100)
	disk := NewDisk(DiskOptions{Client: f.client, Store: f.store, Clock: f.clock})
	ctx, cancel := context.WithCancel(t.Context())
	stop := disk.Start(ctx)
	f.opts.Disk = disk
	f.opts.Hold = &HoldOptions{Budget: 1_000_000}
	f.opts.OnEvent = func(event Event) {
		if event.Kind == EventHoldSummary {
			summaries <- event.Hold
		}
	}
	var err error
	f.follow, err = New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if !disk.awaitsFeeds() {
		t.Error("a feed that is looked up does not hold back an erase")
	}
	unused, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	unused.Leave()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = f.follow.Run(ctx)
	}()
	want := func(budget int64) {
		t.Helper()
		select {
		case summary := <-summaries:
			if summary.Budget != budget {
				t.Errorf("budget = %d, want %d", summary.Budget, budget)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("no summary")
		}
	}
	want(1_000_000)
	if disk.awaitsFeeds() {
		t.Error("a feed that runs holds back every erase")
	}
	f.follow.SetHold(ctx, HoldOptions{Budget: 2_000_000})
	f.clock.waitPending(t, DefaultCheckInterval)
	f.clock.Advance(DefaultCheckInterval)
	want(2_000_000)
	cancel()
	<-done
	f.follow.Leave()
	stop()
}
