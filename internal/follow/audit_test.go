package follow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// peer adds a client at ip that seeds and announces every dataset.
func (f *holdFixture) peer(ip string, behavior swarm.FakeBlockBehavior) *swarm.FakeClient {
	f.t.Helper()
	client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.root, Port: 43001, IP: ip})
	client.SetBlockBehavior(behavior)
	for _, dataset := range f.datasets {
		_, err := client.Seed(context.Background(), filepath.Join(f.root, dataset.Name), holdPiece)
		f.check(err)
		f.check(client.Announce(context.Background(), datasetInfoHash(dataset.DatasetID)))
	}
	return client
}

// audit runs every audit round due now.
func (v *volunteer) audit() {
	v.f.t.Helper()
	v.holder.startAudits(context.Background())
	v.settle()
}

func (v *volunteer) wantVerified(id string, want int) {
	v.f.t.Helper()
	count, covered := v.holder.ledger.VerifiedHolders(datasetInfoHash(id), v.f.clock.Now())
	if count.Int() != want || !covered {
		v.f.t.Errorf("verified holders = %d, covered %v, want %d\nevents: %+v", count.Int(), covered, want, v.events)
	}
}

func (v *volunteer) tally(id string) audit.Tally {
	return v.holder.ledger.Tallies()[datasetInfoHash(id)]
}

func TestFollowerCountsVerifiedHolders(t *testing.T) {
	f := newHoldFixture(t, 2)
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	f.peer("45.33.1.2", swarm.FakeBlockHonest)
	f.peer("45.33.2.1", swarm.FakeBlockHonest)
	bad := f.peer("45.33.3.1", swarm.FakeBlockWrongBytes)
	f.peer("192.168.0.9", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	ranked := f.ranked(v.opts.ClientID)
	worst := ranked[len(ranked)-1]
	if got := v.summary(); got.WorstHeld != "" {
		t.Errorf("a summary before anything is held names %s", got.WorstHeld)
	}

	v.audit()
	for _, id := range ranked {
		v.wantVerified(id, 2)
		if got := v.tally(id); got.Passed != 2 || got.Failed != 1 || got.NoAnswer != 0 {
			t.Errorf("tally = %+v", got)
		}
	}
	if got := len(bad.BlockRequests()); got != 2 {
		t.Errorf("the peer with wrong bytes was asked %d times for two datasets", got)
	}
	v.follow(f.datasets)
	if got := v.summary(); got.WorstHeld != worst || got.VerifiedHolders != 2 {
		t.Errorf("summary = %+v, want 2 verified holders of %s", got, worst)
	}

	// Nothing more is due, before a restart or after it.
	v.audit()
	v.restart()
	v.follow(f.datasets)
	v.audit()
	v.wantVerified(worst, 2)
	if got := len(bad.BlockRequests()); got != 2 {
		t.Errorf("%d requests after a restart, want still 2", got)
	}
	f.clock.Advance(audit.PriorityInterval)
	v.audit()
	if got := len(bad.BlockRequests()); got != 4 {
		t.Errorf("%d requests after six hours, want 4", got)
	}

	v.stop()
	f.check(os.Remove(filepath.Join(v.dir, "state")))
	v.start()
	v.follow(f.datasets)
	v.follow(f.datasets)
	if got := v.summary(); got.WorstHeld != worst || got.VerifiedHolders != 0 {
		t.Errorf("summary after losing the ledger = %+v, want no verified holders", got)
	}
}

func TestSilentPeerIsAskedAgainOnce(t *testing.T) {
	f := newHoldFixture(t, 1)
	silent := f.peer("45.33.1.1", swarm.FakeBlockSilent)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	started := f.clock.Now()
	v.holder.startAudits(context.Background())
	// The timer of the lookup is as long as the retry's, and still there.
	waiting := func() (timers int) {
		f.clock.mu.Lock()
		defer f.clock.mu.Unlock()
		for _, timer := range f.clock.timers {
			if !timer.fired && timer.after == audit.RetryDelay && !timer.at.Before(started.Add(audit.RetryDelay)) {
				timers++
			}
		}
		return timers
	}
	for deadline := time.Now().Add(30 * time.Second); len(silent.BlockRequests()) == 0 || waiting() < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no retry is waiting after %d requests", len(silent.BlockRequests()))
		}
	}
	f.clock.Advance(audit.RetryDelay)
	v.settle()
	requests := silent.BlockRequests()
	if len(requests) != 2 || requests[0] == requests[1] {
		t.Errorf("requests = %+v, want two different blocks", requests)
	}
	if f.clock.Now().Sub(started) < audit.RetryDelay {
		t.Error("the retry did not wait")
	}
	id := f.datasets[0].DatasetID
	v.wantVerified(id, 0)
	if got := v.tally(id); got.NoAnswer != 1 {
		t.Errorf("tally = %+v", got)
	}
}

