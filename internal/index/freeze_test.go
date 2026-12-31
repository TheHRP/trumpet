package index

import (
	"crypto/ed25519"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	noCutoff      = ""
	missingCutoff = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaq"
)

// freezeOf is a freeze by three trustees that hangs from the last of statements.
// It freezes feed key 2, the operator key or both, each with its cutoff.
func freezeOf(t *testing.T, root keys.RootStatement, statements []keys.Statement, feedAfter, operatorAfter string) keys.Statement {
	t.Helper()
	var feedKey, operator ed25519.PublicKey
	if feedAfter != noCutoff {
		feedKey = testPublic(t, feedKey2SeedHex)
	}
	if operatorAfter != noCutoff {
		operator = testPublic(t, operatorSeedHex)
	}
	last := statements[len(statements)-1]
	freeze, err := keys.NewFreezeStatement(root.StatementID(), last.Sequence+1, last.StatementID(), feedKey, feedAfter, operator, operatorAfter)
	forkCheck(t, err)
	for _, seed := range []string{trustee1SeedHex, trustee2SeedHex, trustee3SeedHex} {
		freeze, err = freeze.AddSignatureChecked(testKey(t, seed))
		forkCheck(t, err)
	}
	return freeze
}

func resolveWith(t *testing.T, root keys.RootStatement, statements ...keys.Statement) keys.KeySet {
	t.Helper()
	var observed []keys.ObservedStatement
	for _, statement := range statements {
		observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: forkNow})
	}
	set := keys.ResolveKeySet(root, observed, forkNow)
	forkCheck(t, set.Err)
	return set
}

func ignoredPositions(log Log) []int {
	var positions []int
	for _, entry := range log.Ignored {
		positions = append(positions, entry.Position)
	}
	return positions
}

// The worked log has adds by feed key 1 at 1 to 4 and by feed key 2 from 7 on;
// the rest is by the operator key, and entry 10 is a delete of dataset A.
func TestFreezeIgnoresExactlyTheEntriesAfterTheCutoff(t *testing.T) {
	old, entries := oldTenEntries(t)
	base := resolveWith(t, old.root, old.statements...)
	at := func(n int) string { return entries[n-1].Hash() }
	var adds, orders []int
	for i, entry := range entries {
		if entry.Kind != KindAdd {
			orders = append(orders, i+1)
		} else if i >= 6 {
			adds = append(adds, i+1)
		}
	}
	after := func(positions []int, n int) []int {
		return slices.DeleteFunc(slices.Clone(positions), func(position int) bool { return position <= n })
	}
	for _, test := range []struct {
		name    string
		freezes [][2]string // feed cutoff, operator cutoff
		want    []int
	}{
		{"no freeze", nil, nil},
		{"operator key after 9", [][2]string{{noCutoff, at(9)}}, []int{10}},
		{"operator key at the head", [][2]string{{noCutoff, at(10)}}, nil},
		{"operator key from the start", [][2]string{{noCutoff, old.root.StatementID()}}, orders},
		{"feed key 2 before its own stretch", [][2]string{{at(2), noCutoff}}, adds},
		{"feed key 2 after 7", [][2]string{{at(7), noCutoff}}, after(adds, 7)},
		{"both", [][2]string{{at(6), at(9)}}, append(slices.Clone(adds), 10)},
		{"two freezes, the later cutoff first", [][2]string{{noCutoff, at(10)}, {noCutoff, at(9)}}, []int{10}},
		{"one cutoff that is missing", [][2]string{{noCutoff, missingCutoff}, {noCutoff, at(9)}}, []int{10}},
	} {
		t.Run(test.name, func(t *testing.T) {
			statements := slices.Clone(old.statements)
			for _, cutoffs := range test.freezes {
				statements = append(statements, freezeOf(t, old.root, old.statements, cutoffs[0], cutoffs[1]))
			}
			set := resolveWith(t, old.root, statements...)
			if len(test.freezes) > 0 && len(set.Freezes) == 0 {
				t.Fatalf("no freeze is in force: %+v", set.Ignored)
			}
			log, err := VerifyEntries(entries, old.root, set)
			forkCheck(t, err)
			slices.Sort(test.want)
			if got := ignoredPositions(log); !slices.Equal(got, test.want) {
				t.Fatalf("ignored = %v, want %v", got, test.want)
			}
			if log.Head != entries[9].Hash() || !log.OK() {
				t.Fatalf("the chain changed: head %s, %v", log.Head, log.Err)
			}
			for i, status := range log.EntryInfo {
				if status.Frozen != slices.Contains(test.want, i+1) || status.Frozen && status.OK() {
					t.Errorf("entry %d: %+v", i+1, status)
				}
			}
			// A log that was held before the freeze arrived gives the same.
			held, err := VerifyEntries(entries, old.root, base)
			forkCheck(t, err)
			forkCheck(t, VerifyAuthorization(&held, set))
			if got := ignoredPositions(held); !slices.Equal(got, test.want) {
				t.Fatalf("the held log ignores %v, want %v", got, test.want)
			}
		})
	}
}

