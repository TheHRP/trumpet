package store

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordFirstSeenBatchWritesEachKeyOnce(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1700000000, 0).UTC()
	keys := []FirstSeenKey{
		{Kind: FirstSeenEntry, Hash: "aa"},
		{Kind: FirstSeenStatement, Hash: "bb"},
		{Kind: FirstSeenEntry, Hash: "aa"},
	}
	records, err := s.RecordFirstSeenBatch(keys, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	path, err := s.FirstSeenPath()
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(contents), "\n"); got != 3 {
		t.Fatalf("first-seen has %d lines, want header plus 2", got)
	}
	later := now.Add(time.Hour)
	again, err := s.RecordFirstSeenBatch(keys, later)
	if err != nil {
		t.Fatal(err)
	}
	for key, seen := range records {
		if !again[key].Equal(seen) {
			t.Fatalf("first-seen for %+v changed from %v to %v", key, seen, again[key])
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(contents) {
		t.Fatal("recording the same keys appended new lines")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary first-seen remains: %v", err)
	}
}

func TestRecordFirstSeenBatchMatchesRepeatedSingleWrites(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	later := now.Add(time.Hour)
	keys := []FirstSeenKey{
		{Kind: FirstSeenEntry, Hash: "existing"},
		{Kind: FirstSeenStatement, Hash: "bb"},
		{Kind: FirstSeenEntry, Hash: "aa"},
		{Kind: FirstSeenEntry, Hash: "aa"},
		{Kind: FirstSeenStatement, Hash: "bb"},
	}

	cases := []struct {
		name     string
		missing  bool
		contents []byte
	}{
		{
			name: "intact",
			contents: []byte(firstSeenHeader + "\n" +
				"seen=100\tentry=existing\n" +
				"seen=101\tstatement=old-statement\n"),
		},
		{
			name: "torn",
			contents: []byte(firstSeenHeader + "\n" +
				"seen=100\tentry=existing\n" +
				"seen=200\tentry=torn"),
		},
		{
			name:     "lost",
			contents: []byte(firstSeenHeader + "\nseen=1\tentry=bad\n\n"),
		},
		{
			name:    "missing",
			missing: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			batchStore := openTestStore(t)
			singleStore := openTestStore(t)
			restoreStore := openTestStore(t)
			for _, s := range []*Store{batchStore, singleStore, restoreStore} {
				if _, err := s.LoadDurable(now); err != nil {
					t.Fatal(err)
				}
				path, err := s.FirstSeenPath()
				if err != nil {
					t.Fatal(err)
				}
				if tc.missing {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err := os.WriteFile(path, tc.contents, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			batchRecords, err := batchStore.RecordFirstSeenBatch(keys, later)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range keys {
				if _, err := singleStore.RecordFirstSeen(key.Kind, key.Hash, later); err != nil {
					t.Fatal(err)
				}
			}
			if err := restoreStore.RestoreFirstSeen(keys, later); err != nil {
				t.Fatal(err)
			}

			batchPath, _ := batchStore.FirstSeenPath()
			singlePath, _ := singleStore.FirstSeenPath()
			restorePath, _ := restoreStore.FirstSeenPath()
			batchBytes, err := os.ReadFile(batchPath)
			if err != nil {
				t.Fatal(err)
			}
			singleBytes, err := os.ReadFile(singlePath)
			if err != nil {
				t.Fatal(err)
			}
			restoreBytes, err := os.ReadFile(restorePath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(batchBytes, singleBytes) {
				t.Fatalf("batch and repeated single writes differ:\nbatch:\n%s\nsingle:\n%s", batchBytes, singleBytes)
			}
			if !bytes.Equal(batchBytes, restoreBytes) {
				t.Fatalf("batch and RestoreFirstSeen differ:\nbatch:\n%s\nrestore:\n%s", batchBytes, restoreBytes)
			}

			singleRecords, _, err := singleStore.LoadFirstSeen(later)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range keys {
				if !batchRecords[key].Equal(singleRecords[key]) {
					t.Fatalf("first-seen for %+v: batch %v, single %v", key, batchRecords[key], singleRecords[key])
				}
			}
			// The intact and torn logs keep their old times. A lost or
			// missing log starts every timer at the injected clock.
			if tc.name == "intact" || tc.name == "torn" {
				if got := batchRecords[FirstSeenKey{Kind: FirstSeenEntry, Hash: "existing"}]; !got.Equal(time.Unix(100, 0)) {
					t.Fatalf("existing first-seen = %v, want 100", got)
				}
			}
			for _, key := range []FirstSeenKey{
				{Kind: FirstSeenEntry, Hash: "aa"},
				{Kind: FirstSeenStatement, Hash: "bb"},
			} {
				if got := batchRecords[key]; !got.Equal(later) {
					t.Fatalf("new first-seen for %+v = %v, want %v", key, got, later)
				}
			}
		})
	}
}

func TestRecordFirstSeenBatchInvalidKeyChangesNothing(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.RecordFirstSeen(FirstSeenEntry, "keep", now); err != nil {
		t.Fatal(err)
	}
	path, _ := s.FirstSeenPath()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.RecordFirstSeenBatch([]FirstSeenKey{
		{Kind: FirstSeenEntry, Hash: "new"},
		{Kind: FirstSeenKind("unknown"), Hash: "bad"},
	}, now.Add(time.Hour))
	if err == nil {
		t.Fatal("batch accepted an invalid key")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("invalid batch changed the first-seen log")
	}
}

func TestFirstSeenStatementsSnapshotDoesNotReturnLostCache(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1700000000, 0)
	key := FirstSeenKey{Kind: FirstSeenStatement, Hash: "statementhash"}
	if _, err := s.RecordFirstSeenBatch([]FirstSeenKey{key}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.LoadFirstSeenStatementsSnapshot(now); err != nil {
		t.Fatal(err)
	}
	path, err := s.FirstSeenPath()
	if err != nil {
		t.Fatal(err)
	}
	// Same-size damage still changes the mtime; the snapshot must not
	// return the warmed statement times after the log is lost.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), int(info.Size())), 0o600); err != nil {
		t.Fatal(err)
	}
	changed := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	records, status, err := s.LoadFirstSeenStatementsSnapshot(now)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Lost {
		t.Fatalf("status = %+v, want lost", status)
	}
	if len(records) != 0 {
		t.Fatalf("lost snapshot returned %d records, want 0", len(records))
	}
}

// A time too large for time.Time could look old and end a 30-day wait at once.
func TestFirstSeenOutOfRangeLosesTheLog(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	if _, err := s.RecordEntryFirstSeen("a", now); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root(), "first-seen")
	contents := fmt.Sprintf("%s\nseen=%d\tentry=a\n", firstSeenHeader, int64(maxUnixSeconds)+1)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if records, status, err := s.LoadFirstSeen(now); err != nil || !status.Lost || len(records) != 0 {
		t.Fatalf("records = %v, status = %+v, err = %v; want a lost log", records, status, err)
	}
	if seen, _, err := s.ObserveFirstSeen(FirstSeenEntry, "a", now); err != nil || !seen.Equal(now) {
		t.Errorf("the wait starts at %v, %v; want now", seen, err)
	}
}