func TestFollowerDoesNotCountItself(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.holder.ownAddresses = ownAddresses("192.168.1.2")
	v.follow(f.datasets)
	// The client's own public address comes back from the DHT.
	v.client.SetIP("45.33.1.1")
	f.check(v.client.Announce(context.Background(), datasetInfoHash(id)))
	v.audit()
	v.wantVerified(id, 0)

	// From now on its whole network group is known to be its own, also after a
	// restart. So nothing is taken off the count.
	v.restart()
	v.holder.ownAddresses = ownAddresses("192.168.1.2")
	v.follow(f.datasets)
	neighbour := f.peer("45.33.1.2", swarm.FakeBlockHonest)
	f.peer("45.33.2.1", swarm.FakeBlockHonest)
	f.clock.Advance(audit.PriorityInterval)
	v.audit()
	v.wantVerified(id, 1)
	if got := neighbour.BlockRequests(); len(got) != 0 {
		t.Errorf("a peer in the client's own group was asked %d times", len(got))
	}
}

// Until the client knows its public address, one group that passed may be its own.
func TestCountIsOneLowerWhileTheAddressIsUnknown(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	for n := range 6 {
		f.peer(fmt.Sprintf("45.33.%d.1", n), swarm.FakeBlockHonest)
	}
	v := f.volunteer(1, roomForAll)
	v.holder.ownAddresses = ownAddresses("192.168.1.2")
	v.follow(f.datasets)
	v.audit()
	v.wantVerified(id, 5)
	v.follow(f.datasets)
	if got := v.summary(); got.VerifiedHolders != 5 {
		t.Errorf("summary = %+v, want 5 verified holders", got)
	}
}

// No other block exists, so the same one is asked for again.
func TestDatasetOfOneBlockIsAudited(t *testing.T) {
	f := newHoldFixture(t, 0)
	id := f.addSized("data", holdPiece).DatasetID
	peer := f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.audit()
	f.clock.Advance(audit.RefreshAge)
	v.audit()
	f.clock.Advance(2 * 24 * time.Hour)
	v.wantVerified(id, 1)
	block := swarm.BlockRequest{InfoHash: datasetInfoHash(id), Length: holdPiece}
	if got := peer.BlockRequests(); !slices.Equal(got, []swarm.BlockRequest{block, block}) {
		t.Errorf("requests = %+v, want the only block twice", got)
	}
}

func TestDamagedLocalCopyIsNotBlamedOnThePeer(t *testing.T) {
	for name, damage := range map[string]func(path string, size int) error{
		"changed": func(path string, size int) error {
			return os.WriteFile(path, bytes.Repeat([]byte{'x'}, size), 0o600)
		},
		"short":   func(path string, _ int) error { return os.Truncate(path, 0) },
		"missing": func(path string, _ int) error { return os.Remove(path) },
		"folder":  func(path string, _ int) error { return errors.Join(os.Remove(path), os.Mkdir(path, 0o700)) },
		"linked": func(path string, _ int) error {
			return errors.Join(os.Rename(path, path+".moved"), os.Symlink(path+".moved", path))
		},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "linked" && runtime.GOOS == "windows" {
				t.Skip("symlinks need a privilege on Windows")
			}
			f := newHoldFixture(t, 1)
			id := f.datasets[0].DatasetID
			f.peer("45.33.1.1", swarm.FakeBlockHonest)
			v := f.volunteer(1, roomForAll)
			v.follow(f.datasets)
			for name, size := range map[string]int{"manifest": 700, "ab/file": holdSize - 700} {
				f.check(damage(filepath.Join(v.dir, id, name), size))
			}
			v.holder.checking = true // other datasets are still being opened
			// Damage takes the dataset out of service at once, before any repair.
			reported, emit := false, v.holder.emit
			v.holder.emit = func(event Event) {
				emit(event)
				if reported || event.DatasetID != id {
					return
				}
				reported = true
				if name == "linked" {
					return // refused first, then taken out of service
				}
				if v.holder.seeding[id] || v.stateComplete(id) {
					t.Error("the damaged dataset is still held when it is reported")
				}
			}
			v.audit()
			v.wantVerified(id, 0)
			if got := v.tally(id); got.Failed != 0 || got.Passed != 0 {
				t.Errorf("tally = %+v, want nothing against the peer", got)
			}
			switch name {
			case "linked":
				wantReason(t, v.reasons(EventHoldProblem), id, "left alone and not seeded")
			case "folder": // only the volunteer can clear the way
				wantReason(t, v.reasons(EventDatasetDamaged), id, "could not be repaired yet")
			default: // repaired from the peer
				wantReason(t, v.reasons(EventDatasetDamaged), id, "failed its piece check")
				v.holder.checking = false
				v.follow(f.datasets)
				v.holder.saveState()
				v.wantHeld(id)
				return
			}
			if v.holder.seeding[id] {
				t.Error("the damaged dataset is still seeded")
			}
			saved, err := v.store.LoadState()
			f.check(err)
			if record, ok := saved.Dataset(id); !ok || record.Complete {
				t.Errorf("the damaged dataset is saved as %+v", record)
			}
		})
	}
}

