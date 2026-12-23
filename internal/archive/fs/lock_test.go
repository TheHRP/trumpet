package archivefs

import (
	"errors"
	"testing"
)

func TestLockIsExclusiveAndReleased(t *testing.T) {
	dir, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first, err := dir.Lock()
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	second, err := dir.Lock()
	if err == nil {
		second.Release()
		t.Fatal("second Lock succeeded while the first was held")
	}
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("second Lock error = %v, want ErrLocked", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	third, err := dir.Lock()
	if err != nil {
		t.Fatalf("Lock after Release: %v", err)
	}
	if err := third.Release(); err != nil {
		t.Fatal(err)
	}
}
