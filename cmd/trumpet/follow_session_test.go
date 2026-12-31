package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/store"
)

func runFollowTest(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"follow"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("timed out waiting for %s", what)
			return
		}
	}
}

// A second command gives its feed to the client that runs on the data directory, a
// third one changes that feed's budget, and a feed that fails the class gate changes
// nothing.
func TestFollowHandsItsFeedToTheRunningClient(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	const otherPolicy = "Carry maps only.\n"
	other := newFeedOn(t, h.swarm, 43011, "open", otherPolicy, false)
	closed := newFeedOn(t, h.swarm, 43012, "other", "Another class.\n", false)
	other.dataDir, closed.dataDir = h.dataDir, h.dataDir
	h.during = func() {
		code, stdout, stderr := runFollowTest(other.address, "--space", "300G", "--only", "data", "--only", "maps", "--data-dir", h.dataDir)
		if code != 0 {
			t.Errorf("second follow: exit code = %d; stderr:\n%s", code, stderr)
		}
		wantText(t, "second stdout", stdout, "feed: "+other.address+"\nclass: open\n", otherPolicy, "Your IP address is visible",
			"the running client follows the feed with a budget of 300000000000 bytes")
		if got, want := other.feedState(), "trumpet-state 1\nbudget\tbytes=300000000000\nonly data\nonly maps\n"; got != want {
			t.Errorf("recorded choices = %q, want %q", got, want)
		}
		label := "[" + other.address[len("trumpet1-"):][:8] + "] "
		waitFor(t, "the second feed's summary", func() bool {
			return strings.Contains(h.stdout.String(), label+"datasets held: 0; using ")
		})
		wantText(t, "summary", h.stdout.String(), " of 300000000000 bytes")

		code, _, stderr = runFollowTest(strings.ToUpper(other.address), "--space", "400G", "--data-dir", h.dataDir)
		if code != 0 {
			t.Errorf("third follow: exit code = %d; stderr:\n%s", code, stderr)
		}
		if got, want := other.feedState(), "trumpet-state 1\nbudget\tbytes=400000000000\n"; got != want {
			t.Errorf("changed choices = %q, want %q", got, want)
		}

		code, stdout, stderr = runFollowTest(closed.address, "--space", "300G", "--accept-class", "other", "--data-dir", h.dataDir)
		if code != 1 || strings.Contains(stdout, "the running client follows") {
			t.Errorf("a feed of another class: exit code = %d; stdout:\n%s", code, stdout)
		}
		wantText(t, "stdout", stdout, "class: other\n", "Another class.")
		wantText(t, "stderr", stderr, `this feed's class is "other", which this release does not support`)
		if _, err := os.Stat(filepath.Join(h.dataDir, "feeds", closed.address, "state")); err == nil {
			t.Error("a refused feed's choices were recorded")
		}
	}
	code, stdout, stderr := h.run("--space", "200G")
	if code != 0 || h.opened != 1 {
		t.Fatalf("exit code = %d, swarm clients = %d; stderr:\n%s", code, h.opened, stderr)
	}
	wantText(t, "stdout", stdout, "following the feed "+other.address+" too, with a budget of 300000000000 bytes",
		"the feed "+other.address+" now has a budget of 400000000000 bytes", "stopped")
	if left, err := os.ReadDir(filepath.Join(h.dataDir, "control")); err != nil || len(left) != 0 {
		t.Errorf("left in control/: %v, %v", left, err)
	}
}

// The fork check runs in the client, and the command shows its result.
func TestFollowHandsAForkToTheClientOfTheOldFeed(t *testing.T) {
	old := newFollowHarness(t, "open", testPolicy, false)
	fork, rewritten := old.fork(false), old.fork(true)
	forkOf := "fork of " + old.root.StatementID() + " at entry 1 ("
	old.during = func() {
		code, stdout, stderr := runFollowTest(fork.address, "--space", "10G", "--data-dir", old.dataDir)
		if code != 0 {
			t.Errorf("exit code = %d; stderr:\n%s", code, stderr)
		}
		wantText(t, "stdout", stdout, "end of content policy\n"+forkOf, "the fork agrees with the old feed's log on this computer", "the running client follows the feed")

		code, stdout, stderr = runFollowTest(rewritten.address, "--space", "10G", "--data-dir", old.dataDir)
		if code != 1 || strings.Contains(stdout, "the running client follows") {
			t.Errorf("a rewritten fork: exit code = %d; stdout:\n%s", code, stdout)
		}
		wantText(t, "stdout", stdout, forkOf, "no entry is the same\n")
		wantText(t, "stderr", stderr, "the fork's history differs from the old feed's log on this computer", "add --accept-fork-history")

		code, stdout, stderr = runFollowTest(rewritten.address, "--space", "10G", "--accept-fork-history", "--data-dir", old.dataDir)
		if code != 0 {
			t.Errorf("an accepted fork: exit code = %d; stderr:\n%s", code, stderr)
		}
		wantText(t, "stdout", stdout, "no entry is the same\n", "the running client follows the feed")
		wantText(t, "stderr", stderr, "following the fork because of --accept-fork-history")
	}
	if code, _, stderr := old.run("--space", "200G"); code != 0 {
		t.Fatalf("exit code = %d; stderr:\n%s", code, stderr)
	}
}

