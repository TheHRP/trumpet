package audit

import (
	"bytes"
	"cmp"
	"maps"
	"net/netip"
	"slices"
	"time"
)

// The approved audit schedule's starting values.
const (
	// PriorityDatasets is how many of the worst-scoring held datasets are kept
	// ready for an eviction, besides the pending victims.
	PriorityDatasets = 8
	// PriorityTarget is the verified holders sought for each of them: the five
	// an eviction needs and one spare. The count leaves one group out while this
	// client's own is unknown, so a round then goes on to one group more.
	PriorityTarget = 6
	// PriorityInterval is the wait between two rounds that look for more.
	PriorityInterval = 6 * time.Hour
	// PriorityPeers is how many peers one priority round may ask.
	PriorityPeers = 12
	// RefreshAge is the age at which a priority dataset's pass is renewed.
	RefreshAge = 6 * 24 * time.Hour
	// BackgroundInterval is the wait between two rounds for other datasets.
	BackgroundInterval = time.Hour
	// BackgroundPeers is how many peers one background round may ask. It ends
	// at the first pass.
	BackgroundPeers = 3
	// RetryDelay is the wait before the one retry of a peer that did not answer.
	RetryDelay = 60 * time.Second
	// LookupTimeout bounds the DHT lookup of a round.
	LookupTimeout = 60 * time.Second
)

// Held is one dataset this client holds complete. A higher score is worse.
// Wanted marks a dataset that fill wants, which no eviction may take now, and
// Victim one chosen to make room for a replacement.
type Held struct {
	DatasetID      [20]byte
	Score          float64
	Wanted, Victim bool
}

// WorstFirst orders held datasets as eviction takes them: the worst score
// first, and equal scores by the higher dataset ID first.
func WorstFirst(a, b Held) int {
	return cmp.Or(cmp.Compare(b.Score, a.Score), bytes.Compare(b.DatasetID[:], a.DatasetID[:]))
}

// Round is the next audits to run for one dataset. The caller asks the peers in
// Refresh and then, if LookUp says so, those Choose picks from one fresh DHT
// lookup. It reports each peer's last result to Took and stops when Done.
type Round struct {
	DatasetID  [20]byte
	Background bool
	// Refresh holds peers whose passes are about to expire.
	Refresh []netip.AddrPort

	topUp bool
	// need is how many more passes end the round, and peers how many more
	// peers it may ask.
	need, peers int
	// skip holds the groups not to ask: this client's own, those with a pass
	// that need not be renewed yet, and those this round has asked.
	skip map[netip.Prefix]bool
	// unknown says which passes will not count. Nil in a background round, which
	// one pass ends.
	unknown ownUnknown
}

// NextRound returns the round to run now, or false when none is due. It keeps
// PriorityTarget verified holders for the pending victims and PriorityDatasets
// others, worst score first: those an eviction may take, and then the wanted
// ones, which are next when newer datasets push them out. It otherwise audits the held dataset it has left
// alone the longest, one per BackgroundInterval.
func NextRound(held []Held, ledger *Ledger, now time.Time) (Round, bool) {
	if !clockSet(now) {
		return Round{}, false
	}
	held = slices.SortedFunc(slices.Values(held), func(a, b Held) int {
		if a.Wanted != b.Wanted {
			if b.Wanted {
				return -1
			}
			return 1
		}
		return WorstFirst(a, b)
	})
	var others []Held
	for rank, dataset := range held {
		if rank >= PriorityDatasets && !dataset.Victim {
			others = append(others, dataset)
			continue
		}
		if round, due := ledger.priorityRound(dataset.DatasetID, now); due {
			return round, true
		}
	}

	for _, tally := range ledger.tallies {
		if younger(tally.Background, now, BackgroundInterval) {
			return Round{}, false
		}
	}
	if len(others) == 0 {
		return Round{}, false
	}
	next := slices.MinFunc(others, func(a, b Held) int {
		return ledger.lastRound(a.DatasetID, now).Compare(ledger.lastRound(b.DatasetID, now))
	})
	return Round{
		DatasetID: next.DatasetID, Background: true, topUp: true,
		need: 1, peers: BackgroundPeers, skip: ledger.settled(next.DatasetID, now),
	}, true
}

// StopCheckRound returns the round of a stop-and-check that starts now, just after
// this client stopped serving the dataset. No earlier pass counts for it. The peers
// that passed last are asked first, but they only nominate: the check counts their
// new answers. There are no more of them than the round needs, so that places are
// left for peers from a lookup. It returns false when the clock is not set.
func (l *Ledger) StopCheckRound(datasetID [20]byte, now time.Time) (Round, bool) {
	round, due := NextRound([]Held{{DatasetID: datasetID}}, l.Fresh(), now)
	known := slices.DeleteFunc(l.Passes(), func(pass PassRecord) bool { return pass.DatasetID != datasetID })
	slices.SortStableFunc(known, func(a, b PassRecord) int { return b.Time.Compare(a.Time) })
	all := round // as if every one passes
	all.unknown = maps.Clone(round.unknown)
	for _, pass := range known {
		if all.need <= 0 {
			break
		}
		round.Refresh = append(round.Refresh, pass.Peer)
		all.passed(pass.Peer)
	}
	return round, due
}

