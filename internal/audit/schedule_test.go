package audit

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"slices"
	"testing"
	"time"
)

// scheduleModel runs the schedule against a swarm that exists only as a function
// from a peer to the outcome of its audit. One audit takes no time.
type scheduleModel struct {
	held    []Held
	peers   []string
	ledger  *Ledger
	random  *rand.Rand
	answer  func(dataset [20]byte, peer netip.AddrPort, now time.Time) Outcome
	asked   func(round Round, peer netip.AddrPort, now time.Time)
	lookups int
}

func newScheduleModel(datasets, peers int) *scheduleModel {
	m := &scheduleModel{
		ledger: newTestLedger(), random: rand.New(rand.NewPCG(56, 2)),
		answer: func([20]byte, netip.AddrPort, time.Time) Outcome { return Pass },
		asked:  func(Round, netip.AddrPort, time.Time) {},
	}
	for n := range datasets {
		m.held = append(m.held, Held{DatasetID: modelID(n), Score: float64(n)})
	}
	for n := range peers {
		m.peers = append(m.peers, fmt.Sprintf("45.33.%d.1:6881", n))
	}
	return m
}

func modelID(n int) (id [20]byte) {
	binary.BigEndian.PutUint32(id[16:], uint32(n))
	return id
}

// tick runs every round due now and returns their datasets in order.
func (m *scheduleModel) tick(now time.Time) (rounds []Round) {
	ask := func(round *Round, peers []netip.AddrPort) {
		for _, peer := range peers {
			if round.Done() {
				return
			}
			m.asked(*round, peer, now)
			outcome := m.answer(round.DatasetID, peer, now)
			round.Took(peer, outcome)
			m.ledger.Record(Result{Outcome: outcome, Peer: peer.String(), DatasetID: round.DatasetID, Time: now})
		}
	}
	for {
		round, due := NextRound(m.held, m.ledger, now)
		if !due {
			return rounds
		}
		m.ledger.Start(round, now)
		rounds = append(rounds, round)
		ask(&round, round.Refresh)
		if round.LookUp() {
			m.lookups++
			ask(&round, round.Choose(m.peers, m.random.Shuffle))
		}
	}
}

func (m *scheduleModel) count(n int, now time.Time) int {
	count, _ := m.ledger.VerifiedHolders(modelID(n), now)
	return count.Int()
}

func TestScheduleTakesEvictionCandidatesFirst(t *testing.T) {
	m := newScheduleModel(20, 50)
	m.held[3].Victim = true
	var got []uint32
	for _, round := range m.tick(ledgerStart) {
		got = append(got, binary.BigEndian.Uint32(round.DatasetID[16:]))
	}
	// The eight worst, the pending victim, and one of the others.
	if want := "[19 18 17 16 15 14 13 12 3 11]"; fmt.Sprint(got) != want {
		t.Errorf("rounds = %v, want %s", got, want)
	}
	for n := range m.held {
		want := 0
		switch {
		case n >= 12 || n == 3:
			want = 6
		case n == 11:
			want = 1
		}
		if got := m.count(n, ledgerStart); got != want {
			t.Errorf("dataset %d has %d verified holders, want %d", n, got, want)
		}
	}
}

// An eviction takes only what fill does not want, whatever its score.
func TestUnwantedDatasetsComeFirst(t *testing.T) {
	m := newScheduleModel(20, 50)
	for n := range m.held {
		m.held[n].Wanted = n != 2 && n != 5
	}
	var got []uint32
	for _, round := range m.tick(ledgerStart) {
		got = append(got, binary.BigEndian.Uint32(round.DatasetID[16:]))
	}
	if want := "[5 2 19 18 17 16 15 14 13]"; fmt.Sprint(got) != want {
		t.Errorf("rounds = %v, want %s", got, want)
	}
}

