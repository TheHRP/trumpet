package place

import (
	"encoding/hex"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/index"
)

func fillTestID(n int) string {
	return fmt.Sprintf("%040x", n)
}

func fillTestRow(id string, size int64, collection string, weight int64, status index.DatasetStatus) index.Dataset {
	return index.Dataset{
		DatasetID:  id,
		ID:         id,
		Name:       "dataset-" + id[len(id)-4:],
		Size:       size,
		Collection: collection,
		Weight:     weight,
		Status:     status,
	}
}

func fillTestRows(client ClientID, rows []index.Dataset) []index.Dataset {
	out := append([]index.Dataset(nil), rows...)
	decorated := make([]scoredCandidate, len(out))
	for i, row := range out {
		raw, ok := parseDatasetID(datasetKey(row))
		if !ok {
			panic("bad test dataset ID")
		}
		score, err := Score(client, raw, float64(row.Weight))
		if err != nil {
			panic(err)
		}
		decorated[i] = scoredCandidate{row: row, id: datasetKey(row), raw: raw, size: row.Size, score: score}
	}
	sort.Slice(decorated, func(i, j int) bool {
		return compareScored(decorated[i].raw, decorated[i].score, decorated[j].raw, decorated[j].score) < 0
	})
	for i := range decorated {
		out[i] = decorated[i].row
	}
	return out
}

func fillTestIDs(datasets []index.Dataset) []string {
	ids := make([]string, len(datasets))
	for i, dataset := range datasets {
		ids[i] = datasetKey(dataset)
	}
	return ids
}

func requireIDs(t *testing.T, got []index.Dataset, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d datasets (%v), want %d (%v)", len(got), fillTestIDs(got), len(want), want)
	}
	for i := range want {
		if id := datasetKey(got[i]); id != want[i] {
			t.Fatalf("position %d = %s, want %s (all: %v)", i, id, want[i], fillTestIDs(got))
		}
	}
}

func requireIDSet(t *testing.T, got []index.Dataset, want ...string) {
	t.Helper()
	gotSet := make(map[string]int)
	for _, dataset := range got {
		gotSet[datasetKey(dataset)]++
	}
	wantSet := make(map[string]int)
	for _, id := range want {
		wantSet[id]++
	}
	if !reflect.DeepEqual(gotSet, wantSet) {
		t.Fatalf("got IDs %v, want set %v", fillTestIDs(got), want)
	}
}

func TestReserveFor(t *testing.T) {
	cases := []struct{ budget, want int64 }{
		{0, 0},
		{1, 1},
		{9, 1},
		{10, 1},
		{11, 2},
		{10_000_000_000, 1_000_000_000},
		{200_000_000_000, 20_000_000_000},
	}
	for _, tc := range cases {
		if got := ReserveFor(tc.budget); got != tc.want {
			t.Errorf("ReserveFor(%d) = %d, want %d", tc.budget, got, tc.want)
		}
	}
}

func TestFillWorkedExample(t *testing.T) {
	client := fixedClient()
	ids := []string{
		fillTestID(1), fillTestID(2), fillTestID(3),
		fillTestID(4), fillTestID(5), fillTestID(6),
	}
	rows := make([]index.Dataset, len(ids))
	for i, id := range ids {
		rows[i] = fillTestRow(id, 0, "books", 1, index.StatusListed)
	}
	ordered := fillTestRows(client, rows)
	// TOOT-43's worked example, in score order: 8, 12, 14, 4, 6, 2 GB.
	sizes := []int64{8, 12, 14, 4, 6, 2}
	for i := range ordered {
		ordered[i].Size = sizes[i]
	}
	// Feed order is deliberately not score order.
	input := []index.Dataset{ordered[5], ordered[2], ordered[0], ordered[4], ordered[1], ordered[3]}

	got := Fill(FillInput{
		ClientID: client,
		Datasets: input,
		Budget:   30,
		Reserve:  3,
	})

	requireIDs(t, got.Wanted, []string{datasetKey(ordered[0]), datasetKey(ordered[1])})
	requireIDs(t, got.ToFetchNow, []string{datasetKey(ordered[0]), datasetKey(ordered[1])})
	if len(got.HeldButNotWanted) != 0 || len(got.WaitingForEviction) != 0 {
		t.Fatalf("held-not-wanted = %v, waiting = %v; want both empty", got.HeldButNotWanted, got.WaitingForEviction)
	}
	if got.FillSpace != 27 {
		t.Fatalf("fill space = %d, want 27", got.FillSpace)
	}
}

