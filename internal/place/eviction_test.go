package place

import (
	"math/big"
	"math/rand"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
)

const (
	testEvictionBudget = int64(200_000_000_000)
	testEvictionNow    = int64(1_800_000_000)
)

func testEvictionID(n byte) DatasetID {
	var id DatasetID
	id[len(id)-1] = n
	return id
}

func testEvictionCandidate(n byte, size int64, score float64) EvictionCandidate {
	return EvictionCandidate{ID: testEvictionID(n), Size: size, Score: score}
}

func testEvictionInput() EvictionInput {
	return EvictionInput{
		Candidate:           testEvictionCandidate(1, 1_000_000_000, 10),
		SpaceNeeded:         true,
		CandidateIsWorst:    true,
		ReplacementVerified: true,
		VerifiedHolders:     NewVerifiedHolderCount(5),
		Budget:              testEvictionBudget,
		Now:                 time.Unix(testEvictionNow, 0),
		Credit:              20_000_000_000,
		HasCredit:           true,
	}
}

func requireEvictionRefusal(t *testing.T, got EvictionDecision, reason EvictionReason) {
	t.Helper()
	if got.Allow {
		t.Fatalf("allow with reason %q, want refusal %q", got.Reason, reason)
	}
	if got.Reason != reason {
		t.Fatalf("reason = %q, want %q", got.Reason, reason)
	}
}

func TestEvictionAllowAllConditionsMet(t *testing.T) {
	got := MayEvict(testEvictionInput())
	if !got.Allow || got.Reason != EvictionReasonNone {
		t.Fatalf("decision = %+v, want allow", got)
	}
}

func TestEvictionRefusalNoSpaceNeeded(t *testing.T) {
	in := testEvictionInput()
	in.SpaceNeeded = false
	requireEvictionRefusal(t, MayEvict(in), ReasonNoSpaceNeeded)
}

func TestEvictionRefusalCandidateNotWorst(t *testing.T) {
	in := testEvictionInput()
	in.CandidateIsWorst = false
	requireEvictionRefusal(t, MayEvict(in), ReasonCandidateNotWorst)
}

func TestEvictionRefusalReplacementNotVerified(t *testing.T) {
	in := testEvictionInput()
	in.ReplacementVerified = false
	requireEvictionRefusal(t, MayEvict(in), ReasonReplacementNotVerified)
}

func TestEvictionRefusalTooFewVerifiedHolders(t *testing.T) {
	in := testEvictionInput()
	in.VerifiedHolders = NewVerifiedHolderCount(4)
	got := MayEvict(in)
	requireEvictionRefusal(t, got, ReasonTooFewVerifiedHolders)
	if got.VerifiedHolders != 4 {
		t.Fatalf("verified holders = %d, want 4", got.VerifiedHolders)
	}
}

func TestEvictionVerifiedHolderBoundary(t *testing.T) {
	for _, tc := range []struct {
		holders int
		allow   bool
	}{
		{4, false},
		{5, true},
		{6, true},
	} {
		in := testEvictionInput()
		in.VerifiedHolders = NewVerifiedHolderCount(tc.holders)
		if got := MayEvict(in); got.Allow != tc.allow {
			t.Errorf("holders %d: allow = %v, want %v (reason %q)", tc.holders, got.Allow, tc.allow, got.Reason)
		}
	}
}

func TestEvictionRefusalWeeklyLimitReached(t *testing.T) {
	in := testEvictionInput()
	in.Candidate.Size = 1_000_000_000
	in.EvictedLast7Days = EvictionWeeklyAllowance(in.Budget, in.Params)
	in.Evictions = []EvictionRecord{{Time: in.Now.Add(-time.Hour), Bytes: in.EvictedLast7Days}}
	got := MayEvict(in)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)
	if got.BytesUsed != in.EvictedLast7Days {
		t.Errorf("bytes used = %d, want %d", got.BytesUsed, in.EvictedLast7Days)
	}
	if got.BytesAllowed != 10_000_000_000 {
		t.Errorf("bytes allowed = %d, want 10 GB", got.BytesAllowed)
	}
	if got.RetryAt.IsZero() {
		t.Error("weekly-limit refusal did not say when the limit next permits the eviction")
	}
}

