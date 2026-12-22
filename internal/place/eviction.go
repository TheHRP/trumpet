package place

import (
	"bytes"
	"math"
	"math/big"
	"math/bits"
	"sort"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/index"
)

const (
	// DefaultVerifiedHoldersNeeded is the Starting value for the number of
	// other verified holders a victim needs: five.
	DefaultVerifiedHoldersNeeded = 5
	// DefaultEvictionWeeklyPercent is the Starting value for the ordinary
	// eviction allowance: 5% of the budget per rolling week.
	DefaultEvictionWeeklyPercent int64 = 5
	// DefaultEvictionWindow is the Starting value for the rolling eviction
	// window: 7 days.
	DefaultEvictionWindow = 7 * 24 * time.Hour
	// DefaultEvictionCreditCapFloor is the 20 GB floor under the eviction
	// credit cap: two 10 GB dataset size caps.
	DefaultEvictionCreditCapFloor int64 = 20_000_000_000

	// maxUnixSeconds is the largest Unix second time.Time can represent
	// without its internal offset overflowing. Beyond it, comparisons can
	// wrap and make a future instant sort as old.
	maxUnixSeconds = int64(math.MaxInt64 - 62135596800)
)

// unixSeconds returns t as Unix seconds when t is in the range where
// time.Time comparisons and arithmetic stay valid. The store's durable
// records use nonnegative Unix seconds, so a negative or out-of-range value
// is not usable evidence.
func unixSeconds(t time.Time) (int64, bool) {
	if t.IsZero() {
		return 0, false
	}
	seconds := t.Unix()
	if seconds < 0 || seconds > maxUnixSeconds {
		return 0, false
	}
	return seconds, true
}

// VerifiedHolderCount is the audit ledger's own count of other verified
// holders. It is an alias for audit.VerifiedHolderCount, whose mint is
// unexported in internal/audit, so only the ledger can produce one. A raw
// integer, DHT holder estimate, peer count, or peer's piece claim cannot be
// passed to MayEvict by mistake: it is not a VerifiedHolderCount. This is
// the compile-time half of AGENTS.md rule 6.
type VerifiedHolderCount = audit.VerifiedHolderCount

// VerifiedHolders is an alias for VerifiedHolderCount.
type VerifiedHolders = VerifiedHolderCount

// EvictionCandidate is the victim side of one eviction decision: the raw
// dataset ID, the logical size in bytes, and this client's score for it.
// Lower scores are better.
type EvictionCandidate struct {
	ID    DatasetID
	Size  int64
	Score float64
}

// EvictionRecord is one append-only eviction-ledger entry: when the bytes
// left the client and how many logical bytes they were.
type EvictionRecord struct {
	Time  time.Time
	Bytes int64
}

// EvictionEntry is an alias for EvictionRecord.
type EvictionEntry = EvictionRecord

// EvictionParams holds the thresholds that are Starting values in
// ARCHITECTURE.md. The zero value uses those defaults.
type EvictionParams struct {
	// VerifiedHoldersNeeded is the number of other verified holders a victim
	// needs. Default 5.
	VerifiedHoldersNeeded int
	// WeeklyPercent is the ordinary allowance as a percentage of the budget.
	// Default 5.
	WeeklyPercent int64
	// Window is the rolling eviction window. Default 7 days.
	Window time.Duration
	// CreditCapFloor is the minimum credit cap, in bytes. The cap is the
	// larger of this floor and one week's allowance. Default 20 GB.
	CreditCapFloor int64
}

// DefaultEvictionParams returns the Starting values.
func DefaultEvictionParams() EvictionParams {
	return EvictionParams{
		VerifiedHoldersNeeded: DefaultVerifiedHoldersNeeded,
		WeeklyPercent:         DefaultEvictionWeeklyPercent,
		Window:                DefaultEvictionWindow,
		CreditCapFloor:        DefaultEvictionCreditCapFloor,
	}
}

func (p EvictionParams) withDefaults() EvictionParams {
	d := DefaultEvictionParams()
	if p.VerifiedHoldersNeeded <= 0 {
		p.VerifiedHoldersNeeded = d.VerifiedHoldersNeeded
	}
	if p.WeeklyPercent <= 0 {
		p.WeeklyPercent = d.WeeklyPercent
	}
	if p.Window <= 0 {
		p.Window = d.Window
	}
	if p.CreditCapFloor <= 0 {
		p.CreditCapFloor = d.CreditCapFloor
	}
	return p
}

