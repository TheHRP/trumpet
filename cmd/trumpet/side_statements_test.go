package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestFreezeIsPrinted(t *testing.T) {
	key := bytes.Repeat([]byte{7}, keys.PublicKeySize)
	report := follow.FreezeReport{
		Keys:    []keys.KeyFreeze{{Key: key, Operator: true, After: "the-cutoff", StatementID: "the-freeze"}},
		Ignored: 2,
		Changed: []follow.StatusChange{
			{DatasetID: "d1", Name: "one\x1b", Before: index.StatusDeleted, After: index.StatusListed},
			{DatasetID: "d2", Name: "two", Before: index.StatusListed},
		},
	}
	show := func() string {
		var stdout, stderr bytes.Buffer
		printFollowEvent(follow.Event{Kind: follow.EventFreezeApplied, Freeze: report}, &stdout, &stderr)
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q", stderr.String())
		}
		return stdout.String()
	}
	want := "FREEZE: the trustees froze operator key " + keys.EncodePublicKey(key) + ": nothing it signed after entry the-cutoff counts (statement the-freeze)\n" +
		"FREEZE: entries now ignored: 2; datasets with another status: 2; a freeze erases nothing\n" +
		"FREEZE: dataset d1 (one\\u001b): listed, was deleted\n" +
		"FREEZE: dataset d2 (two): not listed, was listed\n"
	if got := show(); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	report.CutoffMissing = true
	report.Changed = slices.Repeat(report.Changed, maxForkEntries)
	if got := show(); !strings.Contains(got, "does not have that entry") || !strings.Contains(got, "FREEZE: and 20 more\n") {
		t.Errorf("got\n%s", got)
	}
}

// Three trustees sign one freeze on three machines and each makes an item. A
// fourth machine, with no key, puts the three into the DHT.
func TestFreezeIsPutByAMachineWithNoKey(t *testing.T) {
	f := toot120NewFeed(t)
	previous := toot23ParseStatement(t, f.statement).StatementID()
	run := func(args ...string) string {
		t.Helper()
		code, stdout, stderr := toot23Run(t, args...)
		if code != 0 {
			t.Fatalf("%v: %d\n%s", args, code, stderr)
		}
		return stdout
	}
	path := filepath.Join(f.dir, "freeze-0")
	run("keys", "statement", "freeze", "--root", f.rootPath, "--sequence", "2", "--previous", previous,
		"--feed-key", f.feedKey.public, "--feed-after", f.root.StatementID(),
		"--operator", f.operator.public, "--operator-after", f.root.StatementID(), "--out", path)
	for i, trustee := range f.trustees[:3] {
		signed := filepath.Join(f.dir, "freeze-"+string(rune('1'+i)))
		run("keys", "sign", "--key", trustee.path, "--in", path, "--out", signed)
		path = signed
	}
	shown := run("keys", "show", path, "--root", f.rootPath, "--statement", f.statement)
	for _, want := range []string{"kind: freeze (freeze)", "feed after: ", "operator after: ", "threshold: met (3 trustee signatures, need 3)",
		"ignores at once all entries that the named key signed after", "refuse every new index under this feed key", "deletes that this operator key signed after that entry are undone"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("keys show lacks %q:\n%s", want, shown)
		}
	}

	args := []string{"publish", "--put-item"}
	for i, trustee := range f.trustees[:3] {
		folder := filepath.Join(f.dir, "machine"+string(rune('1'+i)))
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		item := filepath.Join(folder, "freeze.dht-item")
		run("keys", "item", "--key", trustee.path, "--in", path, "--out", item)
		args = append(args, item)
	}
	dht := swarm.NewFake()
	old := openDHT
	openDHT = func(context.Context) (swarm.DHT, func(), error) { return dht, func() {}, nil }
	defer func() { openDHT = old }()
	if stdout := run(args...); strings.Count(stdout, "put freeze ") != 3 {
		t.Fatalf("output:\n%s", stdout)
	}
	for _, trustee := range f.trustees[:3] {
		found, err := feed.GetStatementItems(context.Background(), dht, f.root.RootHash(), trustee.key.PublicKey(), keys.KindFreeze)
		if err != nil || len(found) != 1 || len(found[0].ValidSigners()) != 3 {
			t.Fatalf("found %d freezes, %v", len(found), err)
		}
	}

	for _, bad := range [][]string{
		{"publish", "--put-item"},
		{"publish", "--put-item", args[2], "--feed-key", f.feedKey.path},
		{"publish", "--put-item", args[2], "--work-dir", ""},
	} {
		if code, _, stderr := toot23Run(t, bad...); code != 2 || stderr == "" {
			t.Fatalf("%v = %d\n%s", bad, code, stderr)
		}
	}
	if code, _, _ := toot23Run(t, "publish", "--put-item", path); code != 1 {
		t.Fatalf("a statement file was put as an item: %d", code)
	}
}