func TestEvictionWeeklyLimitExactlyAtAndOneByteOver(t *testing.T) {
	const size = int64(4_000_000_000)
	allowance := EvictionWeeklyAllowance(testEvictionBudget, DefaultEvictionParams())
	if allowance != 10_000_000_000 {
		t.Fatalf("allowance = %d, want 10 GB", allowance)
	}

	atLimit := testEvictionInput()
	atLimit.Candidate.Size = size
	atLimit.EvictedLast7Days = allowance - size
	if got := MayEvict(atLimit); !got.Allow {
		t.Fatalf("exactly at the weekly limit: %+v, want allow", got)
	}

	over := testEvictionInput()
	over.Candidate.Size = size
	over.EvictedLast7Days = allowance - size + 1
	got := MayEvict(over)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)
	if got.BytesUsed != allowance-size+1 {
		t.Errorf("bytes used = %d, want %d", got.BytesUsed, allowance-size+1)
	}
	if got.BytesAllowed != allowance {
		t.Errorf("bytes allowed = %d, want %d", got.BytesAllowed, allowance)
	}
	// With no entry timestamps the gate cannot say when the limit next
	// permits the eviction.
	if !got.RetryAt.IsZero() {
		t.Errorf("retry at = %v, want unknown (zero)", got.RetryAt)
	}
}

func TestEvictionEvictionsOlderThanSevenDaysNoLongerCount(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	in := testEvictionInput()
	in.Now = now
	in.Candidate.Size = 2_000_000_000
	in.Evictions = []EvictionRecord{
		{Time: now.Add(-8 * 24 * time.Hour), Bytes: 9_000_000_000},
		{Time: now.Add(-24 * time.Hour), Bytes: 1_000_000_000},
	}
	if got := MayEvict(in); !got.Allow {
		t.Fatalf("old eviction still counts: %+v, want allow", got)
	}

	in.Evictions = append(in.Evictions, EvictionRecord{Time: now.Add(-2 * time.Hour), Bytes: 9_000_000_000})
	got := MayEvict(in)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)
	// The 1 GB entry expires first (at now+6 days), leaving 9 GB. The
	// 9 GB entry then expires at now+7 days-2 hours, which is the first
	// instant the 2 GB candidate fits.
	wantRetry := now.Add(7*24*time.Hour - 2*time.Hour)
	if !got.RetryAt.Equal(wantRetry) {
		t.Fatalf("retry at = %v, want %v", got.RetryAt, wantRetry)
	}
}

func TestEvictionWeeklyLimitRetryUsesOldestBytesFirst(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	in := testEvictionInput()
	in.Now = now
	in.Candidate.Size = 1_000_000_000
	in.Evictions = []EvictionRecord{
		{Time: now.Add(-48 * time.Hour), Bytes: 6_000_000_000},
		{Time: now.Add(-24 * time.Hour), Bytes: 4_000_000_000},
	}
	got := MayEvict(in)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)
	if want := now.Add(5 * 24 * time.Hour); !got.RetryAt.Equal(want) {
		t.Fatalf("retry at = %v, want %v (the 6 GB entry expires then)", got.RetryAt, want)
	}
}

func TestEvictionLargeBatchUnder200GBFollowsCreditRule(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	params := DefaultEvictionParams()
	budget := int64(100_000_000_000) // W = 5 GB: a 10 GB dataset is large.

	credit, ok := EvictionCredit(nil, now.Add(-14*24*time.Hour), budget, now, params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("credit after 14 days = %d, ok %v; want 10 GB, true", credit, ok)
	}
	in := EvictionInput{
		Candidate:           testEvictionCandidate(1, 10_000_000_000, 1),
		SpaceNeeded:         true,
		CandidateIsWorst:    true,
		ReplacementVerified: true,
		VerifiedHolders:     NewVerifiedHolderCount(5),
		Budget:              budget,
		Now:                 now,
		Params:              params,
		Credit:              credit,
		HasCredit:           true,
	}
	if got := MayEvict(in); !got.Allow {
		t.Fatalf("10 GB after 14 days at 100 GB budget: %+v, want allow", got)
	}

	in.Credit--
	if got := MayEvict(in); got.Allow {
		t.Fatalf("10 GB with credit one byte short: %+v, want refusal", got)
	}

	// 13 days accrues only 9.285714285 GB, so the large batch must wait.
	short, ok := EvictionCredit(nil, now.Add(-13*24*time.Hour), budget, now, params)
	if !ok || short >= 10_000_000_000 {
		t.Fatalf("credit after 13 days = %d, ok %v; want less than 10 GB", short, ok)
	}
	in.Credit = short
	if got := MayEvict(in); got.Allow {
		t.Fatalf("10 GB after 13 days at 100 GB budget: %+v, want refusal", got)
	}

	// The exception also requires an empty rolling window.
	in.Credit = 10_000_000_000
	in.Evictions = []EvictionRecord{{Time: now.Add(-time.Hour), Bytes: 1}}
	if got := MayEvict(in); got.Allow {
		t.Fatalf("large batch with a non-empty rolling window: %+v, want refusal", got)
	}
}

