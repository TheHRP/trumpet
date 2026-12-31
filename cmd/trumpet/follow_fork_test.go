package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
)

// fork serves a fork of the feed, in the same swarm and for the same volunteer. A
// rewritten one adopts another first entry than the old feed has.
func (h *followHarness) fork(rewritten bool) *followHarness {
	h.t.Helper()
	must := func(err error) {
		h.t.Helper()
		if err != nil {
			h.t.Fatal(err)
		}
	}
	key := func(fill byte) keys.Key {
		key, err := keys.NewFromSeed(bytes.Repeat([]byte{fill}, 32))
		must(err)
		return key
	}
	policy := []byte(testPolicy)
	oldDir := h.indexDir
	if rewritten {
		oldDir = filepath.Join(h.t.TempDir(), "rewritten")
		entry, err := index.NewAdd(h.root.StatementID(), strings.Repeat("cd", 20), "data-000009", 1000, "data", 1, h.feedKey)
		must(err)
		must(index.WriteDirectory(oldDir, h.root, []keys.Statement{h.statement}, policy, []index.Entry{entry}))
	}
	old, err := index.VerifyDirectoryRoot(oldDir, h.now)
	must(err)
	adoption, err := index.Adopt(oldDir, old.Head, h.now)
	must(err)
	operator, feedKey := key(41), key(42)
	hash := sha256.Sum256(policy)
	trustees := []ed25519.PublicKey{key(43).PublicKey(), key(44).PublicKey(), key(45).PublicKey()}
	root, err := keys.NewForkRootStatement(trustees, operator.PublicKey(), "open", hash[:], adoption.Names)
	must(err)
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey.PublicKey())
	must(err)
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), feedKey.PublicKey())
	must(err)
	statement = statement.AddSignature(operator)
	indexDir := filepath.Join(filepath.Dir(h.indexDir), "fork-"+root.StatementID())
	written, err := index.WriteDirectoryResult(indexDir, root, []keys.Statement{statement}, policy, adoption.Segments, adoption.Feeds)
	must(err)

	fork := &followHarness{t: h.t, swarm: h.swarm, address: address.String(), dataDir: h.dataDir, now: h.now, source: h.source}
	fork.serve(root, address, statement, operator, feedKey, indexDir, written.Files)
	return fork
}

func TestFollowAFork(t *testing.T) {
	old := newFollowHarness(t, "open", testPolicy, false)
	fork, rewritten := old.fork(false), old.fork(true)
	forkOf := "fork of " + old.root.StatementID() + " at entry 1 ("
	const following = "following the feed with a budget of"

	// A new volunteer has nothing to compare with, at the first start and later.
	for range 2 {
		fork.now = fork.now.Add(time.Hour)
		code, stdout, stderr := fork.run("--space", "10G")
		if code != 0 {
			t.Fatalf("exit code = %d; stderr:\n%s", code, stderr)
		}
		wantText(t, "stdout", stdout, "class: open\n", "end of content policy\n", forkOf, "this client has never followed the old feed", "the only evidence", following)
	}

	// A volunteer of the old feed.
	dataDir := filepath.Join(t.TempDir(), "data")
	old.dataDir, fork.dataDir, rewritten.dataDir = dataDir, dataDir, dataDir
	if code, stdout, stderr := old.run("--space", "10G"); code != 0 || strings.Contains(stdout, "fork") {
		t.Fatalf("exit code = %d\n%s\n%s", code, stdout, stderr)
	}
	code, stdout, stderr := fork.run("--space", "10G")
	if code != 0 {
		t.Fatalf("exit code = %d; stderr:\n%s", code, stderr)
	}
	wantText(t, "stdout", stdout, forkOf, "the fork agrees with the old feed's log on this computer; this client first saw entry 1 on 2027-01-15 08:00 UTC",
		"entries of the old feed that the fork leaves out: 0, deletes among them: 0\n", following)

	// Another history is refused each time, until the person accepts it.
	for _, args := range [][]string{nil, nil, {"--accept-fork-history"}, nil} {
		rewritten.now = rewritten.now.Add(time.Hour)
		code, stdout, stderr := rewritten.run(append([]string{"--space", "10G"}, args...)...)
		wantText(t, "stdout", stdout, forkOf, "no entry is the same\n", "here: 1 ", "first seen here on 2027-01-15 08:00 UTC", "in the fork: 1 ", "leaves out: 1, deletes among them: 0\n")
		wantText(t, "stderr", stderr, "the fork's history differs from the old feed's log on this computer")
		if accepted := args != nil; accepted != (code == 0) || accepted != strings.Contains(stdout, following) || accepted == strings.Contains(stderr, "add --accept-fork-history") {
			t.Errorf("%v: exit code = %d\n%s\n%s", args, code, stdout, stderr)
		}
	}
}

