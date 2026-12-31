package follow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// load reads the rebuildable per-feed caches and, when possible, the index
// named by the current pointer. A pointer is only a locator: its version is
// used as the held log only after the directory, metadata, complete file set
// and pieces all verify. ErrHeldIndexDamaged means the named copy is proven
// bad and that exact version must be rebuilt; any other error is retried at
// the next check with every file left in place.
func (f *Follower) load(ctx context.Context, now time.Time) error {
	f.loadCaches(now)
	err := f.loadCurrent(ctx, now)
	f.loaded = err == nil
	return err
}

// loadFirstSeen refreshes only the key-statement times this follower keeps.
// Entry times are written through the batch API, which de-duplicates them in
// the store, so a multi-feed process does not keep one full copy of the
// global log per follower.
func (f *Follower) loadFirstSeen(now time.Time) {
	fresh := make(map[store.FirstSeenKey]time.Time)
	if loader, ok := f.firstSeenSource().(firstSeenStatementsLoader); ok {
		if records, _, err := loader.LoadFirstSeenStatementsSnapshot(now); err == nil {
			for key, seen := range records {
				fresh[key] = seen
			}
		}
	} else if loader, ok := f.firstSeenSource().(firstSeenSnapshotLoader); ok {
		if records, _, err := loader.LoadFirstSeenSnapshot(now); err == nil {
			for key, seen := range records {
				if key.Kind == store.FirstSeenStatement {
					fresh[key] = seen
				}
			}
		}
	} else if loader, ok := f.firstSeenSource().(firstSeenLoader); ok {
		if records, _, err := loader.LoadFirstSeen(now); err == nil {
			for key, seen := range records {
				if key.Kind == store.FirstSeenStatement {
					fresh[key] = seen
				}
			}
		}
	}
	f.firstSeen = fresh
}

func (f *Follower) loadCaches(now time.Time) {
	f.loadFirstSeen(now)
	if f.firstSeen == nil {
		f.firstSeen = make(map[store.FirstSeenKey]time.Time)
	}

	if path, err := f.opts.Store.RootItemPath(f.storeAddress); err == nil {
		if item, err := feed.LoadItem(path); err == nil {
			if root, err := feed.VerifyRootItem(item, f.address); err == nil {
				f.root = root
				f.haveRoot = true
				f.rootItem = item
				f.haveRootItem = true
			}
		}
	}

	if path, err := f.opts.Store.DHTRecordPath(f.storeAddress); err == nil {
		if record, err := feed.LoadRecord(path); err == nil {
			f.record = &record
		}
	}

	f.loadStatementItems()
	f.loadStatementFiles()
}

// indexVersion is one version directory that verified in full.
type indexVersion struct {
	infoHash     [20]byte
	dir          string
	verification index.DirectoryVerification
}

// extends reports whether v carries everything other does, so that choosing v
// loses no entry and no key statement.
func (v *indexVersion) extends(other *indexVersion) bool {
	return index.IsAppendOnly(other.verification.Log, v.verification.Log) &&
		keySetContains(v.verification.KeySet, other.verification.KeySet)
}

// loadCurrent makes the version index/current names the held log, or the one
// recoverVersion finds when that pointer is missing or malformed. On an error
// the pointer and every directory are left alone, and no other history can be
// adopted.
func (f *Follower) loadCurrent(ctx context.Context, now time.Time) error {
	infoHash, found, err := f.opts.Store.ReadCurrentIndex(f.storeAddress)
	f.pointerHash = infoHash
	f.pointerUnverified = true
	if err != nil && !errors.Is(err, store.ErrMalformedIndexPointer) {
		// A pointer that cannot be read is not proof that no index is held.
		return fmt.Errorf("%w: %w", ErrUnverifiedIndex, err)
	}
	var version *indexVersion
	if found {
		version, err = f.verifyVersion(ctx, infoHash, now)
	} else {
		version, err = f.recoverVersion(ctx, now)
	}
	if err != nil {
		return err
	}
	if version == nil {
		f.pointerUnverified = false
		return nil
	}
	infoHash = infoHashText(version.infoHash)
	if !found {
		if err := f.opts.Store.WriteCurrentIndex(f.storeAddress, infoHash); err != nil {
			_ = f.release(version.infoHash, version.dir)
			return err
		}
	}
	f.setHeld(&version.verification, version.dir, infoHash)
	f.seeded = true
	f.seededHash = version.infoHash
	return f.recordCandidateFirstSeen(&version.verification, now)
}

