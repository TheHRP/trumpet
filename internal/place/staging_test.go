package place

import (
	"math/rand"
	"testing"
)

const stagingTestGB = int64(1_000_000_000)

func TestStagingWorkedStagingExample(t *testing.T) {
	// ARCHITECTURE.md question 10a: B=30 GB, R=3 GB, X=20 GB, D=8 GB.
	plan := CheckStaging(StagingInput{
		Budget:  30 * stagingTestGB,
		Reserve: 3 * stagingTestGB,
		X:       20 * stagingTestGB,
		Size:    8 * stagingTestGB,
	})

	if !plan.Valid || plan.Action != StagingEvict {
		t.Fatalf("action = %v, valid = %v; want stage-and-evict", plan.Action, plan.Valid)
	}
	if plan.F != 7*stagingTestGB || plan.H != 10*stagingTestGB {
		t.Fatalf("F = %d, H = %d; want 7 GB and 10 GB", plan.F, plan.H)
	}
	if plan.OrdinaryBytes != 7*stagingTestGB {
		t.Fatalf("ordinary bytes = %d, want 7 GB", plan.OrdinaryBytes)
	}
	if plan.ReserveBytes != 1*stagingTestGB {
		t.Fatalf("reserve bytes = %d, want 1 GB", plan.ReserveBytes)
	}
	if plan.VictimBytes != 1*stagingTestGB {
		t.Fatalf("required victim bytes = %d, want 1 GB", plan.VictimBytes)
	}
	if plan.PeakBytes != 28*stagingTestGB || !plan.PeakWithinBudget {
		t.Fatalf("peak = %d, within budget = %v; want 28 GB and true", plan.PeakBytes, plan.PeakWithinBudget)
	}
	if !plan.VictimBatchSufficient(4 * stagingTestGB) {
		t.Fatal("4 GB victim should be sufficient")
	}
	if plan.VictimBatchSufficient(1*stagingTestGB - 1) {
		t.Fatal("one byte less than s-F must be refused")
	}

	// Afterwards X=24 GB and H=6 GB, so the reserve is free again.
	after := plan.HeadroomAfterVictim(4 * stagingTestGB)
	if after != 6*stagingTestGB || after < plan.R {
		t.Fatalf("headroom after batch = %d, want 6 GB and at least R", after)
	}
}

func TestStagingWorkedFullClientRefusal(t *testing.T) {
	// ARCHITECTURE.md question 10a: B=10 GB, R=1 GB, X=9 GB, D=3 GB.
	plan := CheckStaging(10*stagingTestGB, 1*stagingTestGB, 9*stagingTestGB, 3*stagingTestGB)

	if !plan.Valid || plan.Action != StagingRefused {
		t.Fatalf("action = %v, valid = %v; want refusal", plan.Action, plan.Valid)
	}
	if plan.S != 3*stagingTestGB || plan.H != 1*stagingTestGB ||
		plan.F != 0 || plan.R != 1*stagingTestGB {
		t.Fatalf("s,H,F,R = %d,%d,%d,%d; want 3 GB,1 GB,0,1 GB",
			plan.S, plan.H, plan.F, plan.R)
	}
	if plan.Shortfall != 2*stagingTestGB {
		t.Fatalf("shortfall = %d, want 2 GB", plan.Shortfall)
	}
	if plan.OrdinaryBytes != 0 || plan.ReserveBytes != 0 || plan.VictimBytes != 0 {
		t.Fatalf("refusal allocated staging/victim bytes: %+v", plan)
	}
	if plan.OK || plan.Allowed || plan.CanStage || plan.Fits {
		t.Fatal("refusal must not permit a download or eviction")
	}
	if plan.VictimBatchSufficient(100 * stagingTestGB) {
		t.Fatal("a refused plan has no sufficient victim batch")
	}
}

