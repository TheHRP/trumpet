package follow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// CheckOnce performs one feed check: it loads or repairs the held index,
// refreshes the key set, adopts a newer index, re-puts the DHT items that are
// due and removes old versions. A failure never changes the current pointer:
// the held index stays current and seeding continues. The returned error
// reports why the check did not complete.
func (f *Follower) CheckOnce(ctx context.Context) (Result, error) {
	f.mu.Lock()
	f.checks++
	check := f.checks
	if f.messages != nil {
		f.messages.expectKeys()
	}
	result, err := f.checkOnceLocked(ctx)
	result.check = check
	result.freezesAsked = f.freezesAsked(result.Now)
	if ctx.Err() == nil {
		// A rejected candidate has already been reported as one.
		if err != nil && !errors.Is(err, ErrCandidateRejected) {
			f.emit(Event{Kind: EventCheckFailed, Reason: err.Error(), Err: err})
		}
		f.syncMessages()
		f.republish(ctx)
		f.cleanupVersions()
	}
	f.mu.Unlock()
	f.flushEvents()
	return result, err
}

func (f *Follower) checkOnceLocked(ctx context.Context) (Result, error) {
	now := f.now()
	result := Result{Address: f.address, RootID: f.address.RootStatementID(), RootStatementID: f.address.RootStatementID(), FeedID: f.address.RootStatementID(), Now: now}
	var checkErr error
	freezes := len(f.reportedFreezes)
	if elapsed := now.Sub(f.heldChecked); f.hasHeld && f.seeded && (elapsed < 0 || elapsed >= SelfCheckCycle) {
		// The index is served meanwhile, also after an error that proves nothing.
		switch err := f.verifyPieces(ctx, f.heldInfoHash); {
		case err == nil:
			f.heldChecked = f.now().Round(0)
			f.emit(Event{Kind: EventIndexChecked, InfoHash: f.heldInfoHash})
		case errors.Is(err, swarm.ErrPieceMismatch):
			f.invalidateHeld() // the load below repairs it
		case errors.Is(err, swarm.ErrTorrentNotFound):
			f.seeded = false // opened again below, which reads every piece
		default:
			checkErr = errors.Join(checkErr, fmt.Errorf("check the held index: %w", err))
		}
	}
	if f.hasHeld && !f.seeded {
		if err := f.ensureSeeding(ctx); errors.Is(err, ErrHeldIndexDamaged) {
			// Only proven damage gives up the held index. The load below
			// then finds the same damage and repairs it.
			f.invalidateHeld()
		} else if err != nil {
			checkErr = errors.Join(checkErr, err)
		}
	}
	if !f.loaded {
		err := f.load(ctx, now)
		if errors.Is(err, ErrHeldIndexDamaged) {
			f.invalidateHeld()
			repairErr := f.repairPointer(ctx, now)
			// The repair can take hours, and the statements fetched below
			// are first seen after it.
			now = f.now()
			if repairErr != nil {
				err = errors.Join(err, repairErr)
			} else {
				f.emit(Event{Kind: EventIndexRepaired, Time: now, InfoHash: f.heldInfoHash, Reason: err.Error()})
				result.Adopted = true
				err = nil
			}
		}
		checkErr = errors.Join(checkErr, err)
	} else {
		f.loadFirstSeen(now)
	}
	hadVerifiedState := f.hasHeld

	// 1. Bootstrap or refresh the key set. A missing root-item cache is not
	// allowed to block this when the verified root is already held.
	if err := f.refreshKeys(ctx, now); err != nil {
		checkErr = errors.Join(checkErr, err)
	}
	result.Root = f.root
	result.KeySet = f.keySet
	if f.keySet.Forked && !hadVerifiedState {
		return result, errors.Join(checkErr, ErrForkedKeyHistory)
	}
	if !f.haveKeySet || !f.keySet.NamesFeedKey() {
		return result, errors.Join(checkErr, feed.ErrNoFeedKeyNamed)
	}
	if f.following && len(f.reportedFreezes) > freezes {
		// The hold step acts on the freeze first. An index download could hold it
		// up for hours, and whoever has the frozen key could arrange that.
		result.again = true
		return f.fillResult(result), checkErr
	}
	if !f.keySet.HasFeedKey() {
		// The feed key is frozen, so no record counts, and there is none to follow.
		// The held index stays, and the check is complete with it.
		if !f.hasHeld {
			checkErr = errors.Join(checkErr, feed.ErrFeedKeyFrozen)
		}
		return f.fillResult(result), checkErr
	}

	// 2. Fetch the record under the current feed key.
	accepted, found, err := f.fetchRecord(ctx)
	if err != nil {
		result.Reason = err
		checkErr = errors.Join(checkErr, err)
	}
	record := f.usableRecord()
	if err == nil && found {
		record = &accepted
	}
	if record == nil {
		if err == nil && !f.hasHeld {
			checkErr = errors.Join(checkErr, ErrNoRecord)
		}
		return f.fillResult(result), checkErr
	}
	result.Record = record

	// A pointer whose directory did not verify still protects the history it
	// names. The load above retries and repairs that exact version; any
	// other, even internally valid, history must wait.
	candidateHash := record.IndexInfoHash
	if f.pointerUnverified {
		err := fmt.Errorf("%w: current pointer is %q", ErrUnverifiedIndex, f.pointerHash)
		result.Reason = err
		return f.fillResult(result), errors.Join(checkErr, err)
	}

	// The record names the index already held. A freshly fetched record can
	// refresh the cache; a cached record is left as it is.
	if f.hasHeld && record.IndexInfoHash == f.heldInfoHash {
		if err == nil && found {
			f.record = &accepted
			f.saveRecord()
		}
		return f.fillResult(result), checkErr
	}

	if reason, rejected := f.rejected[candidateHash]; rejected {
		result.Rejected = true
		result.Reason = reason
		return f.fillResult(result), checkErr
	}
	if checkErr != nil {
		// Adoption must not be reported as failed after the pointer moves.
		// An earlier refresh, seeding or record error stops this check
		// before the commit point.
		result.Reason = checkErr
		return f.fillResult(result), checkErr
	}

	adopted, err := f.adoptRecord(ctx, record, now)
	if err != nil {
		result.Reason = err
		result.Rejected = errors.Is(err, ErrCandidateRejected)
		return f.fillResult(result), errors.Join(checkErr, err)
	}
	if adopted {
		result.Adopted = true
	}
	return f.fillResult(result), checkErr
}

// adoptRecord downloads, verifies and adopts the index an accepted record
// names, wherever the record came from, and reports the outcome.
func (f *Follower) adoptRecord(ctx context.Context, record *feed.Record, now time.Time) (bool, error) {
	adopted, err := f.downloadAndAdopt(ctx, record.IndexInfoHash, now)
	now = f.now()
	if errors.Is(err, ErrCandidateRejected) {
		f.rememberRejection(record.IndexInfoHash, err)
		f.emit(Event{
			Kind:     EventCandidateRejected,
			Time:     now,
			InfoHash: record.IndexInfoHash,
			Sequence: record.Sequence(),
			Reason:   err.Error(),
			Err:      err,
		})
	}
	if err != nil || !adopted {
		return false, err
	}
	f.record = record
	f.saveRecord()
	f.emit(Event{
		Kind:     EventIndexAdopted,
		Time:     now,
		InfoHash: record.IndexInfoHash,
		Sequence: record.Sequence(),
	})
	return true, nil
}

// Check is an alias for CheckOnce.
func (f *Follower) Check(ctx context.Context) (Result, error) { return f.CheckOnce(ctx) }

// CheckFeedOnce is an alias for CheckOnce.
func (f *Follower) CheckFeedOnce(ctx context.Context) (Result, error) {
	return f.CheckOnce(ctx)
}

// CheckOnce performs one check with a new Follower.
func CheckOnce(ctx context.Context, opts Options) (Result, error) {
	follower, err := New(opts)
	if err != nil {
		return Result{}, err
	}
	return follower.CheckOnce(ctx)
}

// Bootstrap is an alias for one CheckOnce pass.
func (f *Follower) Bootstrap(ctx context.Context) (Result, error) { return f.CheckOnce(ctx) }

func (f *Follower) fillResult(result Result) Result {
	result.Root = f.root
	result.KeySet = f.keySet
	if held := f.currentHeld(); held != nil {
		result.IndexInfoHash = f.heldInfoHash
		result.IndexDir = f.heldDir
		result.Verification = held
		result.Log = held.Log
	}
	if record := f.usableRecord(); record != nil {
		result.Record = record
	}
	return result
}

func keyHistoryVersion(set keys.KeySet) string {
	ids := make([]string, 0, len(set.KeyHistoryStatements))
	for _, statement := range set.KeyHistoryStatements {
		ids = append(ids, statement.StatementID())
	}
	for _, freeze := range set.Freezes {
		ids = append(ids, freeze.StatementID)
	}
	return fmt.Sprintf("%t|%s", set.Forked, strings.Join(ids, ","))
}

