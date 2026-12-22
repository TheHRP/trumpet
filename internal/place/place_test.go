package place

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"math/rand"
	"sync"
	"testing"
)

// The worked examples are from ARCHITECTURE.md "Score function", settled by
// TOOT-43. They use this client ID:
//
//	000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f
var workedExamples = []struct {
	name   string
	id     string
	hash   string
	weight float64
	k      uint64
	u      float64
	score  float64
}{
	{
		name:   "example 1",
		id:     "0000000000000000000000000000000000000001",
		hash:   "3446ed99c2c9996705aefa228088a58f4604ff60ab562f538f2d52fcf07bce8c",
		weight: 1,
		k:      1839335636228404,
		u:      1839335636228404.0 / 9007199254740992.0,
		score:  1.5886197356131744,
	},
	{
		name:   "example 2",
		id:     "0000000000000000000000000000000000000002",
		hash:   "c9086f641e9db1abab58d8c6c7caa16b65c8edb1115c4f8f80c576963c8b760f",
		weight: 1,
		k:      7073218104120247,
		u:      7073218104120247.0 / 9007199254740992.0,
		score:  0.24170862103356283,
	},
	{
		name:   "example 3",
		id:     "0000000000000000000000000000000000000003",
		hash:   "162c378c7791bf3c6336f85fd7f79e68c595356b1e053c8d16b077c711e3a6cf",
		weight: 2,
		k:      780133322388024,
		u:      780133322388024.0 / 9007199254740992.0,
		score:  1.2231573112663157,
	},
}

func fixedClient() ClientID {
	var id ClientID
	for i := range id {
		id[i] = byte(i)
	}
	return id
}

func mustDatasetID(t *testing.T, s string) DatasetID {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad dataset ID %q: %v", s, err)
	}
	if len(b) != len(DatasetID{}) {
		t.Fatalf("dataset ID %q has %d bytes, want %d", s, len(b), len(DatasetID{}))
	}
	var id DatasetID
	copy(id[:], b)
	return id
}

func randomDatasetIDs(seed int64, n int) []DatasetID {
	r := rand.New(rand.NewSource(seed))
	ids := make([]DatasetID, n)
	for i := range ids {
		if _, err := r.Read(ids[i][:]); err != nil {
			panic(err)
		}
	}
	return ids
}

func randomClientIDs(seed int64, n int) []ClientID {
	r := rand.New(rand.NewSource(seed))
	ids := make([]ClientID, n)
	for i := range ids {
		if _, err := r.Read(ids[i][:]); err != nil {
			panic(err)
		}
	}
	return ids
}

func scoreClose(got, want float64) bool {
	return math.Abs(got-want) <= 1e-12*math.Max(1, math.Abs(want))
}

func TestWorkedExamples(t *testing.T) {
	client := fixedClient()
	for _, ex := range workedExamples {
		t.Run(ex.name, func(t *testing.T) {
			id := mustDatasetID(t, ex.id)

			sum := digest(client, id)
			if got := hex.EncodeToString(sum[:]); got != ex.hash {
				t.Fatalf("SHA-256 = %s, want %s", got, ex.hash)
			}
			if got := kFromHash(sum); got != ex.k {
				t.Fatalf("k = %d, want %d", got, ex.k)
			}
			// u is an exact rational over 2^53, so binary64 holds it exactly.
			if got := U(client, id); got != ex.u {
				t.Fatalf("u = %.17g, want %.17g", got, ex.u)
			}
			gotScore, err := Score(client, id, ex.weight)
			if err != nil {
				t.Fatalf("Score: %v", err)
			}
			if !scoreClose(gotScore, ex.score) {
				t.Fatalf("score = %.17g, want %.17g", gotScore, ex.score)
			}
		})
	}
}

