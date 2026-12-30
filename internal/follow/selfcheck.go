package follow

import (
	"cmp"
	"slices"
	"time"
)

// SelfCheckCycle is how often every piece this client stores is read again, to
// find data the disk has damaged silently.
const SelfCheckCycle = 30 * 24 * time.Hour

// selfCheckGap is how long a client may go without a look for a due self-check
// before what is overdue is spread out again, as after a start. The computer was
// asleep for that long.
const selfCheckGap = 24 * time.Hour

// selfChecked is one held dataset and when its pieces last passed a full check.
type selfChecked struct {
	id   string
	last time.Time
}

// nextSelfCheck returns the held dataset to check next and when that is due. It
// is pure. The dataset with the earliest deadline goes first, and it is due
// early enough for all of them to meet their deadlines one step apart, a step
// being the cycle divided by the number of datasets. So datasets that arrived
// together spread out, and a new one never delays the others. A client that is
// behind, because it was off, does not catch up at once: from the latest check
// on, it goes only as fast as the deadlines need.
//
// A deadline is one cycle after the last check. A dataset with no usable time,
// or already overdue at started, when this process began, gets a place in the
// cycle that starts then: the first is due at once, the rest a step apart. Those
// never checked go first and then the oldest check, so that a client that only
// ever runs for a short time still reaches every dataset.
// started must not be after now.
func nextSelfCheck(held []selfChecked, started, now time.Time, cycle time.Duration) (id string, due time.Time) {
	if len(held) == 0 {
		return "", time.Time{}
	}
	type place struct {
		id       string
		deadline time.Time
	}
	step := cycle / time.Duration(len(held))
	var places []place
	var unknown []selfChecked
	var latest time.Time // the latest check of all
	done := 0            // checked since started, so their places are used
	for _, dataset := range held {
		// A time in the future proves nothing: the clock was set back.
		if dataset.last.After(now) {
			dataset.last = time.Time{}
		}
		if dataset.last.After(latest) {
			latest = dataset.last
		}
		if dataset.last.Before(started.Add(-cycle)) {
			unknown = append(unknown, dataset)
			continue
		}
		if !dataset.last.Before(started) {
			done++
		}
		places = append(places, place{dataset.id, dataset.last.Add(cycle)})
	}
	slices.SortFunc(unknown, func(a, b selfChecked) int {
		return cmp.Or(a.last.Compare(b.last), cmp.Compare(a.id, b.id))
	})
	for i, dataset := range unknown {
		places = append(places, place{dataset.id, started.Add(time.Duration(done+i) * step)})
	}
	slices.SortFunc(places, func(a, b place) int {
		return cmp.Or(a.deadline.Compare(b.deadline), cmp.Compare(a.id, b.id))
	})
	due = places[0].deadline
	pace := due.Sub(latest)
	for i, place := range places {
		if start := place.deadline.Add(-time.Duration(i) * step); start.Before(due) {
			due = start
		}
		pace = min(pace, place.deadline.Sub(latest)/time.Duration(i+1))
	}
	if paced := latest.Add(pace); paced.After(due) {
		due = paced
	}
	return places[0].id, due
}