// EvictionInput is every fact MayEvict may use. There is no DHT holder
// estimate, peer count, peer claim, hostname, or network address in it.
//
// Candidate is the proposed victim. SpaceNeeded says that fill has a wanted
// dataset waiting for eviction that scores better than the candidate.
// CandidateIsWorst says that the candidate is the worst-scoring held
// dataset. ReplacementVerified says that the replacement is already fully
// downloaded and verified in the reserve. VerifiedHolders is the audit
// ledger's count of other verified holders for the candidate.
//
// BatchBytes is the logical size of every victim evicted for this
// replacement. ARCHITECTURE.md question 9 calls this S: all victims removed
// for one replacement are one batch, so the allowance checks use the sum,
// not one candidate at a time. Zero means Candidate.Size, which is the
// single-victim case.
//
// EvictedLast7Days is the caller's sum of this feed's eviction bytes in the
// rolling window. Evictions may be supplied as well: the function sums the
// window itself and uses the entry times to report when the limit next
// permits an eviction. Both forms are validated, and the larger total wins,
// so a caller cannot hide bytes by filling both. A negative or overflowing
// history fails closed.
//
// Credit is the eviction credit available at Now, replayed from this feed's
// durable ledger under ARCHITECTURE.md question 9. HasCredit says whether
// the caller supplied a usable replay. Both ordinary and large batches must
// satisfy S <= credit, so the gate refuses when HasCredit is false or when
// the caller's replay failed. Losing credit evidence can only delay an
// eviction.
//
// BlockedUntil is the end of the store's automatic-eviction safety block:
// the latest of the new-client-ID, eviction-ledger-loss and credit-epoch
// blocks. While Now is before it, the gate refuses. The fixed reason list
// has no separate block reason, so the refusal uses
// ReasonWeeklyLimitReached and RetryAt is the block's end.
//
// Budget and Now are the feed's budget and the injected clock reading.
type EvictionInput struct {
	Candidate EvictionCandidate

	SpaceNeeded         bool
	CandidateIsWorst    bool
	ReplacementVerified bool
	VerifiedHolders     VerifiedHolderCount

	EvictedLast7Days int64
	// BytesEvictedLast7Days is an alias for EvictedLast7Days. If both are
	// set, the larger value is used so the gate fails closed.
	BytesEvictedLast7Days int64
	Evictions             []EvictionRecord

	// BatchBytes is S for the whole eviction batch; zero means
	// Candidate.Size. The allowance checks use this total.
	BatchBytes int64
	// BatchEvicted is the part of this batch already evicted before this
	// candidate's recheck. Zero is the first precheck. A recheck must also
	// set BatchUsed and BatchCredit to the U and credit the batch was
	// approved with, and BatchEvictedInWindow to the part of BatchEvicted
	// that is still inside the rolling window. The gate then verifies that
	// the current facts differ only by this batch's own earlier evictions
	// and applies the original batch rule, so a valid multi-victim batch
	// can finish.
	BatchEvicted         int64
	BatchEvictedInWindow int64
	BatchUsed            int64
	BatchCredit          int64

	Credit    int64
	HasCredit bool

	BlockedUntil time.Time

	Budget int64
	Now    time.Time
	Params EvictionParams
}

// EvictionReason is one fixed refusal reason. EvictionReasonNone is the
// reason on an allow decision.
type EvictionReason string

const (
	EvictionReasonNone EvictionReason = ""

	// ReasonNoSpaceNeeded means fill has no better-scoring wanted dataset
	// waiting for this candidate's space.
	ReasonNoSpaceNeeded EvictionReason = "no space needed"
	// ReasonCandidateNotWorst means another held dataset scores worse than
	// the candidate.
	ReasonCandidateNotWorst EvictionReason = "candidate is not the worst-scoring held dataset"
	// ReasonReplacementNotVerified means the replacement is not yet fully
	// downloaded and verified in the reserve.
	ReasonReplacementNotVerified EvictionReason = "replacement not yet downloaded and verified"
	// ReasonTooFewVerifiedHolders means the candidate has fewer than five
	// other verified holders in the window.
	ReasonTooFewVerifiedHolders EvictionReason = "fewer than 5 other verified holders this week"
	// ReasonWeeklyLimitReached means the eviction would exceed the rolling
	// allowance, or the large-batch exception's credit condition.
	ReasonWeeklyLimitReached EvictionReason = "weekly limit reached"
)

// Short aliases for the fixed reasons.
const (
	ReasonNotWorst                    = ReasonCandidateNotWorst
	ReasonReplacementNotReady         = ReasonReplacementNotVerified
	ReasonInsufficientVerifiedHolders = ReasonTooFewVerifiedHolders
	ReasonWeeklyLimit                 = ReasonWeeklyLimitReached

	NoSpaceNeeded              = ReasonNoSpaceNeeded
	CandidateNotWorst          = ReasonCandidateNotWorst
	ReplacementNotVerified     = ReasonReplacementNotVerified
	TooFewVerifiedHolders      = ReasonTooFewVerifiedHolders
	WeeklyEvictionLimitReached = ReasonWeeklyLimitReached
)

// EvictionDecision is the result of the gate. On allow, Reason is
// EvictionReasonNone. On refusal, exactly one Reason is set; VerifiedHolders
// accompanies a verified-holder refusal, and BytesUsed, BytesAllowed and
// RetryAt accompany a weekly-limit refusal. RetryAt is zero when the limit
// can never permit the batch or when there is not enough information to say.
type EvictionDecision struct {
	Allow   bool
	Allowed bool // alias for Allow
	OK      bool // alias for Allow
	Reason  EvictionReason

	VerifiedHolders int

	BytesUsed    int64
	BytesAllowed int64
	RetryAt      time.Time
}

