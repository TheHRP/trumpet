package audit_test

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/place"
)

const (
	testEvictionBudget = int64(200_000_000_000)
	testEvictionNow    = int64(1_800_000_000)
)

func testEvictionID(n byte) place.DatasetID {
	var id place.DatasetID
	id[len(id)-1] = n
	return id
}

func testEvictionCandidate(n byte, size int64, score float64) place.EvictionCandidate {
	return place.EvictionCandidate{ID: testEvictionID(n), Size: size, Score: score}
}

func testEvictionInput() place.EvictionInput {
	return place.EvictionInput{
		Candidate:           testEvictionCandidate(1, 1_000_000_000, 10),
		SpaceNeeded:         true,
		CandidateIsWorst:    true,
		ReplacementVerified: true,
		VerifiedHolders:     audit.NewVerifiedHolderCountForTest(5),
		Budget:              testEvictionBudget,
		Now:                 time.Unix(testEvictionNow, 0),
		Credit:              20_000_000_000,
		HasCredit:           true,
	}
}

func requireEvictionRefusal(t *testing.T, got place.EvictionDecision, reason place.EvictionReason) {
	t.Helper()
	if got.Allow {
		t.Fatalf("allow with reason %q, want refusal %q", got.Reason, reason)
	}
	if got.Reason != reason {
		t.Fatalf("reason = %q, want %q", got.Reason, reason)
	}
}

