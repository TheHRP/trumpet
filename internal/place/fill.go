package place

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/TheHRP/trumpet/internal/index"
)

// MinimumBudget is the smallest budget follow accepts. Fill itself does not
// refuse a smaller budget: its arithmetic is defined for every byte count so
// tests can use small values, and follow owns the command-line refusal.
const MinimumBudget int64 = 10_000_000_000

// MinBudget is an alias for MinimumBudget.
const MinBudget = MinimumBudget

// ReserveFor returns the approved reserve for a budget: 10% of the budget,
// rounded up to a whole byte. The reserve is inside the budget.
func ReserveFor(budget int64) int64 {
	if budget <= 0 {
		return 0
	}
	reserve := budget / 10
	if budget%10 != 0 {
		reserve++
	}
	return reserve
}

// ReserveBytes is an alias for ReserveFor.
func ReserveBytes(budget int64) int64 { return ReserveFor(budget) }

// Warning is one non-fatal report about the input. The only warnings fill
// produces are collection names in --only or --skip that do not occur in the
// feed.
type Warning struct {
	Flag       string
	Collection string
	Reason     string
	Message    string
}

// HeldDataset is one dataset folder on disk and its logical size in bytes.
// ID and DatasetID are aliases; so are Size, Bytes and DiskBytes. Index and
// AlwaysHeld mark data such as the index that is held outside scoring and is
// never an eviction candidate.
type HeldDataset struct {
	ID         string
	DatasetID  string
	Size       int64
	Bytes      int64
	DiskBytes  int64
	Index      bool
	AlwaysHeld bool
}

// Held, HeldInfo, HeldDatasetSize and OnDiskDataset are aliases for
// HeldDataset.
type Held = HeldDataset
type HeldInfo = HeldDataset
type HeldDatasetSize = HeldDataset
type OnDiskDataset = HeldDataset

// FillInput is the input to fill. The common form is:
//
//	FillInput{
//	    ClientID: clientID,
//	    Datasets: state.Datasets,
//	    Budget:   budget,
//	    Reserve:  reserve,
//	    Only:     []string{"gutenberg"},
//	    Skip:     []string{"catalog"},
//	    Drops:    dropped,
//	    Held:     []HeldDataset{{ID: id, Size: size}},
//	}
//
// Datasets may be an index.LogState, an index.LogState pointer, or a
// []index.Dataset. Held may be a []HeldDataset, a map from dataset ID to byte
// size, a map from dataset ID to presence, a []string of IDs, or a
// []index.Dataset. Drops may be a map[string]struct{}, a map[string]bool,
// a []string, or one string. The flexible forms keep the pure function
// convenient for callers that already hold the store's drop list or the
// store's disk-use map.
//
// OtherCharges and IndexBytes are the parts of A that are not held dataset
// folders: the index, metadata, quarantine, partial downloads and other
// charges from question 5. A caller that already includes the index in
// OtherCharges must not also set IndexBytes. BudgetBytes, ReserveBytes,
// IndexSize and A are accepted aliases for Budget, Reserve, IndexBytes and
// OtherCharges respectively.
type FillInput struct {
	ClientID ClientID
	Client   ClientID
	Datasets any
	State    index.LogState
	Budget   int64
	Reserve  int64
	Only     []string
	Skip     []string
	Drops    any
	Dropped  any
	Held     any

	// Aliases used by callers that name the flags or units explicitly.
	OnlyCollections []string
	SkipCollections []string
	DropList        any
	DroppedList     any
	OnDisk          any
	HeldDatasets    any
	BudgetBytes     int64
	ReserveBytes    int64
	OtherCharges    int64
	IndexBytes      int64
	IndexSize       int64
	A               int64
}

// FillOptions, FillRequest, FillSpec, FillArgs, FillParams, Input and Request
// are aliases for FillInput.
type FillOptions = FillInput
type FillRequest = FillInput
type FillSpec = FillInput
type FillArgs = FillInput
type FillParams = FillInput
type Input = FillInput
type Request = FillInput