// A drop or a delete ends the audit round of its dataset, so the round holds up
// neither the erase nor the quarantine, and the files that went are not damage.
func TestTakingADatasetAwayEndsItsAudits(t *testing.T) {
	for _, how := range []string{"drop", "delete"} {
		t.Run(how, func(t *testing.T) {
			f := newOrderFixture(t, 1)
			id := f.datasets[0].DatasetID
			silent := f.peer("45.33.1.1", swarm.FakeBlockSilent)
			v := f.volunteer(1, roomForAll)
			v.apply(f)
			v.holder.startAudits(context.Background())
			for deadline := time.Now().Add(30 * time.Second); len(silent.BlockRequests()) == 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("no audit started")
				}
			}
			// The round now waits for its retry, and the clock stands still.
			if how == "drop" {
				handoff := v.requestDrop(id)
				v.holder.applyDrops(context.Background())
				v.settle()
				v.wantAnswer(handoff, store.DropAnswer{Found: true, Freed: holdSize})
			} else {
				f.delete(id)
				v.apply(f)
				v.wantQuarantined(id)
			}
			if v.holder.seeding[id] || v.holder.refused[id] || v.holder.auditing {
				t.Errorf("seeding %v, refused %v, auditing %v", v.holder.seeding[id], v.holder.refused[id], v.holder.auditing)
			}
			if got := v.reasons(EventHoldProblem); len(got) != 0 {
				t.Errorf("problems = %q", got)
			}
		})
	}
}

// The round itself ended well, but a link appeared while it ran.
func TestLinkMadeDuringAnAuditRound(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.holder.startJob(context.Background(), id)
	f.check(os.Symlink(f.root, filepath.Join(v.dir, id, "link")))
	v.holder.finishAudit(context.Background(), holdResult{kind: roundDone, dataset: index.Dataset{DatasetID: id}})
	v.settle()
	if record, _ := v.holder.state.Dataset(id); v.holder.seeding[id] || record.Complete {
		t.Errorf("seeding %v, recorded as %+v", v.holder.seeding[id], record)
	}
	wantReason(t, v.reasons(EventHoldProblem), id, "left alone and not seeded")
}

// The folder cannot be read any more, so neither can its size.
func TestDamageIsRecordedInAnUnreadableFolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folder permissions that hold")
	}
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.holder.startJob(context.Background(), id)
	v.holder.emit = func(Event) {} // the fixture measures the folder at every event
	folder := filepath.Join(v.dir, id, "ab")
	f.check(os.Chmod(folder, 0))
	defer os.Chmod(folder, 0o700)
	v.holder.finishAudit(context.Background(), holdResult{kind: roundDone, dataset: index.Dataset{DatasetID: id}, err: swarm.ErrPieceMismatch})
	v.settle()
	saved, err := v.store.LoadState()
	f.check(err)
	if record, ok := saved.Dataset(id); v.holder.seeding[id] || !ok || record.Complete {
		t.Errorf("seeding %v, saved as %+v", v.holder.seeding[id], record)
	}
}

// stoppingClient stops the follower as soon as a peer has answered.
type stoppingClient struct {
	swarm.FollowerClient
	stop func()
}