// MayEvict is the single gate in front of every eviction. ARCHITECTURE.md
// "Placement" item 6 says:
//
//	"A client evicts only to make room for a verified replacement that fill
//	wants. It downloads and verifies the replacement into the reserve first,
//	evicts the worst-scoring unwanted datasets that pass the audits, and only
//	then returns the reserve to free headroom. Each victim needs 5 other
//	verified holders, and every byte of the eviction batch passes the
//	allowance rule."
//
// The clauses map to the five conditions in this function, in this order:
//
//  1. "only to make room for a verified replacement that fill wants" is
//     SpaceNeeded: a wanted dataset is waiting for eviction and scores
//     better than the candidate. If none is, there is no space needed.
//  2. "evicts the worst-scoring unwanted datasets" is CandidateIsWorst: a
//     better-scoring held dataset must not be evicted while the candidate
//     remains. (Fill's held-but-not-wanted list is the candidate set.)
//  3. "downloads and verifies the replacement into the reserve first" is
//     ReplacementVerified. The gate never releases the reserve; that is the
//     caller's later step.
//  4. "Each victim needs 5 other verified holders" is VerifiedHolders, the
//     audit ledger's own count, compared with the parameter (default 5).
//     The count is an opaque VerifiedHolderCount that only the audit ledger
//     produces, so no DHT estimate or peer claim can reach this condition.
//  5. "every byte of the eviction batch passes the allowance rule" is the
//     rolling-window and eviction-credit check below.
//
// For an ordinary batch (S <= W) the allowance rule is S <= W, U + S <= W,
// and S <= credit. For one batch larger than a week's allowance it is S > W,
// U = 0, and S <= credit, the accepted large-batch exception. W = floor(budget
// * percent / 100), U is the bytes evicted in the rolling window, and credit
// is replayed as question 9 specifies. A missing or unusable credit replay
// refuses every batch. Only eviction bytes count; quarantine erases, local
// drops, partial downloads, and replacement downloads are not inputs.
//
// The function is pure: no clock, I/O, network, randomness, or global state.
// Now and every history entry are parameters.
func MayEvict(in EvictionInput) EvictionDecision {
	params := in.Params.withDefaults()

	if _, ok := unixSeconds(in.Now); !ok {
		d := evictionRefusal(ReasonWeeklyLimitReached)
		d.BytesUsed = in.EvictedLast7Days
		return d
	}
	if in.Budget <= 0 {
		d := evictionRefusal(ReasonWeeklyLimitReached)
		d.BytesUsed = in.EvictedLast7Days
		return d
	}
	if d, blocked := evictionBlockRefusal(in, params); blocked {
		return d
	}
	if !in.SpaceNeeded {
		return evictionRefusal(ReasonNoSpaceNeeded)
	}
	if !in.CandidateIsWorst {
		return evictionRefusal(ReasonCandidateNotWorst)
	}
	if !in.ReplacementVerified {
		return evictionRefusal(ReasonReplacementNotVerified)
	}
	if holders := in.VerifiedHolders.Int(); holders < params.VerifiedHoldersNeeded {
		d := evictionRefusal(ReasonTooFewVerifiedHolders)
		d.VerifiedHolders = holders
		return d
	}
	return checkEvictionAllowance(in, params)
}

// EvictionAllowed is an alias for MayEvict.
func EvictionAllowed(in EvictionInput) EvictionDecision { return MayEvict(in) }

// CheckEviction is an alias for MayEvict.
func CheckEviction(in EvictionInput) EvictionDecision { return MayEvict(in) }

// CanEvict is an alias for MayEvict.
func CanEvict(in EvictionInput) EvictionDecision { return MayEvict(in) }

func evictionRefusal(reason EvictionReason) EvictionDecision {
	return EvictionDecision{Reason: reason}
}

// evictionBlockRefusal applies the store's automatic-eviction safety block.
// It is an override, not a sixth condition: the fixed reason list has no
// block reason, so a block reports the weekly-limit refusal with RetryAt at
// the block's end.
func evictionBlockRefusal(in EvictionInput, params EvictionParams) (EvictionDecision, bool) {
	if in.BlockedUntil.IsZero() {
		return EvictionDecision{}, false
	}
	used, _, ok := evictionWindowUsage(in, params)
	if !ok {
		used = in.EvictedLast7Days
		if in.BytesEvictedLast7Days > used {
			used = in.BytesEvictedLast7Days
		}
	}
	blocked := func(retry time.Time) (EvictionDecision, bool) {
		d := evictionRefusal(ReasonWeeklyLimitReached)
		d.BytesUsed = used
		d.BytesAllowed = EvictionWeeklyAllowance(in.Budget, params)
		d.RetryAt = retry
		return d, true
	}
	if _, ok := unixSeconds(in.Now); !ok {
		return blocked(time.Time{})
	}
	if _, ok := unixSeconds(in.BlockedUntil); !ok {
		// An unusable block time must not read as expired.
		return blocked(time.Time{})
	}
	if !in.Now.Before(in.BlockedUntil) {
		return EvictionDecision{}, false
	}
	return blocked(in.BlockedUntil)
}

