package follow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// The reserve of evictionBudget holds one dataset, and a week's allowance is
	// less than one: every eviction uses the large-batch rule. A week's allowance
	// of ordinaryBudget is one dataset.
	evictionBudget = 128_000
	ordinaryBudget = 248_000
)

// noRetryWait is a clock on which the retry of a silent peer comes at once. The
// timeout of a lookup is as long, and keeps waiting.
type noRetryWait struct {
	*fakeClock
	client *holdClient
}

func (c noRetryWait) After(d time.Duration) <-chan time.Time {
	c.client.mu.Lock()
	defer c.client.mu.Unlock()
	for peer, tries := range c.client.unanswered {
		if d == audit.RetryDelay && tries%2 == 1 {
			c.client.unanswered[peer] = -1 // a retry that fails makes it even
			return c.fakeClock.After(0)
		}
	}
	return c.fakeClock.After(d)
}

// at puts a volunteer on a public address of its own.
func (v *volunteer) at(ip string) {
	v.client.SetIP(ip)
	v.holder.ownAddresses = ownAddresses(ip, "2a00::1")
	clock := noRetryWait{v.f.clock, v.client}
	v.holder.clock, v.holder.auditor.Clock = clock, clock
}

// better publishes a dataset that every client ranks before the others.
func (f *holdFixture) better(size int) index.Dataset {
	f.t.Helper()
	f.addSized("data", size)
	added := &f.datasets[len(f.datasets)-1]
	added.Weight = 1_000_000
	return *added
}

func (f *holdFixture) peers(count int) (peers []*swarm.FakeClient) {
	f.t.Helper()
	for n := range count {
		peers = append(peers, f.peer(fmt.Sprintf("45.33.%d.1", n), swarm.FakeBlockHonest))
	}
	return peers
}

// full returns a volunteer that has held all it can for longer than any block of
// evictions, and has audited the others. Its worst dataset comes with it.
func (f *holdFixture) full(budget int64) (v *volunteer, worst string) {
	f.t.Helper()
	v = f.volunteer(1, budget)
	v.at("45.34.1.1")
	v.follow(f.datasets)
	f.clock.Advance(40 * day)
	v.audit()
	v.follow(f.datasets)
	held := v.folders()
	if len(held) == len(f.datasets) {
		f.t.Fatalf("all %d datasets fit in %d bytes", len(held), budget)
	}
	ranked := f.ranked(v.opts.ClientID)
	return v, ranked[len(held)-1]
}

func (v *volunteer) folders() []string {
	v.f.t.Helper()
	ids, err := v.store.ActiveDatasets()
	v.f.check(err)
	return ids
}

func (v *volunteer) evictions() (evicted []string) {
	v.f.t.Helper()
	entries, _, err := v.store.LoadEvictions(v.f.clock.Now())
	v.f.check(err)
	for _, entry := range entries {
		if !entry.Erased {
			evicted = append(evicted, entry.DatasetID)
		}
	}
	return evicted
}

// serves reports whether another client can get a block of the dataset.
func (v *volunteer) serves(id string) bool {
	client := v.f.swarm.NewClient(swarm.FakeClientConfig{DataDir: v.f.root, Port: 43001, IP: "10.0.0.9"})
	defer client.Close()
	i := slices.IndexFunc(v.f.datasets, func(d index.Dataset) bool { return d.DatasetID == id })
	_, err := client.Seed(context.Background(), filepath.Join(v.f.root, v.f.datasets[i].Name), holdPiece)
	v.f.check(err)
	peers, err := v.client.address(v)
	v.f.check(err)
	_, err = client.RequestBlock(context.Background(), datasetInfoHash(id), peers, 0, 0, 16)
	return err == nil
}

func (c *holdClient) address(v *volunteer) (string, error) {
	own, err := v.holder.ownAddresses()
	return fmt.Sprintf("%s:%d", own[0], 43002+int(v.opts.ClientID[0])), err
}

// wantWaiting checks that the victim stayed and is served, and that the
// replacement is complete in the reserve.
func (v *volunteer) wantWaiting(victim, replacement string) {
	v.f.t.Helper()
	if got := v.evictions(); len(got) != 0 {
		v.f.t.Errorf("evicted %v, want nothing", got)
	}
	for _, id := range []string{victim, replacement} {
		if !slices.Contains(v.folders(), id) || !v.serves(id) || !v.holder.seeding[id] {
			v.f.t.Errorf("dataset %s is not held and served\nevents: %+v", id, v.events)
		}
	}
	if got := v.holder.state.Replacement("feed"); got != replacement {
		v.f.t.Errorf("staged replacement = %q, want %s", got, replacement)
	}
}

func TestEvictionReplacesTheWorstDataset(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(5)
	v, worst := f.full(evictionBudget)
	better := f.better(holdSize)
	stopped := false
	v.client.onBlock = func(id, _ string) {
		if id != worst {
			return
		}
		stopped = true
		if v.serves(worst) {
			t.Error("the victim is served during its final check")
		}
		if record, _ := v.holder.state.Dataset(better.DatasetID); !record.Complete {
			t.Error("the victim is stopped before the replacement is complete")
		}
	}
	v.follow(f.datasets)
	if !stopped || !slices.Equal(v.evictions(), []string{worst}) {
		t.Fatalf("stopped %v, evicted %v, want %s\nevents: %+v", stopped, v.evictions(), worst, v.events)
	}
	if held := v.folders(); slices.Contains(held, worst) || !slices.Contains(held, better.DatasetID) {
		t.Errorf("held = %v", held)
	}
	want := fmt.Sprintf("replaced dataset %s (score rank worst) with dataset %s; 5 other verified holders; %d of %d bytes of the weekly allowance used",
		worst, better.DatasetID, holdSize, evictionBudget/20)
	if got := v.reasons(EventEviction); len(got) != 1 || got[0] != worst+": "+want {
		t.Errorf("reports = %q, want %q", got, want)
	}
	if got := v.holder.state.Replacement("feed"); got != "" {
		t.Errorf("the reserve is still used by %s", got)
	}
	// The victim is not fetched again, and a restart finds nothing to complete.
	v.restart()
	v.at("45.34.1.1")
	v.follow(f.datasets)
	if held := v.folders(); slices.Contains(held, worst) || len(v.evictions()) != 1 {
		t.Errorf("after a restart held = %v, evictions = %v", held, v.evictions())
	}
}

func TestWorseDatasetCausesNoDownload(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	for i := range f.datasets {
		f.datasets[i].Weight = 1_000_000
	}
	f.peers(6)
	v, _ := f.full(evictionBudget)
	fetched := len(v.client.fetched)
	f.add("data")
	v.follow(f.datasets)
	if len(v.client.fetched) != fetched || len(v.evictions()) != 0 {
		t.Errorf("a dataset that scores worse was fetched: %v", v.client.fetched[fetched:])
	}
}

