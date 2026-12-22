package index

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

var dir29ImplPolicy = []byte("Carry public-domain and openly licensed works only.\n")

func dir29ImplRoot(t *testing.T) keys.RootStatement {
	t.Helper()
	root, err := keys.ParseRootStatement([]byte(local27RootStatement))
	if err != nil {
		t.Fatalf("ParseRootStatement: %v", err)
	}
	return root
}

func dir29ImplStatements(t *testing.T) []keys.Statement {
	t.Helper()
	statements := make([]keys.Statement, 0, 2)
	for _, text := range []string{local27Statement1, local27Statement2} {
		statement, err := keys.ParseStatement([]byte(text))
		if err != nil {
			t.Fatalf("ParseStatement: %v", err)
		}
		statements = append(statements, statement)
	}
	return statements
}

func dir29ImplAddress(t *testing.T, root keys.RootStatement) keys.FeedAddress {
	t.Helper()
	address, err := keys.NewFeedAddress(root.Bytes(), testPublic(t, feedKey2SeedHex))
	if err != nil {
		t.Fatalf("NewFeedAddress: %v", err)
	}
	return address
}

func dir29ImplLog(t *testing.T, groups ...[]Entry) Log {
	t.Helper()
	log := Log{
		RootID:       workedRootID,
		StartingHash: workedRootID,
		Head:         workedRootID,
		Valid:        true,
	}
	for i, entries := range groups {
		log.Segments = append(log.Segments, LogSegment{
			Number:        i + 1,
			FirstPosition: len(log.Entries) + 1,
			Entries:       append([]Entry(nil), entries...),
		})
		log.Entries = append(log.Entries, entries...)
	}
	if len(log.Entries) > 0 {
		log.Head = log.Entries[len(log.Entries)-1].Hash()
	}
	return log
}

func dir29ImplWrite(t *testing.T, dir string, root keys.RootStatement, statements []keys.Statement, log Log) DirectoryVerification {
	t.Helper()
	result, err := WriteDirectoryResult(dir, root, statements, dir29ImplPolicy, log)
	if err != nil {
		t.Fatalf("WriteDirectory: %v", err)
	}
	return result
}

func dir29ImplRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDir29ImplDirectoryRoundTrip(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	log := dir29ImplLog(t, entries[:4], entries[4:])
	address := dir29ImplAddress(t, root)
	dir := t.TempDir()

	written := dir29ImplWrite(t, dir, root, statements, log)

	for _, name := range []string{
		"root.txt",
		"policy.txt",
		"segments/000001",
		"segments/000002",
		"key-statements/1-" + statements[0].StatementID() + ".txt",
		"key-statements/2-" + statements[1].StatementID() + ".txt",
		"padding/2-2",
	} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}

	wantOrder := []string{
		"root.txt",
		"policy.txt",
		"key-statements/1-" + statements[0].StatementID() + ".txt",
		"key-statements/2-" + statements[1].StatementID() + ".txt",
		"segments/000001",
		"segments/000002",
		"padding/2-2",
	}
	if strings.Join(written.Files, "\n") != strings.Join(wantOrder, "\n") {
		t.Fatalf("file order =\n%s\nwant\n%s", strings.Join(written.Files, "\n"), strings.Join(wantOrder, "\n"))
	}

	blockBytes := len(root.Bytes()) + len(dir29ImplPolicy)
	for _, statement := range statements {
		blockBytes += len(statement.Encode())
	}
	for _, group := range [][]Entry{entries[:4], entries[4:]} {
		encoded, err := EncodeSegment(group)
		if err != nil {
			t.Fatal(err)
		}
		blockBytes += len(encoded)
	}
	wantPadding := IndexPieceSize - blockBytes%IndexPieceSize
	padding := dir29ImplRead(t, filepath.Join(dir, "padding", "2-2"))
	if len(padding) != wantPadding {
		t.Fatalf("padding length = %d, want %d", len(padding), wantPadding)
	}
	if (blockBytes+len(padding))%IndexPieceSize != 0 {
		t.Fatal("version block is not a whole number of pieces")
	}
	for _, b := range padding {
		if b != 0 {
			t.Fatal("padding is not zero-filled")
		}
	}

	verified, err := VerifyDirectory(address, dir, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatalf("VerifyDirectory: %v", err)
	}
	if verified.Class != "open" {
		t.Fatalf("class = %q, want open", verified.Class)
	}
	if !bytes.Equal(verified.Policy, dir29ImplPolicy) {
		t.Fatalf("policy = %q", verified.Policy)
	}
	if !bytes.Equal(verified.KeySet.FeedKey, testPublic(t, feedKey2SeedHex)) {
		t.Fatalf("feed key = %s", keys.EncodePublicKey(verified.KeySet.FeedKey))
	}
	if len(verified.Log.Entries) != len(entries) || verified.Log.Head != workedHashes[len(workedHashes)-1] {
		t.Fatalf("log entries/head = %d/%q", len(verified.Log.Entries), verified.Log.Head)
	}
	if len(verified.Ignored) != 0 {
		t.Fatalf("ignored = %+v", verified.Ignored)
	}
}

