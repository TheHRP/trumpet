package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	leaveLine = "the archive can stop seeding"
	day       = 24 * time.Hour
)

// bubbleClock is the clock of a synctest bubble, moved to the time the test
// index was signed.
type bubbleClock struct {
	systemClock
	started time.Time
}

func (c bubbleClock) Now() time.Time { return testNow.Add(time.Since(c.started)) }

// leaveClient is the archive's client. onStop runs after it has stopped serving
// a dataset.
type leaveClient struct {
	*swarm.FakeClient
	onStop func(id [20]byte)
	stops  int
}

func (c *leaveClient) StopSeeding(id [20]byte) error {
	err := c.FakeClient.StopSeeding(id)
	c.stops++
	if c.onStop != nil {
		c.onStop(id)
	}
	return err
}

// leaveFixture is a published archive in a fake swarm. Use it inside a synctest
// bubble: a day passes in no time.
type leaveFixture struct {
	t         *testing.T
	work      string
	id        testIdentity
	datasets  []leaveDataset
	swarm     *swarm.FakeSwarm
	archive   *leaveClient
	own       []netip.Addr
	republish time.Duration
	clock     Clock
	out, errs *lockedBuffer
	stop      func()
}

func newLeaveFixture(t *testing.T) *leaveFixture {
	t.Helper()
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	f := &leaveFixture{
		t: t, work: filepath.Join(base, "work"), id: makeIdentity(t, base), swarm: swarm.NewFakeSwarm(),
		// Both of the archive's own groups are known, so nothing is taken off a count.
		own:   []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("2a00::1")},
		clock: bubbleClock{started: time.Now()},
		// Each re-put writes a file. Daily ones keep a test of many days quick.
		republish: day,
	}
	makeWorkedSource(t, source)
	if _, err := Run(context.Background(), f.id.options(source, f.work)); err != nil {
		t.Fatal(err)
	}
	return f
}

// start runs the archive's online half until stop.
func (f *leaveFixture) start() {
	f.t.Helper()
	f.archive = &leaveClient{FakeClient: f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.work, IP: "8.8.8.8"})}
	f.out, f.errs = new(lockedBuffer), new(lockedBuffer)
	online, err := OpenOnline(OnlineOptions{
		WorkDir: f.work, FeedKeyPath: f.id.keyPath, Client: f.archive, Clock: f.clock, RepublishInterval: f.republish, Stdout: f.out, Stderr: f.errs,
		ownAddresses: func() ([]netip.Addr, error) { return f.own, nil },
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if f.datasets, err = listedDatasets(online.verified.Log.State(), online.work); err != nil || len(f.datasets) < 2 {
		f.t.Fatalf("listed datasets = %v, %v, want at least two", f.datasets, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- online.Run(ctx) }()
	f.stop = func() {
		f.t.Helper()
		cancel()
		if err := <-done; err != nil {
			f.t.Errorf("Run: %v", err)
		}
		f.archive.Close()
	}
}

// follower adds a client at ip that holds, seeds and announces every dataset.
func (f *leaveFixture) follower(ip string) *swarm.FakeClient {
	f.t.Helper()
	client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.work, IP: ip})
	for _, dataset := range f.datasets {
		metadata, err := os.ReadFile(filepath.Join(f.work, "torrents", dataset.text+".torrent"))
		if err == nil {
			_, err = client.SeedTorrent(context.Background(), metadata, dataset.dir)
		}
		if err == nil {
			err = client.Announce(context.Background(), dataset.id)
		}
		if err != nil {
			f.t.Fatal(err)
		}
	}
	return client
}

func (f *leaveFixture) followers(n int) (clients []*swarm.FakeClient) {
	for i := range n {
		clients = append(clients, f.follower(fmt.Sprintf("45.33.%d.1", i)))
	}
	return clients
}