func TestEvictionLargeBatchUnder200GBWaitsForCreditFromZero(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	params := DefaultEvictionParams()
	budget := int64(21_000_000_000) // W = 1.05 GB; the approved table waits 66 days 16 hours.
	wait := 66*24*time.Hour + 16*time.Hour
	credit, ok := EvictionCredit(nil, now.Add(-wait), budget, now, params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("credit after %v = %d, ok %v; want exactly 10 GB", wait, credit, ok)
	}
	in := EvictionInput{
		Candidate:           testEvictionCandidate(1, 10_000_000_000, 1),
		SpaceNeeded:         true,
		CandidateIsWorst:    true,
		ReplacementVerified: true,
		VerifiedHolders:     NewVerifiedHolderCount(5),
		Budget:              budget,
		Now:                 now,
		Params:              params,
		Credit:              credit,
		HasCredit:           true,
	}
	if got := MayEvict(in); !got.Allow {
		t.Fatalf("10 GB after the approved wait at 21 GB budget: %+v, want allow", got)
	}

	early, ok := EvictionCredit(nil, now.Add(-wait+time.Second), budget, now, params)
	if !ok || early >= 10_000_000_000 {
		t.Fatalf("credit one second early = %d, ok %v; want less than 10 GB", early, ok)
	}
	in.Credit = early
	if got := MayEvict(in); got.Allow {
		t.Fatalf("10 GB one second before the approved wait: %+v, want refusal", got)
	}
}

func TestEvictionRejectsNonPositiveBudget(t *testing.T) {
	for _, budget := range []int64{0, -1} {
		in := testEvictionInput()
		in.Budget = budget
		in.Credit = in.Candidate.Size
		in.HasCredit = true
		requireEvictionRefusal(t, MayEvict(in), ReasonWeeklyLimitReached)
	}
}

func TestEvictionAutomaticBlock(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	in := testEvictionInput()
	in.Now = now
	in.BlockedUntil = now.Add(30 * 24 * time.Hour)
	got := MayEvict(in)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)
	if !got.RetryAt.Equal(in.BlockedUntil) {
		t.Fatalf("retry at = %v, want the block end %v", got.RetryAt, in.BlockedUntil)
	}

	// The block ends exactly at BlockedUntil.
	in.Now = in.BlockedUntil
	if got := MayEvict(in); !got.Allow {
		t.Fatalf("eviction at the exact block expiry: %+v, want allow", got)
	}

	// A block refusal reports usage from either history form.
	in = testEvictionInput()
	in.BlockedUntil = in.Now.Add(30 * 24 * time.Hour)
	in.Evictions = []EvictionRecord{{Time: in.Now.Add(-time.Hour), Bytes: 6_000_000_000}}
	got = MayEvict(in)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)
	if got.BytesUsed != 6_000_000_000 {
		t.Fatalf("bytes used = %d, want 6 GB from the entry slice", got.BytesUsed)
	}
}

func TestEvictionRejectsInvalidSizes(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*EvictionInput)
	}{
		{"negative candidate", func(in *EvictionInput) { in.Candidate.Size = -1 }},
		{"zero candidate", func(in *EvictionInput) { in.Candidate.Size = 0 }},
		{"negative batch", func(in *EvictionInput) { in.BatchBytes = -1 }},
		{"batch smaller than candidate", func(in *EvictionInput) { in.BatchBytes = in.Candidate.Size - 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := testEvictionInput()
			tc.mutate(&in)
			requireEvictionRefusal(t, MayEvict(in), ReasonWeeklyLimitReached)
		})
	}
}

func TestEvictionCreditRejectsFutureEntries(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 0)
	params := DefaultEvictionParams()
	budget := int64(200_000_000_000)

	// Question 9 replays at each entry's own timestamp. A future entry
	// leaves last past the query time, so the replay is not usable.
	future := []EvictionRecord{{Time: epoch.Add(100 * 24 * time.Hour), Bytes: 1_000_000_000}}
	if _, ok := EvictionCredit(future, epoch, budget, epoch.Add(10*24*time.Hour), params); ok {
		t.Fatal("future-dated ledger entry reported usable credit")
	}

	// An out-of-order future entry is still replayed at its own time; the
	// final query-time check fails when last is in the future.
	entries := []EvictionRecord{
		{Time: epoch.Add(10 * 24 * time.Hour), Bytes: 1_000_000_000},
		{Time: epoch.Add(5 * 24 * time.Hour), Bytes: 1_000_000_000},
	}
	if _, ok := EvictionCredit(entries, epoch, budget, epoch.Add(4*24*time.Hour), params); ok {
		t.Fatal("future entries reported usable credit with last past now")
	}
}