// verifyVersion proves that a version directory holds exactly the index its
// info hash names, and leaves it seeding. ErrHeldIndexDamaged means the copy
// on disk is proven bad. Any other error, such as unavailable metadata, a
// client failure or an I/O error, leaves the question open.
func (f *Follower) verifyVersion(ctx context.Context, infoHashHex string, now time.Time) (*indexVersion, error) {
	if _, err := f.opts.Store.RestoreIndexVersion(f.storeAddress, infoHashHex); err != nil {
		return nil, err
	}
	dir, err := f.opts.Store.IndexVersionDir(f.storeAddress, infoHashHex)
	if err != nil {
		return nil, err
	}
	version := &indexVersion{dir: dir}
	copy(version.infoHash[:], mustInfoHash(infoHashHex))
	verification, directoryErr := f.verifyDirectory(dir, now, false)
	version.verification = verification
	// The root is authenticated by the address even if a later verification
	// step or the metadata cache fails. Keeping it lets key refresh continue
	// without the root item.
	if len(verification.Root.Bytes()) > 0 && keys.VerifyRootStatement(f.address, verification.Root.Bytes()) {
		f.root = verification.Root
		f.haveRoot = true
	}
	if directoryErr == nil && !(verification.KeySet.OK() && verification.KeySet.NamesFeedKey()) {
		directoryErr = feed.ErrNoFeedKeyNamed
	}
	if directoryErr == nil {
		// Each statement carries its own signatures, so it can serve key
		// refresh while the directory as a whole is still unproven. A failed
		// write is tried again when the version is adopted.
		_ = f.acceptStatements(nil, verification.KeyStatements, now, verification.KeySet)
	}

	metadata, ok := f.cachedMetadata(infoHashHex, version.infoHash)
	if !ok {
		// A partial download that a crash left behind has no metadata yet. It
		// is not an index, whatever its metadata would say.
		if err := damageError(directoryErr); errors.Is(err, ErrHeldIndexDamaged) {
			return nil, err
		}
		// The sidecars are rebuildable caches. A missing or damaged cache is
		// not a reason to leave a valid index unusable: fetch only the
		// metadata, verify it against the info hash, and continue.
		metadata, err = f.metadataForInfoHash(ctx, version.infoHash)
		if err != nil {
			return nil, fmt.Errorf("%w: metadata: %w", ErrUnverifiedIndex, err)
		}
		_ = f.opts.Store.SaveIndexVersionTorrent(f.storeAddress, infoHashHex, metadata)
	}
	if err := verifyIndexFileSet(dir, metadata); err != nil {
		return nil, damageError(err)
	}
	if err := f.verifyAndSeed(ctx, version.infoHash, metadata, dir); err != nil {
		return nil, err
	}
	if directoryErr != nil {
		// These are the exact bytes the info hash names, so a new download
		// cannot help. Fail closed and keep them.
		_ = f.release(version.infoHash, dir)
		return nil, fmt.Errorf("%w: %w", ErrUnverifiedIndex, directoryErr)
	}
	return version, nil
}

// damageError marks a deterministic verification failure as damage. I/O,
// permission and cancellation errors are returned unchanged.
func damageError(err error) error {
	if errors.Is(candidateVerificationError(err), ErrCandidateRejected) {
		return fmt.Errorf("%w: %w", ErrHeldIndexDamaged, err)
	}
	return err
}

// recoverVersion looks for the held index when index/current does not name
// one. It returns the version that extends every other version that verifies,
// or nil when no copy on disk is a valid index. It removes nothing. A
// copy that can be neither verified nor proven bad stops the recovery, because
// it may be the longest history this client has seen.
func (f *Follower) recoverVersion(ctx context.Context, now time.Time) (*indexVersion, error) {
	infoHashes, err := f.opts.Store.IndexVersionHashes(f.storeAddress)
	if err != nil {
		return nil, err
	}
	var newest *indexVersion
	for _, infoHash := range infoHashes {
		version, err := f.verifyVersion(ctx, infoHash, now)
		if errors.Is(err, ErrHeldIndexDamaged) {
			continue
		}
		if err == nil && newest != nil {
			if version.extends(newest) {
				newest, version = version, newest
			} else if !newest.extends(version) {
				err = ErrAmbiguousIndex
			}
			_ = f.release(version.infoHash, version.dir)
		} else if err == nil {
			newest = version
		}
		if err != nil {
			if newest != nil {
				_ = f.release(newest.infoHash, newest.dir)
			}
			return nil, err
		}
	}
	return newest, nil
}

// repairPointer rebuilds the exact version index/current names after its copy
// was proven bad. It needs peers of that version, not a DHT record. The bad
// copy stays in place until the replacement has verified.
func (f *Follower) repairPointer(ctx context.Context, now time.Time) error {
	var infoHash [20]byte
	copy(infoHash[:], mustInfoHash(f.pointerHash))
	err, rejected := f.rejected[infoHash]
	if !rejected {
		_, err = f.downloadAndAdopt(ctx, infoHash, now)
		f.rememberRejection(infoHash, err)
	}
	if err != nil {
		return fmt.Errorf("%w: repair of %s: %v", ErrUnverifiedIndex, f.pointerHash, err)
	}
	return nil
}

