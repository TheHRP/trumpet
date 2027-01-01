package follow

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// CheckFork compares the held index of a fork with what this client saw of the
// old feed itself: the log it still holds in this data directory, and its
// first-seen times. It reports false for a feed that is not a fork, or when no
// index is held. It changes nothing, and the caller must not call Run after a
// refused result that its person has not accepted.
func (f *Follower) CheckFork() (index.ForkCheck, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fork := f.currentHeld()
	if fork == nil || !fork.Root.IsFork() {
		return index.ForkCheck{}, false, nil
	}
	now := f.now()
	records, _, err := f.opts.Store.LoadFirstSeenSnapshot(now)
	if err != nil {
		return index.ForkCheck{}, true, fmt.Errorf("follow: read when entries were first seen: %w", err)
	}
	// Following the fork records its entries too, the adopted ones included. Its
	// own key statements are always recorded first, so only an entry seen before
	// them is this client's own evidence.
	since := f.forkSince(fork.KeyStatements, records)
	held := make(map[string]index.OldFeed)
	for _, feed := range fork.Adopted {
		id := feed.Root.StatementID()
		held[id] = f.heldOldFeed(id, now)
	}
	return index.CheckFork(*fork, held, func(hash string) (time.Time, bool) {
		seen, ok := records[entryFirstSeenKey(hash)]
		return seen, ok
	}, since), true, nil
}

// forkSince returns when this client first saw one of the fork's own key statements,
// or zero when it has no time for any.
func (f *Follower) forkSince(statements []keys.Statement, records map[store.FirstSeenKey]time.Time) (since time.Time) {
	for _, statement := range statements {
		seen, ok := records[statementFirstSeenKey(statement.StatementID())]
		if ok && statement.BelongsToFeed(f.address) && (since.IsZero() || seen.Before(since)) {
			since = seen
		}
	}
	return since
}

// StartFollowing records when a held fork's entries were first seen. A check
// leaves that out, because its person may refuse the fork. Run does it too; call it
// first to learn of a failure before Run. accept, if not nil, has the last word
// after that: when it fails the fork is not followed, and the times are taken back.
func (f *Follower) StartFollowing(accept func() error) error {
	undo, err := f.recordForkEntries()
	if err == nil && accept != nil {
		err = accept()
	}
	if err != nil {
		return errors.Join(err, undo())
	}
	return nil
}

// recordForkEntries returns undo also when it fails, because the times may be
// written by then.
func (f *Follower) recordForkEntries() (undo func() error, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	undo = func() error { return nil }
	f.following = true
	if !f.hasHeld || !f.held.Root.IsFork() {
		return undo, nil
	}
	before, _, err := f.opts.Store.LoadFirstSeenSnapshot(f.now())
	if err != nil {
		return undo, fmt.Errorf("follow: read when entries were first seen: %w", err)
	}
	entries := f.held.Log.Entries
	undo = func() error {
		var added []store.FirstSeenKey
		for _, entry := range entries {
			key := entryFirstSeenKey(entry.Hash())
			if _, known := before[key]; !known {
				added = append(added, key)
			}
		}
		if err := f.opts.Store.ForgetFirstSeen(added, f.now()); err != nil {
			return fmt.Errorf("follow: take back when the fork's entries were first seen: %w", err)
		}
		return nil
	}
	return undo, f.recordCandidateFirstSeen(f.currentHeld(), f.now())
}

// heldOldFeed returns this client's own copies of the feed with this root Statement
// ID, with their entries authorized by the statements this client holds. It is empty
// when there is none. It asks no peer and changes nothing in that feed's folder.
func (f *Follower) heldOldFeed(rootID string, now time.Time) (old index.OldFeed) {
	addresses, err := f.opts.Store.FeedAddresses()
	if err != nil {
		return index.OldFeed{Err: err}
	}
	for _, text := range addresses {
		address, err := keys.ParseFeedAddress(text)
		if err != nil || address.RootStatementID() != rootID {
			continue
		}
		held, err := f.readHeldFeed(text, now)
		old.Err = errors.Join(old.Err, err)
		if held == nil {
			continue
		}
		// One feed can have two folders, for addresses with different hints. A
		// copy that another one contains is only older, and says nothing more.
		contains := func(a, b *index.DirectoryVerification) bool {
			return (&indexVersion{verification: *a}).extends(&indexVersion{verification: *b})
		}
		if slices.ContainsFunc(old.Indexes, func(other *index.DirectoryVerification) bool { return contains(other, held) }) {
			continue
		}
		old.Indexes = slices.DeleteFunc(old.Indexes, func(other *index.DirectoryVerification) bool { return contains(held, other) })
		old.Indexes = append(old.Indexes, held)
	}
	return old
}