func TestAFreezeRestoresTheStatusBeforeTheCutoff(t *testing.T) {
	old, entries := oldTenEntries(t)
	entries = entries[:9]
	id := addEntry(t, entries[8].Hash(), 9, old.feedKey)
	entries = append(slices.Clone(entries), id)
	deleted, err := NewDelete(id.Hash(), id.DatasetID, old.operator)
	forkCheck(t, err)
	entries = append(entries, deleted)
	for cutoff, want := range map[string]DatasetStatus{id.Hash(): StatusListed, deleted.Hash(): StatusDeleted} {
		set := resolveWith(t, old.root, append(slices.Clone(old.statements), freezeOf(t, old.root, old.statements, noCutoff, cutoff))...)
		log, err := VerifyEntries(entries, old.root, set)
		forkCheck(t, err)
		if got, _ := log.State().Dataset(id.DatasetID); got.Status != want {
			t.Errorf("the dataset is %s, want %s", got.Status, want)
		}
	}
}

func TestACutoffThatIsNotInTheLog(t *testing.T) {
	old, entries := oldTenEntries(t)
	set := resolveWith(t, old.root, append(slices.Clone(old.statements), freezeOf(t, old.root, old.statements, noCutoff, missingCutoff))...)
	log, err := VerifyEntries(entries, old.root, set)
	forkCheck(t, err)
	if len(log.Ignored) != 0 || len(log.UnplacedFreezes) != 1 {
		t.Fatalf("ignored = %v, unplaced = %d; no place may be guessed", ignoredPositions(log), len(log.UnplacedFreezes))
	}
	if !log.RestsOnUnplacedFreeze(10) || log.RestsOnUnplacedFreeze(1) {
		t.Fatal("only the operator's entries rest on the freeze")
	}
	shared := log
	log.IgnoreNew(func(hash string, _ keys.KeyFreeze) bool {
		return hash == entries[9].Hash() || hash == entries[6].Hash()
	})
	if got := ignoredPositions(log); !slices.Equal(got, []int{10}) || log.RestsOnUnplacedFreeze(10) {
		t.Fatalf("ignored = %v, want the operator's new entry only", got)
	}
	if len(shared.Ignored) != 0 || !shared.EntryInfo[9].OK() {
		t.Fatal("the log that shares the entries changed")
	}
}