// invalidateHeld stops using the held index and makes the next load verify the
// current pointer again. It deletes nothing.
func (f *Follower) invalidateHeld() {
	if f.hasHeld && f.heldDir != "" {
		_ = f.release(f.heldInfoHash, f.heldDir)
	}
	f.hasHeld = false
	f.held = nil
	f.heldCurrent = nil
	f.seeded = false
	f.loaded = false
}

func (f *Follower) invalidateHeldVersion(infoHash string) {
	if f.hasHeld && infoHashText(f.heldInfoHash) == infoHash {
		f.invalidateHeld()
	}
}

func (f *Follower) verifyCleanAnchor(ctx context.Context, infoHash, dir string, metadata []byte, now time.Time) (index.DirectoryVerification, error) {
	scratch, err := f.opts.Store.IndexScratchDir(f.storeAddress, infoHash)
	if err != nil {
		return index.DirectoryVerification{}, err
	}
	_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHash)
	defer func() { _ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHash) }()
	if err := f.opts.Store.MakeDir(scratch); err != nil {
		return index.DirectoryVerification{}, err
	}
	if err := copyMatchingIndexFiles(dir, scratch, metadata); err != nil {
		return index.DirectoryVerification{}, err
	}
	if err := verifyIndexFileSet(scratch, metadata); err != nil {
		return index.DirectoryVerification{}, err
	}
	verification, err := f.verifyDirectory(scratch, now, false)
	if err != nil {
		return index.DirectoryVerification{}, err
	}
	if len(verification.IgnoredFiles) > 0 || !verification.KeySet.NamesFeedKey() {
		return index.DirectoryVerification{}, ErrUnverifiedIndex
	}
	if f.hasHeld && f.held != nil {
		if err := index.CheckAppendOnly(f.held.Log, verification.Log); err != nil {
			return index.DirectoryVerification{}, err
		}
	}
	return verification, nil
}

// loadVerifiedRoot reads the root and key statements from the index named by
// the current pointer without seeding it or making its log the held log. The
// root hash is authenticated by the address, so this is safe even when the
// rest of the directory or the metadata cache is unavailable.
func (f *Follower) loadVerifiedRoot(ctx context.Context, now time.Time) {
	f.oneShotBaseline = nil
	f.oneShotAnchor = nil
	f.oneShotBaselineMetadata = nil
	f.oneShotPointerUnverified = false
	infoHash, found, err := f.opts.Store.ReadCurrentIndex(f.storeAddress)
	if err != nil {
		f.oneShotPointerUnverified = true
		return
	}
	if !found {
		return
	}
	if _, err := f.opts.Store.RestoreIndexVersion(f.storeAddress, infoHash); err != nil {
		f.oneShotPointerUnverified = true
		return
	}
	dir, err := f.opts.Store.IndexVersionDir(f.storeAddress, infoHash)
	if err != nil {
		f.oneShotPointerUnverified = true
		return
	}
	if f.hasHeld && f.held != nil && infoHash == infoHashText(f.heldInfoHash) {
		hash := [20]byte{}
		copy(hash[:], mustInfoHash(infoHash))
		if metadata, err := f.metadataForInfoHash(ctx, hash); err == nil {
			if verifyIndexFileSet(dir, metadata) == nil {
				f.root = f.held.Root
				f.haveRoot = true
				f.oneShotAnchor = f.held
				f.oneShotBaseline = f.held
				f.oneShotBaselineHash = f.heldInfoHash
				f.oneShotBaselineMetadata = metadata
				return
			}
		}
	}
	verification, verifyErr := f.verifyDirectory(dir, now, false)
	if len(verification.Root.Bytes()) == 0 || !keys.VerifyRootStatement(f.address, verification.Root.Bytes()) {
		f.oneShotPointerUnverified = true
		f.invalidateHeldVersion(infoHash)
		return
	}
	f.root = verification.Root
	f.haveRoot = true
	if verifyErr != nil {
		f.oneShotPointerUnverified = true
		f.invalidateHeldVersion(infoHash)
		return
	}
	if !verification.KeySet.NamesFeedKey() {
		f.oneShotPointerUnverified = true
		f.invalidateHeldVersion(infoHash)
		return
	}
	// The log is a valid append-only anchor even if the directory has a
	// stray file or its metadata cache is unavailable. Keep it for the
	// extension check; only the exact, verified file set is an offline
	// copy baseline. A pointer that rewrites the in-memory held log is
	// not accepted as the anchor.
	if f.hasHeld && f.held != nil {
		if err := index.CheckAppendOnly(f.held.Log, verification.Log); err != nil {
			f.oneShotPointerUnverified = true
			return
		}
	}
	hash := [20]byte{}
	copy(hash[:], mustInfoHash(infoHash))
	metadata, err := f.metadataForInfoHash(ctx, hash)
	if err != nil {
		return
	}
	if err := verifyIndexFileSet(dir, metadata); err != nil {
		// The directory is not an exact torrent file set, but a clean
		// copy of the metadata-named files may still be a valid anchor.
		clean, cleanErr := f.verifyCleanAnchor(ctx, infoHash, dir, metadata, now)
		if cleanErr != nil {
			return
		}
		f.oneShotAnchor = &clean
		_ = f.acceptStatements(nil, clean.KeyStatements, now, clean.KeySet)
		return
	}
	f.oneShotAnchor = &verification
	_ = f.acceptStatements(nil, verification.KeyStatements, now, verification.KeySet)
	copy(f.oneShotBaselineHash[:], hash[:])
	f.oneShotBaseline = &verification
	f.oneShotBaselineMetadata = metadata
}

