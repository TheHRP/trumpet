package audit

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"testing"
	"time"
)

const day = 24 * time.Hour

var (
	ledgerStart = time.Unix(1_800_000_000, 0)
	datasetD    = [20]byte{0xd}
)

// newTestLedger returns a ledger of a client that knows its public groups.
func newTestLedger() *Ledger {
	l := NewLedger(nil, nil)
	l.AddOwn(netip.MustParseAddr("8.8.8.8"))
	l.AddOwn(netip.MustParseAddr("2a00::1"))
	return l
}

func (l *Ledger) put(peer string, outcome Outcome, at time.Time) {
	l.Record(Result{Outcome: outcome, Peer: peer, DatasetID: datasetD, Time: at})
}

func (l *Ledger) want(t *testing.T, now time.Time, want int) {
	t.Helper()
	if got, _ := l.VerifiedHolders(datasetD, now); got.Int() != want {
		t.Errorf("verified holders = %d, want %d; passes %v", got.Int(), want, l.Passes())
	}
}

func TestCountGroups(t *testing.T) {
	for name, tc := range map[string]struct {
		peers []string
		want  int
	}{
		"five /24s":           {[]string{"45.33.1.1:1", "45.33.2.1:1", "45.33.3.1:1", "45.33.4.1:1", "45.33.5.1:1"}, 5},
		"one /24":             {[]string{"45.33.1.1:1", "45.33.1.2:1", "45.33.1.3:1", "45.33.1.4:1", "45.33.1.4:2"}, 1},
		"IPv6 /32":            {[]string{"[2600:1:1::1]:1", "[2600:1:ffff::1]:1", "[2600:2::1]:1"}, 2},
		"IPv4-mapped is IPv4": {[]string{"45.33.1.1:1", "[::ffff:45.33.1.9]:1"}, 1},
		"not public": {[]string{
			"127.0.0.1:1", "10.0.0.1:1", "172.16.0.1:1", "192.168.1.1:1", "169.254.1.1:1", "100.64.0.1:1",
			"224.0.0.1:1", "0.0.0.0:1", "0.1.2.3:1", "192.0.2.1:1", "198.51.100.1:1", "203.0.113.1:1", "198.18.0.1:1",
			"240.0.0.1:1", "255.255.255.255:1", "192.0.0.1:1", "[::1]:1", "[::]:1", "[fe80::1]:1", "[fe80::1%eth0]:1",
			"[fd00::1]:1", "[ff02::1]:1", "[2001:db8::1]:1", "[2001:2::1]:1", "[2001::1]:1", "[2002:7f00:1::1]:1",
			"[3ffe::1]:1", "[3fff::1]:1", "[64:ff9b::1]:1", "[::ffff:10.0.0.1]:1", "45.33.1.1:0", "a.example:1", "",
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			l := newTestLedger()
			for _, peer := range tc.peers {
				l.put(peer, Pass, ledgerStart)
			}
			l.want(t, ledgerStart, tc.want)
		})
	}
}

// The client is behind a router, so a neighbour in its own group can pass.
func TestCountWhileTheOwnGroupIsUnknown(t *testing.T) {
	l := NewLedger(nil, nil)
	l.want(t, ledgerStart, 0)
	l.put("45.33.1.2:1", Pass, ledgerStart) // the neighbour
	l.want(t, ledgerStart, 0)
	for n := 2; n <= 5; n++ {
		l.put(fmt.Sprintf("45.33.%d.1:1", n), Pass, ledgerStart)
	}
	l.want(t, ledgerStart, 4)
	l.put("45.33.6.1:1", Pass, ledgerStart)
	l.want(t, ledgerStart, 5)
	// Loopback and private addresses say nothing about the public one.
	l.AddOwn(netip.MustParseAddr("127.0.0.1"))
	l.AddOwn(netip.MustParseAddr("192.168.1.2"))
	l.want(t, ledgerStart, 5)

	// Its group goes, and nothing is taken off any more.
	l.LearnOwn(netip.MustParseAddr("45.33.1.1"))
	l.want(t, ledgerStart, 5)
	l.put("45.33.7.1:1", Pass, ledgerStart)
	l.want(t, ledgerStart, 6)
}