func (f *Follower) noteKeyHistory() {
	version := keyHistoryVersion(f.keySet)
	if f.keyHistoryVersion != "" && version != f.keyHistoryVersion {
		// A rejection is only meaningful for the key history that produced
		// it. New statements can make a previously invalid candidate valid.
		f.rejected = make(map[[20]byte]error)
	}
	f.keyHistoryVersion = version
}

func statementIDList(statements []keys.Statement) []string {
	ids := make([]string, 0, len(statements))
	for _, statement := range statements {
		if id := statement.StatementID(); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func hasStatementID(statements []keys.Statement, id string) bool {
	for _, statement := range statements {
		if statement.StatementID() == id {
			return true
		}
	}
	return false
}

func mergeStatementLists(a, b []keys.Statement) []keys.Statement {
	merged := append([]keys.Statement(nil), a...)
	seen := make(map[string]bool, len(a))
	for _, statement := range a {
		seen[statement.StatementID()] = true
	}
	for _, statement := range b {
		id := statement.StatementID()
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		merged = append(merged, statement)
	}
	return merged
}

// oldSequenceOneInFork reports whether the old key set's sequence-1
// statement is one of the fork alternatives.
func oldSequenceOneInFork(old, fork keys.KeySet) bool {
	if len(old.FeedKeyHistory) == 0 {
		return false
	}
	id := old.FeedKeyHistory[0].StatementID
	return hasStatementID(fork.KeyHistoryStatements, id)
}

func lastFeedKeySequence(set keys.KeySet) uint64 {
	if len(set.FeedKeyHistory) == 0 {
		return 0
	}
	return set.FeedKeyHistory[len(set.FeedKeyHistory)-1].Sequence
}

// applyKeySet makes a resolved key set the current one. A fork does not take
// away the feed key that is already known.
func (f *Follower) applyKeySet(set keys.KeySet) {
	if set.Forked && f.haveKeySet && f.keySet.NamesFeedKey() {
		set = mergeForkedKeySet(f.keySet, set)
	}
	before := f.currentHeld()
	f.keySet = set
	f.haveKeySet = true
	f.noteKeyHistory()
	f.reportFreezes(before)
}

// resolveHeld resolves the key set again from the statements this client holds.
func (f *Follower) resolveHeld() {
	if !f.haveRoot {
		return
	}
	if set := keys.ResolveKeySet(f.root, f.heldObserved(), f.now()); set.OK() {
		f.applyKeySet(set)
	}
}

// mergeForkedKeySet combines a verified pre-fork key set with the resolver's
// fork result. The newer feed key wins; the old key is preserved only when
// the resolver stopped before it or has no unique key. Key history and fork
// alternatives are always unioned so no evidence is lost.
func mergeForkedKeySet(old, fork keys.KeySet) keys.KeySet {
	merged := old
	merged.Forked = true
	merged.ForkSequence = fork.ForkSequence
	merged.KeyHistoryStatements = mergeStatementLists(old.KeyHistoryStatements, fork.KeyHistoryStatements)
	merged.Ignored = fork.Ignored
	// Freezes hold on the branch that is kept too.
	if !fork.NamesFeedKey() {
		return merged.WithFreezes(fork.Freezes)
	}
	newer := lastFeedKeySequence(fork) > lastFeedKeySequence(old)
	sameKey := bytes.Equal(lastFeedKey(fork), lastFeedKey(old))
	if newer || (lastFeedKeySequence(fork) == lastFeedKeySequence(old) && sameKey) {
		merged.OperatorKey = fork.OperatorKey
		merged.TrusteeKeys = fork.TrusteeKeys
		merged.FeedKeyHistory = fork.FeedKeyHistory
	}
	return merged.WithFreezes(fork.Freezes)
}

// lastFeedKey returns the last feed key that key history names, frozen or not.
func lastFeedKey(set keys.KeySet) []byte {
	if len(set.FeedKeyHistory) == 0 {
		return nil
	}
	return set.FeedKeyHistory[len(set.FeedKeyHistory)-1].FeedKey
}

// refreshKeys bootstraps from the root item when no root is held, or refreshes
// only key statements when it is. A verified root from the index is enough for
// RefreshKeySet; the rebuildable root-item cache is recovered separately.
func (f *Follower) refreshKeys(ctx context.Context, now time.Time) error {
	staged := newStagedFirstSeen(f)
	held := f.heldObserved()
	var (
		result feed.BootstrapResult
		err    error
	)
	if f.haveRoot {
		result, err = feed.RefreshKeySet(ctx, f.address, f.root, f.dht(), held, staged, now, f.keyTurns, f.keySet)
	} else {
		result, err = feed.Bootstrap(ctx, f.storeAddress, f.dht(), held, staged, now)
	}
	f.keyTurns++
	for _, trustee := range result.FreezeAnswers {
		f.freezeAnswers[string(trustee)] = now
	}
	if err != nil && len(result.KeySet.OperatorKey) != keys.PublicKeySize {
		// The DHT fetch can fail before the resolver runs. The statements
		// already held, and those found before the failure, are still
		// authoritative for this client, so resolve them rather than falling
		// back to an older key set. A resolver result that is already valid
		// (for example a fork with no unique feed key) is kept as it is.
		root := f.root
		if !f.haveRoot && len(result.Root.Bytes()) > 0 && keys.VerifyRootStatement(f.address, result.Root.Bytes()) {
			root = result.Root
		}
		if len(root.Bytes()) > 0 {
			for _, item := range result.StatementItems {
				held = append(held, keys.ObservedStatement{Statement: item.Statement, FirstSeen: now})
			}
			fallback := keys.ResolveKeySet(root, held, now)
			if fallback.OK() {
				result.KeySet = fallback
			}
		}
	}
	// A root and root item remain usable even if a later bootstrap step (for
	// example, no feed key named) fails.
	if len(result.Root.Bytes()) > 0 && keys.VerifyRootStatement(f.address, result.Root.Bytes()) {
		f.root = result.Root
		f.haveRoot = true
	}
	if result.RootItem.Value != nil {
		if _, verifyErr := feed.VerifyRootItem(result.RootItem, f.address); verifyErr == nil {
			f.rootItem = result.RootItem
			f.haveRootItem = true
			f.saveRootItem()
		}
	}
	if result.KeySet.OK() && len(result.KeySet.OperatorKey) == keys.PublicKeySize {
		f.applyKeySet(result.KeySet)
		if f.keySet.NamesFeedKey() && errors.Is(err, feed.ErrNoFeedKeyNamed) {
			err = nil // a fork keeps the feed key from before it, or it is frozen
		}
	}
	if acceptErr := f.acceptStatements(result.StatementItems, nil, now); acceptErr != nil {
		err = errors.Join(err, acceptErr)
	}

	// The root item is a rebuildable locator cache. Recover it best-effort
	// without making its absence block the key refresh above.
	if err == nil && f.haveRoot && !f.haveRootItem {
		if item, found, getErr := feed.GetRootItem(ctx, f.dht(), f.address); getErr == nil && found {
			if root, verifyErr := feed.VerifyRootItem(item, f.address); verifyErr == nil {
				f.root = root
				f.haveRoot = true
				f.rootItem = item
				f.haveRootItem = true
				f.saveRootItem()
			}
		}
	}
	return err
}

// keyCurrentRecord returns the cached record only when it is signed by the
// current feed key and is otherwise acceptable. A record under an old key is
// never used.
func (f *Follower) keyCurrentRecord() *feed.Record {
	if f.record == nil || !f.haveKeySet {
		return nil
	}
	record, err := feed.AcceptRecord(f.record.Item, f.address.RootHash, f.keySet.FeedKey, nil)
	if err != nil {
		return nil
	}
	return &record
}

// usableRecord also requires the record to name the held index. This keeps a
// stale record from a crash between the pointer and record-cache writes from
// being used as current.
func (f *Follower) usableRecord() *feed.Record {
	record := f.keyCurrentRecord()
	if record == nil || !f.hasHeld || record.IndexInfoHash != f.heldInfoHash {
		return nil
	}
	return record
}

func (f *Follower) fetchRecord(ctx context.Context) (feed.Record, bool, error) {
	record, found, err := feed.GetRecordDetailed(ctx, f.dht(), f.address.RootHash, f.keySet.FeedKey, f.keyCurrentRecord())
	if errors.Is(err, feed.ErrSequenceRollback) {
		// Ordinary stale DHT data: keep the verified record and report no
		// newer record rather than failing the whole check.
		return feed.Record{}, false, nil
	}
	if found && err != nil && !errors.Is(err, feed.ErrSequenceConflict) {
		// An item the DHT returned but acceptance rejected is not a
		// usable record. Keep the held record, as the old GetRecord
		// contract did. A same-sequence conflict is the exception: it is
		// evidence the caller must see.
		return feed.Record{}, false, nil
	}
	return record, found, err
}

// downloadAndAdopt fetches, verifies and makes one candidate current. The
// atomic pointer write is the commit point. Every step before it leaves the
// held version current.
func (f *Follower) canSeed() bool {
	_, ok := f.opts.Client.(seedTorrentClient)
	return ok
}

// verifyAndSeed re-hashes every piece and, when the client supports it,
// starts seeding from the verified metadata. ErrHeldIndexDamaged means a piece
// failed its hash; any other error proves nothing about the files.
func (f *Follower) verifyAndSeed(ctx context.Context, infoHash [20]byte, metadata []byte, dir string) error {
	var err error
	if f.canSeed() {
		_, err = f.seedTorrent(ctx, metadata, dir)
	} else {
		err = f.verifyPieces(ctx, infoHash)
	}
	if errors.Is(err, swarm.ErrPieceMismatch) {
		return fmt.Errorf("%w: %w", ErrHeldIndexDamaged, err)
	}
	return err
}

func (f *Follower) verifyPieces(ctx context.Context, infoHash [20]byte) error {
	failed, err := f.opts.Client.Verify(ctx, infoHash)
	if err != nil {
		return err
	}
	if len(failed) != 0 {
		return swarm.ErrPieceMismatch
	}
	return nil
}

func (f *Follower) fetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	f.listen(infoHash)
	fetchCtx, cancel := f.withIndexTimeout(ctx)
	torrent, err := f.opts.Client.FetchMetadata(fetchCtx, infoHash)
	cause := context.Cause(fetchCtx)
	cancel(nil)
	if err != nil && errors.Is(cause, ErrIndexTimeout) {
		return swarm.Torrent{}, ErrIndexTimeout
	}
	return torrent, err
}

func (f *Follower) fetchCandidateMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	if metadata, ok := f.cachedMetadata(infoHashText(infoHash), infoHash); ok {
		return swarm.Torrent{InfoHash: infoHash, Metadata: metadata}, nil
	}
	fetchCtx, cancel := f.withIndexTimeout(ctx)
	torrent, err := f.opts.Client.FetchMetadata(fetchCtx, infoHash)
	cause := context.Cause(fetchCtx)
	cancel(nil)
	if err != nil {
		if errors.Is(cause, ErrIndexTimeout) {
			return swarm.Torrent{}, ErrIndexTimeout
		}
		return swarm.Torrent{}, err
	}
	if err := swarm.VerifyMetadata(torrent.Metadata, infoHash); err != nil {
		return swarm.Torrent{}, fmt.Errorf("%w: %v", ErrCandidateRejected, err)
	}
	return torrent, nil
}

