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