func TestEvictionWindowUsesLargerOfEntriesAndAggregate(t *testing.T) {
	in := testEvictionInput()
	in.Candidate.Size = 6_000_000_000
	in.Evictions = []EvictionRecord{} // deliberately empty but non-nil
	in.EvictedLast7Days = 10_000_000_000
	if got := MayEvict(in); got.Allow {
		t.Fatal("empty entry slice hid the caller's 10 GB aggregate")
	}
	requireEvictionRefusal(t, MayEvict(in), ReasonWeeklyLimitReached)

	in.EvictedLast7Days = -1
	if got := MayEvict(in); got.Allow {
		t.Fatal("negative aggregate ignored because an entry slice was supplied")
	}

	// The larger of the two forms wins in both directions.
	in = testEvictionInput()
	in.Candidate.Size = 5_000_000_000
	in.Evictions = []EvictionRecord{{Time: in.Now.Add(-time.Hour), Bytes: 6_000_000_000}}
	in.EvictedLast7Days = 1_000_000_000
	got := MayEvict(in)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)
	if got.BytesUsed != 6_000_000_000 {
		t.Fatalf("bytes used = %d, want the larger entry total 6 GB", got.BytesUsed)
	}
}

func TestPlanEvictionSkipsDeletedAndVoidedHeld(t *testing.T) {
	client := fixedClient()
	waiting := []index.Dataset{
		fillTestRow(fillTestID(10), 100, "books", 1_000_000, index.StatusListed),
	}
	held := []index.Dataset{
		fillTestRow(fillTestID(1), 100, "books", 1, index.StatusDeleted),
		fillTestRow(fillTestID(2), 100, "books", 1, index.StatusVoided),
		fillTestRow(fillTestID(3), 100, "books", 1, index.StatusRetired),
		fillTestRow(fillTestID(4), 100, "books", 1, index.StatusListed),
	}
	pair := PlanEviction(client, waiting, held)
	if !pair.OK {
		t.Fatal("no pair with listed and retired held datasets")
	}
	eligible := heldEvictionCandidates(client, []index.Dataset{held[2], held[3]})
	worst := eligible[0]
	for _, candidate := range eligible[1:] {
		if worseEvictionCandidate(candidate, worst) {
			worst = candidate
		}
	}
	if pair.Candidate.ID != worst.ID {
		t.Fatalf("candidate = %x, want worst listed/retired %x", pair.Candidate.ID, worst.ID)
	}
	if pair.Candidate.ID == testEvictionID(1) || pair.Candidate.ID == testEvictionID(2) {
		t.Fatal("deleted or voided dataset selected for ordinary eviction")
	}

	// If only deleted or voided held rows exist, there is no eviction pair.
	if pair := PlanEviction(client, waiting, held[:2]); pair.OK {
		t.Fatal("deleted/voided-only held list produced an eviction pair")
	}
}

func TestEvictionRequiresCreditEvidence(t *testing.T) {
	in := testEvictionInput()
	in.HasCredit = false
	in.Credit = 0
	got := MayEvict(in)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)

	in.HasCredit = true
	in.Credit = in.Candidate.Size - 1
	if got := MayEvict(in); got.Allow {
		t.Fatal("ordinary eviction allowed with credit one byte short")
	}
	in.Credit = in.Candidate.Size
	if got := MayEvict(in); !got.Allow {
		t.Fatalf("ordinary eviction refused with exact credit: %+v", got)
	}
}

func TestEvictionAllowanceUsesWholeBatch(t *testing.T) {
	params := DefaultEvictionParams()
	budget := int64(100_000_000_000) // W = 5 GB, K = 20 GB.

	// Question 9's example: an 8 GB batch is one large batch, not two
	// ordinary 4 GB evictions.
	batch := testEvictionInput()
	batch.Budget = budget
	batch.Params = params
	batch.Candidate = testEvictionCandidate(1, 4_000_000_000, 1)
	batch.BatchBytes = 8_000_000_000
	batch.Credit = 8_000_000_000
	batch.HasCredit = true
	batch.EvictedLast7Days = 0
	if got := MayEvict(batch); !got.Allow {
		t.Fatalf("8 GB batch with 8 GB credit: %+v, want allow", got)
	}

	// Three 3 GB victims are a 9 GB batch. With 8 GB credit each victim
	// would pass alone; the batch must not.
	batch.Candidate.Size = 3_000_000_000
	batch.BatchBytes = 9_000_000_000
	batch.Credit = 8_000_000_000
	if got := MayEvict(batch); got.Allow {
		t.Fatal("9 GB batch allowed with 8 GB credit because each victim fits alone")
	}
	requireEvictionRefusal(t, MayEvict(batch), ReasonWeeklyLimitReached)

	// Omitting BatchBytes keeps the single-candidate behaviour.
	single := testEvictionInput()
	single.Budget = budget
	single.Params = params
	single.Candidate.Size = 3_000_000_000
	single.Credit = 8_000_000_000
	single.HasCredit = true
	if got := MayEvict(single); !got.Allow {
		t.Fatalf("single 3 GB candidate with 8 GB credit: %+v, want allow", got)
	}
}

