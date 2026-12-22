package index

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	local27Trustee4SeedHex = "e00d9d33459b1729b18bb36a5ea65770813b0be7af5141d3b5dc17a989f9ea09"
	local27Trustee5SeedHex = "780f30a9741af316742f9c534908bb5285b3a7a167a2a209bf71dcbeef8dce4e"
)

const local27RootStatement = `trumpet-root 1
trustee=fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka trustee=n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a trustee=6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa trustee=qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta trustee=btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq operator=3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q class=open policy=5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga
`

const local27Statement1 = `trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=1 previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=new-feed-key feed-key=ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q 3gnvfev3hqhzlfey6z4tv6g3gkcaktmkxpnyf76hfk2sainaia7o54b5v46y3rih76kqq3lhxubxweytig3uo6ngfk7cjgw5r7llqdq
`

const local27Statement2 = `trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=2 previous=x4i32lllmqpogmz2pbrwmr732dhxjlfikhn74qbojplu5pdl5e6a kind=new-feed-key feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q fl5dlm4jzlwyk6rdgxb7x6xppgpahx4bu6m7iqp4q2ixdbz627gisucszt3p2uuuw3qisncjcyxdorvoyehtnkrb3fxgznlrndxjsda
`

func local27KeySet(t *testing.T) keys.KeySet {
	t.Helper()
	return keys.KeySet{
		FeedKey:     testPublic(t, feedKey2SeedHex),
		OperatorKey: testPublic(t, operatorSeedHex),
		TrusteeKeys: []ed25519.PublicKey{
			testPublic(t, trustee1SeedHex),
			testPublic(t, trustee2SeedHex),
			testPublic(t, trustee3SeedHex),
			testPublic(t, local27Trustee4SeedHex),
			testPublic(t, local27Trustee5SeedHex),
		},
		FeedKeyHistory: []keys.FeedKeyTerm{
			{
				FeedKey:  testPublic(t, feedKey1SeedHex),
				Sequence: 1,
				Anchor:   workedRootID,
			},
			{
				FeedKey:  testPublic(t, feedKey2SeedHex),
				Sequence: 2,
				Anchor:   workedHashes[5],
			},
		},
	}
}

func local27ResolverKeySet(t *testing.T) keys.KeySet {
	t.Helper()
	root, err := keys.ParseRootStatement([]byte(local27RootStatement))
	if err != nil {
		t.Fatalf("ParseRootStatement: %v", err)
	}
	if got := root.StatementID(); got != workedRootID {
		t.Fatalf("root Statement ID = %q, want %q", got, workedRootID)
	}
	statement1, err := keys.ParseStatement([]byte(local27Statement1))
	if err != nil {
		t.Fatalf("ParseStatement 1: %v", err)
	}
	statement2, err := keys.ParseStatement([]byte(local27Statement2))
	if err != nil {
		t.Fatalf("ParseStatement 2: %v", err)
	}
	now := time.Unix(1700000000, 0).UTC()
	set := keys.ResolveKeySet(root, []keys.ObservedStatement{
		{Statement: statement2, FirstSeen: now.Add(time.Minute)},
		{Statement: statement1, FirstSeen: now},
	}, now.Add(time.Hour))
	if set.Err != nil {
		t.Fatalf("ResolveKeySet: %v", set.Err)
	}
	if len(set.Ignored) != 0 {
		t.Fatalf("resolver ignored statements: %+v", set.Ignored)
	}
	return set
}

func local27WriteWorkedSegments(t *testing.T, groups ...[]Entry) string {
	t.Helper()
	root := t.TempDir()
	for i, group := range groups {
		if err := WriteIndexSegment(root, i+1, group); err != nil {
			t.Fatalf("WriteIndexSegment %d: %v", i+1, err)
		}
	}
	return root
}

