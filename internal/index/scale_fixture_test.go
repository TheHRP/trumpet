package index_test

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/place"
)

// TOOT-78's benchmark fixture is deliberately test-only. The seed, keys and
// dataset bytes are fixed so every run and every machine sees the same index.
const (
	scaleSeed       = uint64(0x544f4f543738) // "TOOT78"
	scaleBudget     = int64(200_000_000_000)
	scalePolicyText = "TOOT-78 benchmark policy: public data only.\n"
	scaleEntries    = 5 // three retires and two deletes after the adds
)

var (
	scaleNow = time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)

	scaleCollections = []string{
		"books", "audio", "video", "software",
		"images", "maps", "newspapers", "journals",
		"letters", "photographs", "datasets", "websites",
		"music", "speeches", "films", "other",
	}
)

type scaleIdentity struct {
	root      keys.RootStatement
	address   keys.FeedAddress
	operator  keys.Key
	feed      keys.Key
	policy    []byte
	statement keys.Statement
}

type scaleDatasetSpec struct {
	id         string
	name       string
	size       int64
	collection string
	weight     int64
}

type scaleFixtureMeta struct {
	N               int    `json:"n"`
	Adds            int    `json:"adds"`
	Entries         int    `json:"entries"`
	Segments        int    `json:"segments"`
	IndexBytes      int64  `json:"index_bytes"`
	IndexAllocated  int64  `json:"index_allocated_bytes"`
	DatasetBytes    int64  `json:"dataset_bytes"`
	RootID          string `json:"root_id"`
	Address         string `json:"address"`
	GeneratorSeed   uint64 `json:"generator_seed"`
	GeneratorFormat int    `json:"generator_format"`
	Validated       bool   `json:"validated"`
}

func scaleKey(tb testing.TB, role string) keys.Key {
	tb.Helper()
	seed := sha256.Sum256([]byte("TOOT-78/key/" + role))
	key, err := keys.NewFromSeed(seed[:])
	if err != nil {
		tb.Fatalf("derive %s key: %v", role, err)
	}
	return key
}

func newScaleIdentity(tb testing.TB) scaleIdentity {
	tb.Helper()
	operator := scaleKey(tb, "operator")
	feed := scaleKey(tb, "feed")
	policy := []byte(scalePolicyText)
	policyHash := sha256.Sum256(policy)

	trusteeList := make([]ed25519.PublicKey, 0, keys.RootTrusteeCount)
	for i := 0; i < keys.RootTrusteeCount; i++ {
		trusteeList = append(trusteeList, scaleKey(tb, fmt.Sprintf("trustee-%d", i)).PublicKey())
	}
	root, err := keys.NewRootStatement(trusteeList, operator.PublicKey(), "open", policyHash[:])
	if err != nil {
		tb.Fatalf("NewRootStatement: %v", err)
	}
	address, err := keys.NewFeedAddressFromRoot(root, feed.PublicKey())
	if err != nil {
		tb.Fatalf("NewFeedAddressFromRoot: %v", err)
	}
	rootID := root.StatementID()
	statement, err := keys.NewFeedKeyStatement(rootID, 1, rootID, feed.PublicKey())
	if err != nil {
		tb.Fatalf("NewFeedKeyStatement: %v", err)
	}
	statement, err = statement.AddSignatureChecked(operator)
	if err != nil {
		tb.Fatalf("sign feed-key statement: %v", err)
	}
	return scaleIdentity{
		root:      root,
		address:   address,
		operator:  operator,
		feed:      feed,
		policy:    policy,
		statement: statement,
	}
}

func scaleDigest(i int, domain byte) [sha256.Size]byte {
	var input [17]byte
	binary.LittleEndian.PutUint64(input[0:8], scaleSeed)
	binary.LittleEndian.PutUint64(input[8:16], uint64(i))
	input[16] = domain
	return sha256.Sum256(input[:])
}

func scaleDatasetAt(i int) (scaleDatasetSpec, error) {
	if i < 0 {
		return scaleDatasetSpec{}, fmt.Errorf("negative dataset index %d", i)
	}
	collection := scaleCollections[i%len(scaleCollections)]
	sequence := i/len(scaleCollections) + 1
	if sequence > 999999 {
		return scaleDatasetSpec{}, fmt.Errorf("dataset index %d exceeds the torrent-name sequence", i)
	}
	idDigest := scaleDigest(i, 1)
	valueDigest := scaleDigest(i, 2)
	size := int64(1_000_000) + int64(binary.LittleEndian.Uint64(valueDigest[0:8])%9_999_000_001)
	weight := int64(1) + int64(binary.LittleEndian.Uint64(valueDigest[8:16])%3)
	return scaleDatasetSpec{
		id:         hex.EncodeToString(idDigest[:20]),
		name:       fmt.Sprintf("%s-%06d", collection, sequence),
		size:       size,
		collection: collection,
		weight:     weight,
	}, nil
}

