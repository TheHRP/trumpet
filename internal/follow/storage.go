package follow

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func (f *Follower) ensureParent(path string) error {
	return os.MkdirAll(filepath.Dir(path), 0o700)
}

// load reads the rebuildable per-feed caches and, when a current pointer
// exists, verifies the index it names. A pointer is never trusted by itself:
// the directory must verify before it becomes the held log.
func (f *Follower) load(now time.Time) {
	f.loadCaches(now)
	infoHash, found, err := f.opts.Store.ReadCurrentIndex(f.opts.Address)
	if err != nil {
		f.emit(Event{Kind: EventHeldInvalid, Reason: err.Error(), Err: err})
		return
	}
	if !found {
		f.pointerHash = ""
		f.loaded = true
		return
	}
	f.pointerHash = infoHash
	dir, err := f.opts.Store.IndexVersionDir(f.opts.Address, infoHash)
	if err != nil {
		f.emit(Event{Kind: EventHeldInvalid, Reason: err.Error(), Err: err})
		return
	}
	verification, err := f.verifyDirectory(dir, now, false)
	if err != nil {
		f.emit(Event{Kind: EventHeldInvalid, Reason: err.Error(), Err: err})
		return
	}
	f.setHeld(&verification, dir, infoHash)
	// A new process must re-open the torrent before it is seeding again.
	f.seeded = false
	f.restoreHeldFirstSeen(now)
	f.loaded = true
}

// loadCaches reads the root item, record and key-statement transport items.
// It does not read the current index pointer, so a one-shot command can use
// it without inheriting the followed index.
func (f *Follower) loadCaches(now time.Time) {
	if path, err := f.opts.Store.RootItemPath(f.opts.Address); err == nil {
		if item, err := feed.LoadItem(path); err == nil {
			if root, err := feed.VerifyRootItem(item, f.address); err == nil {
				f.root = root
				f.haveRoot = true
				f.rootItem = item
				f.haveRootItem = true
			}
		}
	}

	if path, err := f.opts.Store.DHTRecordPath(f.opts.Address); err == nil {
		if record, err := feed.LoadRecord(path); err == nil {
			f.record = &record
		}
	}

	f.loadStatementItems()
}

func (f *Follower) setHeld(verification *index.DirectoryVerification, dir, infoHash string) {
	f.held = verification
	f.heldDir = dir
	f.hasHeld = true
	f.pointerHash = infoHash
	copy(f.heldInfoHash[:], mustInfoHash(infoHash))
	if verification.Root.StatementID() != "" {
		f.root = verification.Root
		f.haveRoot = true
	}
	if verification.KeySet.OK() {
		f.keySet = verification.KeySet
		f.haveKeySet = true
	}
	f.pruneStatementItems()
}

// statementItemAllowed reports whether a transport item belongs to the
// verified key history. Unauthorized or superseded statements are not
// re-put; the DHT lets them expire.
func (f *Follower) statementItemAllowed(item feed.StatementItem) bool {
	if !f.haveKeySet || !f.keySet.OK() {
		return false
	}
	id := item.Statement.StatementID()
	if id == "" {
		return false
	}
	switch item.Statement.Kind {
	case keys.KindNewFeedKey:
		for _, term := range f.keySet.FeedKeys() {
			if term.Statement.StatementID() == id {
				return true
			}
		}
	}
	// new-trustee and new-operator-key activation belongs to TOOT-72.
	// Until then the resolver applies none of them, so none is re-put.
	return false
}

func (f *Follower) pruneStatementItems() {
	for key, item := range f.statementItems {
		if !f.statementItemAllowed(item) {
			delete(f.statementItems, key)
		}
	}
}

func mustInfoHash(text string) []byte {
	decoded, _ := hex.DecodeString(text)
	return decoded
}

func infoHashText(infoHash [20]byte) string {
	return hex.EncodeToString(infoHash[:])
}

func (f *Follower) verifyDirectory(dir string, now time.Time, extend bool) (index.DirectoryVerification, error) {
	options := index.VerifyDirectoryOptions{Now: now, Extend: extend}
	if extend && f.hasHeld && f.held != nil {
		heldLog := f.held.Log
		options.HeldLog = &heldLog
		options.Extend = true
	}
	seen := func(statement keys.Statement) time.Time {
		return f.firstSeen(store.FirstSeenStatement, statement.StatementID(), now)
	}
	return index.VerifyDirectory(f.address, dir, options, seen)
}

func (f *Follower) firstSeen(kind store.FirstSeenKind, hash string, now time.Time) time.Time {
	reader, ok := f.recorder().(firstSeenReader)
	if !ok {
		return time.Time{}
	}
	seen, found, err := reader.FirstSeen(kind, hash, now)
	if err != nil || !found {
		return time.Time{}
	}
	return seen
}

