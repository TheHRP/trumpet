package place

import "math"

// StagingAction is the question-10a answer for one replacement. Its zero
// value refuses staging, so an uninitialised plan cannot start an eviction.
type StagingAction uint8

const (
	// StagingRefused means s > H: download nothing and evict nothing.
	StagingRefused StagingAction = iota
	// StagingOrdinary means s <= F: use ordinary free space, no eviction.
	StagingOrdinary
	// StagingEvict means F < s <= H: stage in ordinary free space and the
	// reserve, then evict after the replacement is fully downloaded and
	// verified.
	StagingEvict
)

// Short names for the three answers.
const (
	StagingRefusal       = StagingRefused
	RefuseStaging        = StagingRefused
	StagingOrdinaryFetch = StagingOrdinary
	StagingFetch         = StagingOrdinary
	StagingNoEviction    = StagingOrdinary
	OrdinaryFetch        = StagingOrdinary
	StagingEviction      = StagingEvict
	StagingStageAndEvict = StagingEvict
	StagingStage         = StagingEvict
	StageAndEvict        = StagingEvict
	StageEvict           = StagingEvict
	Evict                = StagingEvict
	NoEviction           = StagingOrdinary
	Ordinary             = StagingOrdinary
	Fetch                = StagingOrdinary
	StagingRefuse        = StagingRefused
	Refuse               = StagingRefused
	Refused              = StagingRefused
)

// StagingMode, StagingKind and ReserveStagingAction are aliases for
// StagingAction.
type StagingMode = StagingAction
type StagingKind = StagingAction
type ReserveStagingAction = StagingAction

// StagingInput is the reserve-staging check's whole input.
//
// B is the feed's budget, R the reserve inside it, X every non-reserve byte
// charged to the feed or reserved for another planned download, and S the
// replacement's logical size. X is measured before this replacement's own
// staging reservation; D's new reservation is the S being tested and must
// not also be subtracted from X. The B, R and S fields are aliases for
// Budget, Reserve and Size, matching question 10a's notation.
type StagingInput struct {
	Budget  int64
	Reserve int64
	X       int64
	Size    int64

	// Aliases for the same four quantities.
	B                  int64
	R                  int64
	S                  int64
	BudgetBytes        int64
	ReserveBytes       int64
	Charged            int64
	Charge             int64
	ChargedBytes       int64
	NonReserve         int64
	NonReserveBytes    int64
	NonReserveCharge   int64
	Actual             int64
	ActualCharge       int64
	ReplacementSize    int64
	ReplacementBytes   int64
	LogicalSize        int64
	ReplacementLogical int64
}

// StagingRequest, ReserveStagingInput, ReserveStagingRequest and
// StagingParams are aliases for StagingInput.
type StagingRequest = StagingInput
type ReserveStagingInput = StagingInput
type ReserveStagingRequest = StagingInput
type StagingParams = StagingInput
type StageInput = StagingInput
type EvictionStagingInput = StagingInput

