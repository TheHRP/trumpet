package holderestimate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var t0 = time.Unix(1_800_000_000, 0)

func day(n float64) time.Time { return t0.Add(time.Duration(n * float64(Slot))) }

// daily records one count a day from t0 on. A negative count is a failed lookup
// and a gap is a day offline.
const gap = math.MinInt

func daily(counts ...int) (samples store.HolderSamples) {
	for n, count := range counts {
		switch {
		case count == gap:
		case count < 0:
			samples = Miss(samples, day(float64(n)))
		default:
			samples = Record(samples, day(float64(n)), count)
		}
	}
	return samples
}

func TestEstimate(t *testing.T) {
	for _, test := range []struct {
		name   string
		counts []int
		at     float64
		known  bool
		sum    int
		low    bool
	}{
		{"steady", []int{5, 5, 5, 5, 5, 5, 5}, 7, true, 35, false},
		{"one holder online one day in seven", []int{2, 2, 2, 3, 2, 2, 2}, 7, true, 15, true},
		{"at the floor", []int{3, 3, 3, 3, 3, 3, 3}, 7, true, 21, false},
		{"just below the floor", []int{2, 3, 3, 3, 3, 3, 3}, 7, true, 20, true},
		{"no holders", []int{0, 0, 0, 0, 0, 0, 0}, 7, true, 0, true},
		{"nothing", nil, 7, false, 0, false},
		{"six slots", []int{1, 1, 1, 1, 1, 1}, 6, false, 0, false},
		{"seventh slot not over", []int{1, 1, 1, 1, 1, 1, 1}, 6.99, false, 0, false},
		{"first slot has left the window", []int{90, 1, 1, 1, 1, 1, 1, 1}, 8, true, 7, true},
		{"eighth slot in progress", []int{4, 4, 4, 4, 4, 4, 4, 90}, 7.5, true, 28, false},
		{"offline for a day", []int{1, 1, 1, gap, 1, 1, 1, 1}, 8, false, 0, false},
		{"seven days after the gap", []int{1, 1, 1, gap, 1, 1, 1, 1, 1, 1, 1}, 11, true, 7, true},
		{"a failed lookup", []int{1, 1, 1, -1, 1, 1, 1, 1}, 8, false, 0, false},
		{"stale", []int{1, 1, 1, 1, 1, 1, 1}, 8, false, 0, false},
		{"clock set back", []int{1, 1, 1, 1, 1, 1, 1}, -1, false, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := Of(daily(test.counts...), day(test.at))
			if got.Known() != test.known || got.sum != test.sum || got.BelowFloor() != test.low || got.Mean() != float64(test.sum)/7 {
				t.Errorf("estimate = %+v (mean %v, below the floor %v)", got, got.Mean(), got.BelowFloor())
			}
		})
	}
}

func TestRecordPrunesOldSamplesAndKeepsSlots(t *testing.T) {
	var samples store.HolderSamples
	for n := range 30 {
		// Late in its slot by up to 12 hours, which must not move the slots.
		samples = Record(samples, day(float64(n)+float64(n%2)/2), n)
	}
	if want := []int{22, 23, 24, 25, 26, 27, 28, 29}; !slices.Equal(samples.Counts, want) || !samples.Start.Equal(day(22)) {
		t.Errorf("after 30 days: %+v, want %v from day 22", samples, want)
	}
	if again := Record(samples, day(29.9), 99); !reflect.DeepEqual(again, samples) {
		t.Errorf("a second sample in one slot gave %+v", again)
	}
}

// peerList is a fake swarm: the peers of one dataset, by address.
type peerList struct {
	full      map[string]bool
	connected []swarm.Peer
	asked     chan string
	err       error
}

func (p peerList) Peers([20]byte) ([]swarm.Peer, error) { return p.connected, p.err }

func (p peerList) ClaimsAll(_ context.Context, _ [20]byte, peer string, pieces int) (bool, error) {
	if pieces != 3 {
		return false, fmt.Errorf("asked for %d pieces", pieces)
	}
	p.asked <- peer
	full, online := p.full[peer]
	if !online {
		return false, errors.New("offline")
	}
	return full, nil
}

