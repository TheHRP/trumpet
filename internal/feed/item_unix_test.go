//go:build !windows

package feed

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestLoadItemRefusesASwappedPath replaces the item file between the check
// and the open, which is the window another process could use.
func TestLoadItemRefusesASwappedPath(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.item")
	if err := SaveRecord(outside, testVectorRecord(t)); err != nil {
		t.Fatal(err)
	}
	for name, swap := range map[string]func(path string) error{
		"FIFO":          func(path string) error { return syscall.Mkfifo(path, 0o600) },
		"symbolic link": func(path string) error { return os.Symlink(outside, path) },
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "root.item")
			if err := SaveRecord(path, testVectorRecord(t)); err != nil {
				t.Fatal(err)
			}
			checked, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := swap(path); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := loadCheckedItem(path, checked)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("the swapped path was read")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the open blocked")
			}
		})
	}
}
