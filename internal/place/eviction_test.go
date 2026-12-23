package place

import (
	"math"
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

func TestEvictionCreditRejectsFutureEntries(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 0)
	params := DefaultEvictionParams()
	budget := int64(200_000_000_000)

	// Question 9 replays at each entry's own timestamp. A future entry
	// leaves last past the query time, so the replay is not usable.
	future := []EvictionRecord{{Time: epoch.Add(100 * 24 * time.Hour), Bytes: 1_000_000_000}}
	if _, ok := EvictionCreditFrom(future, 0, epoch, budget, epoch.Add(10*24*time.Hour), params); ok {
		t.Fatal("future-dated ledger entry reported usable credit")
	}

	// An out-of-order future entry is still replayed at its own time; the
	// final query-time check fails when last is in the future.
	entries := []EvictionRecord{
		{Time: epoch.Add(10 * 24 * time.Hour), Bytes: 1_000_000_000},
		{Time: epoch.Add(5 * 24 * time.Hour), Bytes: 1_000_000_000},
	}
	if _, ok := EvictionCreditFrom(entries, 0, epoch, budget, epoch.Add(4*24*time.Hour), params); ok {
		t.Fatal("future entries reported usable credit with last past now")
	}

	// A future entry followed by an earlier one must not move last back
	// and hide the future entry.
	entries = []EvictionRecord{
		{Time: epoch.Add(40 * 24 * time.Hour), Bytes: 1_000_000_000},
		{Time: epoch.Add(29 * 24 * time.Hour), Bytes: 0},
	}
	if _, ok := EvictionCreditFrom(entries, 0, epoch, budget, epoch.Add(30*24*time.Hour), params); ok {
		t.Fatal("future entry followed by an earlier entry reported usable credit")
	}
}

func TestPlanEvictionRejectsNonFiniteScores(t *testing.T) {
	for _, score := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		waiting := []EvictionCandidate{testEvictionCandidate(1, 1, score)}
		held := []EvictionCandidate{testEvictionCandidate(2, 1, 5)}
		if pair := NextEviction(waiting, held); pair.OK {
			t.Fatalf("waiting score %v produced pair %+v", score, pair)
		}
		waiting = []EvictionCandidate{testEvictionCandidate(1, 1, 1)}
		held = []EvictionCandidate{testEvictionCandidate(2, 1, score)}
		if pair := NextEviction(waiting, held); pair.OK {
			t.Fatalf("held score %v produced pair %+v", score, pair)
		}
	}
}

func TestPlanEvictionSkipsNonPositiveSizes(t *testing.T) {
	client := fixedClient()
	waiting := []index.Dataset{
		fillTestRow(fillTestID(10), 100, "books", 1_000_000, index.StatusListed),
	}
	held := []index.Dataset{
		fillTestRow(fillTestID(1), 0, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(2), 100, "books", 1, index.StatusListed),
	}
	pair := PlanEviction(client, waiting, held)
	if !pair.OK {
		t.Fatal("zero-size held row blocked a positive victim")
	}
	if pair.Candidate.ID != testEvictionID(2) {
		t.Fatalf("candidate = %x, want positive-size dataset 2", pair.Candidate.ID)
	}
	if pair := PlanEviction(client, waiting, held[:1]); pair.OK {
		t.Fatal("zero-size-only held list produced a pair")
	}
}

