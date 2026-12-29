package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/store"
)

var (
	dropID  = strings.Repeat("1", 40)
	otherID = strings.Repeat("2", 40)
)

func runDropTest(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"drop"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// dropDataDir is a data directory that holds two datasets.
func dropDataDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	data, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := data.LoadDurable(time.Unix(1_800_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	if err := data.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{dropID, otherID} {
		writeDropFile(t, filepath.Join(dir, id, "ab", "file"), 100)
		writeDropFile(t, filepath.Join(dir, id, "manifest"), 11)
		writeDropFile(t, filepath.Join(dir, "torrents", id+".torrent"), 5)
	}
	return dir
}

func writeDropFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
}

// listing returns every path below root's parent, so a write or an erase
// outside the data directory shows too.
func listing(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(filepath.Dir(root), func(path string, _ fs.DirEntry, err error) error {
		paths = append(paths, path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func dropsFile(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "drops"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDropWithoutARunningClient(t *testing.T) {
	dir := dropDataDir(t)
	want := slices.DeleteFunc(listing(t, dir), func(path string) bool {
		return strings.HasPrefix(path, filepath.Join(dir, dropID))
	})
	code, stdout, stderr := runDropTest(dropID, "--data-dir", dir)
	if code != 0 || stderr != "" {
		t.Fatalf("exit code = %d; stderr:\n%s", code, stderr)
	}
	wantText(t, "stdout", stdout, "Erased your copy of "+dropID, "111 bytes freed", "will not fetch it again")
	if got := listing(t, dir); !slices.Equal(got, want) {
		t.Errorf("left on disk:\n%q\nwant\n%q", got, want)
	}
	list := "trumpet-drops 1\ndataset=" + dropID + "\n"
	if got := dropsFile(t, dir); got != list {
		t.Errorf("drops = %q, want %q", got, list)
	}

	// Again: nothing changes.
	code, stdout, stderr = runDropTest("--data-dir", dir, dropID)
	if code != 0 || stderr != "" {
		t.Fatalf("second drop: exit code = %d; stderr:\n%s", code, stderr)
	}
	wantText(t, "stdout", stdout, "was not held")
	if got := listing(t, dir); !slices.Equal(got, want) || dropsFile(t, dir) != list {
		t.Errorf("a second drop changed the data directory: %q", got)
	}

	// A dataset that was never here is recorded all the same.
	never := strings.Repeat("3", 40)
	code, stdout, _ = runDropTest(never, "--data-dir", dir)
	wantText(t, "stdout", stdout, never+" was not held", "will not fetch it again")
	if code != 0 || dropsFile(t, dir) != list+"dataset="+never+"\n" {
		t.Errorf("exit code = %d, drops = %q", code, dropsFile(t, dir))
	}
}

func TestDropRefusesBadArguments(t *testing.T) {
	dir := dropDataDir(t)
	indexID := strings.Repeat("4", 40)
	writeDropFile(t, filepath.Join(dir, "feeds", "feed", "index", indexID, "entry"), 1)
	missing := filepath.Join(filepath.Dir(dir), "missing")
	before, drops := listing(t, dir), dropsFile(t, dir)
	for _, test := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "usage: trumpet drop"},
		{[]string{dropID, otherID}, 2, "usage: trumpet drop"},
		{[]string{"../.."}, 2, "usage: trumpet drop"},
		{[]string{filepath.Join(dir, dropID)}, 2, "usage: trumpet drop"},
		{[]string{dropID[:39]}, 2, "usage: trumpet drop"},
		{[]string{strings.Repeat("A", 40)}, 2, "lower-case"},
		{[]string{indexID}, 1, "the index cannot be dropped"},
		{[]string{dropID, "--data-dir", missing}, 1, "not a Trumpet data directory"},
	} {
		args := append([]string{"--data-dir", dir}, test.args...)
		code, stdout, stderr := runDropTest(args...)
		if code != test.code || stdout != "" {
			t.Errorf("drop %q: exit code = %d, want %d; stdout %q", test.args, code, test.code, stdout)
		}
		wantText(t, "stderr", stderr, test.want)
	}
	if got := listing(t, dir); !slices.Equal(got, before) || dropsFile(t, dir) != drops {
		t.Errorf("a refused drop changed the disk:\n%q\nwant\n%q", got, before)
	}
}

func TestDropReportsAnEraseThatFailed(t *testing.T) {
	dir := dropDataDir(t)
	folder := filepath.Join(dir, dropID)
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), folder); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	code, stdout, stderr := runDropTest(dropID, "--data-dir", dir)
	if code != 1 || stdout != "" {
		t.Errorf("exit code = %d, stdout = %q", code, stdout)
	}
	wantText(t, "stderr", stderr, "is recorded", "symbolic link")
	wantText(t, "drops", dropsFile(t, dir), dropID)
}

// The whole command against a running follow on the same data directory.
func TestDropWithARunningClient(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	if code, _, stderr := h.run("--space", "200G"); code != 0 {
		t.Fatalf("first run: exit code = %d; stderr:\n%s", code, stderr)
	}
	for _, id := range []string{dropID, otherID} {
		writeDropFile(t, filepath.Join(h.dataDir, id, "file"), 50)
	}
	var code int
	var stdout, stderr string
	h.during = func() { code, stdout, stderr = runDropTest(dropID, "--data-dir", h.dataDir) }
	followCode, followOut, followErr := h.run("--space", "200G")
	if followCode != 0 || code != 0 || stderr != "" {
		t.Fatalf("follow gave %d and drop %d; stderr:\n%s%s", followCode, code, followErr, stderr)
	}
	wantText(t, "drop's stdout", stdout, "Erased your copy of "+dropID, "50 bytes freed")
	wantText(t, "follow's stdout", followOut, "dataset dropped: "+dropID+"; 50 bytes freed")
	if _, err := os.Stat(filepath.Join(h.dataDir, dropID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dropped dataset is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.dataDir, otherID, "file")); err != nil {
		t.Errorf("another dataset was touched: %v", err)
	}
	if left, err := os.ReadDir(filepath.Join(h.dataDir, "control")); err != nil || len(left) != 0 {
		t.Errorf("left in control/: %v, %v", left, err)
	}
}

// A drop does not wait for the feed, which may never be found.
func TestDropWhileFollowWaitsForItsFeed(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	h.swarm.DHT.LoseAll()
	h.during = func() {} // lets the clock run for drops
	var code int
	var stdout, stderr string
	h.onWait = func(int, time.Duration) {
		writeDropFile(t, filepath.Join(h.dataDir, dropID, "file"), 50)
		code, stdout, stderr = runDropTest(dropID, "--data-dir", h.dataDir)
		h.publish()
	}
	followCode, _, followErr := h.run("--space", "200G")
	if followCode != 0 || h.waits != 1 || code != 0 || stderr != "" {
		t.Fatalf("follow gave %d after %d waits and drop %d; stderr:\n%s%s", followCode, h.waits, code, followErr, stderr)
	}
	wantText(t, "drop's stdout", stdout, "Erased your copy of "+dropID, "50 bytes freed")
	if _, err := os.Stat(filepath.Join(h.dataDir, dropID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dropped dataset is still there: %v", err)
	}
}

// A client that does not answer is not a success, and one that has gone does
// not matter: drop then does the work itself.
func TestDropWhenTheClientDoesNotAnswer(t *testing.T) {
	dir := dropDataDir(t)
	client, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	oldClock := followClock
	defer func() { followClock = oldClock }()
	onPoll := func() {}
	waited := false
	followClock = follow.ClockFunc{
		NowFunc: func() time.Time { return time.Unix(1_800_000_000, 0) },
		AfterFunc: func(d time.Duration) <-chan time.Time {
			fired := make(chan time.Time, 1)
			if d == dropPollInterval {
				onPoll()
			}
			if waited == (d == dropPollInterval) {
				fired <- time.Time{}
			}
			return fired
		},
	}

	code, stdout, stderr := runDropTest(dropID, "--data-dir", dir)
	if code != 1 || stdout != "" {
		t.Errorf("exit code = %d, stdout = %q; want a failure", code, stdout)
	}
	wantText(t, "stderr", stderr, "is recorded", "did not confirm")
	wantText(t, "drops", dropsFile(t, dir), dropID)
	if _, err := os.Stat(filepath.Join(dir, dropID)); err != nil {
		t.Errorf("drop erased files under a running client: %v", err)
	}

	// An answer that comes during the last wait still counts.
	answer := store.DropAnswer{Found: true, Freed: 7}
	onPoll = func() {
		requests, err := client.DropRequests()
		if err != nil || len(requests) != 1 {
			t.Fatalf("DropRequests = %+v, %v", requests, err)
		}
		if err := client.AnswerDrop(requests[0], answer); err != nil {
			t.Fatal(err)
		}
	}
	code, stdout, stderr = runDropTest(dropID, "--data-dir", dir)
	if code != 0 {
		t.Errorf("exit code = %d; stderr:\n%s", code, stderr)
	}
	wantText(t, "stdout", stdout, "7 bytes freed")

	// A client that answers that it could not erase is not a success either.
	answer = store.DropAnswer{Found: true, Freed: 7, Problem: "file in use"}
	code, stdout, stderr = runDropTest(dropID, "--data-dir", dir)
	if code != 1 || stdout != "" {
		t.Errorf("exit code = %d, stdout = %q; want a failure", code, stdout)
	}
	wantText(t, "stderr", stderr, "is recorded", "7 bytes freed", "file in use")

	waited = true
	onPoll = func() { client.Close() }
	code, stdout, stderr = runDropTest(dropID, "--data-dir", dir)
	if code != 0 {
		t.Errorf("exit code = %d; stderr:\n%s", code, stderr)
	}
	wantText(t, "stdout", stdout, "111 bytes freed")
}

func TestDropInterrupted(t *testing.T) {
	dir := dropDataDir(t)
	client, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	oldContext := retrieveSignalContext
	defer func() { retrieveSignalContext = oldContext }()
	retrieveSignalContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx, cancel
	}
	code, _, stderr := runDropTest(dropID, "--data-dir", dir)
	if code != 130 {
		t.Errorf("exit code = %d, want 130", code)
	}
	wantText(t, "stderr", stderr, "is recorded", "interrupted")

	// With no client running, nothing has begun yet.
	client.Close()
	before, drops := listing(t, dir), dropsFile(t, dir)
	code, stdout, stderr := runDropTest(otherID, "--data-dir", dir)
	if code != 130 || stdout != "" {
		t.Errorf("exit code = %d, stdout = %q; want 130", code, stdout)
	}
	wantText(t, "stderr", stderr, "interrupted")
	if got := listing(t, dir); !slices.Equal(got, before) || dropsFile(t, dir) != drops {
		t.Errorf("an interrupted drop changed the disk: %q", got)
	}
}
