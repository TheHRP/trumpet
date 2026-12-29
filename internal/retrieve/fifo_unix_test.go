//go:build unix

package retrieve

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO in the source folder must not make a rebuild wait for a writer.
func TestRebuildSkipsAFIFO(t *testing.T) {
	f := newFeedFixture(t, "open")
	d := f.publish("demo", map[string]string{"a.txt": "a"})[0]
	from := f.volunteer()
	for _, path := range []string{
		filepath.Join(from, d.ID, "manifest"),
		filepath.Join(from, "feeds", f.address.String(), "index", "current"),
	} {
		f.check(os.Remove(path))
		f.check(syscall.Mkfifo(path, 0o644))
	}
	f.check(os.CopyFS(filepath.Join(from, "index"), os.DirFS(filepath.Join(f.work, "index"))))
	done := make(chan rebuildRunResult, 1)
	go func() { done <- f.rebuild(t.TempDir(), offlineFrom(from)) }()
	select {
	case got := <-done:
		got.want(t, 0, 0, "is not a regular file")
	case <-time.After(20 * time.Second):
		t.Fatal("the rebuild waits on a FIFO")
	}
}