func (f *Follower) setHeld(verification *index.DirectoryVerification, dir, infoHash string) {
	f.held = verification
	f.heldCurrent = nil
	f.heldDir = dir
	f.heldChecked = f.now().Round(0)
	f.hasHeld = true
	f.pointerHash = infoHash
	f.pointerUnverified = false
	copy(f.heldInfoHash[:], mustInfoHash(infoHash))
	if verification.Root.StatementID() != "" {
		f.root = verification.Root
		f.haveRoot = true
	}
	if verification.KeySet.OK() && verification.KeySet.NamesFeedKey() {
		switch {
		case !f.haveKeySet:
			f.keySet = verification.KeySet
			f.haveKeySet = true
		case verification.KeySet.Forked && f.keySet.NamesFeedKey():
			// A candidate that carries the fork must not roll the
			// follower back to the key that was current before the fork.
			// Keep the newer key and merge the candidate's history so every
			// fork alternative is retained.
			f.keySet = mergeForkedKeySet(f.keySet, verification.KeySet)
		case keySetContains(verification.KeySet, f.keySet):
			// Keep the longer compatible history, including replacement
			// statements this version does not apply yet.
			f.keySet = verification.KeySet
		}
	}
	// The index can lack a freeze that this client holds.
	f.resolveHeld()
}

func (f *Follower) verifyDirectory(dir string, now time.Time, extend bool) (index.DirectoryVerification, error) {
	options := index.VerifyDirectoryOptions{Now: now, Extend: extend}
	if extend {
		switch {
		case f.oneShotAnchor != nil:
			heldLog := f.oneShotAnchor.Log
			options.HeldLog = &heldLog
			options.Extend = true
		case f.hasHeld && f.held != nil:
			heldLog := f.held.Log
			options.HeldLog = &heldLog
			options.Extend = true
		}
	}
	seen := func(statement keys.Statement) time.Time {
		return f.firstSeen[store.FirstSeenKey{
			Kind: store.FirstSeenStatement,
			Hash: statement.StatementID(),
		}]
	}
	return index.VerifyDirectory(f.address, dir, options, seen)
}

func statementFirstSeenKey(id string) store.FirstSeenKey {
	return store.FirstSeenKey{Kind: store.FirstSeenStatement, Hash: id}
}

func entryFirstSeenKey(hash string) store.FirstSeenKey {
	return store.FirstSeenKey{Kind: store.FirstSeenEntry, Hash: hash}
}

// stagedFirstSeen lets feed bootstrap resolve key history without writing the
// durable log. acceptStatements writes the times of the statements it stores.
type stagedFirstSeen struct {
	follower *Follower
	times    map[store.FirstSeenKey]time.Time
}

func newStagedFirstSeen(f *Follower) *stagedFirstSeen {
	return &stagedFirstSeen{
		follower: f,
		times:    make(map[store.FirstSeenKey]time.Time),
	}
}

func (s *stagedFirstSeen) observe(key store.FirstSeenKey, now time.Time) (time.Time, error) {
	if seen, ok := s.follower.firstSeen[key]; ok {
		return seen, nil
	}
	if seen, ok := s.times[key]; ok {
		return seen, nil
	}
	seen := time.Unix(now.Unix(), 0)
	s.times[key] = seen
	return seen, nil
}

func (s *stagedFirstSeen) RecordEntryFirstSeen(hash string, now time.Time) (time.Time, error) {
	return s.observe(entryFirstSeenKey(hash), now)
}

func (s *stagedFirstSeen) RecordKeyStatementFirstSeen(hash string, now time.Time) (time.Time, error) {
	return s.observe(statementFirstSeenKey(hash), now)
}

func sortedFirstSeenKeys(set map[store.FirstSeenKey]time.Time) []store.FirstSeenKey {
	keys := make([]store.FirstSeenKey, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Kind != keys[j].Kind {
			return keys[i].Kind < keys[j].Kind
		}
		return keys[i].Hash < keys[j].Hash
	})
	return keys
}