// The ledger still counts six holders, but only four answer after the stop.
func TestFourHoldersAfterTheStopAreTooFew(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	peers := f.peers(6)
	v, worst := f.full(evictionBudget)
	for _, peer := range peers[4:] {
		f.check(peer.StopSeeding(datasetInfoHash(worst)))
	}
	better := f.better(holdSize)
	v.follow(f.datasets)
	v.wantWaiting(worst, better.DatasetID)
	v.wantVerified(worst, 6)
	wantReason(t, v.reasons(EventEvictionWaits), worst, "fewer than 5 other verified holders (4) while this client did not serve it")

	// Nothing more is downloaded while the pair waits, and no check comes early.
	f.better(holdSize)
	fetched := len(v.client.fetched)
	asked := len(peers[0].BlockRequests())
	f.clock.Advance(day - time.Minute)
	v.follow(f.datasets)
	v.wantWaiting(worst, better.DatasetID)
	if len(v.client.fetched) != fetched || len(peers[0].BlockRequests()) != asked {
		t.Errorf("the waiting pair caused %d downloads and %d audits", len(v.client.fetched)-fetched, len(peers[0].BlockRequests())-asked)
	}

	for _, peer := range peers[4:] {
		_, err := peer.Seed(context.Background(), filepath.Join(f.root, f.name(worst)), holdPiece)
		f.check(err)
	}
	f.clock.Advance(maxEvictionRetry)
	v.audit()
	v.follow(f.datasets)
	if got := v.evictions(); !slices.Equal(got, []string{worst}) {
		t.Errorf("evicted %v after the wait, want %s\nevents: %+v", got, worst, v.events)
	}
}

func (f *holdFixture) name(id string) string {
	return f.datasets[slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == id })].Name
}

// The DHT names six holders with every piece, but none has passed an audit.
func TestHoldersFromTheDHTNeverCauseAnEviction(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	for n := range 6 {
		f.peer(fmt.Sprintf("45.33.%d.1", n), swarm.FakeBlockWrongBytes)
	}
	v, worst := f.full(evictionBudget)
	better := f.better(holdSize)
	for range 10 {
		v.follow(f.datasets)
		f.clock.Advance(day)
		v.audit()
	}
	if len(v.evictions()) != 0 || !v.serves(worst) || slices.Contains(v.client.fetched, better.DatasetID) {
		t.Errorf("evicted %v, fetched %v", v.evictions(), v.client.fetched)
	}
	wantReason(t, v.reasons(EventEvictionWaits), worst, "fewer than 5 other verified holders (0)")
}

// shared returns volunteers that all hold the same datasets and all want to let
// the same one go for a new dataset.
func (f *holdFixture) shared(count int) (volunteers []*volunteer, victim string, better index.Dataset) {
	f.t.Helper()
	for i := range f.datasets[1:] {
		f.datasets[i+1].Weight = 1_000_000
	}
	victim = f.datasets[0].DatasetID
	for n := range count {
		v := f.volunteer(byte(n+1), evictionBudget)
		v.at(fmt.Sprintf("45.34.%d.1", n))
		v.follow(f.datasets)
		if len(v.folders()) != len(f.datasets) {
			f.t.Fatalf("client %d holds %d of %d datasets", n, len(v.folders()), len(f.datasets))
		}
		volunteers = append(volunteers, v)
	}
	f.clock.Advance(40 * day)
	for _, v := range volunteers {
		v.holder.announceHeld(context.Background())
		v.settle()
	}
	for _, v := range volunteers {
		v.audit()
	}
	return volunteers, victim, f.better(holdSize)
}

// untilStopped runs the hold step until the victim is stopped and its audits wait
// for the gate.
func (v *volunteer) untilStopped(gate chan struct{}) {
	v.f.t.Helper()
	v.client.onBlock = func(string, string) {
		if v.holder.stopped != nil {
			<-gate
		}
	}
	v.holder.check(context.Background(), heldLog{datasets: v.f.datasets})
	for v.holder.running > 1 || v.holder.running == 1 && v.holder.stopped == nil {
		v.holder.finish(context.Background(), <-v.holder.results)
	}
	if v.holder.stopped == nil {
		v.f.t.Fatalf("no stop-and-check\nevents: %+v", v.events)
	}
}

func copies(volunteers []*volunteer, id string) (serving int) {
	for _, v := range volunteers {
		if slices.Contains(v.folders(), id) && v.serves(id) {
			serving++
		}
	}
	return serving
}

func TestClientsThatStopTogetherKeepTheirCopies(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ clients, peers int }{{2, 4}, {6, 0}} {
		t.Run(fmt.Sprintf("%d clients", test.clients), func(t *testing.T) {
			f := newHoldFixture(t, 10)
			f.peers(test.peers)
			volunteers, victim, better := f.shared(test.clients)
			gate := make(chan struct{})
			for _, v := range volunteers {
				v.untilStopped(gate)
			}
			if got := copies(volunteers, victim); got != 0 {
				t.Errorf("%d clients serve the victim while all check it", got)
			}
			close(gate)
			var results []holdResult
			for _, v := range volunteers {
				results = append(results, <-v.holder.results)
			}
			for i, v := range volunteers {
				v.holder.finish(context.Background(), results[i])
				v.settle()
				v.wantWaiting(victim, better.DatasetID)
			}
		})
	}
}

func TestSixClientsLeaveFiveCopies(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 10)
	volunteers, victim, _ := f.shared(6)
	for week := range 4 {
		for _, v := range volunteers {
			v.audit()
			v.follow(f.datasets)
		}
		if got := copies(volunteers, victim); got != 5 {
			t.Errorf("week %d: %d copies, want 5", week, got)
		}
		f.clock.Advance(maxEvictionRetry)
	}
}

func TestWeeklyLimitHoldsBackTheSecondEviction(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 26)
	f.peers(6)
	v, worst := f.full(ordinaryBudget)
	f.better(holdSize)
	f.better(holdSize)
	fetched := len(v.client.fetched)
	v.follow(f.datasets)
	for range 6 {
		f.clock.Advance(day)
		v.audit()
		v.follow(f.datasets)
	}
	if got := v.evictions(); !slices.Equal(got, []string{worst}) || len(v.client.fetched) != fetched+1 {
		t.Fatalf("evicted %v after %d downloads, want only %s\nevents: %+v", got, len(v.client.fetched)-fetched, worst, v.events)
	}
	if got := v.reasons(EventEvictionWaits); len(got) != 1 || !strings.Contains(got[0], "weekly limit reached (10240 of 12400 bytes used); possible after") {
		t.Errorf("reports = %q, want one about the weekly limit", got)
	}

	// Weeks offline give no burst: the old audits have expired, and then the
	// limit lets one go.
	f.better(holdSize)
	v.restart()
	v.at("45.34.1.1")
	f.clock.Advance(50 * day)
	v.follow(f.datasets)
	if got := v.evictions(); len(got) != 1 {
		t.Errorf("evicted %v on audits from before the restart", got)
	}
	for range 3 {
		v.audit()
		v.follow(f.datasets)
	}
	if got := v.evictions(); len(got) != 2 {
		t.Errorf("evicted %v, want one more after the weeks offline", got)
	}
}