func evictionAllow() EvictionDecision {
	return EvictionDecision{Allow: true, Allowed: true, OK: true}
}

// evictionBatchSize returns S for the whole eviction batch. It fails closed
// when a size is negative, when the candidate has no positive size, or when
// a caller supplies a total smaller than the candidate it contains.
func evictionBatchSize(in EvictionInput) (int64, bool) {
	if in.Candidate.Size <= 0 || in.BatchBytes < 0 {
		return 0, false
	}
	size := in.BatchBytes
	if size == 0 {
		size = in.Candidate.Size
	}
	if size < in.Candidate.Size {
		return 0, false
	}
	return size, true
}

// evictionBatchState returns the U and credit the batch was approved with.
// For the first precheck, BatchEvicted is zero and the current facts are the
// batch-start facts. For a later victim, the caller supplies the batch-start
// facts and the bytes already evicted; current facts must differ only by
// those bytes, or a concurrent eviction/spend happened and the caller must
// plan again.
func evictionBatchState(in EvictionInput, size, used, credit int64) (int64, int64, bool) {
	if in.BatchEvicted < 0 || in.BatchUsed < 0 || in.BatchCredit < 0 {
		return 0, 0, false
	}
	if in.BatchEvicted == 0 {
		return used, credit, true
	}
	if in.BatchEvicted > size || in.BatchEvictedInWindow < 0 || in.BatchEvictedInWindow > in.BatchEvicted {
		return 0, 0, false
	}
	// The candidate must still be part of the approved batch.
	if in.Candidate.Size > size-in.BatchEvicted {
		return 0, 0, false
	}
	// Old entries, including this batch's own earlier evictions, may leave
	// the window and credit may accrue, so the current facts may be better
	// than at approval. They may not be worse: that would mean a concurrent
	// eviction or credit spend. Subtract only the part of this batch still
	// in the window; an aged-out batch entry must not hide a new eviction.
	if used < in.BatchEvictedInWindow {
		return 0, 0, false
	}
	if used-in.BatchEvictedInWindow > in.BatchUsed {
		return 0, 0, false
	}
	if in.BatchEvicted > math.MaxInt64-credit {
		return 0, 0, false
	}
	if credit+in.BatchEvicted < in.BatchCredit {
		return 0, 0, false
	}
	return in.BatchUsed, in.BatchCredit, true
}

func checkEvictionAllowance(in EvictionInput, params EvictionParams) EvictionDecision {
	size, sizeOK := evictionBatchSize(in)
	allowance := EvictionWeeklyAllowance(in.Budget, params)
	if !sizeOK {
		d := evictionRefusal(ReasonWeeklyLimitReached)
		d.BytesUsed = in.EvictedLast7Days
		d.BytesAllowed = allowance
		return d
	}
	used, entries, ok := evictionWindowUsage(in, params)
	if !ok {
		d := evictionRefusal(ReasonWeeklyLimitReached)
		d.BytesUsed = in.EvictedLast7Days
		d.BytesAllowed = allowance
		return d
	}
	credit, creditKnown := evictionCreditFor(in, params)
	if !creditKnown {
		// Question 9 makes credit a gate for every batch, not only a large
		// one. No usable credit evidence means no automatic eviction.
		d := evictionRefusal(ReasonWeeklyLimitReached)
		d.BytesUsed = used
		d.BytesAllowed = allowance
		return d
	}
	batchUsed, batchCredit, batchOK := evictionBatchState(in, size, used, credit)
	if !batchOK {
		d := evictionRefusal(ReasonWeeklyLimitReached)
		d.BytesUsed = used
		d.BytesAllowed = allowance
		return d
	}
	used = batchUsed
	credit = batchCredit

	if size > allowance {
		// The accepted large-batch exception. It is at most one batch in a
		// rolling window: U must be zero, and the batch must fit the credit
		// that accrued while no eviction happened.
		if used != 0 {
			d := evictionRefusal(ReasonWeeklyLimitReached)
			d.BytesUsed = used
			d.BytesAllowed = allowance
			windowRetry := nextEvictionPermit(entries, in.Now, params.Window, used, 0, allowance, true)
			if credit < size {
				d.RetryAt = laterPermit(windowRetry, nextEvictionCreditPermit(in.Budget, params, credit, size, in.Now))
			} else {
				d.RetryAt = windowRetry
			}
			return d
		}
		if credit < size {
			d := evictionRefusal(ReasonWeeklyLimitReached)
			d.BytesUsed = used
			d.BytesAllowed = allowance
			d.RetryAt = nextEvictionCreditPermit(in.Budget, params, credit, size, in.Now)
			return d
		}
		return evictionAllow()
	}

	windowOK := used <= allowance-size
	creditOK := credit >= size
	if windowOK && creditOK {
		return evictionAllow()
	}

	d := evictionRefusal(ReasonWeeklyLimitReached)
	d.BytesUsed = used
	d.BytesAllowed = allowance
	var windowRetry, creditRetry time.Time
	if !windowOK {
		windowRetry = nextEvictionPermit(entries, in.Now, params.Window, used, size, allowance, false)
	}
	if !creditOK {
		creditRetry = nextEvictionCreditPermit(in.Budget, params, credit, size, in.Now)
	}
	switch {
	case !windowOK && !creditOK:
		d.RetryAt = laterPermit(windowRetry, creditRetry)
	case !windowOK:
		d.RetryAt = windowRetry
	default:
		d.RetryAt = creditRetry
	}
	return d
}