// served asks the archive for a block of each dataset, as a peer would.
func (f *leaveFixture) served() (served int) {
	f.t.Helper()
	probe := f.follower("192.168.0.9")
	defer probe.Close()
	for _, dataset := range f.datasets {
		if _, err := probe.RequestBlock(context.Background(), dataset.id, "8.8.8.8:42069", 0, 0, 1); err == nil {
			served++
		}
	}
	return served
}

// pass lets d go by and everything that is due then end.
func pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (f *leaveFixture) wantOutput(text string, times int) {
	f.t.Helper()
	if got := strings.Count(f.out.String(), text); got != times {
		f.t.Errorf("%q was printed %d times, want %d\n%s\n%s", text, got, times, f.out, f.errs)
	}
}

func (f *leaveFixture) wantServed(want int) {
	f.t.Helper()
	if got := f.served(); got != want {
		f.t.Errorf("the archive serves %d of %d datasets, want %d\n%s\n%s", got, len(f.datasets), want, f.out, f.errs)
	}
}

func TestArchiveIsToldThatItCanStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newLeaveFixture(t)
		f.start()
		defer func() { f.stop() }()
		pass(time.Hour)
		f.wantOutput(fmt.Sprintf("dataset %s: 0 of 5 verified holders", f.datasets[0]), 1)
		f.wantServed(len(f.datasets))

		peers := f.followers(5)
		pass(audit.PriorityInterval)
		all := len(f.datasets)
		f.wantOutput(fmt.Sprintf("%d of %d datasets have 5 verified holders", all, all), 1)
		f.wantOutput(leaveLine, 1)
		f.wantServed(0)

		// It is said once, while the process keeps renewing the check.
		before := len(peers[0].BlockRequests())
		pass(13 * day)
		f.wantOutput(leaveLine, 1)
		f.wantOutput("leaving attempt failed", 0)
		f.wantServed(0)
		if got := len(peers[0].BlockRequests()) - before; got != 2*all {
			t.Errorf("a holder was asked %d times in 13 days for %d datasets, want once in six days for each", got, all)
		}
		for _, dataset := range f.datasets {
			if _, err := os.Stat(filepath.Join(dataset.dir, "manifest")); err != nil {
				t.Errorf("the archive's copy is gone: %v", err)
			}
		}

		// Once they are gone, the archive takes over again.
		for _, peer := range peers {
			peer.Close()
		}
		pass(audit.RefreshAge + day)
		f.wantOutput("leaving attempt failed", 1)
		f.wantServed(all)

		// The state changed, so it is said again.
		f.followers(5)
		pass(9 * day)
		f.wantOutput(leaveLine, 2)
	})
}

func TestTooFewVerifiedHolders(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		peers      func(f *leaveFixture)
		count      int
		unknownOwn bool
	}{
		"one network group": {count: 1, peers: func(f *leaveFixture) {
			for i := range 5 {
				f.follower(fmt.Sprintf("45.33.1.%d", i+1))
			}
		}},
		"one fails its audit": {count: 4, peers: func(f *leaveFixture) {
			f.followers(5)[0].SetBlockBehavior(swarm.FakeBlockWrongBytes)
		}},
		"one does not answer": {count: 4, peers: func(f *leaveFixture) {
			f.followers(5)[0].SetBlockBehavior(swarm.FakeBlockSilent)
		}},
		"own group unknown": {count: 4, unknownOwn: true, peers: func(f *leaveFixture) {
			f.followers(5)
		}},
		"addresses in the DHT without a holder": {count: 0, peers: func(f *leaveFixture) {
			for _, peer := range f.followers(8) {
				peer.Close()
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newLeaveFixture(t)
				if test.unknownOwn {
					f.own = nil
				}
				f.start()
				defer func() { f.stop() }()
				synctest.Wait()
				test.peers(f)
				pass(2 * day)
				if want := fmt.Sprintf("dataset %s: %d of 5 verified holders", f.datasets[0], test.count); !strings.Contains(f.out.String(), want) {
					t.Errorf("no line %q\n%s", want, f.out)
				}
				if want := fmt.Sprintf("dataset %s: %d of 5 verified holders", f.datasets[0], test.count+1); strings.Contains(f.out.String(), want) {
					t.Errorf("line %q", want)
				}
				f.wantOutput(leaveLine, 0)
				f.wantOutput("leaving attempt:", 0)
				f.wantServed(len(f.datasets))
			})
		})
	}
}

