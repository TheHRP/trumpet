package audit

import (
	"bytes"
	"cmp"
	"maps"
	"net/netip"
	"slices"
	"time"
)

const (
	// Validity is how long a pass counts: while now - pass time < 7 days.
	Validity = 7 * 24 * time.Hour

	ipv4GroupBits = 24
	ipv6GroupBits = 32
)

// PassRecord is the last audit one network group passed for one dataset. Peer
// is the address that was asked. Renewed is the start of the round that was to
// renew the pass, or zero: a pass gets one renewal.
type PassRecord struct {
	DatasetID     [20]byte
	Peer          netip.AddrPort
	Time, Renewed time.Time
}

// Tally is what the ledger keeps about one dataset besides its passes: how its
// audits ended, for reporting only, and when its last rounds started, for the
// schedule. None of it is evidence.
type Tally struct {
	Passed, Failed, NoAnswer uint64
	// Priority and Background are the starts of the last round of each kind.
	Priority, Background time.Time
}

// Ledger holds this client's own audit results. It lives in the state cache, so
// it can be lost. Every count then starts again from zero, which can only delay
// an eviction: the safe direction. It is not safe for concurrent use.
type Ledger struct {
	passes  map[passKey]PassRecord
	tallies map[[20]byte]Tally
	// own holds the network groups this client is known to be in, and learned
	// those of them that only an audit could show. They are saved: after a
	// restart, a neighbour in one could count until an audit shows it again.
	own, learned map[netip.Prefix]bool
	// seen is the latest clock reading. No pass is later.
	seen time.Time
}

type passKey struct {
	datasetID [20]byte
	group     netip.Prefix
}

// NewLedger returns a ledger with the given saved contents. A pass from an
// address that is not public or has no port is left out, because no audit can
// have asked it, and so is one without a time. A pass for a dataset without a tally is left out too:
// the ledger does not cover that dataset.
func NewLedger(passes []PassRecord, tallies map[[20]byte]Tally) *Ledger {
	l := &Ledger{
		passes:  make(map[passKey]PassRecord),
		tallies: make(map[[20]byte]Tally),
		own:     make(map[netip.Prefix]bool),
		learned: make(map[netip.Prefix]bool),
	}
	for _, pass := range passes {
		_, covered := tallies[pass.DatasetID]
		if group, ok := Group(pass.Peer.Addr()); ok && covered && pass.Peer.Port() != 0 && clockSet(pass.Time) {
			pass.Time = wholeSeconds(pass.Time)
			l.add(group, pass)
		}
	}
	maps.Copy(l.tallies, tallies)
	return l
}

// Clone returns a copy that shares nothing with l.
func (l *Ledger) Clone() *Ledger {
	return &Ledger{
		passes: maps.Clone(l.passes), tallies: maps.Clone(l.tallies),
		own: maps.Clone(l.own), learned: maps.Clone(l.learned), seen: l.seen,
	}
}

// Fresh returns a ledger without audit results that knows the same own groups. A
// stop-and-check starts with one, because no earlier pass counts for it.
func (l *Ledger) Fresh() *Ledger {
	fresh := NewLedger(nil, nil)
	fresh.own, fresh.learned, fresh.seen = maps.Clone(l.own), maps.Clone(l.learned), l.seen
	return fresh
}

func (l *Ledger) add(group netip.Prefix, pass PassRecord) {
	l.passes[passKey{pass.DatasetID, group}] = pass
	if pass.Time.After(l.seen) {
		l.seen = pass.Time
	}
}

// See tells the ledger the time, and forgets the passes that have expired. When
// the clock was set back, every pass moves back with it and so keeps the age it
// had: a clock change cannot make a pass last longer. It reports whether the
// ledger should be saved: a pass changed, or another hour began while it has any.
func (l *Ledger) See(now time.Time) (changed bool) {
	if !clockSet(now) {
		return false
	}
	now = wholeSeconds(now)
	back := l.seen.Sub(now)
	changed = len(l.passes) > 0 && (back > 0 || !now.Truncate(time.Hour).Equal(l.seen.Truncate(time.Hour)))
	l.seen = now
	for key, pass := range l.passes {
		if back > 0 {
			pass.Time = pass.Time.Add(-back)
			if !pass.Renewed.IsZero() {
				pass.Renewed = pass.Renewed.Add(-back)
			}
			l.passes[key] = pass
		}
		if now.Sub(pass.Time) >= Validity || !clockSet(pass.Time) {
			delete(l.passes, key)
			changed = true
		}
	}
	return changed
}