func scaleRetireIndexes(n int) []int {
	return []int{n / 7, 2 * n / 7, 3 * n / 7}
}

func scaleDeleteIndexes(n int) []int {
	return []int{4 * n / 7, 5 * n / 7}
}

func scaleClientID() place.ClientID {
	return place.ClientID(scaleDigest(0, 3))
}

func scaleMetaPath(dir string) string {
	return filepath.Join(filepath.Dir(dir), filepath.Base(dir)+".json")
}

func readScaleFixtureMeta(dir string) (scaleFixtureMeta, bool) {
	data, err := os.ReadFile(scaleMetaPath(dir))
	if err != nil {
		return scaleFixtureMeta{}, false
	}
	var meta scaleFixtureMeta
	if json.Unmarshal(data, &meta) != nil || meta.GeneratorFormat != 1 || meta.GeneratorSeed != scaleSeed || meta.N < 1 {
		return scaleFixtureMeta{}, false
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return scaleFixtureMeta{}, false
	}
	return meta, true
}

func scaleWriteFile(tb testing.TB, name string, data []byte) {
	tb.Helper()
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		tb.Fatalf("create %s: %v", name, err)
	}
	for len(data) > 0 {
		n, err := file.Write(data)
		if err != nil {
			_ = file.Close()
			tb.Fatalf("write %s: %v", name, err)
		}
		if n <= 0 {
			_ = file.Close()
			tb.Fatalf("write %s: short write", name)
		}
		data = data[n:]
	}
	if err := file.Close(); err != nil {
		tb.Fatalf("close %s: %v", name, err)
	}
}

// buildScaleFixture writes a complete version-1 index directory without
// holding the whole log in memory. It builds in a sibling temporary
// directory and moves it into place only after the production verifier
// accepts it, so an interrupted or changed generator never leaves a
// half-written fixture behind. Metadata is written only after validation.
// A fixture made by an older revision without the validated marker is
// verified once and upgraded in place.
func buildScaleFixture(tb testing.TB, dir string, n int) scaleFixtureMeta {
	tb.Helper()
	if n < 7 {
		tb.Fatalf("scale fixture needs at least 7 datasets, got %d", n)
	}
	if meta, ok := readScaleFixtureMeta(dir); ok {
		if meta.N != n {
			tb.Fatalf("fixture %s has N=%d, want %d", dir, meta.N, n)
		}
		if !meta.Validated {
			meta = validateScaleFixture(tb, dir, meta)
			writeScaleFixtureMeta(tb, dir, meta)
		}
		return meta
	}

	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		tb.Fatalf("mkdir fixture parent: %v", err)
	}
	temporary, err := os.MkdirTemp(parent, "."+filepath.Base(dir)+".tmp-")
	if err != nil {
		tb.Fatalf("create temporary fixture: %v", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(temporary)
		}
	}()

	meta := writeScaleFixture(tb, temporary, n)
	if err := os.RemoveAll(dir); err != nil {
		tb.Fatalf("replace old fixture directory: %v", err)
	}
	if err := os.Rename(temporary, dir); err != nil {
		tb.Fatalf("install generated fixture: %v", err)
	}
	committed = true
	writeScaleFixtureMeta(tb, dir, meta)
	return meta
}

