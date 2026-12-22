package index_test

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
)

// The three sizes with measurements are the default. Ten million is
// available explicitly with TRUMPET_BENCH_N=10000000 or
// `make bench BENCH_SIZES=10000000` on a machine with enough memory.
var scaleBenchmarkSizes = []int{10_000, 100_000, 1_000_000}

var scaleBenchmarkOps = []string{"verify", "fold", "fill", "incremental"}

var scaleSink any

type scalePreparedCase struct {
	run        func() error
	indexBytes int64
	indexAlloc int64
	cleanup    func()
}

type scaleResult struct {
	N              int    `json:"n"`
	Op             string `json:"op"`
	Hardware       string `json:"hardware,omitempty"`
	GOOS           string `json:"goos"`
	GOARCH         string `json:"goarch"`
	GoVersion      string `json:"go_version"`
	Hostname       string `json:"hostname"`
	CPUs           int    `json:"cpus"`
	WallNS         int64  `json:"wall_ns"`
	AllocBytes     uint64 `json:"alloc_bytes"`
	Allocs         uint64 `json:"allocs"`
	PeakRSSBytes   int64  `json:"peak_rss_bytes"`
	IndexBytes     int64  `json:"index_bytes"`
	IndexAllocated int64  `json:"index_allocated_bytes"`
}

func scaleEnvInt(tb testing.TB, name string) int {
	tb.Helper()
	text := os.Getenv(name)
	if text == "" {
		return 0
	}
	value, err := strconv.Atoi(text)
	if err != nil || value < 0 {
		tb.Fatalf("%s=%q is not a non-negative integer", name, text)
	}
	return value
}

func scaleRoot(tb testing.TB) string {
	tb.Helper()
	root := os.Getenv("TRUMPET_BENCH_ROOT")
	if root == "" {
		tb.Fatal("TRUMPET_BENCH_ROOT is not set")
	}
	return root
}

func scaleFixtureDir(root string, n int) string {
	return filepath.Join(root, "fixtures", fmt.Sprintf("index-%d", n))
}

// BenchmarkIndexScale is the entry point. With no environment it runs all
// sizes and all four cases, which is intentionally a long command. make
// bench invokes one case per process so the OS peak RSS belongs to that
// case's benchmark process. TRUMPET_BENCH_N and TRUMPET_BENCH_OP select one
// case; TRUMPET_BENCH_ROOT holds the reusable fixtures and result files.
func BenchmarkIndexScale(b *testing.B) {
	if os.Getenv("TRUMPET_BENCH_ROOT") == "" {
		root, err := os.MkdirTemp("", "trumpet-scale-bench-")
		if err != nil {
			b.Fatal(err)
		}
		defer os.RemoveAll(root)
		if err := os.Setenv("TRUMPET_BENCH_ROOT", root); err != nil {
			b.Fatal(err)
		}
		defer os.Unsetenv("TRUMPET_BENCH_ROOT")
	}

	n := scaleEnvInt(b, "TRUMPET_BENCH_N")
	op := os.Getenv("TRUMPET_BENCH_OP")
	switch {
	case n != 0 && op != "":
		b.Run(fmt.Sprintf("%s/N=%d", op, n), func(b *testing.B) {
			scaleRunBenchmark(b, n, op)
		})
	case n != 0:
		for _, op := range scaleBenchmarkOps {
			b.Run(fmt.Sprintf("%s/N=%d", op, n), func(b *testing.B) {
				scaleRunBenchmark(b, n, op)
			})
		}
	case op != "":
		for _, n := range scaleBenchmarkSizes {
			b.Run(fmt.Sprintf("%s/N=%d", op, n), func(b *testing.B) {
				scaleRunBenchmark(b, n, op)
			})
		}
	default:
		for _, n := range scaleBenchmarkSizes {
			for _, op := range scaleBenchmarkOps {
				b.Run(fmt.Sprintf("%s/N=%d", op, n), func(b *testing.B) {
					scaleRunBenchmark(b, n, op)
				})
			}
		}
	}
}