func TestWorkedExampleOrder(t *testing.T) {
	client := fixedClient()
	datasets := make([]Dataset, len(workedExamples))
	for i, ex := range workedExamples {
		datasets[i] = Dataset{ID: mustDatasetID(t, ex.id), Weight: ex.weight}
	}
	if err := Sort(client, datasets); err != nil {
		t.Fatalf("Sort: %v", err)
	}
	want := []int{1, 2, 0} // example 2, then example 3, then example 1
	for i, w := range want {
		if datasets[i].ID != mustDatasetID(t, workedExamples[w].id) {
			t.Fatalf("position %d = %x, want %s", i, datasets[i].ID, workedExamples[w].name)
		}
	}

	// Compare must give the same order as Sort.
	if got, err := Compare(client, datasets[0], datasets[1]); err != nil || got >= 0 {
		t.Fatalf("Compare(first, second) = %d, %v; want negative", got, err)
	}
	if got, err := Compare(client, datasets[1], datasets[0]); err != nil || got <= 0 {
		t.Fatalf("Compare(second, first) = %d, %v; want positive", got, err)
	}
	if got, err := Compare(client, datasets[0], datasets[0]); err != nil || got != 0 {
		t.Fatalf("Compare(same, same) = %d, %v; want 0", got, err)
	}
}

func TestUBounds(t *testing.T) {
	var zero [sha256.Size]byte
	if got := uFromHash(zero); got != math.Ldexp(1, -53) {
		t.Fatalf("all-zero hash prefix gives u = %.17g, want 2^-53", got)
	}
	var ones [sha256.Size]byte
	for i := range ones {
		ones[i] = 0xff
	}
	if got := uFromHash(ones); got != 1 {
		t.Fatalf("all-ones hash prefix gives u = %.17g, want 1", got)
	}
	for _, x := range []uint64{0, 1, 1<<uShift - 1, 1 << uShift, 1 << 53, 1<<63 - 1, 1 << 63, ^uint64(0)} {
		if got := uFromPrefix(x); !(got > 0 && got <= 1) {
			t.Fatalf("uFromPrefix(%#x) = %.17g, want in (0, 1]", x, got)
		}
	}
	client := fixedClient()
	for _, id := range randomDatasetIDs(1, 10000) {
		if got := U(client, id); !(got > 0 && got <= 1) {
			t.Fatalf("U = %.17g, want in (0, 1]", got)
		}
	}
}

func TestCompareTieBreak(t *testing.T) {
	lower := mustDatasetID(t, "0000000000000000000000000000000000000001")
	higher := mustDatasetID(t, "0000000000000000000000000000000000000002")
	if got := compareScored(higher, 1, lower, 1); got <= 0 {
		t.Fatalf("equal scores: higher ID sorts first (%d), want lower ID first", got)
	}
	if got := compareScored(lower, 1, higher, 1); got >= 0 {
		t.Fatalf("equal scores: lower ID sorts second (%d)", got)
	}
	if got := compareScored(lower, 1, higher, 2); got >= 0 {
		t.Fatalf("lower score sorts second (%d)", got)
	}

	scored := []scoredDataset{
		{id: higher, score: 1},
		{id: lower, score: 1},
		{id: lower, score: 0.5},
	}
	sortScored(scored)
	if scored[0].score != 0.5 || scored[1].id != lower || scored[2].id != higher {
		t.Fatalf("sortScored order = %+v, want score 0.5, lower ID, higher ID", scored)
	}
}

func TestWeightValidation(t *testing.T) {
	client := fixedClient()
	id := mustDatasetID(t, workedExamples[0].id)
	for _, weight := range []float64{0, -1, math.Inf(1), math.Inf(-1), math.NaN()} {
		if _, err := Score(client, id, weight); !errors.Is(err, ErrWeight) {
			t.Errorf("Score weight %v: err = %v, want ErrWeight", weight, err)
		}
		if _, err := Compare(client, Dataset{ID: id, Weight: 1}, Dataset{ID: id, Weight: weight}); !errors.Is(err, ErrWeight) {
			t.Errorf("Compare weight %v: err = %v, want ErrWeight", weight, err)
		}
	}
	for _, weight := range []float64{0.5, 1, 2, math.MaxFloat64} {
		if _, err := Score(client, id, weight); err != nil {
			t.Errorf("Score weight %v: %v", weight, err)
		}
	}

	original := []Dataset{{ID: id, Weight: 1}, {ID: id, Weight: -1}}
	before := append([]Dataset(nil), original...)
	if err := Sort(client, original); !errors.Is(err, ErrWeight) {
		t.Fatalf("Sort with bad weight: err = %v, want ErrWeight", err)
	}
	for i := range original {
		if original[i] != before[i] {
			t.Fatalf("Sort changed input on error: %v", original)
		}
	}
}