// FillResult is fill's complete plan. Wanted, ToFetchNow, HeldButNotWanted
// and WaitingForEviction are in the deterministic order fill chose; the
// other names are aliases for the same slices.
//
// Wanted is the approved wanted set. ToFetchNow is the subset of wanted that
// is not held and fits in the space free right now without touching the
// reserve, in score order. WaitingForEviction is the rest of the unheld
// wanted set. HeldButNotWanted contains the held datasets outside wanted,
// worst score first; it is only a list of candidates. Fill never erases,
// downloads, stops seeding or decides an eviction.
type FillResult struct {
	Wanted             []index.Dataset
	ToFetchNow         []index.Dataset
	HeldButNotWanted   []index.Dataset
	WaitingForEviction []index.Dataset
	Warnings           []string
	UnknownCollections []string
	WarningDetails     []Warning

	// Aliases for the four lists.
	FetchNow         []index.Dataset
	ToFetch          []index.Dataset
	Fetch            []index.Dataset
	HeldNotWanted    []index.Dataset
	NotWanted        []index.Dataset
	Unwanted         []index.Dataset
	Waiting          []index.Dataset
	WaitingForSpace  []index.Dataset
	WantedDatasets   []index.Dataset
	FetchedNow       []index.Dataset
	EvictionWaitlist []index.Dataset

	// Convenience views of the same order.
	WantedIDs             []string
	ToFetchNowIDs         []string
	HeldButNotWantedIDs   []string
	WaitingForEvictionIDs []string

	// The accounting quantities fill used. A and S are aliases for
	// Other and FillSpace.
	Budget      int64
	Reserve     int64
	Other       int64
	A           int64
	FillSpace   int64
	S           int64
	FreeNow     int64
	CandidateNo int
}

// FillOutput, FillPlan, FillSelection, Selection, Result and Output are
// aliases for FillResult.
type FillOutput = FillResult
type FillPlan = FillResult
type FillSelection = FillResult
type Selection = FillResult
type Result = FillResult
type Output = FillResult

// Fill decides which datasets a client wants and returns the plan. It is
// pure: no clock, I/O, network, randomness, holder count or popularity is an
// input, and it never mutates its arguments.
//
// The wanted set follows ARCHITECTURE.md "Score, fill and the reserve",
// section 3, exactly:
//
//  1. Build the candidate set: status listed only; the dataset ID is not in
//     the volunteer's local drop list; the collection passes --only first
//     and --skip second. Catalogs are ordinary candidates, including when
//     their collection is the reserved "catalog". The index is not a
//     candidate: it is always held and its bytes are part of A.
//  2. Compute u and score for every candidate, then sort by score ascending.
//     Equal scores use the lower raw dataset ID first. No holder count,
//     popularity or other client's score is an input.
//  3. Let B be the budget, R the reserve and A every other byte charged to
//     the feed under question 5, excluding candidate dataset folders and
//     bytes staged in the reserve. Compute S = max(0, B - R - A) and set
//     remaining = S. A includes the index and the held datasets outside the
//     candidate set.
//  4. Visit candidates in score order once each. If the candidate's logical
//     size is at most remaining, add it to wanted and subtract its size from
//     remaining. Otherwise stop immediately and do not consider any later
//     candidate.
//  5. Return wanted. Unused space stays unused. Fill writes nothing, removes
//     nothing and changes no seeding state.
//
// On top of that wanted set, fill reports three other lists. ToFetchNow is
// wanted datasets that are not held and fit in the space free right now
// without touching the reserve, in score order; a later dataset that still
// fits is considered after one that does not. WaitingForEviction is the
// unheld wanted datasets that did not fit. HeldButNotWanted is every held
// dataset outside wanted, worst score first, with equal scores by the
// higher dataset ID first. Those held datasets are only candidates: the
// eviction rules in TOOT-11's epic decide whether any of them may leave.
//
// A collection named by --only or --skip that does not occur in the feed is
// reported in Warnings. Popularity and holder counts are deliberately absent
// from FillInput: a volunteer cannot pick datasets by popularity.
func Fill(args ...any) FillResult {
	return fillNormalized(normalizeFillArgs(args))
}