func scaleRunBenchmark(b *testing.B, n int, op string) {
	b.StopTimer()
	prepared, err := scalePrepareCase(b, n, op)
	if err != nil {
		b.Fatalf("prepare %s N=%d: %v", op, n, err)
	}
	if prepared.cleanup != nil {
		defer prepared.cleanup()
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	b.ResetTimer()
	b.StartTimer()
	start := time.Now()
	for i := 0; i < b.N; i++ {
		if err := prepared.run(); err != nil {
			b.StopTimer()
			b.Fatalf("%s N=%d: %v", op, n, err)
		}
	}
	elapsed := time.Since(start)
	b.StopTimer()
	runtime.ReadMemStats(&after)

	iterations := uint64(b.N)
	if iterations == 0 {
		iterations = 1
	}
	result := scaleResult{
		N:              n,
		Op:             op,
		Hardware:       os.Getenv("TRUMPET_BENCH_HARDWARE"),
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		GoVersion:      runtime.Version(),
		Hostname:       scaleHostname(),
		CPUs:           runtime.NumCPU(),
		WallNS:         elapsed.Nanoseconds() / int64(iterations),
		AllocBytes:     (after.TotalAlloc - before.TotalAlloc) / iterations,
		Allocs:         (after.Mallocs - before.Mallocs) / iterations,
		PeakRSSBytes:   scalePeakRSSBytes(),
		IndexBytes:     prepared.indexBytes,
		IndexAllocated: prepared.indexAlloc,
	}

	// These custom metrics make the standard `go test -bench` line carry
	// the same numbers as the summary table written below.
	b.ReportMetric(float64(result.PeakRSSBytes)/(1<<20), "peak_rss_MiB")
	b.ReportMetric(float64(result.IndexBytes)/(1<<20), "index_MiB")
	b.ReportMetric(float64(result.IndexAllocated)/(1<<20), "index_disk_MiB")
	if err := writeScaleResult(result); err != nil {
		b.Fatalf("write result: %v", err)
	}
}

func scaleHostname() string {
	hostname, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return hostname
}

func writeScaleResult(result scaleResult) error {
	results := os.Getenv("TRUMPET_BENCH_RESULTS")
	if results == "" {
		results = filepath.Join(scaleRootForResults(), "results")
	}
	if err := os.MkdirAll(results, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	name := filepath.Join(results, fmt.Sprintf("%08d-%s-%s-%s-%s.json",
		result.N, scaleSafeFilePart(result.Op), scaleSafeFilePart(scaleResultHardware(result)),
		scaleSafeFilePart(result.GoVersion), scaleSafeFilePart(result.Hostname)))
	return os.WriteFile(name, append(data, '\n'), 0o644)
}

func scaleResultHardware(result scaleResult) string {
	if result.Hardware != "" {
		return result.Hardware
	}
	return result.GOOS + "/" + result.GOARCH
}

func scaleSafeFilePart(text string) string {
	text = strings.ToLower(text)
	var b strings.Builder
	dash := false
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if b.Len() > 0 && !dash {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "unknown"
	}
	if len(out) > 48 {
		out = out[:48]
	}
	return out
}

func scaleRootForResults() string {
	if root := os.Getenv("TRUMPET_BENCH_ROOT"); root != "" {
		return root
	}
	return os.TempDir()
}

func scalePrepareCase(tb testing.TB, n int, op string) (scalePreparedCase, error) {
	root := scaleRoot(tb)
	dir := scaleFixtureDir(root, n)
	meta := buildScaleFixture(tb, dir, n)
	identity := newScaleIdentity(tb)

	switch op {
	case "verify":
		return scalePreparedCase{
			indexBytes: meta.IndexBytes,
			indexAlloc: meta.IndexAllocated,
			run: func() error {
				verified, err := index.VerifyDirectory(identity.address, dir, index.VerifyDirectoryOptions{Now: scaleNow})
				if err != nil {
					return err
				}
				if len(verified.Log.Entries) != meta.Entries {
					return fmt.Errorf("verified entries = %d, want %d", len(verified.Log.Entries), meta.Entries)
				}
				if !verified.KeySet.OK() {
					return fmt.Errorf("verified key set: %v", verified.KeySet.Err)
				}
				if len(verified.Ignored) != 0 {
					return fmt.Errorf("verification ignored %d items", len(verified.Ignored))
				}
				scaleSink = verified
				return nil
			},
		}, nil

	case "fold":
		log := scaleReadLog(tb, dir, meta, true)
		return scalePreparedCase{
			indexBytes: meta.IndexBytes,
			indexAlloc: meta.IndexAllocated,
			run: func() error {
				state := index.FoldLog(log)
				if len(state.Issues) != 0 {
					return fmt.Errorf("fold produced %d issues", len(state.Issues))
				}
				if len(state.Datasets) != meta.Adds {
					return fmt.Errorf("fold rows = %d, want %d", len(state.Datasets), meta.Adds)
				}
				scaleSink = state
				return nil
			},
		}, nil

	case "fill":
		log := scaleReadLog(tb, dir, meta, true)
		state := index.FoldLog(log)
		return scalePreparedCase{
			indexBytes: meta.IndexBytes,
			indexAlloc: meta.IndexAllocated,
			run: func() error {
				result := scaleFill(state, meta.IndexBytes)
				if want := meta.Adds - scaleEntries; result.CandidateNo != want {
					return fmt.Errorf("fill candidates = %d, want %d", result.CandidateNo, want)
				}
				scaleSink = result
				return nil
			},
		}, nil

	case "incremental":
		candidateDir, _, err := scaleCloneFixture(tb, dir)
		if err != nil {
			return scalePreparedCase{}, err
		}
		heldLog := scaleReadLog(tb, dir, meta, false)
		segmentNumber := len(heldLog.Segments) + 1
		scaleAppendSegment(tb, candidateDir, segmentNumber, n, 100, heldLog.Head)
		candidateIndexBytes, _ := scaleDirectoryUsage(candidateDir)
		return scalePreparedCase{
			indexBytes: meta.IndexBytes,
			indexAlloc: meta.IndexAllocated,
			cleanup:    func() { _ = os.RemoveAll(candidateDir) },
			run: func() error {
				candidate, err := index.VerifyDirectoryExtension(candidateDir, identity.address, heldLog, index.VerifyDirectoryOptions{Now: scaleNow})
				if err != nil {
					return err
				}
				if want := meta.Entries + 100; len(candidate.Log.Entries) != want {
					return fmt.Errorf("candidate entries = %d, want %d", len(candidate.Log.Entries), want)
				}
				if !candidate.KeySet.OK() {
					return fmt.Errorf("candidate key set: %v", candidate.KeySet.Err)
				}
				if len(candidate.Ignored) != 0 {
					return fmt.Errorf("candidate verification ignored %d items", len(candidate.Ignored))
				}
				state := index.FoldLog(candidate.Log)
				result := scaleFill(state, candidateIndexBytes)
				if want := meta.Adds - scaleEntries + 100; result.CandidateNo != want {
					return fmt.Errorf("incremental candidates = %d, want %d", result.CandidateNo, want)
				}
				scaleSink = result
				return nil
			},
		}, nil
	}
	return scalePreparedCase{}, fmt.Errorf("unknown operation %q", op)
}

func scaleCloneFixture(tb testing.TB, src string) (string, func(), error) {
	tb.Helper()
	dst, err := os.MkdirTemp(filepath.Dir(src), ".incremental-")
	if err != nil {
		return "", nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dst)
		}
	}()
	err = filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if relative == "." {
			return nil
		}
		target := filepath.Join(dst, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("fixture has non-regular path %s", relative)
		}
		if err := os.Link(path, target); err == nil {
			return nil
		}
		return scaleCopyFile(path, target)
	})
	if err != nil {
		return "", nil, err
	}
	ok = true
	return dst, func() { _ = os.RemoveAll(dst) }, nil
}

func scaleCopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func scaleReadLog(tb testing.TB, dir string, meta scaleFixtureMeta, statuses bool) index.Log {
	tb.Helper()
	log, err := index.ReadLog(dir, meta.RootID)
	if err != nil {
		tb.Fatalf("ReadLog: %v", err)
	}
	if len(log.Entries) != meta.Entries {
		tb.Fatalf("ReadLog entries = %d, want %d", len(log.Entries), meta.Entries)
	}
	if !statuses {
		return log
	}
	log.EntryInfo = make([]index.LogEntry, 0, len(log.Entries))
	position := 1
	for _, segment := range log.Segments {
		for i, entry := range segment.Entries {
			log.EntryInfo = append(log.EntryInfo, index.LogEntry{
				Entry:           entry,
				Position:        position,
				Number:          position,
				Index:           position - 1,
				Segment:         segment.Number,
				SegmentPosition: i + 1,
				Hash:            entry.Hash(),
				Authorized:      true,
			})
			position++
		}
	}
	if len(log.EntryInfo) != len(log.Entries) {
		tb.Fatalf("built %d statuses for %d entries", len(log.EntryInfo), len(log.Entries))
	}
	return log
}

func scaleAppendSegment(tb testing.TB, dir string, segmentNumber, firstIndex, count int, previous string) {
	tb.Helper()
	identity := newScaleIdentity(tb)
	entries := make([]index.Entry, 0, count)
	for i := 0; i < count; i++ {
		spec, err := scaleDatasetAt(firstIndex + i)
		if err != nil {
			tb.Fatal(err)
		}
		entry, err := index.NewAdd(previous, spec.id, spec.name, spec.size, spec.collection, spec.weight, identity.feed)
		if err != nil {
			tb.Fatalf("NewAdd incremental %d: %v", i, err)
		}
		previous = entry.Hash()
		entries = append(entries, entry)
	}
	encoded, err := index.EncodeSegment(entries)
	if err != nil {
		tb.Fatalf("EncodeSegment incremental: %v", err)
	}
	name := index.SegmentFileName(segmentNumber)
	if name == "" {
		tb.Fatalf("invalid incremental segment number %d", segmentNumber)
	}
	scaleWriteFile(tb, filepath.Join(dir, index.IndexSegmentsDirectory, name), encoded)
	paddingPath := filepath.Join(dir, filepath.FromSlash(index.DirectoryPaddingPath(segmentNumber, 1)))
	scaleWriteFile(tb, paddingPath, make([]byte, index.PaddingLength(len(encoded))))
}