func (c stoppingClient) RequestBlock(ctx context.Context, infoHash [20]byte, peer string, index, begin, length int) ([]byte, error) {
	defer c.stop()
	return c.FollowerClient.RequestBlock(ctx, infoHash, peer, index, begin, length)
}

func TestResultsCountWhenTheClientStops(t *testing.T) {
	for _, damaged := range []bool{false, true} {
		f := newHoldFixture(t, 1)
		id := f.datasets[0].DatasetID
		peer := f.peer("45.33.1.1", swarm.FakeBlockHonest)
		v := f.volunteer(1, roomForAll)
		v.follow(f.datasets)
		v.audit()
		v.wantVerified(id, 1)

		// The peer or this client's own copy goes bad before the renewal.
		f.clock.Advance(audit.RefreshAge)
		if damaged {
			for name, size := range map[string]int{"manifest": 700, "ab/file": holdSize - 700} {
				f.check(os.WriteFile(filepath.Join(v.dir, id, name), bytes.Repeat([]byte{'x'}, size), 0o600))
			}
		} else {
			peer.SetBlockBehavior(swarm.FakeBlockWrongBytes)
		}
		ctx, cancel := context.WithCancel(context.Background())
		v.holder.client = stoppingClient{v.client, cancel}
		v.holder.startAudits(ctx)
		for v.holder.running > 0 {
			v.holder.finish(ctx, <-v.holder.results)
		}
		saved, err := v.store.LoadState()
		f.check(err)
		record, _ := saved.Dataset(id)
		if passes := len(saved.AuditLedger().Passes()); record.Complete == damaged || (passes == 1) != damaged {
			t.Errorf("damaged %v: saved as %+v with %d passes", damaged, record, passes)
		}
	}
}

func TestOwnAddressCountsWhenTheClientStops(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := datasetInfoHash(f.datasets[0].DatasetID)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.client.SetIP("45.33.1.1")
	f.check(v.client.Announce(context.Background(), id))
	own, err := v.client.FindPeers(context.Background(), id)
	f.check(err)
	local, err := v.holder.openLocal(id)
	f.check(err)
	defer local.root.Close()
	ctx, cancel := context.WithCancel(context.Background())
	v.holder.client = stoppingClient{v.client, cancel}
	for _, address := range own {
		if peer := netip.MustParseAddrPort(address); peer.Addr() == netip.MustParseAddr("45.33.1.1") {
			if result, err := v.holder.auditPeer(ctx, local, peer); err != nil || !errors.Is(result.Err, swarm.ErrOwnAddress) {
				t.Errorf("got %+v, %v, want ErrOwnAddress as the result", result, err)
			}
			return
		}
	}
	t.Fatalf("the client's own address is not in %v", own)
}

func TestLinkedFolderIsNotOpened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, err := openFolder(link); !errors.Is(err, store.ErrOutside) {
		t.Errorf("got %v, want ErrOutside", err)
	}
}

func TestFolderGoneDuringARoundMayBeFetchedAgain(t *testing.T) {
	for _, cause := range []error{swarm.ErrPieceMismatch, store.ErrOutside} {
		f := newHoldFixture(t, 1)
		id := f.datasets[0].DatasetID
		v := f.volunteer(1, roomForAll)
		v.follow(f.datasets)
		v.holder.startJob(context.Background(), id)
		f.check(os.RemoveAll(filepath.Join(v.dir, id)))
		v.holder.finishAudit(context.Background(), holdResult{kind: roundDone, dataset: index.Dataset{DatasetID: id}, err: cause})
		if v.holder.seeding[id] || v.holder.refused[id] {
			t.Errorf("%v: seeding %v, refused %v", cause, v.holder.seeding[id], v.holder.refused[id])
		}
		v.follow(f.datasets)
		v.wantHeld(id)
	}
}

// A delete ends the round, and the dataset is listed again before its result.
func TestDamageFoundBeforeADeleteWasUndoneCounts(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.holder.startJob(context.Background(), id)
	v.holder.takenDown[id] = true
	v.holder.finishAudit(context.Background(), holdResult{kind: roundDone, dataset: index.Dataset{DatasetID: id}, err: swarm.ErrPieceMismatch})
	v.settle()
	wantReason(t, v.reasons(EventDatasetDamaged), id, "failed its piece check")
	// The files are good, so the repair only has to check them.
	if got := v.reasons(EventDatasetRepaired); len(got) != 1 {
		t.Errorf("repaired %q, want one report", got)
	}
	v.wantHeld(id)
}