// fetchCandidatePayload downloads one candidate into dir. The index timeout
// starts again each time indexProgressStep new bytes have arrived, so a slow
// link can finish while a stalled download, or one that only trickles, ends.
// upkeep, when not nil, runs at each of those points.
func (f *Follower) fetchCandidatePayload(ctx context.Context, infoHash [20]byte, dir string, upkeep func(context.Context)) error {
	fetchCtx, cancel := context.WithCancelCause(ctx)
	startTimeout := func() func(error) {
		timed, stop := f.withIndexTimeout(ctx)
		context.AfterFunc(timed, func() {
			if errors.Is(context.Cause(timed), ErrIndexTimeout) {
				cancel(ErrIndexTimeout)
			}
		})
		return stop
	}
	stopTimeout := startTimeout()
	// Completed bytes have passed their piece hash, so bad data does not count.
	// Only a new high does, so a piece fetched twice counts once.
	var reached int64
	oversize := false
	var gone error
	err := f.opts.Client.Fetch(fetchCtx, infoHash, dir, nil, func(progress swarm.FetchProgress) {
		// The swarm client refuses to write once the folder has gone. End the
		// download then, rather than waiting for its timeout.
		if err := f.opts.Store.CheckPresent(); err != nil {
			gone = err
			cancel(err)
			return
		}
		if max := f.maxIndexBytes(); max > 0 && progress.BytesTotal > max {
			oversize = true
			cancel(ErrIndexTooLarge)
		}
		if progress.BytesCompleted-reached >= indexProgressStep {
			reached = progress.BytesCompleted
			stopTimeout(nil)
			if upkeep != nil {
				upkeep(ctx)
			}
			stopTimeout = startTimeout()
		}
	})
	cause := context.Cause(fetchCtx)
	cancel(nil)
	stopTimeout(nil)
	switch {
	case gone != nil:
		return gone
	case err == nil && (oversize || errors.Is(cause, ErrIndexTooLarge)):
		return fmt.Errorf("%w: %w", ErrCandidateRejected, ErrIndexTooLarge)
	case err == nil:
		return nil
	case oversize || errors.Is(cause, ErrIndexTooLarge):
		return fmt.Errorf("%w: %w", ErrCandidateRejected, ErrIndexTooLarge)
	case errors.Is(cause, ErrIndexTimeout):
		return ErrIndexTimeout
	case ctx.Err() != nil:
		return ctx.Err()
	case deterministicFetchError(err):
		return fmt.Errorf("%w: %v", ErrCandidateRejected, err)
	default:
		return err
	}
}

func (f *Follower) mergedKeySetFor(candidate keys.KeySet) keys.KeySet {
	if !f.haveKeySet {
		return candidate
	}
	if candidate.Forked && f.keySet.NamesFeedKey() {
		return mergeForkedKeySet(f.keySet, candidate)
	}
	if candidate.NamesFeedKey() && keySetContains(candidate, f.keySet) {
		return candidate
	}
	return f.keySet
}

// reauthorizeVerification applies the key set the follower will actually
// keep to the candidate log, so entry statuses match the resulting keys.
func (f *Follower) reauthorizeVerification(verification *index.DirectoryVerification) error {
	merged := f.mergedKeySetFor(verification.KeySet)
	if err := index.VerifyAuthorization(&verification.Log, merged); err != nil {
		return err
	}
	f.ignoreNewEntries(&verification.Log)
	adoptAuthorization(verification, merged)
	return nil
}

// reauthorizeHeldCopy is reauthorizeVerification for a copy of an index this
// client already holds. It follows the held-log rule of authorizeHeldLog, so
// the copy has the statuses currentHeld reports. Never use it on a new
// candidate: a missing feed-key anchor makes a candidate invalid.
func (f *Follower) reauthorizeHeldCopy(verification *index.DirectoryVerification) error {
	if err := f.shareFreezes(verification); err != nil {
		return err
	}
	merged := f.mergedKeySetFor(verification.KeySet)
	authorizeHeldLog(&verification.Log, merged)
	if verification.Log.Err != nil {
		return verification.Log.Err
	}
	f.ignoreNewEntries(&verification.Log)
	adoptAuthorization(verification, merged)
	return nil
}

// adoptAuthorization copies the statuses in verification.Log to the fields
// that repeat them, and records set as the key set in force.
func adoptAuthorization(verification *index.DirectoryVerification, set keys.KeySet) {
	verification.KeySet = set
	verification.Keys = set
	verification.VerifiedLog = verification.Log
	verification.Entries = append([]index.Entry(nil), verification.Log.Entries...)
	verification.Head = verification.Log.Head
	verification.IgnoredEntries = append([]index.IgnoredEntry(nil), verification.Log.Ignored...)
	var ignored []index.IgnoredItem
	for _, item := range verification.Ignored {
		if item.Kind != "entry" {
			ignored = append(ignored, item)
		}
	}
	for _, entry := range verification.Log.Ignored {
		ignored = append(ignored, index.IgnoredItem{
			Kind:     "entry",
			Reason:   entry.Reason,
			Position: entry.Position,
			Entry:    entry.Entry,
		})
	}
	verification.Ignored = ignored
	verification.AllIgnored = append([]index.IgnoredItem(nil), ignored...)
	verification.EverythingIgnored = append([]index.IgnoredItem(nil), ignored...)
}

// authorizationVersion names everything in set that decides whether an entry
// counts. A term's Statement ID covers its key and its anchor. Statements
// that are not applied yet are left out: they change no entry.
func authorizationVersion(set keys.KeySet) string {
	parts := []string{keys.EncodePublicKey(set.OperatorKey)}
	for _, trustee := range set.TrusteeKeys {
		parts = append(parts, keys.EncodePublicKey(trustee))
	}
	for _, term := range set.FeedKeyHistory {
		parts = append(parts, term.StatementID)
	}
	for _, freeze := range set.Freezes {
		parts = append(parts, freeze.StatementID)
	}
	return strings.Join(parts, ",")
}