func (f *Follower) recordFirstSeenKeys(keys []store.FirstSeenKey, now time.Time) error {
	if len(keys) == 0 {
		return nil
	}
	if batch, ok := f.firstSeenSource().(batchFirstSeenRecorder); ok {
		records, err := batch.RecordFirstSeenBatch(keys, now)
		if err != nil {
			return err
		}
		for _, key := range keys {
			if key.Kind != store.FirstSeenStatement {
				continue
			}
			if seen, ok := records[key]; ok {
				f.firstSeen[key] = seen
			}
		}
		return nil
	}
	recorder := f.recorder()
	if recorder == nil {
		return errors.New("follow: first-seen recorder has no write method")
	}
	for _, key := range keys {
		var (
			seen time.Time
			err  error
		)
		switch key.Kind {
		case store.FirstSeenEntry:
			seen, err = recorder.RecordEntryFirstSeen(key.Hash, now)
		case store.FirstSeenStatement:
			seen, err = recorder.RecordKeyStatementFirstSeen(key.Hash, now)
		default:
			return fmt.Errorf("follow: unknown first-seen kind %q", key.Kind)
		}
		if err != nil {
			return err
		}
		if key.Kind == store.FirstSeenStatement {
			f.firstSeen[key] = seen
		}
	}
	return nil
}

func (f *Follower) recordCandidateFirstSeen(verification *index.DirectoryVerification, now time.Time) error {
	if verification == nil {
		return nil
	}
	entries := verification.Log.Entries
	log := verification.Log
	if f.haveKeySet && len(f.keySet.Freezes) > 0 {
		authorizeHeldLog(&log, f.keySet)
		f.ignoreNewEntries(&log)
	}
	if verification.Root.IsFork() {
		if !f.following {
			// Its person may still refuse this fork. Times recorded now would then
			// vouch for the next fork with the same log. See StartFollowing.
			entries = nil
		}
		// A clock that was set back must not date these entries before the fork.
		if since := f.forkSince(verification.KeyStatements, f.firstSeen); since.After(now) {
			now = since
		}
	}
	if !f.haveRoot && keys.VerifyRootStatement(f.address, verification.Root.Bytes()) {
		// A repair can come before any root is held.
		f.root, f.haveRoot = verification.Root, true
	}
	if err := f.acceptStatements(nil, verification.KeyStatements, now, verification.KeySet); err != nil {
		return err
	}
	keys := make([]store.FirstSeenKey, 0, len(entries))
	for i, entry := range entries {
		hash := entry.Hash()
		if i < len(verification.Log.EntryInfo) && verification.Log.EntryInfo[i].Hash != "" {
			hash = verification.Log.EntryInfo[i].Hash
		}
		// The 30 days of a delete start when it first counts, not before. So one that
		// waits for the cutoff of a freeze has no time yet.
		if hash == "" || log.HeldBack(i+1) {
			continue
		}
		keys = append(keys, entryFirstSeenKey(hash))
	}
	if len(keys) == 0 {
		return nil
	}
	return f.recordFirstSeenKeys(keys, now)
}

func (f *Follower) heldObserved() []keys.ObservedStatement {
	merged := make(map[string]keys.Statement)
	var order []string
	add := func(statement keys.Statement) {
		id := statement.StatementID()
		if id == "" || !statement.BelongsToFeed(f.address) {
			return
		}
		if existing, ok := merged[id]; ok {
			merged[id] = mergeStatementCopies(existing, statement)
			return
		}
		merged[id] = statement
		order = append(order, id)
	}
	if f.hasHeld && f.held != nil {
		for _, statement := range f.held.KeyStatements {
			add(statement)
		}
	}
	for _, statement := range f.statements {
		add(statement)
	}
	for _, item := range f.statementItems {
		add(item.Statement)
	}
	observed := make([]keys.ObservedStatement, 0, len(order))
	for _, id := range order {
		statement := merged[id]
		observed = append(observed, keys.ObservedStatement{
			Statement: statement,
			FirstSeen: f.firstSeen[statementFirstSeenKey(id)],
		})
	}
	return observed
}

func (f *Follower) saveRootItem() {
	if !f.haveRootItem {
		return
	}
	data, err := feed.MarshalItem(f.rootItem)
	if err != nil {
		return
	}
	_ = f.opts.Store.SaveRootItem(f.storeAddress, data)
}

func (f *Follower) saveRecord() {
	if f.record == nil {
		return
	}
	data, err := feed.MarshalItem(f.record.Item)
	if err != nil {
		return
	}
	_ = f.opts.Store.SaveDHTRecord(f.storeAddress, data)
}