func TestCount(t *testing.T) {
	swarmOf := func(connected ...swarm.Peer) peerList {
		return peerList{asked: make(chan string, 100), connected: connected, full: map[string]bool{
			"192.0.2.1:1": true, "192.0.2.1:2": true, "192.0.2.2:1": true, "[2001:db8::1]:1": true, "192.0.2.3:1": false,
		}}
	}
	many := func(n int) (addresses []string) {
		for i := range n {
			addresses = append(addresses, fmt.Sprintf("192.0.2.1:%d", i+1))
		}
		return addresses
	}
	count := func(p peerList, addresses []string) (int, error) {
		return Count(t.Context(), p, [20]byte{1}, 2*swarm.DefaultPieceLength+1, addresses, make(chan struct{}, 2))
	}
	for _, test := range []struct {
		name      string
		addresses []string
		want      int
	}{
		{"no peers", nil, 0},
		{"full-claim peers", []string{"192.0.2.1:1", "192.0.2.2:1", "[2001:db8::1]:1"}, 3},
		{"two ports on one host", []string{"192.0.2.1:1", "192.0.2.1:2", "[::ffff:192.0.2.1]:1"}, 1},
		{"a downloader and a silent peer", []string{"192.0.2.3:1", "192.0.2.4:1", "192.0.2.2:1"}, 1},
		{"bad addresses", []string{"", "192.0.2.1", "192.0.2.1:0"}, 0},
		{"the most addresses", many(MaxAddresses), 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, err := count(swarmOf(), test.addresses); err != nil || got != test.want {
				t.Errorf("count = %d, %v, want %d", got, err, test.want)
			}
		})
	}

	hostile := swarmOf()
	if _, err := count(hostile, many(MaxAddresses+1)); !errors.Is(err, ErrTooManyAddresses) || len(hostile.asked) != 0 {
		t.Errorf("too many addresses: %v after %d connections", err, len(hostile.asked))
	}

	// A peer already connected from another port is not dialled again. One that
	// the DHT did not name does not count.
	known := swarmOf(swarm.Peer{Address: "192.0.2.4:50000", ClaimsAll: true}, swarm.Peer{Address: "192.0.2.9:1", ClaimsAll: true})
	if got, err := count(known, []string{"192.0.2.4:1"}); err != nil || got != 1 || len(known.asked) != 0 {
		t.Errorf("a connected holder: count = %d, %v after %d connections", got, err, len(known.asked))
	}

	// A torrent that is not open is normal. A client that is not running is not.
	closed := swarmOf()
	closed.err = swarm.ErrTorrentNotFound
	if got, err := count(closed, []string{"192.0.2.1:1"}); err != nil || got != 1 {
		t.Errorf("without the torrent open: count = %d, %v", got, err)
	}
	closed.err = errors.New("not running")
	if got, err := count(closed, []string{"192.0.2.1:1"}); !errors.Is(err, closed.err) {
		t.Errorf("a client that is not running gives %d, %v, not an error", got, err)
	}

	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Count(stopped, swarmOf(), [20]byte{1}, 1, nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a stopping client gives %v, not a count", err)
	}
}

// candidates returns datasets with real u values for one client.
func candidates(count int) (datasets []Dataset, near int) {
	for n := range count {
		id := [20]byte{byte(n), byte(n >> 8), 1}
		dataset := Dataset{ID: fmt.Sprintf("%x", id), U: place.U(place.ClientID{1}, id)}
		if dataset.U <= NearRamp {
			near++
		}
		datasets = append(datasets, dataset)
	}
	return datasets, near
}

// The approved numbers are 228.6 lookups a day for 1,000 candidates and 2,285.7
// for 10,000, when u is uniform. The near share of these fixed IDs is a little
// off 10%, so the exact expression gets 1% and the approved number 5%.
func TestLookupsPerDay(t *testing.T) {
	for _, test := range []struct {
		candidates int
		approved   float64
	}{{1_000, 228.6}, {10_000, 2_285.7}} {
		t.Run(fmt.Sprint(test.candidates), func(t *testing.T) {
			t.Parallel()
			datasets, near := candidates(test.candidates)
			byID := make(map[string]*Dataset)
			for i := range datasets {
				byID[datasets[i].ID] = &datasets[i]
			}
			const days, step = 21, time.Hour
			perDay := make([]int, days)
			budget := near + (test.candidates-near+Window-1)/Window
			for now := day(0); now.Before(day(days)); now = now.Add(step) {
				for _, due := range Plan(datasets, now) {
					perDay[int(now.Sub(t0)/Slot)]++
					byID[due.ID].Samples = Record(due.Samples, now, 5)
				}
			}
			total := 0
			for n, lookups := range perDay {
				if lookups > budget {
					t.Errorf("day %d took %d lookups, over the budget of %d", n, lookups, budget)
				}
				total += lookups
			}
			exact := float64(near) + float64(test.candidates-near)/Window
			got := float64(total) / days
			if math.Abs(got-exact) > exact*0.01 || math.Abs(got-test.approved) > test.approved*0.05 {
				t.Errorf("%.1f lookups a day, want %.1f for %d near datasets and about %.1f", got, exact, near, test.approved)
			}
			for _, dataset := range datasets {
				if dataset.Samples.Start.IsZero() {
					t.Fatalf("dataset %s with u %v was never sampled", dataset.ID, dataset.U)
				}
				if dataset.U <= NearRamp && Of(dataset.Samples, day(days)).Mean() != 5 {
					t.Fatalf("near dataset %s has the estimate %+v, want 5", dataset.ID, Of(dataset.Samples, day(days)))
				}
			}
		})
	}
}