// A client can have a public group of each family, and a neighbour in each.
func TestCountWhileOneFamilyIsUnknown(t *testing.T) {
	passed := []string{"45.33.1.2:1", "45.33.2.1:1", "45.33.3.1:1", "[2600:1::2]:1", "[2600:2::1]:1"}
	for name, tc := range map[string]struct {
		own  []string
		want int
	}{
		"neither known": {nil, 3},
		"IPv4 known":    {[]string{"45.33.1.1"}, 3},
		"IPv6 known":    {[]string{"2600:1::1"}, 3},
		"both known":    {[]string{"45.33.1.1", "2600:1::1"}, 3},
		// Known, and no neighbour passed.
		"elsewhere": {[]string{"8.8.8.8", "2a00::1"}, 5},
	} {
		l := NewLedger(nil, nil)
		for _, address := range tc.own {
			l.AddOwn(netip.MustParseAddr(address))
		}
		for _, peer := range passed {
			l.put(peer, Pass, ledgerStart)
		}
		if got, _ := l.VerifiedHolders(datasetD, ledgerStart); got.Int() != tc.want {
			t.Errorf("%s: %d verified holders, want %d", name, got.Int(), tc.want)
		}
	}
}

func TestCountOtherDataset(t *testing.T) {
	l := newTestLedger()
	l.put("45.33.1.1:1", Pass, ledgerStart)
	if got, covered := l.VerifiedHolders([20]byte{1}, ledgerStart); got.Int() != 0 || covered {
		t.Errorf("another dataset has %d verified holders, covered %v", got.Int(), covered)
	}
	if _, covered := l.VerifiedHolders(datasetD, ledgerStart); !covered {
		t.Error("the audited dataset is not covered")
	}
}

func TestCountWindow(t *testing.T) {
	l := newTestLedger()
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.want(t, ledgerStart.Add(7*day-time.Second), 1)
	l.want(t, ledgerStart.Add(7*day), 0)
	l.want(t, ledgerStart.Add(8*day), 0)
	// A clock that was set back does not make a pass last longer.
	l.want(t, ledgerStart.Add(-time.Second), 0)
	l.put("45.33.1.1:1", Pass, ledgerStart)
	if got := countVerifiedHolders(l.Passes(), nil, datasetD, ledgerStart.Add(day), day); got.Int() != 0 {
		t.Errorf("a one-day window counts a pass one day old")
	}
	// A later pass in the group renews it.
	l.put("45.33.1.2:1", Pass, ledgerStart.Add(6*day))
	l.want(t, ledgerStart.Add(12*day), 1)
}

func TestClockSetBackDoesNotLengthenAPass(t *testing.T) {
	// A pass that has expired stays expired.
	l := newTestLedger()
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.want(t, ledgerStart.Add(8*day), 0)
	l.want(t, ledgerStart.Add(6*day), 0)

	// One that has not keeps its age: four days here, so it has three left.
	l = newTestLedger()
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.want(t, ledgerStart.Add(4*day), 1)
	if !l.See(ledgerStart.Add(day)) {
		t.Error("the pass moved, and the ledger need not be saved")
	}
	l.want(t, ledgerStart.Add(4*day-time.Second), 1)
	l.want(t, ledgerStart.Add(4*day), 0)

	// The clock is set back before anything has read it since the pass.
	l = newTestLedger()
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.want(t, ledgerStart.Add(-30*day), 1)
	l.want(t, ledgerStart.Add(-23*day), 0)

	// A clock that is not set says nothing, and near 1970 a pass may have no time.
	l = newTestLedger()
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.want(t, time.Time{}, 0)
	l.want(t, ledgerStart.Add(day), 1)
	l.want(t, time.Unix(3600, 0), 0)
}

func TestSeeSavesOnceAnHour(t *testing.T) {
	l := newTestLedger()
	if l.See(ledgerStart) || l.See(ledgerStart.Add(day)) {
		t.Error("a ledger without passes is saved for the time alone")
	}
	hour := ledgerStart.Add(2 * day).Truncate(time.Hour)
	l.put("45.33.1.1:1", Pass, hour)
	for minute := 1; minute <= 120; minute++ {
		if got, want := l.See(hour.Add(time.Duration(minute)*time.Minute)), minute%60 == 0; got != want {
			t.Errorf("minute %d: save = %v, want %v", minute, got, want)
		}
	}
}

func TestForgetLeavesOtherDatasets(t *testing.T) {
	l := newTestLedger()
	other := [20]byte{1}
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.Record(Result{Outcome: Pass, Peer: "45.33.1.1:1", DatasetID: other, Time: ledgerStart})
	if !l.Forget(datasetD) || l.Forget(datasetD) {
		t.Error("Forget does not report what it removed")
	}
	if _, covered := l.VerifiedHolders(datasetD, ledgerStart); covered || len(l.Passes()) != 1 {
		t.Errorf("covered %v, passes %v", covered, l.Passes())
	}
	if count, covered := l.VerifiedHolders(other, ledgerStart); count.Int() != 1 || !covered {
		t.Errorf("the other dataset has %d verified holders, covered %v", count.Int(), covered)
	}
}