func TestScoreIndependentOfOtherDatasets(t *testing.T) {
	client := fixedClient()
	base := []Dataset{
		{ID: mustDatasetID(t, workedExamples[0].id), Weight: 1},
		{ID: mustDatasetID(t, workedExamples[1].id), Weight: 1},
		{ID: mustDatasetID(t, workedExamples[2].id), Weight: 2},
	}
	for _, id := range randomDatasetIDs(2, 10) {
		base = append(base, Dataset{ID: id, Weight: 1})
	}

	scoreBefore := make(map[DatasetID]float64, len(base))
	for _, d := range base {
		s, err := Score(client, d.ID, d.Weight)
		if err != nil {
			t.Fatal(err)
		}
		scoreBefore[d.ID] = s
	}
	baseSorted := append([]Dataset(nil), base...)
	if err := Sort(client, baseSorted); err != nil {
		t.Fatal(err)
	}

	extended := append([]Dataset(nil), base...)
	for _, id := range randomDatasetIDs(3, 500) {
		extended = append(extended, Dataset{ID: id, Weight: 1 + float64(id[0]%3)})
	}
	if err := Sort(client, extended); err != nil {
		t.Fatal(err)
	}
	for _, d := range base {
		s, err := Score(client, d.ID, d.Weight)
		if err != nil {
			t.Fatal(err)
		}
		if s != scoreBefore[d.ID] {
			t.Fatalf("score of %x changed from %.17g to %.17g", d.ID, scoreBefore[d.ID], s)
		}
	}

	// Removing every other dataset leaves the relative order of the rest.
	var gotBase []DatasetID
	for _, d := range extended {
		if _, ok := scoreBefore[d.ID]; ok {
			gotBase = append(gotBase, d.ID)
		}
	}
	if len(gotBase) != len(baseSorted) {
		t.Fatalf("found %d base datasets, want %d", len(gotBase), len(baseSorted))
	}
	for i := range gotBase {
		if gotBase[i] != baseSorted[i].ID {
			t.Fatalf("relative order changed at %d: %x, want %x", i, gotBase[i], baseSorted[i].ID)
		}
	}
}

func TestUUniform(t *testing.T) {
	const (
		n       = 100000
		buckets = 100
		seed    = 11
	)
	client := fixedClient()
	counts := make([]int, buckets)
	var sum float64
	for _, id := range randomDatasetIDs(seed, n) {
		u := U(client, id)
		sum += u
		b := int(u * buckets)
		if b == buckets { // u = 1 belongs in the last bucket
			b--
		}
		counts[b]++
	}

	// Each bucket is Binomial(n, 1/100): mean 1000 and standard deviation
	// sqrt(100000*0.01*0.99) ≈ 31.46. The tolerance is 4 standard deviations,
	// about ±12.6% per bucket. The mean's standard deviation is
	// sqrt(1/(12n)) ≈ 0.000913, so 0.004 is about 4.4 standard deviations.
	// A fixed seed makes both checks deterministic: they cannot flake.
	const bucketTolerance = 126
	minCount, maxCount := counts[0], counts[0]
	for i, got := range counts {
		if got < minCount {
			minCount = got
		}
		if got > maxCount {
			maxCount = got
		}
		if diff := got - n/buckets; diff < -bucketTolerance || diff > bucketTolerance {
			t.Fatalf("bucket %d has %d values, want %d ± %d", i, got, n/buckets, bucketTolerance)
		}
	}
	mean := sum / n
	t.Logf("mean u = %.6f; bucket counts range %d..%d (want %d ± %d)", mean, minCount, maxCount, n/buckets, bucketTolerance)
	if math.Abs(mean-0.5) > 0.004 {
		t.Fatalf("mean u = %.6f, want 0.5 ± 0.004", mean)
	}
}

