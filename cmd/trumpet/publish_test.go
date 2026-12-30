package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/publish"
)

func TestReorderPublishArgsKeepsFlagsAfterDirectory(t *testing.T) {
	positional, flags := reorderPublishArgs([]string{"demo", "--work-dir", "work", "--no-seed", "--weight=2", "--copy"})
	if !reflect.DeepEqual(positional, []string{"demo"}) {
		t.Fatalf("positional = %v", positional)
	}
	want := []string{"--work-dir", "work", "--no-seed", "--weight=2", "--copy"}
	if !reflect.DeepEqual(flags, want) {
		t.Fatalf("flags = %v, want %v", flags, want)
	}
}

func TestPublishRequiresDirectoryAndFeedKey(t *testing.T) {
	var stdout, stderr bytesBuffer
	if code := runPublish(nil, &stdout, &stderr); code != 2 {
		t.Fatalf("no args exit = %d, want 2", code)
	}
	if code := runPublish([]string{"demo"}, &stdout, &stderr); code != 2 {
		t.Fatalf("no feed key exit = %d, want 2", code)
	}
}

type bytesBuffer struct {
	data []byte
}

func (b *bytesBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	return len(p), nil
}

func (b *bytesBuffer) String() string { return string(b.data) }

func TestReorderPublishArgsKeepsDoubleDash(t *testing.T) {
	positional, flags := reorderPublishArgs([]string{"--work-dir", "work", "--", "--copy"})
	if !reflect.DeepEqual(positional, []string{"--copy"}) {
		t.Fatalf("positional = %v", positional)
	}
	want := []string{"--work-dir", "work", "--"}
	if !reflect.DeepEqual(flags, want) {
		t.Fatalf("flags = %v, want %v", flags, want)
	}
}

func TestPublishSeedOnlyTakesNoDirectoryAndNeedsAFeedKey(t *testing.T) {
	var stdout, stderr bytesBuffer
	if code := runPublish([]string{"--seed-only", "demo", "--feed-key", "feed.key"}, &stdout, &stderr); code != 2 {
		t.Fatalf("seed-only with a directory exit = %d, want 2", code)
	}
	stdout.data = nil
	stderr.data = nil
	if code := runPublish([]string{"--seed-only"}, &stdout, &stderr); code != 2 {
		t.Fatalf("seed-only without a feed key exit = %d, want 2", code)
	}
	stdout.data = nil
	stderr.data = nil
	if code := runPublish([]string{"--seed-only", "--no-seed", "--feed-key", "feed.key"}, &stdout, &stderr); code != 2 {
		t.Fatalf("seed-only with --no-seed exit = %d, want 2", code)
	}
	stdout.data = nil
	stderr.data = nil
	if code := runPublish([]string{"--seed-only", "--policy", "policy.txt", "--feed-key", "feed.key"}, &stdout, &stderr); code != 2 {
		t.Fatalf("seed-only with --policy exit = %d, want 2", code)
	}
}

func TestPublishStatus(t *testing.T) {
	base := t.TempDir()
	id := toot39IdentityFor(t, base)
	source, work := filepath.Join(base, "source"), filepath.Join(base, "work")
	toot39WriteFile(t, filepath.Join(source, "a.txt"), []byte("a"), 0o644)
	toot39Publish(t, source, work, id)
	if code, _, stderr := toot39Run(t, "publish", "--status", "--work-dir", work); code != 2 || !strings.Contains(stderr, "--status needs --seed-only") {
		t.Errorf("--status alone: exit %d, %s", code, stderr)
	}
	code, stdout, stderr := toot39Run(t, "publish", "--seed-only", "--status", "--work-dir", work)
	if code != 0 || !strings.Contains(stdout, "demo-000001: 0 of 5 verified holders (not audited yet)") ||
		!strings.Contains(stdout, "0 of 2 datasets have 5 verified holders") || strings.Contains(stdout, "can stop") {
		t.Errorf("status: exit %d\n%s\n%s", code, stdout, stderr)
	}
}

func TestReorderPublishArgsModeFlagsAreBoolean(t *testing.T) {
	for _, mode := range []string{"--seed-only", "--status", "--repair-root-item"} {
		args := []string{mode, "--work-dir", "work", "--feed-key", "feed.key"}
		positional, flags := reorderPublishArgs(args)
		if len(positional) != 0 || !slices.Equal(flags, args) {
			t.Fatalf("reorder %v = %v, %v; want the flags unchanged", args, positional, flags)
		}
	}
}

// interruptClock cancels the run the first time the online half asks for the
// time, which is while it opens the work directory.
type interruptClock struct {
	publish.Clock
	cancel context.CancelFunc
}

func (c interruptClock) Now() time.Time {
	c.cancel()
	return time.Unix(1700000000, 0).UTC()
}

func TestServeOnlineInterruptDoesNotHideOpenError(t *testing.T) {
	base := t.TempDir()
	id := toot39IdentityFor(t, base)
	source := filepath.Join(base, "source")
	work := filepath.Join(base, "work")
	toot39WriteFile(t, filepath.Join(source, "a.txt"), []byte("a"), 0o644)
	toot39Publish(t, source, work, id)
	serve := func() error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		return serveOnline(ctx, publish.OnlineOptions{
			WorkDir:     work,
			FeedKeyPath: id.feedPath,
			Clock:       interruptClock{cancel: cancel},
		})
	}
	if err := serve(); err != nil {
		t.Fatalf("interrupted open of a good work directory: %v, want a clean stop", err)
	}
	if err := os.Remove(filepath.Join(work, "index", "policy.txt")); err != nil {
		t.Fatal(err)
	}
	if err := serve(); err == nil {
		t.Fatal("an interrupt hid the damaged index")
	}
}

func TestCleanStopNeedsThisCommandsInterrupt(t *testing.T) {
	live := context.Background()
	done, cancel := context.WithCancel(live)
	cancel()
	wrapped := fmt.Errorf("seed: %w", context.Canceled)
	if !cleanStop(done, wrapped) {
		t.Error("an interrupt was not a clean stop")
	}
	if cleanStop(live, wrapped) {
		t.Error("a cancellation without an interrupt was a clean stop")
	}
	if cleanStop(done, errors.New("disk error")) {
		t.Error("an interrupt hid a real error")
	}
}
