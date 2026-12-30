package place

import (
	"math"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
)

const rescueID = "0000000000000000000000000000000000000001"

var (
	rescueRules = RescueRules{Floor: 3, Step: RescueStep}
	rescueStart = time.Unix(1_800_000_000, 0)
)

// clientWithU returns the first client ID in a fixed sequence whose u for the
// rescue dataset is in (low, high].
func clientWithU(t *testing.T, low, high float64) ClientID {
	t.Helper()
	id := mustDatasetID(t, rescueID)
	for _, client := range randomClientIDs(7, 100000) {
		if u := U(client, id); u > low && u <= high {
			return client
		}
	}
	t.Fatalf("no client ID has a u in (%v, %v]", low, high)
	return ClientID{}
}

// lowInput is a dataset seen with two holders, days after its rescue started.
func lowInput(client ClientID, days float64) RescueInput {
	return RescueInput{
		Rules: rescueRules, ClientID: client,
		Dataset: index.Dataset{DatasetID: rescueID, Collection: "data", Status: index.StatusListed},
		Known:   true, Holders: 2, WindowEnd: rescueStart, Start: rescueStart,
		Now: rescueStart.Add(time.Duration(days * float64(24*time.Hour))),
	}
}

func TestDecideRescueConditions(t *testing.T) {
	client := clientWithU(t, 0, 0.005)
	for _, test := range []struct {
		name   string
		change func(*RescueInput)
		rescue bool
	}{
		{"two holders", func(*RescueInput) {}, true},
		{"just below the floor", func(in *RescueInput) { in.Holders = 20.0 / 7 }, true},
		{"at the floor", func(in *RescueInput) { in.Holders = 3 }, false},
		{"five holders", func(in *RescueInput) { in.Holders = 5 }, false},
		{"another floor", func(in *RescueInput) { in.Holders, in.Rules.Floor = 5, 6 }, true},
		{"not enough observations", func(in *RescueInput) { in.Known, in.Holders = false, 0 }, false},
		{"retired", func(in *RescueInput) { in.Dataset.Status = index.StatusRetired }, false},
		{"deleted", func(in *RescueInput) { in.Dataset.Status = index.StatusDeleted }, false},
		{"voided", func(in *RescueInput) { in.Dataset.Status = index.StatusVoided }, false},
		{"dropped", func(in *RescueInput) { in.Dropped = true }, false},
		{"skipped", func(in *RescueInput) { in.Skip = []string{"data"} }, false},
		{"not in --only", func(in *RescueInput) { in.Only = []string{"music"} }, false},
		{"in --only", func(in *RescueInput) { in.Only = []string{"data"} }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			in := lowInput(client, 0)
			test.change(&in)
			started, fresh := RescueOver, NoRescue
			if test.rescue {
				started, fresh = RescueJoinNow, RescueJoinNow
			}
			if got := DecideRescue(in); got.State != started {
				t.Errorf("during a rescue: %+v, want state %d", got, started)
			}
			in.Start = time.Time{}
			got := DecideRescue(in)
			if got.State != fresh || test.rescue && !got.Start.Equal(in.WindowEnd) || !test.rescue && !got.Start.IsZero() {
				t.Errorf("without a rescue: %+v, want state %d", got, fresh)
			}
		})
	}
}

func TestDecideRescueDays(t *testing.T) {
	for _, test := range []struct {
		low, high float64
		joinDay   int
	}{{0.004, 0.005, 1}, {0.034, 0.035, 4}, {0.99, 1, 100}} {
		client := clientWithU(t, test.low, test.high)
		for _, days := range []float64{-3, -0.5, 0, 0.99, 1, 2.99, 3, 3.5, 98.99, 99, 99.5, 1000} {
			day := 0
			if days >= 0 {
				day = min(int(days)+1, 100)
			}
			want := RescueDecision{State: RescueWaiting, Start: rescueStart, Day: day, JoinDay: test.joinDay}
			if day >= test.joinDay {
				want.State = RescueJoinNow
			}
			if got := DecideRescue(lowInput(client, days)); got != want {
				t.Errorf("u <= %v, %v days after the start: %+v, want %+v", test.high, days, got, want)
			}
		}
	}
	// With another ramp step.
	in := lowInput(clientWithU(t, 0.034, 0.035), 1)
	in.Rules.Step = 2
	if got := DecideRescue(in); got.JoinDay != 2 || got.State != RescueJoinNow {
		t.Errorf("with a 2%% ramp: %+v, want day 2", got)
	}
}

// On no day may more clients join than the ramp's share: that is what keeps
// every client from downloading the same dataset at once.
func TestRescueDoesNotStampede(t *testing.T) {
	const clients = 1000
	id := mustDatasetID(t, rescueID)
	ids := randomClientIDs(58, clients)
	before := 0
	for day := 1; day <= 100; day++ {
		joined := 0
		for _, client := range ids {
			joins := DecideRescue(lowInput(client, float64(day)-0.5)).State == RescueJoinNow
			if share := float64(day) / 100; joins != (U(client, id) <= share) {
				t.Fatalf("day %d: a client with u = %v joins: %v", day, U(client, id), joins)
			}
			if joins {
				joined++
			}
		}
		// The number under the ramp is binomial, so four standard deviations.
		p := float64(day) / 100
		if tolerance := 4 * math.Sqrt(clients*p*(1-p)); math.Abs(float64(joined)-clients*p) > tolerance {
			t.Errorf("day %d: %d of %d have joined, want %.0f ± %.0f", day, joined, clients, clients*p, tolerance)
		}
		if joined < before {
			t.Errorf("day %d: %d have joined, fewer than the %d before", day, joined, before)
		}
		before = joined
	}
	if before != clients {
		t.Errorf("%d of %d joined by day 100", before, clients)
	}
}
