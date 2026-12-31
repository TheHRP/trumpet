package publish

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// statementItemsDir is the folder of the work directory that holds ready-made
// key-statement items. Items directly in the work directory count too.
const statementItemsDir = "dht-items"

// statementItemPaths returns the ready-made item files directly in the work
// directory and in its optional dht-items directory, in a stable order. A
// missing file or directory is normal; any other read failure is returned
// with the paths that could be listed.
func statementItemPaths(work *WorkDir) ([]string, error) {
	var paths []string
	var errs []error
	for _, dir := range []string{work.Root, filepath.Join(work.Root, statementItemsDir)} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), statementItemSuffix) {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			info, err := os.Lstat(path)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					errs = append(errs, err)
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths, errors.Join(errs...)
}

// workStatementItems reads the key-statement items the work directory holds
// and returns those that pass the checks a follower makes. An item for another
// feed is skipped and any other bad one is reported. An error means some files
// could not be listed; the items returned with it are still valid.
func workStatementItems(work *WorkDir, root keys.RootStatement, set keys.KeySet, stderr io.Writer) ([]feed.StatementItem, error) {
	paths, pathsErr := statementItemPaths(work)
	signers := feed.SignersOf(root, set)
	rootHash := root.RootHash()
	salt := append([]byte(feed.StatementSaltPrefix), rootHash[:]...)
	var items []feed.StatementItem
	for _, path := range paths {
		item, err := feed.LoadItem(path)
		if err == nil && !bytes.HasPrefix(item.Salt, salt) {
			continue
		}
		var accepted feed.StatementItem
		if err == nil {
			accepted, err = feed.AcceptStatementItem(item, root.RootHash(), signers)
		}
		switch {
		case err == nil:
			items = append(items, accepted)
		case stderr != nil:
			fmt.Fprintf(stderr, "trumpet publish: %s: %v\n", filepath.Base(path), err)
		}
	}
	return items, pathsErr
}

// joinStatements puts the signature lines of each statement's items together, by
// Statement ID.
func joinStatements(items []feed.StatementItem) map[string]keys.Statement {
	joined := make(map[string]keys.Statement)
	for _, item := range items {
		id := item.Statement.StatementID()
		statement, ok := joined[id]
		if !ok {
			statement = item.Statement
			statement.Signatures = nil
		}
		statement.Signatures = append(statement.Signatures, item.Statement.Signatures...)
		joined[id] = statement
	}
	return joined
}

// rivals has the IDs of the statements that have enough signatures for each
// place in key history. Two at one place are a fork. One that lacks signatures
// is no rival, or a single trustee could hold back a statement of the majority.
// It counts them as the key resolver of every client does, which is less strict
// than statementWaits. One that a freeze cut has given way, unless trustees built
// on it.
func rivals(statements map[string]keys.Statement, set keys.KeySet) map[place][]string {
	at := make(map[place][]string)
	for id, statement := range statements {
		if !statement.Kind.Known() || statement.Kind.Side() {
			continue
		}
		if set.Cuts(statement) && !slices.ContainsFunc(set.KeyHistoryStatements, func(link keys.Statement) bool { return link.StatementID() == id }) {
			continue
		}
		if _, err := statement.Authorize(set.OperatorKey, set.TrusteeKeys); err == nil {
			key := place{statement.Previous, statement.Sequence}
			at[key] = append(at[key], id)
		}
	}
	return at
}

// place is what two rival statements of the key history share.
type place struct {
	previous string
	sequence uint64
}