func TestFillEmptyFeed(t *testing.T) {
	got := Fill(FillInput{ClientID: fixedClient(), Budget: 100, Reserve: 10})
	if len(got.Wanted) != 0 || len(got.ToFetchNow) != 0 || len(got.HeldButNotWanted) != 0 || len(got.WaitingForEviction) != 0 {
		t.Fatalf("empty feed produced a non-empty plan: %+v", got)
	}
	if len(got.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", got.Warnings)
	}
}

func TestFillBudgetSmallerThanSmallestDataset(t *testing.T) {
	client := fixedClient()
	id := fillTestID(1)
	got := Fill(FillInput{
		ClientID: client,
		Datasets: []index.Dataset{fillTestRow(id, 10, "books", 1, index.StatusListed)},
		Budget:   5,
		Reserve:  ReserveFor(5),
	})
	if len(got.Wanted) != 0 {
		t.Fatalf("wanted = %v, want empty", fillTestIDs(got.Wanted))
	}
	if len(got.WaitingForEviction) != 0 {
		t.Fatalf("waiting = %v, want empty: a dataset that can never fit is not waiting for eviction", fillTestIDs(got.WaitingForEviction))
	}
}

func TestFillBudgetForEverything(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(1), 1, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(2), 2, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(3), 3, "books", 1, index.StatusListed),
	}
	got := Fill(FillInput{ClientID: client, Datasets: rows, Budget: 30, Reserve: 3})
	if len(got.Wanted) != 3 || len(got.ToFetchNow) != 3 {
		t.Fatalf("wanted = %d, fetch = %d; want all 3", len(got.Wanted), len(got.ToFetchNow))
	}
}

func TestFillExactlyFitsAndOneByteShort(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(1), 6, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(2), 4, "books", 1, index.StatusListed),
	}
	ordered := fillTestRows(client, rows)

	exact := Fill(FillInput{ClientID: client, Datasets: ordered, Budget: 10, Reserve: 0})
	requireIDs(t, exact.Wanted, []string{datasetKey(ordered[0]), datasetKey(ordered[1])})

	short := Fill(FillInput{ClientID: client, Datasets: ordered, Budget: 9, Reserve: 0})
	requireIDs(t, short.Wanted, []string{datasetKey(ordered[0])})
	if len(short.WaitingForEviction) != 0 {
		// The second dataset is not wanted at all: fill stopped before it.
		t.Fatalf("waiting = %v, want empty", fillTestIDs(short.WaitingForEviction))
	}
}

func TestFillCollectionFilters(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(1), 1, "alpha", 1, index.StatusListed),
		fillTestRow(fillTestID(2), 1, "beta", 1, index.StatusListed),
		fillTestRow(fillTestID(3), 1, "gamma", 1, index.StatusListed),
	}
	only := Fill(FillInput{ClientID: client, Datasets: rows, Budget: 100, Reserve: 10, Only: []string{"alpha"}})
	requireIDSet(t, only.Wanted, datasetKey(rows[0]))

	skip := Fill(FillInput{ClientID: client, Datasets: rows, Budget: 100, Reserve: 10, Skip: []string{"alpha"}})
	requireIDSet(t, skip.Wanted, datasetKey(rows[1]), datasetKey(rows[2]))

	both := Fill(FillInput{
		ClientID: client, Datasets: rows, Budget: 100, Reserve: 10,
		Only: []string{"alpha", "beta"}, Skip: []string{"beta"},
	})
	requireIDSet(t, both.Wanted, datasetKey(rows[0]))

	unknown := Fill(FillInput{
		ClientID: client, Datasets: rows, Budget: 100, Reserve: 10,
		Only: []string{"alpha", "missing"}, Skip: []string{"also-missing"},
	})
	if len(unknown.Warnings) != 2 {
		t.Fatalf("warnings = %v, want two", unknown.Warnings)
	}
	joined := strings.Join(unknown.Warnings, "\n")
	if !strings.Contains(joined, "missing") || !strings.Contains(joined, "also-missing") {
		t.Fatalf("warnings = %v, want both unknown names", unknown.Warnings)
	}
	if len(unknown.UnknownCollections) != 2 {
		t.Fatalf("unknown collections = %v, want two", unknown.UnknownCollections)
	}
}