// TestScheduleStaysWithinTheRate has 1,000 held datasets with 50 peers each,
// for ten days.
func TestScheduleStaysWithinTheRate(t *testing.T) {
	const days, step = 10, 10 // minutes
	never := func([20]byte, netip.AddrPort, time.Time) Outcome { return NoAnswer }
	for name, tc := range map[string]struct {
		answer                    func([20]byte, netip.AddrPort, time.Time) Outcome
		priority, background, dht int // the most in one day
		gap                       time.Duration
	}{
		// 8 datasets × 4 rounds × 12 peers, 24 rounds × 3 peers.
		"no peer answers": {answer: never, priority: 384, background: 72, dht: 32 + 24, gap: 6 * time.Hour},
		// 8 datasets × 6 groups, all on one day of six.
		"every peer passes": {priority: 48, background: 24, dht: 8 + 24, gap: 6 * day},
	} {
		t.Run(name, func(t *testing.T) {
			m := newScheduleModel(1000, 50)
			if tc.answer != nil {
				m.answer = tc.answer
			}
			var priority, background int
			last := make(map[string]time.Time)
			m.asked = func(round Round, peer netip.AddrPort, now time.Time) {
				if round.Background {
					background++
				} else {
					priority++
				}
				key := fmt.Sprintf("%x %s", round.DatasetID, peer)
				if before, ok := last[key]; ok && now.Sub(before) < tc.gap {
					t.Fatalf("%s audited again after %v", key, now.Sub(before))
				}
				last[key] = now
			}
			for minute := 0; minute < days*24*60; minute += step {
				if minute%(24*60) == 0 {
					priority, background, m.lookups = 0, 0, 0
				}
				now := ledgerStart.Add(time.Duration(minute) * time.Minute)
				m.tick(now)
				if priority > tc.priority || background > tc.background || m.lookups > tc.dht {
					t.Fatalf("day %d: %d priority audits, %d background audits, %d lookups", minute/(24*60), priority, background, m.lookups)
				}
				if tc.answer != nil {
					continue
				}
				for n := 992; n < 1000; n++ {
					if got := m.count(n, now); got != 6 {
						t.Fatalf("minute %d: dataset %d has %d verified holders", minute, n, got)
					}
				}
			}
			if background == 0 || tc.answer != nil && priority != tc.priority {
				t.Errorf("last day: %d priority and %d background audits", priority, background)
			}
		})
	}
}

func TestBackgroundRoundsTakeTurns(t *testing.T) {
	m := newScheduleModel(12, 5)
	seen := make(map[[20]byte]int)
	for hour := range 8 {
		for _, round := range m.tick(ledgerStart.Add(time.Duration(hour) * time.Hour)) {
			if round.Background {
				seen[round.DatasetID]++
			}
		}
	}
	if len(seen) != 4 {
		t.Errorf("8 background rounds reached %d of 4 datasets", len(seen))
	}
	for id, rounds := range seen {
		if rounds != 2 {
			t.Errorf("dataset %x had %d background rounds, want 2", id, rounds)
		}
	}
}

func TestFutureRoundTimeDoesNotHideAnEarlierOne(t *testing.T) {
	m := newScheduleModel(10, 5)
	// The clock was set back after dataset 1 had a priority round.
	m.ledger.Start(Round{DatasetID: modelID(1)}, ledgerStart.Add(30*day))
	seen := make(map[[20]byte]int)
	for hour := range 4 {
		for _, round := range m.tick(ledgerStart.Add(time.Duration(hour) * time.Hour)) {
			if round.Background {
				seen[round.DatasetID]++
			}
		}
	}
	if seen[modelID(0)] != 2 || seen[modelID(1)] != 2 {
		t.Errorf("background rounds = %v, want two for each dataset", seen)
	}
}