// EvictionWeeklyAllowance returns W = floor(budget * percent / 100), the
// ordinary eviction allowance for one rolling window.
func EvictionWeeklyAllowance(budget int64, params EvictionParams) int64 {
	params = params.withDefaults()
	if budget <= 0 || params.WeeklyPercent <= 0 {
		return 0
	}
	return mulDiv64(budget, params.WeeklyPercent, 100)
}

// EvictionCreditCap returns K = max(W, credit-cap floor), the most credit a
// client can bank.
func EvictionCreditCap(budget int64, params EvictionParams) int64 {
	params = params.withDefaults()
	allowance := EvictionWeeklyAllowance(budget, params)
	if params.CreditCapFloor > allowance {
		return params.CreditCapFloor
	}
	return allowance
}

func evictionWindowUsage(in EvictionInput, params EvictionParams) (int64, []EvictionRecord, bool) {
	if in.EvictedLast7Days < 0 || in.BytesEvictedLast7Days < 0 {
		return 0, nil, false
	}
	aggregate := in.EvictedLast7Days
	if in.BytesEvictedLast7Days > aggregate {
		aggregate = in.BytesEvictedLast7Days
	}
	if in.Evictions == nil {
		return aggregate, nil, true
	}
	used, ok := EvictedBytesInWindow(in.Evictions, in.Now, params.Window)
	if !ok {
		return 0, nil, false
	}
	// Both forms may be supplied. The larger value is the safe one: a
	// caller's aggregate may know about entries the slice does not carry.
	if aggregate > used {
		used = aggregate
	}
	return used, in.Evictions, true
}

// EvictedBytesInWindow sums eviction bytes with time in (now-window, now].
// Future entries are counted at now, matching the store's rolling-window
// rule. A negative size or an int64 overflow makes the history unusable.
func EvictedBytesInWindow(entries []EvictionRecord, now time.Time, window time.Duration) (int64, bool) {
	if window <= 0 {
		return 0, false
	}
	if _, ok := unixSeconds(now); !ok {
		return 0, false
	}
	start := now.Add(-window)
	var total int64
	for _, entry := range entries {
		if entry.Bytes < 0 {
			return 0, false
		}
		if _, ok := unixSeconds(entry.Time); !ok {
			return 0, false
		}
		at := entry.Time
		if at.After(now) {
			at = now
		}
		if !at.After(start) || at.After(now) {
			continue
		}
		if math.MaxInt64-total < entry.Bytes {
			return 0, false
		}
		total += entry.Bytes
	}
	return total, true
}

func evictionCreditFor(in EvictionInput, params EvictionParams) (int64, bool) {
	if !in.HasCredit {
		return 0, false
	}
	if in.Credit < 0 {
		return 0, true
	}
	credit := in.Credit
	if cap := EvictionCreditCap(in.Budget, params); credit > cap {
		credit = cap
	}
	return credit, true
}

// EvictionCredit replays the exact credit arithmetic of ARCHITECTURE.md
// question 9 for a feed's append-only eviction ledger. Credit starts at zero
// at epoch, accrues at budget / (20 * window) bytes per second up to
// K = max(weekly allowance, credit-cap floor), and is reduced by every entry
// after the epoch in file order. An entry at or before the epoch is skipped
// by timestamp, as question 9 says. A timestamp earlier than the previous
// entry replays with negative elapsed time, as the formula requires. It
// returns false when the epoch or balance is not trustworthy; automatic
// eviction must then stop.
//
// The epoch is a timestamp, not a stored ledger offset. EvictionCredit
// follows question 9's literal rule and skips entries at or before it. That
// cannot distinguish an old entry from a post-epoch eviction whose clock
// rolled back across the epoch, so a caller that persists the epoch's ledger
// position must use EvictionCreditFrom to replay the exact suffix. Both
// forms replay the ledger's whole-second timestamps on the same grid the
// store writes; a sub-second entry is not a valid ledger record.
func EvictionCredit(entries []EvictionRecord, epoch time.Time, budget int64, now time.Time, params EvictionParams) (int64, bool) {
	return evictionCredit(entries, -1, epoch, budget, now, params)
}