// Plan, Compute and FillDatasets are aliases for Fill.
func Plan(args ...any) FillResult         { return Fill(args...) }
func Compute(args ...any) FillResult      { return Fill(args...) }
func FillDatasets(args ...any) FillResult { return Fill(args...) }

// Fill makes a plan from a FillInput value.
func (in FillInput) Fill() FillResult { return Fill(in) }

// Plan makes a plan from a FillInput value.
func (in FillInput) Plan() FillResult { return Fill(in) }

type normalizedFill struct {
	clientID ClientID
	datasets []index.Dataset
	budget   int64
	reserve  int64
	other    int64
	only     []string
	skip     []string
	drops    map[string]bool
	held     []heldInput
}

type heldInput struct {
	id     string
	size   int64
	always bool
}

type scoredCandidate struct {
	row   index.Dataset
	id    string
	raw   DatasetID
	size  int64
	score float64
}

func fillNormalized(in normalizedFill) FillResult {
	drops := in.drops
	if drops == nil {
		drops = map[string]bool{}
	}

	collections := make(map[string]bool)
	logByID := make(map[string]index.Dataset)
	for _, row := range in.datasets {
		collections[row.Collection] = true
		if id := datasetKey(row); id != "" {
			if _, exists := logByID[id]; !exists {
				logByID[id] = row
			}
		}
	}

	warnings, details, unknown := collectionWarnings(in.only, in.skip, collections)

	candidateIDs := make(map[string]bool)
	seen := make(map[string]bool)
	candidates := make([]scoredCandidate, 0)
	for _, row := range in.datasets {
		id := datasetKey(row)
		if id == "" || !IsCandidate(row, in.only, in.skip) || drops[id] || seen[id] {
			continue
		}
		raw, ok := parseDatasetID(id)
		if !ok || row.Size < 0 {
			warnings = append(warnings, fmt.Sprintf("dataset %q cannot be scored and is not a candidate", id))
			continue
		}
		score, err := Score(in.clientID, raw, float64(row.Weight))
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("dataset %q has an invalid weight and is not a candidate", id))
			continue
		}
		seen[id] = true
		candidateIDs[id] = true
		candidates = append(candidates, scoredCandidate{
			row:   row,
			id:    id,
			raw:   raw,
			size:  row.Size,
			score: score,
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		return compareScored(candidates[i].raw, candidates[i].score, candidates[j].raw, candidates[j].score) < 0
	})

	// A is every other charge under question 5: the caller's non-dataset
	// charges plus held data outside the candidate set. Candidate folders
	// are accounted by the wanted set itself, not by A.
	other := in.other
	if other < 0 {
		other = 0
	}
	for _, held := range in.held {
		if held.always || !candidateIDs[held.id] {
			other += held.size
		}
	}

	fillSpace := in.budget - in.reserve - other
	if fillSpace < 0 {
		fillSpace = 0
	}
	remaining := fillSpace

	wanted := make([]index.Dataset, 0)
	wantedIDs := make(map[string]bool)
	for _, candidate := range candidates {
		if candidate.size > remaining {
			break
		}
		wanted = append(wanted, candidate.row)
		wantedIDs[candidate.id] = true
		remaining -= candidate.size
	}

	heldByID := make(map[string]heldInput)
	for _, held := range in.held {
		if _, exists := heldByID[held.id]; !exists {
			heldByID[held.id] = held
		}
	}

	// Free space right now: A already charges held datasets outside the
	// candidate set. The only remaining charges are candidate folders on
	// disk, including a candidate that the wanted set may later replace.
	freeNow := in.budget - in.reserve - other
	for _, held := range in.held {
		if !held.always && candidateIDs[held.id] {
			freeNow -= held.size
		}
	}

	toFetch := make([]index.Dataset, 0)
	waiting := make([]index.Dataset, 0)
	free := freeNow
	for _, candidate := range candidates {
		if !wantedIDs[candidate.id] {
			continue
		}
		if _, held := heldByID[candidate.id]; held {
			continue
		}
		if candidate.size <= free {
			toFetch = append(toFetch, candidate.row)
			free -= candidate.size
		} else {
			waiting = append(waiting, candidate.row)
		}
	}

	// Held but not wanted. Known datasets have a score from their add entry,
	// including retired, deleted, dropped or filtered ones. Unknown files on
	// disk have no add entry and sort last; they are never presented as
	// scored eviction candidates.
	type heldCandidate struct {
		row    index.Dataset
		id     string
		raw    DatasetID
		score  float64
		scored bool
		size   int64
		index  int
	}
	heldCandidates := make([]heldCandidate, 0)
	for position, held := range in.held {
		if held.always || wantedIDs[held.id] {
			continue
		}
		entry := heldCandidate{
			row:   index.Dataset{DatasetID: held.id, ID: held.id, Size: held.size},
			id:    held.id,
			size:  held.size,
			index: position,
		}
		if row, exists := logByID[held.id]; exists {
			entry.row = row
			if raw, ok := parseDatasetID(held.id); ok {
				if score, err := Score(in.clientID, raw, float64(row.Weight)); err == nil {
					entry.raw = raw
					entry.score = score
					entry.scored = true
				}
			}
		}
		heldCandidates = append(heldCandidates, entry)
	}
	sort.Slice(heldCandidates, func(i, j int) bool {
		a, b := heldCandidates[i], heldCandidates[j]
		if a.scored != b.scored {
			return a.scored
		}
		if a.scored {
			if a.score != b.score {
				return a.score > b.score
			}
			if cmp := bytes.Compare(a.raw[:], b.raw[:]); cmp != 0 {
				return cmp > 0
			}
		}
		if a.id != b.id {
			return a.id < b.id
		}
		if a.size != b.size {
			return a.size < b.size
		}
		return a.index < b.index
	})
	heldUnwanted := make([]index.Dataset, 0, len(heldCandidates))
	heldUnwantedIDs := make([]string, 0, len(heldCandidates))
	for _, held := range heldCandidates {
		heldUnwanted = append(heldUnwanted, held.row)
		heldUnwantedIDs = append(heldUnwantedIDs, held.id)
	}

	return FillResult{
		Wanted:             wanted,
		ToFetchNow:         toFetch,
		HeldButNotWanted:   heldUnwanted,
		WaitingForEviction: waiting,
		Warnings:           warnings,
		UnknownCollections: unknown,
		WarningDetails:     details,

		FetchNow:         toFetch,
		ToFetch:          toFetch,
		Fetch:            toFetch,
		HeldNotWanted:    heldUnwanted,
		NotWanted:        heldUnwanted,
		Unwanted:         heldUnwanted,
		Waiting:          waiting,
		WaitingForSpace:  waiting,
		WantedDatasets:   wanted,
		FetchedNow:       toFetch,
		EvictionWaitlist: waiting,

		WantedIDs:             datasetIDs(wanted),
		ToFetchNowIDs:         datasetIDs(toFetch),
		HeldButNotWantedIDs:   heldUnwantedIDs,
		WaitingForEvictionIDs: datasetIDs(waiting),

		Budget:      in.budget,
		Reserve:     in.reserve,
		Other:       other,
		A:           other,
		FillSpace:   fillSpace,
		S:           fillSpace,
		FreeNow:     freeNow,
		CandidateNo: len(candidates),
	}
}