// readHeldFeed verifies another feed's current index in this data directory. It
// returns nil when that feed never had an index here.
func (f *Follower) readHeldFeed(address string, now time.Time) (*index.DirectoryVerification, error) {
	infoHash, found, err := f.opts.Store.ReadCurrentIndex(address)
	if err != nil {
		return nil, err
	}
	if !found {
		versions, err := f.opts.Store.IndexVersionHashes(address)
		if err == nil && len(versions) > 0 {
			err = fmt.Errorf("follow: no pointer to the current index of %s", address)
		}
		return nil, err
	}
	dir, err := f.opts.Store.IndexVersionDir(address, infoHash)
	if err != nil {
		return nil, err
	}
	old, err := New(Options{Address: address, Client: f.opts.Client, Store: f.opts.Store, Clock: f.clock})
	if err != nil {
		return nil, err
	}
	// The old address proves the entries that are here, but not that every entry,
	// signature line and key statement survived, nor that nothing was added.
	metadata, ok := old.cachedMetadata(infoHash, [20]byte(mustInfoHash(infoHash)))
	if !ok {
		return nil, fmt.Errorf("%w: no torrent metadata for %s", ErrUnverifiedIndex, dir)
	}
	if err := verifyIndexFileSet(dir, metadata); err != nil {
		return nil, err
	}
	if err := matchesTorrent(dir, infoHash, metadata); err != nil {
		return nil, err
	}
	old.loadCaches(now)
	verification, err := old.verifyDirectory(dir, now, false)
	if err != nil {
		return nil, err
	}
	old.held, old.hasHeld = &verification, true
	// A key statement can arrive before the index version that carries it.
	set := keys.ResolveKeySet(verification.Root, old.heldObserved(), now)
	if set.OK() && !set.Forked && set.NamesFeedKey() && keySetContains(set, verification.KeySet) {
		old.keySet, old.haveKeySet = set, true
	} else if len(set.Freezes) > 0 {
		// The index's own keys decide then, but a freeze counts all the same.
		old.keySet, old.haveKeySet = verification.KeySet.WithFreezes(set.Freezes), true
	}
	held := old.currentHeld()
	if !held.Log.OK() {
		return nil, fmt.Errorf("follow: the held log of %s: %w", address, held.Log.Err)
	}
	return held, nil
}

// matchesTorrent reads every file of an index version and checks it against the
// info hash, without opening it in the swarm client.
func matchesTorrent(dir, infoHash string, metadata []byte) error {
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return err
	}
	built, err := swarm.BuildOrderedTorrent(context.Background(), dir, info.Name, info.PieceLength, info.Files)
	if err != nil {
		return err
	}
	if infoHashText(built.InfoHash) != infoHash {
		return fmt.Errorf("%w: %s", ErrHeldIndexDamaged, dir)
	}
	return nil
}

// copyAdoptedSegments copies the whole segments that a fork adopts from this
// client's copy of the old feed into a new version directory, so that they are not
// downloaded again. It only saves a download: whatever it cannot copy is fetched,
// and every piece is checked either way.
func (f *Follower) copyAdoptedSegments(dir string, metadata []byte, now time.Time) {
	if !f.haveRoot || !f.root.IsFork() {
		return
	}
	copies := f.heldOldFeed(f.root.Adoption.Feed, now).Indexes
	if len(copies) == 0 {
		return
	}
	held := copies[0]
	end := 0
	for _, entry := range held.Log.EntryInfo {
		if entry.Hash == f.root.Adoption.Cutoff {
			end = entry.Position
		}
	}
	// The fork may cut the segment that holds the cutoff, and then has its own.
	whole, from := make(map[string]bool), ""
	for _, segment := range held.Log.Segments {
		if segment.FirstPosition+len(segment.Entries)-1 <= end {
			whole[path.Join(index.IndexSegmentsDirectory, filepath.Base(segment.Path))] = true
			from = filepath.Dir(filepath.Dir(segment.Path))
		}
	}
	if from != "" {
		_ = copyIndexFiles(from, dir, metadata, func(name string) bool { return whole[name] })
	}
}