// StagingPlan is one replacement's staging decision and the arithmetic
// behind it. F and H always mean question 10a's actual free space and actual
// free headroom; fill's unused capacity is never used here.
//
// For StagingEvict, OrdinaryBytes and ReserveBytes are the two parts of the
// replacement's staged bytes, VictimBytes is the minimum logical victim sum,
// and PeakBytes is the temporary peak X+S, which never exceeds B. For
// StagingOrdinary the replacement fits ordinary free space, so ReserveBytes
// and VictimBytes are zero. For StagingRefused nothing is downloaded or
// evicted, and Shortfall is S-H.
type StagingPlan struct {
	// Valid is false when an input was negative. Invalid plans are refused
	// and must not start a download or eviction.
	Valid    bool
	Action   StagingAction
	Kind     StagingAction
	Decision StagingAction
	Mode     StagingAction

	B int64
	R int64
	X int64
	S int64
	F int64
	H int64

	Budget      int64
	Reserve     int64
	Charged     int64
	Size        int64
	LogicalSize int64

	Ordinary          int64
	OrdinaryBytes     int64
	OrdinaryFree      int64
	OrdinaryFreeBytes int64
	FromOrdinary      int64
	ReserveBytes      int64
	ReserveNeeded     int64
	ReserveRequired   int64
	FromReserve       int64

	Victim              int64
	VictimBytes         int64
	VictimRequired      int64
	RequiredVictim      int64
	RequiredVictimBytes int64
	VictimNeeded        int64
	NeededVictim        int64
	NeededVictimBytes   int64

	PeakBytes        int64
	Peak             int64
	PeakUse          int64
	TemporaryPeak    int64
	Shortfall        int64
	Missing          int64
	PeakWithinBudget bool

	// NoEviction and its aliases report the ordinary free-space answer.
	NoEviction       bool
	Fetch            bool
	OrdinaryFetch    bool
	NoEvictionNeeded bool

	// Eviction, Evict, Stage and their aliases report stage-and-evict.
	Eviction         bool
	Evict            bool
	Stage            bool
	StageAndEvict    bool
	NeedsEviction    bool
	EvictionNeeded   bool
	EvictionRequired bool
	CanStage         bool

	// Refused and Refuse report the no-download/no-eviction answer. OK and
	// Allowed are true for the two answers that may start a download.
	Refused bool
	Refuse  bool
	OK      bool
	Allowed bool
	Fits    bool
}

// StagingDecision, StagingResult, ReserveStagingPlan, ReserveStagingResult,
// StagingOutcome and StagePlan are aliases for StagingPlan.
type StagingDecision = StagingPlan
type StagingResult = StagingPlan
type ReserveStagingPlan = StagingPlan
type ReserveStagingResult = StagingPlan
type StagingOutcome = StagingPlan
type StagingAnswer = StagingPlan
type StagingVerdict = StagingPlan
type StagePlan = StagingPlan

// CheckStaging applies ARCHITECTURE.md "Reserve staging: which free space
// may hold the replacement (TOOT-82)" to one replacement D.
//
// It is pure: no clock, I/O, network or global state. The caller supplies
// the budget B, reserve R, X (the actual non-reserve charge and other
// operations' reservations, measured before D's own staging reservation),
// and D's logical size s. It computes F = B - R - X and H = B - X.
//
// The three answers are:
//
//  1. s <= F: an ordinary free-space fetch, with no eviction;
//  2. F < s <= H: stage-and-evict, using min(s, max(0, F)) ordinary free
//     bytes and the rest from the reserve; the victim batch must free at
//     least s - F logical bytes, and the temporary peak is X + s <= B;
//  3. s > H: refuse staging, report s, H, F, R and the shortfall s - H, and
//     let the caller download nothing and evict nothing.
//
// Fill's unused capacity is not free space. Only F and H are staging
// headroom. Other operations' reservations are already in X, so they cannot
// be spent twice. The function does no downloading, piece verification,
// victim selection or eviction. It only checks the arithmetic.
//
// No victim may be erased before the replacement is fully downloaded and
// verified. This function does not enforce that order and does not touch a
// victim; the caller must download and verify D, recheck every eviction
// gate, and only then evict the planned victims.
//
// The usual call is CheckStaging(StagingInput{Budget: B, Reserve: R, X: X,
// Size: s}). For convenience it also accepts the four numbers as
// CheckStaging(B, R, X, s), or a FillResult and a size, in which case
// F = FreeNow and X = B - R - FreeNow.
func CheckStaging(args ...any) StagingPlan {
	in, ok := normalizeStagingInput(args)
	if !ok {
		return invalidStagingPlan(in)
	}
	return checkStaging(in)
}

// ReserveStaging is an alias for CheckStaging.
func ReserveStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// CheckReserveStaging is an alias for CheckStaging.
func CheckReserveStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// ReserveStagingCheck is an alias for CheckStaging.
func ReserveStagingCheck(args ...any) StagingPlan { return CheckStaging(args...) }

// StagingCheck is an alias for CheckStaging.
func StagingCheck(args ...any) StagingPlan { return CheckStaging(args...) }

