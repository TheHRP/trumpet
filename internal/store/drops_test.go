package store

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var dropNow = time.Unix(1_800_000_000, 0)

func TestEraseDatasetRemovesEveryCopyAndNothingElse(t *testing.T) {
	s := openTestStore(t)
	id, other := strings.Repeat("1", 40), strings.Repeat("2", 40)
	for _, folder := range []string{"", "quarantine", "partial"} {
		writeTestFile(t, filepath.Join(s.Root(), folder, id, "ab", "file"), 10)
		writeTestFile(t, filepath.Join(s.Root(), folder, other, "file"), 20)
	}
	freed, found, err := s.EraseDataset(id)
	if err != nil || !found || freed != 30 {
		t.Fatalf("EraseDataset = %d, %v, %v; want 30 bytes found", freed, found, err)
	}
	for _, folder := range []string{"", "quarantine", "partial"} {
		if _, err := os.Lstat(filepath.Join(s.Root(), folder, id)); !os.IsNotExist(err) {
			t.Errorf("the copy in %q is still there: %v", folder, err)
		}
		if _, err := os.Stat(filepath.Join(s.Root(), folder, other, "file")); err != nil {
			t.Errorf("another dataset was touched: %v", err)
		}
	}
	if freed, found, err := s.EraseDataset(id); err != nil || found || freed != 0 {
		t.Errorf("a second erase = %d, %v, %v", freed, found, err)
	}
	if _, _, err := s.EraseDataset("../" + other); err == nil {
		t.Error("a path was accepted as a dataset ID")
	}
}

func TestRequestDrop(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.LoadDurable(dropNow); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("1", 40)
	request := func() (*DropHandoff, DropRequest) {
		t.Helper()
		handoff, err := RequestDrop(s.Root(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := handoff.Answer(); ok || err != nil {
			t.Fatalf("an answer before the client gave one: %v, %v", ok, err)
		}
		requests, err := s.DropRequests()
		if err != nil || len(requests) != 1 || requests[0].DatasetID != id {
			t.Fatalf("DropRequests = %+v, %v", requests, err)
		}
		return handoff, requests[0]
	}
	first, waiting := request()
	want := DropAnswer{Found: true, Freed: 12, Problem: "file in use"}
	if err := s.AnswerDrop(waiting, DropAnswer{Found: true, Freed: 12, Problem: "file\nin use"}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := first.Answer(); !ok || err != nil || got != want {
		t.Errorf("Answer = %+v, %v, %v; want %+v", got, ok, err, want)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// A second drop appends nothing, and a command that gives up leaves
	// nothing behind.
	second, again := request()
	if again.Offset != waiting.Offset {
		t.Errorf("dropping twice moved the end of the list from %d to %d", waiting.Offset, again.Offset)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(filepath.Join(s.Root(), "control")); err != nil || len(left) != 0 {
		t.Errorf("left in control/: %v, %v", left, err)
	}
}

func TestDropRequestsSkipsWhatItCannotTrust(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.LoadDurable(dropNow); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.Root(), "control"), 0o700); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("1", 40)
	for name, text := range map[string]string{
		"later.request":   "trumpet-control-request 2\ndataset=" + id + "\noffset=0\n",
		"path.request":    "trumpet-control-request 1\ndataset=../..\noffset=0\n",
		"ahead.request":   "trumpet-control-request 1\ndataset=" + id + "\noffset=9999\n",
		"half.request":    "trumpet-control-request 1\ndataset=" + id + "\n",
		"new.request.tmp": "trumpet-control-request 1\ndataset=" + id + "\noffset=0\n",
	} {
		if err := os.WriteFile(filepath.Join(s.Root(), "control", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if requests, err := s.DropRequests(); err != nil || len(requests) != 0 {
		t.Errorf("DropRequests = %+v, %v; want none", requests, err)
	}
}

// Without the lock, a lost list is not replaced: that would forget old drops.
func TestRequestDropRefusesALostList(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.LoadDurable(dropNow); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root(), "drops")
	if err := os.WriteFile(path, []byte("damaged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestDrop(s.Root(), strings.Repeat("1", 40)); err == nil || !strings.Contains(err.Error(), "drop list") {
		t.Errorf("RequestDrop = %v, want a refusal", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "damaged\n" {
		t.Errorf("the lost list became %q, %v", got, err)
	}
}

// A line that another process is still writing is not a damaged list.
func TestLoadDropsWaitsForAnAppend(t *testing.T) {
	s := openTestStore(t)
	id := strings.Repeat("1", 40)
	if err := s.RecordDrop(id, dropNow); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root(), "drops")
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, whole[:len(whole)-5], 0o600); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(5*time.Millisecond, func() { _ = os.WriteFile(path, whole, 0o600) })
	drops, status, err := s.LoadDrops(dropNow)
	if _, ok := drops[id]; !ok || err != nil || status.Blocked {
		t.Errorf("LoadDrops = %v, %+v, %v", drops, status, err)
	}
}

// A copy that cannot be looked for must not pass for one that is not there.
func TestDroppedOnDiskReportsWhatItCannotCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows reports a path below a file as missing")
	}
	s := openTestStore(t)
	id := strings.Repeat("1", 40)
	drops := map[string]struct{}{id: {}}
	if ids, err := s.DroppedOnDisk(drops); err != nil || len(ids) != 0 {
		t.Fatalf("DroppedOnDisk = %v, %v; want none", ids, err)
	}
	writeTestFile(t, filepath.Join(s.Root(), "quarantine"), 1)
	if ids, err := s.DroppedOnDisk(drops); err != nil || len(ids) != 1 {
		t.Errorf("DroppedOnDisk = %v, %v; want the dataset", ids, err)
	}
	if _, _, err := s.EraseDataset(id); err == nil {
		t.Error("EraseDataset hid that it could not look")
	}
}

func TestOpenRemovesWhatCrashedCommandsLeft(t *testing.T) {
	s := openTestStore(t)
	control := filepath.Join(s.Root(), "control")
	old := time.Now().Add(-2 * staleControlAge)
	for _, name := range []string{"a.ack", "b.request", "c.ack.tmp", "other", "new.ack"} {
		writeTestFile(t, filepath.Join(control, name), 1)
		if name != "new.ack" {
			if err := os.Chtimes(filepath.Join(control, name), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenExisting(s.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	entries, err := os.ReadDir(control)
	if err != nil || len(entries) != 2 || entries[0].Name() != "new.ack" || entries[1].Name() != "other" {
		t.Errorf("control/ holds %v, %v; want new.ack and other", entries, err)
	}
}