func TestFillDroppedDatasetIsSkipped(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(1), 6, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(2), 6, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(3), 6, "books", 1, index.StatusListed),
	}
	ordered := fillTestRows(client, rows)
	best, next := datasetKey(ordered[0]), datasetKey(ordered[1])

	got := Fill(FillInput{
		ClientID: client,
		Datasets: ordered,
		Budget:   6,
		Reserve:  0,
		Drops:    map[string]struct{}{best: {}},
	})
	requireIDs(t, got.Wanted, []string{next})
	requireIDs(t, got.ToFetchNow, []string{next})

	// A dropped dataset on disk is charged and is not wanted, but fill does
	// not call it an eviction decision.
	withHeld := Fill(FillInput{
		ClientID: client,
		Datasets: ordered,
		Budget:   20,
		Reserve:  0,
		Drops:    map[string]struct{}{best: {}},
		Held:     []HeldDataset{{ID: best, Size: 6}},
	})
	requireIDSet(t, withHeld.HeldButNotWanted, best)
	for _, dataset := range withHeld.Wanted {
		if datasetKey(dataset) == best {
			t.Fatalf("dropped dataset %s is wanted", best)
		}
	}
}

func TestFillRetiredDeletedAndVoidedAreNeverWanted(t *testing.T) {
	client := fixedClient()
	listed := fillTestRow(fillTestID(1), 1, "books", 1, index.StatusListed)
	retired := fillTestRow(fillTestID(2), 1, "books", 1, index.StatusRetired)
	deleted := fillTestRow(fillTestID(3), 1, "books", 1, index.StatusDeleted)
	voided := fillTestRow(fillTestID(4), 1, "books", 1, index.StatusVoided)
	rows := []index.Dataset{listed, retired, deleted, voided}

	got := Fill(FillInput{ClientID: client, Datasets: rows, Budget: 100, Reserve: 10})
	requireIDSet(t, got.Wanted, datasetKey(listed))

	held := Fill(FillInput{
		ClientID: client,
		Datasets: rows,
		Budget:   100,
		Reserve:  10,
		Held: []HeldDataset{
			{ID: datasetKey(retired), Size: 1},
			{ID: datasetKey(deleted), Size: 1},
			{ID: datasetKey(voided), Size: 1},
		},
	})
	requireIDSet(t, held.HeldButNotWanted,
		datasetKey(retired), datasetKey(deleted), datasetKey(voided))
}

func TestFillFreeSpaceDoesNotChargeHeldNonCandidatesTwice(t *testing.T) {
	client := fixedClient()
	candidate := fillTestRow(fillTestID(70), 80, "books", 1, index.StatusListed)
	retired := fillTestRow(fillTestID(71), 8, "old", 1, index.StatusRetired)

	got := Fill(FillInput{
		ClientID: client,
		Datasets: []index.Dataset{candidate, retired},
		Budget:   100,
		Reserve:  10,
		Held:     []HeldDataset{{ID: datasetKey(retired), Size: 8}},
	})

	// A = 8, S = 82 and free = 100 - 10 - 8 = 82. The retired
	// dataset's bytes are in A, not subtracted again from free space.
	requireIDs(t, got.Wanted, []string{datasetKey(candidate)})
	requireIDs(t, got.ToFetchNow, []string{datasetKey(candidate)})
	if got.FreeNow != 82 {
		t.Fatalf("free now = %d, want 82", got.FreeNow)
	}
}

func TestFillToFetchNowConsidersLaterDatasetThatFits(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(60), 0, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(61), 0, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(62), 0, "books", 1, index.StatusListed),
	}
	ordered := fillTestRows(client, rows)
	big, small, old := ordered[0], ordered[1], ordered[2]
	big.Size, small.Size, old.Size = 10, 5, 15

	got := Fill(FillInput{
		ClientID: client,
		Datasets: []index.Dataset{big, small, old},
		Budget:   20,
		Reserve:  0,
		Held:     []HeldDataset{{ID: datasetKey(old), Size: 15}},
	})

	// S = 20, so big and small are wanted and old is past the stop. Old
	// is a candidate, so its 15 bytes are not in A; only 5 bytes are free
	// outside the reserve. Big waits while small, later in score order
	// but still fitting, is fetched now.
	requireIDs(t, got.Wanted, []string{datasetKey(big), datasetKey(small)})
	requireIDs(t, got.ToFetchNow, []string{datasetKey(small)})
	requireIDs(t, got.WaitingForEviction, []string{datasetKey(big)})
	requireIDSet(t, got.HeldButNotWanted, datasetKey(old))
}