// The erase of a dropped dataset may fail, so the damage must be on record.
func TestDamageInADroppedDatasetIsRecorded(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	ended := holdResult{kind: roundDone, dataset: index.Dataset{DatasetID: id}, err: swarm.ErrPieceMismatch}
	v.holder.startJob(context.Background(), id)
	v.holder.drops = map[string]struct{}{id: {}}
	// The client is stopping, so nothing is erased.
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	v.holder.finishAudit(stopped, ended)
	saved, err := v.store.LoadState()
	f.check(err)
	if record, ok := saved.Dataset(id); !ok || record.Complete || v.holder.seeding[id] {
		t.Errorf("saved as %+v, seeding %v", record, v.holder.seeding[id])
	}

	// A folder that is gone gets no new record.
	v.holder.state.RemoveRecord("dataset", id)
	f.check(os.RemoveAll(filepath.Join(v.dir, id)))
	v.holder.startJob(context.Background(), id)
	v.holder.finishAudit(stopped, ended)
	if record, ok := v.holder.state.Dataset(id); ok {
		t.Errorf("a dataset that is gone is recorded as %+v", record)
	}
}

func TestDroppedDatasetGetsNoRound(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.holder.drops = map[string]struct{}{f.datasets[0].DatasetID: {}}
	v.holder.startAudits(context.Background())
	if v.holder.auditing {
		t.Error("a dropped dataset is audited")
	}
}

func TestRecordAfterAFailedSaveIsNotPutOff(t *testing.T) {
	f := newHoldFixture(t, 2)
	bad, other := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.holder.checking = true
	v.holder.saveState()

	// A folder in the place of the state file makes the save fail.
	state := filepath.Join(v.dir, "state")
	f.check(os.Rename(state, state+".kept"))
	f.check(os.MkdirAll(filepath.Join(state, "x"), 0o700))
	v.holder.record(bad, false)
	wantReason(t, v.reasons(EventHoldProblem), "", "save the state file")
	f.check(os.RemoveAll(state))
	f.check(os.Rename(state+".kept", state))

	v.holder.record(other, true)
	saved, err := v.store.LoadState()
	f.check(err)
	if record, ok := saved.Dataset(bad); !ok || record.Complete {
		t.Errorf("saved as %+v", record)
	}
}

// A round whose start could not be saved runs as soon as a save succeeds, with the
// renewals it had.
func TestFailedSaveDoesNotSkipTheRound(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	peer := f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.audit()
	f.clock.Advance(audit.RefreshAge)
	v.holder.updateLedger(f.clock.Now()) // so that the round's start is the next save
	before := v.tally(id)

	state := filepath.Join(v.dir, "state")
	f.check(os.Rename(state, state+".kept"))
	f.check(os.MkdirAll(filepath.Join(state, "x"), 0o700))
	for range 2 {
		v.audit()
	}
	if got := v.tally(id); got != before || !v.holder.ledger.Passes()[0].Renewed.IsZero() {
		t.Errorf("tally = %+v, passes %+v, want no round on record", got, v.holder.ledger.Passes())
	}
	if got := v.reasons(EventHoldProblem); len(got) != 1 {
		t.Errorf("problems = %q, want one: no round is tried while a save is due", got)
	}
	f.check(os.RemoveAll(state))
	f.check(os.Rename(state+".kept", state))
	v.holder.saveAgain()
	saved, err := v.store.LoadState()
	f.check(err)
	if got := saved.AuditLedger().Tallies()[datasetInfoHash(id)]; got != before {
		t.Errorf("saved tally = %+v, want %+v", got, before)
	}
	v.audit()
	if got := len(peer.BlockRequests()); got != 2 {
		t.Errorf("%d requests, want the renewal as the second", got)
	}
}

func TestAuditsOfADatasetThatIsGoneAreForgotten(t *testing.T) {
	f := newHoldFixture(t, 2)
	gone, kept := f.datasets[0].DatasetID, f.datasets[1].DatasetID
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.audit()
	v.requestDrop(gone)
	v.holder.applyDrops(context.Background())
	v.settle()
	v.wantVerified(kept, 1)
	saved, err := v.store.LoadState()
	f.check(err)
	for _, ledger := range []*audit.Ledger{v.holder.ledger, saved.AuditLedger()} {
		if passes := ledger.Passes(); len(ledger.Tallies()) != 1 || len(passes) != 1 || passes[0].DatasetID != datasetInfoHash(kept) {
			t.Errorf("tallies %+v, passes %+v, want only those of %s", ledger.Tallies(), passes, kept)
		}
	}
}

