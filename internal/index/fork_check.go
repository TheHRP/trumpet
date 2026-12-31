package index

import (
	"bytes"
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

// ForkResult is how a fork's adopted log compares with what a client saw of the
// old feed itself.
type ForkResult int

const (
	// ForkUnknown means this client has never followed the old feed.
	ForkUnknown ForkResult = iota
	// ForkMatches means the cutoff is in the held log and no effect differs.
	ForkMatches
	// ForkAhead means the held log is the beginning of the adopted one and no
	// effect differs in the shared part: this client was behind.
	ForkAhead
	// ForkSeenOnly means the old feed's log is gone, but the first-seen log has
	// the cutoff.
	ForkSeenOnly
	// ForkEffectDiffers means the entries match, but the fork's statements or
	// signature lines change what an entry does.
	ForkEffectDiffers
	// ForkLogDiffers means the two logs differ at or before the cutoff.
	ForkLogDiffers
	// ForkUnreadable means the old feed's log is here but cannot be read.
	ForkUnreadable
)

// Refused reports whether a client follows the fork only when its person
// accepts the difference.
func (r ForkResult) Refused() bool {
	return r == ForkEffectDiffers || r == ForkLogDiffers || r == ForkUnreadable
}

// ForkCheck is the result of CheckFork.
type ForkCheck struct {
	Result ForkResult
	// OldFeed is the root Statement ID of the feed the result is about: the one
	// the fork adopts, or an older one that that feed adopted itself.
	OldFeed string
	// Cutoff is that feed's last adopted entry, as the fork carries it.
	Cutoff LogEntry
	// CutoffSeen is when this client first saw the cutoff. It is zero when the
	// client did not see it before the fork.
	CutoffSeen time.Time
	// Left holds the held entries that the fork leaves out: those after the
	// cutoff, or, for ForkLogDiffers, from the first difference on.
	Left []LogEntry
	// New holds the adopted entries after the end of the held log.
	New []LogEntry
	// Signatures holds the shared entries whose signature lines differ although
	// their effect does not.
	Signatures []LogEntry
	// Effects holds the shared entries whose effect differs.
	Effects []EntryDifference
	// HeldStatements and ForkStatements are the key statements at or before the
	// cutoff that only one side has. They are set with Effects.
	HeldStatements, ForkStatements []keys.Statement
	// Difference is the first entry that differs. It is set for ForkLogDiffers.
	Difference EntryDifference
	// Err says why a copy of the old feed's log could not be read.
	Err error

	before func(hash string) time.Time
}

// FirstSeen returns when this client first saw an entry, or zero when it has no
// time for it from before the fork.
func (c ForkCheck) FirstSeen(hash string) time.Time {
	if c.before == nil {
		return time.Time{}
	}
	return c.before(hash)
}

// EntryDifference is one position of the two logs.
type EntryDifference struct{ Held, Fork LogEntry }

// OldFeed is what a client has of a feed that a fork adopts: its verified
// indexes, of which none contains another, or why a copy cannot be read.
type OldFeed struct {
	Indexes []*DirectoryVerification
	Err     error
}

// CheckFork compares a fork's verified index with the client's own evidence:
// held gives its copy of each adopted feed, by root Statement ID, and seen the
// first-seen times of entries. Times at or after since came from the fork itself
// and prove nothing. It uses no claim of the fork about the old feed's history:
// that would be the thief's word.
//
// A fork of a fork adopts several feeds, and each is checked. A refusal for any of
// them refuses the fork, so a rewritten log cannot hide behind a feed in between,
// not even one this client has a copy of from a fork that it refused. With no
// refusal, the newest feed that there is evidence about gives the result.
func CheckFork(fork DirectoryVerification, held map[string]OldFeed, seen func(hash string) (time.Time, bool), since time.Time) ForkCheck {
	cutoffs := map[string]int{fork.Root.Adoption.Cutoff: 0}
	for _, feed := range fork.Adopted {
		cutoffs[feed.Root.Adoption.Cutoff] = 0
	}
	findEntries(fork.Log, cutoffs)
	// before returns when the client saw an entry, if that was before the fork.
	before := func(hash string) time.Time {
		if at, ok := seen(hash); ok && at.Before(since) {
			return at
		}
		return time.Time{}
	}
	var result ForkCheck
	child := fork.Root
	for i, feed := range fork.Adopted {
		cutoff, _ := fork.Log.StatusAt(cutoffs[child.Adoption.Cutoff])
		child = feed.Root
		check := ForkCheck{OldFeed: feed.Root.StatementID(), Cutoff: cutoff, CutoffSeen: before(cutoff.Hash), before: before}
		copied := held[check.OldFeed]
		switch {
		case len(copied.Indexes) > 0:
			// Copies that differ from each other cannot all match the fork.
			blank := check
			for n, held := range copied.Indexes {
				one := blank
				one.compare(fork.Log, feed, held)
				if n == 0 || one.Result.Refused() {
					check = one
				}
				if one.Result.Refused() {
					break
				}
			}
		case !check.CutoffSeen.IsZero():
			check.Result = ForkSeenOnly
		}
		check.Err = copied.Err
		// A copy that cannot be read could show another history. Only a cutoff that
		// this client saw itself makes up for it.
		if copied.Err != nil && check.CutoffSeen.IsZero() && !check.Result.Refused() {
			check.Result = ForkUnreadable
		}
		if check.Result.Refused() {
			return check
		}
		if i == 0 || result.Result == ForkUnknown && check.Result != ForkUnknown {
			result = check
		}
	}
	return result
}

// compare compares the log adopted from feed, up to the cutoff, with the held one.
func (check *ForkCheck) compare(fork Log, adopted AdoptedFeed, held *DirectoryVerification) {
	mine, theirs := held.Log.EntryInfo, fork.EntryInfo[:check.Cutoff.Position]
	shared := min(len(mine), len(theirs))
	for i := range shared {
		if mine[i].Hash != theirs[i].Hash {
			check.Result = ForkLogDiffers
			check.Difference = EntryDifference{Held: mine[i], Fork: theirs[i]}
			check.Left = mine[i:]
			return
		}
		if entryEffect(mine[i]) != entryEffect(theirs[i]) {
			check.Effects = append(check.Effects, EntryDifference{Held: mine[i], Fork: theirs[i]})
		} else if !sameEntryBytes(mine[i].Entry, theirs[i].Entry) {
			check.Signatures = append(check.Signatures, theirs[i])
		}
	}
	check.Left, check.New = mine[shared:], theirs[shared:]
	switch {
	case len(check.Effects) > 0:
		check.Result = ForkEffectDiffers
		// A statement anchored later decides nothing here, and the fork rightly
		// leaves it out.
		later := make(map[string]int)
		statements := append(slices.Clone(held.KeySet.KeyHistoryStatements), freezeStatements(held.KeySet)...)
		anchors := func(statement keys.Statement) []string {
			if statement.Kind == keys.KindFreeze {
				return slices.DeleteFunc([]string{statement.FeedAfter, statement.OperatorAfter}, func(after string) bool { return after == "" })
			}
			return []string{statementAnchor(statement)}
		}
		for _, statement := range statements {
			for _, anchor := range anchors(statement) {
				later[anchor] = 0
			}
		}
		findEntries(held.Log, later)
		early := slices.DeleteFunc(statements, func(statement keys.Statement) bool {
			// A later freeze of the operator key can still cut a statement that the
			// fork adopted.
			cuts := statement.Kind == keys.KindFreeze && statement.Operator != nil && slices.ContainsFunc(adopted.Statements, held.KeySet.Cuts)
			return !cuts && !slices.ContainsFunc(anchors(statement), func(anchor string) bool { return later[anchor] <= check.Cutoff.Position })
		})
		check.HeldStatements = statementsMissingFrom(early, adopted.Statements)
		check.ForkStatements = statementsMissingFrom(adopted.Statements, early)
	case len(check.New) > 0:
		check.Result = ForkAhead
	default:
		check.Result = ForkMatches
	}
}

// findEntries sets the position of each entry whose hash is a key of positions. A
// map of every entry would be too large for a small computer.
func findEntries(log Log, positions map[string]int) {
	for _, entry := range log.EntryInfo {
		if _, wanted := positions[entry.Hash]; wanted {
			positions[entry.Hash] = entry.Position
		}
	}
}

func sameEntryBytes(a, b Entry) bool {
	if len(a.raw) > 0 && len(b.raw) > 0 {
		return bytes.Equal(a.raw, b.raw)
	}
	return bytes.Equal(a.Encode(), b.Encode())
}

// entryEffect is what an entry does under the keys its log was read with:
// nothing, what its kind says, or an emergency erase. The approved design compares
// the last one too, although no release carries out an emergency erase before
// TOOT-73: a fork accepted now must not turn a delete into one later.
func entryEffect(entry LogEntry) string {
	switch {
	case !entry.OK():
		return "ignored"
	case entry.Entry.Kind == KindDelete && len(entry.Entry.Signers()) > 1:
		return "emergency erase"
	}
	return "counts"
}

// String says what the entry does on each side.
func (d EntryDifference) String() string {
	return "here: " + entryEffect(d.Held) + "; in the fork: " + entryEffect(d.Fork)
}

func statementsMissingFrom(have, other []keys.Statement) []keys.Statement {
	return slices.DeleteFunc(slices.Clone(have), func(statement keys.Statement) bool {
		return slices.ContainsFunc(other, func(o keys.Statement) bool { return o.StatementID() == statement.StatementID() })
	})
}