// heldStatements returns the statements among the work directory's items that
// the next index version must add to carried, the ones it has already. The
// signature lines of one statement's items are put together. The bytes of a
// statement in an index never change, so a statement waits, with a note, until
// it has enough signatures; and one that takes a place in key history waits
// until it is the only one that extends that history, and leaves the feed key as
// it is, because only --key-statement rotates that. Files that cannot be read
// are reported and hold up nothing else, such as a takedown.
func heldStatements(work *WorkDir, root keys.RootStatement, carried []keys.Statement, now time.Time, stderr io.Writer) []keys.Statement {
	observed := make([]keys.ObservedStatement, 0, len(carried))
	done := make(map[string]bool, len(carried))
	for _, statement := range carried {
		observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: now})
		done[statement.StatementID()] = true
	}
	set := keys.ResolveKeySet(root, observed, now)
	items, err := workStatementItems(work, root, set, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet publish: warning: read key-statement items: %v\n", err)
	}

	held := joinStatements(items)
	maps.DeleteFunc(held, func(id string, _ keys.Statement) bool { return done[id] })
	enough := rivals(held, set)
	waiting := make([]keys.Statement, 0, len(held))
	for _, statement := range held {
		// The items passed this check, so their lines put together do too.
		if statement, err := feed.CheckStatement(statement, root.RootHash(), feed.SignersOf(root, set)); err == nil {
			waiting = append(waiting, statement)
		}
	}
	sort.Slice(waiting, func(i, j int) bool {
		if waiting[i].Sequence != waiting[j].Sequence {
			return waiting[i].Sequence < waiting[j].Sequence
		}
		return waiting[i].StatementID() < waiting[j].StatementID()
	})

	var added []keys.Statement
	ready := waiting[:0]
	for _, statement := range waiting {
		if reason := statementWaits(statement, set.OperatorKey, set.TrusteeKeys); reason != "" {
			fmt.Fprintf(stderr, "trumpet publish: %s %s is not in the index yet: %s\n", statement.Kind.Name(), statement.StatementID(), reason)
			continue
		}
		ready = append(ready, statement)
	}
	for _, statement := range ready {
		if statement.Kind.Known() && !statement.Kind.Side() {
			trial := append(observed[:len(observed):len(observed)], keys.ObservedStatement{Statement: statement, FirstSeen: now})
			next := keys.ResolveKeySet(root, trial, now)
			inHistory := slices.ContainsFunc(next.KeyHistoryStatements, func(link keys.Statement) bool {
				return link.StatementID() == statement.StatementID()
			})
			if len(enough[place{statement.Previous, statement.Sequence}]) > 1 || next.Forked || !inHistory || !bytes.Equal(next.FeedKey, set.FeedKey) {
				fmt.Fprintf(stderr, "trumpet publish: %s %s is not in the index yet: it is not the one statement that extends the key history, or it would change the feed key\n", statement.Kind.Name(), statement.StatementID())
				continue
			}
			observed = trial
		}
		added = append(added, statement)
	}
	return added
}

// statementWaits says why statement cannot go into an index yet, or "". Nothing
// says how many signatures an unknown kind needs, so one never waits.
func statementWaits(statement keys.Statement, operator ed25519.PublicKey, trustees []ed25519.PublicKey) string {
	if !statement.Kind.Known() {
		return ""
	}
	authorization, err := statement.Authorize(operator, trustees)
	switch {
	case err != nil:
		return authorization.Reason
	case statement.Kind == keys.KindNewFeedKey:
		return "give it with --key-statement"
	case statement.Activation == keys.ActivationImmediate && authorization.Threshold != keys.TrusteeThresholdImmediate:
		return fmt.Sprintf("%d trustee signatures, need 4 for activation %s", authorization.TrusteeSignatures, statement.Activation)
	}
	return ""
}

// PutItemsOptions names the item files PutItems puts into the DHT.
type PutItemsOptions struct {
	Paths []string
	// WorkDir, when set, is an archive work directory that also keeps a copy
	// of each item. Its seeding process re-puts them.
	WorkDir string
	// Open starts the DHT client and returns the function that closes it. It
	// is called after every file is checked.
	Open   func(context.Context) (swarm.DHT, func(), error)
	Clock  Clock
	Stdout io.Writer
}