func datasetIDs(datasets []index.Dataset) []string {
	ids := make([]string, 0, len(datasets))
	for _, dataset := range datasets {
		ids = append(ids, datasetKey(dataset))
	}
	return ids
}

func collectionWarnings(only, skip []string, collections map[string]bool) ([]string, []Warning, []string) {
	var warnings []string
	var details []Warning
	var unknown []string
	seen := make(map[string]bool)
	check := func(flag string, names []string) {
		for _, name := range names {
			if collections[name] {
				continue
			}
			message := fmt.Sprintf("%s: unknown collection %q: collection does not exist in the feed", flag, name)
			warnings = append(warnings, message)
			details = append(details, Warning{
				Flag:       flag,
				Collection: name,
				Reason:     "collection does not exist in the feed",
				Message:    message,
			})
			if !seen[name] {
				seen[name] = true
				unknown = append(unknown, name)
			}
		}
	}
	check("--only", only)
	check("--skip", skip)
	return warnings, details, unknown
}

// IsCandidate reports whether a client with these --only and --skip filters may
// hold a dataset: it is listed and its collection passes. The local drop list
// is the caller's to apply.
func IsCandidate(dataset index.Dataset, only, skip []string) bool {
	return dataset.Status == index.StatusListed && passesCollections(dataset.Collection, only, skip)
}