// StageCheck is an alias for CheckStaging.
func StageCheck(args ...any) StagingPlan { return CheckStaging(args...) }

// CheckEvictionStaging is an alias for CheckStaging.
func CheckEvictionStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// EvictionStaging is an alias for CheckStaging.
func EvictionStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// PlanStaging is an alias for CheckStaging.
func PlanStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// DecideStaging is an alias for CheckStaging.
func DecideStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// PlanReserveStaging is an alias for CheckStaging.
func PlanReserveStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// StageReplacement is an alias for CheckStaging.
func StageReplacement(args ...any) StagingPlan { return CheckStaging(args...) }

// CanStageReplacement is an alias for CheckStaging.
func CanStageReplacement(args ...any) StagingPlan { return CheckStaging(args...) }

// ReplacementStaging is an alias for CheckStaging.
func ReplacementStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// CheckReplacementStaging is an alias for CheckStaging.
func CheckReplacementStaging(args ...any) StagingPlan { return CheckStaging(args...) }

// StagingForReplacement is an alias for CheckStaging.
func StagingForReplacement(args ...any) StagingPlan { return CheckStaging(args...) }

// StageForEviction is an alias for CheckStaging.
func StageForEviction(args ...any) StagingPlan { return CheckStaging(args...) }

// Stage is an alias for CheckStaging.
func Stage(args ...any) StagingPlan { return CheckStaging(args...) }

// Staging is an alias for CheckStaging.
func Staging(args ...any) StagingPlan { return CheckStaging(args...) }

// Check makes a staging plan from a StagingInput.
func (in StagingInput) Check() StagingPlan { return CheckStaging(in) }

// Plan makes a staging plan from a StagingInput.
func (in StagingInput) Plan() StagingPlan { return CheckStaging(in) }

// ReserveStaging makes a staging plan from a StagingInput.
func (in StagingInput) ReserveStaging() StagingPlan { return CheckStaging(in) }

func checkStaging(in StagingInput) StagingPlan {
	budget := stagingValue(in.Budget, in.B, in.BudgetBytes)
	reserve := stagingValue(in.Reserve, in.R, in.ReserveBytes)
	charged := stagingValue(in.X, in.Charged, in.Charge, in.ChargedBytes,
		in.NonReserve, in.NonReserveBytes, in.NonReserveCharge, in.Actual, in.ActualCharge)
	size := stagingValue(in.Size, in.S, in.ReplacementSize, in.ReplacementBytes,
		in.LogicalSize, in.ReplacementLogical)

	normalized := StagingInput{Budget: budget, Reserve: reserve, X: charged, Size: size}
	if budget < 0 || reserve < 0 || charged < 0 || size < 0 {
		return invalidStagingPlan(normalized)
	}

	free := stagingSub(stagingSub(budget, reserve), charged) // F = B - R - X
	headroom := stagingSub(budget, charged)                  // H = B - X

	plan := StagingPlan{
		Valid:       true,
		B:           budget,
		R:           reserve,
		X:           charged,
		S:           size,
		F:           free,
		H:           headroom,
		Budget:      budget,
		Reserve:     reserve,
		Charged:     charged,
		Size:        size,
		LogicalSize: size,
		PeakBytes:   stagingAdd(charged, size),
	}
	plan.Peak = plan.PeakBytes
	plan.PeakUse = plan.PeakBytes
	plan.TemporaryPeak = plan.PeakBytes

	switch {
	case size <= free:
		plan.Action = StagingOrdinary
		plan.OrdinaryBytes = stagingMin(size, stagingMax(0, free))
		plan.ReserveBytes = size - plan.OrdinaryBytes
		plan.VictimBytes = 0
	case size <= headroom:
		plan.Action = StagingEvict
		plan.OrdinaryBytes = stagingMin(size, stagingMax(0, free))
		plan.ReserveBytes = size - plan.OrdinaryBytes
		plan.VictimBytes = stagingSub(size, free)
	default:
		plan.Action = StagingRefused
		plan.Shortfall = stagingSub(size, headroom)
		plan.Missing = plan.Shortfall
	}

	plan.Ordinary = plan.OrdinaryBytes
	plan.OrdinaryFree = plan.OrdinaryBytes
	plan.OrdinaryFreeBytes = plan.OrdinaryBytes
	plan.FromOrdinary = plan.OrdinaryBytes
	plan.ReserveNeeded = plan.ReserveBytes
	plan.ReserveRequired = plan.ReserveBytes
	plan.FromReserve = plan.ReserveBytes
	plan.Victim = plan.VictimBytes
	plan.VictimRequired = plan.VictimBytes
	plan.RequiredVictim = plan.VictimBytes
	plan.RequiredVictimBytes = plan.VictimBytes
	plan.VictimNeeded = plan.VictimBytes
	plan.NeededVictim = plan.VictimBytes
	plan.NeededVictimBytes = plan.VictimBytes
	plan.Kind = plan.Action
	plan.Decision = plan.Action
	plan.Mode = plan.Action
	plan.setFlags()
	plan.PeakWithinBudget = plan.Action != StagingRefused && plan.PeakBytes <= budget
	return plan
}