func TestFailedRefreshLooksForOthersAtOnce(t *testing.T) {
	for outcome, left := range map[Outcome]int{NoAnswer: 1, Fail: 0} { // of the old pass, until day 7
		t.Run(outcome.String(), func(t *testing.T) {
			m := newScheduleModel(1, 50)
			m.tick(ledgerStart)
			gone := m.ledger.Passes()[0].Peer
			m.answer = func(_ [20]byte, peer netip.AddrPort, _ time.Time) Outcome {
				if peer == gone {
					return outcome
				}
				return Pass
			}
			if rounds := m.tick(ledgerStart.Add(6*day - time.Second)); len(rounds) != 0 {
				t.Fatalf("a round ran before the refresh was due: %+v", rounds)
			}
			asked := 0
			m.asked = func(_ Round, peer netip.AddrPort, _ time.Time) {
				if peer == gone {
					asked++
				}
			}
			now := ledgerStart.Add(6 * day)
			// No top-up is due, so only the failed refresh can ask for the lookup.
			m.ledger.Start(Round{DatasetID: modelID(0)}, now.Add(-time.Hour))
			if rounds := m.tick(now); len(rounds) != 1 || len(rounds[0].Refresh) != 6 || m.lookups != 2 {
				t.Fatalf("rounds = %+v after %d lookups", rounds, m.lookups)
			}
			if asked != 1 {
				t.Errorf("the peer was asked %d times in one round", asked)
			}
			if got, want := m.count(0, now), 6+left; got != want {
				t.Errorf("count at day 6 = %d, want %d", got, want)
			}
			if got := m.count(0, ledgerStart.Add(7*day)); got != 6 {
				t.Errorf("count at day 7 = %d, want 6", got)
			}
		})
	}
}

// One pass is taken off the count, so a round goes on to one group more, and all
// of them are renewed together.
func TestScheduleAimsHigherWhileTheOwnGroupIsUnknown(t *testing.T) {
	m := newScheduleModel(9, 50)
	m.ledger = NewLedger(nil, nil)
	for _, now := range []time.Time{ledgerStart, ledgerStart.Add(RefreshAge)} {
		renewals := 0
		if now.After(ledgerStart) {
			renewals = PriorityTarget + 1
			// No top-up is due, so the renewals alone have to reach the target.
			for n := 1; n < len(m.held); n++ {
				m.ledger.Start(Round{DatasetID: modelID(n)}, now.Add(-time.Hour))
			}
		}
		rounds := m.tick(now)
		if len(rounds) != PriorityDatasets+1 {
			t.Errorf("%d rounds, want one for each dataset", len(rounds))
		}
		for _, round := range rounds {
			if !round.Background && len(round.Refresh) != renewals {
				t.Errorf("a round renews %d passes, want %d", len(round.Refresh), renewals)
			}
		}
		passes := make(map[[20]byte]int)
		for _, pass := range m.ledger.Passes() {
			if pass.Time.Equal(now) {
				passes[pass.DatasetID]++
			}
		}
		for n := range m.held {
			passed, count := PriorityTarget+1, PriorityTarget
			if n == 0 { // a background round ends at one pass
				passed, count = 1, 0
			}
			if passes[modelID(n)] != passed {
				t.Errorf("dataset %d has %d fresh passes, want %d", n, passes[modelID(n)], passed)
			}
			if now.Equal(ledgerStart) && m.count(n, now) != count {
				t.Errorf("dataset %d has %d verified holders, want %d", n, m.count(n, now), count)
			}
		}
	}
	m.ledger.LearnOwn(netip.MustParseAddr("45.99.1.1"))
	if rounds := m.tick(ledgerStart.Add(RefreshAge + PriorityInterval)); len(rounds) != 1 || !rounds[0].Background {
		t.Errorf("rounds = %+v, want only a background round once the group is known", rounds)
	}
}

// A pass gets one renewal, also when the clock is set back after it.
func TestClockSetBackGivesNoSecondRenewal(t *testing.T) {
	m := newScheduleModel(1, 0)
	m.ledger.Record(Result{Peer: "45.33.1.1:1", DatasetID: modelID(0), Outcome: Pass, Time: ledgerStart})
	m.answer = func([20]byte, netip.AddrPort, time.Time) Outcome { return NoAnswer }
	asked := 0
	m.asked = func(Round, netip.AddrPort, time.Time) { asked++ }
	m.tick(ledgerStart.Add(RefreshAge))
	back := ledgerStart.Add(day)
	m.ledger.See(back)
	m.tick(back.Add(time.Hour))
	if got := m.count(0, back.Add(time.Hour)); asked != 1 || got != 1 {
		t.Errorf("the peer was asked %d times and counts %d, want once each", asked, got)
	}
}

