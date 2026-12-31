package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
)

// TestForkCommands makes a fork with the real commands only, after every key of
// the old feed is gone.
func TestForkCommands(t *testing.T) {
	base := t.TempDir()
	file := func(name string) string { return filepath.Join(base, name) }
	ok := func(args ...string) string {
		t.Helper()
		code, stdout, stderr := toot39Run(t, args...)
		if code != 0 {
			t.Fatalf("%v: exit %d; stderr:\n%s", args, code, stderr)
		}
		return stdout
	}
	refused := func(want string, args ...string) {
		t.Helper()
		if code, _, stderr := toot39Run(t, args...); code == 0 || !strings.Contains(stderr, want) {
			t.Fatalf("%v: exit %d, stderr lacks %q:\n%s", args, code, want, stderr)
		}
	}

	old := toot39IdentityFor(t, base)
	toot39WriteFile(t, file("source/a.txt"), []byte("alpha\n"), 0o644)
	toot39Publish(t, file("source"), file("old"), old)
	dataset := toot39Verify(t, file("old"), old).Log.State().Listed()[0]
	cutoff := toot39Verify(t, file("old"), old).Head
	ok("publish", "--export-head", file("head"), "--work-dir", file("old"))
	ok("keys", "entry", "delete", "--dataset", dataset.DatasetID, "--head", file("head"), "--key", file("operator.key"), "--out", file("delete.entry"))
	ok("publish", "--append", file("delete.entry"), "--work-dir", file("old"), "--no-seed")
	// Three signatures alone do not say that a delete counts.
	coSigned, err := index.NewDelete(cutoff, dataset.DatasetID, toot39Key(t, 1), toot39Key(t, 2), toot39Key(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	toot39WriteFile(t, file("co-signed.entry"), coSigned.Encode(), 0o644)
	if shown := ok("keys", "show", file("co-signed.entry")); !strings.Contains(shown, "valid: co-signed by 3 keys; it counts if") {
		t.Errorf("keys show of a delete with three signatures:\n%s", shown)
	}
	for _, name := range []string{"operator.key", "feed.key"} {
		if err := os.Remove(file(name)); err != nil {
			t.Fatal(err)
		}
	}

	// The candidates for a cutoff: position, hash, kind and signer.
	oldIndex := file("old/index")
	candidates := ok("keys", "root", "--fork-of", oldIndex, "--last", "2")
	wantCutoff := fmt.Sprintf("2 %s add ", cutoff)
	wantDelete := fmt.Sprintf(" delete %s (%s) signed by %s\n", dataset.DatasetID, dataset.Name, old.operator.PublicKeyText())
	for _, want := range []string{"old feed: " + old.root.StatementID(), "entries: 3\n", wantCutoff, wantDelete} {
		if !strings.Contains(candidates, want) {
			t.Errorf("candidates lack %q:\n%s", want, candidates)
		}
	}
	if strings.Contains(candidates, "\n1 ") {
		t.Errorf("--last 2 printed entry 1:\n%s", candidates)
	}

	root := []string{"keys", "root", "--fork-of", oldIndex, "--class", "open", "--policy", file("policy.txt"), "--out", file("fork-root.txt"),
		"--operator", strings.TrimSpace(ok("keys", "new", "--out", file("fork-operator.key"))),
		"--feed-key", strings.TrimSpace(ok("keys", "new", "--out", file("fork-feed.key"))),
	}
	refused("--cutoff is required", root...)
	refused("--cutoff is required", "keys", "root", "--fork-of", oldIndex, "--class", "open")
	refused("unexpected argument", "keys", "root", "--fork-of", oldIndex, "extra")
	refused("a fork needs --trustee 3 to 9 times", append(root, "--cutoff", cutoff)...)
	for number := range 3 {
		root = append(root, "--trustee", toot39Key(t, byte(31+number)).PublicKeyText())
	}
	refused("the cutoff is not an entry", append(root, "--cutoff", old.root.StatementID())...)
	address, _, _ := strings.Cut(ok(append(root, "--cutoff", cutoff)...), "\n")
	forkOf := fmt.Sprintf("fork of %s at entry %s\n", old.root.StatementID(), cutoff)
	if shown := ok("keys", "show", file("fork-root.txt")); !strings.Contains(shown, forkOf) {
		t.Errorf("keys show lacks %q:\n%s", forkOf, shown)
	}

	data, err := os.ReadFile(file("fork-root.txt"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := keys.ParseRootStatement(data)
	if err != nil {
		t.Fatal(err)
	}
	feedKey, err := keys.Load(file("fork-feed.key"))
	if err != nil {
		t.Fatal(err)
	}
	ok("keys", "statement", "feed-key", "--root", file("fork-root.txt"), "--new", feedKey.PublicKeyText(), "--out", file("unsigned"))
	ok("keys", "sign", "--key", file("fork-operator.key"), "--in", file("unsigned"), "--out", file("signed"))
	fork := []string{"publish", "--fork", oldIndex, "--root", file("fork-root.txt"), "--policy", file("policy.txt"),
		"--key-statement", file("signed"), "--feed-key", file("fork-feed.key"), "--work-dir", file("fork"), "--no-seed"}
	refused("takes no collection directory", append(fork, file("source"))...)
	refused("--copy cannot be used with --fork", append(fork, "--copy")...)
	printed := ok(fork...)
	for _, want := range []string{"fork of " + old.root.StatementID() + " at entry 2\n", "feed address: " + address + "\n", "not adopted: 1\n", "3 ", wantDelete} {
		if !strings.Contains(printed, want) {
			t.Errorf("publish --fork lacks %q:\n%s", want, printed)
		}
	}

	verified, err := index.VerifyDirectory(address, file("fork/index"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if verified.Root.StatementID() != parsed.StatementID() || verified.Head != cutoff {
		t.Fatalf("fork = %s at %s", verified.Root.StatementID(), verified.Head)
	}
	if row, _ := verified.Log.State().Dataset(dataset.DatasetID); row.Status != index.StatusListed {
		t.Fatalf("dataset %s is %s in the fork", dataset.Name, row.Status)
	}
}