func TestEqualWeightPicks(t *testing.T) {
	const (
		clients  = 1000
		datasets = 100
		best     = 10
	)
	clientIDs := randomClientIDs(21, clients)
	ids := randomDatasetIDs(22, datasets)
	picks := make(map[DatasetID]int, datasets)
	for _, client := range clientIDs {
		candidates := make([]Dataset, datasets)
		for i, id := range ids {
			candidates[i] = Dataset{ID: id, Weight: 1}
		}
		if err := Sort(client, candidates); err != nil {
			t.Fatal(err)
		}
		for _, d := range candidates[:best] {
			picks[d.ID]++
		}
	}

	// For one dataset, each client's top 10 is a uniform 10-subset, so picks
	// are Binomial(1000, 0.1): mean 100, standard deviation
	// sqrt(1000*0.1*0.9) ≈ 9.49. The tolerance is 4 standard deviations,
	// about ±38 picks. A fixed seed makes the result deterministic.
	const tolerance = 38
	minPicks, maxPicks := picks[ids[0]], picks[ids[0]]
	for _, id := range ids {
		got := picks[id]
		if got < minPicks {
			minPicks = got
		}
		if got > maxPicks {
			maxPicks = got
		}
		if diff := got - clients*best/datasets; diff < -tolerance || diff > tolerance {
			t.Fatalf("dataset %x picked %d times, want %d ± %d", id, got, clients*best/datasets, tolerance)
		}
	}
	t.Logf("picks per dataset range %d..%d (want %d ± %d)", minPicks, maxPicks, clients*best/datasets, tolerance)
}

func TestWeightDoublesPicks(t *testing.T) {
	const (
		clients  = 1000
		datasets = 100
		best     = 10
		special  = 0
	)
	clientIDs := randomClientIDs(31, clients)
	ids := randomDatasetIDs(32, datasets)
	specialPicks := 0
	ordinaryPicks := 0
	for _, client := range clientIDs {
		candidates := make([]Dataset, datasets)
		for i, id := range ids {
			weight := 1.0
			if i == special {
				weight = 2
			}
			candidates[i] = Dataset{ID: id, Weight: weight}
		}
		if err := Sort(client, candidates); err != nil {
			t.Fatal(err)
		}
		for _, d := range candidates[:best] {
			if d.ID == ids[special] {
				specialPicks++
			} else {
				ordinaryPicks++
			}
		}
	}

	// Weighted rendezvous with one weight-2 dataset and 99 weight-1 datasets
	// gives the special dataset about 1.91 times an ordinary dataset's top-10
	// picks, not exactly twice: inclusion in a top-k is not exactly
	// proportional to weight. With 1000 clients the ratio's standard deviation
	// is about 0.13, so [1.5, 2.5] is roughly ±4 standard deviations around 2.
	// The fixed seed makes the check deterministic.
	ordinaryAverage := float64(ordinaryPicks) / (datasets - 1)
	ratio := float64(specialPicks) / ordinaryAverage
	t.Logf("weight-2 picks = %d, ordinary average = %.2f, ratio = %.3f", specialPicks, ordinaryAverage, ratio)
	if ratio < 1.5 || ratio > 2.5 {
		t.Fatalf("weight-2 dataset picked %d times, ordinary average %.2f: ratio %.3f, want in [1.5, 2.5]",
			specialPicks, ordinaryAverage, ratio)
	}
}