// currentHeld returns the held index with its entries authorized under the
// follower's current key set, or nil when none is held. f.held keeps the keys
// the index itself carries, because the fork and baseline checks compare
// them. The result is a copy, so a Result returned earlier does not change.
func (f *Follower) currentHeld() *index.DirectoryVerification {
	if !f.hasHeld || f.held == nil {
		return nil
	}
	if !f.haveKeySet {
		return f.held
	}
	version := authorizationVersion(f.keySet)
	if f.heldCurrent == nil || f.heldCurrentVersion != version {
		current := *f.held
		// Checking every entry's signature is slow for a large log. Do it
		// only when the keys that decide have changed.
		if version != authorizationVersion(f.held.KeySet) {
			authorizeHeldLog(&current.Log, f.keySet)
		}
		f.ignoreNewEntries(&current.Log)
		adoptAuthorization(&current, f.keySet)
		f.heldCurrent = &current
		f.heldCurrentVersion = version
	}
	current := *f.heldCurrent
	current.KeySet = f.keySet
	current.Keys = f.keySet
	return &current
}

// authorizeHeldLog applies set to a held log. The held log may be older than
// a rotation, so its anchor can be an entry this client does not hold yet.
// The feed-key terms before the first anchor that cannot be placed then
// decide: entries already held keep their effect. Any other failure leaves
// the log marked invalid, with no authorized entries.
func authorizeHeldLog(log *index.Log, set keys.KeySet) {
	held := *log
	err := index.VerifyAuthorization(log, set)
	var history *index.KeyHistoryError
	// Term 1 is anchored at the root, so a failure there is never a log that
	// is merely behind.
	if errors.As(err, &history) && history.Term > 1 {
		set.FeedKeyHistory = set.FeedKeyHistory[:history.Term-1]
		*log = held
		_ = index.VerifyAuthorization(log, set)
	}
}

func (f *Follower) verifyCandidateDirectory(dir string, metadata []byte, now time.Time, repair bool, extend bool) (index.DirectoryVerification, error) {
	// Prove the directory has exactly the files the metadata names before
	// parsing them. A missing local file after a successful fetch is a
	// transient filesystem problem; a layout file absent from the metadata
	// is a deterministic candidate error in the next step.
	if err := verifyIndexFileSet(dir, metadata); err != nil {
		return index.DirectoryVerification{}, err
	}
	verification, err := f.verifyDirectory(dir, now, extend)
	if err != nil {
		return index.DirectoryVerification{}, candidateVerificationError(err)
	}
	if len(verification.IgnoredFiles) > 0 {
		return index.DirectoryVerification{}, candidateVerificationError(fmt.Errorf("index contains files outside the layout: %s", strings.Join(verification.IgnoredFiles, ", ")))
	}
	if err := f.shareFreezes(&verification); err != nil {
		return index.DirectoryVerification{}, err
	}
	if err := f.checkCandidateKeysMode(&verification, repair); err != nil {
		return index.DirectoryVerification{}, candidateVerificationError(err)
	}
	if repair {
		// This is the version the pointer already names, so it becomes the
		// held index just as an undamaged copy would when loaded: with the
		// keys it carries. currentHeld applies the follower's own key set. Only the
		// freezes are in both by now, so the statuses must follow them here.
		if len(verification.KeySet.Freezes) > 0 {
			authorizeHeldLog(&verification.Log, verification.KeySet)
			if verification.Log.Err != nil {
				return index.DirectoryVerification{}, candidateVerificationError(verification.Log.Err)
			}
			f.ignoreNewEntries(&verification.Log)
			adoptAuthorization(&verification, verification.KeySet)
		}
		return verification, nil
	}
	if err := f.reauthorizeVerification(&verification); err != nil {
		return index.DirectoryVerification{}, candidateVerificationError(err)
	}
	return verification, nil
}

// downloadAndAdopt fetches, verifies and makes one candidate current. The
// atomic pointer write is the commit point. Every step before it leaves the
// held version current.
func (f *Follower) downloadAndAdopt(ctx context.Context, infoHash [20]byte, now time.Time) (bool, error) {
	infoHashHex := infoHashText(infoHash)
	if f.hasHeld && infoHash == f.heldInfoHash {
		return false, nil
	}
	f.listen(infoHash)

	// Fetch the metadata first. It is needed both to bound the download and
	// to copy only files the candidate actually names, so old segment or
	// padding files cannot leak into the candidate directory.
	torrent, err := f.fetchCandidateMetadata(ctx, infoHash)
	if err != nil {
		return false, err
	}
	if err := checkIndexSize(torrent.Metadata, f.maxIndexBytes()); err != nil {
		return false, fmt.Errorf("%w: %w", ErrCandidateRejected, err)
	}
	if err := validateIndexMetadataFiles(torrent.Metadata, f.address.RootStatementID()); err != nil {
		return false, fmt.Errorf("%w: %v", ErrCandidateRejected, err)
	}

	// A pointer-named version that failed to load is repaired in scratch.
	// The old directory is not deleted until a verified replacement is ready.
	repair := f.pointerUnverified && f.pointerHash == infoHashHex && !f.hasHeld
	var dir string
	if repair {
		dir, err = f.opts.Store.IndexScratchDir(f.storeAddress, infoHashHex)
		if err == nil {
			_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
			err = f.opts.Store.MakeDir(dir)
		}
		if err == nil {
			if finalDir, pathErr := f.opts.Store.IndexVersionDir(f.storeAddress, infoHashHex); pathErr == nil {
				_ = f.release(infoHash, finalDir)
				_ = copyMatchingIndexFiles(finalDir, dir, torrent.Metadata)
			}
		}
	} else {
		dir, err = f.opts.Store.IndexVersionDir(f.storeAddress, infoHashHex)
		if err == nil && f.hasHeld && samePath(dir, f.heldDir) {
			err = ErrNoVerifiedIndex
		}
		if err == nil {
			_ = f.removeFrom(infoHash, dir)
			err = f.opts.Store.RemoveIndexVersion(f.storeAddress, infoHashHex)
		}
		if err == nil {
			err = f.opts.Store.MakeDir(dir)
		}
		if err == nil && f.hasHeld && f.heldDir != "" {
			err = copyMatchingIndexFiles(f.heldDir, dir, torrent.Metadata)
		}
		if err == nil && !f.hasHeld {
			f.copyAdoptedSegments(dir, torrent.Metadata, now)
		}
	}
	if err != nil {
		if repair {
			_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
		} else {
			_ = f.opts.Store.RemoveIndexVersion(f.storeAddress, infoHashHex)
		}
		if errors.Is(err, errUnsafeIndexMetadata) {
			return false, fmt.Errorf("%w: %v", ErrCandidateRejected, err)
		}
		return false, err
	}
	cleanup := func() {
		if repair {
			_ = f.removeFrom(infoHash, dir)
			_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
			return
		}
		f.removeCandidate(infoHash, dir)
	}
	prepareAgain := func() error {
		if repair {
			_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
		} else {
			_ = f.opts.Store.RemoveIndexVersion(f.storeAddress, infoHashHex)
		}
		return f.opts.Store.MakeDir(dir)
	}

	// A slow download can outlast the two hours a DHT node keeps an item, so
	// re-put due items as it goes. Failed puts stay due, so this runs no more
	// often than checks do.
	var lastUpkeep time.Time
	upkeep := func(ctx context.Context) {
		if since := f.now().Sub(lastUpkeep); since < 0 || since >= f.opts.CheckInterval {
			lastUpkeep = f.now()
			f.republish(ctx)
		}
	}
	if err := f.fetchCandidatePayload(ctx, infoHash, dir, upkeep); err != nil {
		cleanup()
		return false, err
	}
	// Verify pieces before parsing the candidate. A held file with the same
	// name and length but different bytes must not reach directory
	// verification or be offered to peers. A mismatch sends us through one
	// clean retry before any candidate can be remembered as rejected.
	if err := f.verifyPieces(ctx, infoHash); err != nil {
		cleanup()
		if err := prepareAgain(); err != nil {
			return false, err
		}
		if err := f.fetchCandidatePayload(ctx, infoHash, dir, upkeep); err != nil {
			cleanup()
			return false, err
		}
		if err := f.verifyPieces(ctx, infoHash); err != nil {
			cleanup()
			if errors.Is(err, swarm.ErrPieceMismatch) {
				return false, fmt.Errorf("%w: %v", ErrCandidateRejected, err)
			}
			return false, err
		}
	}
	// The download can take hours. Its entries and key statements are first
	// seen now, so no wait that runs from that time may start earlier.
	now = f.now()
	verification, err := f.verifyCandidateDirectory(dir, torrent.Metadata, now, repair, f.hasHeld)
	if err != nil {
		cleanup()
		return false, err
	}
	if !repair {
		if _, err := f.seedTorrent(ctx, torrent.Metadata, dir); err != nil {
			cleanup()
			return false, err
		}
	}

	if repair {
		// A client that cannot seed from verified metadata must not move
		// the replacement into the pointer's directory and then fail.
		if !f.canSeed() {
			cleanup()
			return false, errors.New("follow: swarm client cannot seed an index from metadata")
		}
		// The replacement is verified. Move it over the pointer-named
		// directory, then seed from the final location. A seed failure does
		// not delete the verified replacement.
		_ = f.release(infoHash, dir)
		if err := f.opts.Store.ReplaceIndexVersion(f.storeAddress, infoHashHex); err != nil {
			cleanup()
			return false, err
		}
		finalDir, err := f.opts.Store.IndexVersionDir(f.storeAddress, infoHashHex)
		if err != nil {
			return false, err
		}
		if err := f.opts.Store.SaveIndexVersionTorrent(f.storeAddress, infoHashHex, torrent.Metadata); err != nil {
			return false, err
		}
		if err := f.recordCandidateFirstSeen(&verification, now); err != nil {
			return false, err
		}
		f.setHeld(&verification, finalDir, infoHashHex)
		_ = f.opts.Store.CleanupIndexVersion(f.storeAddress, infoHashHex)
		f.seeded = false
		if _, err := f.seedTorrent(ctx, torrent.Metadata, finalDir); err != nil {
			return false, err
		}
		f.seeded = true
		f.seededHash = infoHash
		_ = f.opts.Store.SaveIndexTorrent(f.storeAddress, torrent.Metadata)
		_ = f.opts.Store.WriteCurrentIndex(f.storeAddress, infoHashHex)
		f.loaded = true
		return true, nil
	}

	if err := f.opts.Store.SaveIndexVersionTorrent(f.storeAddress, infoHashHex, torrent.Metadata); err != nil {
		cleanup()
		return false, err
	}
	if err := f.recordCandidateFirstSeen(&verification, now); err != nil {
		cleanup()
		return false, err
	}

	oldInfoHash, hadOld := f.heldInfoHash, f.hasHeld
	oldDir := f.heldDir
	if err := f.opts.Store.WriteCurrentIndex(f.storeAddress, infoHashHex); err != nil {
		current, found, readErr := f.opts.Store.ReadCurrentIndex(f.storeAddress)
		if readErr == nil && found && current == infoHashHex {
			// The rename happened before the directory flush failed. The
			// pointer names the verified candidate, so finish the adoption
			// instead of deleting the version it names.
			f.setHeld(&verification, dir, infoHashHex)
			_ = f.opts.Store.CleanupIndexVersion(f.storeAddress, infoHashHex)
			f.seeded = true
			f.seededHash = infoHash
			_ = f.opts.Store.SaveIndexTorrent(f.storeAddress, torrent.Metadata)
			if hadOld && oldInfoHash != infoHash {
				f.retire(oldInfoHash, oldDir)
			}
			return true, nil
		}
		if readErr == nil {
			cleanup()
		}
		return false, err
	}
	f.setHeld(&verification, dir, infoHashHex)
	_ = f.opts.Store.CleanupIndexVersion(f.storeAddress, infoHashHex)
	f.seeded = true
	f.seededHash = infoHash
	_ = f.opts.Store.SaveIndexTorrent(f.storeAddress, torrent.Metadata)

	if hadOld && oldInfoHash != infoHash {
		f.retire(oldInfoHash, oldDir)
	}
	return true, nil
}