func TestRenewalsDoNotPutOffTheTopUp(t *testing.T) {
	m := newScheduleModel(1, 0)
	for n, hour := range []int{5, 10, 15, 20} {
		peer := fmt.Sprintf("45.33.%d.1:1", n)
		m.ledger.Record(Result{Peer: peer, DatasetID: modelID(0), Outcome: Pass, Time: ledgerStart.Add(time.Duration(hour)*time.Hour - RefreshAge)})
	}
	for hour := range 48 {
		now := ledgerStart.Add(time.Duration(hour) * time.Hour)
		m.tick(now)
		if want := hour/6 + 1; m.lookups != want {
			t.Fatalf("hour %d: %d lookups, want %d", hour, m.lookups, want)
		}
		if got := m.count(0, now); got != 4 {
			t.Fatalf("hour %d: %d verified holders, want 4", hour, got)
		}
	}
}

// More passes grow old at once than one round needs, and only the last answer.
func TestRenewalsThatDoNotFitGetALaterRound(t *testing.T) {
	const passes = 2*PriorityTarget + 5
	m := newScheduleModel(1, 0)
	for n := range passes {
		m.ledger.Record(Result{Peer: fmt.Sprintf("45.33.%d.1:1", n), DatasetID: modelID(0), Outcome: Pass, Time: ledgerStart.Add(-RefreshAge)})
	}
	asked := make(map[netip.AddrPort]int)
	m.asked = func(_ Round, peer netip.AddrPort, now time.Time) {
		asked[peer]++
		turn := time.Duration(peer.Addr().As4()[2]) / PriorityTarget
		if want := ledgerStart.Add(turn * PriorityInterval); !now.Equal(want) {
			t.Errorf("%s was asked at %v, want %v", peer, now, want)
		}
	}
	m.answer = func(_ [20]byte, peer netip.AddrPort, _ time.Time) Outcome {
		if peer.Addr().As4()[2] < 2*PriorityTarget {
			return NoAnswer
		}
		return Pass
	}
	for hour := range 24 {
		m.tick(ledgerStart.Add(time.Duration(hour) * time.Hour))
	}
	if len(asked) != passes {
		t.Errorf("%d peers were asked, want %d", len(asked), passes)
	}
	for peer, times := range asked {
		if times != 1 {
			t.Errorf("%s was asked %d times", peer, times)
		}
	}
	if got := m.count(0, ledgerStart.Add(day)); got != 5 {
		t.Errorf("%d verified holders after the old passes expired, want 5", got)
	}
}

// A round that needs one pass renews one, the first to expire, and has places
// left for peers from a lookup when that fails.
func TestRoundRenewsOnlyWhatItNeeds(t *testing.T) {
	m := newScheduleModel(1, 0)
	put := func(n int, at time.Time) {
		m.ledger.Record(Result{Peer: fmt.Sprintf("45.33.%d.1:1", n), DatasetID: modelID(0), Outcome: Pass, Time: at})
	}
	for n := range PriorityTarget - 1 {
		put(n, ledgerStart)
	}
	for n := range PriorityPeers {
		put(100+n, ledgerStart.Add(-RefreshAge-time.Duration(n)*time.Minute))
	}
	m.answer = func([20]byte, netip.AddrPort, time.Time) Outcome { return NoAnswer }
	for turn := range 3 {
		now := ledgerStart.Add(time.Duration(turn) * PriorityInterval)
		rounds := m.tick(now)
		want := netip.AddrPortFrom(netip.AddrFrom4([4]byte{45, 33, byte(100 + PriorityPeers - 1 - turn), 1}), 1)
		if len(rounds) != 1 || !slices.Equal(rounds[0].Refresh, []netip.AddrPort{want}) || m.lookups != turn+1 {
			t.Fatalf("turn %d: rounds %+v after %d lookups, want one that renews %s", turn, rounds, m.lookups, want)
		}
		if rounds = m.tick(now.Add(time.Minute)); len(rounds) != 0 {
			t.Fatalf("turn %d: another round a minute later: %+v", turn, rounds)
		}
	}
}