func passesCollections(collection string, only, skip []string) bool {
	if len(only) != 0 {
		allowed := false
		for _, name := range only {
			if collection == name {
				allowed = true
				break
			}
		}
		if !allowed {
			return false
		}
	}
	for _, name := range skip {
		if collection == name {
			return false
		}
	}
	return true
}

func datasetKey(dataset index.Dataset) string {
	id := dataset.DatasetID
	if id == "" {
		id = dataset.ID
	}
	return strings.ToLower(id)
}

func parseDatasetID(id string) (DatasetID, bool) {
	var raw DatasetID
	decoded, err := hex.DecodeString(id)
	if err != nil || len(decoded) != len(raw) {
		return raw, false
	}
	copy(raw[:], decoded)
	return raw, true
}

func normalizeFillArgs(args []any) normalizedFill {
	// The common positional form is
	// (client ID, datasets, budget, reserve, --only, --skip, drops, held).
	// Handle it by position so explicit nils keep their slots.
	if len(args) >= 4 {
		if client, ok := clientIDArg(args[0]); ok {
			if datasets, ok := datasetsArg(args[1]); ok {
				if budget, budgetOK := numberArg(args[2]); budgetOK {
					if reserve, reserveOK := numberArg(args[3]); reserveOK {
						input := FillInput{
							ClientID: client,
							Datasets: datasets,
							Budget:   budget,
							Reserve:  reserve,
						}
						if len(args) > 4 {
							input.Only = stringListArg(args[4])
						}
						if len(args) > 5 {
							input.Skip = stringListArg(args[5])
						}
						if len(args) > 6 {
							if len(args) == 7 && isHeldArgument(args[6]) {
								input.Held = args[6]
							} else {
								input.Drops = args[6]
							}
						}
						if len(args) > 7 {
							input.Held = args[7]
						}
						if len(args) > 8 {
							if other, ok := numberArg(args[8]); ok {
								input.OtherCharges = other
							}
						}
						return normalizeFillInput(input)
					}
				}
			}
		}
	}

	if len(args) == 1 {
		switch value := args[0].(type) {
		case FillInput:
			return normalizeFillInput(value)
		case *FillInput:
			if value != nil {
				return normalizeFillInput(*value)
			}
			return normalizedFill{}
		}
	}

	input := FillInput{}
	var stringLists [][]string
	var numbers []int64
	datasetsSeen := 0
	heldSeen := false
	dropsSeen := false
	for _, arg := range args {
		switch value := arg.(type) {
		case nil:
			continue
		case FillInput:
			input = mergeFillInput(input, value)
		case *FillInput:
			if value != nil {
				input = mergeFillInput(input, *value)
			}
		case ClientID:
			input.ClientID = value
		case [32]byte:
			input.ClientID = ClientID(value)
		case index.LogState:
			input.Datasets = value
		case *index.LogState:
			if value != nil {
				input.Datasets = *value
			}
		case []index.Dataset:
			if datasetsSeen == 0 {
				input.Datasets = value
			} else if !heldSeen {
				input.Held = value
				heldSeen = true
			}
			datasetsSeen++
		case []HeldDataset:
			input.Held = value
			heldSeen = true
		case map[string]int64:
			input.Held = value
			heldSeen = true
		case map[string]int:
			input.Held = value
			heldSeen = true
		case map[string]uint64:
			input.Held = value
			heldSeen = true
		case map[string]struct{}:
			input.Drops = value
			dropsSeen = true
		case map[string]bool:
			if !dropsSeen {
				input.Drops = value
				dropsSeen = true
			} else if !heldSeen {
				input.Held = value
				heldSeen = true
			}
		case []string:
			stringLists = append(stringLists, value)
		case string:
			stringLists = append(stringLists, []string{value})
		case int:
			numbers = append(numbers, int64(value))
		case int8:
			numbers = append(numbers, int64(value))
		case int16:
			numbers = append(numbers, int64(value))
		case int32:
			numbers = append(numbers, int64(value))
		case int64:
			numbers = append(numbers, value)
		case uint:
			numbers = append(numbers, int64(value))
		case uint8:
			numbers = append(numbers, int64(value))
		case uint16:
			numbers = append(numbers, int64(value))
		case uint32:
			numbers = append(numbers, int64(value))
		case uint64:
			numbers = append(numbers, int64(value))
		}
	}

	if len(stringLists) > 0 {
		input.Only = stringLists[0]
	}
	if len(stringLists) > 1 {
		input.Skip = stringLists[1]
	}
	if len(stringLists) > 2 {
		input.Drops = stringLists[2]
	}
	if len(stringLists) > 3 && !heldSeen {
		input.Held = stringLists[3]
	}
	if len(numbers) > 0 {
		input.Budget = numbers[0]
	}
	if len(numbers) > 1 {
		input.Reserve = numbers[1]
	}
	if len(numbers) > 2 {
		input.OtherCharges = numbers[2]
	}
	return normalizeFillInput(input)
}