func TestNextEvictionRejectsInvalidCandidateFacts(t *testing.T) {
	valid := testEvictionCandidate(2, 1, 5)
	for _, bad := range []EvictionCandidate{
		testEvictionCandidate(1, 0, 1),
		testEvictionCandidate(1, -1, 1),
	} {
		if pair := NextEviction([]EvictionCandidate{bad}, []EvictionCandidate{valid}); pair.OK {
			t.Fatalf("zero/negative replacement size %d produced a pair", bad.Size)
		}
		if pair := NextEviction([]EvictionCandidate{valid}, []EvictionCandidate{bad}); pair.OK {
			t.Fatalf("zero/negative victim size %d produced a pair", bad.Size)
		}
	}

	same := testEvictionCandidate(2, 1, 1)
	if pair := NextEviction([]EvictionCandidate{same}, []EvictionCandidate{valid}); pair.OK {
		t.Fatal("a dataset was planned as its own replacement")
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

func TestEvictionCreditEpochBoundary(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 0)
	params := DefaultEvictionParams()
	budget := int64(200_000_000_000)
	old := EvictionRecord{Time: epoch.Add(-24 * time.Hour), Bytes: 1_000_000_000}
	postA := EvictionRecord{Time: epoch.Add(24 * time.Hour), Bytes: 1_000_000_000}
	postB := EvictionRecord{Time: epoch.Add(48 * time.Hour), Bytes: 1_000_000_000}
	entries := []EvictionRecord{old, postA, postB}
	now := epoch.Add(4 * 24 * time.Hour)

	// Position 1 says the old entry is outside the epoch, so it is
	// skipped and only A and B are replayed.
	got, ok := EvictionCreditFrom(entries, 1, epoch, budget, now, params)
	if !ok {
		t.Fatal("exact epoch suffix was not replayed")
	}
	want, ok := EvictionCreditFrom([]EvictionRecord{postA, postB}, 0, epoch, budget, now, params)
	if !ok || got != want {
		t.Fatalf("suffix credit = %d, ok %v; want %d, true", got, ok, want)
	}
	// Position 0 would replay the old entry as part of the epoch and its
	// negative balance would stop eviction.
	if _, ok := EvictionCreditFrom(entries, 0, epoch, budget, now, params); ok {
		t.Fatal("old entry replayed as post-epoch did not fail")
	}

	// A post-epoch eviction whose clock rolled back before the epoch is
	// first in the slice. The exact position can replay it, and its
	// negative balance stops eviction; position 1 skips it.
	rollback := []EvictionRecord{{Time: epoch.Add(-24 * time.Hour), Bytes: 10_000_000_000}}
	if _, ok := EvictionCreditFrom(rollback, 1, epoch, budget, epoch.Add(7*24*time.Hour), params); !ok {
		t.Fatal("position 1 did not skip the pre-epoch entry")
	}
	if _, ok := EvictionCreditFrom(rollback, 0, epoch, budget, epoch.Add(7*24*time.Hour), params); ok {
		t.Fatal("rolled-back first eviction replayed by position did not fail")
	}
}

func TestEvictionCreditRejectsOutOfRangeTimes(t *testing.T) {
	params := DefaultEvictionParams()
	epoch := time.Unix(testEvictionNow, 0)
	bad := time.Unix(math.MaxInt64, 0)

	if _, ok := EvictionCreditFrom(nil, 0, bad, 200_000_000_000, epoch, params); ok {
		t.Fatal("out-of-range epoch reported usable")
	}
	if _, ok := EvictionCreditFrom(nil, 0, epoch, 200_000_000_000, bad, params); ok {
		t.Fatal("out-of-range query time reported usable")
	}
	entries := []EvictionRecord{{Time: bad, Bytes: 1}}
	if _, ok := EvictionCreditFrom(entries, 0, epoch, 200_000_000_000, epoch.Add(time.Hour), params); ok {
		t.Fatal("out-of-range entry reported usable")
	}
	if _, ok := EvictedBytesInWindow(nil, bad, 7*24*time.Hour); ok {
		t.Fatal("out-of-range window query time reported usable")
	}
	if _, ok := EvictedBytesInWindow(entries, epoch, 7*24*time.Hour); ok {
		t.Fatal("out-of-range window entry reported usable")
	}
}

func TestEvictionCreditRejectsSubSecondEpoch(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 900_000_000)
	if _, ok := EvictionCreditFrom(nil, 0, epoch, 10_000_000_000, epoch.Add(time.Second), DefaultEvictionParams()); ok {
		t.Fatal("sub-second epoch created credit")
	}
	if _, ok := EvictionCreditFrom(nil, 0, epoch, 10_000_000_000, epoch.Add(time.Second), DefaultEvictionParams()); ok {
		t.Fatal("sub-second epoch created credit through the exact form")
	}
}