func TestPrintForkCheck(t *testing.T) {
	key, err := keys.NewFromSeed(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := index.NewDelete(strings.Repeat("a", 52), strings.Repeat("ab", 20), key)
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(strings.Repeat("a", 52), 1, strings.Repeat("a", 52), key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	at := func(position int, counts bool) index.LogEntry {
		return index.LogEntry{Entry: entry, Position: position, Hash: entry.Hash(), Authorized: counts, Ignored: !counts, Reason: map[bool]string{false: "no such key"}[counts]}
	}
	var many []index.LogEntry
	for n := range maxForkEntries + 3 {
		many = append(many, at(n+7, true))
	}
	seen := time.Date(2027, 1, 2, 3, 4, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		check   index.ForkCheck
		refusal string
		stdout  []string
		stderr  string
	}{
		"leaves out": {index.ForkCheck{Result: index.ForkMatches, Cutoff: at(6, true), CutoffSeen: seen, Left: many, Signatures: many[:1]}, "",
			[]string{"first saw entry 6 on 2027-01-02 03:04 UTC", "signature lines in the fork, but the same effect: 1\n7 ", "leaves out: 23, deletes among them: 23\n7 ", " delete ", "\n26 ", "\nand 3 more\n"}, ""},
		"behind": {index.ForkCheck{Result: index.ForkAhead, Cutoff: at(9, true), New: []index.LogEntry{at(10, true), at(11, false)}}, "", nil, "2 entries that the fork adopts, 1 of them deletes, are new to it"},
		"folder gone": {index.ForkCheck{Result: index.ForkSeenOnly, Cutoff: at(6, true), CutoffSeen: seen, Err: errors.New("bad pointer")}, "", nil,
			"cannot be read: bad pointer\ntrumpet follow: warning: this client first saw entry 6 on 2027-01-02 03:04 UTC, but has no readable copy of the old feed's log, so signatures and key statements could not be compared"},
		"effects": {index.ForkCheck{Result: index.ForkEffectDiffers, Cutoff: at(6, true), Effects: []index.EntryDifference{{Held: at(3, true), Fork: at(3, false)}}, HeldStatements: []keys.Statement{statement}}, "reads some of them differently",
			[]string{"here: 1\n3 ", "ignored there: no such key; here: counts; in the fork: ignored\n", "key statement only here: 1 new-feed-key " + statement.StatementID(), "leaves out: 0"}, ""},
		"unreadable": {index.ForkCheck{Result: index.ForkUnreadable, Err: errors.New("bad segment")}, "cannot be read, so the fork could not be checked: bad segment", nil, ""},
	} {
		var stdout, stderr bytes.Buffer
		refusal := printForkCheck(test.check, &stdout, &stderr)
		if (refusal != "") != test.check.Result.Refused() || !strings.Contains(refusal, test.refusal) {
			t.Errorf("%s: refusal = %q", name, refusal)
		}
		wantText(t, name, stdout.String(), test.stdout...)
		wantText(t, name, stderr.String(), test.stderr)
		if strings.Contains(stdout.String(), "\n27 ") {
			t.Errorf("%s: more than %d entries:\n%s", name, maxForkEntries, stdout.String())
		}
	}
}