// mergeStatementCopies unions two copies of one Statement ID without
// changing the signed body. Signature lines are not part of the ID, so
// different signers' copies must be combined before key-history resolution
// or before the statement is written back to disk.
func mergeStatementCopies(a, b keys.Statement) keys.Statement {
	if len(a.SignedBytes()) == 0 {
		return b
	}
	if len(b.SignedBytes()) == 0 {
		return a
	}
	if !bytes.Equal(a.SignedBytes(), b.SignedBytes()) {
		return a
	}
	seen := make(map[string]bool, len(a.Signatures))
	signatureKey := func(signature keys.Signature) string {
		errText := ""
		if signature.Err != nil {
			errText = signature.Err.Error()
		}
		return string(signature.Signer) + "\x00" + string(signature.Bytes) + "\x00" + errText
	}
	for _, signature := range a.Signatures {
		seen[signatureKey(signature)] = true
	}
	merged := a
	merged.Signatures = append([]keys.Signature(nil), a.Signatures...)
	for _, signature := range b.Signatures {
		key := signatureKey(signature)
		if seen[key] {
			continue
		}
		seen[key] = true
		merged.Signatures = append(merged.Signatures, signature)
	}
	return merged
}

func (f *Follower) rememberStatement(statement keys.Statement) keys.Statement {
	id := statement.StatementID()
	if id == "" {
		return statement
	}
	if held, ok := f.statements[id]; ok {
		statement = mergeStatementCopies(held, statement)
	}
	f.statements[id] = statement
	return statement
}

func (f *Follower) loadStatementItems() {
	dir, err := f.opts.Store.KeyStatementItemsDir(f.storeAddress)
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
		f.rememberStatement(statement)
		// Until loadStatementFiles finds its file.
		f.unsavedStatements[statement.StatementID()] = true
		// Peers count an item that fails these checks as malformed, so it is
		// not passed on. Whether the feed names the signer was checked before
		// the item was saved.
		signer := []ed25519.PublicKey{item.Key[:]}
		if _, err := feed.AcceptStatementItem(item, f.address.RootHash, feed.StatementSigners{Operators: signer, Trustees: signer}); err != nil {
			continue
		}
		f.statementItems[statementItemKey(item)] = feed.StatementItem{
			Item:      item,
			Statement: statement,
			Signer:    append([]byte(nil), item.Key[:]...),
			Kind:      statement.Kind,
		}
	}
}

func validStatementIDText(id string) bool {
	if len(id) != 52 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if (id[i] < 'a' || id[i] > 'z') && (id[i] < '2' || id[i] > '7') {
			return false
		}
	}
	return true
}

func (f *Follower) loadStatementFiles() {
	dir, err := f.opts.Store.KeyStatementsDir(f.storeAddress)
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if !validStatementIDText(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 64*1024 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		statement, err := keys.ParseStatement(data)
		if err != nil || !statement.BelongsToFeed(f.address) {
			continue
		}
		merged := f.rememberStatement(statement)
		if statement.StatementID() == entry.Name() && len(merged.Signatures) == len(statement.Signatures) {
			delete(f.unsavedStatements, entry.Name())
		}
	}
}

// acceptStatements verifies key statements and stores the ones that pass: the
// text in key-statements, which this client never deletes, the time each was
// first seen, and the DHT item so that it can be re-put and passed on. Every
// route ends here: items from the DHT and from peers, and the statements of an
// index. sets are key sets besides the follower's own whose keys count as
// signers, such as a candidate index's.
//
// What fails a check is left out silently. A statement whose file cannot be
// written is reported, used all the same, and written at the next call, so it
// does not hold up an index. The error is a first-seen time that could not be
// recorded.
func (f *Follower) acceptStatements(items []feed.StatementItem, statements []keys.Statement, now time.Time, sets ...keys.KeySet) error {
	if !f.haveRoot {
		return nil
	}
	if f.haveKeySet {
		sets = append([]keys.KeySet{f.keySet}, sets...)
	}
	signers := feed.SignersOf(f.root, sets...)
	statements = slices.Clone(statements)
	var passed []feed.StatementItem
	for _, item := range items {
		accepted, err := feed.AcceptStatementItem(item.Item, f.address.RootHash, signers)
		if err != nil {
			continue
		}
		passed = append(passed, accepted)
		statements = append(statements, accepted.Statement)
	}
	for _, statement := range statements {
		statement, err := feed.CheckStatement(statement, f.address.RootHash, signers)
		if err != nil {
			continue
		}
		id := statement.StatementID()
		held, known := f.statements[id]
		if merged := f.rememberStatement(statement); !known || len(merged.Signatures) > len(held.Signatures) {
			f.unsavedStatements[id] = true
		}
	}
	history := sync.OnceValue(func() []keys.Statement {
		return keys.ResolveKeySet(f.root, f.heldObserved(), now).KeyHistoryStatements
	})
	for _, item := range passed {
		f.holdStatementItem(item, history)
	}
	for id := range f.unsavedStatements {
		if err := f.opts.Store.SaveKeyStatement(f.storeAddress, id, f.statements[id].Encode()); err != nil {
			f.emitUpkeep("store a key statement", err)
			continue
		}
		delete(f.unsavedStatements, id)
	}
	// Every held statement, so that one whose time was lost gets a new one.
	unseen := make(map[store.FirstSeenKey]time.Time)
	for id, statement := range f.statements {
		if _, err := statement.Authorize(f.root.OperatorKey, f.root.TrusteeKeys); err != nil && statement.Kind == keys.KindFreeze {
			// Entries seen before a freeze counts keep their effect while its cutoff is
			// missing, so its time is when it has enough signatures.
			continue
		}
		key := statementFirstSeenKey(id)
		if _, seen := f.firstSeen[key]; !seen {
			unseen[key] = now
		}
	}
	return f.recordFirstSeenKeys(sortedFirstSeenKeys(unseen), now)
}