func keySetHistory(set keys.KeySet) []keys.Statement {
	if len(set.KeyHistoryStatements) > 0 {
		return set.KeyHistoryStatements
	}
	// A caller may have built a KeySet itself. Keep the comparison useful for
	// that case by falling back to the feed-key terms.
	statements := make([]keys.Statement, 0, len(set.FeedKeyHistory))
	for _, term := range set.FeedKeyHistory {
		statements = append(statements, term.Statement)
	}
	return statements
}

func statementIDSet(statements []keys.Statement) map[string]bool {
	set := make(map[string]bool, len(statements))
	for _, statement := range statements {
		if id := statement.StatementID(); id != "" {
			set[id] = true
		}
	}
	return set
}

// keySetContains reports whether every key-history statement in subset is
// present in superset. Key history is append-only, so a candidate must not
// drop a statement the follower has already verified, unless a freeze cut it.
func keySetContains(superset, subset keys.KeySet) bool {
	have := statementIDSet(keySetHistory(superset))
	for _, statement := range keySetHistory(subset) {
		if id := statement.StatementID(); id != "" && !have[id] && !superset.Cuts(statement) {
			return false
		}
	}
	return true
}

func authorizedStatementIDs(set keys.KeySet) map[string]bool {
	ids := make(map[string]bool, len(set.KeyHistoryStatements)+len(set.Ignored))
	for _, statement := range set.KeyHistoryStatements {
		ids[statement.StatementID()] = true
	}
	for _, ignored := range set.Ignored {
		if ignored.Authorized {
			ids[ignored.Statement.StatementID()] = true
		}
	}
	return ids
}

// checkCandidateKeys ties a candidate index to the complete key history the
// follower resolved from the root, DHT and its own cache. An index with no
// feed key, a truncated key history, a missing fork alternative, or a new
// fork cannot replace the held state.
func (f *Follower) checkCandidateKeys(verification *index.DirectoryVerification) error {
	return f.checkCandidateKeysMode(verification, false)
}

func (f *Follower) checkCandidateKeysMode(verification *index.DirectoryVerification, repair bool) error {
	if verification == nil || !verification.KeySet.OK() {
		return errors.New("candidate key history is invalid")
	}
	candidate := verification.KeySet
	if !candidate.NamesFeedKey() {
		return errors.New("candidate key history names no feed key")
	}
	if !repair && !candidate.HasFeedKey() {
		return errors.New("candidate's current feed key is frozen")
	}
	if !f.haveKeySet || !f.keySet.NamesFeedKey() {
		return nil
	}
	if repair {
		// The record names exactly the pointer's info hash, so the bytes are
		// the version this follower already chose. The key cache may have
		// advanced past it, so either a prefix or an extension is acceptable.
		if !keySetContains(f.keySet, candidate) && !keySetContains(candidate, f.keySet) {
			return errors.New("candidate key history diverges from the verified key history")
		}
		return nil
	}
	if f.keySet.Forked {
		// A follower that has preserved a fork has no unique resolver key
		// for a candidate to confirm. The candidate must carry the fork, every
		// fork alternative must be authorized in its own resolution, and any
		// later statement must still be present in its files. A candidate
		// may be adopted with the preserved pre-fork key even though the
		// resolver cannot choose one from the fork itself.
		if !candidate.Forked || candidate.ForkSequence != f.keySet.ForkSequence {
			return errors.New("candidate settles a key-history fork")
		}
		candidateAuthorized := authorizedStatementIDs(candidate)
		for _, statement := range f.keySet.KeyHistoryStatements {
			if f.keySet.Cuts(statement) {
				continue
			}
			if statement.Sequence <= f.keySet.ForkSequence {
				if !hasStatementID(candidate.KeyHistoryStatements, statement.StatementID()) {
					return errors.New("candidate key history diverges at the fork")
				}
				continue
			}
			if !candidateAuthorized[statement.StatementID()] {
				return errors.New("candidate key history omits a verified key statement")
			}
		}
		if f.keySet.NamesFeedKey() {
			terms := f.keySet.FeedKeyHistory
			if len(terms) > 0 && !candidateAuthorized[terms[0].StatementID] {
				return errors.New("candidate does not carry the preserved feed key")
			}
		}
		return nil
	}
	if !keySetContains(candidate, f.keySet) {
		return errors.New("candidate key history omits a verified key statement")
	}
	if candidate.Forked {
		return errors.New("candidate introduces a key-history fork")
	}
	return nil
}

// deterministicFetchError separates a candidate that can never be valid
// from a network, peer or local-filesystem failure that may succeed later.
func deterministicFetchError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, swarm.ErrNoPeer) || errors.Is(err, swarm.ErrTorrentNotFound) {
		return false
	}
	if errors.Is(err, swarm.ErrUnsafePath) || errors.Is(err, swarm.ErrValueTooBig) {
		return true
	}
	message := err.Error()
	if strings.HasPrefix(message, "swarm: torrent is not a BitTorrent") ||
		strings.HasPrefix(message, "swarm: torrent has no info dictionary") ||
		strings.HasPrefix(message, "swarm: torrent has no piece length") ||
		strings.HasPrefix(message, "swarm: torrent has a truncated piece hash list") ||
		strings.HasPrefix(message, "swarm: torrent has ") && strings.Contains(message, "piece hashes") ||
		strings.HasPrefix(message, "swarm: file ") && strings.Contains(message, "is not in the torrent") {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return false
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return false
	}
	// Unknown errors are retried. A candidate is remembered only when the
	// failure is known to come from the candidate's own bytes.
	return false
}