func (f *Follower) restoreHeldFirstSeen(now time.Time) {
	if !f.hasHeld || f.held == nil {
		return
	}
	recorder := f.recorder()
	if recorder == nil {
		return
	}
	for _, statement := range f.held.KeyStatements {
		id := statement.StatementID()
		if id == "" {
			continue
		}
		if seen := f.firstSeen(store.FirstSeenStatement, id, now); !seen.IsZero() {
			continue
		}
		_, _ = recorder.RecordKeyStatementFirstSeen(id, now)
	}
	for _, entry := range f.held.Log.Entries {
		hash := entry.Hash()
		if hash == "" {
			continue
		}
		if seen := f.firstSeen(store.FirstSeenEntry, hash, now); !seen.IsZero() {
			continue
		}
		_, _ = recorder.RecordEntryFirstSeen(hash, now)
	}
}

func (f *Follower) recordCandidateFirstSeen(verification *index.DirectoryVerification, now time.Time) error {
	recorder := f.recorder()
	if recorder == nil {
		return nil
	}
	heldStatements := make(map[string]bool)
	heldEntries := make(map[string]bool)
	if f.hasHeld && f.held != nil {
		for _, statement := range f.held.KeyStatements {
			heldStatements[statement.StatementID()] = true
		}
		for _, entry := range f.held.Log.Entries {
			heldEntries[entry.Hash()] = true
		}
	}
	for _, statement := range verification.KeyStatements {
		id := statement.StatementID()
		if id == "" || heldStatements[id] {
			continue
		}
		if _, err := recorder.RecordKeyStatementFirstSeen(id, now); err != nil {
			return err
		}
	}
	for _, entry := range verification.Log.Entries {
		hash := entry.Hash()
		if hash == "" || heldEntries[hash] {
			continue
		}
		if _, err := recorder.RecordEntryFirstSeen(hash, now); err != nil {
			return err
		}
	}
	return nil
}

func (f *Follower) heldObserved() []keys.ObservedStatement {
	observed := make([]keys.ObservedStatement, 0)
	seen := make(map[string]bool)
	if f.hasHeld && f.held != nil {
		observed = make([]keys.ObservedStatement, 0, len(f.held.KeyStatements)+len(f.statementItems))
		for _, statement := range f.held.KeyStatements {
			id := statement.StatementID()
			seen[id] = true
			observed = append(observed, keys.ObservedStatement{
				Statement: statement,
				FirstSeen: f.firstSeen(store.FirstSeenStatement, id, f.now()),
			})
		}
	}
	// A statement item held from an earlier DHT answer may not be in the
	// index. Include it so a missing DHT item never erases it, even before a
	// current index exists: the resolver decides whether it is valid.
	for _, item := range f.statementItems {
		id := item.Statement.StatementID()
		if id == "" || seen[id] || !item.Statement.BelongsToFeed(f.address) {
			continue
		}
		seen[id] = true
		observed = append(observed, keys.ObservedStatement{
			Statement: item.Statement,
			FirstSeen: f.firstSeen(store.FirstSeenStatement, id, f.now()),
		})
	}
	return observed
}

func (f *Follower) saveRootItem() {
	if !f.haveRootItem {
		return
	}
	path, err := f.opts.Store.RootItemPath(f.opts.Address)
	if err != nil {
		return
	}
	if err := f.ensureParent(path); err != nil {
		return
	}
	_ = feed.SaveItem(path, f.rootItem)
}

func (f *Follower) saveRecord() {
	if f.record == nil {
		return
	}
	path, err := f.opts.Store.DHTRecordPath(f.opts.Address)
	if err != nil {
		return
	}
	if err := f.ensureParent(path); err != nil {
		return
	}
	_ = feed.SaveRecord(path, *f.record)
}

