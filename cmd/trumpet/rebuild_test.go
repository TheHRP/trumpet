package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/retrieve"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestRebuildCommand(t *testing.T) {
	base := t.TempDir()
	work := filepath.Join(base, "work")
	id := toot39IdentityFor(t, base)
	toot39WriteFile(t, filepath.Join(base, "source", "docs", "xyz.pdf"), []byte("the pdf"), 0o644)
	toot39WriteFile(t, filepath.Join(base, "source", "a.txt"), []byte("a"), 0o644)
	toot39Publish(t, filepath.Join(base, "source"), work, id)
	address := id.address.String()
	dest := filepath.Join(t.TempDir(), "out")

	inside := filepath.Join(work, "out")
	for _, args := range [][]string{
		{"rebuild"},
		{"rebuild", address},
		{"rebuild", "trumpet1-short", dest},
		{"rebuild", strings.Repeat("0", 40), dest},
		{"rebuild", "--offline", address, dest},
		{"rebuild", "--from", filepath.Join(base, "missing"), address, dest},
		{"rebuild", "--from", work, "--offline", address, inside},
	} {
		if code, _, stderr := toot39Run(t, args...); code != 2 {
			t.Errorf("%v: exit code = %d, want 2; stderr:\n%s", args, code, stderr)
		}
	}
	for _, path := range []string{dest, inside} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("a refused rebuild created %s", path)
		}
	}

	oldOpen := openRetrieveClient
	defer func() { openRetrieveClient = oldOpen }()
	openRetrieveClient = func(string, int) (swarm.FollowerClient, func(), error) {
		t.Error("--offline opened a swarm client")
		return nil, nil, os.ErrInvalid
	}
	offline := func(from string) (int, string, string) {
		t.Helper()
		code, stdout, stderr := toot39Run(t, "rebuild", "--from", from, "--offline", "--collection", "demo", address, dest)
		if left, _ := filepath.Glob(filepath.Join(dest, ".trumpet-rebuild-*")); len(left) != 0 {
			t.Errorf("temporary data left behind: %v", left)
		}
		return code, stdout, stderr
	}
	code, stdout, stderr := offline(work)
	if want := "demo/a.txt\ndemo/docs/xyz.pdf\nrestored 2 file(s), 0 already present, 0 problem(s)\n"; code != 0 || stdout != want {
		t.Fatalf("exit code = %d, stdout = %q, want %q; stderr:\n%s", code, stdout, want, stderr)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "demo", "docs", "xyz.pdf")); err != nil || string(got) != "the pdf" {
		t.Errorf("xyz.pdf = %q, %v", got, err)
	}
	if code, stdout, _ := offline(work); code != 0 || stdout != "restored 0 file(s), 2 already present, 0 problem(s)\n" {
		t.Errorf("second run: exit code = %d, stdout = %q", code, stdout)
	}
	toot39WriteFile(t, filepath.Join(dest, "demo", "a.txt"), []byte("mine"), 0o644)
	if code, _, stderr := offline(work); code != retrieveExitPartial || !strings.Contains(stderr, "demo/a.txt") {
		t.Errorf("wrong file: exit code = %d, want %d; stderr:\n%s", code, retrieveExitPartial, stderr)
	}
	if code, _, _ := offline(filepath.Join(work, publish.IndexDirectory)); code != retrieveExitUnverified {
		t.Errorf("no index: exit code = %d, want %d", code, retrieveExitUnverified)
	}
}

func TestRebuildHidesControlCharacters(t *testing.T) {
	const bad = "a\x1b[2J\nrestored 9 file(s)\u202e.txt"
	var stdout, stderr strings.Builder
	reportRebuild(retrieve.RebuildResult{Restored: []string{bad}, Problems: []string{bad}}, fmt.Errorf("x: %s", bad), &stdout, &stderr)
	for _, output := range []string{stdout.String(), stderr.String()} {
		if strings.ContainsAny(output, "\x1b\u202e") || strings.Count(output, "\n") != 2 {
			t.Errorf("output = %q", output)
		}
	}
}
