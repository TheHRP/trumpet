package main

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

type toot120Feed struct {
	dir       string
	rootPath  string
	root      keys.RootStatement
	trustees  []toot23Party
	operator  toot23Party
	feedKey   toot23Party
	statement string
}

func toot120NewFeed(t *testing.T) toot120Feed {
	t.Helper()
	dir := t.TempDir()
	f := toot120Feed{dir: dir, operator: toot23NewParty(t, dir, "operator"), feedKey: toot23NewParty(t, dir, "feed-key")}
	for i := range keys.RootTrusteeCount {
		f.trustees = append(f.trustees, toot23NewParty(t, dir, fmt.Sprintf("trustee%d", i+1)))
	}
	f.rootPath, f.root, _ = toot23Root(t, dir, f.trustees, f.operator, f.feedKey)
	if err := os.Mkdir(filepath.Join(dir, "items"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.statement = f.feedKeyStatement(t, "first", f.feedKey)
	return f
}

// feedKeyStatement writes a new-feed-key statement signed by the operator.
func (f toot120Feed) feedKeyStatement(t *testing.T, name string, feedKey toot23Party, extra ...string) string {
	t.Helper()
	unsigned := filepath.Join(f.dir, name+".unsigned")
	signed := filepath.Join(f.dir, name+".stmt")
	args := append([]string{"keys", "statement", "feed-key", "--root", f.rootPath, "--new", feedKey.public, "--out", unsigned}, extra...)
	if code, _, stderr := toot23Run(t, args...); code != 0 {
		t.Fatalf("create statement: %d\n%s", code, stderr)
	}
	if code, _, stderr := toot23Sign(t, f.operator, unsigned, signed); code != 0 {
		t.Fatalf("sign statement: %d\n%s", code, stderr)
	}
	return signed
}

func (f toot120Feed) out(name string) string { return filepath.Join(f.dir, "items", name) }

func (f toot120Feed) item(key toot23Party, in, out string, now int64) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runKeysItem([]string{"--key", key.path, "--in", in, "--out", out}, time.Unix(now, 0), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func toot120Load(t *testing.T, path string) feed.Item {
	t.Helper()
	item, err := feed.LoadItem(path)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

// The item written offline is found by the lookup a new client makes.
func TestTOOT120ItemIsFoundByANewClient(t *testing.T) {
	f := toot120NewFeed(t)
	out := f.out("a.dht-item")
	if code, _, stderr := toot23Run(t, "keys", "item", "--key", f.operator.path, "--in", f.statement, "--out", out); code != 0 {
		t.Fatalf("keys item: %d\n%s", code, stderr)
	}
	dht := swarm.NewFake()
	if err := feed.PutStatementItem(context.Background(), dht, toot120Load(t, out)); err != nil {
		t.Fatal(err)
	}
	found, err := feed.GetStatementItems(context.Background(), dht, f.root.RootHash(), f.operator.key.PublicKey(), keys.KindNewFeedKey)
	if err != nil {
		t.Fatal(err)
	}
	if want := toot23ParseStatement(t, f.statement); len(found) != 1 || found[0].StatementID() != want.StatementID() {
		t.Fatalf("found %v, want %s", found, want.StatementID())
	}
}

func TestTOOT120TransportSequence(t *testing.T) {
	f := toot120NewFeed(t)
	id := toot23ParseStatement(t, f.statement).StatementID()
	for i, step := range []struct{ now, want int64 }{
		{1000, 1000},
		{1000, 1001}, // two items in one second
		{5, 1002},    // the clock went back
		{2000, 2000},
	} {
		out := f.out(fmt.Sprintf("%d.dht-item", i))
		code, stdout, stderr := f.item(f.operator, f.statement, out, step.now)
		if code != 0 {
			t.Fatalf("step %d: %d\n%s", i, code, stderr)
		}
		if got := toot120Load(t, out).Sequence; got != step.want {
			t.Fatalf("step %d: transport sequence = %d, want %d", i, got, step.want)
		}
		name := fmt.Sprintf("standard name: %s-%s-%d.dht-item\n", id, f.operator.public, step.want)
		if !strings.Contains(stdout, name) {
			t.Fatalf("step %d: stdout lacks %q:\n%s", i, name, stdout)
		}
	}

	last, err := feed.SignStatementItem(toot23ParseStatement(t, f.statement), f.operator.key, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.SaveItem(f.out("last.dht-item"), last); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := f.item(f.operator, f.statement, f.out("over.dht-item"), 3000); code != 1 {
		t.Fatalf("exit code after the last sequence = %d, want 1", code)
	}
}

func TestTOOT120Refusals(t *testing.T) {
	f := toot120NewFeed(t)
	first := toot23ParseStatement(t, f.statement)
	after := strings.Repeat("a", 52)
	second := f.feedKeyStatement(t, "second", f.trustees[0], "--sequence", "2", "--previous", first.StatementID(), "--after", after)
	fork := f.feedKeyStatement(t, "fork", f.trustees[1], "--sequence", "2", "--previous", first.StatementID(), "--after", after)
	held := f.out("held.dht-item")
	if code, _, stderr := f.item(f.operator, second, held, 1000); code != 0 {
		t.Fatalf("keys item: %d\n%s", code, stderr)
	}
	before, err := os.ReadFile(held)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		key     toot23Party
		in, out string
		code    int
		want    string
	}{
		{"existing file", f.operator, second, held, 1, "exists"},
		{"not a signer", f.trustees[0], second, f.out("x.dht-item"), 1, "not validly signed"},
		{"unsigned", f.operator, filepath.Join(f.dir, "second.unsigned"), f.out("x.dht-item"), 1, "not validly signed"},
		{"name publish ignores", f.operator, second, f.out("x.item"), 2, ".dht-item"},
		{"older statement", f.operator, f.statement, f.out("x.dht-item"), 1, "later than 1"},
		{"fork", f.operator, fork, f.out("x.dht-item"), 1, "fork"},
	} {
		code, _, stderr := f.item(tc.key, tc.in, tc.out, 2000)
		if code != tc.code || !strings.Contains(stderr, tc.want) || strings.Count(stderr, "\n") != 1 {
			t.Errorf("%s: exit code %d, want %d; stderr %q lacks %q", tc.name, code, tc.code, stderr, tc.want)
		}
	}

	// A damaged earlier item could hold the greatest sequence.
	if err := os.WriteFile(f.out("damaged.dht-item"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := f.item(f.operator, second, f.out("x.dht-item"), 2000); code != 1 || !strings.Contains(stderr, "damaged") {
		t.Errorf("damaged earlier item: %d %q", code, stderr)
	}
	after2, err := os.ReadFile(held)
	if err != nil || !bytes.Equal(before, after2) {
		t.Errorf("the held item changed: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(f.dir, "items"))
	if err != nil || len(entries) != 2 {
		t.Errorf("items folder holds %d files, want 2 (%v)", len(entries), err)
	}
}
