package index

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// copies makes the client's copies of old feeds. A nil one is no copy.
func copies(held ...*DirectoryVerification) map[string]OldFeed {
	feeds := make(map[string]OldFeed)
	for _, feed := range held {
		if feed != nil {
			id := feed.Root.StatementID()
			feeds[id] = OldFeed{Indexes: append(feeds[id].Indexes, feed)}
		}
	}
	return feeds
}

func TestCheckFork(t *testing.T) {
	old, entries := oldTenEntries(t)
	since := forkNow
	// seen gives entry n the time n hours before the fork, up to and including
	// entry last.
	seen := func(last int) func(string) (time.Time, bool) {
		return func(hash string) (time.Time, bool) {
			for i, entry := range entries[:last] {
				if entry.Hash() == hash {
					return since.Add(-time.Duration(i+1) * time.Hour), true
				}
			}
			return time.Time{}, false
		}
	}
	nothing := seen(0)
	// at returns the old feed with these segments, before its second feed key.
	at := func(segments ...[]Entry) *DirectoryVerification {
		feed := old
		feed.dir, feed.statements = t.TempDir(), old.statements[:1]
		feed.write(t, segments)
		verified := feed.verify(t)
		return &verified
	}
	forkAt := func(position int) DirectoryVerification {
		fork, _ := newFork(t, "fork", old.dir, entries[position-1].Hash())
		return fork.verify(t)
	}
	want := func(check ForkCheck, result ForkResult, refused bool) {
		t.Helper()
		if check.Result != result || check.Result.Refused() != refused || check.OldFeed != old.root.StatementID() {
			t.Fatalf("result = %d of %s, refused %v; want %d, %v", check.Result, check.OldFeed, check.Result.Refused(), result, refused)
		}
	}
	whole := old.verify(t)

	check := CheckFork(forkAt(6), copies(&whole), seen(10), since)
	want(check, ForkMatches, false)
	if check.Cutoff.Position != 6 || !check.CutoffSeen.Equal(since.Add(-6*time.Hour)) || len(check.Signatures) != 0 {
		t.Errorf("cutoff = %+v, seen %v, signatures %v", check.Cutoff, check.CutoffSeen, check.Signatures)
	}
	if len(check.Left) != 4 || check.Left[0].Position != 7 || check.Left[3].Entry.Kind != KindDelete || !check.FirstSeen(check.Left[3].Hash).Equal(since.Add(-10*time.Hour)) {
		t.Errorf("left out = %+v", check.Left)
	}

	// The held log is the beginning of the adopted one, or empty.
	check = CheckFork(forkAt(10), copies(at(entries[:4])), seen(4), since)
	want(check, ForkAhead, false)
	if len(check.New) != 6 || check.New[0].Position != 5 || len(check.Left) != 0 || !check.CutoffSeen.IsZero() {
		t.Errorf("new = %+v, left out = %+v", check.New, check.Left)
	}

	want(CheckFork(forkAt(6), copies(nil), seen(6), since), ForkSeenOnly, false)
	want(CheckFork(forkAt(6), copies(nil), seen(5), since), ForkUnknown, false)
	// Following the fork records its entries too. That is no evidence.
	fromFork := func(string) (time.Time, bool) { return since, true }
	want(CheckFork(forkAt(6), copies(nil), fromFork, since), ForkUnknown, false)

	// Another entry 4 in the held log.
	other := addEntry(t, entries[2].Hash(), 9, old.feedKey)
	check = CheckFork(forkAt(6), copies(at(append(slices.Clone(entries[:3]), other))), nothing, since)
	want(check, ForkLogDiffers, true)
	if check.Difference.Held.Hash != other.Hash() || check.Difference.Fork.Hash != entries[3].Hash() || len(check.Left) != 1 {
		t.Errorf("difference = %+v, left out = %+v", check.Difference, check.Left)
	}

	// Of two copies that differ, the one that disagrees with the fork decides.
	differs := at(append(slices.Clone(entries[:3]), other))
	for _, both := range []map[string]OldFeed{copies(&whole, differs), copies(differs, &whole)} {
		want(CheckFork(forkAt(6), both, seen(10), since), ForkLogDiffers, true)
	}

	// A second copy that cannot be read could hide another history, unless this
	// client saw the cutoff itself.
	short := copies(at(entries[:4]))
	short[old.root.StatementID()] = OldFeed{Indexes: short[old.root.StatementID()].Indexes, Err: errors.New("damaged")}
	want(CheckFork(forkAt(6), short, seen(4), since), ForkUnreadable, true)
	if check = CheckFork(forkAt(6), short, seen(6), since); check.Result != ForkAhead || check.Err == nil {
		t.Errorf("check = %+v", check)
	}

	// A signature line that verifies for nobody changes nothing.
	fork := forkAt(6)
	changed := &fork.Log.EntryInfo[1]
	changed.Entry = changed.Entry.clone()
	changed.Entry.raw = nil
	changed.Entry.Signatures = append(changed.Entry.Signatures, entries[2].Signatures[0])
	check = CheckFork(fork, copies(&whole), seen(10), since)
	want(check, ForkMatches, false)
	if len(check.Signatures) != 1 || check.Signatures[0].Position != 2 {
		t.Errorf("signature lines that differ = %+v", check.Signatures)
	}
}