func (p *StagingPlan) setFlags() {
	p.Refused = p.Action == StagingRefused
	p.Refuse = p.Refused
	p.OK = !p.Refused
	p.Allowed = p.OK
	p.Fits = p.Action != StagingRefused
	p.NoEviction = p.Action == StagingOrdinary
	p.Fetch = p.NoEviction
	p.OrdinaryFetch = p.NoEviction
	p.NoEvictionNeeded = p.NoEviction
	p.Eviction = p.Action == StagingEvict
	p.Evict = p.Eviction
	p.Stage = p.Eviction
	p.StageAndEvict = p.Eviction
	p.NeedsEviction = p.Eviction
	p.EvictionNeeded = p.Eviction
	p.EvictionRequired = p.Eviction
	p.CanStage = p.Eviction
}

func invalidStagingPlan(in StagingInput) StagingPlan {
	plan := StagingPlan{
		B:           in.Budget,
		R:           in.Reserve,
		X:           in.X,
		S:           in.Size,
		Budget:      in.Budget,
		Reserve:     in.Reserve,
		Charged:     in.X,
		Size:        in.Size,
		LogicalSize: in.Size,
		Action:      StagingRefused,
		Kind:        StagingRefused,
		Decision:    StagingRefused,
		Mode:        StagingRefused,
	}
	plan.setFlags()
	return plan
}

// StagingFromFill derives X from fill's FreeNow and applies the staging
// check. FreeNow is F, not H: X = B - R - FreeNow. Fill's S/FillSpace and
// unused wanted-set capacity are deliberately not consulted, because they
// can be occupied by held datasets awaiting eviction.
func StagingFromFill(plan FillResult, size int64) StagingPlan {
	budget := plan.Budget
	reserve := plan.Reserve
	charged := stagingSub(stagingSub(budget, reserve), plan.FreeNow)
	return CheckStaging(StagingInput{Budget: budget, Reserve: reserve, X: charged, Size: size})
}

// CheckStagingFromFill is an alias for StagingFromFill. It accepts
// (FillResult, s) or (s, FillResult).
func CheckStagingFromFill(args ...any) StagingPlan {
	var plan FillResult
	var size int64
	havePlan, haveSize := false, false
	for _, arg := range args {
		switch value := arg.(type) {
		case FillResult:
			plan, havePlan = value, true
		case *FillResult:
			if value != nil {
				plan, havePlan = *value, true
			}
		default:
			if n, ok := stagingInt64(arg); ok {
				size, haveSize = n, true
			}
		}
	}
	if !havePlan || !haveSize {
		return invalidStagingPlan(StagingInput{})
	}
	return StagingFromFill(plan, size)
}

// ReserveStagingFromFill is an alias for StagingFromFill.
func ReserveStagingFromFill(args ...any) StagingPlan {
	return CheckStagingFromFill(args...)
}