// The command says why it waits, and goes on when the feed appears.
func TestFollowHandoffWaitsForItsFeed(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	h.swarm.DHT.LoseAll()
	h.publish()
	other := newFeedOn(t, h.swarm, 43011, "open", "Carry maps only.\n", false)
	h.swarm.DHT.LoseAll()
	h.publish()
	h.onWait = func(int, time.Duration) { time.Sleep(300 * time.Millisecond); other.publish() }
	h.during = func() {
		code, _, stderr := runFollowTest(other.address, "--space", "300G", "--data-dir", h.dataDir)
		if code != 0 {
			t.Errorf("exit code = %d; stderr:\n%s", code, stderr)
		}
		wantText(t, "stderr", stderr, "the running client has not found the feed yet: feed not found in the DHT yet; interrupt to give up")
	}
	if code, _, stderr := h.run("--space", "200G"); code != 0 || h.waits != 1 {
		t.Fatalf("exit code = %d, waits = %d; stderr:\n%s", code, h.waits, stderr)
	}
}

// handOff runs the command's side against a data directory that this test holds.
// poll runs at each wait, and late makes the wait for a first answer end at once.
func handOff(t *testing.T, ctx context.Context, dir string, late bool, poll func()) (*store.Store, int, string, string) {
	t.Helper()
	old := followClock
	defer func() { followClock = old }()
	followClock = follow.ClockFunc{NowFunc: time.Now, AfterFunc: func(d time.Duration) <-chan time.Time {
		fired := make(chan time.Time, 1)
		if d == followPollInterval {
			poll()
		}
		if late == (d == followAnswerWait) {
			fired <- time.Time{}
		}
		return fired
	}}
	var stdout, stderr bytes.Buffer
	cfg := followConfig{address: testFeedAddress(t), budget: 10_000_000_000, only: []string{"a", "b,c"}, acceptClass: "other", dataDir: dir}
	data, code := handOffFollow(ctx, cfg, &stdout, &stderr)
	return data, code, stdout.String(), stderr.String()
}

func TestFollowHandoffWithoutAnAnswer(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	client, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	requests := func() []store.FollowRequest {
		t.Helper()
		requests, err := client.FollowRequests()
		if err != nil {
			t.Fatal(err)
		}
		return requests
	}

	// An older client does not know the request.
	data, code, stdout, stderr := handOff(t, t.Context(), dir, true, func() {})
	if data != nil || code != 1 || strings.Contains(stdout, "follows the feed") {
		t.Errorf("no answer: data = %v, exit code = %d, stdout = %q", data, code, stdout)
	}
	wantText(t, "stderr", stderr, "did not answer in 30s")
	if left := requests(); len(left) != 0 {
		t.Errorf("the request stays: %+v", left)
	}

	// The request carries every choice, and an interrupt takes it back.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	data, code, _, stderr = handOff(t, ctx, dir, false, func() {
		got := requests()
		if len(got) != 1 || got[0].Address != testFeedAddress(t) || got[0].Budget != 10_000_000_000 ||
			!slices.Equal(got[0].Only, []string{"a", "b,c"}) || len(got[0].Skip) != 0 || got[0].AcceptClass != "other" {
			t.Errorf("request = %+v", got)
		}
		if drops, err := client.DropRequests(); err != nil || len(drops) != 0 {
			t.Errorf("a feed was read as a drop: %+v, %v", drops, err)
		}
		cancel()
	})
	if data != nil || code != 130 || len(requests()) != 0 {
		t.Errorf("interrupted: data = %v, exit code = %d, left %+v; stderr:\n%s", data, code, requests(), stderr)
	}

	// A client that has stopped leaves the feed to this command.
	data, code, _, stderr = handOff(t, t.Context(), dir, false, func() { client.Close() })
	if data == nil || code != 0 {
		t.Fatalf("after the client stopped: exit code = %d; stderr:\n%s", code, stderr)
	}
	defer data.Close()
	if left, err := data.FollowRequests(); err != nil || len(left) != 0 {
		t.Errorf("left %+v, %v", left, err)
	}
}