func TestEvictionAllowAllConditionsMet(t *testing.T) {
	got := place.MayEvict(testEvictionInput())
	if !got.Allow || got.Reason != place.EvictionReasonNone {
		t.Fatalf("decision = %+v, want allow", got)
	}
}
func TestEvictionRefusalNoSpaceNeeded(t *testing.T) {
	in := testEvictionInput()
	in.SpaceNeeded = false
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonNoSpaceNeeded)
}
func TestEvictionRefusalCandidateNotWorst(t *testing.T) {
	in := testEvictionInput()
	in.CandidateIsWorst = false
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonCandidateNotWorst)
}
func TestEvictionRefusalReplacementNotVerified(t *testing.T) {
	in := testEvictionInput()
	in.ReplacementVerified = false
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonReplacementNotVerified)
}
func TestEvictionRefusalTooFewVerifiedHolders(t *testing.T) {
	in := testEvictionInput()
	in.VerifiedHolders = audit.NewVerifiedHolderCountForTest(4)
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonTooFewVerifiedHolders)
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
		in.VerifiedHolders = audit.NewVerifiedHolderCountForTest(tc.holders)
		if got := place.MayEvict(in); got.Allow != tc.allow {
			t.Errorf("holders %d: allow = %v, want %v (reason %q)", tc.holders, got.Allow, tc.allow, got.Reason)
		}
	}
}
func TestEvictionRefusalWeeklyLimitReached(t *testing.T) {
	in := testEvictionInput()
	in.Candidate.Size = 1_000_000_000
	in.EvictedLast7Days = place.EvictionWeeklyAllowance(in.Budget, in.Params)
	in.Evictions = []place.EvictionRecord{{Time: in.Now.Add(-time.Hour), Bytes: in.EvictedLast7Days}}
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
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
	allowance := place.EvictionWeeklyAllowance(testEvictionBudget, place.DefaultEvictionParams())
	if allowance != 10_000_000_000 {
		t.Fatalf("allowance = %d, want 10 GB", allowance)
	}

	atLimit := testEvictionInput()
	atLimit.Candidate.Size = size
	atLimit.EvictedLast7Days = allowance - size
	if got := place.MayEvict(atLimit); !got.Allow {
		t.Fatalf("exactly at the weekly limit: %+v, want allow", got)
	}

	over := testEvictionInput()
	over.Candidate.Size = size
	over.EvictedLast7Days = allowance - size + 1
	got := place.MayEvict(over)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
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
	in.Evictions = []place.EvictionRecord{
		{Time: now.Add(-8 * 24 * time.Hour), Bytes: 9_000_000_000},
		{Time: now.Add(-24 * time.Hour), Bytes: 1_000_000_000},
	}
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("old eviction still counts: %+v, want allow", got)
	}

	in.Evictions = append(in.Evictions, place.EvictionRecord{Time: now.Add(-2 * time.Hour), Bytes: 9_000_000_000})
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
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
	in.Evictions = []place.EvictionRecord{
		{Time: now.Add(-48 * time.Hour), Bytes: 6_000_000_000},
		{Time: now.Add(-24 * time.Hour), Bytes: 4_000_000_000},
	}
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
	if want := now.Add(5 * 24 * time.Hour); !got.RetryAt.Equal(want) {
		t.Fatalf("retry at = %v, want %v (the 6 GB entry expires then)", got.RetryAt, want)
	}
}
func TestEvictionLargeBatchUnder200GBFollowsCreditRule(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	params := place.DefaultEvictionParams()
	budget := int64(100_000_000_000) // W = 5 GB: a 10 GB dataset is large.

	credit, ok := place.EvictionCreditFrom(nil, 0, now.Add(-14*24*time.Hour), budget, now, params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("credit after 14 days = %d, ok %v; want 10 GB, true", credit, ok)
	}
	in := place.EvictionInput{
		Candidate:           testEvictionCandidate(1, 10_000_000_000, 1),
		SpaceNeeded:         true,
		CandidateIsWorst:    true,
		ReplacementVerified: true,
		VerifiedHolders:     audit.NewVerifiedHolderCountForTest(5),
		Budget:              budget,
		Now:                 now,
		Params:              params,
		Credit:              credit,
		HasCredit:           true,
	}
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("10 GB after 14 days at 100 GB budget: %+v, want allow", got)
	}

	in.Credit--
	if got := place.MayEvict(in); got.Allow {
		t.Fatalf("10 GB with credit one byte short: %+v, want refusal", got)
	}

	// 13 days accrues only 9.285714285 GB, so the large batch must wait.
	short, ok := place.EvictionCreditFrom(nil, 0, now.Add(-13*24*time.Hour), budget, now, params)
	if !ok || short >= 10_000_000_000 {
		t.Fatalf("credit after 13 days = %d, ok %v; want less than 10 GB", short, ok)
	}
	in.Credit = short
	if got := place.MayEvict(in); got.Allow {
		t.Fatalf("10 GB after 13 days at 100 GB budget: %+v, want refusal", got)
	}

	// The exception also requires an empty rolling window.
	in.Credit = 10_000_000_000
	in.Evictions = []place.EvictionRecord{{Time: now.Add(-time.Hour), Bytes: 1}}
	if got := place.MayEvict(in); got.Allow {
		t.Fatalf("large batch with a non-empty rolling window: %+v, want refusal", got)
	}
}
func TestEvictionLargeBatchUnder200GBWaitsForCreditFromZero(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	params := place.DefaultEvictionParams()
	budget := int64(21_000_000_000) // W = 1.05 GB; the approved table waits 66 days 16 hours.
	wait := 66*24*time.Hour + 16*time.Hour
	credit, ok := place.EvictionCreditFrom(nil, 0, now.Add(-wait), budget, now, params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("credit after %v = %d, ok %v; want exactly 10 GB", wait, credit, ok)
	}
	in := place.EvictionInput{
		Candidate:           testEvictionCandidate(1, 10_000_000_000, 1),
		SpaceNeeded:         true,
		CandidateIsWorst:    true,
		ReplacementVerified: true,
		VerifiedHolders:     audit.NewVerifiedHolderCountForTest(5),
		Budget:              budget,
		Now:                 now,
		Params:              params,
		Credit:              credit,
		HasCredit:           true,
	}
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("10 GB after the approved wait at 21 GB budget: %+v, want allow", got)
	}

	early, ok := place.EvictionCreditFrom(nil, 0, now.Add(-wait+time.Second), budget, now, params)
	if !ok || early >= 10_000_000_000 {
		t.Fatalf("credit one second early = %d, ok %v; want less than 10 GB", early, ok)
	}
	in.Credit = early
	if got := place.MayEvict(in); got.Allow {
		t.Fatalf("10 GB one second before the approved wait: %+v, want refusal", got)
	}
}
func TestEvictionRejectsNonPositiveBudget(t *testing.T) {
	for _, budget := range []int64{0, -1} {
		in := testEvictionInput()
		in.Budget = budget
		in.Credit = in.Candidate.Size
		in.HasCredit = true
		requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)
	}
}
func TestEvictionRejectsInvalidNow(t *testing.T) {
	in := testEvictionInput()
	in.Now = time.Time{}
	in.Evictions = nil
	in.EvictedLast7Days = 0
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)
}