// A stolen feed key lists 100 junk datasets that every client ranks first.
func TestJunkFloodStaysWithinTheWeeklyLimit(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 26)
	f.peers(5)
	v, _ := f.full(ordinaryBudget)
	real := idsOf(f.datasets)
	for range 100 {
		f.better(holdSize)
	}
	start := f.clock.Now()
	for range 4 * 7 {
		v.audit()
		v.follow(f.datasets)
		f.clock.Advance(day)
	}
	entries, _, err := v.store.LoadEvictions(f.clock.Now())
	f.check(err)
	total := int64(0)
	lost := func(from, to time.Time) (bytes int64) {
		for _, entry := range entries {
			if slices.Contains(real, entry.DatasetID) && entry.Time.After(from) && !entry.Time.After(to) {
				bytes += entry.Bytes
			}
		}
		return bytes
	}
	for week := range 4 {
		from := start.Add(time.Duration(week)*7*day - time.Second)
		bytes := lost(from, from.Add(7*day))
		total += bytes
		t.Logf("week %d: %d bytes of real data lost, %.2f%% of the budget", week+1, bytes, 100*float64(bytes)/ordinaryBudget)
	}
	for _, entry := range entries {
		if bytes := lost(entry.Time.Add(-7*day), entry.Time); bytes > ordinaryBudget/20 {
			t.Errorf("%d bytes lost in the week before %v, over the limit of %d", bytes, entry.Time, ordinaryBudget/20)
		}
	}
	if total == 0 || len(v.folders()) < 15 {
		t.Errorf("lost %d bytes and hold %d datasets; the flood was not tested", total, len(v.folders()))
	}
}

// The ledger holds the eviction, and the client ends before the erase.
func TestCrashAfterTheLedgerEntryCompletesTheErase(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, worst := f.full(evictionBudget)
	f.better(holdSize)
	emit := v.holder.emit
	v.holder.emit = func(event Event) {
		emit(event)
		if event.Kind == EventDatasetCompleted {
			v.client.releaseErr = errors.New("still open")
		}
	}
	v.follow(f.datasets)
	if !slices.Contains(v.folders(), worst) || !slices.Equal(v.evictions(), []string{worst}) || v.serves(worst) {
		t.Fatalf("on disk %v, evictions %v, served %v", v.folders(), v.evictions(), v.serves(worst))
	}
	v.follow(f.datasets)
	if v.serves(worst) {
		t.Error("an evicted dataset is served again")
	}
	f.clock.Advance(day)
	before := v.holder.state.HolderSamples(worst)
	v.holder.sampleHolders(context.Background())
	v.settle()
	if after := v.holder.state.HolderSamples(worst); !reflect.DeepEqual(after, before) {
		t.Errorf("an evicted dataset is sampled: %+v, before %+v", after, before)
	}

	v.restart()
	v.at("45.34.1.1")
	v.follow(f.datasets)
	if slices.Contains(v.folders(), worst) || slices.Contains(v.client.hashed, worst) || v.client.announces[worst] != 0 {
		t.Errorf("the erase was not completed before anything was served: %v", v.folders())
	}
	if used, err := v.store.EvictedBytesLast7Days("feed", f.clock.Now()); err != nil || used != holdSize || len(v.evictions()) != 1 {
		t.Errorf("%d bytes counted, %v, evictions %v", used, err, v.evictions())
	}
	unfinished, err := v.store.UnfinishedEvictions(f.clock.Now())
	if err != nil || len(unfinished) != 0 {
		t.Errorf("unfinished evictions = %v, %v", unfinished, err)
	}
}

func TestCrashBeforeTheLedgerEntryNeedsANewCheck(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	peers := f.peers(6)
	v, worst := f.full(evictionBudget)
	better := f.better(holdSize)
	gate := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	v.untilStopped(gate)
	if v.serves(worst) {
		t.Error("the victim is served during its final check")
	}
	cancel()
	close(gate)
	v.holder.finish(ctx, <-v.holder.results)
	if v.serves(worst) || len(v.evictions()) != 0 {
		t.Errorf("a client that ends serves or evicts the victim: %v", v.evictions())
	}

	// The passes from before the restart do not count: two holders have gone.
	for _, peer := range peers[4:] {
		f.check(peer.StopSeeding(datasetInfoHash(worst)))
	}
	v.restart()
	v.at("45.34.1.1")
	v.follow(f.datasets)
	v.wantWaiting(worst, better.DatasetID)
}