// The fork is made from a copy of the old index that lacks the second key
// statement, so entries by the second feed key do nothing in it.
func TestCheckForkWithOtherStatements(t *testing.T) {
	old, entries := oldTenEntries(t)
	copied := t.TempDir()
	forkCheck(t, os.CopyFS(copied, os.DirFS(old.dir)))
	forkCheck(t, os.Remove(filepath.Join(copied, KeyStatementPath(old.statements[1]))))
	fork, _ := newFork(t, "fork", copied, entries[8].Hash())
	held := old.verify(t)
	check := CheckFork(fork.verify(t), copies(&held), func(string) (time.Time, bool) { return time.Time{}, false }, forkNow)
	if check.Result != ForkEffectDiffers || !check.Result.Refused() || len(check.Effects) == 0 {
		t.Fatalf("check = %+v", check)
	}
	if text := check.Effects[0].String(); text != "here: counts; in the fork: ignored" {
		t.Errorf("effect = %q", text)
	}
	if len(check.HeldStatements) != 1 || check.HeldStatements[0].StatementID() != old.statements[1].StatementID() || len(check.ForkStatements) != 0 {
		t.Errorf("statements: here %v, in the fork %v", check.HeldStatements, check.ForkStatements)
	}
}

// A co-signature removed from a delete turns an emergency erase into an
// ordinary delete, or the other way round.
func TestCheckForkComparesEmergencyErases(t *testing.T) {
	old, entries := oldTenEntries(t)
	erase, err := NewDelete(entries[9].Hash(), entries[1].DatasetID, old.operator)
	forkCheck(t, err)
	for _, seed := range []string{trustee1SeedHex, trustee2SeedHex, trustee3SeedHex} {
		erase, err = erase.AddSignature(testKey(t, seed))
		forkCheck(t, err)
	}
	old.write(t, []Entry{erase})
	held := old.verify(t)
	fork, _ := newFork(t, "fork", old.dir, erase.Hash())
	verified := fork.verify(t)
	never := func(string) (time.Time, bool) { return time.Time{}, false }
	if check := CheckFork(verified, copies(&held), never, forkNow); check.Result != ForkMatches {
		t.Fatalf("the same erase: %+v", check)
	}
	mine := &held.Log.EntryInfo[10]
	mine.Entry = mine.Entry.clone()
	mine.Entry.Signatures = mine.Entry.Signatures[:1]
	check := CheckFork(verified, copies(&held), never, forkNow)
	if check.Result != ForkEffectDiffers || check.Effects[0].String() != "here: counts; in the fork: emergency erase" {
		t.Fatalf("check = %+v", check)
	}
}

