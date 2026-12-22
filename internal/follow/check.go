package follow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// CheckOnce performs one feed check. A failure never changes the current
// pointer: the held index stays current, keeps seeding, and is still
// verifiable. The returned error reports why the check did not complete.
func (f *Follower) CheckOnce(ctx context.Context) (Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	now := f.now()
	if !f.loaded {
		f.load(now)
	}
	result := Result{Address: f.address, Now: now}
	var checkErr error

	// A returning follower keeps seeding even when every network step
	// below fails.
	if f.hasHeld {
		if err := f.ensureSeeding(ctx); err != nil {
			f.emit(Event{Kind: EventCheckFailed, Reason: "seed held index: " + err.Error(), Err: err})
			checkErr = errors.Join(checkErr, err)
			if errors.Is(err, ErrHeldIndexDamaged) {
				// The files no longer match the verified torrent. Keep the
				// pointer and the directory until a replacement verifies,
				// but stop treating the damaged copy as the held index and
				// release it from the swarm client so the replacement can
				// be fetched into scratch.
				if f.heldDir != "" {
					_ = f.opts.Client.Release(f.heldInfoHash, f.heldDir)
				}
				f.hasHeld = false
				f.held = nil
				f.seeded = false
				f.loaded = false
			}
		}
	}

	// 1. Bootstrap or refresh the key set.
	if err := f.refreshKeys(ctx, now); err != nil {
		f.emit(Event{Kind: EventCheckFailed, Reason: err.Error(), Err: err})
		if !f.haveKeySet {
			return result, errors.Join(checkErr, err)
		}
		checkErr = errors.Join(checkErr, err)
	}
	result.Root = f.root
	result.KeySet = f.keySet
	if !f.haveKeySet || !f.keySet.HasFeedKey() {
		return result, errors.Join(checkErr, feed.ErrNoFeedKeyNamed)
	}

	// 2. Fetch the record under the current feed key.
	accepted, found, err := f.fetchRecord(ctx)
	if err != nil {
		f.emit(Event{Kind: EventCheckFailed, Reason: err.Error(), Err: err})
		checkErr = errors.Join(checkErr, err)
	}

	recordForCheck := f.usableRecord()
	if found {
		recordForCheck = &accepted
	}

	if recordForCheck != nil {
		candidateHash := recordForCheck.IndexInfoHash
		switch {
		case !f.hasHeld || candidateHash != f.heldInfoHash:
			if reason, rejected := f.rejected[candidateHash]; rejected {
				result.Rejected = true
				result.Reason = reason
				break
			}
			adopted, err := f.downloadAndAdopt(ctx, recordForCheck, now)
			if err != nil {
				result.Rejected = true
				result.Reason = err
				f.emit(Event{
					Kind:     EventCandidateRejected,
					Time:     now,
					InfoHash: candidateHash,
					Sequence: recordForCheck.Sequence(),
					Reason:   err.Error(),
					Err:      err,
				})
				checkErr = errors.Join(checkErr, err)
				if errors.Is(err, ErrCandidateRejected) || errors.Is(err, ErrIndexTooLarge) {
					f.rejected[candidateHash] = err
				}
				break
			}
			if adopted {
				f.record = recordForCheck
				f.saveRecord()
				result.Adopted = true
			}
		default:
			// The record names the index already held. The record is
			// verified against that index's identity, so it can refresh
			// the held sequence and fetch time.
			if found {
				f.record = &accepted
				f.saveRecord()
			}
		}
	} else if !found {
		checkErr = errors.Join(checkErr, ErrNoRecord)
	}

	// 5. Re-put the held record, key-statement items and root item. No
	// private key is needed.
	f.republish(ctx, now)
	f.saveState(now)

	result.Record = f.usableRecord()
	if f.hasHeld && f.held != nil {
		result.IndexInfoHash = f.heldInfoHash
		result.IndexDir = f.heldDir
		result.Verification = f.held
		result.Log = f.held.Log
	}
	return result, checkErr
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

func (f *Follower) refreshKeys(ctx context.Context, now time.Time) error {
	held := f.heldObserved()
	var (
		result feed.BootstrapResult
		err    error
	)
	if f.haveRoot && f.haveRootItem {
		result, err = feed.RefreshKeySet(ctx, f.address, f.root, f.opts.Client, held, f.recorder(), now)
	} else {
		// No root item is cached. Bootstrap also recovers the complete
		// signed root item so it can be re-put without a private key.
		result, err = feed.Bootstrap(ctx, f.opts.Address, f.opts.Client, held, f.recorder(), now)
	}

	// The root and root item are usable even when a later step (for
	// example, no feed key named) fails. A zero root's StatementID is the
	// hash of empty bytes, so test the bytes themselves.
	if len(result.Root.Bytes()) > 0 && keys.VerifyRootStatement(f.address, result.Root.Bytes()) {
		f.root = result.Root
		f.haveRoot = true
	}
	if result.RootItem.Value != nil {
		if _, err := feed.VerifyRootItem(result.RootItem, f.address); err == nil {
			f.rootItem = result.RootItem
			f.haveRootItem = true
			f.saveRootItem()
		}
	}
	// Only a successful resolver run replaces the held key set. On a
	// network error the result is zero and the held keys stay in force.
	if err == nil && result.KeySet.OK() && len(result.KeySet.OperatorKey) == keys.PublicKeySize {
		f.keySet = result.KeySet
		f.haveKeySet = true
		f.pruneStatementItems()
	}
	f.saveStatementItems(result.StatementItems)
	if err != nil {
		return err
	}
	return nil
}

func (f *Follower) fetchRecord(ctx context.Context) (feed.Record, bool, error) {
	return feed.GetRecord(ctx, f.opts.Client, f.address.RootHash, f.keySet.FeedKey, f.keyCurrentRecord())
}

// keyCurrentRecord returns the cached record only when it is signed by the
// current feed key. A record under an old key is never used or re-put.
func (f *Follower) keyCurrentRecord() *feed.Record {
	if f.record == nil || !f.haveKeySet || !bytes.Equal(f.record.Item.Key[:], f.keySet.FeedKey) {
		return nil
	}
	return f.record
}

// usableRecord also requires the record to name the held index. This keeps
// a stale record from a crash between the pointer and record-cache writes
// from being re-put or returned as current.
func (f *Follower) usableRecord() *feed.Record {
	record := f.keyCurrentRecord()
	if record == nil {
		return nil
	}
	if f.hasHeld && record.IndexInfoHash != f.heldInfoHash {
		return nil
	}
	return record
}

// downloadAndAdopt fetches, verifies and makes one candidate current. The
// pointer write is the last step before the old version is removed. An error
// leaves the held index untouched and removes the candidate.
func (f *Follower) downloadAndAdopt(ctx context.Context, record *feed.Record, now time.Time) (bool, error) {
	infoHash := record.IndexInfoHash
	infoHashHex := infoHashText(infoHash)
	replacePointer := f.pointerHash == infoHashHex && !f.hasHeld

	var dir string
	var err error
	if replacePointer {
		// The pointer names this version but its folder did not verify.
		// Download a replacement into scratch and only move it into place
		// after it has verified, so the old copy survives a network failure.
		dir, err = f.opts.Store.IndexScratchDir(f.opts.Address, infoHashHex)
		if err == nil {
			_ = f.opts.Store.RemoveIndexScratch(f.opts.Address, infoHashHex)
			err = os.MkdirAll(dir, 0o700)
		}
	} else {
		dir, err = f.opts.Store.IndexVersionDir(f.opts.Address, infoHashHex)
		if err == nil {
			// A candidate version folder is not current until the pointer
			// names it, so it can be created and populated before
			// verification. Remove a stale folder from a crashed or
			// failed attempt first.
			err = f.opts.Store.RemoveIndexVersion(f.opts.Address, infoHashHex)
		}
		if err == nil {
			err = os.MkdirAll(dir, 0o700)
		}
		if err == nil && f.hasHeld && f.heldDir != "" {
			err = copyIndexFiles(f.heldDir, dir)
		}
	}
	if err != nil {
		return false, err
	}
	cleanup := func() {
		if replacePointer {
			_ = f.opts.Client.RemoveFrom(infoHash, dir)
			_ = f.opts.Store.RemoveIndexScratch(f.opts.Address, infoHashHex)
			return
		}
		f.removeCandidate(infoHash, dir)
	}

	fetchCtx, cancel := f.withIndexTimeout(ctx)
	oversize := false
	err = f.opts.Client.Fetch(fetchCtx, infoHash, dir, nil, func(progress swarm.FetchProgress) {
		if max := f.maxIndexBytes(); max > 0 && progress.BytesTotal > max {
			oversize = true
			cancel(ErrIndexTooLarge)
		}
	})
	cause := context.Cause(fetchCtx)
	if err == nil && (oversize || errors.Is(cause, ErrIndexTooLarge)) {
		err = ErrIndexTooLarge
	}
	if err != nil {
		cancel(nil)
		cleanup()
		switch {
		case oversize || errors.Is(cause, ErrIndexTooLarge):
			return false, fmt.Errorf("%w: %w", ErrCandidateRejected, ErrIndexTooLarge)
		case errors.Is(cause, ErrIndexTimeout):
			return false, ErrIndexTimeout
		case ctx.Err() != nil:
			return false, ctx.Err()
		default:
			return false, err
		}
	}
	cancel(nil)

	torrent, found, err := f.opts.Client.Metadata(infoHash)
	if err != nil {
		cleanup()
		return false, err
	}
	if !found {
		cleanup()
		return false, errors.New("follow: fetched metadata is unavailable")
	}
	if err := swarm.VerifyMetadata(torrent.Metadata, infoHash); err != nil {
		cleanup()
		return false, fmt.Errorf("%w: %w", ErrCandidateRejected, err)
	}

	verification, err := f.verifyDirectory(dir, now, f.hasHeld && !replacePointer)
	if err != nil {
		cleanup()
		return false, candidateVerificationError(err)
	}
	// Verification reads the files it needs; the file-set check then proves
	// the candidate directory does not borrow anything from the held copy.
	if err := verifyIndexFileSet(dir, torrent.Metadata); err != nil {
		cleanup()
		return false, candidateVerificationError(err)
	}
	if err := f.recordCandidateFirstSeen(&verification, now); err != nil {
		cleanup()
		return false, err
	}

	if replacePointer {
		// Commit the verified replacement into place, then point at it.
		// The previous directory is moved aside and only removed after the
		// new one is in place.
		if err := f.opts.Store.SaveIndexTorrent(f.opts.Address, torrent.Metadata); err != nil {
			cleanup()
			return false, err
		}
		if err := f.opts.Store.ReplaceIndexVersion(f.opts.Address, infoHashHex); err != nil {
			cleanup()
			return false, err
		}
		finalDir, err := f.opts.Store.IndexVersionDir(f.opts.Address, infoHashHex)
		if err != nil {
			return false, err
		}
		if err := f.opts.Store.WriteCurrentIndex(f.opts.Address, infoHashHex); err != nil {
			return false, err
		}
		f.setHeld(&verification, finalDir, infoHashHex)
		f.seeded = false
		if _, err := f.opts.Client.SeedTorrent(ctx, torrent.Metadata, finalDir); err != nil {
			f.emit(Event{Kind: EventCheckFailed, Reason: "seed replacement: " + err.Error(), Err: err})
		} else {
			f.seeded = true
			f.seededHash = infoHash
		}
		f.emit(Event{Kind: EventIndexAdopted, InfoHash: infoHash, Sequence: record.Item.Sequence})
		return true, nil
	}

	// Seed the verified candidate before the pointer moves, while the old
	// version is still seeded.
	if _, err := f.opts.Client.SeedTorrent(ctx, torrent.Metadata, dir); err != nil {
		cleanup()
		// Seeding is local and may fail transiently. The candidate bytes
		// are not at fault, so leave the info hash retryable.
		return false, fmt.Errorf("seed candidate: %w", err)
	}
	_ = f.opts.Store.SaveIndexTorrent(f.opts.Address, torrent.Metadata)

	oldInfoHash, hadOld := f.heldInfoHash, f.hasHeld

	// The atomic pointer write is the commit point. Before it, every
	// failure above leaves the held version current.
	if err := f.opts.Store.WriteCurrentIndex(f.opts.Address, infoHashHex); err != nil {
		f.removeCandidate(infoHash, dir)
		return false, err
	}
	f.setHeld(&verification, dir, infoHashHex)
	f.seeded = true
	f.seededHash = infoHash

	if hadOld && oldInfoHash != infoHash {
		_ = f.opts.Client.StopSeeding(oldInfoHash)
		if err := f.opts.Client.Remove(oldInfoHash); err != nil {
			_ = f.opts.Store.RemoveIndexVersion(f.opts.Address, infoHashText(oldInfoHash))
		}
		_ = f.opts.Store.RemoveIndexVersion(f.opts.Address, infoHashText(oldInfoHash))
	}

	f.emit(Event{
		Kind:     EventIndexAdopted,
		InfoHash: infoHash,
		Sequence: record.Item.Sequence,
	})
	return true, nil
}

// candidateVerificationError keeps deterministic candidate failures in
// ErrCandidateRejected so they are not re-downloaded. Filesystem and other
// operational errors stay retryable.
func candidateVerificationError(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrCandidateRejected, err)
}