func (l *Ledger) priorityRound(datasetID [20]byte, now time.Time) (Round, bool) {
	round := Round{DatasetID: datasetID, need: PriorityTarget, peers: PriorityPeers, skip: l.settled(datasetID, now), unknown: l.unknownOwn()}
	last := l.tallies[datasetID].Priority
	var old []PassRecord
	newlyOld := false
	for _, pass := range l.Passes() {
		if pass.DatasetID != datasetID || !younger(pass.Time, now, Validity) {
			continue
		}
		if younger(pass.Time, now, RefreshAge) {
			round.passed(pass.Peer)
		} else if pass.Renewed.IsZero() || pass.Renewed.After(now) {
			// Once per pass. If it fails, the top-up rounds take over.
			old = append(old, pass)
			newlyOld = newlyOld || pass.Time.Add(RefreshAge).After(last)
		}
	}
	if round.need <= 0 {
		return Round{}, false
	}
	// No more than the round needs, so that each is asked and places are left for
	// peers from a lookup. The first to expire go first.
	slices.SortStableFunc(old, func(a, b PassRecord) int { return a.Time.Compare(b.Time) })
	all := round // as if every renewal passes
	all.unknown = maps.Clone(round.unknown)
	for _, pass := range old {
		if all.need <= 0 {
			break
		}
		round.Refresh = append(round.Refresh, pass.Peer)
		all.passed(pass.Peer)
	}
	round.topUp = !younger(last, now, PriorityInterval)
	// Every round starts the wait for the next one again. So renewals that cannot
	// reach the target alone wait for the next top-up, and so do those that the
	// last round left over.
	return round, round.topUp || newlyOld && all.need <= 0
}

// settled returns the groups a round for the dataset leaves alone from the start.
func (l *Ledger) settled(datasetID [20]byte, now time.Time) map[netip.Prefix]bool {
	skip := maps.Clone(l.own)
	for key, pass := range l.passes {
		if key.datasetID == datasetID && younger(pass.Time, now, RefreshAge) {
			skip[key.group] = true
		}
	}
	return skip
}

// lastRound is when the dataset last had a round of either kind. A time in the
// future comes from a clock that was set back, and is left out.
func (l *Ledger) lastRound(datasetID [20]byte, now time.Time) time.Time {
	var last time.Time
	tally := l.tallies[datasetID]
	for _, start := range []time.Time{tally.Priority, tally.Background} {
		if start.After(last) && !start.After(now) {
			last = start
		}
	}
	return last
}

// Done reports whether the round has the passes it needs or has asked as many
// peers as it may.
func (r *Round) Done() bool { return r.need <= 0 || r.peers <= 0 }

// LookUp reports whether the round goes on with peers from the DHT: when it is
// time to look for more, or at once when a refresh did not pass.
func (r *Round) LookUp() bool { return r.topUp && !r.Done() }

// Took records the last outcome of the audit of one peer in this round.
func (r *Round) Took(peer netip.AddrPort, outcome Outcome) {
	if group, ok := Group(peer.Addr()); ok {
		r.skip[group] = true
	}
	r.peers--
	if outcome == Pass {
		r.passed(peer)
	} else {
		r.topUp = true
	}
}

func (r *Round) passed(peer netip.AddrPort) {
	if group, ok := Group(peer.Addr()); ok && r.unknown.counts(group) {
		r.need--
	}
}

// Choose picks the peers to ask from the addresses a DHT lookup returned, in
// the order to ask them: one per network group, and none in a group the round
// leaves alone. An address only nominates a peer. shuffle decides the order, so
// that a few dead addresses cannot keep the others from being asked.
func (r *Round) Choose(addresses []string, shuffle func(n int, swap func(i, j int))) []netip.AddrPort {
	addresses = slices.Clone(addresses)
	shuffle(len(addresses), func(i, j int) { addresses[i], addresses[j] = addresses[j], addresses[i] })
	taken := maps.Clone(r.skip)
	var peers []netip.AddrPort
	for _, address := range addresses {
		peer, group, ok := parsePeer(address)
		if !ok || taken[group] {
			continue
		}
		taken[group] = true
		if peers = append(peers, peer); len(peers) >= r.peers {
			break
		}
	}
	return peers
}