// holdStatementItem keeps the newest verified item of each target, in memory
// and in a cache on disk. An equal sequence with another value is a conflict,
// which arrival order must not settle. An item outside the key history never
// takes the place of one inside it, which has to be re-put, and always gives
// way to it. The statements of both are remembered before.
func (f *Follower) holdStatementItem(item feed.StatementItem, history func() []keys.Statement) {
	key := statementItemKey(item.Item)
	path, err := f.opts.Store.KeyStatementItemPath(f.storeAddress, key)
	if err != nil {
		return
	}
	if held, ok := f.statementItems[key]; ok {
		if sameItem(held.Item, item.Item) {
			if saved, err := feed.LoadItem(path); err == nil && sameItem(saved, item.Item) {
				return // else an earlier write failed
			}
		} else if !replacesItem(held, item, history) {
			return
		}
	}
	f.statementItems[key] = item
	err = f.opts.Store.MakeDir(filepath.Dir(path))
	if err == nil {
		err = feed.SaveItem(path, item.Item)
	}
	f.emitUpkeep("store a key-statement item", err)
}

// replacesItem reports whether next takes the slot of held, an item of the same
// signer and kind. The greater transport sequence wins, but for a kind of the key
// history a statement in it goes before one outside it, and of two in it the
// later one does, whichever order the signer numbered the items in.
func replacesItem(held, next feed.StatementItem, history func() []keys.Statement) bool {
	if a, b := held.Statement, next.Statement; next.Kind.Known() && !next.Kind.Side() && a.StatementID() != b.StatementID() {
		heldIn, nextIn := hasStatementID(history(), a.StatementID()), hasStatementID(history(), b.StatementID())
		if heldIn != nextIn {
			return nextIn
		}
		if nextIn && a.Sequence != b.Sequence {
			return b.Sequence > a.Sequence
		}
	}
	return next.Item.Sequence > held.Item.Sequence
}

type metadataClient interface {
	Metadata(infoHash [20]byte) (swarm.Torrent, bool, error)
}

type seedTorrentClient interface {
	SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error)
}

type removeFromClient interface {
	RemoveFrom(infoHash [20]byte, dir string) error
}

type stopSeedingFromClient interface {
	StopSeedingFrom(infoHash [20]byte, dir string) error
}

type releaseClient interface {
	Release(infoHash [20]byte, dir string) error
}

// knownMetadata asks a follower-capable client for metadata it already has.
// Wrappers around a Client may omit this optional method, so callers that can
// afford a metadata lookup fall back to FetchMetadata.
func (f *Follower) knownMetadata(infoHash [20]byte) (swarm.Torrent, bool, error) {
	if client, ok := f.opts.Client.(metadataClient); ok {
		return client.Metadata(infoHash)
	}
	return swarm.Torrent{}, false, nil
}

func (f *Follower) seedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	client, ok := f.opts.Client.(seedTorrentClient)
	if !ok {
		return swarm.Torrent{}, errors.New("follow: swarm client cannot seed an index from metadata")
	}
	// Opening a torrent creates its empty files and their folders.
	if err := f.opts.Store.CheckPresent(); err != nil {
		return swarm.Torrent{}, err
	}
	if infoHash, err := swarm.MetadataInfoHash(metadata); err == nil {
		f.listen(infoHash)
	}
	return client.SeedTorrent(ctx, metadata, dir)
}

func (f *Follower) removeFrom(infoHash [20]byte, dir string) error {
	if client, ok := f.opts.Client.(removeFromClient); ok {
		return client.RemoveFrom(infoHash, dir)
	}
	// Never fall back to Client.Remove or StopSeeding: both act on
	// whichever directory holds infoHash, which may be an unrelated
	// dataset. The candidate directory is removed separately by the store.
	return nil
}