func TestFillFullClientBetterDatasetWaitsForEviction(t *testing.T) {
	client := fixedClient()
	// Choose IDs so new is best, old1 second, old2 worst.
	rows := []index.Dataset{
		fillTestRow(fillTestID(10), 0, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(11), 0, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(12), 0, "books", 1, index.StatusListed),
	}
	ordered := fillTestRows(client, rows)
	newRow, old1, old2 := ordered[0], ordered[1], ordered[2]
	newRow.Size, old1.Size, old2.Size = 20, 40, 40

	got := Fill(FillInput{
		ClientID: client,
		Datasets: []index.Dataset{old1, old2, newRow},
		Budget:   100,
		Reserve:  10,
		Held: []HeldDataset{
			{ID: datasetKey(old1), Size: 40},
			{ID: datasetKey(old2), Size: 40},
		},
	})

	requireIDs(t, got.Wanted, []string{datasetKey(newRow), datasetKey(old1)})
	requireIDSet(t, got.WaitingForEviction, datasetKey(newRow))
	requireIDSet(t, got.HeldButNotWanted, datasetKey(old2))
	if len(got.ToFetchNow) != 0 {
		t.Fatalf("fetch now = %v, want none on a full client", fillTestIDs(got.ToFetchNow))
	}
}

func TestFillWorseAdditionChangesNothing(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(20), 0, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(21), 0, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(22), 0, "books", 1, index.StatusListed),
	}
	ordered := fillTestRows(client, rows)
	old1, old2, worse := ordered[0], ordered[1], ordered[2]
	old1.Size, old2.Size, worse.Size = 40, 40, 20

	held := []HeldDataset{
		{ID: datasetKey(old1), Size: 40},
		{ID: datasetKey(old2), Size: 40},
	}
	before := Fill(FillInput{ClientID: client, Datasets: []index.Dataset{old1, old2}, Budget: 100, Reserve: 10, Held: held})
	after := Fill(FillInput{ClientID: client, Datasets: []index.Dataset{old1, old2, worse}, Budget: 100, Reserve: 10, Held: held})

	if !reflect.DeepEqual(before.Wanted, after.Wanted) {
		t.Fatalf("wanted changed from %v to %v", fillTestIDs(before.Wanted), fillTestIDs(after.Wanted))
	}
	for _, dataset := range after.Wanted {
		if datasetKey(dataset) == datasetKey(worse) {
			t.Fatalf("worse dataset %s is wanted", datasetKey(worse))
		}
	}
	if len(after.WaitingForEviction) != 0 || len(after.HeldButNotWanted) != 0 || len(after.ToFetchNow) != 0 {
		t.Fatalf("worse addition produced work: fetch=%v waiting=%v held-unwanted=%v",
			fillTestIDs(after.ToFetchNow), fillTestIDs(after.WaitingForEviction), fillTestIDs(after.HeldButNotWanted))
	}
}

func TestFillHeldDatasetStaysWantedWithUnrelatedAdditions(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(30), 10, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(31), 10, "other", 1, index.StatusListed),
		fillTestRow(fillTestID(32), 10, "other", 1, index.StatusListed),
		fillTestRow(fillTestID(33), 10, "other", 1, index.StatusListed),
		fillTestRow(fillTestID(34), 10, "other", 1, index.StatusListed),
		fillTestRow(fillTestID(35), 10, "other", 1, index.StatusListed),
	}
	ordered := fillTestRows(client, rows)
	heldRow := ordered[0] // the held dataset is the best-scoring one
	got := Fill(FillInput{
		ClientID: client,
		Datasets: ordered,
		Budget:   25,
		Reserve:  0,
		Held:     []HeldDataset{{ID: datasetKey(heldRow), Size: 10}},
	})
	found := false
	for _, dataset := range got.Wanted {
		if datasetKey(dataset) == datasetKey(heldRow) {
			found = true
		}
	}
	if !found {
		t.Fatalf("held dataset left wanted after unrelated additions: %v", fillTestIDs(got.Wanted))
	}
	for _, dataset := range got.HeldButNotWanted {
		if datasetKey(dataset) == datasetKey(heldRow) {
			t.Fatalf("held dataset is listed as not wanted: %v", fillTestIDs(got.HeldButNotWanted))
		}
	}
}