// Seen returns the latest clock reading, or the zero time.
func (l *Ledger) Seen() time.Time { return l.seen }

// Forget removes everything about a dataset that this client no longer has. It
// reports whether there was anything.
func (l *Ledger) Forget(datasetID [20]byte) bool {
	_, covered := l.tallies[datasetID]
	delete(l.tallies, datasetID)
	maps.DeleteFunc(l.passes, func(key passKey, _ PassRecord) bool { return key.datasetID == datasetID })
	return covered
}

// Passes returns the ledger's passes, by dataset ID and then peer.
func (l *Ledger) Passes() []PassRecord {
	return slices.SortedFunc(maps.Values(l.passes), func(a, b PassRecord) int {
		return cmp.Or(bytes.Compare(a.DatasetID[:], b.DatasetID[:]), a.Peer.Compare(b.Peer))
	})
}

// Tallies returns the tally of each dataset the ledger covers.
func (l *Ledger) Tallies() map[[20]byte]Tally { return maps.Clone(l.tallies) }

// AddOwn says that address is this client's own. Its whole network group is not
// "other", so the group's passes go and it never counts again. It reports whether
// there were any.
func (l *Ledger) AddOwn(address netip.Addr) (removed bool) {
	own, ok := Group(address)
	if !ok || l.own[own] {
		return false
	}
	l.own[own] = true
	before := len(l.passes)
	maps.DeleteFunc(l.passes, func(key passKey, _ PassRecord) bool { return key.group == own })
	return len(l.passes) < before
}

// LearnOwn is AddOwn for an address that an audit showed to be this client's.
func (l *Ledger) LearnOwn(address netip.Addr) {
	if group, ok := Group(address); ok {
		l.AddOwn(address)
		l.learned[group] = true
	}
}

// Learned returns the groups LearnOwn added.
func (l *Ledger) Learned() []netip.Prefix {
	return slices.SortedFunc(maps.Keys(l.learned), netip.Prefix.Compare)
}

// Record takes the result of one audit. A pass counts for the peer's network
// group from then on. A fail removes the group's earlier pass at once: a holder
// that fails now is not verified, whatever it did before. No answer, or a local
// copy that cannot be used, says nothing about an earlier pass.
func (l *Ledger) Record(result Result) {
	peer, group, ok := parsePeer(result.Peer)
	if !ok || l.own[group] {
		return
	}
	key := passKey{result.DatasetID, group}
	tally := l.tallies[result.DatasetID]
	switch result.Outcome {
	case Pass:
		if !clockSet(result.Time) {
			return
		}
		tally.Passed++
		l.add(group, PassRecord{DatasetID: result.DatasetID, Peer: peer, Time: wholeSeconds(result.Time)})
	case Fail:
		tally.Failed++
		delete(l.passes, key)
	case NoAnswer:
		tally.NoAnswer++
	default:
		return
	}
	l.tallies[result.DatasetID] = tally
}

// Start says that round begins now, with the renewals it holds, and forgets the
// passes that have expired.
func (l *Ledger) Start(round Round, now time.Time) {
	tally := l.tallies[round.DatasetID]
	if round.Background {
		tally.Background = wholeSeconds(now)
	} else {
		tally.Priority = wholeSeconds(now)
	}
	l.tallies[round.DatasetID] = tally
	for _, peer := range round.Refresh {
		if group, ok := Group(peer.Addr()); ok {
			key := passKey{round.DatasetID, group}
			pass := l.passes[key]
			pass.Renewed = wholeSeconds(now)
			l.passes[key] = pass
		}
	}
	l.See(now)
}

// VerifiedHolders returns the dataset's verified holders now. covered is false
// when this client has started no audit round for the dataset, or has lost the
// record of it: the count is then zero because nothing is known. While this
// client's own public group is unknown, the count is one lower.
func (l *Ledger) VerifiedHolders(datasetID [20]byte, now time.Time) (count VerifiedHolderCount, covered bool) {
	l.See(now)
	_, covered = l.tallies[datasetID]
	return countVerifiedHolders(l.Passes(), l.unknownOwn(), datasetID, now, Validity), covered
}