func TestEvictionFutureEntryRetryUsesRealTimestamp(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	in := testEvictionInput()
	in.Now = now
	in.Candidate.Size = 5_000_000_000
	in.Evictions = []EvictionRecord{{Time: now.Add(10 * 24 * time.Hour), Bytes: 6_000_000_000}}
	got := MayEvict(in)
	requireEvictionRefusal(t, got, ReasonWeeklyLimitReached)
	// The future entry counts at now. It leaves the window only when its
	// real timestamp is a full window old, on day 17.
	if want := now.Add(17 * 24 * time.Hour); !got.RetryAt.Equal(want) {
		t.Fatalf("retry at = %v, want %v", got.RetryAt, want)
	}
}

func TestEvictionCreditFollowsConfiguredWeeklyPercent(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 0)
	budget := int64(100_000_000_000)
	params := DefaultEvictionParams()
	params.WeeklyPercent = 1 // W = 1 GB, not the 5 GB default.

	credit, ok := EvictionCredit(nil, epoch, budget, epoch.Add(7*24*time.Hour), params)
	if !ok || credit != 1_000_000_000 {
		t.Fatalf("credit at 1%% for one week = %d, ok %v; want 1 GB", credit, ok)
	}
	in := testEvictionInput()
	in.Budget = budget
	in.Params = params
	in.Candidate.Size = 2_000_000_000
	in.Credit = credit
	in.HasCredit = true
	if got := MayEvict(in); got.Allow {
		t.Fatal("2 GB batch allowed with 1 GB credit at a 1% weekly percentage")
	}

	// A higher percentage accrues faster as well.
	params.WeeklyPercent = 10 // W = 10 GB.
	credit, ok = EvictionCredit(nil, epoch, budget, epoch.Add(7*24*time.Hour), params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("credit at 10%% for one week = %d, ok %v; want 10 GB", credit, ok)
	}
	in.Credit = credit
	in.Candidate.Size = 10_000_000_000
	if got := MayEvict(in); !got.Allow {
		t.Fatalf("10 GB batch with 10 GB credit at 10%%: %+v, want allow", got)
	}
}

func TestEvictionCreditReplay(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 0)
	params := DefaultEvictionParams()
	budget := int64(200_000_000_000) // W = 10 GB, K = 20 GB.

	credit, ok := EvictionCredit(nil, epoch, budget, epoch.Add(7*24*time.Hour), params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("one week credit = %d, ok %v; want 10 GB", credit, ok)
	}

	entries := []EvictionRecord{{Time: epoch.Add(7 * 24 * time.Hour), Bytes: 4_000_000_000}}
	credit, ok = EvictionCredit(entries, epoch, budget, epoch.Add(14*24*time.Hour), params)
	if !ok || credit != 16_000_000_000 {
		t.Fatalf("credit after a 4 GB eviction and another week = %d, ok %v; want 16 GB", credit, ok)
	}

	credit, ok = EvictionCredit(entries, epoch, budget, epoch.Add(21*24*time.Hour), params)
	if !ok || credit != 20_000_000_000 {
		t.Fatalf("credit after two more weeks = %d, ok %v; want the 20 GB cap", credit, ok)
	}

	// Spending more than the balance makes the state untrustworthy.
	bad := []EvictionRecord{{Time: epoch.Add(time.Hour), Bytes: 20_000_000_000}}
	if _, ok := EvictionCredit(bad, epoch, budget, epoch.Add(8*24*time.Hour), params); ok {
		t.Fatal("negative credit replay reported usable")
	}

	// Clock corrections can make timestamps decrease. Small entries keep
	// the replay usable, with the negative elapsed time reducing credit.
	outOfOrder := []EvictionRecord{
		{Time: epoch.Add(48 * time.Hour), Bytes: 1},
		{Time: epoch.Add(24 * time.Hour), Bytes: 1},
	}
	now := epoch.Add(72 * time.Hour)
	base, ok := EvictionCredit(nil, epoch, budget, now, params)
	if !ok {
		t.Fatal("base replay failed")
	}
	credit, ok = EvictionCredit(outOfOrder, epoch, budget, now, params)
	if !ok || credit != base-2 {
		t.Fatalf("out-of-order credit = %d, ok %v; want %d, true", credit, ok, base-2)
	}

	// The same order with 1 GB entries drives the balance below zero, so
	// the approved replay makes the ledger untrustworthy.
	outOfOrder[0].Bytes = 1_000_000_000
	outOfOrder[1].Bytes = 1_000_000_000
	if _, ok := EvictionCredit(outOfOrder, epoch, budget, now, params); ok {
		t.Fatal("out-of-order entries with a negative balance reported usable")
	}

	// Entries at or before the epoch do not belong to it.
	before := []EvictionRecord{{Time: epoch, Bytes: 1_000_000_000}}
	credit, ok = EvictionCredit(before, epoch, budget, epoch.Add(7*24*time.Hour), params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("credit with a pre-epoch entry = %d, ok %v; want 10 GB", credit, ok)
	}
}

