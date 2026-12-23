package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
)

type toot39Identity struct {
	root       keys.RootStatement
	rootBytes  []byte
	feed       keys.Key
	operator   keys.Key
	rootPath   string
	policyPath string
	feedPath   string
	stmtPath   string
	address    keys.FeedAddress
}

func toot39Key(t *testing.T, seedByte byte) keys.Key {
	t.Helper()
	key, err := keys.NewFromSeed(bytes.Repeat([]byte{seedByte}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func toot39WriteFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func toot39IdentityFor(t *testing.T, dir string) toot39Identity {
	t.Helper()
	trustees := make([]ed25519.PublicKey, keys.RootTrusteeCount)
	for i := range trustees {
		trustees[i] = toot39Key(t, byte(i+1)).PublicKey()
	}
	operator := toot39Key(t, 6)
	feedKey := toot39Key(t, 7)
	policy := []byte("Carry public-domain works only.\n")
	policyHash := sha256.Sum256(policy)
	root, err := keys.NewRootStatement(trustees, operator.PublicKey(), "open", policyHash[:])
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), feedKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statement, err = statement.AddSignatureChecked(operator)
	if err != nil {
		t.Fatal(err)
	}
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}

	identity := toot39Identity{
		root:       root,
		rootBytes:  root.Bytes(),
		feed:       feedKey,
		operator:   operator,
		rootPath:   filepath.Join(dir, "root.txt"),
		policyPath: filepath.Join(dir, "policy.txt"),
		feedPath:   filepath.Join(dir, "feed.key"),
		stmtPath:   filepath.Join(dir, "feed-statement.txt"),
		address:    address,
	}
	toot39WriteFile(t, identity.rootPath, root.Bytes(), 0o644)
	toot39WriteFile(t, identity.policyPath, policy, 0o644)
	toot39WriteFile(t, identity.stmtPath, statement.Encode(), 0o644)
	if err := feedKey.Save(identity.feedPath); err != nil {
		t.Fatal(err)
	}
	if err := operator.Save(filepath.Join(dir, "operator.key")); err != nil {
		t.Fatal(err)
	}
	return identity
}

func toot39Run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func toot39Publish(t *testing.T, source, work string, id toot39Identity) {
	t.Helper()
	code, stdout, stderr := toot39Run(t,
		"publish", source,
		"--collection", "demo",
		"--work-dir", work,
		"--feed-key", id.feedPath,
		"--root", id.rootPath,
		"--policy", id.policyPath,
		"--key-statement", id.stmtPath,
		"--no-seed",
	)
	if code != 0 {
		t.Fatalf("publish exit = %d; stdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

func toot39Verify(t *testing.T, work string, id toot39Identity) index.DirectoryVerification {
	t.Helper()
	verified, err := index.VerifyDirectory(id.address, filepath.Join(work, "index"), time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatalf("VerifyDirectory: %v", err)
	}
	return verified
}

func TestTOOT39AppendFlagKeepsEntryOrder(t *testing.T) {
	positional, flags := reorderPublishArgs([]string{"--append", "a.entry", "b.entry", "--append", "c.entry", "--no-seed"})
	wantPositional := []string{"a.entry", "b.entry", "c.entry"}
	wantFlags := []string{"--append", "--append", "--no-seed"}
	if strings.Join(positional, ",") != strings.Join(wantPositional, ",") {
		t.Fatalf("positional = %v, want %v", positional, wantPositional)
	}
	if strings.Join(flags, ",") != strings.Join(wantFlags, ",") {
		t.Fatalf("flags = %v, want %v", flags, wantFlags)
	}
}

func TestTOOT39OnlineAppendRequiresSeedingClientBeforeWriting(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "source")
	work := filepath.Join(base, "work")
	toot39WriteFile(t, filepath.Join(source, "a.txt"), []byte("alpha\n"), 0o644)
	id := toot39IdentityFor(t, base)
	toot39Publish(t, source, work, id)
	verified := toot39Verify(t, work, id)
	target := verified.Log.State().Listed()[0]
	headPath := filepath.Join(base, "head.txt")
	if code, _, stderr := toot39Run(t, "publish", "--export-head", headPath, "--work-dir", work); code != 0 {
		t.Fatalf("export exit = %d; stderr:\n%s", code, stderr)
	}
	entryPath := filepath.Join(base, "retire.entry")
	if code, _, stderr := toot39Run(t,
		"keys", "entry", "retire",
		"--dataset", target.DatasetID,
		"--head", headPath,
		"--key", filepath.Join(base, "operator.key"),
		"--out", entryPath,
	); code != 0 {
		t.Fatalf("keys entry exit = %d; stderr:\n%s", code, stderr)
	}
	code, _, stderr := toot39Run(t, "publish", "--append", entryPath, "--work-dir", work)
	if code != 1 || !strings.Contains(stderr, "online append needs the archive's seeding client") {
		t.Fatalf("online append without the seeding client exit = %d, stderr:\n%s", code, stderr)
	}
	after := toot39Verify(t, work, id)
	if after.Log.Head != verified.Log.Head {
		t.Fatal("online append without a feed key changed the index")
	}
}

func TestTOOT39KeysEntryAndPublishCommands(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "source")
	work := filepath.Join(base, "work")
	toot39WriteFile(t, filepath.Join(source, "a.txt"), []byte("alpha\n"), 0o644)
	id := toot39IdentityFor(t, base)
	toot39Publish(t, source, work, id)

	verified := toot39Verify(t, work, id)
	state := verified.Log.State()
	rows := state.Listed()
	if len(rows) == 0 {
		t.Fatal("publish listed no datasets")
	}
	target := rows[0]

	headPath := filepath.Join(base, "head.txt")
	code, stdout, stderr := toot39Run(t, "publish", "--export-head", headPath, "--work-dir", work)
	if code != 0 {
		t.Fatalf("export-head exit = %d; stderr:\n%s", code, stderr)
	}
	for _, want := range []string{"head: " + verified.Log.Head, "operator key: " + id.operator.PublicKeyText(), "wrote " + headPath} {
		if !strings.Contains(stdout, want) {
			t.Errorf("export-head stdout lacks %q:\n%s", want, stdout)
		}
	}
	headData, err := os.ReadFile(headPath)
	if err != nil {
		t.Fatal(err)
	}
	head, err := index.ParseHeadExport(headData)
	if err != nil {
		t.Fatalf("ParseHeadExport: %v", err)
	}
	if head.Head != verified.Log.Head || head.Entries != len(verified.Log.Entries) {
		t.Fatalf("head = %+v", head)
	}

	retirePath := filepath.Join(base, "retire.entry")
	code, stdout, stderr = toot39Run(t,
		"keys", "entry", "retire",
		"--dataset", target.DatasetID,
		"--head", headPath,
		"--key", filepath.Join(base, "operator.key"),
		"--out", retirePath,
	)
	if code != 0 {
		t.Fatalf("keys entry retire exit = %d; stderr:\n%s", code, stderr)
	}
	for _, want := range []string{"kind: retire", "dataset: " + target.Name, "dataset id: " + target.DatasetID} {
		if !strings.Contains(stdout, want) {
			t.Errorf("keys entry stdout lacks %q:\n%s", want, stdout)
		}
	}
	entryData, err := os.ReadFile(retirePath)
	if err != nil {
		t.Fatal(err)
	}
	retire, err := index.ParseEntry(entryData)
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if retire.Kind != index.KindRetire || retire.DatasetID != target.DatasetID || retire.Previous != head.Head {
		t.Fatalf("retire = %+v", retire)
	}

	code, showOut, stderr := toot39Run(t, "keys", "show", retirePath)
	if code != 0 {
		t.Fatalf("keys show entry exit = %d; stderr:\n%s", code, stderr)
	}
	for _, want := range []string{"kind: retire", "entry hash: " + retire.Hash(), "dataset id: " + target.DatasetID, ": valid", "valid: yes"} {
		if !strings.Contains(showOut, want) {
			t.Errorf("keys show stdout lacks %q:\n%s", want, showOut)
		}
	}
	corrupt := append([]byte(nil), entryData...)
	corrupt[len(corrupt)-2] ^= 1
	corruptPath := filepath.Join(base, "corrupt.entry")
	toot39WriteFile(t, corruptPath, corrupt, 0o600)
	code, corruptOut, stderr := toot39Run(t, "keys", "show", corruptPath)
	if code != 0 {
		t.Fatalf("keys show corrupt entry exit = %d; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(corruptOut, "INVALID") || !strings.Contains(corruptOut, "valid: no") {
		t.Fatalf("keys show corrupt entry did not report an invalid signature:\n%s", corruptOut)
	}

	code, stdout, stderr = toot39Run(t, "publish", "--append", retirePath, "--work-dir", work, "--no-seed")
	if code != 0 {
		t.Fatalf("append exit = %d; stdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "appended retire") || !strings.Contains(stdout, "index info hash:") {
		t.Errorf("append stdout lacks result:\n%s", stdout)
	}
	verified = toot39Verify(t, work, id)
	row, ok := verified.Log.State().Dataset(target.DatasetID)
	if !ok || row.Status != index.StatusRetired {
		t.Fatalf("status after retire = %+v, ok=%v", row, ok)
	}
	if verified.Log.Head != retire.Hash() {
		t.Fatalf("head = %s, want %s", verified.Log.Head, retire.Hash())
	}

	// Chain a delete and a void of the retire in one append.
	headPath2 := filepath.Join(base, "head2.txt")
	if code, _, stderr := toot39Run(t, "publish", "--export-head", headPath2, "--work-dir", work); code != 0 {
		t.Fatalf("second export-head exit = %d; stderr:\n%s", code, stderr)
	}
	deletePath := filepath.Join(base, "delete.entry")
	if code, _, stderr := toot39Run(t,
		"keys", "entry", "delete",
		"--dataset", target.DatasetID,
		"--head", headPath2,
		"--key", filepath.Join(base, "operator.key"),
		"--out", deletePath,
	); code != 0 {
		t.Fatalf("keys entry delete exit = %d; stderr:\n%s", code, stderr)
	}
	deleteData, err := os.ReadFile(deletePath)
	if err != nil {
		t.Fatal(err)
	}
	deleteEntry, err := index.ParseEntry(deleteData)
	if err != nil {
		t.Fatalf("ParseEntry delete: %v", err)
	}
	voidPath := filepath.Join(base, "void.entry")
	if code, _, stderr := toot39Run(t,
		"keys", "entry", "void",
		"--entry", deleteEntry.Hash(),
		"--previous", deletePath,
		"--head", headPath2,
		"--key", filepath.Join(base, "operator.key"),
		"--out", voidPath,
	); code != 0 {
		t.Fatalf("keys entry void exit = %d; stderr:\n%s", code, stderr)
	}
	// The third entry voids the first, which is two entries back. The
	// repeated --previous makes it available without changing the head
	// handoff. The last --previous is the immediate predecessor.
	voidAgainPath := filepath.Join(base, "void-again.entry")
	if code, _, stderr := toot39Run(t,
		"keys", "entry", "void",
		"--entry", deleteEntry.Hash(),
		"--previous", deletePath,
		"--previous", voidPath,
		"--head", headPath2,
		"--key", filepath.Join(base, "operator.key"),
		"--out", voidAgainPath,
	); code != 0 {
		t.Fatalf("keys entry void of an earlier batch entry exit = %d; stderr:\n%s", code, stderr)
	}
	code, stdout, stderr = toot39Run(t, "publish", "--append", deletePath, voidPath, voidAgainPath, "--work-dir", work, "--no-seed")
	if code != 0 {
		t.Fatalf("chained append exit = %d; stdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	verified = toot39Verify(t, work, id)
	if verified.Log.Head == "" {
		t.Fatal("no head after chained append")
	}
	row, ok = verified.Log.State().Dataset(target.DatasetID)
	if !ok || row.Status != index.StatusRetired {
		t.Fatalf("status after delete and void of that delete = %+v, ok=%v", row, ok)
	}
}

func TestTOOT39KeysEntryRefusesWrongOperatorAndUnknownTargets(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "source")
	work := filepath.Join(base, "work")
	toot39WriteFile(t, filepath.Join(source, "a.txt"), []byte("alpha\n"), 0o644)
	id := toot39IdentityFor(t, base)
	toot39Publish(t, source, work, id)
	headPath := filepath.Join(base, "head.txt")
	if code, _, stderr := toot39Run(t, "publish", "--export-head", headPath, "--work-dir", work); code != 0 {
		t.Fatalf("export exit = %d; stderr:\n%s", code, stderr)
	}
	verified := toot39Verify(t, work, id)
	target := verified.Log.State().Listed()[0]

	code, _, stderr := toot39Run(t,
		"keys", "entry", "retire",
		"--dataset", target.DatasetID,
		"--head", headPath,
		"--key", id.feedPath,
		"--out", filepath.Join(base, "wrong.entry"),
	)
	if code == 0 || !strings.Contains(stderr, "not the operator key") {
		t.Fatalf("wrong operator exit = %d, stderr:\n%s", code, stderr)
	}
	code, _, stderr = toot39Run(t,
		"keys", "entry", "retire",
		"--dataset", strings.Repeat("0", 40),
		"--head", headPath,
		"--key", filepath.Join(base, "operator.key"),
		"--out", filepath.Join(base, "unknown.entry"),
	)
	if code == 0 || !strings.Contains(stderr, "not in the head handoff") {
		t.Fatalf("unknown dataset exit = %d, stderr:\n%s", code, stderr)
	}
	code, _, stderr = toot39Run(t,
		"keys", "entry", "void",
		"--entry", strings.Repeat("a", 52),
		"--head", headPath,
		"--key", filepath.Join(base, "operator.key"),
		"--out", filepath.Join(base, "unknown-entry.entry"),
	)
	if code == 0 || !strings.Contains(stderr, "not in the head handoff") {
		t.Fatalf("unknown entry exit = %d, stderr:\n%s", code, stderr)
	}
}