// EvictionCreditFrom is EvictionCredit with the epoch's exact ledger
// position: epochEntry is the index of the first entry appended after the
// epoch began. Entries before that index are not replayed, even when their
// timestamps are after the epoch, and entries from it are replayed even when
// a clock rollback put their timestamps at or before it. The position comes
// from the caller's state; it is the only unambiguous epoch boundary.
func EvictionCreditFrom(entries []EvictionRecord, epochEntry int, epoch time.Time, budget int64, now time.Time, params EvictionParams) (int64, bool) {
	if epochEntry < 0 || epochEntry > len(entries) {
		return 0, false
	}
	return evictionCredit(entries, epochEntry, epoch, budget, now, params)
}

// ReplayEvictionCreditFrom is an alias for EvictionCreditFrom.
func ReplayEvictionCreditFrom(entries []EvictionRecord, epochEntry int, epoch time.Time, budget int64, now time.Time, params EvictionParams) (int64, bool) {
	return EvictionCreditFrom(entries, epochEntry, epoch, budget, now, params)
}

func evictionCredit(entries []EvictionRecord, epochEntry int, epoch time.Time, budget int64, now time.Time, params EvictionParams) (int64, bool) {
	params = params.withDefaults()
	if epoch.IsZero() || budget <= 0 || epoch.Nanosecond() != 0 {
		return 0, false
	}
	epochSeconds, ok := unixSeconds(epoch)
	if !ok {
		return 0, false
	}
	// The durable ledger stores unix seconds. Truncating now down can only
	// under-credit; an epoch between seconds is not usable evidence.
	nowSeconds, ok := unixSeconds(now)
	if !ok || nowSeconds < epochSeconds {
		return 0, false
	}
	cap := EvictionCreditCap(budget, params)
	credit := int64(0)
	last := epochSeconds
	started := epochEntry >= 0
	for i, entry := range entries {
		if entry.Bytes < 0 || entry.Time.Nanosecond() != 0 {
			return 0, false
		}
		entrySeconds, ok := unixSeconds(entry.Time)
		if !ok {
			return 0, false
		}
		if epochEntry >= 0 {
			if i < epochEntry {
				continue
			}
		} else if !started {
			if entrySeconds <= epochSeconds {
				continue
			}
			started = true
		} else if entrySeconds <= epochSeconds {
			// A post-epoch entry followed by one at or before the epoch is
			// ambiguous. Only an exact ledger position can tell an old
			// entry from a rolled-back one, so fail closed here.
			return 0, false
		}
		// Replay the approved formula literally at the entry's own
		// timestamp. A future entry is not evidence about the past, so it
		// fails closed wherever it appears in the file.
		if entrySeconds > nowSeconds {
			return 0, false
		}
		credit = accrueEvictionCredit(credit, cap, budget, entrySeconds-last, params.Window, params.WeeklyPercent)
		if entry.Bytes > credit {
			return 0, false
		}
		credit -= entry.Bytes
		last = entrySeconds
	}
	if nowSeconds < last {
		return 0, false
	}
	return accrueEvictionCredit(credit, cap, budget, nowSeconds-last, params.Window, params.WeeklyPercent), true
}

// ReplayEvictionCredit is an alias for EvictionCredit.
func ReplayEvictionCredit(entries []EvictionRecord, epoch time.Time, budget int64, now time.Time, params EvictionParams) (int64, bool) {
	return EvictionCredit(entries, epoch, budget, now, params)
}

func accrueEvictionCredit(credit, cap, budget int64, elapsedSeconds int64, window time.Duration, percent int64) int64 {
	if elapsedSeconds == 0 || budget <= 0 {
		return credit
	}
	if elapsedSeconds > 0 && credit >= cap {
		return cap
	}
	if window <= 0 {
		return credit
	}
	add := evictionAccrual(budget, percent, elapsedSeconds, int64(window))
	if add >= 0 {
		if credit >= cap-add {
			return cap
		}
		return credit + add
	}
	// Negative accrual from a backward clock step. It can take the
	// balance below zero; the caller treats that as untrustworthy.
	return credit + add
}

// evictionAccrual returns floor(budget * percent * elapsedSeconds * 1e9 /
// (100 * windowNanos)), the exact credit earned at the configured weekly
// percentage. elapsedSeconds may be negative when the ledger's clock moved
// back; floor division rounds toward negative infinity, as question 9's
// formula does. big.Int keeps the product exact for every int64 input.
func evictionAccrual(budget, percent, elapsedSeconds, windowNanos int64) int64 {
	if budget <= 0 || percent <= 0 || windowNanos <= 0 || elapsedSeconds == 0 {
		return 0
	}
	numerator := big.NewInt(budget)
	numerator.Mul(numerator, big.NewInt(percent))
	numerator.Mul(numerator, big.NewInt(elapsedSeconds))
	numerator.Mul(numerator, big.NewInt(1_000_000_000))
	denominator := big.NewInt(100)
	denominator.Mul(denominator, big.NewInt(windowNanos))
	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(numerator, denominator, remainder)
	if numerator.Sign() < 0 && remainder.Sign() != 0 {
		quotient.Sub(quotient, big.NewInt(1))
	}
	if quotient.IsInt64() {
		return quotient.Int64()
	}
	if quotient.Sign() < 0 {
		return math.MinInt64
	}
	return math.MaxInt64
}