// RequiredVictimBytes is the minimum logical victim sum for staging a
// replacement of size bytes when F is actual free space outside the
// reserve: max(0, s-F). It is zero when the replacement already fits
// ordinary free space.
func RequiredVictimBytes(size, free int64) int64 {
	return stagingMax(0, stagingSub(size, free))
}

// VictimBytesNeeded is an alias for RequiredVictimBytes.
func VictimBytesNeeded(size, free int64) int64 { return RequiredVictimBytes(size, free) }

// VictimSpaceNeeded is an alias for RequiredVictimBytes.
func VictimSpaceNeeded(size, free int64) int64 { return RequiredVictimBytes(size, free) }

// VictimBatchSufficient reports whether a logical victim sum v is large
// enough for the staging arithmetic: v >= s - F, and, when H and R are
// supplied, H + v - s >= R so the batch restores the reserve after D
// becomes held. It does not select a victim and does not permit eviction;
// the caller must also have a StagingEvict plan and pass every eviction
// gate.
//
// The usual calls are VictimBatchSufficient(v, s, F),
// VictimBatchSufficient(v, s, F, H, R), or VictimBatchSufficient(v, plan).
// With a plan, the plan must be a valid stage-and-evict plan.
func VictimBatchSufficient(args ...any) bool {
	var plan *StagingPlan
	numbers := make([]int64, 0, len(args))
	for _, arg := range args {
		switch value := arg.(type) {
		case StagingPlan:
			planCopy := value
			plan = &planCopy
		case *StagingPlan:
			plan = value
		default:
			n, ok := stagingInt64(arg)
			if !ok {
				return false
			}
			numbers = append(numbers, n)
		}
	}

	if plan != nil {
		if len(numbers) != 1 || plan.Action != StagingEvict {
			return false
		}
		return victimBatchArithmetic(numbers[0], plan.S, plan.F, plan.H, plan.R)
	}
	if len(numbers) < 3 {
		return false
	}
	if len(numbers) >= 5 {
		return victimBatchArithmetic(numbers[0], numbers[1], numbers[2], numbers[3], numbers[4])
	}
	// H = F + R, so v >= s - F is exactly H + v - s >= R.
	return victimBatchArithmetic(numbers[0], numbers[1], numbers[2])
}

func victimBatchArithmetic(victim, size, free int64, headroomReserve ...int64) bool {
	if victim < 0 {
		return false
	}
	if victim < RequiredVictimBytes(size, free) {
		return false
	}
	if len(headroomReserve) >= 2 {
		after := stagingSub(stagingAdd(headroomReserve[0], victim), size)
		return after >= headroomReserve[1]
	}
	// H = F + R, so v >= s - F is exactly H + v - s >= R.
	return true
}

// VictimBatchOK is an alias for VictimBatchSufficient.
func VictimBatchOK(args ...any) bool { return VictimBatchSufficient(args...) }

// VictimBatchEnough is an alias for VictimBatchSufficient.
func VictimBatchEnough(args ...any) bool { return VictimBatchSufficient(args...) }

// CheckVictimBatch is an alias for VictimBatchSufficient.
func CheckVictimBatch(args ...any) bool { return VictimBatchSufficient(args...) }

// SufficientVictimBatch is an alias for VictimBatchSufficient.
func SufficientVictimBatch(args ...any) bool { return VictimBatchSufficient(args...) }

// VictimBatch is an alias for VictimBatchSufficient.
func VictimBatch(args ...any) bool { return VictimBatchSufficient(args...) }

// VictimBatchCovers is an alias for VictimBatchSufficient.
func VictimBatchCovers(args ...any) bool { return VictimBatchSufficient(args...) }

// VictimBatchForPlan is an alias for StagingPlan.VictimBatchSufficient.
func VictimBatchForPlan(plan StagingPlan, victim int64) bool {
	return plan.VictimBatchSufficient(victim)
}

// VictimBatchSufficient reports whether v is a sufficient victim batch for
// this plan. It is meaningful only for a stage-and-evict plan: a refusal
// permits no eviction, and an ordinary plan needs no victim. A sufficient
// batch also restores the reserve, so H + v - s >= R.
func (p StagingPlan) VictimBatchSufficient(victim int64) bool {
	if p.Action != StagingEvict {
		return false
	}
	return VictimBatchSufficient(victim, p.S, p.F, p.H, p.R)
}