func TestStagingBoundaries(t *testing.T) {
	// B=100, R=10, X=50 gives F=40 and H=50.
	const (
		budget  = int64(100)
		reserve = int64(10)
		charged = int64(50)
	)

	atF := CheckStaging(budget, reserve, charged, 40)
	if atF.Action != StagingOrdinary || atF.VictimBytes != 0 ||
		atF.OrdinaryBytes != 40 || atF.ReserveBytes != 0 {
		t.Fatalf("s=F: %+v; want ordinary 40 bytes, no reserve, no eviction", atF)
	}

	atH := CheckStaging(budget, reserve, charged, 50)
	if atH.Action != StagingEvict {
		t.Fatalf("s=H action = %v, want stage-and-evict", atH.Action)
	}
	if atH.OrdinaryBytes != 40 || atH.ReserveBytes != 10 || atH.VictimBytes != 10 {
		t.Fatalf("s=H: ordinary=%d reserve=%d victim=%d; want 40,10,10",
			atH.OrdinaryBytes, atH.ReserveBytes, atH.VictimBytes)
	}
	if atH.PeakBytes != budget || !atH.PeakWithinBudget {
		t.Fatalf("s=H peak = %d, within = %v; want exactly B", atH.PeakBytes, atH.PeakWithinBudget)
	}
	if !atH.VictimBatchSufficient(10) || atH.VictimBatchSufficient(9) {
		t.Fatal("s=H victim batch must be exactly s-F or larger")
	}

	overH := CheckStaging(budget, reserve, charged, 51)
	if overH.Action != StagingRefused || overH.Shortfall != 1 {
		t.Fatalf("s=H+1: action=%v shortfall=%d; want refusal with shortfall 1",
			overH.Action, overH.Shortfall)
	}
	if overH.PeakBytes <= overH.B || overH.PeakWithinBudget {
		t.Fatalf("s=H+1 peak = %d, B = %d; want peak over budget", overH.PeakBytes, overH.B)
	}
}

func TestStagingNegativeFreeAfterRescueBorrowing(t *testing.T) {
	// B=100, R=10, X=95 leaves F=-5 and H=5. A 4-byte replacement fits,
	// but the victim batch must also restore the borrowed reserve.
	plan := CheckStaging(100, 10, 95, 4)
	if plan.Action != StagingEvict {
		t.Fatalf("action = %v, want stage-and-evict", plan.Action)
	}
	if plan.F != -5 || plan.H != 5 {
		t.Fatalf("F = %d, H = %d; want -5 and 5", plan.F, plan.H)
	}
	if plan.OrdinaryBytes != 0 || plan.ReserveBytes != 4 {
		t.Fatalf("ordinary = %d, reserve = %d; want 0 and 4", plan.OrdinaryBytes, plan.ReserveBytes)
	}
	if plan.VictimBytes != 9 {
		t.Fatalf("victim bytes = %d, want s-F = 9", plan.VictimBytes)
	}
	if plan.PeakBytes != 99 || !plan.PeakWithinBudget {
		t.Fatalf("peak = %d, within = %v; want 99 and true", plan.PeakBytes, plan.PeakWithinBudget)
	}

	// v=s-F=9 is sufficient; 8 bytes is not. The accepted batch restores
	// H >= R: 5 + 9 - 4 = 10.
	if !plan.VictimBatchSufficient(9) {
		t.Fatal("v=s-F must be accepted")
	}
	if plan.VictimBatchSufficient(8) {
		t.Fatal("v=s-F-1 must be refused")
	}
	if got := plan.HeadroomAfterVictim(9); got != 10 || got < plan.R {
		t.Fatalf("headroom after batch = %d, want 10", got)
	}
	if plan.RestoresReserve(8) {
		t.Fatal("8-byte batch must leave the reserve unrestored")
	}
}

func TestStagingVictimBatchRestoresReserve(t *testing.T) {
	// This checks the second form of the victim rule directly:
	// v >= s-F, then H+v-s >= R.
	plan := CheckStaging(30, 3, 20, 8)
	if got := plan.HeadroomAfterVictim(1); got != plan.R {
		t.Fatalf("headroom after minimum batch = %d, want R = %d", got, plan.R)
	}
	if !VictimBatchSufficient(1, 8, plan.F, plan.H, plan.R) {
		t.Fatal("minimum batch with explicit H and R must pass")
	}
	if VictimBatchSufficient(0, 8, plan.F, plan.H, plan.R) {
		t.Fatal("one byte less with explicit H and R must fail")
	}
	if !VictimBatchSufficient(9, 8, plan.F, plan.H, plan.R) {
		t.Fatal("a larger batch must also restore the reserve")
	}
}