// evictionCreditDuration returns ceil(needed * 100 * window / (budget *
// percent)) as an exact nanosecond duration at the configured weekly
// percentage. It returns false when the wait cannot be represented.
func evictionCreditDuration(needed, budget, percent int64, window time.Duration) (time.Duration, bool) {
	if needed <= 0 {
		return 0, true
	}
	if budget <= 0 || percent <= 0 || window <= 0 {
		return 0, false
	}
	numerator := big.NewInt(needed)
	numerator.Mul(numerator, big.NewInt(100))
	numerator.Mul(numerator, big.NewInt(int64(window)))
	denominator := big.NewInt(budget)
	denominator.Mul(denominator, big.NewInt(percent))
	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(numerator, denominator, remainder)
	if remainder.Sign() != 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	if !quotient.IsInt64() {
		return 0, false
	}
	return time.Duration(quotient.Int64()), true
}

// nextEvictionPermit returns the first instant after now at which the
// window part of the allowance admits the batch. When empty is true the
// whole window must be empty (the large-batch exception); otherwise
// used+size must fit allowance. With no entry timestamps it can only give
// the conservative bound of one full window.
func nextEvictionPermit(entries []EvictionRecord, now time.Time, window time.Duration, used, size, allowance int64, empty bool) time.Time {
	if window <= 0 {
		return time.Time{}
	}
	if _, ok := unixSeconds(now); !ok {
		return time.Time{}
	}
	if empty {
		if used == 0 {
			return now
		}
	} else if size <= allowance && used <= allowance-size {
		return now
	}
	if len(entries) == 0 {
		// Without timestamps there is no honest time to report.
		return time.Time{}
	}

	type expiry struct {
		at    time.Time
		bytes int64
	}
	start := now.Add(-window)
	events := make([]expiry, 0, len(entries))
	for _, entry := range entries {
		if entry.Bytes < 0 {
			return time.Time{}
		}
		if _, ok := unixSeconds(entry.Time); !ok {
			return time.Time{}
		}
		if !entry.Time.After(start) {
			continue
		}
		// A future entry counts at now, but it does not leave the window
		// until its real timestamp is a full window old.
		at := entry.Time.Add(window)
		if _, ok := unixSeconds(at); !ok {
			return time.Time{}
		}
		events = append(events, expiry{at: at, bytes: entry.Bytes})
	}
	sort.Slice(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })

	remaining := used
	for i := 0; i < len(events); {
		at := events[i].at
		var expired int64
		for i < len(events) && events[i].at.Equal(at) {
			if math.MaxInt64-expired < events[i].bytes {
				return time.Time{}
			}
			expired += events[i].bytes
			i++
		}
		if expired >= remaining {
			remaining = 0
		} else {
			remaining -= expired
		}
		if empty {
			if remaining == 0 {
				return at
			}
			continue
		}
		if size <= allowance && remaining <= allowance-size {
			return at
		}
	}
	if empty && remaining == 0 {
		return now
	}
	// The caller's aggregate is larger than the timestamped entries. The
	// unexplained bytes may leave later than any entry, so there is no
	// honest time to report.
	return time.Time{}
}

func nextEvictionCreditPermit(budget int64, params EvictionParams, credit, size int64, now time.Time) time.Time {
	if credit >= size {
		return now
	}
	if budget <= 0 || size > EvictionCreditCap(budget, params) {
		return time.Time{}
	}
	nowSeconds, ok := unixSeconds(now)
	if !ok || params.Window <= 0 {
		return time.Time{}
	}
	wait, ok := evictionCreditDuration(size-credit, budget, params.WeeklyPercent, params.Window)
	if !ok {
		return time.Time{}
	}
	waitSeconds := int64(wait / time.Second)
	if wait%time.Second != 0 {
		waitSeconds++
	}
	if waitSeconds > maxUnixSeconds-nowSeconds {
		return time.Time{}
	}
	return time.Unix(nowSeconds+waitSeconds, 0)
}

func laterPermit(a, b time.Time) time.Time {
	if a.IsZero() || b.IsZero() {
		return time.Time{}
	}
	if a.After(b) {
		return a
	}
	return b
}

// mulDiv64 returns floor(a*b/d) for non-negative int64 values, capped at
// MaxInt64 when the exact result does not fit.
func mulDiv64(a, b, d int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	if d <= 0 {
		return math.MaxInt64
	}
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if hi >= uint64(d) {
		return math.MaxInt64
	}
	quotient, _ := bits.Div64(hi, lo, uint64(d))
	if quotient > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(quotient)
}

// EvictionPair is one planned eviction step: the replacement fill wants and
// the candidate victim. OK is false when there is no pair. The caller that
// assembles a multi-victim batch for the replacement passes the whole
// batch's logical bytes to EvictionInput.BatchBytes; one pair is only one
// victim of that batch.
type EvictionPair struct {
	Replacement EvictionCandidate
	Candidate   EvictionCandidate
	OK          bool
}