func TestEvictionSubSecondWindowCountsRecentEntries(t *testing.T) {
	params := place.DefaultEvictionParams()
	params.Window = 500 * time.Millisecond
	in := testEvictionInput()
	in.Budget = 100_000_000_000 // W = 5 GB.
	in.Params = params
	in.Candidate.Size = 1_000_000_000
	in.Evictions = []place.EvictionRecord{{Time: in.Now, Bytes: 5_000_000_000}}
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)

	// One second is outside a 500 ms window.
	in.Evictions[0].Time = in.Now.Add(-time.Second)
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("entry outside the sub-second window still counts: %+v", got)
	}
}

func TestEvictionBlockUsesSubSecondPrecision(t *testing.T) {
	in := testEvictionInput()
	in.BlockedUntil = in.Now.Add(900 * time.Millisecond)
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
	if !got.RetryAt.Equal(in.BlockedUntil) {
		t.Fatalf("retry at = %v, want the exact block end %v", got.RetryAt, in.BlockedUntil)
	}
	in.Now = in.BlockedUntil
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("eviction at the exact sub-second block end: %+v, want allow", got)
	}
}

func TestEvictionBlockRejectsOutOfRangeTime(t *testing.T) {
	in := testEvictionInput()
	in.BlockedUntil = time.Unix(math.MaxInt64, 0)
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
	if !got.RetryAt.IsZero() {
		t.Fatalf("retry at = %v, want unknown for an unusable block time", got.RetryAt)
	}
}