func TestEvictionWindowBoundaries(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	window := DefaultEvictionWindow
	entries := []EvictionRecord{
		{Time: now.Add(-window), Bytes: 1},               // exactly on the boundary: excluded
		{Time: now.Add(-window + time.Second), Bytes: 2}, // just inside: included
		{Time: now.Add(time.Hour), Bytes: 4},             // future: counted at now
	}
	used, ok := EvictedBytesInWindow(entries, now, window)
	if !ok || used != 6 {
		t.Fatalf("used = %d, ok %v; want 6, true", used, ok)
	}
	if _, ok := EvictedBytesInWindow([]EvictionRecord{{Time: now, Bytes: -1}}, now, window); ok {
		t.Fatal("negative eviction bytes reported usable")
	}

	in := testEvictionInput()
	in.Evictions = nil
	in.EvictedLast7Days = -1
	requireEvictionRefusal(t, MayEvict(in), ReasonWeeklyLimitReached)
}

func TestPlanEvictionPicksBestWaitingAndWorstHeld(t *testing.T) {
	waiting := []EvictionCandidate{
		testEvictionCandidate(1, 1, 5),
		testEvictionCandidate(2, 1, 1),
		testEvictionCandidate(3, 1, 3),
	}
	held := []EvictionCandidate{
		testEvictionCandidate(4, 1, 2),
		testEvictionCandidate(5, 1, 9),
		testEvictionCandidate(6, 1, 4),
	}
	pair := NextEviction(waiting, held)
	if !pair.OK {
		t.Fatal("no pair, want one")
	}
	if pair.Replacement.ID != testEvictionID(2) || pair.Replacement.Score != 1 {
		t.Errorf("replacement = %+v, want dataset 2", pair.Replacement)
	}
	if pair.Candidate.ID != testEvictionID(5) || pair.Candidate.Score != 9 {
		t.Errorf("candidate = %+v, want dataset 5", pair.Candidate)
	}
}

func TestPlanEvictionReplacementNotBetterMeansNoPair(t *testing.T) {
	held := []EvictionCandidate{testEvictionCandidate(1, 1, 5)}
	for _, score := range []float64{5, 6} {
		waiting := []EvictionCandidate{testEvictionCandidate(2, 1, score)}
		if pair := NextEviction(waiting, held); pair.OK {
			t.Errorf("replacement score %v against candidate 5 produced a pair", score)
		}
	}
	waiting := []EvictionCandidate{testEvictionCandidate(2, 1, 4.99)}
	if pair := NextEviction(waiting, held); !pair.OK {
		t.Fatal("strictly better replacement produced no pair")
	}
	if pair := NextEviction(nil, held); pair.OK {
		t.Fatal("empty waiting list produced a pair")
	}
	if pair := NextEviction(waiting, nil); pair.OK {
		t.Fatal("empty held list produced a pair")
	}
}

func TestPlanEvictionEqualScoreUsesFillTieBreakForSelection(t *testing.T) {
	waiting := []EvictionCandidate{
		testEvictionCandidate(9, 1, 2),
		testEvictionCandidate(3, 1, 2), // lower ID: best waiting
	}
	held := []EvictionCandidate{
		testEvictionCandidate(4, 1, 8),
		testEvictionCandidate(7, 1, 8), // higher ID: worst held
	}
	pair := NextEviction(waiting, held)
	if !pair.OK {
		t.Fatal("strictly better replacement produced no pair")
	}
	if pair.Replacement.ID != testEvictionID(3) {
		t.Errorf("replacement = %x, want dataset 3 (lowest ID among equal best scores)", pair.Replacement.ID)
	}
	if pair.Candidate.ID != testEvictionID(7) {
		t.Errorf("candidate = %x, want dataset 7 (highest ID among equal worst scores)", pair.Candidate.ID)
	}

	// Equal scores are ordered by the lower raw dataset ID, so waiting
	// dataset 3 ranks ahead of victim 7.
	equalHeld := []EvictionCandidate{
		testEvictionCandidate(4, 1, 2),
		testEvictionCandidate(7, 1, 2),
	}
	pair = NextEviction(waiting, equalHeld)
	if !pair.OK {
		t.Fatal("equal scores with a lower replacement ID produced no pair")
	}
	if pair.Replacement.ID != testEvictionID(3) || pair.Candidate.ID != testEvictionID(7) {
		t.Fatalf("pair = %x/%x, want 3/7", pair.Replacement.ID, pair.Candidate.ID)
	}

	// The same score with a higher replacement ID does not rank ahead.
	higher := []EvictionCandidate{testEvictionCandidate(9, 1, 2)}
	if pair := NextEviction(higher, equalHeld); pair.OK {
		t.Fatal("equal scores with a higher replacement ID produced a pair")
	}
}

