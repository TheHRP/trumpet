package follow

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// Run checks the feed at once and then again one check interval after each
// check ends, until ctx is cancelled. A failed check is reported through
// OnEvent and retried at the next one. Between checks it passes the DHT record
// to and from the peers of the index swarm, and adopts a newer index one of
// them names. With Options.Hold it also downloads and seeds datasets, and
// applies the operator's retire, delete and void entries to them, from the
// index already held at the start and again after each check. Only a data
// directory that has disappeared ends the loop: Run then returns
// store.ErrDirectoryGone, and the caller must stop the client.
// It also returns at once when it holds a fork's index and cannot record when its entries
// were first seen.
// With Options.Disk the feed stays part of that hold step after Run has returned.
func (f *Follower) Run(ctx context.Context) error {
	if err := f.StartFollowing(nil); err != nil {
		return err
	}
	messages, stop := f.startMessages(ctx)
	defer stop()
	hold, stopHold := f.startHold(ctx, messages)
	defer stopHold()
	hold(time.Time{}, 0)
	for {
		result, checkErr := f.CheckOnce(ctx)
		if err := f.opts.Store.CheckPresent(); err != nil {
			return err
		}
		// A record from a peer that this check could not settle, for example
		// because the DHT did not answer.
		f.checkPeerRecord(ctx, messages)
		hold(completedCheck(result, checkErr, f.heldHash()), result.check)
		if result.again && ctx.Err() == nil {
			continue
		}
		next := f.clock.After(f.opts.CheckInterval)
		for waiting := true; waiting; {
			if err := f.opts.Store.CheckPresent(); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-next:
				waiting = false
			case <-messages.found:
				before := f.heldVersion()
				f.checkPeerRecord(ctx, messages)
				if f.heldVersion() != before {
					hold(time.Time{}, 0)
				}
			case <-f.nextRetirement():
				f.mu.Lock()
				f.cleanupVersions()
				f.mu.Unlock()
				f.flushEvents()
			}
		}
	}
}

// Leave closes the feed's index in the swarm client, stops listening for records and
// takes the feed out of Options.Disk, which must be running. Its files stay. It is
// for a feed that was looked up and is not followed after all, or whose Run has
// failed, while the client goes on for other feeds. Do not call it during Run.
func (f *Follower) Leave() {
	f.holdMu.Lock()
	h := f.holder
	f.holder = nil
	if f.expected {
		f.expected = false
		f.opts.Disk.expected.Add(-1)
	}
	f.holdMu.Unlock()
	if h != nil {
		h.do(context.Background(), func(context.Context) { h.leave() })
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.messages != nil {
		f.messages.close()
		f.messages = nil
	}
	if f.hasHeld {
		_ = f.release(f.heldInfoHash, f.heldDir)
	}
	for infoHash, retired := range f.retiring {
		_ = f.release(infoHash, retired.dir)
	}
}

// completedCheck returns when a feed check started if it completed, or zero. A
// completed check had an answer from every lookup, "not found" included, and
// holds the index the current record names, or fetched and refused it. Only such
// a check can end a quarantine: any other may have missed an entry that lists
// the dataset again. An index adopted from a peer since the check has not been
// checked, so held must still be the one the check ended with.
//
// A freeze can undo the delete too, and the slots of replaced trustees take turns.
// So when one of the freeze slots gave its last answer before this check, that
// earlier time is returned, and zero when one has given none.
func completedCheck(result Result, err error, held [20]byte) time.Time {
	if result.IndexInfoHash != held || result.again {
		return time.Time{}
	}
	if err != nil && !(result.Rejected && errors.Is(err, ErrCandidateRejected)) {
		return time.Time{}
	}
	if result.freezesAsked.Before(result.Now) {
		return result.freezesAsked
	}
	return result.Now
}

func (f *Follower) heldHash() [20]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heldInfoHash
}

// heldVersion names the held index and the keys that decide what it says.
func (f *Follower) heldVersion() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return infoHashText(f.heldInfoHash) + authorizationVersion(f.keySet)
}