func TestFrozenDatasets(t *testing.T) {
	old, _ := oldTenEntries(t)
	operator, feedKey := old.operator, old.feedKey
	start := parseWorkedEntries(t)[:6]
	entries := slices.Clone(start[:])
	add := func(entry Entry, err error) Entry {
		forkCheck(t, err)
		entries = append(entries, entry)
		return entry
	}
	head := func() string { return entries[len(entries)-1].Hash() }
	var junk []Entry
	for number := range byte(4) {
		junk = append(junk, add(addEntry(t, head(), 5+number, feedKey), nil))
	}
	add(NewDelete(head(), junk[1].DatasetID, operator))
	add(NewVoid(head(), junk[2].Hash(), operator))
	add(NewRetire(head(), junk[3].DatasetID, operator))
	add(NewAdd(head(), junk[1].DatasetID, junk[1].Name, junk[1].Size, junk[1].Collection, junk[1].Weight, feedKey)) // undoes no delete
	set := resolveWith(t, old.root, append(slices.Clone(old.statements), freezeOf(t, old.root, old.statements, start[5].Hash(), noCutoff))...)
	log, err := VerifyEntries(entries, old.root, set)
	forkCheck(t, err)
	got := make(map[string]DatasetStatus)
	for _, dataset := range FrozenDatasets(log) {
		got[dataset.DatasetID] = dataset.Status
		if _, listed := log.State().Dataset(dataset.DatasetID); listed || dataset.Size != 4096 {
			t.Errorf("%+v is still in the log state, or has the wrong size", dataset)
		}
	}
	for i, want := range []DatasetStatus{StatusRetired, StatusDeleted, StatusVoided, StatusRetired} {
		if got[junk[i].DatasetID] != want {
			t.Errorf("junk dataset %d is %q, want %q", i+1, got[junk[i].DatasetID], want)
		}
	}
	if len(got) != 4 {
		t.Errorf("%d datasets, want 4", len(got))
	}
}

// A fork adopts a freeze that counts up to its cutoff, and reads the old log with it.
func TestAForkAdoptsAFreeze(t *testing.T) {
	old, entries := oldTenEntries(t)
	freeze := freezeOf(t, old.root, old.statements, noCutoff, entries[8].Hash())
	old.statements = append(slices.Clone(old.statements), freeze)
	old.write(t)
	wantIgnored := func(cutoff int, want ...int) forkFeed {
		t.Helper()
		fork, _ := newFork(t, "fork", old.dir, entries[cutoff-1].Hash())
		if got := ignoredPositions(fork.verify(t).Log); !slices.Equal(got, want) {
			t.Fatalf("with cutoff %d the fork ignores %v, want %v", cutoff, got, want)
		}
		return fork
	}
	fork := wantIgnored(10, 10)
	if adopted := fork.verify(t).Adopted[0].Statements; !slices.ContainsFunc(adopted, func(s keys.Statement) bool { return s.StatementID() == freeze.StatementID() }) {
		t.Fatal("the fork does not carry the freeze")
	}
	// At entry 8 the freeze has changed nothing yet, so it is left out.
	if adopted := wantIgnored(8).verify(t).Adopted[0].Statements; len(adopted) != 2 {
		t.Fatalf("%d statements are adopted, want 2", len(adopted))
	}

	// Nor can the fork's own freeze, whose cutoff it lacks, reach the adopted part.
	own, _ := newFork(t, "own", old.dir, entries[9].Hash())
	log := own.verify(t).Log
	log.UnplacedFreezes = []keys.KeyFreeze{{Key: old.operator.PublicKey(), Operator: true, After: missingCutoff}}
	log.IgnoreNew(func(string, keys.KeyFreeze) bool { return true })
	for position := 1; position <= 10; position++ {
		if log.RestsOnUnplacedFreeze(position) || log.HeldBack(position) {
			t.Errorf("adopted entry %d rests on a freeze of the fork", position)
		}
	}
	if got := ignoredPositions(log); !slices.Equal(got, []int{10}) {
		t.Errorf("ignored = %v, want only what the old feed's freeze ignores", got)
	}

	for name, cutoffs := range map[string][2]string{
		"one cutoff after the fork's":     {entries[6].Hash(), entries[8].Hash()},
		"a cutoff that is not in the log": {missingCutoff, noCutoff},
	} {
		other, _ := oldTenEntries(t)
		other.statements = append(slices.Clone(other.statements), freezeOf(t, other.root, other.statements, cutoffs[0], cutoffs[1]))
		other.write(t)
		if _, err := Adopt(other.dir, entries[7].Hash(), forkNow); !errors.Is(err, ErrAdoptedStatement) || !strings.Contains(err.Error(), "cutoff") {
			t.Errorf("%s: Adopt = %v, want a refusal", name, err)
		}
	}
}