func TestLocalTOOT27WorkedLogAcrossTwoSegmentsVerifies(t *testing.T) {
	entries := parseWorkedEntries(t)
	root := local27WriteWorkedSegments(t, entries[:4], entries[4:])

	log, err := VerifyLog(root, workedRootID, local27ResolverKeySet(t))
	if err != nil {
		t.Fatalf("VerifyLog: %v", err)
	}
	if !log.Valid || !log.OK() {
		t.Fatalf("log is not valid: %+v", log.Err)
	}
	if len(log.Entries) != len(entries) {
		t.Fatalf("entries = %d, want %d", len(log.Entries), len(entries))
	}
	if len(log.Ignored) != 0 {
		t.Fatalf("ignored = %v, want none", log.Ignored)
	}
	if log.Head != workedHashes[len(workedHashes)-1] {
		t.Fatalf("head = %q, want %q", log.Head, workedHashes[len(workedHashes)-1])
	}
	if len(log.Segments) != 2 || len(log.Segments[0].Entries) != 4 || len(log.Segments[1].Entries) != 5 {
		t.Fatalf("segments = %+v", log.Segments)
	}
	for i, status := range log.EntryInfo {
		if !status.Authorized || status.Ignored {
			t.Errorf("entry %d status = %+v, want authorised", i+1, status)
		}
		if status.Position != i+1 || status.Hash != workedHashes[i] {
			t.Errorf("entry %d status position/hash = %d/%q", i+1, status.Position, status.Hash)
		}
	}

	// The reader exposes the exact bytes it was given.
	segmentBytes, err := os.ReadFile(filepath.Join(root, "segments", "000001"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(segmentBytes, []byte(SegmentHeader+"\n")) {
		t.Fatalf("segment header = %q", segmentBytes)
	}
	readBack, err := ReadIndexSegment(root, 1)
	if err != nil {
		t.Fatalf("ReadIndexSegment: %v", err)
	}
	for i := range readBack {
		if !bytes.Equal(readBack[i].Encode(), entries[i].Encode()) {
			t.Errorf("entry %d did not round-trip byte for byte", i+1)
		}
	}
}

func TestLocalTOOT27SegmentWriterRefusesToReplace(t *testing.T) {
	entries := parseWorkedEntries(t)
	root := local27WriteWorkedSegments(t, entries[:1])
	path := filepath.Join(root, "segments", "000001")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteIndexSegment(root, 1, entries[1:2]); !errors.Is(err, ErrSegmentExists) {
		t.Fatalf("second write error = %v, want ErrSegmentExists", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("existing segment changed after refused write")
	}
}

func TestLocalTOOT27SegmentDamageIsRejectedAtTheRightEntry(t *testing.T) {
	entries := parseWorkedEntries(t)
	newRoot := func(t *testing.T) string {
		t.Helper()
		return local27WriteWorkedSegments(t, entries[:2], entries[2:5], entries[5:])
	}

	t.Run("edited body breaks the next entry", func(t *testing.T) {
		root := newRoot(t)
		path := filepath.Join(root, "segments", "000002")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		old := []byte("name=demo-000003 size=4096")
		if !bytes.Contains(data, old) {
			// Entry 3 in the worked vector is a retire; change a dataset digit
			// that is present in every body instead.
			old = []byte("dataset=0000000000000000000000000000000000000001")
			if !bytes.Contains(data, old) {
				t.Fatal("cannot find editable entry body")
			}
		}
		edited := bytes.Replace(data, old, append(append([]byte(nil), old[:len(old)-1]...), '2'), 1)
		if err := os.WriteFile(path, edited, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = ReadLog(root, workedRootID)
		var chainErr *ChainError
		if !errors.As(err, &chainErr) {
			t.Fatalf("error = %v, want ChainError", err)
		}
		// Entry 3 changed; entry 4 is the first whose previous no longer
		// matches, so the chain reports position 4.
		if chainErr.Position != 4 {
			t.Fatalf("chain break position = %d, want 4", chainErr.Position)
		}
	})

	t.Run("truncated mid-line", func(t *testing.T) {
		root := newRoot(t)
		path := filepath.Join(root, "segments", "000002")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data[:len(data)/2], 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = ReadLog(root, workedRootID)
		var segmentErr *SegmentError
		if !errors.As(err, &segmentErr) {
			t.Fatalf("error = %v, want SegmentError", err)
		}
		if !errors.Is(err, ErrSegmentTruncated) {
			t.Fatalf("error = %v, want ErrSegmentTruncated", err)
		}
		if segmentErr.Position != 4 {
			t.Fatalf("truncation position = %d, want 4", segmentErr.Position)
		}
	})

	t.Run("missing middle segment", func(t *testing.T) {
		root := newRoot(t)
		if err := os.Remove(filepath.Join(root, "segments", "000002")); err != nil {
			t.Fatal(err)
		}
		_, err := ReadLog(root, workedRootID)
		if !errors.Is(err, ErrSegmentMissing) {
			t.Fatalf("error = %v, want ErrSegmentMissing", err)
		}
		var segmentErr *SegmentError
		if !errors.As(err, &segmentErr) || segmentErr.Position != 3 {
			t.Fatalf("missing segment error = %#v, want position 3", segmentErr)
		}
	})

	t.Run("reordered segments", func(t *testing.T) {
		root := newRoot(t)
		dir := filepath.Join(root, "segments")
		if err := os.Rename(filepath.Join(dir, "000001"), filepath.Join(dir, "tmp")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "000002"), filepath.Join(dir, "000001")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "tmp"), filepath.Join(dir, "000002")); err != nil {
			t.Fatal(err)
		}
		_, err := ReadLog(root, workedRootID)
		var chainErr *ChainError
		if !errors.As(err, &chainErr) || chainErr.Position != 1 {
			t.Fatalf("reordered error = %v, want chain break at entry 1", err)
		}
	})
}

func TestLocalTOOT27UnauthorizedEntriesAreIgnoredAndChainContinues(t *testing.T) {
	feed := testKey(t, feedKey1SeedHex)
	operator := testKey(t, operatorSeedHex)
	set := local27KeySet(t)
	set.FeedKeyHistory = set.FeedKeyHistory[:1]
	set.FeedKey = testPublic(t, feedKey1SeedHex)

	e1, err := NewAdd(workedRootID, "0000000000000000000000000000000000000001", "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	// An add signed by the operator is not authorised.
	e2, err := NewAdd(e1.Hash(), "0000000000000000000000000000000000000002", "demo-000002", 1, "demo", 1, operator)
	if err != nil {
		t.Fatal(err)
	}
	// A delete signed by the feed key is not authorised.
	e3, err := NewDelete(e2.Hash(), "0000000000000000000000000000000000000001", feed)
	if err != nil {
		t.Fatal(err)
	}
	e4, err := NewRetire(e3.Hash(), "0000000000000000000000000000000000000001", operator)
	if err != nil {
		t.Fatal(err)
	}
	// An unknown kind is parseable, carried and ignored.
	unknownRaw := testEntryWithBody(testBodyForLine("previous="+e4.Hash()+" kind=future"), feed)
	e5, err := ParseEntry([]byte(unknownRaw))
	if err != nil {
		t.Fatalf("parse unknown kind: %v", err)
	}
	e6, err := NewVoid(e5.Hash(), e4.Hash(), operator)
	if err != nil {
		t.Fatal(err)
	}

	root := local27WriteWorkedSegments(t, []Entry{e1, e2, e3, e4, e5, e6})
	log, err := VerifyLog(root, workedRootID, set)
	if err != nil {
		t.Fatalf("VerifyLog: %v", err)
	}
	if !log.Valid {
		t.Fatal("log with unauthorized but parseable entries should remain valid")
	}
	if len(log.Entries) != 6 || log.Head != e6.Hash() {
		t.Fatalf("entries/head = %d/%q, want 6/%q", len(log.Entries), log.Head, e6.Hash())
	}
	if len(log.Ignored) != 3 {
		t.Fatalf("ignored = %v, want entries 2, 3 and 5", log.Ignored)
	}
	wantPositions := []int{2, 3, 5}
	for i, ignored := range log.Ignored {
		if ignored.Position != wantPositions[i] {
			t.Errorf("ignored[%d] position = %d, want %d", i, ignored.Position, wantPositions[i])
		}
		if ignored.Reason == "" {
			t.Errorf("ignored[%d] has no reason", i)
		}
	}
	if !strings.Contains(log.Ignored[0].Reason, "add") || !strings.Contains(log.Ignored[0].Reason, "not authorised") {
		t.Errorf("operator-signed add reason = %q", log.Ignored[0].Reason)
	}
	if !strings.Contains(log.Ignored[1].Reason, "delete") || !strings.Contains(log.Ignored[1].Reason, "not authorised") {
		t.Errorf("feed-signed delete reason = %q", log.Ignored[1].Reason)
	}
	for _, position := range []int{1, 4, 6} {
		status, _ := log.StatusAt(position)
		if !status.Authorized || status.Ignored {
			t.Errorf("entry %d status = %+v, want authorised", position, status)
		}
	}
}

func TestLocalTOOT27OldFeedKeyValidOnlyThroughReplacementAnchor(t *testing.T) {
	feed1 := testKey(t, feedKey1SeedHex)
	feed2 := testKey(t, feedKey2SeedHex)
	set := local27KeySet(t)

	e1, err := NewAdd(workedRootID, "0000000000000000000000000000000000000001", "demo-000001", 1, "demo", 1, feed1)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := NewAdd(e1.Hash(), "0000000000000000000000000000000000000002", "demo-000002", 1, "demo", 1, feed1)
	if err != nil {
		t.Fatal(err)
	}
	e3, err := NewAdd(e2.Hash(), "0000000000000000000000000000000000000003", "demo-000003", 1, "demo", 1, feed1)
	if err != nil {
		t.Fatal(err)
	}
	e4, err := NewAdd(e3.Hash(), "0000000000000000000000000000000000000004", "demo-000004", 1, "demo", 1, feed2)
	if err != nil {
		t.Fatal(err)
	}
	set.FeedKeyHistory = []keys.FeedKeyTerm{
		{FeedKey: testPublic(t, feedKey1SeedHex), Sequence: 1, Anchor: workedRootID},
		{FeedKey: testPublic(t, feedKey2SeedHex), Sequence: 2, Anchor: e2.Hash()},
	}

	root := local27WriteWorkedSegments(t, []Entry{e1, e2, e3, e4})
	log, err := VerifyLog(root, workedRootID, set)
	if err != nil {
		t.Fatalf("VerifyLog: %v", err)
	}
	if len(log.Ignored) != 1 || log.Ignored[0].Position != 3 {
		t.Fatalf("ignored = %v, want only entry 3", log.Ignored)
	}
	for _, position := range []int{1, 2, 4} {
		status, _ := log.StatusAt(position)
		if !status.Authorized {
			t.Errorf("entry %d should be authorised, status = %+v", position, status)
		}
	}
}

func TestLocalTOOT27MissingKeyAnchorRejectsCandidate(t *testing.T) {
	entries := parseWorkedEntries(t)
	set := local27KeySet(t)
	set.FeedKeyHistory[1].Anchor = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	root := local27WriteWorkedSegments(t, entries[:2])
	_, err := VerifyLog(root, workedRootID, set)
	if !errors.Is(err, ErrInvalidKeyAnchor) {
		t.Fatalf("error = %v, want ErrInvalidKeyAnchor", err)
	}
	var keyErr *KeyHistoryError
	if !errors.As(err, &keyErr) || keyErr.Term != 2 {
		t.Fatalf("error = %#v, want key history term 2", keyErr)
	}
}

func TestLocalTOOT27AppendOnlyCheck(t *testing.T) {
	entries := parseWorkedEntries(t)
	held := Log{
		RootID:       workedRootID,
		StartingHash: workedRootID,
		Entries:      append([]Entry(nil), entries[:3]...),
		Head:         entries[2].Hash(),
	}

	t.Run("same entries accepted", func(t *testing.T) {
		candidate := Log{StartingHash: workedRootID, Entries: append([]Entry(nil), entries[:3]...)}
		if err := CheckAppendOnly(held, candidate); err != nil {
			t.Fatalf("equal log rejected: %v", err)
		}
	})

	t.Run("append accepted", func(t *testing.T) {
		candidate := Log{StartingHash: workedRootID, Entries: append([]Entry(nil), entries...)}
		if err := CheckAppendOnly(held, candidate); err != nil {
			t.Fatalf("append-only candidate rejected: %v", err)
		}
		result := CompareLogs(held, candidate)
		if !result.Accepted || result.CommonEntries != 3 || result.LastCommon.Hash() != entries[2].Hash() {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("truncation rejected", func(t *testing.T) {
		candidate := Log{StartingHash: workedRootID, Entries: append([]Entry(nil), entries[:2]...)}
		err := CheckAppendOnly(held, candidate)
		var appendErr *AppendOnlyError
		if !errors.As(err, &appendErr) {
			t.Fatalf("error = %v, want AppendOnlyError", err)
		}
		if appendErr.LastCommonPosition != 2 || appendErr.LastCommon.Hash() != entries[1].Hash() {
			t.Fatalf("last common = position %d hash %q", appendErr.LastCommonPosition, appendErr.LastCommon.Hash())
		}
		if appendErr.FirstDifferingPosition != 3 || appendErr.CandidateHasEntry {
			t.Fatalf("first difference = %+v", appendErr)
		}
		if appendErr.FirstDiffering.Hash() != entries[2].Hash() {
			t.Fatalf("first differing hash = %q, want %q", appendErr.FirstDiffering.Hash(), entries[2].Hash())
		}
	})

	t.Run("altered held entry rejected", func(t *testing.T) {
		candidateEntries := append([]Entry(nil), entries[:3]...)
		candidateEntries[1] = entries[4]
		candidate := Log{StartingHash: workedRootID, Entries: candidateEntries}
		result := CompareLogs(held, candidate)
		if result.Accepted {
			t.Fatal("altered candidate accepted")
		}
		if result.LastCommonPosition != 1 || result.FirstDifferingPosition != 2 {
			t.Fatalf("positions = last common %d, first difference %d", result.LastCommonPosition, result.FirstDifferingPosition)
		}
		if !result.CandidateHasEntry || result.CandidateEntry.Hash() != entries[4].Hash() {
			t.Fatalf("candidate difference = %q", result.CandidateEntry.Hash())
		}
	})

	t.Run("reordered entries rejected", func(t *testing.T) {
		candidate := Log{StartingHash: workedRootID, Entries: []Entry{entries[0], entries[2], entries[1]}}
		result := CompareLogs(held, candidate)
		if result.Accepted || result.FirstDifferingPosition != 2 {
			t.Fatalf("reordered result = %+v", result)
		}
	})

	t.Run("new signature changes held bytes", func(t *testing.T) {
		resigned, err := entries[0].Sign(testKey(t, operatorSeedHex))
		if err != nil {
			t.Fatal(err)
		}
		candidate := Log{StartingHash: workedRootID, Entries: []Entry{resigned, entries[1], entries[2]}}
		result := CompareLogs(held, candidate)
		if result.Accepted || result.LastCommonPosition != 0 || result.FirstDifferingPosition != 1 {
			t.Fatalf("re-signed result = %+v", result)
		}
	})
}

func TestLocalTOOT27PropertyTruncationsAndEditsAreNeverExtensions(t *testing.T) {
	entries := parseWorkedEntries(t)
	held := Log{
		RootID:       workedRootID,
		StartingHash: workedRootID,
		Entries:      append([]Entry(nil), entries...),
		Head:         entries[len(entries)-1].Hash(),
	}
	random := rand.New(rand.NewSource(27))

	for trial := 0; trial < 150; trial++ {
		candidateEntries := append([]Entry(nil), entries...)
		switch trial % 3 {
		case 0:
			// A random proper prefix, including the empty log.
			cut := random.Intn(len(candidateEntries))
			candidateEntries = candidateEntries[:cut]
		case 1:
			// Flip one byte in one entry's body or signature. Keep only
			// mutations that still parse: they are valid candidate entries,
			// just not the held bytes.
			at := random.Intn(len(candidateEntries))
			raw := []byte(candidateEntries[at].Encode())
			editAt := random.Intn(len(raw))
			old := raw[editAt]
			replacement := byte('A')
			if old == replacement {
				replacement = 'B'
			}
			raw[editAt] = replacement
			edited, err := ParseEntry(raw)
			if err != nil {
				continue
			}
			candidateEntries[at] = edited
		case 2:
			// Swap two different entries.
			i := random.Intn(len(candidateEntries))
			j := random.Intn(len(candidateEntries))
			if i == j {
				continue
			}
			candidateEntries[i], candidateEntries[j] = candidateEntries[j], candidateEntries[i]
		}

		candidate := Log{
			RootID:       workedRootID,
			StartingHash: workedRootID,
			Entries:      candidateEntries,
		}
		// Guard against the rare mutation that leaves bytes unchanged.
		if len(candidateEntries) == len(held.Entries) {
			same := true
			for i := range candidateEntries {
				if !bytes.Equal(candidateEntries[i].Encode(), held.Entries[i].Encode()) {
					same = false
					break
				}
			}
			if same {
				continue
			}
		}
		if IsAppendOnly(held, candidate) {
			t.Fatalf("trial %d: candidate that drops or changes a held entry was accepted", trial)
		}
	}
}

func TestLocalTOOT27EmptyLogAndAppend(t *testing.T) {
	feed := testKey(t, feedKey1SeedHex)
	set := local27KeySet(t)
	set.FeedKeyHistory = set.FeedKeyHistory[:1]
	set.FeedKey = testPublic(t, feedKey1SeedHex)

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "segments"), 0o755); err != nil {
		t.Fatal(err)
	}
	empty, err := VerifyLog(root, workedRootID, set)
	if err != nil {
		t.Fatalf("empty VerifyLog: %v", err)
	}
	if !empty.Valid || len(empty.Entries) != 0 || empty.Head != workedRootID {
		t.Fatalf("empty log = %+v", empty)
	}

	e1, err := NewAdd(workedRootID, "0000000000000000000000000000000000000001", "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := NewRetire(e1.Hash(), "0000000000000000000000000000000000000001", testKey(t, operatorSeedHex))
	if err != nil {
		t.Fatal(err)
	}
	if err := Append(root, workedRootID, []Entry{e1, e2}, set); err != nil {
		t.Fatalf("Append first batch: %v", err)
	}
	log, err := VerifyLog(root, workedRootID, set)
	if err != nil {
		t.Fatalf("VerifyLog after append: %v", err)
	}
	if len(log.Segments) != 1 || len(log.Entries) != 2 || log.Head != e2.Hash() {
		t.Fatalf("after first append = %d segments, %d entries, head %q", len(log.Segments), len(log.Entries), log.Head)
	}

	e3, err := NewVoid(e2.Hash(), e2.Hash(), testKey(t, operatorSeedHex))
	if err != nil {
		t.Fatal(err)
	}
	if err := Append(root, workedRootID, []Entry{e3}, set); err != nil {
		t.Fatalf("Append second batch: %v", err)
	}
	log, err = VerifyLog(root, workedRootID, set)
	if err != nil {
		t.Fatalf("VerifyLog after second append: %v", err)
	}
	if len(log.Segments) != 2 || len(log.Entries) != 3 || log.Head != e3.Hash() {
		t.Fatalf("after second append = %d segments, %d entries, head %q", len(log.Segments), len(log.Entries), log.Head)
	}

	wrong, err := NewRetire(e1.Hash(), "0000000000000000000000000000000000000001", testKey(t, operatorSeedHex))
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir(filepath.Join(root, "segments"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Append(root, workedRootID, []Entry{wrong}, set); err == nil {
		t.Fatal("append with wrong first previous succeeded")
	}
	after, err := os.ReadDir(filepath.Join(root, "segments"))
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("failed append wrote a segment: before %d, after %d", len(before), len(after))
	}
}

func TestLocalTOOT27AppendIntoDirectoryWithoutSegmentsSubdir(t *testing.T) {
	feed := testKey(t, feedKey1SeedHex)
	root := t.TempDir()
	e1, err := NewAdd(workedRootID, "0000000000000000000000000000000000000001", "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := Append(root, workedRootID, []Entry{e1}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	log, err := ReadLog(root, workedRootID)
	if err != nil {
		t.Fatalf("VerifyLog: %v", err)
	}
	if len(log.Entries) != 1 || log.Head != e1.Hash() {
		t.Fatalf("entries/head = %d/%q", len(log.Entries), log.Head)
	}
	if _, err := os.Stat(filepath.Join(root, "000001")); err != nil {
		t.Fatalf("segment written in direct segment directory: %v", err)
	}
}

func TestLocalTOOT27TruncatedSegmentReturnsCompletePrefix(t *testing.T) {
	entries := parseWorkedEntries(t)
	root := t.TempDir()
	path := filepath.Join(root, "000001")
	if err := WriteSegmentFile(path, entries[:3]); err != nil {
		t.Fatalf("WriteSegmentFile: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("middle of the second entry", func(t *testing.T) {
		cut := len(SegmentHeader) + 1 + len(entries[0].Encode()) + len(entries[1].Encode())/2
		if err := os.WriteFile(path, data[:cut], 0o644); err != nil {
			t.Fatal(err)
		}
		prefix, err := ReadSegment(path)
		if err == nil {
			t.Fatal("truncated segment read succeeded")
		}
		var segmentErr *SegmentError
		if !errors.As(err, &segmentErr) || !errors.Is(err, ErrSegmentTruncated) {
			t.Fatalf("error = %#v, want SegmentError ErrSegmentTruncated", err)
		}
		if len(prefix) != 1 || segmentErr.Position != 2 {
			t.Fatalf("prefix/position = %d/%d, want 1/2", len(prefix), segmentErr.Position)
		}
		_, err = ReadLog(root, workedRootID)
		if !errors.As(err, &segmentErr) || segmentErr.Position != 2 {
			t.Fatalf("ReadLog error = %#v, want absolute position 2", err)
		}
	})

	t.Run("partial next magic line", func(t *testing.T) {
		cut := len(SegmentHeader) + 1 + len(entries[0].Encode())
		truncated := append(append([]byte(nil), data[:cut]...), []byte("trumpet-ent")...)
		if err := os.WriteFile(path, truncated, 0o644); err != nil {
			t.Fatal(err)
		}
		prefix, err := ReadSegment(path)
		var segmentErr *SegmentError
		if !errors.As(err, &segmentErr) {
			t.Fatalf("error = %v, want SegmentError", err)
		}
		if len(prefix) != 1 || segmentErr.Position != 2 {
			t.Fatalf("prefix/position = %d/%d, want 1/2", len(prefix), segmentErr.Position)
		}
	})

	t.Run("header only then partial entry", func(t *testing.T) {
		if err := os.WriteFile(path, []byte(SegmentHeader+"\ntrumpet-ent"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := ReadSegment(path)
		var segmentErr *SegmentError
		if !errors.As(err, &segmentErr) || segmentErr.Position != 1 {
			t.Fatalf("error = %#v, want position 1", err)
		}
	})
}

func TestLocalTOOT27InvalidSegmentFileNameIsRejected(t *testing.T) {
	entries := parseWorkedEntries(t)
	root := t.TempDir()
	encoded, err := EncodeSegment(entries[:1])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "000000"), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ReadLog(root, workedRootID)
	if !errors.Is(err, ErrInvalidSegmentNumber) {
		t.Fatalf("error = %v, want ErrInvalidSegmentNumber", err)
	}
}

func TestLocalTOOT27AppendCanDiscoverTheStartingHash(t *testing.T) {
	feed := testKey(t, feedKey1SeedHex)
	root := t.TempDir()
	e1, err := NewAdd(workedRootID, "0000000000000000000000000000000000000001", "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := NewRetire(e1.Hash(), "0000000000000000000000000000000000000001", testKey(t, operatorSeedHex))
	if err != nil {
		t.Fatal(err)
	}
	if err := Append(root, []Entry{e1}); err != nil {
		t.Fatalf("Append without starting hash: %v", err)
	}
	if err := Append(root, []Entry{e2}); err != nil {
		t.Fatalf("second Append without starting hash: %v", err)
	}
	log, err := ReadLog(root, workedRootID)
	if err != nil {
		t.Fatalf("ReadLog: %v", err)
	}
	if len(log.Entries) != 2 || log.Head != e2.Hash() {
		t.Fatalf("entries/head = %d/%q, want 2/%q", len(log.Entries), log.Head, e2.Hash())
	}
}

func TestLocalTOOT27AppendOnlyIgnoresSegmentBoundaries(t *testing.T) {
	entries := parseWorkedEntries(t)
	first := local27WriteWorkedSegments(t, entries[:2], entries[2:7], entries[7:])
	second := local27WriteWorkedSegments(t, entries[:5], entries[5:])
	set := local27ResolverKeySet(t)

	held, err := VerifyLog(first, workedRootID, set)
	if err != nil {
		t.Fatalf("VerifyLog first layout: %v", err)
	}
	candidate, err := VerifyLog(second, workedRootID, set)
	if err != nil {
		t.Fatalf("VerifyLog second layout: %v", err)
	}
	if err := CheckAppendOnly(held, candidate); err != nil {
		t.Fatalf("same entries with different segment boundaries rejected: %v", err)
	}
}

func TestLocalTOOT27AppendSplitsAtTenThousandEntries(t *testing.T) {
	root := t.TempDir()
	entries := make([]Entry, 0, MaxSegmentEntries+1)
	previous := workedRootID
	for i := 0; i < MaxSegmentEntries+1; i++ {
		line := "previous=" + previous + " kind=add dataset=0000000000000000000000000000000000000001 name=demo-000001 size=1 collection=demo weight=1"
		entry, err := ParseBodyLine([]byte(line))
		if err != nil {
			t.Fatalf("ParseBodyLine %d: %v", i+1, err)
		}
		entries = append(entries, entry)
		previous = entry.Hash()
	}
	if err := Append(root, workedRootID, entries); err != nil {
		t.Fatalf("Append: %v", err)
	}
	log, err := ReadLog(root, workedRootID)
	if err != nil {
		t.Fatalf("ReadLog: %v", err)
	}
	if len(log.Segments) != 2 {
		t.Fatalf("segments = %d, want 2", len(log.Segments))
	}
	if len(log.Segments[0].Entries) != MaxSegmentEntries || len(log.Segments[1].Entries) != 1 {
		t.Fatalf("segment sizes = %d, %d", len(log.Segments[0].Entries), len(log.Segments[1].Entries))
	}
	if len(log.Entries) != MaxSegmentEntries+1 || log.Head != entries[len(entries)-1].Hash() {
		t.Fatalf("entries/head = %d/%q", len(log.Entries), log.Head)
	}
}

func TestLocalTOOT27WriteIndexSegmentInfersNextNumber(t *testing.T) {
	entries := parseWorkedEntries(t)
	root := t.TempDir()
	if err := WriteIndexSegment(root, entries[:2]); err != nil {
		t.Fatalf("WriteIndexSegment first: %v", err)
	}
	if err := WriteIndexSegment(root, entries[2:4]); err != nil {
		t.Fatalf("WriteIndexSegment second: %v", err)
	}
	log, err := ReadLog(root, workedRootID)
	if err != nil {
		t.Fatalf("ReadLog: %v", err)
	}
	if len(log.Segments) != 2 || len(log.Entries) != 4 || log.Head != entries[3].Hash() {
		t.Fatalf("segments/entries/head = %d/%d/%q", len(log.Segments), len(log.Entries), log.Head)
	}
}