func TestRescueJoinBoundaries(t *testing.T) {
	client := fixedClient()
	id := mustDatasetID(t, workedExamples[0].id)
	for _, day := range []int{-100, -1, 0} {
		if RescueJoin(client, id, day) {
			t.Fatalf("day %d joins, want never", day)
		}
		if rescueJoinK(1, day) {
			t.Fatalf("rescueJoinK day %d joins, want never", day)
		}
	}
	for _, day := range []int{100, 101, 1000} {
		if !RescueJoin(client, id, day) {
			t.Fatalf("day %d does not join, want always", day)
		}
		if !rescueJoinK(1, day) {
			t.Fatalf("rescueJoinK day %d does not join, want always", day)
		}
	}

	// The exact integer comparison must accept the boundary value and reject
	// the next point in the 53-bit u space.
	for _, day := range []int{1, 12, 25, 50, 75, 99} {
		limit := uint64(day) * uScale / 100 // floor(day * 2^53 / 100)
		if !rescueJoinK(limit, day) {
			t.Errorf("day %d: k = %d (on the boundary) does not join", day, limit)
		}
		if rescueJoinK(limit+1, day) {
			t.Errorf("day %d: k = %d (one past the boundary) joins", day, limit+1)
		}
	}
	if !rescueJoinK(1<<51, 25) { // u = 0.25 exactly
		t.Error("u = 0.25 does not join on day 25")
	}
	if rescueJoinK(1<<51+1, 25) {
		t.Error("u just above 0.25 joins on day 25")
	}
	if !rescueJoinK(uScale, 100) { // u = 1
		t.Error("u = 1 does not join on day 100")
	}
}

func TestRescueRampShare(t *testing.T) {
	const (
		clients = 100000
		seed    = 41
	)
	clientIDs := randomClientIDs(seed, clients)
	id := mustDatasetID(t, "0000000000000000000000000000000000000001")
	for _, day := range []int{1, 10, 25, 50, 75, 99} {
		joined := 0
		for _, client := range clientIDs {
			if RescueJoin(client, id, day) {
				joined++
			}
		}
		// For uniform u, joining is Bernoulli(day/100), so the count has
		// mean clients*day/100 and standard deviation
		// sqrt(clients*p*(1-p)). The tolerance is 4 standard deviations;
		// the fixed seed makes it deterministic.
		p := float64(day) / 100
		want := float64(clients) * p
		tolerance := 4 * math.Sqrt(float64(clients)*p*(1-p))
		if diff := math.Abs(float64(joined) - want); diff > tolerance {
			t.Errorf("day %d: %d of %d joined (%.3f%%), want %.0f ± %.1f", day, joined, clients, 100*float64(joined)/clients, want, tolerance)
		} else {
			t.Logf("day %d: %d of %d joined (%.3f%%), want %.0f ± %.1f", day, joined, clients, 100*float64(joined)/clients, want, tolerance)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	client := fixedClient()
	ids := randomDatasetIDs(51, 100)
	base := make([]Dataset, len(ids))
	for i, id := range ids {
		base[i] = Dataset{ID: id, Weight: 1 + float64(i%3)}
	}
	want := append([]Dataset(nil), base...)
	if err := Sort(client, want); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for g := 0; g < cap(errs); g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				got := append([]Dataset(nil), base...)
				if err := Sort(client, got); err != nil {
					errs <- err
					return
				}
				for j := range got {
					if got[j] != want[j] {
						errs <- errors.New("concurrent Sort gave a different order")
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

var benchmarkSink float64

func benchmarkScore(b *testing.B, n int) {
	client := fixedClient()
	ids := randomDatasetIDs(61, n)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var sum float64
		for _, id := range ids {
			score, err := Score(client, id, 1)
			if err != nil {
				b.Fatal(err)
			}
			sum += score
		}
		benchmarkSink = sum
	}
}

func BenchmarkScore10000(b *testing.B) {
	benchmarkScore(b, 10000)
}

func BenchmarkScore1000000(b *testing.B) {
	benchmarkScore(b, 1000000)
}