func TestPlanEvictionFromFillLists(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(1), 100, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(2), 200, "books", 2, index.StatusListed),
		fillTestRow(fillTestID(3), 300, "books", 3, index.StatusListed),
		fillTestRow(fillTestID(4), 400, "books", 4, index.StatusListed),
	}
	ordered := fillTestRows(client, rows)
	// fill orders waiting best first and held-not-wanted worst first; the
	// planner must not depend on that order, so reverse both lists.
	waiting := []index.Dataset{ordered[0], ordered[1]}
	held := []index.Dataset{ordered[2], ordered[3]}
	reverse := func(in []index.Dataset) []index.Dataset {
		out := append([]index.Dataset(nil), in...)
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		return out
	}
	plan := FillResult{
		WaitingForEviction: reverse(waiting),
		HeldButNotWanted:   reverse(held),
	}
	pair := PlanEvictionFromFill(client, plan)
	if !pair.OK {
		t.Fatal("no pair from fill lists")
	}

	best := evictionCandidates(client, waiting)[0]
	for _, candidate := range evictionCandidates(client, waiting)[1:] {
		if betterEvictionCandidate(candidate, best) {
			best = candidate
		}
	}
	worst := evictionCandidates(client, held)[0]
	for _, candidate := range evictionCandidates(client, held)[1:] {
		if worseEvictionCandidate(candidate, worst) {
			worst = candidate
		}
	}
	if pair.Replacement.ID != best.ID {
		t.Errorf("replacement = %x, want best waiting %x", pair.Replacement.ID, best.ID)
	}
	if pair.Candidate.ID != worst.ID {
		t.Errorf("candidate = %x, want worst held %x", pair.Candidate.ID, worst.ID)
	}
	if compareScored(pair.Replacement.ID, pair.Replacement.Score, pair.Candidate.ID, pair.Candidate.Score) >= 0 {
		t.Fatalf("pair does not improve: replacement %v, candidate %v", pair.Replacement.Score, pair.Candidate.Score)
	}
}

func TestEvictionReasonTextUsesTerminology(t *testing.T) {
	reasons := []EvictionReason{
		ReasonNoSpaceNeeded,
		ReasonCandidateNotWorst,
		ReasonReplacementNotVerified,
		ReasonTooFewVerifiedHolders,
		ReasonWeeklyLimitReached,
	}
	for _, reason := range reasons {
		text := string(reason)
		if text == "" {
			t.Fatal("empty refusal reason")
		}
		if strings.Contains(text, "swap") || strings.Contains(text, "deletion") || strings.Contains(text, "delete") {
			t.Errorf("reason %q uses a forbidden word", text)
		}
	}
	if !strings.Contains(string(ReasonTooFewVerifiedHolders), "verified holder") {
		t.Errorf("holder reason %q does not say verified holder", ReasonTooFewVerifiedHolders)
	}
}

func TestEvictionPropertyOrdinaryWindowNeverExceedsAllowance(t *testing.T) {
	rng := rand.New(rand.NewSource(59))
	params := DefaultEvictionParams()
	budget := testEvictionBudget
	allowance := EvictionWeeklyAllowance(budget, params)
	start := time.Unix(testEvictionNow, 0)
	epoch := start.Add(-30 * 24 * time.Hour)
	history := make([]EvictionRecord, 0, 64)

	for step := 0; step < 500; step++ {
		now := start.Add(time.Duration(step) * 6 * time.Hour)
		used, ok := EvictedBytesInWindow(history, now, params.Window)
		if !ok {
			t.Fatalf("step %d: unusable generated history", step)
		}
		if used > allowance {
			t.Fatalf("step %d: %d bytes in the window exceed the %d allowance", step, used, allowance)
		}
		size := rng.Int63n(allowance) + 1
		credit, creditOK := EvictionCredit(history, epoch, budget, now, params)
		if !creditOK {
			t.Fatalf("step %d: generated ledger has no usable credit", step)
		}
		in := EvictionInput{
			Candidate:           testEvictionCandidate(1, size, 1),
			SpaceNeeded:         true,
			CandidateIsWorst:    true,
			ReplacementVerified: true,
			VerifiedHolders:     NewVerifiedHolderCount(5),
			Evictions:           history,
			Credit:              credit,
			HasCredit:           true,
			Budget:              budget,
			Now:                 now,
			Params:              params,
		}
		decision := MayEvict(in)
		if !decision.Allow {
			continue
		}
		if used > allowance-size {
			t.Fatalf("step %d: gate allowed %d bytes with %d already used (allowance %d)", step, size, used, allowance)
		}
		history = append(history, EvictionRecord{Time: now, Bytes: size})
		after, ok := EvictedBytesInWindow(history, now, params.Window)
		if !ok || after > allowance {
			t.Fatalf("step %d: window after allow = %d, ok %v; allowance %d", step, after, ok, allowance)
		}
	}
}