type scaleProvenance struct {
	hardware  string
	goos      string
	goarch    string
	goVersion string
}

func TestScaleIncrementalRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index-10005")
	meta := buildScaleFixture(t, dir, 10005)
	identity := newScaleIdentity(t)
	held, err := index.VerifyDirectory(identity.address, dir, index.VerifyDirectoryOptions{Now: scaleNow})
	if err != nil {
		t.Fatalf("verify base fixture: %v", err)
	}
	candidateDir, cleanup, err := scaleCloneFixture(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	segmentNumber := len(held.Log.Segments) + 1
	scaleAppendSegment(t, candidateDir, segmentNumber, meta.N, 100, held.Log.Head)
	candidateIndexBytes, _ := scaleDirectoryUsage(candidateDir)
	candidate, err := index.VerifyDirectoryExtension(candidateDir, identity.address, held.Log, index.VerifyDirectoryOptions{Now: scaleNow})
	if err != nil {
		t.Fatalf("verify extended fixture: %v", err)
	}
	if !candidate.KeySet.OK() {
		t.Fatalf("candidate key set: %v", candidate.KeySet.Err)
	}
	if len(candidate.Ignored) != 0 {
		t.Fatalf("candidate verification ignored %d items: %+v", len(candidate.Ignored), candidate.Ignored)
	}
	if got, want := len(candidate.Log.Entries), meta.Entries+100; got != want {
		t.Fatalf("candidate entries = %d, want %d", got, want)
	}
	state := index.FoldLog(candidate.Log)
	if len(state.Issues) != 0 {
		t.Fatalf("candidate fold issues: %+v", state.Issues)
	}
	fill := scaleFill(state, candidateIndexBytes)
	if got, want := fill.CandidateNo, meta.Adds-scaleEntries+100; got != want {
		t.Fatalf("candidate count = %d, want %d", got, want)
	}
}

func TestScaleReport(t *testing.T) {
	root := os.Getenv("TRUMPET_BENCH_ROOT")
	if root == "" {
		t.Skip("set TRUMPET_BENCH_ROOT to print benchmark results")
	}
	resultsDir := os.Getenv("TRUMPET_BENCH_RESULTS")
	if resultsDir == "" {
		resultsDir = filepath.Join(root, "results")
	}
	paths, err := filepath.Glob(filepath.Join(resultsDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Skipf("no benchmark results in %s", resultsDir)
	}
	results := make([]scaleResult, 0, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var result scaleResult
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		results = append(results, result)
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].N != results[j].N {
			return results[i].N < results[j].N
		}
		return scaleOpRank(results[i].Op) < scaleOpRank(results[j].Op)
	})
	groups := make(map[scaleProvenance][]scaleResult)
	order := make([]scaleProvenance, 0, 1)
	hardwareOverride := os.Getenv("TRUMPET_BENCH_HARDWARE")
	for _, result := range results {
		hardware := result.Hardware
		if hardware == "" {
			hardware = hardwareOverride
		}
		if hardware == "" {
			hardware = result.GOOS + "/" + result.GOARCH
		}
		key := scaleProvenance{
			hardware:  hardware,
			goos:      result.GOOS,
			goarch:    result.GOARCH,
			goVersion: result.GoVersion,
		}
		if _, exists := groups[key]; !exists {
			order = append(order, key)
		}
		groups[key] = append(groups[key], result)
	}
	for _, key := range order {
		group := groups[key]
		fmt.Printf("\nTOOT-78 summary: hardware %s, %s/%s, %s\n", key.hardware, key.goos, key.goarch, key.goVersion)
		fmt.Printf("Sizes: wall = benchmark time per operation; alloc = allocated bytes per operation; peak RSS = process high-water mark (includes fixture setup); index disk = allocated directory bytes.\n\n")
		fmt.Println("| datasets | operation | wall | allocated | allocs | peak RSS | index files | index disk |")
		fmt.Println("| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: |")
		for _, result := range group {
			name := result.Op
			switch name {
			case "fill":
				name = "score+fill"
			case "incremental":
				name = "incremental full"
			}
			fmt.Printf("| %d | %s | %s | %.1f MiB | %d | %.1f MiB | %.1f MiB | %.1f MiB |\n",
				result.N, name, time.Duration(result.WallNS), float64(result.AllocBytes)/(1<<20),
				result.Allocs, float64(result.PeakRSSBytes)/(1<<20),
				float64(result.IndexBytes)/(1<<20), float64(result.IndexAllocated)/(1<<20))
		}
	}
}

func scaleOpRank(op string) int {
	switch op {
	case "verify":
		return 1
	case "fold":
		return 2
	case "fill":
		return 3
	case "incremental":
		return 4
	default:
		return 5
	}
}
