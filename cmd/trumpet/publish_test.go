package main

import (
	"reflect"
	"testing"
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

func TestReorderPublishArgsSeedOnlyIsABooleanFlag(t *testing.T) {
	positional, flags := reorderPublishArgs([]string{"--seed-only", "--work-dir", "work", "--port", "1234"})
	if len(positional) != 0 {
		t.Fatalf("positional = %v, want none", positional)
	}
	want := []string{"--seed-only", "--work-dir", "work", "--port", "1234"}
	if len(flags) != len(want) {
		t.Fatalf("flags = %v, want %v", flags, want)
	}
	for i := range want {
		if flags[i] != want[i] {
			t.Fatalf("flags = %v, want %v", flags, want)
		}
	}
}