func (f *Follower) stopSeedingFrom(infoHash [20]byte, dir string) error {
	if client, ok := f.opts.Client.(stopSeedingFromClient); ok {
		return client.StopSeedingFrom(infoHash, dir)
	}
	// Directory-scoped stopping is required. A global stop could affect an
	// unrelated dataset that happens to share the info hash.
	return nil
}

func (f *Follower) release(infoHash [20]byte, dir string) error {
	if client, ok := f.opts.Client.(releaseClient); ok {
		return client.Release(infoHash, dir)
	}
	// As above: never stop an unrelated torrent through the global method.
	return nil
}

// copyMatchingIndexFiles copies only files the candidate torrent names and
// whose length matches the held copy. Extra held files are left behind, so a
// valid candidate with different segment boundaries or key statements is not
// rejected for borrowing an unrelated old file.
func copyMatchingIndexFiles(from, to string, metadata []byte) error {
	return copyIndexFiles(from, to, metadata, func(string) bool { return true })
}

// copyIndexFiles is copyMatchingIndexFiles for the names that wanted accepts.
func copyIndexFiles(from, to string, metadata []byte, wanted func(name string) bool) error {
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return err
	}
	if len(info.Files) != len(info.FileSizes) {
		return fmt.Errorf("%w: file sizes are inconsistent", errUnsafeIndexMetadata)
	}
	// Work from the open folder, so a copy never recreates one that vanished.
	target, err := os.OpenRoot(to)
	if err != nil {
		return err
	}
	defer target.Close()
	for i, name := range info.Files {
		if name == "" || strings.Contains(name, "\\") || path.IsAbs(name) || path.Clean(name) != name || name == ".." || len(name) >= 3 && name[:3] == "../" {
			return fmt.Errorf("%w: unsafe path %q", errUnsafeIndexMetadata, name)
		}
		if !wanted(name) {
			continue
		}
		source := filepath.Join(from, filepath.FromSlash(name))
		fileInfo, err := os.Lstat(source)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !fileInfo.Mode().IsRegular() || fileInfo.Size() != info.FileSizes[i] {
			continue
		}
		destination := filepath.FromSlash(name)
		if err := target.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
			return err
		}
		in, err := os.Open(source)
		if err != nil {
			return err
		}
		out, err := target.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			_ = in.Close()
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		_ = in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func (f *Follower) cachedMetadata(infoHashText string, infoHash [20]byte) ([]byte, bool) {
	if metadata, err := f.opts.Store.LoadIndexVersionTorrent(f.storeAddress, infoHashText); err == nil {
		if swarm.VerifyMetadata(metadata, infoHash) == nil {
			return metadata, true
		}
	}
	if metadata, err := f.opts.Store.LoadIndexTorrent(f.storeAddress); err == nil {
		if swarm.VerifyMetadata(metadata, infoHash) == nil {
			return metadata, true
		}
	}
	if torrent, found, err := f.knownMetadata(infoHash); err == nil && found {
		if swarm.VerifyMetadata(torrent.Metadata, infoHash) == nil {
			return torrent.Metadata, true
		}
	}
	return nil, false
}

// ensureSeeding makes the held index a source again after a restart. It never
// treats a transient client or network error as proof that the held bytes are
// damaged.
func (f *Follower) ensureSeeding(ctx context.Context) error {
	if !f.hasHeld || f.held == nil {
		return nil
	}
	if f.seeded && f.seededHash == f.heldInfoHash {
		return nil
	}
	metadata, ok := f.cachedMetadata(infoHashText(f.heldInfoHash), f.heldInfoHash)
	if !ok {
		torrent, err := f.fetchMetadata(ctx, f.heldInfoHash)
		if err != nil {
			return err
		}
		if err := swarm.VerifyMetadata(torrent.Metadata, f.heldInfoHash); err != nil {
			return err
		}
		metadata = torrent.Metadata
	}
	if err := f.verifyAndSeed(ctx, f.heldInfoHash, metadata, f.heldDir); err != nil {
		return err
	}
	_ = f.opts.Store.SaveIndexTorrent(f.storeAddress, metadata)
	f.seeded = true
	f.seededHash = f.heldInfoHash
	f.heldChecked = f.now().Round(0)
	return nil
}

func (f *Follower) removeCandidate(infoHash [20]byte, dir string) {
	_ = f.removeFrom(infoHash, dir)
	_ = f.opts.Store.RemoveIndexVersion(f.storeAddress, infoHashText(infoHash))
}

// samePath compares two existing paths without following a final symlink.
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ab, err := filepath.Abs(a)
	if err != nil {
		return false
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		return false
	}
	if filepath.Clean(ab) == filepath.Clean(bb) {
		return true
	}
	aInfo, err := os.Stat(a)
	if err != nil {
		return false
	}
	bInfo, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(aInfo, bInfo)
}