func TestEvictionAutomaticBlock(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	in := testEvictionInput()
	in.Now = now
	in.BlockedUntil = now.Add(30 * 24 * time.Hour)
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
	if !got.RetryAt.Equal(in.BlockedUntil) {
		t.Fatalf("retry at = %v, want the block end %v", got.RetryAt, in.BlockedUntil)
	}

	// The block ends exactly at BlockedUntil.
	in.Now = in.BlockedUntil
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("eviction at the exact block expiry: %+v, want allow", got)
	}

	// A block refusal reports usage from either history form.
	in = testEvictionInput()
	in.BlockedUntil = in.Now.Add(30 * 24 * time.Hour)
	in.Evictions = []place.EvictionRecord{{Time: in.Now.Add(-time.Hour), Bytes: 6_000_000_000}}
	got = place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
	if got.BytesUsed != 6_000_000_000 {
		t.Fatalf("bytes used = %d, want 6 GB from the entry slice", got.BytesUsed)
	}
}
func TestEvictionRejectsInvalidSizes(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*place.EvictionInput)
	}{
		{"negative candidate", func(in *place.EvictionInput) { in.Candidate.Size = -1 }},
		{"zero candidate", func(in *place.EvictionInput) { in.Candidate.Size = 0 }},
		{"negative batch", func(in *place.EvictionInput) { in.BatchBytes = -1 }},
		{"batch smaller than candidate", func(in *place.EvictionInput) { in.BatchBytes = in.Candidate.Size - 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := testEvictionInput()
			tc.mutate(&in)
			requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)
		})
	}
}
func TestEvictionWindowUsesLargerOfEntriesAndAggregate(t *testing.T) {
	in := testEvictionInput()
	in.Candidate.Size = 6_000_000_000
	in.Evictions = []place.EvictionRecord{} // deliberately empty but non-nil
	in.EvictedLast7Days = 10_000_000_000
	if got := place.MayEvict(in); got.Allow {
		t.Fatal("empty entry slice hid the caller's 10 GB aggregate")
	}
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)

	in.EvictedLast7Days = -1
	if got := place.MayEvict(in); got.Allow {
		t.Fatal("negative aggregate ignored because an entry slice was supplied")
	}

	// The larger of the two forms wins in both directions.
	in = testEvictionInput()
	in.Candidate.Size = 5_000_000_000
	in.Evictions = []place.EvictionRecord{{Time: in.Now.Add(-time.Hour), Bytes: 6_000_000_000}}
	in.EvictedLast7Days = 1_000_000_000
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
	if got.BytesUsed != 6_000_000_000 {
		t.Fatalf("bytes used = %d, want the larger entry total 6 GB", got.BytesUsed)
	}
}
func TestEvictionRequiresCreditEvidence(t *testing.T) {
	in := testEvictionInput()
	in.HasCredit = false
	in.Credit = 0
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)

	in.HasCredit = true
	in.Credit = in.Candidate.Size - 1
	if got := place.MayEvict(in); got.Allow {
		t.Fatal("ordinary eviction allowed with credit one byte short")
	}
	in.Credit = in.Candidate.Size
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("ordinary eviction refused with exact credit: %+v", got)
	}
}
func TestEvictionAllowanceUsesWholeBatch(t *testing.T) {
	params := place.DefaultEvictionParams()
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
	if got := place.MayEvict(batch); !got.Allow {
		t.Fatalf("8 GB batch with 8 GB credit: %+v, want allow", got)
	}

	// Three 3 GB victims are a 9 GB batch. With 8 GB credit each victim
	// would pass alone; the batch must not.
	batch.Candidate.Size = 3_000_000_000
	batch.BatchBytes = 9_000_000_000
	batch.Credit = 8_000_000_000
	if got := place.MayEvict(batch); got.Allow {
		t.Fatal("9 GB batch allowed with 8 GB credit because each victim fits alone")
	}
	requireEvictionRefusal(t, place.MayEvict(batch), place.ReasonWeeklyLimitReached)

	// Omitting BatchBytes keeps the single-candidate behaviour.
	single := testEvictionInput()
	single.Budget = budget
	single.Params = params
	single.Candidate.Size = 3_000_000_000
	single.Credit = 8_000_000_000
	single.HasCredit = true
	if got := place.MayEvict(single); !got.Allow {
		t.Fatalf("single 3 GB candidate with 8 GB credit: %+v, want allow", got)
	}
}
func TestEvictionBatchRecheckAfterFirstVictim(t *testing.T) {
	params := place.DefaultEvictionParams()
	budget := int64(100_000_000_000) // W = 5 GB.
	in := testEvictionInput()
	in.Budget = budget
	in.Params = params
	in.Candidate = testEvictionCandidate(1, 4_000_000_000, 1)
	in.BatchBytes = 8_000_000_000
	in.Credit = 8_000_000_000
	in.HasCredit = true

	// The precheck approves the whole 8 GB large batch.
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("batch precheck: %+v, want allow", got)
	}

	// The first 4 GB victim is evicted. Recheck the second with the
	// batch-start facts and the bytes already evicted.
	in.Evictions = []place.EvictionRecord{{Time: in.Now.Add(-time.Minute), Bytes: 4_000_000_000}}
	in.Credit = 4_000_000_000
	in.BatchEvicted = 4_000_000_000
	in.BatchEvictedInWindow = 4_000_000_000
	in.BatchUsed = 0
	in.BatchCredit = 8_000_000_000
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("second victim recheck: %+v, want allow", got)
	}

	// A concurrent 1 GB eviction changes U beyond this batch, so the
	// recheck must refuse and the caller must plan again.
	in.Evictions = append(in.Evictions, place.EvictionRecord{Time: in.Now.Add(-time.Minute), Bytes: 1_000_000_000})
	if got := place.MayEvict(in); got.Allow {
		t.Fatal("second victim allowed with a concurrent eviction")
	}
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)
}
func TestEvictionBatchRecheckSurvivesTimePassing(t *testing.T) {
	params := place.DefaultEvictionParams()
	budget := int64(100_000_000_000) // W = 5 GB.
	now := time.Unix(testEvictionNow, 0)
	epoch := now.Add(-30 * 24 * time.Hour) // credit is at its cap.

	in := testEvictionInput()
	in.Budget = budget
	in.Params = params
	in.Now = now
	in.Candidate = testEvictionCandidate(1, 4_000_000_000, 1)
	in.BatchBytes = 8_000_000_000
	in.Credit = 20_000_000_000
	in.HasCredit = true
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("batch precheck: %+v, want allow", got)
	}
	batchCredit := in.Credit

	// The first victim is evicted, then an hour passes. Credit accrues and
	// the recheck must still succeed with the original batch context.
	in.Now = now.Add(time.Hour)
	in.Evictions = []place.EvictionRecord{{Time: now, Bytes: 4_000_000_000}}
	credit, ok := place.EvictionCreditFrom(in.Evictions, 0, epoch, budget, in.Now, params)
	if !ok {
		t.Fatal("credit replay failed")
	}
	in.Credit = credit
	in.BatchEvicted = 4_000_000_000
	in.BatchEvictedInWindow = 4_000_000_000
	in.BatchUsed = 0
	in.BatchCredit = batchCredit
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("recheck after an hour: %+v, want allow", got)
	}
}
func TestEvictionBatchRecheckAfterEarlierVictimAgesOut(t *testing.T) {
	params := place.DefaultEvictionParams()
	budget := int64(100_000_000_000) // W = 5 GB.
	now := time.Unix(testEvictionNow, 0)
	epoch := now.Add(-30 * 24 * time.Hour)

	in := testEvictionInput()
	in.Budget = budget
	in.Params = params
	in.Now = now
	in.Candidate = testEvictionCandidate(1, 4_000_000_000, 1)
	in.BatchBytes = 8_000_000_000
	in.BatchEvicted = 4_000_000_000
	in.BatchUsed = 0
	in.BatchCredit = 8_000_000_000
	in.Evictions = []place.EvictionRecord{{Time: now.Add(-8 * 24 * time.Hour), Bytes: 4_000_000_000}}
	credit, ok := place.EvictionCreditFrom(in.Evictions, 0, epoch, budget, now, params)
	if !ok {
		t.Fatal("credit replay failed")
	}
	in.Credit = credit
	in.HasCredit = true
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("recheck after the first victim left the window: %+v, want allow", got)
	}
}
func TestEvictionBatchRecheckRejectsConcurrentEvictionAfterOwnAgesOut(t *testing.T) {
	in := testEvictionInput()
	in.Candidate.Size = 4_000_000_000
	in.BatchBytes = 8_000_000_000
	in.BatchEvicted = 4_000_000_000
	in.BatchEvictedInWindow = 0 // the batch's own entry is eight days old
	in.BatchUsed = 0
	in.BatchCredit = 8_000_000_000
	in.Evictions = []place.EvictionRecord{
		{Time: in.Now.Add(-8 * 24 * time.Hour), Bytes: 4_000_000_000},
		{Time: in.Now.Add(-2 * 24 * time.Hour), Bytes: 1_000_000_000},
	}
	in.Credit = 8_000_000_000
	in.HasCredit = true
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)
}
func TestEvictionBatchRecheckRejectsCandidateOutsideBatch(t *testing.T) {
	in := testEvictionInput()
	in.Candidate.Size = 4_000_000_000
	in.BatchBytes = 8_000_000_000
	in.BatchEvicted = 8_000_000_000
	in.BatchUsed = 0
	in.BatchCredit = 8_000_000_000
	in.Evictions = []place.EvictionRecord{{Time: in.Now.Add(-time.Minute), Bytes: 8_000_000_000}}
	in.Credit = 0
	in.HasCredit = true
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)
}
func TestEvictionCreditRetryUsesSubSecondWindow(t *testing.T) {
	params := place.DefaultEvictionParams()
	params.Window = 500 * time.Millisecond
	in := testEvictionInput()
	in.Budget = 12_096_000_000
	in.Params = params
	in.Candidate.Size = 1000
	in.Evictions = []place.EvictionRecord{} // non-nil, empty
	in.Credit = 0
	in.HasCredit = true
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
	// Retry waits are whole-second, like the durable ledger, so a
	// sub-second need rounds up to one second.
	if wait := got.RetryAt.Sub(in.Now); wait != time.Second {
		t.Fatalf("retry wait = %v, want 1s", wait)
	}
}
func TestEvictionCreditRoundTripsWholeSecondLedger(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 0)
	params := place.DefaultEvictionParams()
	budget := int64(200_000_000_000) // about 16.5 KB of credit per second
	now := epoch.Add(1900 * time.Millisecond)

	credit, ok := place.EvictionCreditFrom(nil, 0, epoch, budget, now, params)
	if !ok || credit != 16_534 {
		t.Fatalf("credit at 1.9s = %d, ok %v; want 16534, true", credit, ok)
	}
	in := testEvictionInput()
	in.Budget = budget
	in.Params = params
	in.Now = now
	in.Candidate.Size = 16_000
	in.EvictedLast7Days = 0
	in.Evictions = nil
	in.Credit = credit
	in.HasCredit = true
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("16 KB candidate at 1.9s: %+v, want allow", got)
	}

	// The store records the eviction at whole-second resolution. Replaying
	// that entry must remain valid and leave the same credit.
	entries := []place.EvictionRecord{{Time: epoch.Add(time.Second), Bytes: 16_000}}
	credit, ok = place.EvictionCreditFrom(entries, 0, epoch, budget, now, params)
	if !ok || credit != 534 {
		t.Fatalf("replayed credit = %d, ok %v; want 534, true", credit, ok)
	}

	// A sub-second entry is not a valid ledger record.
	bad := []place.EvictionRecord{{Time: epoch.Add(500 * time.Millisecond), Bytes: 1}}
	if _, ok := place.EvictionCreditFrom(bad, 0, epoch, budget, now, params); ok {
		t.Fatal("sub-second ledger entry was accepted")
	}
}
func TestEvictionFutureEntryRetryUsesRealTimestamp(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	in := testEvictionInput()
	in.Now = now
	in.Candidate.Size = 5_000_000_000
	in.Evictions = []place.EvictionRecord{{Time: now.Add(10 * 24 * time.Hour), Bytes: 6_000_000_000}}
	got := place.MayEvict(in)
	requireEvictionRefusal(t, got, place.ReasonWeeklyLimitReached)
	// The future entry counts at now. It leaves the window only when its
	// real timestamp is a full window old, on day 17.
	if want := now.Add(17 * 24 * time.Hour); !got.RetryAt.Equal(want) {
		t.Fatalf("retry at = %v, want %v", got.RetryAt, want)
	}
}
func TestEvictionCreditFollowsConfiguredWeeklyPercent(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 0)
	budget := int64(100_000_000_000)
	params := place.DefaultEvictionParams()
	params.WeeklyPercent = 1 // W = 1 GB, not the 5 GB default.

	credit, ok := place.EvictionCreditFrom(nil, 0, epoch, budget, epoch.Add(7*24*time.Hour), params)
	if !ok || credit != 1_000_000_000 {
		t.Fatalf("credit at 1%% for one week = %d, ok %v; want 1 GB", credit, ok)
	}
	in := testEvictionInput()
	in.Budget = budget
	in.Params = params
	in.Candidate.Size = 2_000_000_000
	in.Credit = credit
	in.HasCredit = true
	if got := place.MayEvict(in); got.Allow {
		t.Fatal("2 GB batch allowed with 1 GB credit at a 1% weekly percentage")
	}

	// A higher percentage accrues faster as well.
	params.WeeklyPercent = 10 // W = 10 GB.
	credit, ok = place.EvictionCreditFrom(nil, 0, epoch, budget, epoch.Add(7*24*time.Hour), params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("credit at 10%% for one week = %d, ok %v; want 10 GB", credit, ok)
	}
	in.Credit = credit
	in.Candidate.Size = 10_000_000_000
	if got := place.MayEvict(in); !got.Allow {
		t.Fatalf("10 GB batch with 10 GB credit at 10%%: %+v, want allow", got)
	}
}
func TestEvictionWindowBoundaries(t *testing.T) {
	now := time.Unix(testEvictionNow, 0)
	window := place.DefaultEvictionWindow
	entries := []place.EvictionRecord{
		{Time: now.Add(-window), Bytes: 1},               // exactly on the boundary: excluded
		{Time: now.Add(-window + time.Second), Bytes: 2}, // just inside: included
		{Time: now.Add(time.Hour), Bytes: 4},             // future: counted at now
	}
	used, ok := place.EvictedBytesInWindow(entries, now, window)
	if !ok || used != 6 {
		t.Fatalf("used = %d, ok %v; want 6, true", used, ok)
	}
	if _, ok := place.EvictedBytesInWindow([]place.EvictionRecord{{Time: now, Bytes: -1}}, now, window); ok {
		t.Fatal("negative eviction bytes reported usable")
	}

	in := testEvictionInput()
	in.Evictions = nil
	in.EvictedLast7Days = -1
	requireEvictionRefusal(t, place.MayEvict(in), place.ReasonWeeklyLimitReached)
}
func TestEvictionPropertyOrdinaryWindowNeverExceedsAllowance(t *testing.T) {
	rng := rand.New(rand.NewSource(59))
	params := place.DefaultEvictionParams()
	budget := testEvictionBudget
	allowance := place.EvictionWeeklyAllowance(budget, params)
	start := time.Unix(testEvictionNow, 0)
	epoch := start.Add(-30 * 24 * time.Hour)
	history := make([]place.EvictionRecord, 0, 64)

	for step := 0; step < 500; step++ {
		now := start.Add(time.Duration(step) * 6 * time.Hour)
		used, ok := place.EvictedBytesInWindow(history, now, params.Window)
		if !ok {
			t.Fatalf("step %d: unusable generated history", step)
		}
		if used > allowance {
			t.Fatalf("step %d: %d bytes in the window exceed the %d allowance", step, used, allowance)
		}
		size := rng.Int63n(allowance) + 1
		credit, creditOK := place.EvictionCreditFrom(history, 0, epoch, budget, now, params)
		if !creditOK {
			t.Fatalf("step %d: generated ledger has no usable credit", step)
		}
		in := place.EvictionInput{
			Candidate:           testEvictionCandidate(1, size, 1),
			SpaceNeeded:         true,
			CandidateIsWorst:    true,
			ReplacementVerified: true,
			VerifiedHolders:     audit.NewVerifiedHolderCountForTest(5),
			Evictions:           history,
			Credit:              credit,
			HasCredit:           true,
			Budget:              budget,
			Now:                 now,
			Params:              params,
		}
		decision := place.MayEvict(in)
		if !decision.Allow {
			continue
		}
		if used > allowance-size {
			t.Fatalf("step %d: gate allowed %d bytes with %d already used (allowance %d)", step, size, used, allowance)
		}
		history = append(history, place.EvictionRecord{Time: now, Bytes: size})
		after, ok := place.EvictedBytesInWindow(history, now, params.Window)
		if !ok || after > allowance {
			t.Fatalf("step %d: window after allow = %d, ok %v; allowance %d", step, after, ok, allowance)
		}
	}
}
func TestEvictionPropertyLargeBatchIsAloneAndWithinCreditCap(t *testing.T) {
	rng := rand.New(rand.NewSource(59))
	params := place.DefaultEvictionParams()
	budget := int64(100_000_000_000) // W = 5 GB, K = 20 GB.
	allowance := place.EvictionWeeklyAllowance(budget, params)
	cap := place.EvictionCreditCap(budget, params)
	epoch := time.Unix(testEvictionNow, 0).Add(-30 * 24 * time.Hour)
	start := time.Unix(testEvictionNow, 0)
	history := make([]place.EvictionRecord, 0, 64)

	for step := 0; step < 500; step++ {
		now := start.Add(time.Duration(step) * 6 * time.Hour)
		used, ok := place.EvictedBytesInWindow(history, now, params.Window)
		if !ok {
			t.Fatalf("step %d: unusable generated history", step)
		}
		credit, ok := place.EvictionCreditFrom(history, 0, epoch, budget, now, params)
		if !ok {
			t.Fatalf("step %d: generated ledger has no usable credit", step)
		}
		size := rng.Int63n(12_000_000_000) + 1
		in := place.EvictionInput{
			Candidate:           testEvictionCandidate(1, size, 1),
			SpaceNeeded:         true,
			CandidateIsWorst:    true,
			ReplacementVerified: true,
			VerifiedHolders:     audit.NewVerifiedHolderCountForTest(5),
			Evictions:           history,
			Credit:              credit,
			HasCredit:           true,
			Budget:              budget,
			Now:                 now,
			Params:              params,
		}
		decision := place.MayEvict(in)
		if decision.Allow {
			if size > allowance {
				if used != 0 {
					t.Fatalf("step %d: large batch allowed with %d bytes in the window", step, used)
				}
				if credit < size {
					t.Fatalf("step %d: large batch %d allowed with credit %d", step, size, credit)
				}
			}
			history = append(history, place.EvictionRecord{Time: now, Bytes: size})
		}

		// The approved limit: ordinary windows stay within W; a window that
		// exceeds W contains exactly one large batch and never exceeds K.
		windowBytes, ok := place.EvictedBytesInWindow(history, now, params.Window)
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