// A fresh ordinary audit of a holder that has since gone does not count.
func TestHoldersThatStopFailTheAttempt(t *testing.T) {
	t.Parallel()
	for _, leaving := range []int{1, 5} {
		t.Run(fmt.Sprint(leaving), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newLeaveFixture(t)
				f.start()
				defer func() { f.stop() }()
				synctest.Wait()
				peers := f.followers(5)
				// They go when the archive has stopped the last dataset, so the
				// other datasets have passed by then.
				f.archive.onStop = func([20]byte) {
					if f.archive.stops == len(f.datasets) {
						for _, peer := range peers[:leaving] {
							peer.Close()
						}
					}
				}
				pass(audit.PriorityInterval + time.Hour)
				f.wantOutput("leaving attempt: checking", 1)
				f.wantOutput(fmt.Sprintf("had %d of 5 verified holders", 5-leaving), 1)
				f.wantOutput(leaveLine, 0)
				f.wantServed(len(f.datasets))

				// The next attempt starts after one to seven days, and not before.
				failed := f.archive.stops
				f.followers(5)
				pass(day - 2*audit.PriorityInterval)
				if f.archive.stops != failed {
					t.Error("another attempt started within a day")
				}
				pass(8 * day)
				f.wantOutput(leaveLine, 1)
				if got := f.archive.stops - failed; got < len(f.datasets) {
					t.Errorf("%d datasets were stopped for the second attempt, want all %d", got, len(f.datasets))
				}
			})
		})
	}
}

// A long attempt renews a check that has reached seven days before it ends.
func TestOldPostStopPassIsRenewed(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("gone=%v", gone), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newLeaveFixture(t)
				f.start()
				defer func() { f.stop() }()
				synctest.Wait()
				peers := f.followers(5)
				var first [20]byte
				asked := func() (n int) {
					for _, request := range peers[0].BlockRequests() {
						if request.InfoHash == first {
							n++
						}
					}
					return n
				}
				before := 0
				f.archive.onStop = func(id [20]byte) {
					switch f.archive.stops {
					case 1:
						first = id
					case len(f.datasets):
						// Exactly the seven days after which a pass expires.
						time.Sleep(audit.Validity)
						before = asked()
						if gone {
							for _, peer := range peers {
								_ = peer.StopSeeding(first)
							}
						}
					}
				}
				pass(audit.Validity + audit.PriorityInterval + time.Hour)
				if gone {
					f.wantOutput("leaving attempt failed: dataset "+formatID(first), 1)
					f.wantOutput(leaveLine, 0)
					f.wantServed(len(f.datasets))
					return
				}
				f.wantOutput(leaveLine, 1)
				if got := asked(); got <= before {
					t.Errorf("the first dataset was asked for %d times before the seven days and %d in all", before, got)
				}
			})
		})
	}
}

func formatID(id [20]byte) string { return fmt.Sprintf("%x", id) }

func TestRestartKeepsTheLedgerButNotTheAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newLeaveFixture(t)
		f.start()
		synctest.Wait()
		f.followers(5)
		pass(audit.PriorityInterval)
		f.wantOutput(leaveLine, 1)

		var status, problems strings.Builder
		show := func() string {
			status.Reset()
			if err := PrintLeaveStatus(f.work, f.clock.Now, &status, &problems); err != nil || problems.Len() > 0 {
				t.Errorf("status: %v %s", err, &problems)
			}
			return status.String()
		}
		// While the other process holds the lock, and after it has stopped.
		running := show()
		f.stop()
		if stopped := show(); stopped != running {
			t.Errorf("status changed from %q to %q", running, stopped)
		}
		// This test cannot set the real interfaces, which may leave one group out.
		for _, dataset := range f.datasets {
			if !strings.Contains(running, "dataset "+dataset.String()+": 5 of 5 verified holders") &&
				!strings.Contains(running, "dataset "+dataset.String()+": 4 of 5 verified holders") {
				t.Errorf("no count for %s in %q", dataset, running)
			}
		}
		if strings.Contains(running, "can stop") {
			t.Errorf("the status says that the archive can stop: %q", running)
		}

		f.start()
		defer func() { f.stop() }()
		served := 0
		f.archive.onStop = func([20]byte) {
			if f.archive.stops == 1 {
				served = f.served()
			}
		}
		pass(time.Hour)
		all := len(f.datasets)
		if served != all-1 || f.archive.stops != all {
			t.Errorf("after a restart %d datasets were served at the first stop, and %d were stopped, want %d and %d", served, f.archive.stops, all-1, all)
		}
		f.wantOutput(fmt.Sprintf("%d of %d datasets have 5 verified holders", all, all), 1)
		f.wantOutput(leaveLine, 1)
	})
}

// A pass over the datasets must not serve a stopped dataset again, and one whose
// files changed ends the attempt.
func TestChangedFilesEndTheAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newLeaveFixture(t)
		f.republish = time.Hour
		f.start()
		defer func() { f.stop() }()
		synctest.Wait()
		f.followers(5)
		pass(audit.PriorityInterval)
		f.wantOutput(leaveLine, 1)
		name := filepath.Join(f.datasets[0].dir, "manifest")
		contents, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		// A new file, because the followers of this test share the folder.
		if err := errors.Join(os.Remove(name), os.WriteFile(name, append(contents, 'x'), 0o600)); err != nil {
			t.Fatal(err)
		}
		pass(time.Hour)
		f.wantOutput("leaving attempt failed: the files of dataset "+f.datasets[0].text, 1)
		if err := os.WriteFile(name, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		pass(time.Hour)
		f.wantServed(len(f.datasets))
	})
}

// Every dataset below the threshold gets a turn before one of them gets another.
func TestDatasetsBelowTheThresholdTakeTurns(t *testing.T) {
	l := &seedAndLeave{threshold: DefaultLeaveThreshold, ledger: audit.NewLedger(nil, nil)}
	var datasets []leaveDataset
	for i := range 100 {
		datasets = append(datasets, leaveDataset{id: [20]byte{byte(i)}})
	}
	now := testNow
	for turn := range 3 {
		var asked [][20]byte
		for range datasets {
			round, dataset, due := l.nextRound(datasets, now)
			if !due || round.Background || dataset.id != round.DatasetID {
				t.Fatalf("turn %d: got round %+v, due %v", turn, round, due)
			}
			l.ledger.Start(round, now)
			asked = append(asked, dataset.id)
			now = now.Add(36 * time.Minute)
		}
		slices.SortFunc(asked, func(a, b [20]byte) int { return int(a[0]) - int(b[0]) })
		if got := len(slices.Compact(asked)); got != len(datasets) {
			t.Errorf("turn %d: %d of %d datasets had a round", turn, got, len(datasets))
		}
	}
}

func TestLeaveThresholdIsWithinTheAuditTarget(t *testing.T) {
	for _, threshold := range []int{-1, audit.PriorityTarget + 1} {
		if _, err := OpenOnline(OnlineOptions{WorkDir: "work", FeedKeyPath: "key", LeaveThreshold: threshold, Stderr: io.Discard}); err == nil || !strings.Contains(err.Error(), "threshold") {
			t.Errorf("threshold %d: got %v", threshold, err)
		}
	}
}