func clientIDArg(value any) (ClientID, bool) {
	switch typed := value.(type) {
	case ClientID:
		return typed, true
	case [32]byte:
		return ClientID(typed), true
	}
	return ClientID{}, false
}

func datasetsArg(value any) (any, bool) {
	switch typed := value.(type) {
	case index.LogState, *index.LogState, []index.Dataset:
		return typed, true
	}
	return nil, false
}

func numberArg(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int8:
		return int64(typed), true
	case int16:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int64:
		return typed, true
	case uint:
		return int64(typed), true
	case uint8:
		return int64(typed), true
	case uint16:
		return int64(typed), true
	case uint32:
		return int64(typed), true
	case uint64:
		return int64(typed), true
	}
	return 0, false
}

func stringListArg(value any) []string {
	switch typed := value.(type) {
	case nil:
		return nil
	case []string:
		return append([]string(nil), typed...)
	case string:
		return []string{typed}
	}
	return nil
}

func isHeldArgument(value any) bool {
	switch value.(type) {
	case []HeldDataset, []index.Dataset,
		map[string]int64, map[string]int, map[string]uint64,
		map[DatasetID]int64, map[DatasetID]int:
		return true
	}
	return false
}

func mergeFillInput(base, extra FillInput) FillInput {
	if extra.ClientID != (ClientID{}) {
		base.ClientID = extra.ClientID
	}
	if extra.Client != (ClientID{}) {
		base.Client = extra.Client
	}
	if extra.Datasets != nil {
		base.Datasets = extra.Datasets
	}
	if len(extra.State.Datasets) != 0 {
		base.State = extra.State
	}
	if extra.Budget != 0 {
		base.Budget = extra.Budget
	}
	if extra.Reserve != 0 {
		base.Reserve = extra.Reserve
	}
	if extra.Only != nil {
		base.Only = extra.Only
	}
	if extra.Skip != nil {
		base.Skip = extra.Skip
	}
	if extra.OnlyCollections != nil {
		base.OnlyCollections = extra.OnlyCollections
	}
	if extra.SkipCollections != nil {
		base.SkipCollections = extra.SkipCollections
	}
	if extra.Drops != nil {
		base.Drops = extra.Drops
	}
	if extra.Dropped != nil {
		base.Dropped = extra.Dropped
	}
	if extra.DropList != nil {
		base.DropList = extra.DropList
	}
	if extra.DroppedList != nil {
		base.DroppedList = extra.DroppedList
	}
	if extra.Held != nil {
		base.Held = extra.Held
	}
	if extra.OnDisk != nil {
		base.OnDisk = extra.OnDisk
	}
	if extra.HeldDatasets != nil {
		base.HeldDatasets = extra.HeldDatasets
	}
	if extra.BudgetBytes != 0 {
		base.BudgetBytes = extra.BudgetBytes
	}
	if extra.ReserveBytes != 0 {
		base.ReserveBytes = extra.ReserveBytes
	}
	if extra.OtherCharges != 0 {
		base.OtherCharges = extra.OtherCharges
	}
	if extra.IndexBytes != 0 {
		base.IndexBytes = extra.IndexBytes
	}
	if extra.IndexSize != 0 {
		base.IndexSize = extra.IndexSize
	}
	if extra.A != 0 {
		base.A = extra.A
	}
	return base
}

