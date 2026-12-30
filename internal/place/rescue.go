package place

import (
	"sort"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
)

const (
	// RescueStep is the starting value of the ramp: the percentage of all
	// possible u values that joins on each day.
	RescueStep = 1
	// lastRampDay is the day on which every remaining client joins.
	lastRampDay = 100
	rampDay     = 24 * time.Hour
)

// RescueRules are the numbers of the rescue rules that DecideRescue applies.
// The observation window belongs to the estimate, which is not known before it
// is full.
type RescueRules struct {
	// Floor is the rescue floor: a mean below it is too few holders.
	Floor int
	// Step is the percentage of possible u values that joins on each day.
	Step int
}

// RescueInput is what one client knows about one dataset. The holder estimate
// is weak evidence, so nothing here may reach an eviction.
type RescueInput struct {
	Rules    RescueRules
	ClientID ClientID
	Dataset  index.Dataset
	// Only and Skip are the volunteer's filters, and Dropped is set when the
	// dataset is on the local drop list.
	Only, Skip []string
	Dropped    bool
	// Known is false while there are not enough observations. Holders is the
	// mean of the observation window, which ended at WindowEnd.
	Known     bool
	Holders   float64
	WindowEnd time.Time
	// Start is when the current rescue started, or zero outside a rescue.
	Start time.Time
	Now   time.Time
}

// RescueState is the answer of DecideRescue.
type RescueState int

const (
	// NoRescue means the dataset is not a rescue for this client.
	NoRescue RescueState = iota
	// RescueWaiting means it is one, but u is not under the ramp yet.
	RescueWaiting
	// RescueJoinNow means it is one, and u is under the ramp.
	RescueJoinNow
	// RescueOver means the rescue that began at the input's Start has ended.
	RescueOver
)

// RescueDecision is the answer for one dataset. Start, Day and JoinDay are set
// during a rescue only. Day 1 begins at Start.
type RescueDecision struct {
	State   RescueState
	Start   time.Time
	Day     int
	JoinDay int
}

// DecideRescue applies ARCHITECTURE.md, "Rescue timing", to one dataset. It is
// pure. It does not look at free space or at what is held, and a rescue that is
// over asks for nothing to be removed.
func DecideRescue(in RescueInput) RescueDecision {
	id, ok := parseDatasetID(datasetKey(in.Dataset))
	if !ok || in.Dropped || !IsCandidate(in.Dataset, in.Only, in.Skip) ||
		!in.Known || in.Holders >= float64(in.Rules.Floor) {
		if in.Start.IsZero() {
			return RescueDecision{}
		}
		return RescueDecision{State: RescueOver}
	}
	decision := RescueDecision{State: RescueWaiting, Start: in.Start}
	if decision.Start.IsZero() {
		decision.Start = in.WindowEnd
	}
	// A clock that was set back must not make a client join early.
	if !in.Now.Before(decision.Start) {
		decision.Day = int(min(in.Now.Sub(decision.Start)/rampDay+1, lastRampDay))
	}
	k := kFromHash(digest(in.ClientID, id))
	decision.JoinDay = 1 + sort.Search(lastRampDay-1, func(n int) bool {
		return rescueJoinK(k, (n+1)*in.Rules.Step)
	})
	if decision.Day >= decision.JoinDay {
		decision.State = RescueJoinNow
	}
	return decision
}