func TestFillCatalogsAreCandidatesAndIndexIsOutsideScoring(t *testing.T) {
	client := fixedClient()
	ordinary := fillTestRow(fillTestID(40), 5, "books", 1, index.StatusListed)
	catalog := fillTestRow(fillTestID(41), 5, "catalog", 1, index.StatusListed)
	indexID := fillTestID(0xeeee)

	got := Fill(FillInput{
		ClientID: client,
		Datasets: []index.Dataset{ordinary, catalog},
		Budget:   100,
		Reserve:  10,
		Held: []HeldDataset{
			{ID: indexID, Size: 7, Index: true},
		},
	})
	requireIDSet(t, got.Wanted, datasetKey(ordinary), datasetKey(catalog))
	for _, dataset := range got.HeldButNotWanted {
		if datasetKey(dataset) == indexID {
			t.Fatalf("index appears in held-but-not-wanted: %v", fillTestIDs(got.HeldButNotWanted))
		}
	}
	if got.Other != 7 {
		t.Fatalf("A = %d, want 7 for the always-held index", got.Other)
	}
	if got.FillSpace != 83 {
		t.Fatalf("fill space = %d, want 83", got.FillSpace)
	}

	// --skip catalog is an ordinary collection filter.
	skipped := Fill(FillInput{
		ClientID: client,
		Datasets: []index.Dataset{ordinary, catalog},
		Budget:   100,
		Reserve:  10,
		Skip:     []string{"catalog"},
	})
	requireIDSet(t, skipped.Wanted, datasetKey(ordinary))
}

func TestFillAcceptsStoreShapedInputs(t *testing.T) {
	client := fixedClient()
	rows := []index.Dataset{
		fillTestRow(fillTestID(50), 4, "books", 1, index.StatusListed),
		fillTestRow(fillTestID(51), 4, "books", 1, index.StatusListed),
	}
	ordered := fillTestRows(client, rows)
	held := map[string]int64{datasetKey(ordered[1]): 4}
	drops := map[string]bool{}

	fromStruct := Fill(FillInput{
		ClientID: client,
		Datasets: ordered,
		Budget:   10,
		Reserve:  0,
		Drops:    drops,
		Held:     held,
	})
	positional := Fill(client, ordered, int64(10), int64(0), []string{}, []string{}, drops, held)
	if !reflect.DeepEqual(fromStruct, positional) {
		t.Fatalf("struct and positional calls differ:\n%+v\n%+v", fromStruct, positional)
	}
	withNilSlots := Fill(client, ordered, 10, 0, nil, nil, drops, held)
	if !reflect.DeepEqual(fromStruct, withNilSlots) {
		t.Fatalf("positional call with nil slots differs:\n%+v\n%+v", fromStruct, withNilSlots)
	}
	requireIDs(t, fromStruct.ToFetchNow, []string{datasetKey(ordered[0])})
}

func TestFillDeterministicAndDoesNotMutateInput(t *testing.T) {
	client := fixedClient()
	rng := rand.New(rand.NewSource(99))
	rows := make([]index.Dataset, 30)
	for i := range rows {
		idBytes := make([]byte, 20)
		if _, err := rng.Read(idBytes); err != nil {
			t.Fatal(err)
		}
		rows[i] = fillTestRow(hex.EncodeToString(idBytes), int64(rng.Intn(50)+1), "c", int64(rng.Intn(5)+1), index.StatusListed)
	}
	original := append([]index.Dataset(nil), rows...)
	held := []HeldDataset{{ID: datasetKey(rows[0]), Size: rows[0].Size}, {ID: datasetKey(rows[5]), Size: rows[5].Size}}
	heldOriginal := append([]HeldDataset(nil), held...)

	input := FillInput{ClientID: client, Datasets: rows, Budget: 120, Reserve: 12, Held: held}
	first := Fill(input)
	second := Fill(input)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("same input produced different output")
	}
	if !reflect.DeepEqual(rows, original) {
		t.Fatal("Fill mutated the dataset slice")
	}
	if !reflect.DeepEqual(held, heldOriginal) {
		t.Fatal("Fill mutated the held slice")
	}
}

func TestFillProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(20261222))
	statuses := []index.DatasetStatus{
		index.StatusListed, index.StatusListed, index.StatusListed,
		index.StatusRetired, index.StatusDeleted, index.StatusVoided,
	}
	collections := []string{"alpha", "beta", "gamma", "catalog"}

	for iteration := 0; iteration < 300; iteration++ {
		clientBytes := make([]byte, 32)
		if _, err := rng.Read(clientBytes); err != nil {
			t.Fatal(err)
		}
		var client ClientID
		copy(client[:], clientBytes)

		count := rng.Intn(25)
		rows := make([]index.Dataset, 0, count)
		ids := make([]string, 0, count)
		for i := 0; i < count; i++ {
			idBytes := make([]byte, 20)
			if _, err := rng.Read(idBytes); err != nil {
				t.Fatal(err)
			}
			id := hex.EncodeToString(idBytes)
			ids = append(ids, id)
			rows = append(rows, fillTestRow(
				id,
				int64(rng.Intn(60)),
				collections[rng.Intn(len(collections))],
				int64(rng.Intn(5)+1),
				statuses[rng.Intn(len(statuses))],
			))
		}

		drops := make(map[string]struct{})
		for _, id := range ids {
			if rng.Intn(10) == 0 {
				drops[id] = struct{}{}
			}
		}
		only := []string{}
		skip := []string{}
		for _, name := range collections {
			if rng.Intn(4) == 0 {
				only = append(only, name)
			}
			if rng.Intn(4) == 0 {
				skip = append(skip, name)
			}
		}
		if rng.Intn(5) == 0 {
			only = append(only, "unknown-only")
		}
		if rng.Intn(5) == 0 {
			skip = append(skip, "unknown-skip")
		}

		held := make([]HeldDataset, 0)
		for _, row := range rows {
			if rng.Intn(2) == 0 {
				held = append(held, HeldDataset{ID: datasetKey(row), Size: int64(rng.Intn(70))})
			}
		}
		if rng.Intn(3) == 0 {
			held = append(held, HeldDataset{ID: fillTestID(0xabcdef), Size: int64(rng.Intn(20))})
		}

		input := FillInput{
			ClientID:     client,
			Datasets:     rows,
			Budget:       int64(rng.Intn(600)),
			Reserve:      int64(rng.Intn(80)),
			Only:         only,
			Skip:         skip,
			Drops:        drops,
			Held:         held,
			OtherCharges: int64(rng.Intn(40)),
			IndexBytes:   int64(rng.Intn(40)),
		}
		got := Fill(input)

		wantedBytes := int64(0)
		wantedIDs := make(map[string]bool)
		for _, dataset := range got.Wanted {
			wantedBytes += dataset.Size
			wantedIDs[datasetKey(dataset)] = true
			if dataset.Status != index.StatusListed {
				t.Fatalf("iteration %d: wanted status %s", iteration, dataset.Status)
			}
			if _, dropped := drops[datasetKey(dataset)]; dropped {
				t.Fatalf("iteration %d: wanted dropped dataset", iteration)
			}
			if !passesCollections(dataset.Collection, only, skip) {
				t.Fatalf("iteration %d: wanted dataset excluded by filters", iteration)
			}
		}
		space := got.FillSpace
		if wantedBytes > space {
			t.Fatalf("iteration %d: wanted %d bytes, fill space %d", iteration, wantedBytes, space)
		}
		if space > input.Budget-input.Reserve && space != 0 {
			t.Fatalf("iteration %d: fill space %d exceeds budget minus reserve", iteration, space)
		}

		fetchBytes := int64(0)
		fetchIDs := make(map[string]bool)
		for _, dataset := range got.ToFetchNow {
			fetchBytes += dataset.Size
			id := datasetKey(dataset)
			fetchIDs[id] = true
			if !wantedIDs[id] {
				t.Fatalf("iteration %d: fetch-now dataset is not wanted", iteration)
			}
		}
		free := got.FreeNow
		if free < 0 {
			free = 0
		}
		if fetchBytes > free {
			t.Fatalf("iteration %d: fetch-now %d bytes, free %d", iteration, fetchBytes, free)
		}

		waitingIDs := make(map[string]bool)
		for _, dataset := range got.WaitingForEviction {
			id := datasetKey(dataset)
			waitingIDs[id] = true
			if !wantedIDs[id] {
				t.Fatalf("iteration %d: waiting dataset is not wanted", iteration)
			}
			if fetchIDs[id] {
				t.Fatalf("iteration %d: dataset both fetched and waiting", iteration)
			}
		}
		for _, dataset := range got.HeldButNotWanted {
			if wantedIDs[datasetKey(dataset)] {
				t.Fatalf("iteration %d: dataset both wanted and held-but-not-wanted", iteration)
			}
		}
		for _, dataset := range got.Wanted {
			id := datasetKey(dataset)
			if !fetchIDs[id] && !waitingIDs[id] {
				// Held wanted datasets are the third allowed case.
				heldWanted := false
				for _, h := range held {
					if h.ID == id {
						heldWanted = true
						break
					}
				}
				if !heldWanted {
					t.Fatalf("iteration %d: unheld wanted dataset is neither fetch nor waiting", iteration)
				}
			}
		}
	}
}