// AllVerifiedHolders is VerifiedHolders for every dataset the ledger covers.
func (l *Ledger) AllVerifiedHolders(now time.Time) map[[20]byte]VerifiedHolderCount {
	l.See(now)
	passes := make(map[[20]byte][]PassRecord)
	for key, pass := range l.passes {
		passes[key.datasetID] = append(passes[key.datasetID], pass)
	}
	counts := make(map[[20]byte]VerifiedHolderCount, len(l.tallies))
	for id := range l.tallies {
		counts[id] = countVerifiedHolders(passes[id], l.unknownOwn(), id, now, Validity)
	}
	return counts
}

// ownUnknown says of which address families this client's own public group is
// unknown. IPv4 is true, IPv6 is false.
type ownUnknown map[bool]bool

func (l *Ledger) unknownOwn() ownUnknown {
	unknown := ownUnknown{true: true, false: true}
	for group := range l.own {
		delete(unknown, group.Addr().Is4())
	}
	return unknown
}

// counts reports whether one more group that passed raises the count. The first
// of a family whose own group is unknown does not, because it may be the
// client's own: that is what subtracts one.
func (u ownUnknown) counts(group netip.Prefix) bool {
	family := group.Addr().Is4()
	first := u[family]
	delete(u, family)
	return !first
}

// countVerifiedHolders counts the network groups that passed one of this
// client's audits of the dataset less than window ago. Passes are its only
// evidence: no DHT result and no peer's claim is an input. A pass in the future
// does not count. The ledger holds no pass from an own group that is known, and
// unknown takes one off for each family in which it is not.
func countVerifiedHolders(passes []PassRecord, unknown ownUnknown, datasetID [20]byte, now time.Time, window time.Duration) VerifiedHolderCount {
	groups := make(map[netip.Prefix]bool)
	for _, pass := range passes {
		if pass.DatasetID != datasetID || !younger(pass.Time, now, window) {
			continue
		}
		if group, ok := Group(pass.Peer.Addr()); ok {
			groups[group] = true
		}
	}
	n := 0
	for group := range groups {
		if unknown.counts(group) {
			n++
		}
	}
	return newVerifiedHolderCount(n)
}

// younger reports whether t is in the past, or now, and less than age ago. The
// zero time is never.
func younger(t, now time.Time, age time.Duration) bool {
	elapsed := now.Sub(t)
	return !t.IsZero() && elapsed >= 0 && elapsed < age
}

// clockSet reports whether t is after 1970. The state cache holds no earlier
// time, and no clock that is set gives one.
func clockSet(t time.Time) bool { return t.Unix() > 0 }

// wholeSeconds is t as the state cache keeps it. It also drops the monotonic
// reading, which stands still while a computer sleeps and would make a pass
// look younger than it is.
func wholeSeconds(t time.Time) time.Time { return time.Unix(t.Unix(), 0) }

func parsePeer(address string) (netip.AddrPort, netip.Prefix, bool) {
	peer, err := netip.ParseAddrPort(address)
	if err != nil || peer.Port() == 0 {
		return netip.AddrPort{}, netip.Prefix{}, false
	}
	group, ok := Group(peer.Addr())
	return netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port()), group, ok
}

// notPublic lists the special-purpose ranges that IsGlobalUnicast and IsPrivate
// let through: shared, protocol, documentation, benchmarking, 6to4, 6bone and
// reserved addresses.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3ffe::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

// publicIPv6 is the only IPv6 range handed out for public use.
var publicIPv6 = netip.MustParsePrefix("2000::/3")

// Group returns the network group of a public address: its IPv4 /24 or IPv6
// /32. An IPv4-mapped IPv6 address is an IPv4 address. ok is false for every
// address that is not public, because it does not name a distinct holder.
func Group(address netip.Addr) (group netip.Prefix, ok bool) {
	address = address.Unmap()
	if !address.IsGlobalUnicast() || address.IsPrivate() || address.Zone() != "" ||
		address.Is6() && !publicIPv6.Contains(address) ||
		slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(address) }) {
		return netip.Prefix{}, false
	}
	bits := ipv6GroupBits
	if address.Is4() {
		bits = ipv4GroupBits
	}
	group, err := address.Prefix(bits)
	return group, err == nil
}