func TestReplacementThatIsNoLongerWanted(t *testing.T) {
	t.Parallel()
	retire := func(f *holdFixture, id string) {
		f.datasets[slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == id })].Status = index.StatusRetired
	}
	// Never held, so its partial files are discarded.
	t.Run("partial", func(t *testing.T) {
		f := newHoldFixture(t, 14)
		f.peers(6)
		v, worst := f.full(evictionBudget)
		better := f.better(holdSize)
		v.client.cut = 3
		v.follow(f.datasets)
		if partials, err := v.store.PartialDatasets(); err != nil || !slices.Equal(partials, []string{better.DatasetID}) {
			t.Fatalf("partial downloads = %v, %v", partials, err)
		}
		if !v.holder.victims[worst] {
			t.Error("the victim's holders have no priority during the download")
		}
		v.client.cut = 0
		retire(f, better.DatasetID)
		v.follow(f.datasets)
		partials, err := v.store.PartialDatasets()
		if err != nil || len(partials) != 0 || v.holder.state.Replacement("feed") != "" || len(v.evictions()) != 0 || !v.serves(worst) {
			t.Errorf("partial downloads = %v, %v; evicted %v", partials, err, v.evictions())
		}
	})
	// Its files cannot be removed, but it does not keep its place.
	t.Run("not removable", func(t *testing.T) {
		f := newHoldFixture(t, 14)
		f.peers(6)
		v, _ := f.full(evictionBudget)
		better := f.better(holdSize)
		v.client.cut = 3
		v.follow(f.datasets)
		partial := filepath.Join(v.dir, "partial", better.DatasetID)
		f.check(os.RemoveAll(partial))
		if err := os.Symlink(t.TempDir(), partial); err != nil {
			t.Skip("cannot make a symbolic link here")
		}
		retire(f, better.DatasetID)
		v.follow(f.datasets)
		if got := v.holder.state.Replacement("feed"); got != "" {
			t.Errorf("staged replacement = %s", got)
		}
		wantReason(t, v.reasons(EventHoldProblem), better.DatasetID, "discard the partial download")
		// A restart tries a refused dataset again, with no pause.
		if at := v.holder.state.ReplacementGivenUp(better.DatasetID); !at.IsZero() {
			t.Errorf("given up at %v, want no pause", at)
		}
	})
	// Complete, but still in the reserve, so it is erased at once and the next
	// replacement gets the space.
	t.Run("complete", func(t *testing.T) {
		f, v, worst, better := stagedReplacement(t)
		retire(f, better.DatasetID)
		next := f.better(holdSize)
		v.feedCheck()
		v.wantWaiting(worst, next.DatasetID)
		if slices.Contains(v.folders(), better.DatasetID) || v.holder.seeding[better.DatasetID] {
			t.Error("the unwanted replacement is still held")
		}
		wantReason(t, v.reasons(EventDatasetErased), better.DatasetID, "it was staged in the reserve")
	})
	// A newer index that is not here may want it again. Three ways to not know: the
	// record of a newer index is here, the check failed, or none has ended yet.
	for _, why := range []string{"newer record", "failed check", "start"} {
		t.Run("complete, a newer index may exist, "+why, func(t *testing.T) {
			f, v, worst, better := stagedReplacement(t)
			retire(f, better.DatasetID)
			next := f.better(holdPiece) // it would fit in the reserve beside the first
			if why == "start" {
				v.restart()
				v.at("45.34.1.1")
			}
			hold := func() {
				log := heldLog{datasets: f.datasets, maybeOutdated: func() bool { return why == "newer record" }}
				if why == "newer record" {
					log.checked = f.clock.Now()
				}
				v.holder.check(context.Background(), log)
				v.settle()
			}
			hold()
			f.clock.Advance(replacementWait - time.Minute)
			hold()
			v.wantWaiting(worst, better.DatasetID)
			if slices.Contains(v.client.fetched, next.DatasetID) {
				t.Error("another replacement was downloaded into the reserve")
			}
			if why == "start" {
				v.feedCheck()
			} else {
				f.clock.Advance(time.Minute) // a record whose index nobody serves blocks nothing for ever
				hold()
			}
			v.wantWaiting(worst, next.DatasetID)
			if slices.Contains(v.folders(), better.DatasetID) {
				t.Error("it is still held after the wait")
			}
		})
	}
	// Its folder cannot be erased, but it is not served and does not keep its place.
	t.Run("complete, not removable", func(t *testing.T) {
		f, v, _, better := stagedReplacement(t)
		v.client.releaseErr = errors.New("still open")
		retire(f, better.DatasetID)
		v.feedCheck()
		record, _ := v.holder.state.Dataset(better.DatasetID)
		if record.Complete || v.serves(better.DatasetID) {
			t.Errorf("record = %+v, served %v", record, v.serves(better.DatasetID))
		}
		wantReason(t, v.reasons(EventHoldProblem), better.DatasetID, "erase the replacement that was given up")
		v.restart()
		v.at("45.34.1.1")
		v.feedCheck()
		if slices.Contains(v.folders(), better.DatasetID) {
			t.Error("the next start did not erase it")
		}
	})
	// A rescue would only fetch it again.
	t.Run("complete, too few holders", func(t *testing.T) {
		f, v, _, better := stagedReplacement(t)
		f.check(v.holder.state.SetHolderSamples(store.HolderSamples{
			DatasetID: better.DatasetID, Start: f.clock.Now().Add(-7 * day), Counts: make([]int, 7)}))
		retire(f, better.DatasetID)
		v.follow(f.datasets)
		if got := v.holder.state.Replacement("feed"); got != "" || !v.serves(better.DatasetID) {
			t.Errorf("staged replacement = %q, served %v; want an ordinary held dataset", got, v.serves(better.DatasetID))
		}
	})
	// Only a copy that has passed its check is worth keeping for its holders, and
	// after a restart that check has to end first.
	for _, damaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("too few holders, unchecked at a start, damaged %v", damaged), func(t *testing.T) {
			f, v, _, better := stagedReplacement(t)
			f.check(v.holder.state.SetHolderSamples(store.HolderSamples{
				DatasetID: better.DatasetID, Start: f.clock.Now().Add(-7 * day), Counts: make([]int, 7)}))
			v.holder.record(better.DatasetID, false)
			if damaged {
				f.check(os.WriteFile(filepath.Join(v.dir, better.DatasetID, "ab", "file"), make([]byte, holdSize-700), 0o600))
			}
			retire(f, better.DatasetID)
			v.restart()
			v.at("45.34.1.1")
			v.follow(f.datasets)
			if got := v.holder.state.Replacement("feed"); got != "" || slices.Contains(v.folders(), better.DatasetID) == damaged {
				t.Errorf("staged replacement = %q, on disk %v", got, v.folders())
			}
		})
	}
	// The reserve is free again, so it is an ordinary dataset before it is unwanted.
	t.Run("complete, outside the reserve", func(t *testing.T) {
		f, v, worst, better := stagedReplacement(t)
		v.requestDrop(worst)
		v.holder.applyDrops(context.Background())
		retire(f, better.DatasetID)
		v.follow(f.datasets)
		if got := v.holder.state.Replacement("feed"); got != "" || !v.serves(better.DatasetID) {
			t.Errorf("staged replacement = %q, served %v; want an ordinary held dataset", got, v.serves(better.DatasetID))
		}
	})
	// A delete has its own clock.
	t.Run("complete, deleted", func(t *testing.T) {
		f, v, _, better := stagedReplacement(t)
		i := slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == better.DatasetID })
		f.datasets[i].Status = index.StatusDeleted
		orders := map[string]string{better.DatasetID: strings.Repeat("a", 64)}
		v.holder.check(context.Background(), heldLog{datasets: f.datasets, orders: orders})
		v.settle()
		quarantined, err := v.store.QuarantinedDatasets()
		if err != nil || !slices.Equal(quarantined, []string{better.DatasetID}) || v.holder.state.Replacement("feed") != "" {
			t.Errorf("in quarantine: %v, %v; staged replacement = %q", quarantined, err, v.holder.state.Replacement("feed"))
		}
	})
}

// stagedReplacement returns a full volunteer whose replacement is complete in the
// reserve, and whose worst dataset has too few other holders to go.
func stagedReplacement(t *testing.T) (f *holdFixture, v *volunteer, worst string, better index.Dataset) {
	t.Helper()
	f = newHoldFixture(t, 14)
	peers := f.peers(6)
	v, worst = f.full(evictionBudget)
	for _, peer := range peers[4:] {
		f.check(peer.StopSeeding(datasetInfoHash(worst)))
	}
	better = f.better(holdSize)
	v.follow(f.datasets)
	v.wantWaiting(worst, better.DatasetID)
	return f, v, worst, better
}

// feedCheck runs the hold step after a feed check that completed.
func (v *volunteer) feedCheck() {
	v.f.t.Helper()
	v.holder.check(context.Background(), heldLog{
		datasets: v.f.datasets, checked: v.f.clock.Now(), maybeOutdated: func() bool { return false },
	})
	v.settle()
}

// Nobody serves the best replacement, so after a day of tries the next one is
// staged, and the first is not tried again before the others.
func TestReplacementThatNobodyServesIsGivenUp(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial files %v", partial), func(t *testing.T) {
			f := newHoldFixture(t, 14)
			f.peers(6)
			v, worst := f.full(evictionBudget)
			unserved := f.better(holdSize)
			if partial {
				v.client.cut = 3
				v.feedCheck()
				v.client.cut = 0
			}
			f.check(f.source.StopSeeding(datasetInfoHash(unserved.DatasetID)))
			v.feedCheck()
			next := f.better(holdSize)

			// Offline tries do not count, and a restart does not forget the others.
			for range 2 * replacementTries {
				v.follow(f.datasets)
			}
			before, _ := v.holder.state.ReplacementTries("feed")
			v.restart()
			v.at("45.34.1.1")
			for range replacementTries - before - 1 {
				v.feedCheck()
			}
			if got := v.holder.state.Replacement("feed"); got != unserved.DatasetID || slices.Contains(v.client.fetched, next.DatasetID) {
				t.Fatalf("staged replacement = %q before its last try, want %s", got, unserved.DatasetID)
			}
			v.feedCheck()
			if !slices.Contains(v.folders(), next.DatasetID) {
				t.Fatalf("the next replacement %s was not staged\nevents: %+v", next.DatasetID, v.events)
			}
			if partials, err := v.store.PartialDatasets(); err != nil || len(partials) != 0 {
				t.Errorf("partial downloads = %v, %v", partials, err)
			}
			wantReason(t, v.reasons(EventEvictionWaits), "", "dataset "+unserved.DatasetID+" is given up")
			v.audit() // the restart keeps the passes, but the pair may still wait for them
			v.feedCheck()
			if got := v.evictions(); !slices.Equal(got, []string{worst}) {
				t.Errorf("evicted %v, want %s\nwaits: %q", got, worst, v.reasons(EventEvictionWaits))
			}
		})
	}
}