func TestDir29ImplWrongAddressFailsAtStepOne(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	dir := t.TempDir()
	dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:]))

	otherRoot, err := keys.NewRootStatement(
		root.TrusteeKeys,
		root.OperatorKey,
		"open",
		bytes.Repeat([]byte{1}, keys.PolicyHashSize),
	)
	if err != nil {
		t.Fatal(err)
	}
	wrongAddress, err := keys.NewFeedAddress(otherRoot.Bytes(), testPublic(t, feedKey2SeedHex))
	if err != nil {
		t.Fatal(err)
	}

	// Also make the policy invalid. Step 1 must still be the failure.
	if err := os.WriteFile(filepath.Join(dir, "policy.txt"), []byte("wrong"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = VerifyDirectory(wrongAddress, dir, time.Unix(1700000000, 0).UTC())
	if err == nil {
		t.Fatal("verification with wrong address succeeded")
	}
	if !errors.Is(err, ErrDirectoryRoot) || !strings.Contains(err.Error(), "step 1") {
		t.Fatalf("error = %v, want step 1", err)
	}
}

func TestDir29ImplRootByteChangeFailsAtStepOne(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	dir := t.TempDir()
	dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:]))
	address := dir29ImplAddress(t, root)

	raw := append([]byte(nil), root.Bytes()...)
	raw[len(raw)-2] = 'X'
	if err := os.WriteFile(filepath.Join(dir, "root.txt"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := VerifyDirectory(address, dir, time.Unix(1700000000, 0).UTC())
	if !errors.Is(err, ErrDirectoryRoot) || !errors.Is(err, ErrRootAddressMismatch) {
		t.Fatalf("error = %v, want root address mismatch", err)
	}
}

func TestDir29ImplPolicyChangeFailsAtStepTwo(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	dir := t.TempDir()
	dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:]))
	address := dir29ImplAddress(t, root)

	changed := append([]byte(nil), dir29ImplPolicy...)
	changed[0] ^= 1
	if err := os.WriteFile(filepath.Join(dir, "policy.txt"), changed, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := VerifyDirectory(address, dir, time.Unix(1700000000, 0).UTC())
	if !errors.Is(err, ErrDirectoryPolicy) || !errors.Is(err, ErrPolicyHashMismatch) {
		t.Fatalf("error = %v, want policy mismatch", err)
	}
}

func TestDir29ImplRemovedFeedKeyStatementLeavesAddsIgnored(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	dir := t.TempDir()
	dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:4], entries[4:]))
	address := dir29ImplAddress(t, root)

	if err := os.Remove(filepath.Join(dir, "key-statements", "1-"+statements[0].StatementID()+".txt")); err != nil {
		t.Fatal(err)
	}
	verified, err := VerifyDirectory(address, dir, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatalf("VerifyDirectory: %v", err)
	}
	if verified.KeySet.HasFeedKey() {
		t.Fatal("feed key is still named after its statement was removed")
	}
	addCount := 0
	for i, entry := range verified.Log.Entries {
		if entry.Kind != KindAdd {
			continue
		}
		addCount++
		status, ok := verified.Log.StatusAt(i + 1)
		if !ok || !status.Ignored {
			t.Errorf("add entry %d is not ignored: %+v", i+1, status)
		}
	}
	if addCount == 0 {
		t.Fatal("worked log has no add entries")
	}
}

func TestDir29ImplUnknownFilesAreIgnoredAndKept(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	dir := t.TempDir()
	dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:]))
	address := dir29ImplAddress(t, root)

	unknown := map[string][]byte{
		"notes.txt":                  []byte("do not trust me\n"),
		"key-statements/not-a-key":   []byte("nope\n"),
		"segments/000001.bak":        []byte("not a segment\n"),
		"padding/not-a-padding-file": []byte("x"),
	}
	for name, data := range unknown {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	verified, err := VerifyDirectory(address, dir, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatalf("VerifyDirectory: %v", err)
	}
	for name := range unknown {
		found := false
		for _, ignored := range verified.IgnoredFiles {
			if ignored == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("unknown file %q not reported in %v", name, verified.IgnoredFiles)
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Errorf("unknown file %q was removed: %v", name, err)
		}
	}
}