func TestFailRemovesThePass(t *testing.T) {
	l := newTestLedger()
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.put("45.33.2.1:1", Pass, ledgerStart)
	l.put("45.33.1.1:1", NoAnswer, ledgerStart.Add(day))
	l.put("45.33.1.1:1", LocalCopyUnusable, ledgerStart.Add(day))
	l.want(t, ledgerStart.Add(4*day), 2)
	l.put("45.33.1.1:1", Fail, ledgerStart.Add(4*day))
	l.want(t, ledgerStart.Add(4*day), 1)
	l.put("45.33.1.1:1", Pass, ledgerStart.Add(5*day))
	l.want(t, ledgerStart.Add(5*day), 2)
	if got := l.Tallies()[datasetD]; got.Passed != 3 || got.Failed != 1 || got.NoAnswer != 1 {
		t.Errorf("tally = %+v", got)
	}
}

func TestOwnGroupDoesNotCount(t *testing.T) {
	l := newTestLedger()
	l.AddOwn(netip.MustParseAddr("127.0.0.1"))
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.put("45.33.2.1:1", Pass, ledgerStart)
	l.AddOwn(netip.MustParseAddr("45.33.1.200"))
	l.want(t, ledgerStart, 1)
	l.put("45.33.1.1:1", Pass, ledgerStart)
	l.want(t, ledgerStart, 1)
}

// TestCountNeverExceedsTheGroupsThatPassed compares the count with a plain
// history of every audit.
func TestCountNeverExceedsTheGroupsThatPassed(t *testing.T) {
	random := rand.New(rand.NewPCG(56, 1))
	type passed struct {
		group string
		at    time.Time
	}
	for range 200 {
		l, now := newTestLedger(), ledgerStart
		var history []passed
		for range 100 {
			now = now.Add(time.Duration(random.Int64N(int64(12 * time.Hour))))
			group := fmt.Sprintf("45.33.%d", random.IntN(12))
			outcome := []Outcome{Pass, Pass, Fail, NoAnswer}[random.IntN(4)]
			l.put(fmt.Sprintf("%s.%d:1", group, 1+random.IntN(3)), outcome, now)
			if outcome == Pass {
				history = append(history, passed{group, now})
			}
			groups := make(map[string]bool)
			for _, p := range history {
				if now.Sub(p.at) < 7*day {
					groups[p.group] = true
				}
			}
			if got, _ := l.VerifiedHolders(datasetD, now); got.Int() > len(groups) {
				t.Fatalf("count %d, but only %d groups passed in the window", got.Int(), len(groups))
			}
		}
	}
}

func TestReloadedPassNeedsAPortAndATime(t *testing.T) {
	id := [20]byte{1}
	for _, tc := range []struct {
		peer string
		time time.Time
		want int
	}{
		{"45.33.1.1:1", ledgerStart.Add(time.Millisecond), 1},
		{"45.33.1.1:0", ledgerStart, 0},
		{"45.33.1.1:1", time.Time{}, 0},
	} {
		pass := PassRecord{DatasetID: id, Peer: netip.MustParseAddrPort(tc.peer), Time: tc.time}
		l := NewLedger([]PassRecord{pass}, map[[20]byte]Tally{id: {}})
		l.AddOwn(netip.MustParseAddr("8.8.8.8"))
		if got, _ := l.VerifiedHolders(id, ledgerStart); got.Int() != tc.want || len(l.Passes()) != tc.want {
			t.Errorf("a saved pass from %s at %v counts %d, want %d", tc.peer, tc.time, got.Int(), tc.want)
		}
	}
}

func TestNoTimeIsNoPass(t *testing.T) {
	id := [20]byte{1}
	l := NewLedger(nil, nil)
	l.Record(Result{Peer: "45.33.1.1:1", DatasetID: id, Outcome: Pass})
	if got := l.Passes(); len(got) != 0 {
		t.Errorf("a result without a time left %+v", got)
	}
	if younger(time.Time{}, time.Time{}, Validity) {
		t.Error("never is taken for just now")
	}
	if round, due := NextRound([]Held{{DatasetID: id}}, l, time.Unix(-1, 0)); due {
		t.Errorf("a clock before 1970 starts %+v", round)
	}

	// A fail needs no time to take a pass away.
	l.Record(Result{Peer: "45.33.1.1:1", DatasetID: id, Outcome: Pass, Time: ledgerStart})
	l.Record(Result{Peer: "45.33.1.1:1", DatasetID: id, Outcome: Fail})
	if got := l.Passes(); len(got) != 0 {
		t.Errorf("a fail without a time left %+v", got)
	}
}
