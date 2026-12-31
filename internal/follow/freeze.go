package follow

import (
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
)

// FreezeReport says what the freezes named in Keys changed for this client.
type FreezeReport struct {
	// Keys has the frozen keys, each with its cutoff.
	Keys []keys.KeyFreeze
	// CutoffMissing is set when the held log lacks one of the cutoffs. Entries
	// held before that freeze then keep their effect until the log has it.
	CutoffMissing bool
	// Ignored is how many entries of the held log do not count because of a freeze.
	Ignored int
	// Changed has the datasets whose status is not what it was.
	Changed []StatusChange
}

// StatusChange is one dataset whose status a freeze changed. After is empty when
// no entry lists the dataset any more: it is then not wanted, and a copy on disk
// leaves only by an eviction or a local drop.
type StatusChange struct {
	DatasetID, Name string
	Before, After   index.DatasetStatus
}

// reportFreezes reports the freezes in the key set that this process has not
// reported yet. before is the held index as the keys until now read it. Without a
// held index there is nothing to say, so the report waits for one.
func (f *Follower) reportFreezes(before *index.DirectoryVerification) {
	var fresh []keys.KeyFreeze
	for _, freeze := range f.keySet.Freezes {
		if !f.reportedFreezes[freeze.StatementID] {
			fresh = append(fresh, freeze)
		}
	}
	if len(fresh) == 0 || before == nil {
		return
	}
	for _, freeze := range fresh {
		f.reportedFreezes[freeze.StatementID] = true
	}
	after := f.currentHeld()
	report := FreezeReport{Keys: fresh}
	for _, freeze := range fresh {
		report.CutoffMissing = report.CutoffMissing || slices.ContainsFunc(after.Log.UnplacedFreezes, func(unplaced keys.KeyFreeze) bool {
			return unplaced.StatementID == freeze.StatementID
		})
	}
	for _, entry := range after.Log.EntryInfo {
		if entry.Frozen {
			report.Ignored++
		}
	}
	was := make(map[string]index.DatasetStatus)
	old, _ := newHeldLog(before.Log, time.Time{})
	for _, dataset := range old.datasets {
		if !old.frozen[dataset.DatasetID] || takenDown(dataset.Status) {
			was[dataset.DatasetID] = dataset.Status
		}
	}
	now, _ := newHeldLog(after.Log, time.Time{})
	for _, dataset := range now.datasets {
		id, status := dataset.DatasetID, dataset.Status
		if now.frozen[id] && !takenDown(status) {
			status = ""
		}
		if was[id] != status {
			report.Changed = append(report.Changed, StatusChange{DatasetID: id, Name: dataset.Name, Before: was[id], After: status})
		}
	}
	f.emit(Event{Kind: EventFreezeApplied, InfoHash: f.heldInfoHash, Freeze: report})
}

// freezesAsked returns the time since which every trustee that is or was in force
// has answered for its freeze slot, or zero when one has not. One in force must have
// answered in the check that started at checked; replaced ones take turns. This
// version replaces no trustee, so those are the root's and the current ones.
func (f *Follower) freezesAsked(checked time.Time) time.Time {
	oldest := checked
	for _, trustee := range f.keySet.TrusteeKeys {
		if at, answered := f.freezeAnswers[string(trustee)]; !answered || !at.Equal(checked) {
			return time.Time{}
		}
	}
	for _, trustee := range f.root.TrusteeKeys {
		at, answered := f.freezeAnswers[string(trustee)]
		if !answered || at.After(checked) { // later than now: the clock was set back
			return time.Time{}
		}
		if at.Before(oldest) {
			oldest = at
		}
	}
	return oldest
}

// shareFreezes stores the freezes that an index carries, and resolves the keys of
// that index again with those this client holds. A freeze counts at once, so it is
// kept even when the index is then refused, and an index that lacks it is read with
// it all the same.
func (f *Follower) shareFreezes(verification *index.DirectoryVerification) error {
	now := f.now()
	carried := slices.DeleteFunc(slices.Clone(verification.KeyStatements), func(statement keys.Statement) bool { return statement.Kind != keys.KindFreeze })
	if len(carried) > 0 {
		if err := f.acceptStatements(nil, carried, now, verification.KeySet); err != nil {
			return err
		}
		f.resolveHeld()
	}
	lacks := func(set keys.KeySet) func(keys.KeyFreeze) bool {
		return func(freeze keys.KeyFreeze) bool {
			return !slices.ContainsFunc(set.Freezes, func(held keys.KeyFreeze) bool { return held.StatementID == freeze.StatementID })
		}
	}
	if slices.ContainsFunc(verification.KeySet.Freezes, lacks(f.keySet)) {
		// It hangs from a key statement that only this index has.
		if err := f.acceptStatements(nil, verification.KeyStatements, now, verification.KeySet); err != nil {
			return err
		}
		f.resolveHeld()
	}
	observed := slices.DeleteFunc(f.heldObserved(), func(held keys.ObservedStatement) bool { return held.Statement.Kind != keys.KindFreeze })
	if len(observed) == 0 {
		return nil
	}
	for _, statement := range verification.KeyStatements {
		observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: now})
	}
	if set := keys.ResolveKeySet(verification.Root, observed, now); set.OK() {
		// The index can lack the key statement that a held freeze hangs from.
		freezes := slices.Clone(set.Freezes)
		for _, freeze := range f.keySet.Freezes {
			if lacks(set)(freeze) {
				freezes = append(freezes, freeze)
			}
		}
		set = set.WithFreezes(freezes)
		verification.KeySet, verification.Keys = set, set
	}
	return nil
}

// ignoreNewEntries applies the rule for a freeze whose cutoff is not in log: an
// entry by its key counts only if this client saw it no later than the freeze with
// enough signatures.
func (f *Follower) ignoreNewEntries(log *index.Log) {
	if len(log.UnplacedFreezes) == 0 {
		return
	}
	// Without the times every entry looks new, which erases nothing.
	seen, _, _ := f.opts.Store.LoadFirstSeenSnapshot(f.now())
	log.IgnoreNew(func(hash string, freeze keys.KeyFreeze) bool {
		at, held := seen[entryFirstSeenKey(hash)]
		since, known := f.firstSeen[statementFirstSeenKey(freeze.StatementID)]
		return !held || known && at.After(since)
	})
}

// forgetNeverCounted takes the mark of a freeze from the adds that this client first
// saw no earlier than that freeze. They never counted here, so no copy on disk can
// come from them, and the hold step must not act on them: another followed feed may
// have deleted the dataset. held is a copy of the held index.
func (f *Follower) forgetNeverCounted(held *index.DirectoryVerification) {
	if !slices.ContainsFunc(held.Log.EntryInfo, func(entry index.LogEntry) bool { return entry.Frozen }) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	seen, _, err := f.opts.Store.LoadFirstSeenSnapshot(f.now())
	if err != nil {
		return // what cannot be told apart stays held
	}
	fork := f.forkSince(held.KeyStatements, seen)
	held.Log.EntryInfo = slices.Clone(held.Log.EntryInfo)
	for i := range held.Log.EntryInfo {
		entry := &held.Log.EntryInfo[i]
		at, known := seen[entryFirstSeenKey(entry.Hash)]
		if entry.Frozen && slices.ContainsFunc(entry.FrozenBy, func(id string) bool {
			since, ok := seen[statementFirstSeenKey(id)]
			if !ok && held.Root.IsFork() {
				since = fork // a freeze of the old feed that came with the fork
			}
			return !since.IsZero() && (!known || !at.Before(since))
		}) {
			entry.Frozen = false
		}
	}
}