func TestChooseLeavesGroupsAlone(t *testing.T) {
	m := newScheduleModel(1, 0)
	m.ledger.AddOwn(netip.MustParseAddr("45.33.9.9"))
	m.ledger.Record(Result{Outcome: Pass, Peer: "45.33.1.1:1", DatasetID: modelID(0), Time: ledgerStart})
	round, due := NextRound(m.held, m.ledger, ledgerStart)
	if !due {
		t.Fatal("no round is due")
	}
	got := round.Choose([]string{
		"45.33.9.1:1", "45.33.1.2:1", "127.0.0.1:1", "10.0.0.1:1", "nonsense", "45.33.2.1:1", "45.33.2.2:1", "[2600:1::1]:1",
	}, m.random.Shuffle)
	groups := make(map[netip.Prefix]bool)
	for _, peer := range got {
		group, _ := Group(peer.Addr())
		groups[group] = true
	}
	if len(got) != 2 || !groups[netip.MustParsePrefix("45.33.2.0/24")] || !groups[netip.MustParsePrefix("2600:1::/32")] {
		t.Errorf("chose %v", got)
	}
}

// With a fixed order, a few dead addresses could keep the others from being asked.
func TestChooseUsesTheShuffle(t *testing.T) {
	round := Round{peers: 1, skip: make(map[netip.Prefix]bool)}
	addresses := []string{"45.33.1.1:1", "45.33.2.1:1"}
	got := round.Choose(addresses, func(n int, swap func(i, j int)) { swap(0, n-1) })
	if want := []netip.AddrPort{netip.MustParseAddrPort("45.33.2.1:1")}; !slices.Equal(got, want) {
		t.Errorf("chose %v, want %v", got, want)
	}
}

// Twelve known holders would use up the round, and most of them are gone.
func TestStopCheckLeavesPlacesForNewPeers(t *testing.T) {
	ledger := newTestLedger()
	now := ledgerStart.Add(day)
	for n := range PriorityPeers {
		ledger.Record(Result{Outcome: Pass, Peer: fmt.Sprintf("45.33.%d.1:6881", n), DatasetID: modelID(0), Time: now.Add(time.Duration(n-60) * time.Minute)})
	}
	round, due := ledger.StopCheckRound(modelID(0), now)
	if !due || len(round.Refresh) != PriorityTarget || round.Refresh[0].Addr().String() != "45.33.11.1" {
		t.Fatalf("round = %+v, %v, want the %d that passed last", round, due, PriorityTarget)
	}
	for n, peer := range round.Refresh {
		outcome := NoAnswer
		if n < 4 {
			outcome = Pass
		}
		round.Took(peer, outcome)
	}
	if !round.LookUp() {
		t.Error("the round asks no peer from the DHT")
	}
}

// The first pass of each address family may be the client's own network, so more
// known holders are asked than the target.
func TestStopCheckAsksMoreWhileTheOwnGroupIsUnknown(t *testing.T) {
	now := ledgerStart.Add(day)
	ledger := NewLedger(nil, nil)
	for n := range 5 {
		for _, peer := range []string{fmt.Sprintf("45.33.%d.1:6881", n), fmt.Sprintf("[2600:%x::1]:6881", 0x1f00+n)} {
			ledger.Record(Result{Outcome: Pass, Peer: peer, DatasetID: modelID(0), Time: now.Add(-time.Hour)})
		}
	}
	round, due := ledger.StopCheckRound(modelID(0), now)
	if !due || len(round.Refresh) <= PriorityTarget || len(round.Refresh) >= PriorityPeers {
		t.Fatalf("%d known peers, due %v", len(round.Refresh), due)
	}
	fresh := ledger.Fresh()
	for _, peer := range round.Refresh {
		round.Took(peer, Pass)
		fresh.Record(Result{Outcome: Pass, Peer: peer.String(), DatasetID: modelID(0), Time: now})
	}
	if count, _ := fresh.VerifiedHolders(modelID(0), now); count.Int() < PriorityTarget || !round.Done() {
		t.Errorf("%d verified holders after %d passes, done %v", count.Int(), len(round.Refresh), round.Done())
	}
}