// The operator's key is stolen, and the thief names a feed key and adds with it. The
// fork adopts the freeze that takes this back, and still knows whose add it was.
func TestAForkOfAFeedWithACutFeedKey(t *testing.T) {
	old, entries := oldTenEntries(t)
	first := old.statements[0]
	thief := forkKey(t, "thief")
	stolen, err := keys.NewFeedKeyStatement(old.root.StatementID(), 2, first.StatementID(), thief.PublicKey(), entries[3].Hash())
	forkCheck(t, err)
	stolen, err = stolen.AddSignatureChecked(old.operator)
	forkCheck(t, err)
	junk := addEntry(t, entries[3].Hash(), 7, thief)
	log := append(slices.Clone(entries[:4]), junk)
	freeze := func(feedKey ed25519.PublicKey, feedAfter string, operator ed25519.PublicKey, operatorAfter string, sequence uint64, previous string) keys.Statement {
		t.Helper()
		statement, err := keys.NewFreezeStatement(old.root.StatementID(), sequence, previous, feedKey, feedAfter, operator, operatorAfter)
		forkCheck(t, err)
		for _, seed := range []string{trustee1SeedHex, trustee2SeedHex, trustee3SeedHex} {
			statement, err = statement.AddSignatureChecked(testKey(t, seed))
			forkCheck(t, err)
		}
		return statement
	}
	cut := freeze(nil, "", old.operator.PublicKey(), entries[3].Hash(), 2, first.StatementID())
	// It hangs from the cut statement, the only one that names the thief's key.
	hung := freeze(thief.PublicKey(), old.root.StatementID(), nil, "", 3, stolen.StatementID())
	late := freeze(nil, "", old.operator.PublicKey(), junk.Hash(), 2, first.StatementID())
	for _, test := range []struct {
		name       string
		statements []keys.Statement
		cutoff     string
		adopted    int
	}{
		{"with its freeze", []keys.Statement{first, stolen, cut}, junk.Hash(), 3},
		{"with a freeze that hangs from it", []keys.Statement{first, stolen, cut, hung}, junk.Hash(), 4},
		{"without the later freeze", []keys.Statement{first, stolen, late, hung}, entries[3].Hash(), 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			feed := old
			feed.dir, feed.statements = t.TempDir(), test.statements
			feed.write(t, [][]Entry{log})
			if rows := FrozenDatasets(feed.verify(t).Log); len(rows) != 1 || rows[0].DatasetID != junk.DatasetID {
				t.Fatalf("the old feed has frozen datasets %+v", rows)
			}
			fork, _ := newFork(t, "fork", feed.dir, test.cutoff)
			verified := fork.verify(t)
			if got := len(verified.Adopted[0].Statements); got != test.adopted {
				t.Errorf("%d statements are adopted, want %d", got, test.adopted)
			}
			frozen := 0
			if test.cutoff == junk.Hash() {
				frozen = 1
			}
			if rows := FrozenDatasets(verified.Log); len(rows) != frozen {
				t.Errorf("the fork has frozen datasets %+v, want %d", rows, frozen)
			}
		})
	}
}

// A fork's own freeze can count from the very start of the log it adopted.
func TestAForksFreezeFromTheStart(t *testing.T) {
	old, entries := oldTenEntries(t)
	fork, _ := newFork(t, "fork", old.dir, entries[9].Hash())
	freeze, err := keys.NewFreezeStatement(fork.root.StatementID(), 2, fork.statements[0].StatementID(), fork.feedKey.PublicKey(), old.root.StatementID(), nil, "")
	forkCheck(t, err)
	for _, number := range []string{"1", "2", "3"} {
		freeze, err = freeze.AddSignatureChecked(forkKey(t, "fork trustee "+number))
		forkCheck(t, err)
	}
	log := fork.verify(t).Log
	set := resolveWith(t, fork.root, fork.statements[0], freeze)
	forkCheck(t, VerifyAuthorization(&log, set))
	if len(log.UnplacedFreezes) != 0 {
		t.Fatal("the cutoff has no place")
	}
}