func writeScaleFixture(tb testing.TB, dir string, n int) scaleFixtureMeta {
	tb.Helper()
	if err := os.MkdirAll(filepath.Join(dir, index.IndexSegmentsDirectory), 0o755); err != nil {
		tb.Fatalf("mkdir segments: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, index.IndexKeyStatementsDirectory), 0o755); err != nil {
		tb.Fatalf("mkdir key statements: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, index.IndexPaddingDirectory), 0o755); err != nil {
		tb.Fatalf("mkdir padding: %v", err)
	}

	identity := newScaleIdentity(tb)
	rootBytes := identity.root.Bytes()
	statementBytes := identity.statement.Bytes()
	if len(rootBytes) == 0 || len(statementBytes) == 0 {
		tb.Fatal("fixed root or key statement has no encoding")
	}
	scaleWriteFile(tb, filepath.Join(dir, index.IndexRootFile), rootBytes)
	scaleWriteFile(tb, filepath.Join(dir, index.IndexPolicyFile), identity.policy)
	statementPath := filepath.Join(dir, filepath.FromSlash(index.KeyStatementPath(identity.statement)))
	scaleWriteFile(tb, statementPath, statementBytes)

	meta := scaleFixtureMeta{
		N:               n,
		Adds:            n,
		Entries:         n + scaleEntries,
		RootID:          identity.root.StatementID(),
		Address:         identity.address.String(),
		GeneratorSeed:   scaleSeed,
		GeneratorFormat: 1,
	}
	blockBytes := int64(len(rootBytes) + len(identity.policy) + len(statementBytes))
	previous := meta.RootID
	pending := make([]index.Entry, 0, index.MaxSegmentEntries)

	flush := func() {
		if len(pending) == 0 {
			return
		}
		encoded, err := index.EncodeSegment(pending)
		if err != nil {
			tb.Fatalf("EncodeSegment %d: %v", meta.Segments+1, err)
		}
		meta.Segments++
		name := index.SegmentFileName(meta.Segments)
		if name == "" {
			tb.Fatalf("segment number %d is outside the format", meta.Segments)
		}
		scaleWriteFile(tb, filepath.Join(dir, index.IndexSegmentsDirectory, name), encoded)
		blockBytes += int64(len(encoded))
		pending = make([]index.Entry, 0, index.MaxSegmentEntries)
	}
	appendEntry := func(entry index.Entry) {
		pending = append(pending, entry)
		if len(pending) == index.MaxSegmentEntries {
			flush()
		}
	}

	for i := 0; i < n; i++ {
		spec, err := scaleDatasetAt(i)
		if err != nil {
			tb.Fatal(err)
		}
		entry, err := index.NewAdd(previous, spec.id, spec.name, spec.size, spec.collection, spec.weight, identity.feed)
		if err != nil {
			tb.Fatalf("NewAdd %d: %v", i, err)
		}
		previous = entry.Hash()
		meta.DatasetBytes += spec.size
		appendEntry(entry)
	}
	for _, i := range scaleRetireIndexes(n) {
		spec, _ := scaleDatasetAt(i)
		entry, err := index.NewRetire(previous, spec.id, identity.operator)
		if err != nil {
			tb.Fatalf("NewRetire for dataset %d: %v", i, err)
		}
		previous = entry.Hash()
		appendEntry(entry)
	}
	for _, i := range scaleDeleteIndexes(n) {
		spec, _ := scaleDatasetAt(i)
		entry, err := index.NewDelete(previous, spec.id, identity.operator)
		if err != nil {
			tb.Fatalf("NewDelete for dataset %d: %v", i, err)
		}
		previous = entry.Hash()
		appendEntry(entry)
	}
	flush()

	paddingPath := filepath.Join(dir, filepath.FromSlash(index.DirectoryPaddingPath(meta.Segments, 1)))
	scaleWriteFile(tb, paddingPath, make([]byte, scaleExpectedPaddingLength(blockBytes)))

	meta = validateScaleFixture(tb, dir, meta)
	return meta
}

func validateScaleFixture(tb testing.TB, dir string, meta scaleFixtureMeta) scaleFixtureMeta {
	tb.Helper()
	identity := newScaleIdentity(tb)
	verified, err := index.VerifyDirectory(identity.address, dir, index.VerifyDirectoryOptions{Now: scaleNow})
	if err != nil {
		tb.Fatalf("validate fixture: %v", err)
	}
	if !verified.KeySet.OK() {
		tb.Fatalf("validate fixture key set: %v", verified.KeySet.Err)
	}
	if len(verified.Ignored) != 0 {
		tb.Fatalf("validate fixture ignored %d items: %+v", len(verified.Ignored), verified.Ignored)
	}
	if len(verified.Log.Entries) != meta.Entries {
		tb.Fatalf("validate fixture entries = %d, want %d", len(verified.Log.Entries), meta.Entries)
	}
	if len(verified.Log.Segments) != meta.Segments {
		tb.Fatalf("validate fixture segments = %d, want %d", len(verified.Log.Segments), meta.Segments)
	}
	if err := checkScaleFixturePadding(dir, meta); err != nil {
		tb.Fatalf("validate fixture padding: %v", err)
	}
	meta.Validated = true
	meta.IndexBytes, meta.IndexAllocated = scaleDirectoryUsage(dir)
	return meta
}

func writeScaleFixtureMeta(tb testing.TB, dir string, meta scaleFixtureMeta) {
	tb.Helper()
	encodedMeta, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		tb.Fatalf("marshal fixture metadata: %v", err)
	}
	if err := os.WriteFile(scaleMetaPath(dir), append(encodedMeta, '\n'), 0o644); err != nil {
		tb.Fatalf("write fixture metadata: %v", err)
	}
}

func scaleExpectedPaddingLength(blockBytes int64) int {
	return index.PaddingLength(int(blockBytes % index.IndexPieceSize))
}

func checkScaleFixturePadding(dir string, meta scaleFixtureMeta) error {
	var blockBytes int64
	paddingFiles := make(map[string]int64)
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if relative == index.PaddingDirectory || strings.HasPrefix(relative, index.PaddingDirectory+"/") {
			paddingFiles[relative] = info.Size()
			return nil
		}
		blockBytes += info.Size()
		return nil
	})
	if err != nil {
		return err
	}
	expectedPath := index.DirectoryPaddingPath(meta.Segments, 1)
	expectedSize := int64(scaleExpectedPaddingLength(blockBytes))
	if len(paddingFiles) != 1 {
		return fmt.Errorf("padding files = %d, want only %s", len(paddingFiles), expectedPath)
	}
	actualSize, exists := paddingFiles[expectedPath]
	if !exists {
		return fmt.Errorf("padding file %s is missing", expectedPath)
	}
	if actualSize != expectedSize {
		return fmt.Errorf("padding file %s has %d bytes, want %d", expectedPath, actualSize, expectedSize)
	}
	return nil
}