func TestEvictionPropertyLargeBatchIsAloneAndWithinCreditCap(t *testing.T) {
	rng := rand.New(rand.NewSource(59))
	params := DefaultEvictionParams()
	budget := int64(100_000_000_000) // W = 5 GB, K = 20 GB.
	allowance := EvictionWeeklyAllowance(budget, params)
	cap := EvictionCreditCap(budget, params)
	epoch := time.Unix(testEvictionNow, 0).Add(-30 * 24 * time.Hour)
	start := time.Unix(testEvictionNow, 0)
	history := make([]EvictionRecord, 0, 64)

	for step := 0; step < 500; step++ {
		now := start.Add(time.Duration(step) * 6 * time.Hour)
		used, ok := EvictedBytesInWindow(history, now, params.Window)
		if !ok {
			t.Fatalf("step %d: unusable generated history", step)
		}
		credit, ok := EvictionCredit(history, epoch, budget, now, params)
		if !ok {
			t.Fatalf("step %d: generated ledger has no usable credit", step)
		}
		size := rng.Int63n(12_000_000_000) + 1
		in := EvictionInput{
			Candidate:           testEvictionCandidate(1, size, 1),
			SpaceNeeded:         true,
			CandidateIsWorst:    true,
			ReplacementVerified: true,
			VerifiedHolders:     NewVerifiedHolderCount(5),
			Evictions:           history,
			Credit:              credit,
			HasCredit:           true,
			Budget:              budget,
			Now:                 now,
			Params:              params,
		}
		decision := MayEvict(in)
		if decision.Allow {
			if size > allowance {
				if used != 0 {
					t.Fatalf("step %d: large batch allowed with %d bytes in the window", step, used)
				}
				if credit < size {
					t.Fatalf("step %d: large batch %d allowed with credit %d", step, size, credit)
				}
			}
			history = append(history, EvictionRecord{Time: now, Bytes: size})
		}

		// The approved limit: ordinary windows stay within W; a window that
		// exceeds W contains exactly one large batch and never exceeds K.
		windowBytes, ok := EvictedBytesInWindow(history, now, params.Window)
		if !ok {
			t.Fatalf("step %d: unusable history", step)
		}
		if windowBytes > cap {
			t.Fatalf("step %d: %d bytes in the window exceed the credit cap %d", step, windowBytes, cap)
		}
		if windowBytes > allowance {
			var count int
			var largest int64
			for _, entry := range history {
				at := entry.Time
				if at.After(now) {
					at = now
				}
				if at.After(now.Add(-params.Window)) {
					count++
					if entry.Bytes > largest {
						largest = entry.Bytes
					}
				}
			}
			if count != 1 || largest <= allowance {
				t.Fatalf("step %d: window has %d bytes in %d entries, largest %d; want one large batch", step, windowBytes, count, largest)
			}
		}
	}
}

func TestEvictionMulDivMatchesBigInt(t *testing.T) {
	rng := rand.New(rand.NewSource(59))
	for i := 0; i < 2000; i++ {
		a := rng.Int63()
		b := rng.Int63()
		d := rng.Int63n(1_000_000_000) + 1
		product := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
		quotient, remainder := new(big.Int).QuoRem(product, big.NewInt(d), new(big.Int))
		wantFloor := quotient.Int64()
		if !quotient.IsInt64() {
			wantFloor = 1<<63 - 1
		}
		if got := mulDiv64(a, b, d); got != wantFloor {
			t.Fatalf("mulDiv64(%d, %d, %d) = %d, want %d", a, b, d, got, wantFloor)
		}
		wantCeil := wantFloor
		if remainder.Sign() != 0 && wantFloor < 1<<63-1 {
			wantCeil++
		}
		if got := mulDivCeil(a, b, d); got != wantCeil {
			t.Fatalf("mulDivCeil(%d, %d, %d) = %d, want %d", a, b, d, got, wantCeil)
		}
	}
}

func TestPlaceImportGraphExcludesDHTHolderEstimates(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	forbidden := []string{
		"anacrolix/dht",
		"/internal/swarm",
		"/internal/feed",
		"/internal/rescue",
		"holderestimate",
		"holder-estimate",
	}
	for _, path := range strings.Fields(string(output)) {
		for _, bad := range forbidden {
			if strings.Contains(path, bad) {
				t.Errorf("internal/place transitively imports %s, which is DHT holder-estimate code", path)
			}
		}
	}
}