// PutItems puts ready-made key-statement items into the DHT. It needs no
// private key and no feed address, so any machine can run it. Nothing is put
// unless every file is a complete item whose signer signed the statement in it;
// followers decide whether that signer counts. Of several items for one DHT slot
// only the newest is put.
func PutItems(ctx context.Context, options PutItemsOptions) error {
	if len(options.Paths) == 0 {
		return errors.New("publish: --put-item requires at least one item file")
	}
	items := make([]feed.StatementItem, 0, len(options.Paths))
	newest := make(map[string]feed.Item)
	for _, path := range options.Paths {
		item, err := feed.LoadItem(path)
		if err != nil {
			return fmt.Errorf("publish: item %q: %w", path, err)
		}
		if len(item.Salt) != feed.StatementSaltSize {
			return fmt.Errorf("publish: item %q: %w: not a key-statement item", path, feed.ErrWrongSalt)
		}
		root := [32]byte(item.Salt[len(feed.StatementSaltPrefix):])
		signer := []ed25519.PublicKey{item.Key[:]}
		accepted, err := feed.AcceptStatementItem(item, root, feed.StatementSigners{Operators: signer, Trustees: signer})
		if err != nil {
			return fmt.Errorf("publish: item %q: %w", path, err)
		}
		items = append(items, accepted)
		slot := string(item.Key[:]) + string(item.Salt)
		for i, other := range items[:len(items)-1] {
			if other.Item.Key != item.Key || !bytes.Equal(other.Item.Salt, item.Salt) {
				continue
			}
			if other.Item.Sequence == item.Sequence && !bytes.Equal(other.Item.Value, item.Value) {
				return fmt.Errorf("publish: item %q: %q is of the same signer and kind and has the same transport sequence %d", path, options.Paths[i], item.Sequence)
			}
			if older := other.Statement; accepted.Kind.Known() && !accepted.Kind.Side() && older.Sequence == accepted.Statement.Sequence && older.StatementID() != accepted.Statement.StatementID() {
				return fmt.Errorf("publish: items %q and %q carry different statements with sequence %d; that is a fork", options.Paths[i], path, older.Sequence)
			}
			// As in keys item: only a freeze can go over a later statement.
			older, newer := other, accepted
			if older.Item.Sequence > newer.Item.Sequence {
				older, newer = newer, older
			}
			if accepted.Kind.Known() && accepted.Kind != keys.KindFreeze && older.Statement.Sequence > newer.Statement.Sequence {
				return fmt.Errorf("publish: items %q and %q: the one with the later statement has the lower transport sequence, so the earlier statement would hide it; make its item again with a higher one", options.Paths[i], path)
			}
		}
		if held, ok := newest[slot]; !ok || item.Sequence > held.Sequence {
			newest[slot] = item
		}
	}
	if options.WorkDir != "" {
		if err := keepItems(options.WorkDir, items); err != nil {
			return err
		}
	}
	stdout := options.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	client, closeClient, err := options.Open(ctx)
	if err != nil {
		return fmt.Errorf("publish: start DHT client: %w", err)
	}
	defer closeClient()
	clock := options.Clock
	if clock == nil {
		clock = systemClock{}
	}
	var errs []error
	for i, item := range items {
		if newest[string(item.Item.Key[:])+string(item.Item.Salt)].Sequence > item.Item.Sequence {
			fmt.Fprintf(stdout, "skipped %s: a newer item of this signer and kind is given too\n", options.Paths[i])
			continue
		}
		if err := feed.PutStatementItem(ctx, timedDHT{DHT: client, clock: clock}, item.Item); err != nil {
			if ctx.Err() != nil && len(errs) > 0 {
				break // the interrupt must not hide what failed before it
			}
			errs = append(errs, fmt.Errorf("publish: put %q: %w", options.Paths[i], err))
			continue
		}
		fmt.Fprintf(stdout, "put %s %s signed by %s\n", item.Kind.Name(), item.Statement.StatementID(), keys.EncodePublicKey(item.Signer))
	}
	return errors.Join(errs...)
}

// keepItems copies items for the feed of the work directory at path into its
// dht-items folder. It takes no lock: each copy appears complete under its
// name, so it can run beside the process that seeds the archive, which reads the
// folder again before each re-put.
func keepItems(path string, items []feed.StatementItem) error {
	work, err := OpenWorkDir(path, false)
	if err != nil {
		return err
	}
	rootBytes, err := readFileIfRegular(filepath.Join(work.IndexDir(), index.IndexRootFile))
	if err != nil {
		return fmt.Errorf("publish: read root statement: %w", err)
	}
	root, err := keys.ParseRootStatement(rootBytes)
	if err != nil {
		return fmt.Errorf("publish: parse root statement: %w", err)
	}
	for _, item := range items {
		if item.Statement.Feed != root.StatementID() {
			return fmt.Errorf("publish: statement %s: %w", item.Statement.StatementID(), feed.ErrStatementFeed)
		}
	}
	dir := filepath.Join(work.Root, statementItemsDir)
	if err := ensureRealDir(dir, true); err != nil {
		return err
	}
	for _, item := range items {
		name := fmt.Sprintf("%s-%s-%d%s", item.Statement.StatementID(), keys.EncodePublicKey(item.Signer), item.Item.Sequence, statementItemSuffix)
		if err := keepItem(dir, name, item.Item); err != nil {
			return fmt.Errorf("publish: keep item: %w", err)
		}
	}
	return errors.Join(syncDirectory(dir), syncDirectory(work.Root))
}

// keepItem never replaces another item: both have the same transport sequence,
// so the DHT may already hold the first.
func keepItem(dir, name string, item feed.Item) error {
	path := filepath.Join(dir, name)
	temporary, err := os.CreateTemp(dir, ".item-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := feed.SaveItem(temporary.Name(), item); err != nil {
		return err
	}
	// A link never replaces a file, unlike a rename.
	err = os.Link(temporary.Name(), path)
	if err == nil {
		return nil
	}
	if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
		// ponytail: a file system without hard links. Two runs at one moment
		// could still replace each other's file; a lock would close that.
		return os.Rename(temporary.Name(), path)
	}
	held, err := feed.LoadItem(path)
	if err != nil {
		return fmt.Errorf("%s is already there and cannot be read: %w", name, err)
	}
	if !bytes.Equal(held.Value, item.Value) {
		return fmt.Errorf("%s is already there with other signature lines and the same transport sequence", name)
	}
	return nil
}