// The replacement is complete, then damaged, and nobody serves the pieces it needs.
func TestDamagedReplacementThatNobodyServesIsGivenUp(t *testing.T) {
	t.Parallel()
	f, v, worst, better := stagedReplacement(t)
	f.check(f.source.StopSeeding(datasetInfoHash(better.DatasetID)))
	f.check(os.WriteFile(filepath.Join(v.dir, better.DatasetID, "ab", "file"), make([]byte, holdSize-700), 0o600))
	v.holder.damage(better)
	v.feedCheck()
	f.check(v.holder.state.SetReplacementTries("feed", replacementTries-1, holdSize))
	next := f.better(holdSize)
	v.feedCheck()
	v.wantWaiting(worst, next.DatasetID)
	if slices.Contains(v.folders(), better.DatasetID) {
		t.Error("the damaged replacement is still on disk")
	}
}

// The failed tries of the download do not count against a later repair.
func TestCompleteReplacementStartsTheCountAgain(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	peers := f.peers(6)
	v, worst := f.full(evictionBudget)
	for _, peer := range peers[4:] {
		f.check(peer.StopSeeding(datasetInfoHash(worst)))
	}
	better := f.better(holdSize)
	v.client.cut = 1
	v.feedCheck()
	f.check(v.holder.state.SetReplacementTries("feed", replacementTries-1, holdSize))
	v.client.cut = 0
	v.feedCheck()
	v.wantWaiting(worst, better.DatasetID)

	f.check(f.source.StopSeeding(datasetInfoHash(better.DatasetID)))
	f.check(os.WriteFile(filepath.Join(v.dir, better.DatasetID, "ab", "file"), make([]byte, holdSize-700), 0o600))
	v.holder.damage(better)
	for range 3 {
		v.feedCheck()
	}
	if got := v.holder.state.Replacement("feed"); got != better.DatasetID || !v.holder.damaged[better.DatasetID] {
		t.Errorf("staged replacement = %q after three failed repairs, want %s", got, better.DatasetID)
	}
}

// A rescue has begun the same download, and goes on with its partial files.
func TestGivenUpReplacementLeavesTheRescueItsFiles(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, _ := f.full(evictionBudget)
	better := f.better(holdSize)
	v.client.cut = 3
	v.follow(f.datasets)
	v.client.cut = 0
	f.check(f.source.StopSeeding(datasetInfoHash(better.DatasetID)))
	f.check(v.holder.state.SetRescue(store.Rescue{DatasetID: better.DatasetID, Joined: store.RescueJoining}))
	f.check(v.holder.state.SetReplacementTries("feed", replacementTries, holdSize))
	v.feedCheck()
	partials, err := v.store.PartialDatasets()
	if err != nil || !slices.Equal(partials, []string{better.DatasetID}) || v.holder.state.Replacement("feed") != "" {
		t.Errorf("partial downloads = %v, %v; staged replacement = %q", partials, err, v.holder.state.Replacement("feed"))
	}
}

// One new verified piece starts the count again.
func TestNewPieceKeepsTheReplacement(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, evictionBudget)
	v.follow(f.datasets)
	h := v.holder
	f.check(h.state.SetReplacement("feed", f.datasets[0].DatasetID))
	for _, step := range []struct{ verified, tries, most int64 }{
		{0, 1, 0}, {holdPiece, 0, holdPiece}, {holdPiece, 1, holdPiece}, {0, 2, holdPiece}, {2 * holdPiece, 0, 2 * holdPiece},
	} {
		h.tryCounts = true
		h.countReplacementTry(step.verified)
		if tries, most := h.state.ReplacementTries("feed"); tries != step.tries || most != step.most {
			t.Errorf("after %d verified bytes: %d tries and %d bytes, want %d and %d", step.verified, tries, most, step.tries, step.most)
		}
	}
}

// An index that a peer names can start a hold step at any moment of a try. A feed
// that publishes all the time must not keep the tries from counting.
func TestTryCountsWhenAPeerNamesANewerIndex(t *testing.T) {
	t.Parallel()
	for _, checkedFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("feed check first %v", checkedFirst), func(t *testing.T) {
			t.Parallel()
			f := newHoldFixture(t, 14)
			f.peers(6)
			v, _ := f.full(evictionBudget)
			better := f.better(holdSize)
			f.check(f.source.StopSeeding(datasetInfoHash(better.DatasetID)))
			// The try waits in results until settle, so both steps come before its end.
			for _, checked := range []bool{checkedFirst, !checkedFirst} {
				log := heldLog{datasets: f.datasets, maybeOutdated: func() bool { return false }}
				if checked {
					log.checked = f.clock.Now()
				}
				v.holder.check(context.Background(), log)
				if v.holder.jobs[better.DatasetID] == nil {
					t.Fatal("no try is running")
				}
			}
			v.settle()
			if tries, _ := v.holder.state.ReplacementTries("feed"); tries != 1 {
				t.Fatalf("%d tries, want 1", tries)
			}
			// One feed check allows one failed try.
			v.follow(f.datasets)
			if tries, _ := v.holder.state.ReplacementTries("feed"); tries != 1 {
				t.Errorf("%d tries after a try with no feed check, want 1", tries)
			}
		})
	}
}

// Bytes that fail the piece check are not progress. Counted, they would also hide
// the real progress after them.
func TestBadPiecesAreNoProgress(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, _ := f.full(evictionBudget)
	better := f.better(holdSize)
	v.client.cut = 3
	v.feedCheck()
	v.client.cut = 0
	before, _ := v.holder.state.ReplacementTries("feed")
	f.check(f.source.StopSeeding(datasetInfoHash(better.DatasetID)))
	v.client.trustPartial = true
	v.feedCheck()
	if tries, most := v.holder.state.ReplacementTries("feed"); tries != before+1 || most != 0 {
		t.Errorf("%d tries and %d bytes, want %d and 0", tries, most, before+1)
	}
}

// Its torrent file cannot be written, so its files are never asked for.
func TestReplacementWhoseMetadataCannotBeSavedIsGivenUp(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, _ := f.full(evictionBudget)
	better := f.better(holdSize)
	f.check(os.MkdirAll(filepath.Join(v.dir, "torrents", better.DatasetID+".torrent", "in the way"), 0o700))
	v.feedCheck()
	if tries, _ := v.holder.state.ReplacementTries("feed"); tries != 1 || v.holder.state.Replacement("feed") != better.DatasetID {
		t.Fatalf("%d tries of %q, want 1 of %s\nevents: %+v", tries, v.holder.state.Replacement("feed"), better.DatasetID, v.events)
	}
	f.check(v.holder.state.SetReplacementTries("feed", replacementTries-1, 0))
	next := f.better(holdSize)
	v.feedCheck()
	if !slices.Contains(v.folders(), next.DatasetID) {
		t.Errorf("the next replacement %s was not staged: %v", next.DatasetID, v.folders())
	}
}

