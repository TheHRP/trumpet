package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
)

// maxForkEntries is how many entries of one kind the fork report names. The
// counts are always complete.
const maxForkEntries = 20

// checkFork is the fork gate: it prints how a fork's cutoff compares with what this
// client saw of the old feed, and refuses a fork whose history differs unless
// accepted is set. A feed that is not a fork passes without a word.
func checkFork(follower *follow.Follower, accepted bool, stdout, stderr io.Writer) error {
	check, fork, err := follower.CheckFork()
	if err != nil {
		return fmt.Errorf("compare the fork with the old feed: %w", err)
	}
	if !fork {
		return nil
	}
	fmt.Fprintf(stdout, "fork of %s at entry %d (%s)\n", check.OldFeed, check.Cutoff.Position, check.Cutoff.Hash)
	refusal := printForkCheck(check, stdout, stderr)
	switch {
	case refusal == "":
		return nil
	case accepted:
		fmt.Fprintf(stderr, "trumpet follow: warning: %s; following the fork because of --accept-fork-history\n", printable(refusal))
		return nil
	}
	return errors.New(refusal + "; the fork is not followed, and nothing was erased; to follow it anyway, add --accept-fork-history")
}

// printForkCheck prints the result of a fork check, and returns the reason to
// refuse the fork, if there is one.
func printForkCheck(check index.ForkCheck, stdout, stderr io.Writer) (refusal string) {
	warn := func(format string, args ...any) {
		fmt.Fprintf(stderr, "trumpet follow: warning: "+format+"\n", args...)
	}
	list := func(entries []index.LogEntry) {
		for _, entry := range entries[:min(len(entries), maxForkEntries)] {
			fmt.Fprintln(stdout, printable(logEntryText(entry, nil)+"; first seen here "+seenText(check.FirstSeen(entry.Hash))))
		}
		if more := len(entries) - maxForkEntries; more > 0 {
			fmt.Fprintf(stdout, "and %d more\n", more)
		}
	}
	if check.Err != nil && check.Result != index.ForkUnreadable {
		warn("a copy of the old feed's log on this computer cannot be read: %s", printable(check.Err.Error()))
	}
	switch check.Result {
	case index.ForkMatches:
		fmt.Fprintf(stdout, "the fork agrees with the old feed's log on this computer; this client first saw entry %d %s\n", check.Cutoff.Position, seenText(check.CutoffSeen))
	case index.ForkAhead:
		warn("this client was behind the old feed: %d entries that the fork adopts, %d of them deletes, are new to it; the 30 days of a new delete start now", len(check.New), countDeletes(check.New))
	case index.ForkSeenOnly:
		warn("this client first saw entry %d %s, but has no readable copy of the old feed's log, so signatures and key statements could not be compared", check.Cutoff.Position, seenText(check.CutoffSeen))
	case index.ForkUnknown:
		fmt.Fprintln(stdout, "this client has never followed the old feed, so nothing here could be checked; the fork's address is the only evidence, so judge the fork by where you got it")
	case index.ForkEffectDiffers:
		fmt.Fprintf(stdout, "entries that do something else in the fork than here: %d\n", len(check.Effects))
		for _, difference := range check.Effects[:min(len(check.Effects), maxForkEntries)] {
			fmt.Fprintln(stdout, printable(logEntryText(difference.Fork, nil)+"; "+difference.String()))
		}
		printStatements(stdout, "key statement only here", check.HeldStatements)
		printStatements(stdout, "key statement only in the fork", check.ForkStatements)
		refusal = "the fork has the same entries as the old feed's log on this computer, but reads some of them differently"
	case index.ForkLogDiffers:
		common := "no entry is the same"
		if position := check.Difference.Held.Position - 1; position > 0 {
			common = fmt.Sprintf("the last common entry is %d (%s)", position, check.Difference.Held.Entry.Previous)
		}
		fmt.Fprintln(stdout, common)
		fmt.Fprintln(stdout, printable("here: "+logEntryText(check.Difference.Held, nil)+"; first seen here "+seenText(check.FirstSeen(check.Difference.Held.Hash))))
		fmt.Fprintln(stdout, printable("in the fork: "+logEntryText(check.Difference.Fork, nil)))
		refusal = "the fork's history differs from the old feed's log on this computer"
	case index.ForkUnreadable:
		return fmt.Sprintf("the old feed's log on this computer cannot be read, so the fork could not be checked: %v", check.Err)
	}
	if len(check.Signatures) > 0 {
		fmt.Fprintf(stdout, "entries with other signature lines in the fork, but the same effect: %d\n", len(check.Signatures))
		list(check.Signatures)
	}
	switch check.Result {
	case index.ForkMatches, index.ForkEffectDiffers, index.ForkLogDiffers:
		fmt.Fprintf(stdout, "entries of the old feed that the fork leaves out: %d, deletes among them: %d\n", len(check.Left), countDeletes(check.Left))
		list(check.Left)
	}
	return refusal
}

func printStatements(stdout io.Writer, label string, statements []keys.Statement) {
	for _, statement := range statements {
		fmt.Fprintf(stdout, "%s: %d %s %s\n", label, statement.Sequence, printable(string(statement.Kind)), statement.StatementID())
	}
}

// countDeletes counts the deletes that have an effect where they are.
func countDeletes(entries []index.LogEntry) int {
	return len(slices.DeleteFunc(slices.Clone(entries), func(entry index.LogEntry) bool { return entry.Entry.Kind != index.KindDelete || !entry.OK() }))
}

func seenText(at time.Time) string {
	if at.IsZero() {
		return "at a time that is not recorded"
	}
	return "on " + at.UTC().Format("2006-01-02 15:04 UTC")
}