// candidateVerificationError keeps deterministic candidate failures in
// ErrCandidateRejected so they are not downloaded again. A missing file is
// deterministic: the candidate's metadata and bytes decide that. Permission
// and I/O errors are local and may be transient.
func candidateVerificationError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, fs.ErrPermission) {
		return err
	}
	// A missing file is part of the candidate's bytes and is deterministic.
	// Any other *os.PathError (I/O, permissions, device state) is local and
	// may be transient.
	if !errors.Is(err, fs.ErrNotExist) {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return err
		}
	}
	return fmt.Errorf("%w: %v", ErrCandidateRejected, err)
}

// checkEmptyDestination reports whether dir already exists. It refuses a
// symbolic link, a non-directory and a non-empty directory, but does not
// create anything: one-shot must not touch the caller's path until the
// candidate has verified.
func checkEmptyDestination(dir string) (existed bool, err error) {
	if dir == "" {
		return false, errors.New("follow: one-shot destination is empty")
	}
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("follow: one-shot destination %s is a symbolic link", dir)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("follow: one-shot destination %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	if len(entries) != 0 {
		return false, fmt.Errorf("follow: one-shot destination %s is not empty", dir)
	}
	return true, nil
}

func resolvedDestination(path string) string {
	absolute, err := filepath.Abs(path)
	if err == nil {
		path = absolute
	}
	// Resolve the deepest existing ancestor, then append the missing
	// components. Resolving only the direct parent misses a symlink above a
	// not-yet-created directory.
	current := filepath.Clean(path)
	var missing []string
	for {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return filepath.Clean(path)
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func hasSymlinkComponent(path string) bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return true
	}
	absolute = filepath.Clean(absolute)
	var parts []string
	current := absolute
	for {
		parts = append([]string{filepath.Base(current)}, parts...)
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	current = filepath.Dir(current)
	for _, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return true
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

func hasDanglingSymlinkComponent(path string) bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return true
	}
	absolute = filepath.Clean(absolute)
	var parts []string
	current := absolute
	for {
		parts = append([]string{filepath.Base(current)}, parts...)
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	current = filepath.Dir(current)
	for _, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return true
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, err := os.Readlink(current)
		if err != nil {
			return true
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(current), target)
		}
		if _, err := os.Stat(target); err != nil {
			return true
		}
	}
	return false
}

func hasSymlinkRedirect(path string) bool {
	if runtime.GOOS == "windows" {
		// Windows reports reparse points as symlinks. Do not compare
		// resolved strings: case and 8.3 short names are ordinary aliases.
		return hasSymlinkComponent(path)
	}
	if hasDanglingSymlinkComponent(path) {
		return true
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return true
	}
	absolute = filepath.Clean(absolute)
	resolved := resolvedDestination(absolute)
	if resolved == absolute {
		return false
	}
	// macOS exposes /var, /tmp and /etc through /private aliases. Those
	// aliases are part of the system path, not a caller-supplied redirect.
	if runtime.GOOS == "darwin" && resolved == "/private"+absolute {
		return false
	}
	return true
}

func pathInsideSameFile(parent, child string) bool {
	if pathInside(parent, child) {
		return true
	}
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return false
	}
	current := child
	for {
		info, err := os.Stat(current)
		if err == nil && os.SameFile(parentInfo, info) {
			return true
		}
		next := filepath.Dir(current)
		if next == current {
			return false
		}
		current = next
	}
}

func (f *Follower) rejectIndexDestination(dir string) error {
	indexDir, err := f.opts.Store.IndexDir(f.storeAddress)
	if err != nil {
		return err
	}
	resolvedIndex := indexDir
	if resolved, err := filepath.EvalSymlinks(indexDir); err == nil {
		resolvedIndex = resolved
	}
	resolved := resolvedDestination(dir)
	if pathInside(resolvedIndex, resolved) || pathInsideSameFile(resolvedIndex, resolved) ||
		pathInside(resolved, resolvedIndex) || pathInsideSameFile(resolved, resolvedIndex) {
		return errors.New("follow: one-shot destination is inside the feed index area")
	}
	return nil
}

// copyTreeExclusive copies the regular files under from into to, which must
// have been empty. It never replaces an existing file. The returned paths are
// exactly what this call created, so a failure can clean up its own writes.
func copyTreeExclusive(from, to string) (created []string, err error) {
	if hasSymlinkRedirect(to) {
		return nil, errors.New("follow: one-shot destination path contains a symbolic link")
	}
	resolvedFrom := from
	if resolved, err := filepath.EvalSymlinks(from); err == nil {
		resolvedFrom = resolved
	}
	resolvedTo := resolvedDestination(to)
	if samePath(resolvedFrom, resolvedTo) || pathInside(resolvedFrom, resolvedTo) || pathInsideSameFile(resolvedFrom, resolvedTo) {
		return nil, errors.New("follow: one-shot destination is inside the source index")
	}
	cleanup := func() {
		sort.Slice(created, func(i, j int) bool { return len(created[i]) > len(created[j]) })
		for _, path := range created {
			_ = os.Remove(path)
		}
	}
	err = filepath.WalkDir(from, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(to, relative)
		if entry.IsDir() {
			if _, err := os.Lstat(destination); errors.Is(err, fs.ErrNotExist) {
				if err := os.MkdirAll(destination, 0o700); err != nil {
					return err
				}
				created = append(created, destination)
			} else if err != nil {
				return err
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("follow: one-shot source %s is not a regular file", path)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			_ = in.Close()
			return err
		}
		// Track the file as soon as it exists so a short copy or a close
		// error removes it too.
		created = append(created, destination)
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		_ = in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		return nil
	})
	if err != nil {
		cleanup()
		return nil, err
	}
	return created, nil
}

func pathInside(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// OneShot fetches and verifies the index named by the current DHT record. With
// a destination directory it returns the verified log without changing the
// current pointer or leaving the index seeding. Without a directory it is one
// ordinary CheckOnce: it adopts and seeds the verified index, then returns,
// leaving no loop behind.
func (f *Follower) OneShot(ctx context.Context, dir ...string) (Result, error) {
	switch len(dir) {
	case 0:
		return f.CheckOnce(ctx)
	case 1:
		return f.fetchOneShot(ctx, dir[0])
	default:
		return Result{}, errors.New("follow: one destination directory at most")
	}
}

// copyHeldOneShot copies the already verified held index to the caller's
// destination. It does not fetch or open the torrent in a second directory,
// so an existing follower can serve retrieve/rebuild/survey immediately.
func (f *Follower) metadataForInfoHash(ctx context.Context, infoHash [20]byte) ([]byte, error) {
	if metadata, ok := f.cachedMetadata(infoHashText(infoHash), infoHash); ok {
		return metadata, nil
	}
	torrent, err := f.fetchMetadata(ctx, infoHash)
	if err != nil {
		return nil, err
	}
	if err := swarm.VerifyMetadata(torrent.Metadata, infoHash); err != nil {
		return nil, err
	}
	return torrent.Metadata, nil
}

func (f *Follower) noteHeldVerificationFailure(sourceDir string) {
	if f.hasHeld && f.heldDir != "" && samePath(sourceDir, f.heldDir) {
		f.invalidateHeld()
	}
}

// copyVerifiedOneShot verifies every piece of an already verified index and
// copies it to the caller's destination without leaving it seeding.
func (f *Follower) copyVerifiedOneShot(ctx context.Context, dir string, destinationExisted bool, now time.Time, result Result, sourceDir string, infoHash [20]byte, metadata []byte) (Result, error) {
	if err := verifyIndexFileSet(sourceDir, metadata); err != nil {
		return result, candidateVerificationError(err)
	}
	wasSeeded := f.hasHeld && f.seeded && f.heldInfoHash == infoHash
	if f.canSeed() {
		if _, err := f.seedTorrent(ctx, metadata, sourceDir); err != nil {
			if errors.Is(err, swarm.ErrPieceMismatch) {
				f.noteHeldVerificationFailure(sourceDir)
			}
			return result, err
		}
		if !wasSeeded {
			defer func() { _ = f.release(infoHash, sourceDir) }()
		}
	} else {
		failed, err := f.opts.Client.Verify(ctx, infoHash)
		if err != nil {
			return result, err
		}
		if len(failed) != 0 {
			f.noteHeldVerificationFailure(sourceDir)
			return result, swarm.ErrPieceMismatch
		}
	}
	created, err := copyTreeExclusive(sourceDir, dir)
	if err != nil {
		return result, err
	}
	destinationVerification, err := f.verifyDirectory(dir, now, false)
	if err == nil {
		err = verifyIndexFileSet(dir, metadata)
	}
	if err == nil {
		err = f.reauthorizeHeldCopy(&destinationVerification)
	}
	if err != nil {
		cleanupCreated(created, destinationExisted)
		return result, candidateVerificationError(err)
	}
	if err := f.recordCandidateFirstSeen(&destinationVerification, now); err != nil {
		cleanupCreated(created, destinationExisted)
		return result, err
	}
	result.IndexInfoHash = infoHash
	result.Verification = &destinationVerification
	result.KeySet = destinationVerification.KeySet
	result.Log = destinationVerification.Log
	result.IndexDir = dir
	return result, nil
}

// copyHeldRecordOneShot copies the running follower's verified held index
// without opening the same torrent in a second directory. Only files the
// metadata names are copied, so a stray file in the held directory does not
// block retrieve, rebuild or survey.
func (f *Follower) copyHeldRecordOneShot(ctx context.Context, dir string, destinationExisted bool, now time.Time, result Result) (Result, error) {
	if f.keySet.Forked {
		heldAuthorized := authorizedStatementIDs(f.held.KeySet)
		for _, statement := range f.keySet.KeyHistoryStatements {
			if !heldAuthorized[statement.StatementID()] && !f.keySet.Cuts(statement) {
				return result, errors.New("follow: held index does not carry the known key-history fork")
			}
		}
	}
	metadata, err := f.metadataForInfoHash(ctx, f.heldInfoHash)
	if err != nil {
		return result, err
	}
	wasSeeded := f.hasHeld && f.seeded
	if err := f.verifyAndSeed(ctx, f.heldInfoHash, metadata, f.heldDir); err != nil {
		if errors.Is(err, swarm.ErrPieceMismatch) {
			f.noteHeldVerificationFailure(f.heldDir)
		}
		return result, err
	}
	if !wasSeeded && f.canSeed() {
		defer func() { _ = f.release(f.heldInfoHash, f.heldDir) }()
	}
	infoHashHex := infoHashText(f.heldInfoHash)
	staging, err := f.opts.Store.IndexScratchDir(f.storeAddress, infoHashHex)
	if err != nil {
		return result, err
	}
	_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
	if err := f.opts.Store.MakeDir(staging); err != nil {
		return result, err
	}
	cleanup := func() { _ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex) }
	if err := copyMatchingIndexFiles(f.heldDir, staging, metadata); err != nil {
		cleanup()
		return result, err
	}
	if err := verifyIndexFileSet(staging, metadata); err != nil {
		cleanup()
		return result, candidateVerificationError(err)
	}
	if _, err := checkEmptyDestination(dir); err != nil {
		cleanup()
		return result, err
	}
	created, err := copyTreeExclusive(staging, dir)
	cleanup()
	if err != nil {
		return result, err
	}
	destinationVerification, err := f.verifyDirectory(dir, now, false)
	if err == nil {
		err = verifyIndexFileSet(dir, metadata)
	}
	if err == nil {
		err = f.reauthorizeHeldCopy(&destinationVerification)
	}
	if err != nil {
		cleanupCreated(created, destinationExisted)
		return result, candidateVerificationError(err)
	}
	if err := f.recordCandidateFirstSeen(&destinationVerification, now); err != nil {
		cleanupCreated(created, destinationExisted)
		return result, err
	}
	result.IndexInfoHash = f.heldInfoHash
	result.Verification = &destinationVerification
	result.KeySet = destinationVerification.KeySet
	result.Log = destinationVerification.Log
	result.IndexDir = dir
	return result, nil
}