func normalizeFillInput(input FillInput) normalizedFill {
	out := normalizedFill{
		clientID: input.ClientID,
		budget:   input.Budget,
		reserve:  input.Reserve,
		only:     append([]string(nil), input.Only...),
		skip:     append([]string(nil), input.Skip...),
	}
	if out.clientID == (ClientID{}) {
		out.clientID = input.Client
	}
	if out.budget == 0 {
		out.budget = input.BudgetBytes
	}
	if out.reserve == 0 {
		out.reserve = input.ReserveBytes
	}
	out.other = input.OtherCharges + input.A + input.IndexBytes + input.IndexSize
	if len(input.OnlyCollections) != 0 {
		out.only = append(out.only, input.OnlyCollections...)
	}
	if len(input.SkipCollections) != 0 {
		out.skip = append(out.skip, input.SkipCollections...)
	}

	switch value := input.Datasets.(type) {
	case nil:
		out.datasets = append([]index.Dataset(nil), input.State.Datasets...)
	case index.LogState:
		out.datasets = append([]index.Dataset(nil), value.Datasets...)
	case *index.LogState:
		if value != nil {
			out.datasets = append([]index.Dataset(nil), value.Datasets...)
		}
	case []index.Dataset:
		out.datasets = append([]index.Dataset(nil), value...)
	default:
		out.datasets = append([]index.Dataset(nil), input.State.Datasets...)
	}
	if len(out.datasets) == 0 && len(input.State.Datasets) != 0 {
		out.datasets = append([]index.Dataset(nil), input.State.Datasets...)
	}

	logByID := make(map[string]index.Dataset)
	for _, dataset := range out.datasets {
		if id := datasetKey(dataset); id != "" {
			if _, exists := logByID[id]; !exists {
				logByID[id] = dataset
			}
		}
	}

	out.drops = parseDrops(input.Drops)
	for _, extra := range []any{input.Dropped, input.DropList, input.DroppedList} {
		if extra != nil {
			for id := range parseDrops(extra) {
				out.drops[id] = true
			}
		}
	}
	held := input.Held
	if held == nil {
		held = input.HeldDatasets
	}
	if held == nil {
		held = input.OnDisk
	}
	out.held = parseHeld(held, logByID)
	return out
}