func scaleVerifyDirectory(tb testing.TB, dir string) index.DirectoryVerification {
	tb.Helper()
	identity := newScaleIdentity(tb)
	verified, err := index.VerifyDirectory(identity.address, dir, index.VerifyDirectoryOptions{Now: scaleNow})
	if err != nil {
		tb.Fatalf("VerifyDirectory: %v", err)
	}
	if !verified.KeySet.OK() {
		tb.Fatalf("key set: %v", verified.KeySet.Err)
	}
	return verified
}

func scaleFill(state index.LogState, indexBytes int64) place.FillResult {
	return place.Fill(place.FillInput{
		ClientID:   scaleClientID(),
		Datasets:   state.Datasets,
		Budget:     scaleBudget,
		Reserve:    place.ReserveFor(scaleBudget),
		IndexBytes: indexBytes,
	})
}

func TestScaleFixture(t *testing.T) {
	root := os.Getenv("TRUMPET_BENCH_ROOT")
	n := scaleEnvInt(t, "TRUMPET_BENCH_N")
	if root == "" || n == 0 {
		t.Skip("set TRUMPET_BENCH_ROOT and TRUMPET_BENCH_N to generate a benchmark fixture")
	}
	dir := scaleFixtureDir(root, n)
	meta := buildScaleFixture(t, dir, n)
	t.Logf("fixture N=%d entries=%d segments=%d index=%d bytes (%d allocated) datasets=%d bytes", meta.N, meta.Entries, meta.Segments, meta.IndexBytes, meta.IndexAllocated, meta.DatasetBytes)
}

func TestScalePaddingLengthLargeBlock(t *testing.T) {
	const blockBytes = int64(3_500_000_000)
	want := index.PaddingLength(int(blockBytes % index.IndexPieceSize))
	if got := scaleExpectedPaddingLength(blockBytes); got != want {
		t.Fatalf("padding length for %d-byte block = %d, want %d", blockBytes, got, want)
	}
	if want <= 0 || want > index.IndexPieceSize {
		t.Fatalf("padding length %d is outside 1..%d", want, index.IndexPieceSize)
	}
}

func TestScaleFixtureRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index-10005")
	meta := buildScaleFixture(t, dir, 10005)
	verified := scaleVerifyDirectory(t, dir)
	if got, want := len(verified.Log.Entries), meta.Entries; got != want {
		t.Fatalf("entries = %d, want %d", got, want)
	}
	if got, want := len(verified.Log.Segments), meta.Segments; got != want {
		t.Fatalf("segments = %d, want %d", got, want)
	}
	if len(verified.Ignored) != 0 {
		t.Fatalf("verification ignored %d items: %+v", len(verified.Ignored), verified.Ignored)
	}
	state := index.FoldLog(verified.Log)
	if len(state.Issues) != 0 {
		t.Fatalf("fold issues: %+v", state.Issues)
	}
	if got, want := len(state.Datasets), meta.Adds; got != want {
		t.Fatalf("dataset rows = %d, want %d", got, want)
	}
	if got, want := len(state.Listed()), meta.Adds-scaleEntries; got != want {
		t.Fatalf("listed = %d, want %d", got, want)
	}
	fill := scaleFill(state, meta.IndexBytes)
	if got, want := fill.CandidateNo, meta.Adds-scaleEntries; got != want {
		t.Fatalf("candidates = %d, want %d", got, want)
	}
	if len(fill.Wanted) == 0 {
		t.Fatal("fill wanted no datasets")
	}
}