func TestDir29ImplSecondVersionNeverChangesOldSegments(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	dir := t.TempDir()

	dir29ImplWrite(t, dir, root, statements[:1], dir29ImplLog(t, entries[:4]))
	oldSegment := dir29ImplRead(t, filepath.Join(dir, "segments", "000001"))
	oldPadding := dir29ImplRead(t, filepath.Join(dir, "padding", "1-1"))
	oldHash := sha256.Sum256(oldSegment)

	second := dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:4], entries[4:]))
	wantOrder := []string{
		"root.txt",
		"policy.txt",
		"key-statements/1-" + statements[0].StatementID() + ".txt",
		"segments/000001",
		"padding/1-1",
		"key-statements/2-" + statements[1].StatementID() + ".txt",
		"segments/000002",
		"padding/2-2",
	}
	if strings.Join(second.Files, "\n") != strings.Join(wantOrder, "\n") {
		t.Fatalf("full file order =\n%s\nwant\n%s", strings.Join(second.Files, "\n"), strings.Join(wantOrder, "\n"))
	}
	if len(second.VersionFiles) != 3 {
		t.Fatalf("new block files = %v, want key statement, segment, padding", second.VersionFiles)
	}

	newSegment := dir29ImplRead(t, filepath.Join(dir, "segments", "000001"))
	if sha256.Sum256(newSegment) != oldHash || !bytes.Equal(newSegment, oldSegment) {
		t.Fatal("old segment bytes changed while adding a version")
	}
	if !bytes.Equal(dir29ImplRead(t, filepath.Join(dir, "padding", "1-1")), oldPadding) {
		t.Fatal("old padding changed while adding a version")
	}
	if _, err := os.Stat(filepath.Join(dir, "segments", "000002")); err != nil {
		t.Fatalf("new segment not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "key-statements", "2-"+statements[1].StatementID()+".txt")); err != nil {
		t.Fatalf("new key statement not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "padding", "2-2")); err != nil {
		t.Fatalf("new padding not written: %v", err)
	}

	verified, err := VerifyDirectory(dir29ImplAddress(t, root), dir, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatalf("VerifyDirectory: %v", err)
	}
	if len(verified.Log.Entries) != len(entries) {
		t.Fatalf("entries = %d, want %d", len(verified.Log.Entries), len(entries))
	}
}

func TestDir29ImplExtensionRejectsRewrittenHistory(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)[:1]
	feed := testKey(t, feedKey1SeedHex)
	operator := testKey(t, operatorSeedHex)
	now := time.Unix(1700000000, 0).UTC()

	e1, err := NewAdd(workedRootID, "0000000000000000000000000000000000000001", "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := NewAdd(e1.Hash(), "0000000000000000000000000000000000000002", "demo-000002", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	e3, err := NewRetire(e2.Hash(), "0000000000000000000000000000000000000002", operator)
	if err != nil {
		t.Fatal(err)
	}

	heldDir := t.TempDir()
	dir29ImplWrite(t, heldDir, root, statements, dir29ImplLog(t, []Entry{e1, e2}))
	held, err := VerifyDirectory(dir29ImplAddress(t, root), heldDir, now)
	if err != nil {
		t.Fatalf("VerifyDirectory held: %v", err)
	}

	// This candidate is internally valid, but changes entry 2.
	rewritten2, err := NewAdd(e1.Hash(), "0000000000000000000000000000000000000003", "demo-000003", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	rewritten3, err := NewRetire(rewritten2.Hash(), "0000000000000000000000000000000000000003", operator)
	if err != nil {
		t.Fatal(err)
	}
	candidateDir := t.TempDir()
	dir29ImplWrite(t, candidateDir, root, statements, dir29ImplLog(t, []Entry{e1, rewritten2, rewritten3}))

	candidate, err := VerifyDirectory(dir29ImplAddress(t, root), candidateDir, now)
	if err != nil {
		t.Fatalf("candidate does not verify on its own: %v", err)
	}
	if _, err := VerifyDirectoryExtension(dir29ImplAddress(t, root), candidateDir, held.Log, now); !errors.Is(err, ErrNotAppendOnly) {
		t.Fatalf("extension error = %v, want ErrNotAppendOnly", err)
	}

	// The genuine append is accepted by the same check.
	extensionDir := t.TempDir()
	dir29ImplWrite(t, extensionDir, root, statements, dir29ImplLog(t, []Entry{e1, e2}, []Entry{e3}))
	extension, err := VerifyDirectoryExtension(held.Log, dir29ImplAddress(t, root), extensionDir, now)
	if err != nil {
		t.Fatalf("valid extension rejected: %v", err)
	}
	if len(extension.Log.Entries) != 3 {
		t.Fatalf("extension entries = %d, want 3", len(extension.Log.Entries))
	}
	if err := CheckDirectoryExtensionLog(held.Log, candidate); !errors.Is(err, ErrNotAppendOnly) {
		t.Fatalf("candidate comparison error = %v", err)
	}
}

func TestDir29ImplVerificationDoesNotFollowSymlinksOut(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	now := time.Unix(1700000000, 0).UTC()

	t.Run("root", func(t *testing.T) {
		dir := t.TempDir()
		dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:]))
		outside := filepath.Join(t.TempDir(), "root.txt")
		if err := os.WriteFile(outside, root.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "root.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "root.txt")); err != nil {
			t.Fatal(err)
		}
		_, err := VerifyDirectory(dir29ImplAddress(t, root), dir, now)
		if !errors.Is(err, ErrUnsafeDirectoryPath) {
			t.Fatalf("error = %v, want ErrUnsafeDirectoryPath", err)
		}
	})

	t.Run("key statement", func(t *testing.T) {
		dir := t.TempDir()
		dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:]))
		outside := filepath.Join(t.TempDir(), "statement.txt")
		if err := os.WriteFile(outside, statements[0].Encode(), 0o644); err != nil {
			t.Fatal(err)
		}
		name := "1-" + statements[0].StatementID() + ".txt"
		if err := os.Remove(filepath.Join(dir, "key-statements", name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "key-statements", name)); err != nil {
			t.Fatal(err)
		}
		_, err := VerifyDirectory(dir29ImplAddress(t, root), dir, now)
		if !errors.Is(err, ErrUnsafeDirectoryPath) {
			t.Fatalf("error = %v, want ErrUnsafeDirectoryPath", err)
		}
	})

	t.Run("segment", func(t *testing.T) {
		dir := t.TempDir()
		dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:]))
		segment, err := EncodeSegment(entries[:])
		if err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(t.TempDir(), "000001")
		if err := os.WriteFile(outside, segment, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "segments", "000001")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "segments", "000001")); err != nil {
			t.Fatal(err)
		}
		_, err = VerifyDirectory(dir29ImplAddress(t, root), dir, now)
		if !errors.Is(err, ErrUnsafeDirectoryPath) {
			t.Fatalf("error = %v, want ErrUnsafeDirectoryPath", err)
		}
	})

	t.Run("unknown symlink is not followed", func(t *testing.T) {
		dir := t.TempDir()
		dir29ImplWrite(t, dir, root, statements, dir29ImplLog(t, entries[:]))
		outside := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "unknown-link")); err != nil {
			t.Fatal(err)
		}
		verified, err := VerifyDirectory(dir29ImplAddress(t, root), dir, now)
		if err != nil {
			t.Fatalf("VerifyDirectory: %v", err)
		}
		found := false
		for _, name := range verified.IgnoredFiles {
			if name == "unknown-link" {
				found = true
			}
		}
		if !found {
			t.Fatalf("unknown symlink not reported: %v", verified.IgnoredFiles)
		}
	})
}