// The folder can go while a round is running, so a result can come after it.
func TestLateResultOfADatasetThatIsGoneIsNotRecorded(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.audit()
	late := holdResult{kind: audited, audit: audit.Result{
		Outcome: audit.Pass, Peer: "45.33.2.1:1", DatasetID: datasetInfoHash(id), Time: f.clock.Now(),
	}}
	v.holder.finishAudit(context.Background(), late)
	v.wantVerified(id, 2)
	v.holder.forget(id)
	v.holder.finishAudit(context.Background(), late)
	if ledger := v.holder.ledger; len(ledger.Tallies()) != 0 || len(ledger.Passes()) != 0 {
		t.Errorf("tallies %+v, passes %+v, want none", ledger.Tallies(), ledger.Passes())
	}
}

// After a crash in the middle, the restored folder would vouch for old audits.
func TestRestoreForgetsTheAuditsFirst(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.audit()
	if err := v.holder.restore(id); err == nil {
		t.Fatal("restored a dataset that is not in quarantine")
	}
	saved, err := v.store.LoadState()
	f.check(err)
	if got := saved.AuditLedger().Tallies(); len(got) != 0 {
		t.Errorf("saved tallies = %+v, want none", got)
	}
}

// steppingClock moves on by half an hour at every reading.
type steppingClock struct {
	*fakeClock
	readings int
}

func (c *steppingClock) Now() time.Time {
	c.readings++
	return c.fakeClock.Now().Add(time.Duration(c.readings) * 30 * time.Minute)
}

// The ledger may not move on after the save, or a restart would not know it.
func TestSavedLedgerHasTheLatestReading(t *testing.T) {
	f := newHoldFixture(t, 1)
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.audit()
	f.clock.Advance(24 * time.Hour)
	v.holder.clock = &steppingClock{fakeClock: f.clock}
	for name, step := range map[string]func(){
		"summary": func() { v.follow(f.datasets) },
		"round":   func() { v.audit() },
	} {
		for range 3 {
			step()
			saved, err := v.store.LoadState()
			f.check(err)
			// Within the hour, a reading that changes no pass is not saved.
			seen, kept := v.holder.ledger.Seen().Truncate(time.Hour), saved.AuditLedger().Seen().Truncate(time.Hour)
			if !seen.Equal(kept) {
				t.Errorf("%s: the ledger has seen %v, but %v is saved", name, seen, kept)
			}
		}
	}
}

// The clock is set back while the client is off.
func TestClockSetBackAcrossARestart(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.audit()
	f.clock.Advance(4 * 24 * time.Hour)
	v.follow(f.datasets)
	v.stop()
	f.clock.Advance(-3 * 24 * time.Hour)
	v.start()
	v.follow(f.datasets)
	v.wantVerified(id, 1)
	f.clock.Advance(3 * 24 * time.Hour)
	v.wantVerified(id, 0)
}

// No later record has to come: the loop itself repeats a failed save.
func TestFailedSaveIsRepeated(t *testing.T) {
	for _, when := range []string{"every minute", "when the client stops"} {
		t.Run(when, func(t *testing.T) {
			f := newHoldFixture(t, 1)
			bad := f.datasets[0].DatasetID
			v := f.volunteer(1, roomForAll)
			v.follow(f.datasets)
			state := filepath.Join(v.dir, "state")
			f.check(os.Rename(state, state+".kept"))
			f.check(os.MkdirAll(filepath.Join(state, "x"), 0o700))
			v.holder.outOfService(bad)
			wantReason(t, v.reasons(EventHoldProblem), "", "save the state file")
			f.check(os.RemoveAll(state))
			f.check(os.Rename(state+".kept", state))
			saved := func() bool {
				state, err := v.store.LoadState()
				f.check(err)
				record, ok := state.Dataset(bad)
				return ok && !record.Complete
			}
			if saved() {
				t.Fatal("the save did not fail")
			}

			v.holder.sampling = true // the end of a sampling round saves too
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				v.holder.run(ctx, nil)
			}()
			if when == "every minute" {
				for deadline := time.Now().Add(30 * time.Second); !saved() && time.Now().Before(deadline); {
					f.clock.Advance(swarmRound)
					time.Sleep(time.Millisecond)
				}
				if !saved() {
					t.Error("not saved while the client runs")
				}
			}
			cancel()
			<-done
			if !saved() {
				t.Error("the old record still vouches for the damaged copy")
			}
		})
	}
}