func TestPlanTakesTheLowestUFirst(t *testing.T) {
	datasets, near := candidates(10_000)
	due := Plan(datasets, t0)
	if len(due) != near+(10_000-near+Window-1)/Window {
		t.Errorf("the first plan has %d lookups", len(due))
	}
	if !slices.IsSortedFunc(due, func(a, b Dataset) int { return int(math.Copysign(1, a.U-b.U)) }) {
		t.Error("the first plan is not in order of u")
	}
	// A far dataset in a daily sequence goes before new weekly ones.
	low := Dataset{ID: "low", U: 0.99, Samples: daily(2)}
	due = Plan([]Dataset{{ID: "new", U: 0.5}, low}, day(1))
	if len(due) != 2 || due[0].ID != "low" {
		t.Errorf("plan = %+v, want the daily sequence first", due)
	}
}

// TestSchedule samples one dataset for some weeks and lists the days it was
// looked up on.
func TestSchedule(t *testing.T) {
	steady := func(int) int { return 5 }
	for _, test := range []struct {
		name  string
		u     float64
		count func(day int) int
		days  int
		want  []int
	}{
		{"near", 0.10, steady, 4, []int{0, 1, 2, 3}},
		{"near retries a failed lookup the next day only", 0.10, func(int) int { return -1 }, 4, []int{0, 1, 2, 3}},
		{"far", 0.11, steady, 22, []int{0, 7, 14, 21}},
		{"far waits a week after a failed lookup", 0.11, func(int) int { return -1 }, 15, []int{0, 7, 14}},
		{"far with one low sample", 0.11, func(day int) int { return map[bool]int{true: 2, false: 5}[day == 7] }, 28,
			[]int{0, 7, 8, 9, 10, 11, 12, 13, 20, 27}},
		{"far below the floor until day 9", 0.11, func(day int) int { return map[bool]int{true: 2, false: 3}[day < 9] }, 30,
			// The last low sample is on day 8, and the window from day 9 on is at the floor.
			[]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 22, 29}},
		{"far misses a day of its daily sequence", 0.11, func(day int) int { return map[bool]int{true: -1, false: 2}[day == 2] }, 12,
			[]int{0, 1, 2, 9, 10, 11}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dataset := Dataset{U: test.u}
			var got []int
			for hour := range test.days * 24 {
				now := t0.Add(time.Duration(hour) * time.Hour)
				if len(Plan([]Dataset{dataset}, now)) == 0 {
					continue
				}
				got = append(got, hour/24)
				if count := test.count(hour / 24); count < 0 {
					dataset.Samples = Miss(dataset.Samples, now)
				} else {
					dataset.Samples = Record(dataset.Samples, now, count)
				}
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("looked up on days %v, want %v", got, test.want)
			}
		})
	}
}

// AGENTS.md rule 6: an estimate must not reach the eviction rule. The import
// graph test in internal/place keeps this package out of the eviction code;
// this one keeps the type out of the rule's input.
func TestEstimateIsNoEvictionInput(t *testing.T) {
	estimate := reflect.TypeFor[Estimate]()
	input := reflect.TypeFor[place.EvictionInput]()
	for i := range input.NumField() {
		if field := input.Field(i); estimate.ConvertibleTo(field.Type) {
			t.Errorf("an Estimate fits EvictionInput.%s", field.Name)
		}
	}
}