// Junk that was given up takes its next turn after everything else, whatever it
// scores.
func TestGivenUpReplacementsTakeTurns(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, evictionBudget)
	v.follow(f.datasets)
	h, now := v.holder, f.clock.Now()
	var waiting []index.Dataset
	for range 3 {
		waiting = append(waiting, f.better(holdSize))
	}
	usage := store.DiskUsage{Datasets: map[string]int64{f.datasets[0].DatasetID: holdSize}}
	fill := place.Fill(place.FillInput{ClientID: v.opts.ClientID, Datasets: waiting, Budget: evictionBudget, Reserve: 2 * holdSize})
	next := func() string {
		replacement, _, _ := h.planReplacement(usage, fill, waiting, f.datasets[:1], 0, now)
		return replacement.DatasetID
	}
	want := func(what, id string) {
		t.Helper()
		if got := next(); got != id {
			t.Errorf("%s: replacement %q, want %q", what, got, id)
		}
	}
	var order []string
	for _, ago := range []time.Duration{9 * day, 8 * day, day} {
		id := next()
		if id == "" || slices.Contains(order, id) {
			t.Fatalf("replacement %q after %v", id, order)
		}
		order = append(order, id)
		f.check(h.state.SetReplacementGivenUp(id, now.Add(-ago)))
	}
	want("all given up", order[0])
	f.check(h.state.SetReplacementGivenUp(order[0], now))
	want("the first given up again", order[1])
	f.check(h.state.SetReplacementGivenUp(order[1], now))
	want("all given up in the last week", "")
	f.check(h.state.SetReplacementGivenUp(order[2], now.Add(day)))
	want("a clock that was set back", order[2])

	// One that cannot be staged does not hold back the next in turn.
	for i, ago := range []time.Duration{10 * day, 9 * day, 8 * day} {
		f.check(h.state.SetReplacementGivenUp(order[i], now.Add(-ago)))
	}
	size := &fill.Wanted[slices.IndexFunc(fill.Wanted, func(d index.Dataset) bool { return d.DatasetID == order[0] })].Size
	*size = 3 * holdSize
	want("the first does not fit", order[1])
	wantReason(t, v.reasons(EventEvictionWaits), "", "dataset "+order[0]+" has")
	*size = 2 * holdSize
	want("the first needs more victims than there are", order[1])
}

// The best dataset is larger than the free headroom, so the next one is staged.
func TestReplacementThatDoesNotFitIsPassedOver(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, worst := f.full(evictionBudget)
	large := f.better(2 * holdSize)
	next := f.better(holdSize)
	v.follow(f.datasets)
	if got := v.evictions(); !slices.Equal(got, []string{worst}) || !slices.Contains(v.folders(), next.DatasetID) || slices.Contains(v.client.fetched, large.DatasetID) {
		t.Errorf("evicted %v, held %v, waits %q", got, v.folders(), v.reasons(EventEvictionWaits))
	}
}

// After a start its torrent file is gone and nobody serves the metadata, so it can
// neither be served nor checked.
func TestReplacementThatCannotBeOpenedIsGivenUp(t *testing.T) {
	t.Parallel()
	f, v, worst, better := stagedReplacement(t)
	f.check(os.Remove(filepath.Join(v.dir, "torrents", better.DatasetID+".torrent")))
	v.restart()
	v.at("45.34.1.1")
	v.client.noMetadata = better.DatasetID
	v.feedCheck()
	if tries, _ := v.holder.state.ReplacementTries("feed"); tries != 1 || !slices.Contains(v.folders(), better.DatasetID) {
		t.Fatalf("%d tries, on disk %v\nevents: %+v", tries, v.folders(), v.events)
	}
	f.check(v.holder.state.SetReplacementTries("feed", replacementTries-1, 0))
	next := f.better(holdSize)
	v.feedCheck()
	v.wantWaiting(worst, next.DatasetID)
	if slices.Contains(v.folders(), better.DatasetID) {
		t.Error("the replacement that cannot be opened is still on disk")
	}
}

// Its delete is its own clock. Listed again, it is not passed over.
func TestDeletedReplacementIsNotPassedOver(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, _ := f.full(evictionBudget)
	better := f.better(holdSize)
	v.client.cut = 3
	v.follow(f.datasets)
	last := &f.datasets[len(f.datasets)-1]
	last.Status = index.StatusDeleted
	v.holder.check(context.Background(), heldLog{datasets: f.datasets, orders: map[string]string{better.DatasetID: strings.Repeat("a", 64)}})
	v.settle()
	if got := v.holder.state.Replacement("feed"); got != "" || !v.holder.state.ReplacementGivenUp(better.DatasetID).IsZero() {
		t.Errorf("staged replacement = %q, given up %v", got, v.holder.state.ReplacementGivenUp(better.DatasetID))
	}
}

// At a start it still waits to be opened when it is erased. When that fails, it must
// not be served from the queue either.
func TestErasedReplacementIsNotOpened(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("erase fails %v", fails), func(t *testing.T) {
			f, v, _, better := stagedReplacement(t)
			i := slices.IndexFunc(f.datasets, func(d index.Dataset) bool { return d.DatasetID == better.DatasetID })
			f.datasets[i].Status = index.StatusRetired
			v.restart()
			v.at("45.34.1.1")
			if fails {
				v.client.releaseErr = errors.New("still open")
			}
			v.feedCheck()
			record, _ := v.holder.state.Dataset(better.DatasetID)
			if got := v.reasons(EventHoldProblem); (len(got) != 0) != fails || slices.Contains(v.folders(), better.DatasetID) != fails ||
				record.Complete || v.serves(better.DatasetID) {
				t.Errorf("problems = %q, on disk %v, record %+v, served %v", got, v.folders(), record, v.serves(better.DatasetID))
			}
		})
	}
}

// Two victims make room for one replacement: one batch, and one check each.
func TestBatchStopsAtTheFirstFailedCheck(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("second fails %v", fails), func(t *testing.T) {
			f := newHoldFixture(t, 0)
			for range 24 {
				f.addSized("data", 6*holdPiece)
			}
			peers := f.peers(6)
			v, worst := f.full(137_000)
			better := f.better(holdSize)
			var checked []string
			v.client.onBlock = func(id, _ string) {
				if slices.Contains(checked, id) {
					return
				}
				if checked = append(checked, id); fails && len(checked) == 2 {
					for _, peer := range peers[4:] {
						f.check(peer.StopSeeding(datasetInfoHash(id)))
					}
				}
			}
			v.follow(f.datasets)
			evicted := v.evictions()
			if !slices.Contains(v.folders(), better.DatasetID) || len(checked) < 2 || checked[0] != worst || !slices.Contains(evicted, worst) {
				t.Fatalf("checked %v, evicted %v, waits %q", checked, evicted, v.reasons(EventEvictionWaits))
			}
			if fails && (!slices.Equal(evicted, []string{worst}) || !v.serves(checked[1])) {
				t.Errorf("evicted %v, want only %s, and %s served", evicted, worst, checked[1])
			}
			if !fails && (!slices.Equal(evicted, checked) || v.holder.state.Replacement("feed") != "") {
				t.Errorf("evicted %v, want the whole batch %v", evicted, checked)
			}
		})
	}
}

