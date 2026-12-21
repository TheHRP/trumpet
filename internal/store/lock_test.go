package store

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenSecondFailsWhileLockedAndSucceedsAfterClose(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	first, err := Open(dir)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}

	second, err := Open(dir)
	if !errors.Is(err, ErrAlreadyInUse) {
		t.Fatalf("second Open error = %v, want ErrAlreadyInUse", err)
	}
	if second != nil {
		second.Close()
		t.Fatal("second Open returned a store with the lock")
	}
	if !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("second Open error does not say already in use: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	third, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	if err := third.Close(); err != nil {
		t.Fatalf("third Close: %v", err)
	}
}

func TestLockIsReleasedWhenProcessDies(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(), "TRUMPET_STORE_LOCK_HELPER="+dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper process: %v\n%s", err, output)
	}

	s, err = Open(dir)
	if err != nil {
		t.Fatalf("Open after helper exited without Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestLockHelperProcess is run as a child by TestLockIsReleasedWhenProcessDies.
// os.Exit deliberately bypasses cleanup so the test exercises process death.
func TestLockHelperProcess(t *testing.T) {
	dir := os.Getenv("TRUMPET_STORE_LOCK_HELPER")
	if dir == "" {
		return
	}
	if _, err := Open(dir); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}
