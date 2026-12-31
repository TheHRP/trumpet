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
	// OldFeed is the root Statement ID of the feed compared: the one the fork
	// adopts, or an older one that that feed adopted itself.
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
	// Err says why the old feed's log could not be read.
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

// CheckFork compares a fork's verified index with the client's own evidence:
// held is the old feed's index as this client has it, or nil, and seen gives the
// first-seen times of entries. Times at or after since came from the fork
// itself and prove nothing. fork must be a fork's index. It uses no claim of the fork about the old feed's
// history: that would be the thief's word.
func CheckFork(fork DirectoryVerification, held *DirectoryVerification, seen func(hash string) (time.Time, bool), since time.Time) ForkCheck {
	positions := entryPositions(fork.Log.Entries)
	// before returns when the client saw an entry, if that was before the fork.
	before := func(hash string) time.Time {
		if at, ok := seen(hash); ok && at.Before(since) {
			return at
		}
		return time.Time{}
	}
	// cutoff returns the last entry adopted from the feed at i.
	cutoff := func(i int) LogEntry {
		child := fork.Root
		if i > 0 {
			child = fork.Adopted[i-1].Root
		}
		entry, _ := fork.Log.StatusAt(positions[child.Adoption.Cutoff])
		return entry
	}
	// A fork of a fork adopts several feeds. The newest one that this client
	// has evidence about is compared, so that a fork cannot hide a rewritten
	// log behind an old feed this client never followed.
	at := slices.IndexFunc(fork.Adopted, func(feed AdoptedFeed) bool {
		return held != nil && feed.Root.StatementID() == held.Root.StatementID()
	})
	matched := at >= 0
	for i := 0; at < 0 && i < len(fork.Adopted); i++ {
		if !before(cutoff(i).Hash).IsZero() {
			at = i
		}
	}
	adopted := fork.Adopted[max(at, 0)]
	check := ForkCheck{OldFeed: adopted.Root.StatementID(), Cutoff: cutoff(max(at, 0)), before: before}
	check.CutoffSeen = before(check.Cutoff.Hash)
	if !matched {
		if at >= 0 {
			check.Result = ForkSeenOnly
		}
		return check
	}

	mine, theirs := held.Log.EntryInfo, fork.Log.EntryInfo[:check.Cutoff.Position]
	shared := min(len(mine), len(theirs))
	for i := range shared {
		if mine[i].Hash != theirs[i].Hash {
			check.Result = ForkLogDiffers
			check.Difference = EntryDifference{Held: mine[i], Fork: theirs[i]}
			check.Left = mine[i:]
			return check
		}
		if entryEffect(mine[i]) != entryEffect(theirs[i]) {
			check.Effects = append(check.Effects, EntryDifference{Held: mine[i], Fork: theirs[i]})
		} else if !bytes.Equal(mine[i].Entry.Encode(), theirs[i].Entry.Encode()) {
			check.Signatures = append(check.Signatures, theirs[i])
		}
	}
	check.Left, check.New = mine[shared:], theirs[shared:]
	switch {
	case len(check.Effects) > 0:
		check.Result = ForkEffectDiffers
		// A statement anchored later decides nothing here, and the fork rightly
		// leaves it out.
		later := entryPositions(held.Log.Entries)
		early := slices.DeleteFunc(slices.Clone(held.KeySet.KeyHistoryStatements), func(statement keys.Statement) bool {
			return later[statementAnchor(statement)] > check.Cutoff.Position
		})
		check.HeldStatements = statementsMissingFrom(early, adopted.Statements)
		check.ForkStatements = statementsMissingFrom(adopted.Statements, early)
	case len(check.New) > 0:
		check.Result = ForkAhead
	default:
		check.Result = ForkMatches
	}
	return check
}

// entryEffect is what an entry does under the keys its log was read with:
// nothing, what its kind says, or an emergency erase.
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