func TestNewCreditEpochBlocksEviction(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, evictionBudget)
	v.follow(f.datasets)
	f.clock.Advance(40 * day)
	limits := func() evictionLimits {
		t.Helper()
		limits, err := v.holder.evictionLimits(f.clock.Now())
		f.check(err)
		return limits
	}
	want := func(what string, credit int64, blocked bool) {
		t.Helper()
		got := limits()
		if !got.hasCredit || got.credit != credit || got.blockedUntil.After(f.clock.Now()) != blocked {
			t.Errorf("%s: %+v, want credit %d and blocked %v", what, got, credit, blocked)
		}
	}
	earned := int64(evictionBudget) * 40 / (20 * 7)
	want("after 40 days", earned, false)
	v.restart()
	v.follow(f.datasets)
	want("after a restart", earned, false)

	// Another feed in the same folder starts its own epoch, and only that one.
	v.holder.feed = "other"
	want("a second feed", 0, true)
	v.holder.feed = "feed"
	want("beside a second feed", earned, false)

	v.holder.opts.Budget *= 2
	want("after another budget", 0, true)
	f.clock.Advance(7 * day)
	want("a week later", 2*evictionBudget/20, false)

	// A lost ledger, also when another reader has found the loss first.
	f.check(os.Remove(filepath.Join(v.dir, "evictions")))
	_, err := v.store.LoadDurable(f.clock.Now())
	f.check(err)
	want("after losing the ledger", 0, true)
	f.clock.Advance(7 * day)
	want("a week later", 2*evictionBudget/20, false)
}

// A clock that is behind when an epoch starts must not end the block when it is
// corrected, whatever the epoch started for.
func TestClockBehindDoesNotEndTheBlock(t *testing.T) {
	t.Parallel()
	lose := func(v *volunteer) { v.f.check(os.Remove(filepath.Join(v.dir, "evictions"))) }
	for name, reset := range map[string]func(*volunteer){
		"budget":      func(v *volunteer) { v.holder.opts.Budget *= 2 },
		"lost ledger": lose,
		"loss found by another reader": func(v *volunteer) {
			lose(v)
			_, err := v.store.LoadDurable(v.f.clock.Now())
			v.f.check(err)
		},
		"damaged ledger": func(v *volunteer) {
			path := filepath.Join(v.dir, "evictions")
			contents, err := os.ReadFile(path)
			v.f.check(err)
			v.f.check(os.WriteFile(path, append(contents, "torn"...), 0o600))
		},
	} {
		for _, behind := range []time.Duration{9 * day, 39 * day, 50 * day} {
			for _, seen := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %v behind, limits read then %v", name, behind, seen), func(t *testing.T) {
					f := newHoldFixture(t, 1)
					v := f.volunteer(1, evictionBudget)
					v.follow(f.datasets)
					want := func(what string, blocked bool) (credit int64) {
						t.Helper()
						limits, err := v.holder.evictionLimits(f.clock.Now())
						f.check(err)
						if limits.blockedUntil.After(f.clock.Now()) != blocked {
							t.Errorf("%s: %+v, want blocked %v", what, limits, blocked)
						}
						return limits.credit
					}
					f.clock.Advance(40 * day)
					want("after 40 days", false)
					f.clock.Advance(-behind)
					reset(v)
					if seen {
						want("clock behind", true)
					}
					f.clock.Advance(behind)
					if credit := want("clock right again", true); credit != 0 {
						t.Errorf("credit of %d bytes from the time the clock was behind", credit)
					}
					f.clock.Advance(7*day - time.Second)
					want("before a week", true)
					f.clock.Advance(time.Second)
					want("a week later", false)
				})
			}
		}
	}
}

// A clock that ran far ahead for a while does not block eviction for as long.
func TestClockThatRanAheadBlocksOneWeek(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, evictionBudget)
	v.follow(f.datasets)
	f.clock.Advance(4000 * day)
	limits := func() evictionLimits {
		t.Helper()
		limits, err := v.holder.evictionLimits(f.clock.Now())
		f.check(err)
		return limits
	}
	limits()
	f.clock.Advance(-3960 * day)
	v.holder.opts.Budget *= 2
	if got := limits(); !got.blockedUntil.Equal(time.Unix(f.clock.Now().Add(7*day).Unix(), 0)) {
		t.Errorf("limits = %+v, want a block of 7 days", got)
	}
	f.clock.Advance(7 * day)
	if got := limits(); got.blockedUntil.After(f.clock.Now()) || got.credit == 0 {
		t.Errorf("a week later: %+v, want no block", got)
	}
}

// Fill and the rescue must not both charge for it, or too much is evicted.
func TestStagedReplacementIsAlsoARescue(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, worst := f.full(evictionBudget)
	better := f.better(holdSize)
	v.client.cut = 3
	v.follow(f.datasets)
	victims := maps.Clone(v.holder.victims)
	f.check(v.holder.state.SetRescue(store.Rescue{DatasetID: better.DatasetID, Joined: store.RescueJoining}))
	v.follow(f.datasets)
	if got := v.summary(); got.RescuesNoRoom != 0 || !victims[worst] || !maps.Equal(v.holder.victims, victims) {
		t.Errorf("victims = %v, before the rescue %v; summary %+v", v.holder.victims, victims, got)
	}
	v.client.cut = 0
	for range 3 {
		v.follow(f.datasets)
	}
	if got := v.evictions(); !slices.Equal(got, []string{worst}) || !v.serves(better.DatasetID) {
		t.Errorf("evicted %v, want only %s", got, worst)
	}
}

// More would be evicted for it than it needs.
func TestReplacementSmallerThanItsEntryIsRefused(t *testing.T) {
	t.Parallel()
	for _, cached := range []bool{false, true} {
		t.Run(fmt.Sprintf("metadata cached %v", cached), func(t *testing.T) { smallReplacement(t, cached) })
	}
}

func smallReplacement(t *testing.T, cached bool) {
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, worst := f.full(evictionBudget)
	better := f.better(holdSize - 100)
	f.datasets[len(f.datasets)-1].Size = holdSize
	if cached {
		torrent, err := v.client.FetchMetadata(context.Background(), datasetInfoHash(better.DatasetID))
		f.check(err)
		f.check(v.store.SaveDatasetTorrent(better.DatasetID, torrent.Metadata))
	}
	v.follow(f.datasets)
	v.follow(f.datasets)
	if len(v.evictions()) != 0 || slices.Contains(v.folders(), better.DatasetID) || !v.serves(worst) {
		t.Errorf("evicted %v, held %v", v.evictions(), v.folders())
	}
	wantReason(t, v.reasons(EventHoldProblem), better.DatasetID, "nothing is evicted for it")
}