func TestLastBlocksAreForgottenOneAtATime(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	for port := range maxLastBlocks {
		v.holder.lastBlock[auditedPeer{peer: netip.AddrPortFrom(netip.MustParseAddr("45.33.2.1"), uint16(port))}] = audit.Block{}
	}
	v.audit()
	v.wantVerified(id, 1)
	if got := len(v.holder.lastBlock); got != maxLastBlocks {
		t.Errorf("%d blocks remembered, want %d", got, maxLastBlocks)
	}
}

func TestFileInPlaceOfAFolderIsDamage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ab"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := openFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := copyFilePart(io.Discard, root, "ab/file", 0, 1); !errors.Is(err, swarm.ErrPieceMismatch) {
		t.Errorf("got %v, want ErrPieceMismatch", err)
	}
}

func TestDatasetWithoutBytesIsNotAudited(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	record, _ := v.holder.state.Dataset(f.datasets[0].DatasetID)
	if got := len(v.holder.held()); got != 1 {
		t.Fatalf("%d datasets to audit, want 1", got)
	}
	record.Bytes = 0
	f.check(v.holder.state.SetDataset(record))
	if got := v.holder.held(); len(got) != 0 {
		t.Errorf("an empty dataset is audited: %+v", got)
	}
}

func TestAuditsNeedTheOwnAddresses(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	peer := f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	known := v.holder.ownAddresses
	v.holder.ownAddresses = func() ([]netip.Addr, error) { return nil, errors.New("no interfaces") }
	v.audit()
	if got := peer.BlockRequests(); len(got) != 0 {
		t.Errorf("%d audits without the client's own addresses", len(got))
	}
	v.follow(f.datasets)
	if got := v.summary(); got.WorstHeld != "" {
		t.Errorf("summary = %+v, want no count", got)
	}
	wantReason(t, v.reasons(EventHoldProblem), "", "no interfaces")

	// The metadata file is a cache, so audits go on without it.
	v.holder.ownAddresses = known
	f.check(os.Remove(filepath.Join(v.dir, "torrents", id+".torrent")))
	v.audit()
	v.wantVerified(id, 1)

	// The client moved into the network of the holder that passed.
	v.restart()
	v.holder.ownAddresses = ownAddresses("45.33.1.9")
	v.follow(f.datasets) // fetches the metadata again
	v.follow(f.datasets)
	saved, err := v.store.LoadState()
	f.check(err)
	if got := v.summary(); got.WorstHeld != id || got.VerifiedHolders != 0 || len(saved.AuditLedger().Passes()) != 0 {
		t.Errorf("summary = %+v, saved passes = %+v, want none", got, saved.AuditLedger().Passes())
	}
}

// A retired dataset leaves only by the ordinary eviction, so it is audited.
func TestRetiredDatasetIsAudited(t *testing.T) {
	f := newOrderFixture(t, 1)
	id := f.datasets[0].DatasetID
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	v.apply(f)
	f.retire(id)
	v.apply(f)
	v.audit()
	v.wantVerified(id, 1)
}

// TestRunAudits proves that the loop itself starts the rounds.
func TestRunAudits(t *testing.T) {
	f := newHoldFixture(t, 1)
	f.peer("45.33.1.1", swarm.FakeBlockHonest)
	v := f.volunteer(1, roomForAll)
	// Held already, so that no download can stall on the racing clock.
	v.follow(f.datasets)
	v.restart()
	summaries := make(chan HoldSummary, 1)
	v.holder.emit = func(event Event) {
		if event.Kind == EventHoldSummary {
			summaries <- event.Hold
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	logs, done := make(chan heldLog), make(chan struct{})
	go func() {
		defer close(done)
		v.holder.run(ctx, logs)
	}()
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.After(30 * time.Second)
	for ; ; f.clock.Advance(swarmRound) {
		select {
		case logs <- heldLog{datasets: f.datasets}:
		case <-deadline:
			t.Fatal("the loop takes no index")
		}
		select {
		case summary := <-summaries:
			if summary.VerifiedHolders == 1 && summary.Audited {
				return
			}
		case <-deadline:
			t.Fatal("the loop ran no audit")
		}
	}
}