// A thief can fork a feed of its own that carries a rewritten old log. The
// client never followed the feed in between, but it did follow the old one.
func TestCheckForkLooksThroughAForkOfAFork(t *testing.T) {
	old, entries := oldTenEntries(t)
	rewritten := old
	rewritten.dir, rewritten.statements = t.TempDir(), old.statements[:1]
	rewritten.write(t, [][]Entry{append(slices.Clone(entries[:3]), addEntry(t, entries[2].Hash(), 9, old.feedKey))})
	first, _ := newFork(t, "fork", rewritten.dir, rewritten.verify(t).Head)
	own := addEntry(t, first.verify(t).Head, 5, first.feedKey)
	first.write(t, []Entry{own})
	second, _ := newFork(t, "second fork", first.dir, own.Hash())
	held := old.verify(t)
	check := CheckFork(second.verify(t), copies(&held), func(string) (time.Time, bool) { return time.Time{}, false }, forkNow)
	if check.Result != ForkLogDiffers || check.OldFeed != old.root.StatementID() || check.Difference.Held.Position != 4 || check.Cutoff.Position != 4 {
		t.Fatalf("check = %+v", check)
	}
	// A copy of the feed in between, from a fork that was refused, vouches for
	// nothing, and one that cannot be read is no reason to look past it.
	between := first.verify(t)
	never := func(string) (time.Time, bool) { return time.Time{}, false }
	if check := CheckFork(second.verify(t), copies(&between, &held), never, forkNow); check.Result != ForkLogDiffers || check.OldFeed != old.root.StatementID() {
		t.Fatalf("check = %+v", check)
	}
	broken := map[string]OldFeed{first.root.StatementID(): {Err: errors.New("damaged")}}
	oldSeen := func(hash string) (time.Time, bool) { return forkNow.Add(-time.Hour), hash == between.Entries[3].Hash() }
	if check := CheckFork(second.verify(t), broken, oldSeen, forkNow); check.Result != ForkUnreadable || check.OldFeed != first.root.StatementID() {
		t.Fatalf("check = %+v", check)
	}
	// With the old feed's folder gone, its first-seen times still count.
	seen := func(hash string) (time.Time, bool) { return forkNow.Add(-time.Hour), hash == entries[2].Hash() }
	third, _ := newFork(t, "fork", old.dir, entries[2].Hash())
	own = addEntry(t, entries[2].Hash(), 5, third.feedKey)
	third.write(t, []Entry{own})
	fourth, _ := newFork(t, "second fork", third.dir, own.Hash())
	if check := CheckFork(fourth.verify(t), copies(nil), seen, forkNow); check.Result != ForkSeenOnly || check.OldFeed != old.root.StatementID() {
		t.Fatalf("check = %+v", check)
	}
}

// The fork's own keys decide only the entries after the cutoff, also when they
// are applied again to a log that was already read.
func TestVerifyAuthorizationKeepsTheAdoptedPart(t *testing.T) {
	old, entries := oldTenEntries(t)
	fork, _ := newFork(t, "fork", old.dir, entries[5].Hash())
	fork.write(t, []Entry{addEntry(t, entries[5].Hash(), 4, fork.feedKey)})
	verified := fork.verify(t)
	log := verified.Log
	log.Valid = false
	forkCheck(t, VerifyAuthorization(&log, verified.KeySet))
	if len(log.EntryInfo) != 7 || len(log.Ignored) != 0 || !log.OK() {
		t.Fatalf("%d statuses, ignored = %v", len(log.EntryInfo), log.Ignored)
	}
	set := verified.KeySet
	set.FeedKeyHistory = slices.Clone(set.FeedKeyHistory)
	set.FeedKeyHistory[0].FeedKey = old.feedKey.PublicKey()
	forkCheck(t, VerifyAuthorization(&log, set))
	if len(log.EntryInfo) != 7 || len(log.Ignored) != 1 || log.Ignored[0].Position != 7 || !strings.Contains(log.Ignored[0].Reason, "add") {
		t.Fatalf("ignored = %v, want entry 7 only", log.Ignored)
	}

	log.EntryInfo = nil
	if err := VerifyAuthorization(&log, set); err == nil || log.OK() {
		t.Fatalf("a log without its statuses is authorized: %v", err)
	}
}

// An entry that did nothing in the old feed must not start to count when the
// fork's keys are applied again: it can be a delete.
func TestVerifyAuthorizationKeepsIgnoredAdoptedEntries(t *testing.T) {
	old, entries := oldTenEntries(t)
	forged, err := NewDelete(entries[9].Hash(), entries[1].DatasetID, forkKey(t, "thief"))
	forkCheck(t, err)
	old.write(t, []Entry{forged})
	fork, _ := newFork(t, "fork", old.dir, forged.Hash())
	fork.write(t, []Entry{addEntry(t, forged.Hash(), 4, fork.feedKey)})
	verified := fork.verify(t)
	log := verified.Log
	before := log.Ignored
	set := verified.KeySet
	set.OperatorKey = forkKey(t, "thief").PublicKey()
	forkCheck(t, VerifyAuthorization(&log, set))
	ignored := func(entry IgnoredEntry) bool { return entry.Position == 11 }
	if !slices.ContainsFunc(before, ignored) || !slices.ContainsFunc(log.Ignored, ignored) || !log.EntryInfo[10].Ignored || log.EntryInfo[10].OK() {
		t.Fatalf("ignored = %v, was %v", log.Ignored, before)
	}
}
