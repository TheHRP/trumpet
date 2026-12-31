package store

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestClientIDStableAcrossReopenAndLossStartsSafetyWindow(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	now := time.Unix(1_700_000_000, 0)

	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.LoadClientID(now)
	if err != nil {
		t.Fatalf("LoadClientID: %v", err)
	}
	if first.ID == (ClientID{}) {
		t.Fatal("client ID is all zero")
	}
	if first.Replaced {
		t.Fatal("first client ID was reported as a replacement")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	second, err := s.LoadClientID(now.Add(time.Hour))
	if err != nil {
		t.Fatalf("LoadClientID after reopen: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("client ID changed across reopen: %s != %s", second.ID, first.ID)
	}

	if err := os.Remove(filepath.Join(dir, "client-id")); err != nil {
		t.Fatal(err)
	}
	later := now.Add(48 * time.Hour)
	third, err := s.LoadClientID(later)
	if err != nil {
		t.Fatalf("LoadClientID after loss: %v", err)
	}
	if third.ID == first.ID {
		t.Fatal("lost client ID was reused")
	}
	if !third.Replaced {
		t.Fatal("replacement client ID was not marked as replaced")
	}
	if !third.CreatedAt.Equal(later) {
		t.Fatalf("replacement creation time = %v, want %v", third.CreatedAt, later)
	}
	if !third.AutomaticEvictionBlocked(later) {
		t.Fatal("new client ID did not block automatic eviction")
	}
	if warning, ok := third.Warning(later); !ok || !strings.Contains(warning, "new client ID") {
		t.Fatalf("replacement warning = %q, %v", warning, ok)
	}
}

func TestFirstSeenWriteOnceTornTailAndLoss(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	entry := strings.Repeat("a", 64)
	statement := strings.Repeat("b", 52)

	first := now.Add(-time.Hour)
	if _, err := s.RecordFirstSeen(FirstSeenEntry, entry, first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordFirstSeen(FirstSeenEntry, entry, now); err != nil {
		t.Fatal(err)
	}
	seen, ok, err := s.FirstSeen(FirstSeenEntry, entry)
	if err != nil || !ok || !seen.Equal(first) {
		t.Fatalf("first-seen changed after duplicate: %v, %v, %v", seen, ok, err)
	}
	if _, err := s.RecordFirstSeen(FirstSeenStatement, statement, now); err != nil {
		t.Fatal(err)
	}

	path, _ := s.FirstSeenPath()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("seen=1700000999\tentry=" + strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	records, status, err := s.LoadFirstSeen(now)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Valid || !status.Torn {
		t.Fatalf("torn first-seen status = %+v", status)
	}
	if len(records) != 2 {
		t.Fatalf("torn tail was not ignored: %d records", len(records))
	}

	newEntry := strings.Repeat("d", 64)
	if _, err := s.RecordFirstSeen(FirstSeenEntry, newEntry, now); err != nil {
		t.Fatal(err)
	}
	records, status, err = s.LoadFirstSeen(now)
	if err != nil {
		t.Fatal(err)
	}
	if status.Torn || !status.Valid {
		t.Fatalf("repaired first-seen status = %+v", status)
	}
	if _, ok := records[FirstSeenKey{Kind: FirstSeenEntry, Hash: newEntry}]; !ok {
		t.Fatal("record appended after a torn tail was lost")
	}
	if _, ok := records[FirstSeenKey{Kind: FirstSeenEntry, Hash: strings.Repeat("c", 64)}]; ok {
		t.Fatal("torn tail became a record")
	}

	// Any non-final invalid line invalidates the whole log.
	if err := os.WriteFile(path, []byte(firstSeenHeader+"\nnot-a-record\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	records, status, err = s.LoadFirstSeen(now)
	if err != nil {
		t.Fatal(err)
	}
	if status.Valid || !status.Lost || len(records) != 0 {
		t.Fatalf("corrupt first-seen was partially trusted: %+v, %d records", status, len(records))
	}
	replacement := strings.Repeat("e", 64)
	if _, err := s.RecordFirstSeen(FirstSeenEntry, replacement, now); err != nil {
		t.Fatal(err)
	}
	records, status, err = s.LoadFirstSeen(now)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Valid || len(records) != 1 {
		t.Fatalf("first-seen did not recover as a fresh log: %+v, %d records", status, len(records))
	}
}

func TestDropListSurvivesStateDeletionAndLossFailsClosed(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	first := strings.Repeat("1", 40)
	second := strings.Repeat("2", 40)
	if err := s.RecordDrop(first, now); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDrop(second, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(NewState()); err != nil {
		t.Fatal(err)
	}
	statePath, _ := s.StatePath()
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}

	dropped, status, err := s.LoadDrops(now)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Valid || status.Blocked || len(dropped) != 2 {
		t.Fatalf("drop list after state deletion = %v, %+v", dropped, status)
	}
	if ok, err := s.Dropped(first, now); err != nil || !ok {
		t.Fatalf("Dropped(%s) = %v, %v", first, ok, err)
	}

	dropsPath, _ := s.DropsPath()
	if err := os.Remove(dropsPath); err != nil {
		t.Fatal(err)
	}
	dropped, status, err = s.LoadDrops(now)
	if err != nil {
		t.Fatal(err)
	}
	if status.Valid || !status.Lost || !status.Blocked || !status.Latch {
		t.Fatalf("lost drop list status = %+v", status)
	}
	if len(dropped) != 0 {
		t.Fatalf("lost drop list was trusted: %v", dropped)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), "drops.blocked")); err != nil {
		t.Fatalf("drops.blocked was not created: %v", err)
	}

	third := strings.Repeat("3", 40)
	if err := s.RecordDrop(third, now); err != nil {
		t.Fatal(err)
	}
	dropped, status, err = s.LoadDrops(now)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Valid || !status.Blocked || !status.Latch {
		t.Fatalf("drop list with latch status = %+v", status)
	}
	if _, ok := dropped[third]; !ok {
		t.Fatal("explicit local drop was not recorded while blocked")
	}
}

func TestEvictionLedgerRollingWindowAndLoss(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	feed := "feed-one"
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	dataset := strings.Repeat("4", 40)

	for _, item := range []struct {
		at    time.Time
		bytes int64
	}{
		{now.Add(-8 * 24 * time.Hour), 1000},
		{now.Add(-6 * 24 * time.Hour), 100},
		{now.Add(-time.Hour), 200},
		{now.Add(time.Hour), 400},
	} {
		if err := s.RecordEviction(feed, dataset, item.bytes, item.at); err != nil {
			t.Fatal(err)
		}
	}
	total, err := s.EvictedBytesLast7Days(feed, now)
	if err != nil {
		t.Fatal(err)
	}
	if total != 700 {
		t.Fatalf("seven-day eviction total = %d, want 700", total)
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(s.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	total, err = s.EvictedBytesLast7Days(feed, now)
	if err != nil || total != 700 {
		t.Fatalf("total after reopen = %d, %v; want 700", total, err)
	}

	evictionsPath, _ := s.EvictionsPath()
	if err := os.Remove(evictionsPath); err != nil {
		t.Fatal(err)
	}
	_, status, err := s.LoadEvictions(now)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Lost || status.Valid {
		t.Fatalf("lost eviction status = %+v", status)
	}
	wantBlockedUntil := now.Add(7 * 24 * time.Hour)
	if !status.BlockedUntil.Equal(wantBlockedUntil) {
		t.Fatalf("blocked until = %v, want %v", status.BlockedUntil, wantBlockedUntil)
	}
	blocked, until, err := s.EvictionBlocked(now.Add(7*24*time.Hour - time.Second))
	if err != nil || !blocked || !until.Equal(wantBlockedUntil) {
		t.Fatalf("EvictionBlocked before expiry = %v, %v, %v", blocked, until, err)
	}
	blocked, _, err = s.EvictionBlocked(wantBlockedUntil)
	if err != nil || blocked {
		t.Fatalf("EvictionBlocked at expiry = %v, %v", blocked, err)
	}
}

func TestDeletingOnlyStateLosesNoDurableFact(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	status, err := s.LoadDurable(now)
	if err != nil {
		t.Fatal(err)
	}
	identity := status.ClientID
	entry := strings.Repeat("a", 64)
	statement := strings.Repeat("b", 52)
	drop := strings.Repeat("5", 40)
	evicted := strings.Repeat("6", 40)
	feed := "feed-one"

	if _, err := s.RecordFirstSeen(FirstSeenEntry, entry, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordFirstSeen(FirstSeenStatement, statement, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDrop(drop, now); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordEviction(feed, evicted, 321, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(NewState()); err != nil {
		t.Fatal(err)
	}
	statePath, _ := s.StatePath()
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}

	after, err := s.LoadDurable(now)
	if err != nil {
		t.Fatal(err)
	}
	if after.ClientID.ID != identity.ID || !after.ClientID.CreatedAt.Equal(identity.CreatedAt) {
		t.Fatalf("client ID changed after state deletion: %+v != %+v", after.ClientID, identity)
	}
	if seen, ok, err := s.FirstSeenAt(FirstSeenEntry, entry, now); err != nil || !ok || !seen.Equal(now.Add(-time.Hour)) {
		t.Fatalf("entry first-seen after state deletion = %v, %v, %v", seen, ok, err)
	}
	if seen, ok, err := s.FirstSeenAt(FirstSeenStatement, statement, now); err != nil || !ok || !seen.Equal(now.Add(-2*time.Hour)) {
		t.Fatalf("statement first-seen after state deletion = %v, %v, %v", seen, ok, err)
	}
	if _, ok := after.Drops[drop]; !ok || after.DropsBlocked {
		t.Fatalf("drop list after state deletion = %v, blocked %v", after.Drops, after.DropsBlocked)
	}
	total, err := s.EvictedBytesLast7Days(feed, now)
	if err != nil || total != 321 {
		t.Fatalf("evictions after state deletion = %d, %v", total, err)
	}
}

func TestClockBackwardsDoesNotShortenFirstSeenWait(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	future := now.Add(time.Hour)
	entry := strings.Repeat("7", 64)
	if _, err := s.RecordFirstSeen(FirstSeenEntry, entry, future); err != nil {
		t.Fatal(err)
	}

	seen, ok, err := s.FirstSeenAt(FirstSeenEntry, entry, now)
	if err != nil || !ok {
		t.Fatalf("FirstSeenAt = %v, %v, %v", seen, ok, err)
	}
	if !seen.Equal(now) {
		t.Fatalf("future first-seen was not clamped to now: %v", seen)
	}
	if elapsed := ElapsedSince(future, now); elapsed != 0 {
		t.Fatalf("elapsed with clock set back = %v, want 0", elapsed)
	}
	later := future.Add(30 * 24 * time.Hour)
	if elapsed := ElapsedSince(future, later); elapsed != 30*24*time.Hour {
		t.Fatalf("elapsed after time passed = %v, want 30 days", elapsed)
	}
}

func TestDurableFilesUseVersionedHeaders(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	for name, header := range map[string]string{
		"client-id":  clientIDHeader,
		"first-seen": firstSeenHeader,
		"drops":      dropsHeader,
		"evictions":  evictionsHeader,
	} {
		contents, err := os.ReadFile(filepath.Join(s.Root(), name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(contents, []byte(header+"\n")) {
			t.Errorf("%s header = %q, want %q", name, contents, header)
		}
	}
}

func TestCorruptClientIDIsReplacedAndStable(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	first, err := s.LoadClientID(now)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := s.ClientIDPath()
	if err := os.WriteFile(path, []byte("not a client-id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.LoadClientID(now.Add(time.Hour))
	if err != nil {
		t.Fatalf("LoadClientID with corrupt file: %v", err)
	}
	if replacement.ID == first.ID {
		t.Fatal("corrupt client ID was reused")
	}
	if !replacement.Replaced {
		t.Fatal("corrupt client ID was not marked replaced")
	}
	again, err := s.LoadClientID(now.Add(2 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != replacement.ID {
		t.Fatal("replacement client ID was not stable")
	}
}

func TestEvictionLossNeverShortensExistingBlock(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	longer := now.Add(30 * 24 * time.Hour)
	contents := evictionsHeader + "\nblocked-until=" + fmt.Sprintf("%d", longer.Unix()) + "\nnot-valid\n"
	if err := os.WriteFile(filepath.Join(s.Root(), "evictions"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	_, status, err := s.LoadEvictions(now)
	if err != nil {
		t.Fatal(err)
	}
	// One second more, so that every feed notices this loss too.
	if !status.BlockedUntil.Equal(longer.Add(time.Second)) {
		t.Fatalf("blocked until = %v, want one second after the existing longer block %v", status.BlockedUntil, longer)
	}
}

// A crash while a lost ledger is written again must not leave one that looks empty,
// so the damaged file is replaced and never written into.
func TestLostEvictionLedgerIsReplacedAtomically(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	path, _ := s.EvictionsPath()
	damaged := evictionsHeader + "\nnot-valid\n"
	if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	// A second name for the damaged file shows what happens to it.
	old := filepath.Join(t.TempDir(), "old")
	if err := os.Link(path, old); err != nil {
		t.Skip("cannot make a hard link here")
	}
	if _, status, err := s.LoadEvictions(now); err != nil || !status.Lost {
		t.Fatalf("status = %+v, %v, want lost", status, err)
	}
	if contents, err := os.ReadFile(old); err != nil || string(contents) != damaged {
		t.Errorf("the damaged file was written in place: %q, %v", contents, err)
	}
	if _, status, err := s.LoadEvictions(now); err != nil || !status.Valid || !evictionBlockActive(now, status.BlockedUntil) {
		t.Errorf("after the loss: %+v, %v, want a block", status, err)
	}
	if _, err := os.Lstat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temporary file: %v", err)
	}
}

// An eviction in the ledger stays unfinished until its erase is recorded, also
// across a reopen, and the second line counts no bytes.
func TestUnfinishedEvictions(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	first, second := strings.Repeat("4", 40), strings.Repeat("5", 40)
	want := func(ids ...string) []Eviction {
		t.Helper()
		unfinished, err := s.UnfinishedEvictions(now)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, eviction := range unfinished {
			got = append(got, eviction.DatasetID)
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("unfinished evictions = %v, want %v", got, ids)
		}
		return unfinished
	}
	want()
	for _, id := range []string{first, second} {
		if err := s.RecordEviction("feed", id, 100, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(s.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.FinishEviction(want(first, second)[0], now); err != nil {
		t.Fatal(err)
	}
	want(second)
	if total, err := s.EvictedBytesLast7Days("feed", now); err != nil || total != 200 {
		t.Errorf("total = %d, %v, want 200", total, err)
	}
	// The same dataset, downloaded and evicted again.
	if err := s.RecordEviction("feed", first, 100, now); err != nil {
		t.Fatal(err)
	}
	want(second, first)
}

func TestBlockEvictionsKeepsALongerBlock(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("7", 40)
	if err := s.RecordEviction("feed", id, 100, now); err != nil {
		t.Fatal(err)
	}
	long := now.Add(48 * time.Hour)
	for _, until := range []time.Time{long, now.Add(time.Hour)} {
		if err := s.BlockEvictions("feed", until, now); err != nil {
			t.Fatal(err)
		}
		_, status, err := s.LoadEvictions(now)
		if err != nil || !status.Valid || !status.FeedBlockedUntil["feed"].Equal(long) {
			t.Errorf("status = %+v, %v, want blocked until %v", status, err, long)
		}
		// Not for every feed, and not after a loss.
		if _, other := status.FeedBlockedUntil["other"]; other || !status.BlockedUntil.IsZero() {
			t.Errorf("status = %+v, want no block for other feeds", status)
		}
	}
	if err := s.BlockEvictions("../feed", long, now); err == nil {
		t.Error("accepted a path as the feed")
	}

	// Nothing is evicted during a block, but an erase can still be completed.
	if err := s.RecordEviction("feed", id, 100, now); err == nil {
		t.Error("recorded an eviction during a block")
	}
	if err := s.FinishEviction(Eviction{Feed: "feed", DatasetID: id}, now); err != nil {
		t.Errorf("complete an erase during a block: %v", err)
	}
	if unfinished, err := s.UnfinishedEvictions(now); err != nil || len(unfinished) != 0 {
		t.Errorf("unfinished evictions = %v, %v", unfinished, err)
	}
	if err := s.RecordEviction("other", id, 100, now); err != nil {
		t.Errorf("record an eviction of a feed without a block: %v", err)
	}

	// A damaged ledger is lost for every feed. A longer block of one feed stays, and
	// stays its own.
	path, _ := s.EvictionsPath()
	week := now.Add(30 * 24 * time.Hour)
	if err := s.BlockEvictions("feed", week, now); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(contents, "torn"...), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, lost := range []bool{true, false} {
		if _, status, err := s.LoadEvictions(now); err != nil || status.Lost != lost ||
			!status.BlockedUntil.Equal(now.Add(evictionLossBlock)) || !status.FeedBlockedUntil["feed"].Equal(week) {
			t.Errorf("after damage: %+v, %v, want feed blocked until %v and the others for 7 days", status, err, week)
		}
	}

	// A torn line may have lost its feed.
	if err := os.WriteFile(path, fmt.Appendf(nil, "%s\nblocked-until=%d\tfeed=fe", evictionsHeader, week.Unix()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, status, err := s.LoadEvictions(now); err != nil || status.BlockedUntil.Before(week) {
		t.Errorf("after a torn line: %+v, %v, want every feed blocked until %v", status, err, week)
	}
}

// The dataset was evicted, erased and downloaded again. Damage to the line that says
// so must not make the client erase the new copy.
func TestDamagedEraseLineIsALoss(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	id := strings.Repeat("7", 40)
	eviction := fmt.Sprintf("time=%d\tfeed=feed\tdataset=%s\tbytes=", now.Unix(), id)
	good := evictionsHeader + "\n" + eviction + "100\n" + eviction + "0\terased=yes\n"
	for name, contents := range map[string]string{
		"good":            good,
		"value":           strings.Replace(good, "=yes", "=yew", 1),
		"name":            strings.Replace(good, "erased", "erasee", 1),
		"bytes":           strings.Replace(good, "bytes=0", "bytes=1", 1),
		"name and bytes":  strings.Replace(good, "bytes=0\terased=yes", "bytes=\terased=yes", 1),
		"dataset":         evictionsHeader + "\n" + eviction + "100\n" + strings.Replace(eviction, "77", "78", 1) + "0\terased=yes\n",
		"evicted dataset": evictionsHeader + "\n" + strings.Replace(eviction, "77", "78", 1) + "100\n" + eviction + "0\terased=yes\n",
	} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			if _, err := s.LoadDurable(now); err != nil {
				t.Fatal(err)
			}
			path, _ := s.EvictionsPath()
			if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			_, status, err := s.LoadEvictions(now)
			if err != nil || status.Lost != (name != "good") {
				t.Errorf("status = %+v, %v", status, err)
			}
			if unfinished, err := s.UnfinishedEvictions(now); err != nil || len(unfinished) != 0 {
				t.Errorf("would erase %v, %v", unfinished, err)
			}
			// Nothing to complete, and no line that would be a new loss.
			if err := s.FinishEviction(Eviction{Feed: "feed", DatasetID: id}, now); err != nil {
				t.Error(err)
			}
			if _, status, err := s.LoadEvictions(now); err != nil || status.Lost {
				t.Errorf("after FinishEviction: %+v, %v", status, err)
			}
		})
	}
}

// The ledger goes away after the limits were read, just before the eviction.
func TestRecordEvictionRefusesAfterALoss(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	path, _ := s.EvictionsPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordEviction("feed", strings.Repeat("7", 40), 100, now); err == nil {
		t.Error("recorded an eviction in a lost ledger")
	}
	if entries, status, err := s.LoadEvictions(now); err != nil || len(entries) != 0 || !evictionBlockActive(now, status.BlockedUntil) {
		t.Errorf("after the loss: %v, %+v, %v", entries, status, err)
	}
}