// republish re-puts the held record, the root item and the allowed statement
// items whose last successful put is an hour old. No private key is needed.
// The times are kept in memory only, so a restart puts each item once more.
func (f *Follower) republish(ctx context.Context) {
	now := f.now()
	maps.DeleteFunc(f.lastPut, func(_ [64]byte, last time.Time) bool {
		elapsed := now.Sub(last)
		// A clock that was set back must not silence re-puts.
		return elapsed < 0 || elapsed >= RepublishInterval
	})
	var failed error
	put := func(item feed.Item, send func(context.Context, swarm.DHT, feed.Item) error) {
		if _, recent := f.lastPut[item.Signature]; recent || errors.Is(failed, ErrDHTTimeout) {
			return
		}
		err := send(ctx, f.dht(), item)
		if errors.Is(err, swarm.ErrSequenceNotNewer) {
			// The DHT holds a newer item, so there is nothing to keep alive.
			return
		}
		if err != nil {
			failed = errors.Join(failed, err)
			return
		}
		f.lastPut[item.Signature] = f.now()
	}
	if record := f.usableRecord(); record != nil {
		put(record.Item, feed.PutRecord)
	}
	if f.haveRootItem {
		put(f.rootItem, feed.PutRootItem)
	}
	for _, item := range f.statementItems {
		if f.mayRepublish(item) {
			put(item.Item, feed.PutStatementItem)
		}
	}
	f.emitUpkeep("re-put", failed)
}

// mayRepublish reports whether a statement item belongs to the verified key
// history and no later statement of the same signer and kind replaces it. A
// freeze or a veto takes no place in key history and is re-put for as long as
// this client follows the feed, and so is a kind this version does not know.
func (f *Follower) mayRepublish(item feed.StatementItem) bool {
	if item.Statement.Kind.Side() || !item.Statement.Kind.Known() {
		return true
	}
	if !f.haveKeySet || !hasStatementID(f.keySet.KeyHistoryStatements, item.Statement.StatementID()) {
		return false
	}
	for _, statement := range f.keySet.KeyHistoryStatements {
		if statement.Kind != item.Statement.Kind || statement.Sequence <= item.Statement.Sequence {
			continue
		}
		for _, signature := range statement.Signatures {
			if bytes.Equal(signature.Signer, item.Item.Key[:]) {
				return false
			}
		}
	}
	return true
}

// mayCleanUp reports whether a verified version is held and the pointer names
// it, so that removing any other version cannot remove the only copy.
func (f *Follower) mayCleanUp() bool {
	return f.loaded && f.hasHeld && !f.pointerUnverified
}

// cleanupVersions removes every index version, crash leftover and metadata
// sidecar except the held version's and those still retiring.
func (f *Follower) cleanupVersions() {
	if !f.mayCleanUp() {
		return
	}
	f.closeDue()
	infoHashes, err := f.opts.Store.IndexVersionHashes(f.storeAddress)
	for _, infoHash := range infoHashes {
		if _, retiring := f.retiring[[20]byte(mustInfoHash(infoHash))]; retiring {
			continue
		}
		if infoHash == infoHashText(f.heldInfoHash) {
			err = errors.Join(err, f.opts.Store.CleanupIndexVersion(f.storeAddress, infoHash))
		} else {
			err = errors.Join(err, f.opts.Store.RemoveIndexVersion(f.storeAddress, infoHash))
		}
	}
	f.emitUpkeep("remove old index versions", err)
}

func (f *Follower) emitUpkeep(what string, err error) {
	if err != nil {
		f.emit(Event{Kind: EventUpkeepFailed, Reason: what + ": " + err.Error(), Err: err})
	}
}

// timedDHT bounds each mutable-item lookup and put on the injected clock.
type timedDHT struct {
	swarm.DHT
	follower *Follower
}

func (f *Follower) dht() swarm.DHT { return timedDHT{DHT: f.opts.Client, follower: f} }

func (d timedDHT) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	ctx, cancel := withTimeout(ctx, d.follower.clock, DHTTimeout, ErrDHTTimeout)
	defer cancel(nil)
	value, sequence, signature, err := d.DHT.GetMutable(ctx, publicKey, salt)
	return value, sequence, signature, dhtError(ctx, err)
}

func (d timedDHT) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, sequence int64, value []byte, signature [64]byte) error {
	ctx, cancel := withTimeout(ctx, d.follower.clock, DHTTimeout, ErrDHTTimeout)
	defer cancel(nil)
	return dhtError(ctx, d.DHT.PutMutable(ctx, publicKey, salt, sequence, value, signature))
}

func dhtError(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), ErrDHTTimeout) {
		return ErrDHTTimeout
	}
	return err
}