func TestDir29ImplFirstVersionEmptyLogHasPadding(t *testing.T) {
	root := dir29ImplRoot(t)
	dir := t.TempDir()
	dir29ImplWrite(t, dir, root, nil, Log{})

	padding := dir29ImplRead(t, filepath.Join(dir, "padding", "0-0"))
	blockBytes := len(root.Bytes()) + len(dir29ImplPolicy)
	want := IndexPieceSize - blockBytes%IndexPieceSize
	if len(padding) != want {
		t.Fatalf("padding = %d, want %d", len(padding), want)
	}
	verified, err := VerifyDirectory(dir29ImplAddress(t, root), dir, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatalf("VerifyDirectory: %v", err)
	}
	if len(verified.Log.Entries) != 0 || verified.Log.Head != root.StatementID() {
		t.Fatalf("empty log = %+v", verified.Log)
	}
}

func TestDir29ImplWriterRejectsRewriteOfExistingSegment(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	entries := parseWorkedEntries(t)
	dir := t.TempDir()
	dir29ImplWrite(t, dir, root, statements[:1], dir29ImplLog(t, entries[:4]))
	before := dir29ImplRead(t, filepath.Join(dir, "segments", "000001"))

	rewritten, err := NewAdd(workedRootID, "0000000000000000000000000000000000000009", "demo-000009", 1, "demo", 1, testKey(t, feedKey1SeedHex))
	if err != nil {
		t.Fatal(err)
	}
	err = WriteDirectory(dir, root, statements[:1], dir29ImplPolicy, dir29ImplLog(t, []Entry{rewritten}))
	if !errors.Is(err, ErrDirectoryConflict) {
		t.Fatalf("error = %v, want ErrDirectoryConflict", err)
	}
	after := dir29ImplRead(t, filepath.Join(dir, "segments", "000001"))
	if !bytes.Equal(before, after) {
		t.Fatal("segment changed despite refused write")
	}
}