func (f *Follower) copyBaselineOneShot(ctx context.Context, dir string, destinationExisted bool, now time.Time, result Result) (Result, error) {
	if f.oneShotBaseline == nil {
		return result, ErrNoVerifiedIndex
	}
	if f.hasHeld && f.held != nil {
		if err := index.CheckAppendOnly(f.held.Log, f.oneShotBaseline.Log); err != nil {
			return result, candidateVerificationError(err)
		}
	}
	if f.keySet.Forked {
		baselineAuthorized := authorizedStatementIDs(f.oneShotBaseline.KeySet)
		for _, statement := range f.keySet.KeyHistoryStatements {
			if !baselineAuthorized[statement.StatementID()] && !f.keySet.Cuts(statement) {
				return result, errors.New("follow: baseline does not carry the known key-history fork")
			}
		}
	}
	sourceDir, err := f.opts.Store.IndexVersionDir(f.storeAddress, infoHashText(f.oneShotBaselineHash))
	if err != nil {
		return result, err
	}
	metadata := f.oneShotBaselineMetadata
	if len(metadata) == 0 {
		metadata, err = f.metadataForInfoHash(ctx, f.oneShotBaselineHash)
		if err != nil {
			return result, err
		}
	}
	return f.copyVerifiedOneShot(ctx, dir, destinationExisted, now, result, sourceDir, f.oneShotBaselineHash, metadata)
}

func (f *Follower) fetchOneShot(ctx context.Context, dir string) (Result, error) {
	f.mu.Lock()
	result, err := f.fetchOneShotLocked(ctx, dir)
	f.mu.Unlock()
	f.flushEvents()
	return result, err
}

func (f *Follower) rememberRejection(infoHash [20]byte, err error) {
	if err == nil || !errors.Is(err, ErrCandidateRejected) {
		return
	}
	if len(f.rejected) >= 64 {
		// Bound memory against a publisher that mints a fresh bad index
		// every check. The common case, a stable bad record, stays
		// remembered until key history changes.
		f.rejected = make(map[[20]byte]error)
	}
	f.rejected[infoHash] = err
}

func (f *Follower) oneShotError(result Result, infoHash [20]byte, err error) (Result, error) {
	if err != nil && errors.Is(err, ErrCandidateRejected) {
		result.Rejected = true
		result.Reason = err
		f.rememberRejection(infoHash, err)
	}
	return result, err
}

func (f *Follower) verifyStagingPieces(ctx context.Context, infoHash [20]byte, metadata []byte, dir string) error {
	return f.verifyPieces(ctx, infoHash)
}

