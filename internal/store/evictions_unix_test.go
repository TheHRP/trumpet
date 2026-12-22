package store

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEvictionLedgerRejectsOutOfRangeEntryTime(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	feed := "feed-one"
	datasetID := strings.Repeat("4", 40)

	for _, seconds := range []int64{maxUnixSeconds + 1, math.MaxInt64} {
		contents := fmt.Sprintf("%s\ntime=%d\tfeed=%s\tdataset=%s\tbytes=123\n", evictionsHeader, seconds, feed, datasetID)
		if err := os.WriteFile(filepath.Join(s.Root(), "evictions"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		entries, status, err := s.LoadEvictions(now)
		if err != nil {
			t.Fatalf("LoadEvictions(time=%d): %v", seconds, err)
		}
		if entries != nil {
			t.Fatalf("time=%d returned entries from a rejected ledger: %+v", seconds, entries)
		}
		if status.Valid || !status.Lost {
			t.Fatalf("time=%d status = %+v, want lost ledger", seconds, status)
		}
		wantBlock := now.Add(evictionLossBlock)
		if !status.BlockedUntil.Equal(wantBlock) {
			t.Fatalf("time=%d blocked until = %v, want %v", seconds, status.BlockedUntil, wantBlock)
		}
	}
}

func TestEvictionLedgerAcceptsLargestSafeEntryTime(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	feed := "feed-one"
	datasetID := strings.Repeat("4", 40)
	contents := fmt.Sprintf("%s\ntime=%d\tfeed=%s\tdataset=%s\tbytes=123\n", evictionsHeader, int64(maxUnixSeconds), feed, datasetID)
	if err := os.WriteFile(filepath.Join(s.Root(), "evictions"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, status, err := s.LoadEvictions(now)
	if err != nil || !status.Valid || status.Lost {
		t.Fatalf("LoadEvictions at the safe bound = %+v, %v", status, err)
	}
	if len(entries) != 1 || entries[0].Time.Unix() != maxUnixSeconds {
		t.Fatalf("entries at the safe bound = %+v", entries)
	}
	total, err := s.EvictedBytesLast7Days(feed, now)
	if err != nil || total != 123 {
		t.Fatalf("safe future entry total = %d, %v; want 123", total, err)
	}
}

func TestEvictionBlockedRejectsOutOfRangeDurableTime(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}

	for _, seconds := range []int64{maxUnixSeconds + 1, math.MaxInt64} {
		contents := fmt.Sprintf("%s\nblocked-until=%d\n", evictionsHeader, seconds)
		if err := os.WriteFile(filepath.Join(s.Root(), "evictions"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		blocked, until, err := s.EvictionBlocked(now)
		if err != nil {
			t.Fatalf("EvictionBlocked(blocked-until=%d): %v", seconds, err)
		}
		wantBlock := now.Add(evictionLossBlock)
		if !blocked || !until.Equal(wantBlock) {
			t.Fatalf("EvictionBlocked(blocked-until=%d) = %v, %v; want true, %v", seconds, blocked, until, wantBlock)
		}
		written, err := os.ReadFile(filepath.Join(s.Root(), "evictions"))
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("%s\nblocked-until=%d\n", evictionsHeader, wantBlock.Unix())
		if string(written) != want {
			t.Fatalf("ledger after rejected block = %q, want %q", written, want)
		}
	}
}

func TestEvictionBlockedAcceptsLargestSafeDurableTime(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	contents := fmt.Sprintf("%s\nblocked-until=%d\n", evictionsHeader, int64(maxUnixSeconds))
	if err := os.WriteFile(filepath.Join(s.Root(), "evictions"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}

	blocked, until, err := s.EvictionBlocked(now)
	if err != nil || !blocked || until.Unix() != maxUnixSeconds {
		t.Fatalf("EvictionBlocked at the safe bound = %v, %v, %v", blocked, until, err)
	}
}

func TestClientIDRejectsOutOfRangeCreationTime(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}

	for _, seconds := range []int64{maxUnixSeconds + 1, math.MaxInt64} {
		contents := fmt.Sprintf("%s\n%s\ncreated=%d\n", clientIDHeader, strings.Repeat("a", 64), seconds)
		if err := os.WriteFile(filepath.Join(s.Root(), "client-id"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		identity, err := s.LoadClientID(now)
		if err != nil {
			t.Fatalf("LoadClientID(created=%d): %v", seconds, err)
		}
		if !identity.Replaced {
			t.Fatalf("created=%d did not force a safe replacement identity", seconds)
		}
		if !identity.CreatedAt.Equal(now) {
			t.Fatalf("replacement created at = %v, want %v", identity.CreatedAt, now)
		}
		if !identity.AutomaticEvictionBlocked(now) {
			t.Fatalf("replacement for created=%d did not start the 30-day block", seconds)
		}
	}
}

func TestClientIDExtremeCreationTimeFailsClosed(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	identity := ClientIdentity{CreatedAt: time.Unix(maxUnixSeconds, 0)}
	if until := identity.EvictionBlockedUntil(); until.Unix() != maxUnixSeconds {
		t.Fatalf("blocked until = %v, want the latest safe Unix second", until)
	}
	if !identity.AutomaticEvictionBlocked(now) {
		t.Fatal("extreme creation time opened the 30-day automatic-eviction block")
	}
	if warning, ok := identity.Warning(now); !ok || !strings.Contains(warning, "automatic eviction is disabled") {
		t.Fatalf("warning = %q, %v; want a block warning", warning, ok)
	}
}

func TestSumEvictionsUsesRawUnixSeconds(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	feed := "feed-one"
	entries := []Eviction{{Time: time.Unix(maxUnixSeconds, 0), Feed: feed, Bytes: 50}}

	total, err := sumEvictions(entries, feed, now)
	if err != nil || total != 50 {
		t.Fatalf("sumEvictions at the safe bound = %d, %v; want 50", total, err)
	}

	entries[0].Time = time.Unix(maxUnixSeconds+1, 0)
	if _, err := sumEvictions(entries, feed, now); err == nil {
		t.Fatal("sumEvictions accepted an out-of-range entry time")
	}
	if _, err := sumEvictions(nil, feed, time.Unix(math.MaxInt64, 0)); err == nil {
		t.Fatal("sumEvictions accepted an out-of-range current time")
	}
}