// The file in torrents/ is lost while a complete replacement waits. The open torrent
// still tells its size, and without that nothing is evicted for it.
func TestReplacementWhoseTorrentFileIsLost(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		tooSmall bool
		openErr  error
		evicts   bool
	}{
		{name: "right size", evicts: true},
		{name: "smaller than its entry", tooSmall: true},
		{name: "size unknown", openErr: errors.New("no metadata")},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newHoldFixture(t, 14)
			peers := f.peers(6)
			v, worst := f.full(evictionBudget)
			for _, peer := range peers[4:] {
				f.check(peer.StopSeeding(datasetInfoHash(worst)))
			}
			better := f.better(holdSize - 100)
			v.follow(f.datasets)
			v.wantWaiting(worst, better.DatasetID)

			for _, peer := range peers[4:] {
				_, err := peer.Seed(context.Background(), filepath.Join(f.root, f.name(worst)), holdPiece)
				f.check(err)
			}
			f.clock.Advance(maxEvictionRetry)
			v.audit()
			f.check(os.Remove(filepath.Join(v.dir, "torrents", better.DatasetID+".torrent")))
			if test.tooSmall {
				f.datasets[len(f.datasets)-1].Size = holdSize
			}
			v.client.metadataErr = test.openErr
			v.follow(f.datasets)
			if got := v.evictions(); slices.Equal(got, []string{worst}) != test.evicts || !test.evicts && len(got) != 0 {
				t.Errorf("evicted %v, want an eviction of %s: %v\nwaits: %q", got, worst, test.evicts, v.reasons(EventEvictionWaits))
			}
			if !test.evicts && !v.serves(worst) {
				t.Error("the victim is not served")
			}
			if test.openErr != nil {
				wantReason(t, v.reasons(EventEvictionWaits), worst, "replacement not yet downloaded and verified")
			}
		})
	}
}

// The volunteer's own drop ends the check. It is no problem, and no eviction.
func TestDropEndsTheStopAndCheck(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	peers := f.peers(6)
	v, worst := f.full(evictionBudget)
	f.better(holdSize)
	gate := make(chan struct{})
	v.untilStopped(gate)
	handoff := v.requestDrop(worst)
	v.holder.applyDrops(context.Background())
	for _, peer := range peers { // no answer, so the end of the job is an error
		f.check(peer.StopSeeding(datasetInfoHash(worst)))
	}
	close(gate)
	v.settle()
	v.wantAnswer(handoff, store.DropAnswer{Found: true, Freed: holdSize})
	if got := v.evictions(); len(got) != 0 || slices.Contains(v.folders(), worst) {
		t.Errorf("evicted %v, on disk %v", got, v.folders())
	}
	if got := v.reasons(EventHoldProblem); len(got) != 0 {
		t.Errorf("problems = %q", got)
	}
}

func TestOnlyAServedDatasetIsAVictim(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, evictionBudget)
	v.follow(f.datasets)
	ranked := f.ranked(v.opts.ClientID)
	want := func(ids ...string) {
		t.Helper()
		if got := idsOf(v.holder.evictable(f.datasets)); !slices.Equal(got, ids) {
			t.Errorf("victims = %v, want %v", got, ids)
		}
	}
	want(ranked[1], ranked[0])
	delete(v.holder.seeding, ranked[1])
	want(ranked[0])
	v.holder.stopped = &stopCheck{dataset: index.Dataset{DatasetID: ranked[1]}}
	want(ranked[1], ranked[0])

	// Only the victim is left out of the holder samples.
	delete(v.holder.seeding, ranked[0])
	before := v.holder.state.HolderSamples(ranked[1])
	for range 15 {
		f.clock.Advance(day)
		v.holder.sampleHolders(context.Background())
		v.settle()
	}
	if after := v.holder.state.HolderSamples(ranked[1]); !reflect.DeepEqual(after, before) || len(v.holder.state.HolderSamples(ranked[0]).Counts) == 0 {
		t.Errorf("samples of the victim %+v, before %+v; of the other %+v", after, before, v.holder.state.HolderSamples(ranked[0]))
	}
}

func TestVictimsFreeTheSpaceOnDisk(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 2)
	v := f.volunteer(1, evictionBudget)
	better := f.better(holdSize)
	usage := store.DiskUsage{Datasets: map[string]int64{f.datasets[0].DatasetID: 4000, f.datasets[1].DatasetID: holdSize}}
	if victims, freed := v.holder.chooseVictims(better, f.datasets[:2], usage, 5000); len(victims) != 2 || freed != 4000+holdSize {
		t.Errorf("%d victims free %d bytes", len(victims), freed)
	}
}

// Six holders passed, but the round could not read this client's own copy.
func TestCheckThatEndsWithAnErrorCountsNothing(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, worst := f.full(evictionBudget)
	better := f.better(holdSize)
	gate := make(chan struct{})
	v.untilStopped(gate)
	close(gate)
	result := <-v.holder.results
	if len(result.audits) != 6 || result.err != nil {
		t.Fatalf("%d audits, %v", len(result.audits), result.err)
	}
	result.err = errors.New("read error")
	v.holder.finish(context.Background(), result)
	v.settle()
	v.wantWaiting(worst, better.DatasetID)
	wantReason(t, v.reasons(EventHoldProblem), worst, "read error")
}

// Its partial folder is a link, which is never followed or removed, so the next
// replacement takes its turn.
func TestRefusedReplacementLeavesTheReserve(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, worst := f.full(evictionBudget)
	f.better(holdSize)
	f.better(holdSize)
	ranked := f.ranked(v.opts.ClientID)
	newest := idsOf(f.datasets[len(f.datasets)-2:])
	ranked = slices.DeleteFunc(ranked, func(id string) bool { return !slices.Contains(newest, id) })
	if err := os.Symlink(t.TempDir(), filepath.Join(v.dir, "partial", ranked[0])); err != nil {
		t.Skip("cannot make a symbolic link here")
	}
	for range 3 {
		v.follow(f.datasets)
	}
	if !slices.Equal(v.evictions(), []string{worst}) || !slices.Contains(v.folders(), ranked[1]) || slices.Contains(v.client.fetched, ranked[0]) {
		t.Errorf("evicted %v, held %v, fetched %v, problems %q", v.evictions(), v.folders(), v.client.fetched, v.reasons(EventHoldProblem))
	}
}

// The client's own copy of the worst dataset turns out to be damaged. The next
// victim gets its check, and that one is not cut short.
func TestDamagedVictimLeavesTheNextCheckAlone(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, 14)
	f.peers(6)
	v, worst := f.full(evictionBudget)
	ranked := f.ranked(v.opts.ClientID)
	next := ranked[slices.Index(ranked, worst)-1]
	f.better(holdSize)
	f.better(holdSize)
	gate := make(chan struct{})
	v.untilStopped(gate)
	close(gate)
	result := <-v.holder.results
	if result.dataset.DatasetID != worst {
		t.Fatalf("checked %s first, want %s", result.dataset.DatasetID, worst)
	}
	result.err = swarm.ErrPieceMismatch
	v.holder.finish(context.Background(), result)
	if v.holder.stopped == nil || v.holder.stopped.dataset.DatasetID != next || v.holder.seeding[next] {
		t.Fatalf("the check of %s is not running: %+v", next, v.holder.stopped)
	}
	v.settle()
	if got := v.evictions(); !slices.Equal(got, []string{next}) {
		t.Errorf("evicted %v, want %s", got, next)
	}
}