func TestStagingUsesFillFreeNowNotUnusedFillCapacity(t *testing.T) {
	// Fill reports S=9 GB and 6 GB unused by its wanted set, but those
	// bytes are occupied by the held 9 GB dataset. FreeNow is the only
	// actual ordinary free space, so X=9 GB and staging must refuse.
	fill := FillResult{
		Budget:    10 * stagingTestGB,
		Reserve:   1 * stagingTestGB,
		FillSpace: 9 * stagingTestGB,
		S:         9 * stagingTestGB,
		FreeNow:   0,
	}
	plan := StagingFromFill(fill, 3*stagingTestGB)

	if plan.X != 9*stagingTestGB || plan.F != 0 || plan.H != 1*stagingTestGB {
		t.Fatalf("X,F,H = %d,%d,%d; want 9 GB,0,1 GB", plan.X, plan.F, plan.H)
	}
	if plan.Action != StagingRefused || plan.Shortfall != 2*stagingTestGB {
		t.Fatalf("action=%v shortfall=%d; want refusal 2 GB short", plan.Action, plan.Shortfall)
	}

	// The same plan arrives through the convenient argument forms.
	for name, got := range map[string]StagingPlan{
		"struct":     CheckStaging(StagingInput{B: 10 * stagingTestGB, R: 1 * stagingTestGB, X: 9 * stagingTestGB, S: 3 * stagingTestGB}),
		"positional": CheckStaging(10*stagingTestGB, 1*stagingTestGB, 9*stagingTestGB, 3*stagingTestGB),
		"fill":       CheckStaging(fill, 3*stagingTestGB),
		"fill first": CheckStagingFromFill(fill, 3*stagingTestGB),
		"size first": CheckStagingFromFill(3*stagingTestGB, fill),
	} {
		if got.Action != StagingRefused || got.Shortfall != 2*stagingTestGB {
			t.Errorf("%s form: action=%v shortfall=%d", name, got.Action, got.Shortfall)
		}
	}
}

func TestStagingRejectsNegativeInputs(t *testing.T) {
	cases := []StagingInput{
		{Budget: -1, Reserve: 0, X: 0, Size: 1},
		{Budget: 10, Reserve: -1, X: 0, Size: 1},
		{Budget: 10, Reserve: 1, X: -1, Size: 1},
		{Budget: 10, Reserve: 1, X: 0, Size: -1},
	}
	for _, in := range cases {
		plan := CheckStaging(in)
		if plan.Valid || plan.Action != StagingRefused || plan.OK {
			t.Errorf("CheckStaging(%+v) = %+v; want invalid refusal", in, plan)
		}
	}
}

func TestStagingPropertyAcceptedPlansFitAndRestoreReserve(t *testing.T) {
	rng := rand.New(rand.NewSource(88))
	for i := 0; i < 20_000; i++ {
		budget := rng.Int63n(1_000_000_000)
		reserve := rng.Int63n(budget + 1)
		charged := rng.Int63n(budget + 1)
		size := rng.Int63n(budget + 1)

		plan := CheckStaging(budget, reserve, charged, size)
		if !plan.Valid {
			t.Fatalf("iteration %d: valid plan refused for nonnegative inputs", i)
		}
		if plan.Action != StagingRefused && size > plan.H {
			t.Fatalf("iteration %d: accepted staging with s=%d > H=%d", i, size, plan.H)
		}
		if plan.Action == StagingEvict {
			if charged+size > budget {
				t.Fatalf("iteration %d: peak X+s=%d exceeds B=%d", i, charged+size, budget)
			}
			if size <= plan.F || size > plan.H {
				t.Fatalf("iteration %d: stage-and-evict outside F<s<=H: F=%d s=%d H=%d", i, plan.F, size, plan.H)
			}
			if plan.VictimBytes != size-plan.F {
				t.Fatalf("iteration %d: victim bytes=%d, want %d", i, plan.VictimBytes, size-plan.F)
			}
			if plan.OrdinaryBytes+plan.ReserveBytes != size {
				t.Fatalf("iteration %d: staged split %d+%d != s=%d", i, plan.OrdinaryBytes, plan.ReserveBytes, size)
			}
		}

		required := RequiredVictimBytes(size, plan.F)
		victims := []int64{0, required, rng.Int63n(budget + 1)}
		if required > 0 {
			victims = append(victims, required-1)
		}
		for _, victim := range victims {
			accepted := plan.VictimBatchSufficient(victim)
			if accepted {
				if plan.Action != StagingEvict {
					t.Fatalf("iteration %d: victim batch accepted for action %v", i, plan.Action)
				}
				if victim < size-plan.F {
					t.Fatalf("iteration %d: accepted victim=%d < s-F=%d", i, victim, size-plan.F)
				}
				if after := plan.H + victim - size; after < plan.R {
					t.Fatalf("iteration %d: accepted victim=%d leaves H=%d < R=%d", i, victim, after, plan.R)
				}
			}
			if plan.Action == StagingEvict {
				want := victim >= required
				if accepted != want {
					t.Fatalf("iteration %d: victim=%d accepted=%v, want %v", i, victim, accepted, want)
				}
			}
		}
	}
}