// PlanEviction picks one (replacement, candidate) pair from fill's
// WaitingForEviction and HeldButNotWanted lists. It chooses the
// best-scoring waiting dataset and the worst-scoring held dataset, and it
// returns a pair only when the replacement ranks ahead of the candidate
// under fill's ordering. Equal scores are ordered by the lower raw dataset
// ID, so a replacement with the same score and a lower ID is better.
//
// Within each list the fill ordering breaks equal scores: the lower raw
// dataset ID is the better waiting dataset, and the higher raw dataset ID is
// the worse held dataset, matching question 10's victim order. The function
// does not rely on the input slice order.
//
// It is pure: the caller supplies the client ID and the two fill lists.
func PlanEviction(clientID ClientID, waitingForEviction, heldButNotWanted []index.Dataset) EvictionPair {
	return NextEviction(
		evictionCandidates(clientID, waitingForEviction),
		heldEvictionCandidates(clientID, heldButNotWanted),
	)
}

// PlanEvictionFromFill is PlanEviction over a complete fill result.
func PlanEvictionFromFill(clientID ClientID, plan FillResult) EvictionPair {
	return PlanEviction(clientID, plan.WaitingForEviction, plan.HeldButNotWanted)
}

// PlanEvictionStep is an alias for PlanEviction.
func PlanEvictionStep(clientID ClientID, waitingForEviction, heldButNotWanted []index.Dataset) EvictionPair {
	return PlanEviction(clientID, waitingForEviction, heldButNotWanted)
}

// NextEviction picks a pair from already-scored candidate lists. It is the
// planner behind PlanEviction, exposed for callers that have scores.
func NextEviction(waitingForEviction, heldButNotWanted []EvictionCandidate) EvictionPair {
	if len(waitingForEviction) == 0 || len(heldButNotWanted) == 0 {
		return EvictionPair{}
	}
	for _, candidate := range waitingForEviction {
		if !finiteScore(candidate.Score) || candidate.Size <= 0 {
			return EvictionPair{}
		}
	}
	for _, candidate := range heldButNotWanted {
		if !finiteScore(candidate.Score) || candidate.Size <= 0 {
			return EvictionPair{}
		}
	}
	replacement := waitingForEviction[0]
	for _, candidate := range waitingForEviction[1:] {
		if betterEvictionCandidate(candidate, replacement) {
			replacement = candidate
		}
	}
	victim := heldButNotWanted[0]
	for _, candidate := range heldButNotWanted[1:] {
		if worseEvictionCandidate(candidate, victim) {
			victim = candidate
		}
	}
	// A dataset cannot be its own replacement.
	if replacement.ID == victim.ID {
		return EvictionPair{}
	}
	// Fill orders equal scores by the lower raw dataset ID, so a
	// replacement with the same score and a lower ID ranks ahead of the
	// victim. compareScored is the one ordering rule.
	if compareScored(replacement.ID, replacement.Score, victim.ID, victim.Score) >= 0 {
		return EvictionPair{}
	}
	return EvictionPair{Replacement: replacement, Candidate: victim, OK: true}
}

// evictionCandidates scores a waiting list. Every waiting dataset is wanted
// by fill, so its status is listed.
func evictionCandidates(clientID ClientID, datasets []index.Dataset) []EvictionCandidate {
	return evictionCandidatesFiltered(clientID, datasets, false)
}

// heldEvictionCandidates scores a held-but-not-wanted list for eviction. A
// listed or retired dataset leaves only by ordinary eviction. A deleted or
// voided dataset belongs to the 30-day quarantine path, and an unknown or
// empty status is not evidence that it may be evicted, so none of them is a
// candidate. Direct callers must set the status, as fill does.
func heldEvictionCandidates(clientID ClientID, datasets []index.Dataset) []EvictionCandidate {
	return evictionCandidatesFiltered(clientID, datasets, true)
}

func evictionCandidatesFiltered(clientID ClientID, datasets []index.Dataset, held bool) []EvictionCandidate {
	out := make([]EvictionCandidate, 0, len(datasets))
	for _, dataset := range datasets {
		if held {
			switch dataset.Status {
			case index.StatusListed, index.StatusRetired:
			default:
				continue
			}
		}
		id, ok := parseDatasetID(datasetKey(dataset))
		if !ok {
			continue
		}
		score, err := Score(clientID, id, float64(dataset.Weight))
		if err != nil {
			continue
		}
		// The eviction gate refuses a non-positive size, so a planner
		// must not return one as a victim or replacement.
		if dataset.Size <= 0 {
			continue
		}
		out = append(out, EvictionCandidate{ID: id, Size: dataset.Size, Score: score})
	}
	return out
}

func finiteScore(score float64) bool {
	return !math.IsNaN(score) && !math.IsInf(score, 0)
}

func betterEvictionCandidate(a, b EvictionCandidate) bool {
	if a.Score != b.Score {
		return a.Score < b.Score
	}
	return bytes.Compare(a.ID[:], b.ID[:]) < 0
}

func worseEvictionCandidate(a, b EvictionCandidate) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return bytes.Compare(a.ID[:], b.ID[:]) > 0
}