func (f *Follower) republish(ctx context.Context, now time.Time) {
	if record := f.usableRecord(); record != nil {
		if err := feed.PutRecord(ctx, f.opts.Client, record.Item); err == nil {
			f.emit(Event{
				Kind:     EventRecordRepublished,
				InfoHash: record.IndexInfoHash,
				Sequence: record.Item.Sequence,
			})
		}
	}
	for _, item := range f.statementItems {
		if f.statementItemAllowed(item) {
			_ = feed.PutStatementItem(ctx, f.opts.Client, item.Item)
		}
	}
	if f.haveRootItem {
		_ = feed.PutRootItem(ctx, f.opts.Client, f.rootItem)
	}
}

// OneShot fetches and verifies the index named by the current DHT record
// into dir, returns the verified log, and stops. It does not change the
// current pointer, seed the index or leave a loop running.
func (f *Follower) OneShot(ctx context.Context, dir string) (Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	now := f.now()
	f.loadCaches(now)
	result := Result{Address: f.address, Now: now, IndexDir: dir}

	if err := f.refreshKeys(ctx, now); err != nil {
		return result, err
	}
	result.Root = f.root
	result.KeySet = f.keySet
	if !f.haveKeySet || !f.keySet.HasFeedKey() {
		return result, feed.ErrNoFeedKeyNamed
	}
	record, found, err := f.fetchRecord(ctx)
	if err != nil {
		return result, err
	}
	if !found {
		cached := f.keyCurrentRecord()
		if cached == nil {
			return result, ErrNoRecord
		}
		record = *cached
	}
	result.Record = &record

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return result, err
	}
	fetchCtx, cancel := f.withIndexTimeout(ctx)
	oversize := false
	err = f.opts.Client.Fetch(fetchCtx, record.IndexInfoHash, dir, nil, func(progress swarm.FetchProgress) {
		if max := f.maxIndexBytes(); max > 0 && progress.BytesTotal > max {
			oversize = true
			cancel(ErrIndexTooLarge)
		}
	})
	cause := context.Cause(fetchCtx)
	if err == nil && (oversize || errors.Is(cause, ErrIndexTooLarge)) {
		err = ErrIndexTooLarge
	}
	if err != nil {
		cancel(nil)
		_ = f.opts.Client.RemoveFrom(record.IndexInfoHash, dir)
		switch {
		case oversize || errors.Is(cause, ErrIndexTooLarge):
			return result, ErrIndexTooLarge
		case errors.Is(cause, ErrIndexTimeout):
			return result, ErrIndexTimeout
		default:
			return result, err
		}
	}
	cancel(nil)

	torrent, found, err := f.opts.Client.Metadata(record.IndexInfoHash)
	if err != nil {
		_ = f.opts.Client.RemoveFrom(record.IndexInfoHash, dir)
		return result, err
	}
	if !found {
		_ = f.opts.Client.RemoveFrom(record.IndexInfoHash, dir)
		return result, errors.New("follow: fetched metadata is unavailable")
	}
	if err := swarm.VerifyMetadata(torrent.Metadata, record.IndexInfoHash); err != nil {
		_ = f.opts.Client.RemoveFrom(record.IndexInfoHash, dir)
		return result, err
	}
	verification, err := f.verifyDirectory(dir, now, false)
	if err != nil {
		_ = f.opts.Client.RemoveFrom(record.IndexInfoHash, dir)
		return result, err
	}
	if err := verifyIndexFileSet(dir, torrent.Metadata); err != nil {
		_ = f.opts.Client.RemoveFrom(record.IndexInfoHash, dir)
		return result, err
	}
	_ = f.opts.Client.Release(record.IndexInfoHash, dir)
	result.IndexInfoHash = record.IndexInfoHash
	result.Verification = &verification
	result.Log = verification.Log
	return result, nil
}

// OneShot is OneShot with a new Follower.
func OneShot(ctx context.Context, opts Options, dir string) (Result, error) {
	follower, err := New(opts)
	if err != nil {
		return Result{}, err
	}
	return follower.OneShot(ctx, dir)
}