func TestVetoStatement(t *testing.T) {
	f := toot120NewFeed(t)
	previous := toot23ParseStatement(t, f.statement).StatementID()
	waiting := filepath.Join(f.dir, "succession")
	if code, _, stderr := toot23Run(t, "keys", "statement", "operator", "--root", f.rootPath, "--sequence", "2", "--previous", previous,
		"--new", f.trustees[0].public, "--out", waiting); code != 0 {
		t.Fatal(stderr)
	}
	unsigned, signed := filepath.Join(f.dir, "veto-0"), filepath.Join(f.dir, "veto-1")
	if code, _, stderr := toot23Run(t, "keys", "statement", "veto", "--statement", waiting, "--out", unsigned); code != 0 {
		t.Fatal(stderr)
	}
	if code, _, stderr := toot23Sign(t, f.operator, unsigned, signed); code != 0 {
		t.Fatal(stderr)
	}
	veto := toot23ParseStatement(t, signed)
	if want := toot23ParseStatement(t, waiting); veto.Kind != keys.KindVeto || veto.Previous != want.StatementID() || veto.Sequence != 3 {
		t.Fatalf("veto = %+v", veto)
	}
	if code, stdout, stderr := toot23Run(t, "keys", "show", signed, "--root", f.rootPath); code != 0 || !strings.Contains(stdout, "threshold: met (operator key)") {
		t.Fatalf("keys show = %d\n%s%s", code, stdout, stderr)
	}

	// A veto of an earlier statement must not take the slot of this one, which
	// also cancels what comes before it.
	if code, _, stderr := f.item(f.operator, signed, f.out("veto-1.dht-item"), 100); code != 0 {
		t.Fatal(stderr)
	}
	other := f.root.StatementID()
	second, err := keys.NewStatement(keys.KindVeto, other, 2, other)
	if err != nil {
		t.Fatal(err)
	}
	secondPath := filepath.Join(f.dir, "veto-2")
	if err := os.WriteFile(secondPath, second.AddSignature(f.operator.key).Encode(), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := f.item(f.operator, secondPath, f.out("veto-2.dht-item"), 100); code == 0 || !strings.Contains(stderr, "later than 2") {
		t.Fatalf("an earlier veto over a later one = %d\n%s", code, stderr)
	}
	// A freeze can go over one with a higher sequence.
	for i, sequence := range []uint64{3, 2} {
		freeze, err := keys.NewFreezeStatement(other, sequence, other, f.feedKey.key.PublicKey(), other, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		name := "freeze-" + string(rune('a'+i))
		if err := os.WriteFile(filepath.Join(f.dir, name), freeze.AddSignature(f.trustees[0].key).Encode(), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := f.item(f.trustees[0], filepath.Join(f.dir, name), f.out(name+".dht-item"), 100); code != 0 {
			t.Fatal(stderr)
		}
	}
	if got := toot120Load(t, f.out("freeze-b.dht-item")).Sequence; got != 101 {
		t.Fatalf("transport sequence = %d, want 101", got)
	}

	// The root names the operator key, so a freeze of it can follow the root.
	if code, _, stderr := toot23Run(t, "keys", "statement", "freeze", "--root", f.rootPath, "--previous", other,
		"--operator", f.operator.public, "--operator-after", other, "--out", f.out("root-freeze")); code != 0 {
		t.Fatal(stderr)
	}
	immediate := filepath.Join(f.dir, "immediate")
	if code, _, stderr := toot23Run(t, "keys", "statement", "operator", "--root", f.rootPath, "--sequence", "2", "--previous", previous,
		"--new", f.trustees[0].public, "--activation", "immediate", "--out", immediate); code != 0 {
		t.Fatal(stderr)
	}
	for _, args := range [][]string{
		{"veto", "--statement", immediate, "--out", filepath.Join(f.dir, "x")},
		{"veto", "--statement", f.statement, "--out", filepath.Join(f.dir, "x")},
		{"veto", "--out", filepath.Join(f.dir, "x")},
		{"freeze", "--root", f.rootPath, "--previous", previous, "--sequence", "2", "--out", filepath.Join(f.dir, "x")},
		{"freeze", "--root", f.rootPath, "--operator", f.operator.public, "--operator-after", other, "--out", filepath.Join(f.dir, "x")},
		{"freeze", "--root", f.rootPath, "--previous", other, "--feed-key", f.feedKey.public, "--feed-after", other, "--out", filepath.Join(f.dir, "x")},
		{"freeze", "--root", f.rootPath, "--previous", other, "--feed-key", "", "--feed-after", "", "--operator", f.operator.public, "--operator-after", other, "--out", filepath.Join(f.dir, "x")},
		{"freeze", "--root", f.rootPath, "--previous", previous, "--sequence", "2", "--feed-key", f.feedKey.public, "--out", filepath.Join(f.dir, "x")},
		{"freeze", "--root", f.rootPath, "--previous", previous, "--sequence", "2", "--feed-key", f.feedKey.public, "--feed-after", "x", "--out", filepath.Join(f.dir, "x")},
	} {
		if code, _, stderr := toot23Run(t, append([]string{"keys", "statement"}, args...)...); code != 2 || strings.Count(stderr, "\n") != 1 {
			t.Fatalf("%v = %d, %q; want 2 and one line", args, code, stderr)
		}
	}
}
