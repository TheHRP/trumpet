package follow

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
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
	// key statements are always recorded first, so only an entry seen before them
	// is this client's own evidence.
	var since time.Time
	for _, statement := range fork.KeyStatements {
		if seen, ok := records[statementFirstSeenKey(statement.StatementID())]; ok && (since.IsZero() || seen.Before(since)) {
			since = seen
		}
	}
	var oldFeeds []string
	for _, feed := range fork.Adopted {
		oldFeeds = append(oldFeeds, feed.Root.StatementID())
	}
	held, heldErr := f.heldOldFeed(oldFeeds, now)
	check := index.CheckFork(*fork, held, func(hash string) (time.Time, bool) {
		seen, ok := records[entryFirstSeenKey(hash)]
		return seen, ok
	}, since)
	// A copy that cannot be read is no worse than one that is gone, if this client
	// saw the cutoff. If it did not, nothing vouches for the fork.
	if heldErr != nil && check.Result == index.ForkUnknown {
		check.Result, check.Err = index.ForkUnreadable, heldErr
	}
	return check, true, nil
}

// heldOldFeed returns this client's own copy of the first of these feeds, named by
// their root Statement IDs, that it has one of, with its entries authorized by the statements this client holds. It
// is nil when there is none. An error means that a copy is here and cannot be
// read. It asks no peer and changes nothing in the old feed's folder.
func (f *Follower) heldOldFeed(rootIDs []string, now time.Time) (*index.DirectoryVerification, error) {
	addresses, err := f.opts.Store.FeedAddresses()
	if err != nil {
		return nil, err
	}
	for _, rootID := range rootIDs {
		var longest *index.DirectoryVerification
		var errs error
		for _, text := range addresses {
			address, err := keys.ParseFeedAddress(text)
			if err != nil || address.RootStatementID() != rootID {
				continue
			}
			held, err := f.readHeldFeed(text, now)
			errs = errors.Join(errs, err)
			// One feed can have two folders, for addresses with different hints.
			if held != nil && (longest == nil || len(held.Log.Entries) > len(longest.Log.Entries)) {
				longest = held
			}
		}
		if longest != nil || errs != nil {
			return longest, errs
		}
	}
	return nil, nil
}

// readHeldFeed verifies another feed's current index in this data directory. The
// old address proves it, so its pieces need no check. It returns nil when that
// feed never had an index here.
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
	old.loadCaches(now)
	verification, err := old.verifyDirectory(dir, now, false)
	if err != nil {
		return nil, err
	}
	old.held, old.hasHeld = &verification, true
	// A key statement can arrive before the index version that carries it.
	set := keys.ResolveKeySet(verification.Root, old.heldObserved(), now)
	if set.OK() && !set.Forked && set.HasFeedKey() && keySetContains(set, verification.KeySet) {
		old.keySet, old.haveKeySet = set, true
	}
	held := old.currentHeld()
	if !held.Log.OK() {
		return nil, fmt.Errorf("follow: the held log of %s: %w", address, held.Log.Err)
	}
	return held, nil
}

// copyAdoptedSegments copies the whole segments that a fork adopts from this
// client's copy of the old feed into a new version directory, so that they are not
// downloaded again. It only saves a download: whatever it cannot copy is fetched,
// and every piece is checked either way.
func (f *Follower) copyAdoptedSegments(dir string, metadata []byte, now time.Time) {
	if !f.haveRoot || !f.root.IsFork() {
		return
	}
	held, _ := f.heldOldFeed([]string{f.root.Adoption.Feed}, now)
	if held == nil {
		return
	}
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