func (f *Follower) loadStatementItems() {
	dir, err := f.opts.Store.KeyStatementItemsDir(f.opts.Address)
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".dht-item" {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		item, err := feed.LoadItem(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		statementBytes, err := feed.ParseStatementValue(item.Value)
		if err != nil {
			continue
		}
		statement, err := keys.ParseStatement(statementBytes)
		if err != nil || !statement.BelongsToFeed(f.address) {
			continue
		}
		f.statementItems[statementItemKey(item)] = feed.StatementItem{
			Item:      item,
			Statement: statement,
		}
	}
}

func (f *Follower) saveStatementItems(items []feed.StatementItem) {
	if len(items) == 0 {
		return
	}
	dir, err := f.opts.Store.KeyStatementItemsDir(f.opts.Address)
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	for _, item := range items {
		if !item.Statement.BelongsToFeed(f.address) {
			continue
		}
		if item.Kind != "" && item.Statement.Kind != item.Kind {
			continue
		}
		if !f.statementItemAllowed(item) {
			continue
		}
		key := statementItemKey(item.Item)
		f.statementItems[key] = item
		path, err := f.opts.Store.KeyStatementItemPath(f.opts.Address, key)
		if err != nil {
			continue
		}
		_ = feed.SaveItem(path, item.Item)
		if id := item.Statement.StatementID(); id != "" {
			if statementPath, err := f.opts.Store.KeyStatementPath(f.opts.Address, id); err == nil {
				if err := os.MkdirAll(filepath.Dir(statementPath), 0o700); err == nil {
					_ = os.WriteFile(statementPath, item.Statement.Encode(), 0o600)
				}
			}
		}
	}
}

// copyIndexFiles copies the immutable files of a held index into a
// candidate directory. The candidate therefore already has every old
// segment byte and only new pieces cross the network. Copies, not hard
// links, keep a malicious candidate from modifying the held version through
// a shared inode.
func copyIndexFiles(from, to string) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	copyFile := func(relative string) error {
		source := filepath.Join(from, filepath.FromSlash(relative))
		info, err := os.Lstat(source)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("follow: %s is not a regular file", relative)
		}
		destination := filepath.Join(to, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
			return err
		}
		in, err := os.Open(source)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			in.Close()
			return err
		}
		_, copyErr := io.Copy(out, in)
		outErr := out.Close()
		inErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		if outErr != nil {
			return outErr
		}
		return inErr
	}
	for _, name := range []string{index.IndexRootFile, index.IndexPolicyFile} {
		if err := copyFile(name); err != nil {
			return err
		}
	}
	for _, dir := range []string{index.IndexSegmentsDirectory, index.IndexKeyStatementsDirectory, index.IndexPaddingDirectory} {
		sourceDir := filepath.Join(from, dir)
		entries, err := os.ReadDir(sourceDir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if err := copyFile(dir + "/" + entry.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

// ensureSeeding makes sure the held index torrent is being seeded. It uses
// the cached metadata when it matches the current version; otherwise it
// fetches the metadata from the swarm first.
func (f *Follower) ensureSeeding(ctx context.Context) error {
	if !f.hasHeld || f.held == nil {
		return nil
	}
	if f.seeded && f.seededHash == f.heldInfoHash {
		return nil
	}
	markSeeded := func() {
		f.seeded = true
		f.seededHash = f.heldInfoHash
	}

	metadata, err := f.opts.Store.LoadIndexTorrent(f.opts.Address)
	if err == nil && swarm.VerifyMetadata(metadata, f.heldInfoHash) == nil {
		if _, err := f.opts.Client.SeedTorrent(ctx, metadata, f.heldDir); err != nil {
			return fmt.Errorf("%w: %v", ErrHeldIndexDamaged, err)
		}
		markSeeded()
		return nil
	}
	if torrent, found, err := f.opts.Client.Metadata(f.heldInfoHash); err == nil && found {
		if swarm.VerifyMetadata(torrent.Metadata, f.heldInfoHash) == nil {
			if _, err := f.opts.Client.SeedTorrent(ctx, torrent.Metadata, f.heldDir); err != nil {
				return fmt.Errorf("%w: %v", ErrHeldIndexDamaged, err)
			}
			_ = f.opts.Store.SaveIndexTorrent(f.opts.Address, torrent.Metadata)
			markSeeded()
			return nil
		}
	}

	// The metadata cache is missing or belongs to another version. Fetch
	// only the info dictionary, not the payload: the verified files are
	// already in the held folder.
	fetchCtx, cancel := f.withIndexTimeout(ctx)
	torrent, err := f.opts.Client.FetchMetadata(fetchCtx, f.heldInfoHash)
	cancel(nil)
	if err != nil {
		return err
	}
	if err := swarm.VerifyMetadata(torrent.Metadata, f.heldInfoHash); err != nil {
		return err
	}
	if _, err := f.opts.Client.SeedTorrent(ctx, torrent.Metadata, f.heldDir); err != nil {
		return fmt.Errorf("%w: %v", ErrHeldIndexDamaged, err)
	}
	_ = f.opts.Store.SaveIndexTorrent(f.opts.Address, torrent.Metadata)
	markSeeded()
	return nil
}

func (f *Follower) saveState(now time.Time) {
	if f.opts.Store == nil {
		return
	}
	state, err := f.opts.Store.LoadFeedState(f.opts.Address)
	if err != nil {
		return
	}
	if f.hasHeld && f.record != nil && f.haveKeySet && bytes.Equal(f.record.Item.Key[:], f.keySet.FeedKey) && f.record.IndexInfoHash == f.heldInfoHash {
		_ = state.SetIndex(store.IndexState{
			InfoHash: infoHashText(f.heldInfoHash),
			Sequence: uint64(f.record.Sequence()),
			Checked:  now,
		})
		_ = state.SetRecord(store.RecordState{
			Key:      keys.EncodePublicKey(f.record.Item.Key[:]),
			Sequence: uint64(f.record.Sequence()),
			Fetched:  now,
		})
	}
	_ = f.opts.Store.SaveFeedState(f.opts.Address, state)
}

func (f *Follower) removeCandidate(infoHash [20]byte, dir string) {
	_ = f.opts.Client.RemoveFrom(infoHash, dir)
	_ = f.opts.Store.RemoveIndexVersion(f.opts.Address, infoHashText(infoHash))
}