func (f *Follower) fetchOneShotLocked(ctx context.Context, dir string) (Result, error) {
	if dir == "" {
		return Result{}, errors.New("follow: one-shot destination is empty")
	}
	dir = filepath.Clean(dir)
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = filepath.Clean(absolute)
	}
	if hasSymlinkRedirect(dir) {
		return Result{}, errors.New("follow: one-shot destination path contains a symbolic link")
	}
	now := f.now()
	destinationExisted, err := checkEmptyDestination(dir)
	if err != nil {
		return Result{}, err
	}
	if err := f.rejectIndexDestination(dir); err != nil {
		return Result{}, err
	}
	f.loadCaches(now)
	f.loadVerifiedRoot(ctx, now)
	defer func() {
		f.oneShotBaseline = nil
		f.oneShotAnchor = nil
		f.oneShotBaselineMetadata = nil
	}()
	result := Result{Address: f.address, RootID: f.address.RootStatementID(), RootStatementID: f.address.RootStatementID(), FeedID: f.address.RootStatementID(), Now: now, IndexDir: dir}
	if f.oneShotPointerUnverified {
		return result, ErrUnverifiedIndex
	}
	hadVerifiedState := f.hasHeld || f.oneShotAnchor != nil

	refreshErr := f.refreshKeys(ctx, now)
	refreshOK := refreshErr == nil && f.haveKeySet && f.keySet.NamesFeedKey()
	baseline := f.oneShotBaseline
	anchor := f.oneShotAnchor
	if baseline == nil && anchor != nil {
		f.root = anchor.Root
		f.haveRoot = true
		if !f.haveKeySet || !f.keySet.NamesFeedKey() {
			f.keySet = anchor.KeySet
			f.haveKeySet = true
		}
	}
	baselineUsable := false
	if baseline != nil {
		f.root = baseline.Root
		f.haveRoot = true
		if !refreshOK {
			switch {
			case f.haveKeySet && f.keySet.Forked:
				// The refresh found a real fork. Do not replace that
				// fail-closed state with an older, unforked baseline; a
				// candidate could then settle the fork.
				baselineUsable = false
			case f.haveKeySet && f.keySet.NamesFeedKey():
				// Keep a usable key set even when the refresh failed. The
				// baseline is only a data answer when it carries the same
				// key history; otherwise it would roll back a rotation.
				baselineUsable = keySetContains(f.keySet, baseline.KeySet) && keySetContains(baseline.KeySet, f.keySet)
			default:
				// A verified pointer is a complete offline answer. A
				// refresh failure must not hide it from retrieve, rebuild
				// or survey.
				f.keySet = baseline.KeySet
				f.haveKeySet = true
				baselineUsable = true
			}
		}
	} else if refreshErr != nil && !(f.hasHeld && f.haveKeySet && f.keySet.NamesFeedKey()) {
		return result, refreshErr
	}
	result.Root = f.root
	result.KeySet = f.keySet
	if f.keySet.Forked && !hadVerifiedState {
		return result, ErrForkedKeyHistory
	}
	if !f.haveKeySet || !f.keySet.NamesFeedKey() {
		return result, feed.ErrNoFeedKeyNamed
	}
	if !f.keySet.HasFeedKey() {
		// No record can name a newer index than the one held.
		switch {
		case baseline != nil:
			return f.copyBaselineOneShot(ctx, dir, destinationExisted, now, result)
		case f.hasHeld && f.held != nil:
			return f.copyHeldRecordOneShot(ctx, dir, destinationExisted, now, result)
		}
		return result, feed.ErrFeedKeyFrozen
	}

	baselineMatchesKeys := baseline != nil && keySetContains(f.keySet, baseline.KeySet) && keySetContains(baseline.KeySet, f.keySet)
	record, found, recordErr := f.fetchRecord(ctx)
	if baselineUsable {
		switch {
		case recordErr != nil && found:
			// The DHT answered, but its item failed acceptance. A conflict
			// is evidence, not an outage; do not hide it behind the cache.
			return result, recordErr
		case recordErr != nil, !found:
			return f.copyBaselineOneShot(ctx, dir, destinationExisted, now, result)
		case record.IndexInfoHash == f.oneShotBaselineHash:
			return f.copyBaselineOneShot(ctx, dir, destinationExisted, now, result)
		}
	} else if baseline != nil && recordErr == nil && found && record.IndexInfoHash == f.oneShotBaselineHash && baselineMatchesKeys {
		return f.copyBaselineOneShot(ctx, dir, destinationExisted, now, result)
	} else if baseline != nil && recordErr != nil && !found && baselineMatchesKeys {
		return f.copyBaselineOneShot(ctx, dir, destinationExisted, now, result)
	} else if baseline != nil && recordErr == nil && !found && baselineMatchesKeys {
		return f.copyBaselineOneShot(ctx, dir, destinationExisted, now, result)
	} else if baseline != nil {
		// Refresh produced a newer key set, or the baseline key history is
		// not the one in use. The old baseline may still be the append-only
		// ancestor, but it is not a substitute for a record that cannot be
		// fetched under the new key.
		if recordErr != nil {
			return result, recordErr
		}
		if !found {
			return result, ErrNoRecord
		}
	} else {
		if recordErr != nil && found {
			return result, recordErr
		}
		if recordErr != nil {
			if f.hasHeld && f.held != nil {
				return f.copyHeldRecordOneShot(ctx, dir, destinationExisted, now, result)
			}
			return result, recordErr
		}
		if !found {
			if f.hasHeld && f.held != nil {
				return f.copyHeldRecordOneShot(ctx, dir, destinationExisted, now, result)
			}
			cached := f.keyCurrentRecord()
			if cached == nil {
				return result, ErrNoRecord
			}
			record = *cached
		}
	}
	result.Record = &record

	if f.hasHeld && f.held != nil && record.IndexInfoHash == f.heldInfoHash {
		return f.copyHeldRecordOneShot(ctx, dir, destinationExisted, now, result)
	}
	if f.hasHeld && f.heldDir != "" && samePath(dir, f.heldDir) {
		if record.IndexInfoHash != f.heldInfoHash {
			return result, errors.New("follow: one-shot destination is the held index directory")
		}
		return f.fillResult(result), nil
	}
	if reason, rejected := f.rejected[record.IndexInfoHash]; rejected {
		result.Rejected = true
		result.Reason = reason
		return result, reason
	}

	// Fetch and verify in a confined staging directory. The caller's
	// destination is not created or written until every check has passed.
	infoHashHex := infoHashText(record.IndexInfoHash)
	torrent, err := f.fetchCandidateMetadata(ctx, record.IndexInfoHash)
	if err != nil {
		return f.oneShotError(result, record.IndexInfoHash, err)
	}
	if err := checkIndexSize(torrent.Metadata, f.maxIndexBytes()); err != nil {
		return f.oneShotError(result, record.IndexInfoHash, fmt.Errorf("%w: %w", ErrCandidateRejected, err))
	}
	if err := validateIndexMetadataFiles(torrent.Metadata, f.address.RootStatementID()); err != nil {
		return f.oneShotError(result, record.IndexInfoHash, fmt.Errorf("%w: %v", ErrCandidateRejected, err))
	}
	staging, err := f.opts.Store.IndexScratchDir(f.storeAddress, infoHashHex)
	if err != nil {
		return result, err
	}
	if samePath(dir, staging) || pathInside(staging, dir) || pathInsideSameFile(staging, dir) {
		return result, errors.New("follow: one-shot destination is the staging directory")
	}
	_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
	if err := f.opts.Store.MakeDir(staging); err != nil {
		return result, err
	}
	cleanupStaging := func() {
		_ = f.removeFrom(record.IndexInfoHash, staging)
		_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
	}
	if f.hasHeld && f.heldDir != "" {
		if err := copyMatchingIndexFiles(f.heldDir, staging, torrent.Metadata); err != nil {
			cleanupStaging()
			return result, err
		}
	} else if f.oneShotBaseline != nil {
		baselineDir, err := f.opts.Store.IndexVersionDir(f.storeAddress, infoHashText(f.oneShotBaselineHash))
		if err == nil {
			_ = copyMatchingIndexFiles(baselineDir, staging, torrent.Metadata)
		}
	}

	if err := f.fetchCandidatePayload(ctx, record.IndexInfoHash, staging, nil); err != nil {
		cleanupStaging()
		return f.oneShotError(result, record.IndexInfoHash, err)
	}
	if err := f.verifyStagingPieces(ctx, record.IndexInfoHash, torrent.Metadata, staging); err != nil {
		cleanupStaging()
		_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
		if err := f.opts.Store.MakeDir(staging); err != nil {
			return result, err
		}
		if err := f.fetchCandidatePayload(ctx, record.IndexInfoHash, staging, nil); err != nil {
			cleanupStaging()
			return f.oneShotError(result, record.IndexInfoHash, err)
		}
		if err := f.verifyStagingPieces(ctx, record.IndexInfoHash, torrent.Metadata, staging); err != nil {
			cleanupStaging()
			if errors.Is(err, swarm.ErrPieceMismatch) {
				err = fmt.Errorf("%w: %v", ErrCandidateRejected, err)
			}
			return f.oneShotError(result, record.IndexInfoHash, err)
		}
	}
	// As in downloadAndAdopt, what the index carries is first seen now.
	now = f.now()
	if _, err := f.verifyCandidateDirectory(staging, torrent.Metadata, now, false, f.hasHeld || f.oneShotAnchor != nil); err != nil {
		cleanupStaging()
		return f.oneShotError(result, record.IndexInfoHash, err)
	}

	// The candidate is fully verified. Now, and only now, create and fill the
	// caller's destination. The destination was empty when checked above;
	// check again to avoid overwriting a file that appeared meanwhile.
	if _, err := checkEmptyDestination(dir); err != nil {
		cleanupStaging()
		return result, err
	}
	created, err := copyTreeExclusive(staging, dir)
	if err != nil {
		cleanupStaging()
		return result, err
	}
	destinationVerification, err := f.verifyDirectory(dir, now, f.hasHeld || f.oneShotAnchor != nil)
	if err == nil {
		err = verifyIndexFileSet(dir, torrent.Metadata)
	}
	if err == nil {
		err = f.shareFreezes(&destinationVerification)
	}
	if err == nil {
		err = f.reauthorizeVerification(&destinationVerification)
	}
	if err != nil {
		cleanupCreated(created, destinationExisted)
		cleanupStaging()
		return result, candidateVerificationError(err)
	}
	if err := f.recordCandidateFirstSeen(&destinationVerification, now); err != nil {
		cleanupCreated(created, destinationExisted)
		cleanupStaging()
		return result, err
	}
	_ = f.release(record.IndexInfoHash, staging)
	_ = f.opts.Store.RemoveIndexScratch(f.storeAddress, infoHashHex)
	result.IndexInfoHash = record.IndexInfoHash
	result.Verification = &destinationVerification
	result.KeySet = destinationVerification.KeySet
	result.Log = destinationVerification.Log
	result.IndexDir = dir
	return result, nil
}

func cleanupCreated(created []string, destinationExisted bool) {
	sort.Slice(created, func(i, j int) bool { return len(created[i]) > len(created[j]) })
	for _, path := range created {
		_ = os.Remove(path)
	}
	if !destinationExisted && len(created) > 0 {
		// The shortest created path is the destination root itself. Remove
		// it after its contents; parent directories are left alone.
		_ = os.Remove(created[len(created)-1])
	}
}

// OneShot is OneShot with a new Follower. Pass a destination directory for
// retrieve/rebuild/survey-style use, or omit it for one adopting check.
func OneShot(ctx context.Context, opts Options, dir ...string) (Result, error) {
	follower, err := New(opts)
	if err != nil {
		return Result{}, err
	}
	return follower.OneShot(ctx, dir...)
}

// FetchOnce is the explicit destination-directory form of OneShot.
func (f *Follower) FetchOnce(ctx context.Context, dir string) (Result, error) {
	return f.OneShot(ctx, dir)
}

// FetchOnce is FetchOnce with a new Follower.
func FetchOnce(ctx context.Context, opts Options, dir string) (Result, error) {
	return OneShot(ctx, opts, dir)
}