func parseDrops(value any) map[string]bool {
	drops := make(map[string]bool)
	switch typed := value.(type) {
	case nil:
		return drops
	case string:
		drops[strings.ToLower(typed)] = true
	case []string:
		for _, id := range typed {
			drops[strings.ToLower(id)] = true
		}
	case map[string]struct{}:
		for id := range typed {
			drops[strings.ToLower(id)] = true
		}
	case map[string]bool:
		for id, dropped := range typed {
			if dropped {
				drops[strings.ToLower(id)] = true
			}
		}
	case []index.Dataset:
		for _, dataset := range typed {
			drops[datasetKey(dataset)] = true
		}
	}
	return drops
}

func parseHeld(value any, logByID map[string]index.Dataset) []heldInput {
	switch typed := value.(type) {
	case nil:
		return nil
	case []HeldDataset:
		held := make([]heldInput, 0, len(typed))
		for _, entry := range typed {
			id := entry.DatasetID
			if id == "" {
				id = entry.ID
			}
			key := strings.ToLower(id)
			size := entry.Size
			if size == 0 {
				size = entry.Bytes
			}
			if size == 0 {
				size = entry.DiskBytes
			}
			held = append(held, heldInput{
				id:     key,
				size:   size,
				always: entry.Index || entry.AlwaysHeld,
			})
		}
		return held
	case []index.Dataset:
		held := make([]heldInput, 0, len(typed))
		for _, dataset := range typed {
			held = append(held, heldInput{id: datasetKey(dataset), size: dataset.Size})
		}
		return held
	case []string:
		held := make([]heldInput, 0, len(typed))
		for _, id := range typed {
			key := strings.ToLower(id)
			size := int64(0)
			if dataset, ok := logByID[key]; ok {
				size = dataset.Size
			}
			held = append(held, heldInput{id: key, size: size})
		}
		return held
	case map[string]int64:
		held := make([]heldInput, 0, len(typed))
		for id, size := range typed {
			held = append(held, heldInput{id: strings.ToLower(id), size: size})
		}
		return held
	case map[string]int:
		held := make([]heldInput, 0, len(typed))
		for id, size := range typed {
			held = append(held, heldInput{id: strings.ToLower(id), size: int64(size)})
		}
		return held
	case map[string]uint64:
		held := make([]heldInput, 0, len(typed))
		for id, size := range typed {
			held = append(held, heldInput{id: strings.ToLower(id), size: int64(size)})
		}
		return held
	case map[string]struct{}:
		held := make([]heldInput, 0, len(typed))
		for id := range typed {
			key := strings.ToLower(id)
			size := int64(0)
			if dataset, ok := logByID[key]; ok {
				size = dataset.Size
			}
			held = append(held, heldInput{id: key, size: size})
		}
		return held
	case map[string]bool:
		held := make([]heldInput, 0, len(typed))
		for id, present := range typed {
			if !present {
				continue
			}
			key := strings.ToLower(id)
			size := int64(0)
			if dataset, ok := logByID[key]; ok {
				size = dataset.Size
			}
			held = append(held, heldInput{id: key, size: size})
		}
		return held
	case map[DatasetID]int64:
		held := make([]heldInput, 0, len(typed))
		for id, size := range typed {
			held = append(held, heldInput{id: hex.EncodeToString(id[:]), size: size})
		}
		return held
	case map[DatasetID]int:
		held := make([]heldInput, 0, len(typed))
		for id, size := range typed {
			held = append(held, heldInput{id: hex.EncodeToString(id[:]), size: int64(size)})
		}
		return held
	}
	return nil
}