func TestEvictionCreditReplay(t *testing.T) {
	epoch := time.Unix(testEvictionNow, 0)
	params := DefaultEvictionParams()
	budget := int64(200_000_000_000) // W = 10 GB, K = 20 GB.

	credit, ok := EvictionCreditFrom(nil, 0, epoch, budget, epoch.Add(7*24*time.Hour), params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("one week credit = %d, ok %v; want 10 GB", credit, ok)
	}

	entries := []EvictionRecord{{Time: epoch.Add(7 * 24 * time.Hour), Bytes: 4_000_000_000}}
	credit, ok = EvictionCreditFrom(entries, 0, epoch, budget, epoch.Add(14*24*time.Hour), params)
	if !ok || credit != 16_000_000_000 {
		t.Fatalf("credit after a 4 GB eviction and another week = %d, ok %v; want 16 GB", credit, ok)
	}

	credit, ok = EvictionCreditFrom(entries, 0, epoch, budget, epoch.Add(21*24*time.Hour), params)
	if !ok || credit != 20_000_000_000 {
		t.Fatalf("credit after two more weeks = %d, ok %v; want the 20 GB cap", credit, ok)
	}

	// Spending more than the balance makes the state untrustworthy.
	bad := []EvictionRecord{{Time: epoch.Add(time.Hour), Bytes: 20_000_000_000}}
	if _, ok := EvictionCreditFrom(bad, 0, epoch, budget, epoch.Add(8*24*time.Hour), params); ok {
		t.Fatal("negative credit replay reported usable")
	}

	// Clock corrections can make timestamps decrease. Small entries keep
	// the replay usable, with the negative elapsed time reducing credit.
	outOfOrder := []EvictionRecord{
		{Time: epoch.Add(48 * time.Hour), Bytes: 1},
		{Time: epoch.Add(24 * time.Hour), Bytes: 1},
	}
	now := epoch.Add(72 * time.Hour)
	base, ok := EvictionCreditFrom(nil, 0, epoch, budget, now, params)
	if !ok {
		t.Fatal("base replay failed")
	}
	credit, ok = EvictionCreditFrom(outOfOrder, 0, epoch, budget, now, params)
	if !ok || credit != base-2 {
		t.Fatalf("out-of-order credit = %d, ok %v; want %d, true", credit, ok, base-2)
	}

	// The same order with 1 GB entries drives the balance below zero, so
	// the approved replay makes the ledger untrustworthy.
	outOfOrder[0].Bytes = 1_000_000_000
	outOfOrder[1].Bytes = 1_000_000_000
	if _, ok := EvictionCreditFrom(outOfOrder, 0, epoch, budget, now, params); ok {
		t.Fatal("out-of-order entries with a negative balance reported usable")
	}

	// Entries at or before the epoch do not belong to it.
	before := []EvictionRecord{{Time: epoch, Bytes: 1_000_000_000}}
	credit, ok = EvictionCreditFrom(before, 1, epoch, budget, epoch.Add(7*24*time.Hour), params)
	if !ok || credit != 10_000_000_000 {
		t.Fatalf("credit with a pre-epoch entry = %d, ok %v; want 10 GB", credit, ok)
	}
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
	if strings.Contains(string(ReasonTooFewVerifiedHolders), "this week") {
		t.Errorf("holder reason %q ties the final check to a week", ReasonTooFewVerifiedHolders)
	}
}

func TestEvictionMulDivMatchesBigInt(t *testing.T) {
	rng := rand.New(rand.NewSource(59))
	for i := 0; i < 2000; i++ {
		a := rng.Int63()
		b := rng.Int63()
		d := rng.Int63n(1_000_000_000) + 1
		product := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
		quotient := new(big.Int).Quo(product, big.NewInt(d))
		wantFloor := quotient.Int64()
		if !quotient.IsInt64() {
			wantFloor = 1<<63 - 1
		}
		if got := mulDiv64(a, b, d); got != wantFloor {
			t.Fatalf("mulDiv64(%d, %d, %d) = %d, want %d", a, b, d, got, wantFloor)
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