// VictimBatch is an alias for StagingPlan.VictimBatchSufficient.
func (p StagingPlan) VictimBatch(victim int64) bool {
	return p.VictimBatchSufficient(victim)
}

// VictimBatchOK is an alias for StagingPlan.VictimBatchSufficient.
func (p StagingPlan) VictimBatchOK(victim int64) bool {
	return p.VictimBatchSufficient(victim)
}

// VictimBatchEnough is an alias for StagingPlan.VictimBatchSufficient.
func (p StagingPlan) VictimBatchEnough(victim int64) bool {
	return p.VictimBatchSufficient(victim)
}

// HeadroomAfterVictim is H + v - s: the actual free headroom after the
// replacement is held and victims with logical size v are gone. It is
// meaningful only for a stage-and-evict plan.
func (p StagingPlan) HeadroomAfterVictim(victim int64) int64 {
	return stagingSub(stagingAdd(p.H, victim), p.S)
}

// ReserveAfterVictim is an alias for HeadroomAfterVictim.
func (p StagingPlan) ReserveAfterVictim(victim int64) int64 {
	return p.HeadroomAfterVictim(victim)
}

// RestoresReserve reports whether a victim batch leaves H >= R after the
// replacement becomes held. It does not replace VictimBatchSufficient:
// both the minimum victim bytes and the reserve check are required.
func (p StagingPlan) RestoresReserve(victim int64) bool {
	return p.HeadroomAfterVictim(victim) >= p.R
}

func normalizeStagingInput(args []any) (StagingInput, bool) {
	if len(args) == 1 {
		switch value := args[0].(type) {
		case StagingInput:
			return value, true
		case *StagingInput:
			if value != nil {
				return *value, true
			}
			return StagingInput{}, false
		case FillResult:
			return stagingInputFromFill(value, 0), true
		case *FillResult:
			if value != nil {
				return stagingInputFromFill(*value, 0), true
			}
			return StagingInput{}, false
		}
	}

	// (FillResult, s) or (s, FillResult).
	if len(args) == 2 {
		var plan *FillResult
		var size int64
		for _, arg := range args {
			switch value := arg.(type) {
			case FillResult:
				plan = &value
			case *FillResult:
				plan = value
			default:
				if n, ok := stagingInt64(arg); ok {
					size = n
				}
			}
		}
		if plan != nil {
			return stagingInputFromFill(*plan, size), true
		}
	}

	numbers := make([]int64, 0, len(args))
	for _, arg := range args {
		n, ok := stagingInt64(arg)
		if !ok {
			return StagingInput{}, false
		}
		numbers = append(numbers, n)
	}
	if len(numbers) == 4 {
		return StagingInput{Budget: numbers[0], Reserve: numbers[1], X: numbers[2], Size: numbers[3]}, true
	}
	return StagingInput{}, false
}

func stagingInputFromFill(plan FillResult, size int64) StagingInput {
	return StagingInput{
		Budget:  plan.Budget,
		Reserve: plan.Reserve,
		X:       stagingSub(stagingSub(plan.Budget, plan.Reserve), plan.FreeNow),
		Size:    size,
	}
}

func stagingValue(values ...int64) int64 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func stagingInt64(value any) (int64, bool) {
	switch n := value.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		if uint64(n) > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	case uint8:
		return int64(n), true
	case uint16:
		return int64(n), true
	case uint32:
		return int64(n), true
	case uint64:
		if n > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

// stagingAdd and stagingSub saturate at the int64 limits. Budget-sized
// inputs never reach those limits in practice; saturation keeps an
// overflowing, impossible input from wrapping into a false acceptance.
func stagingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func stagingSub(a, b int64) int64 {
	if b > 0 && a < math.MinInt64+b {
		return math.MinInt64
	}
	if b < 0 && a > math.MaxInt64+b {
		return math.MaxInt64
	}
	return a - b
}

func stagingMin(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func stagingMax(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
