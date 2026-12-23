package feed

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// RootLookupAttempts is the approved number of root-item lookups in one
	// bootstrap. A missing item or a failed lookup is retried; an item that
	// fails verification is not retried with relaxed checks.
	RootLookupAttempts = 3
)

var (
	// ErrAddressTyping means the feed address is malformed. The message points
	// at a typing error because that is the safe, expected cause.
	ErrAddressTyping = errors.New("feed address is invalid; check for a typing error")
	// ErrFeedNotFound means the root item did not appear in the DHT within
	// RootLookupAttempts. It is distinct from a root that appeared but did not
	// match the address.
	ErrFeedNotFound = errors.New("feed not found in the DHT yet")
	// ErrNoFeedKeyNamed means the root verified and key history resolved, but
	// no valid new-feed-key statement names a current feed key.
	ErrNoFeedKeyNamed = errors.New("no feed key named")
	// ErrDHTUnavailable means DHT lookups kept failing. It is not evidence
	// that a feed or statement is absent.
	ErrDHTUnavailable = errors.New("DHT lookups failed")

	// ErrBadAddress is an alias for ErrAddressTyping.
	ErrBadAddress = ErrAddressTyping
	// ErrRootStatementNotFound is an alias for ErrFeedNotFound.
	ErrRootStatementNotFound = ErrFeedNotFound
)

// FirstSeenRecorder is the durable first-seen log the bootstrap needs. The
// real implementation is *store.Store from TOOT-42; its
// RecordKeyStatementFirstSeen method matches this interface, and a caller can
// pass the store directly. The returned time is the original first-seen time
// when the statement was already recorded.
type FirstSeenRecorder interface {
	RecordKeyStatementFirstSeen(hash string, now time.Time) (time.Time, error)
}

// StatementOrigin says where a key statement was found.
type StatementOrigin string

const (
	// StatementFromDHT means the statement came from a BEP 44 key-statement
	// item.
	StatementFromDHT StatementOrigin = "DHT"
	// StatementFromHeld means the statement was passed in from an earlier run
	// or an index directory.
	StatementFromHeld StatementOrigin = "held"

	// SourceDHT is an alias for StatementFromDHT.
	SourceDHT = StatementFromDHT
	// SourceHeld is an alias for StatementFromHeld.
	SourceHeld = StatementFromHeld
)

// StatementSource identifies one place a statement was found. A statement
// found under several signers, or both held and in the DHT, has several
// sources.
type StatementSource struct {
	Origin StatementOrigin
	// Signer is the DHT key for StatementFromDHT, and nil for
	// StatementFromHeld.
	Signer ed25519.PublicKey
	// Kind is the statement kind salt for StatementFromDHT, and the
	// statement's own kind for StatementFromHeld.
	Kind keys.StatementKind
}

// String returns a readable source description.
func (s StatementSource) String() string {
	switch s.Origin {
	case StatementFromDHT:
		return fmt.Sprintf("DHT %s %s", keys.EncodePublicKey(s.Signer), s.Kind)
	case StatementFromHeld:
		return "held"
	default:
		return string(s.Origin)
	}
}

// FoundStatement is one key statement in a bootstrap result, with its
// first-seen time and every place it was found.
type FoundStatement struct {
	Statement keys.Statement
	FirstSeen time.Time
	Sources   []StatementSource
}

// IgnoredStatement is a statement the resolver did not apply, with every
// source and a reason a person can read. A statement that could not be parsed
// at all has a zero Statement and carries the parse failure in Reason.
type IgnoredStatement struct {
	Statement keys.Statement
	FirstSeen time.Time
	Sources   []StatementSource
	Reason    string
	// Authorized reports whether the statement's own signatures satisfy its
	// signer rule. InKeyHistory reports whether it fits the gapless chain.
	Authorized   bool
	InKeyHistory bool
}

// StatementItem is one complete signed key-statement transport item found
// in the DHT. A follower can re-put Item without a private key; Statement is
// parsed so the caller can check that it belongs to this feed and kind.
type StatementItem struct {
	Item      Item
	Statement keys.Statement
	Signer    ed25519.PublicKey
	Kind      keys.StatementKind
}

// BootstrapResult is the verified answer for one feed address.
//
// Root is valid only when the root item's exact bytes hashed to the address.
// KeySet is meaningful only then. A nil error means KeySet names a current
// feed key. ErrNoFeedKeyNamed returns a result whose KeySet has the root's
// operator and trustees but no feed key.
type BootstrapResult struct {
	Address    keys.FeedAddress
	Root       keys.RootStatement
	RootItem   Item
	Statements []FoundStatement
	Ignored    []IgnoredStatement
	KeySet     keys.KeySet
	Class      string
	PolicyHash []byte
	// StatementItems holds the complete transport items whose statements are
	// eligible for caching or keyless re-put after key-history resolution. It
	// is empty when no fetched item is eligible.
	StatementItems []StatementItem
}

// Bootstrap takes a volunteer from the text of a feed address to a verified
// root statement, the key statements found under the root's signer keys, and
// the current key set. It performs only DHT lookups through dht.
//
// The steps are the lookup order:
//
//  1. parse the address; a bad prefix or checksum stops before any lookup;
//  2. fetch the root item under the address's feed key hint and root salt,
//     and accept it only if its exact bytes hash to the address;
//  3. fetch new-feed-key items under the root operator key and
//     new-trustee/new-operator-key items under each root trustee key, then
//     merge the statements passed in from disk;
//  4. run the key-set resolver with the injected clock and the first-seen
//     times from the store.
//
// Held statements are never dropped because the DHT no longer has them. Every
// statement seen for the first time is recorded once through firstSeen.
func Bootstrap(ctx context.Context, addressText string, dht swarm.DHT, held []keys.ObservedStatement, firstSeen FirstSeenRecorder, now time.Time) (BootstrapResult, error) {
	var result BootstrapResult

	address, err := keys.ParseFeedAddress(addressText)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrAddressTyping, err)
	}
	result.Address = address

	item, err := lookupRootItem(ctx, dht, address)
	if err != nil {
		return result, err
	}
	root, err := VerifyRootItem(item, address)
	if err != nil {
		return result, err
	}
	result.Root = root
	result.RootItem = item.Clone()
	result.Class = root.Class
	result.PolicyHash = append([]byte(nil), root.PolicyHash...)

	return bootstrapFromRoot(ctx, dht, result, held, firstSeen, now)
}

// RefreshKeySet is the steady-state form of Bootstrap. A returning follower
// already holds the verified root statement, so this skips the root-item
// lookup and performs only the key-statement lookups. It uses the same merge
// and resolver rules: a missing item never erases a held statement.
func RefreshKeySet(ctx context.Context, address keys.FeedAddress, root keys.RootStatement, dht swarm.DHT, held []keys.ObservedStatement, firstSeen FirstSeenRecorder, now time.Time) (BootstrapResult, error) {
	if !keys.VerifyRootStatement(address, root.Bytes()) {
		return BootstrapResult{}, ErrRootMismatch
	}
	// Bytes commits the root, but a caller can mutate the exported parsed
	// fields after parsing. Re-parse the committed bytes so the resolver uses
	// exactly the operator and trustees the address authenticates.
	parsed, err := keys.ParseRootStatement(root.Bytes())
	if err != nil {
		return BootstrapResult{}, fmt.Errorf("%w: %v", ErrRootMismatch, err)
	}
	result := BootstrapResult{
		Address:    address,
		Root:       parsed,
		Class:      parsed.Class,
		PolicyHash: append([]byte(nil), parsed.PolicyHash...),
	}
	return bootstrapFromRoot(ctx, dht, result, held, firstSeen, now)
}

// Refresh is an alias for RefreshKeySet.
func Refresh(ctx context.Context, address keys.FeedAddress, root keys.RootStatement, dht swarm.DHT, held []keys.ObservedStatement, firstSeen FirstSeenRecorder, now time.Time) (BootstrapResult, error) {
	return RefreshKeySet(ctx, address, root, dht, held, firstSeen, now)
}

// eligibleStatementItems keeps only complete transport items that carry a
// statement the resolver found valid, with a transport sequence the item-file
// format accepts. Unauthorized statements and statements outside the valid
// key history stay out of the follower's cache and re-put set.
func eligibleStatementItems(address keys.FeedAddress, items []StatementItem, set keys.KeySet) []StatementItem {
	if !set.OK() {
		return nil
	}
	keyHistory := make(map[string]bool)
	for _, statement := range set.KeyHistoryStatements {
		if id := statement.StatementID(); id != "" {
			keyHistory[id] = true
		}
	}
	eligible := make([]StatementItem, 0, len(items))
	for _, item := range items {
		statement := item.Statement
		id := statement.StatementID()
		if id == "" || item.Item.Sequence < 1 || !item.Item.Verify() {
			continue
		}
		if !statement.BelongsToFeed(address) || item.Kind != statement.Kind {
			continue
		}
		if len(item.Signer) != 0 && !bytes.Equal(item.Signer, item.Item.Key[:]) {
			continue
		}
		if !keyHistory[id] {
			continue
		}
		switch statement.Kind {
		case keys.KindNewFeedKey, keys.KindNewTrustee, keys.KindNewOperatorKey:
		default:
			continue
		}
		eligible = append(eligible, item)
	}
	return eligible
}

func bootstrapFromRoot(ctx context.Context, dht swarm.DHT, result BootstrapResult, held []keys.ObservedStatement, firstSeen FirstSeenRecorder, now time.Time) (BootstrapResult, error) {
	address := result.Address
	root := result.Root

	observed, malformed, items, err := fetchBootstrapStatements(ctx, dht, address, root)
	if err != nil {
		return result, err
	}
	result.Ignored = append(result.Ignored, malformed...)

	_, order := mergeBootstrapStatements(held, observed)
	statements, err := recordBootstrapFirstSeen(order, firstSeen, now)
	if err != nil {
		return result, err
	}
	result.Statements = statements

	observedForResolver := make([]keys.ObservedStatement, 0, len(order))
	for _, aggregate := range order {
		observedForResolver = append(observedForResolver, keys.ObservedStatement{
			Statement: aggregate.statement,
			FirstSeen: aggregate.firstSeen,
		})
	}
	set := keys.ResolveKeySet(root, observedForResolver, now)
	result.KeySet = set
	if !set.OK() {
		return result, set.Err
	}
	result.StatementItems = eligibleStatementItems(address, items, set)
	result.Ignored = append(result.Ignored, bootstrapIgnored(set, order)...)

	if !set.HasFeedKey() {
		return result, ErrNoFeedKeyNamed
	}
	return result, nil
}

// BootstrapFromAddress is an alias for Bootstrap.
func BootstrapFromAddress(ctx context.Context, addressText string, dht swarm.DHT, held []keys.ObservedStatement, firstSeen FirstSeenRecorder, now time.Time) (BootstrapResult, error) {
	return Bootstrap(ctx, addressText, dht, held, firstSeen, now)
}

func lookupRootItem(ctx context.Context, dht swarm.DHT, address keys.FeedAddress) (Item, error) {
	var lastErr error
	for attempt := 0; attempt < RootLookupAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return Item{}, err
		}
		item, found, err := GetRootItem(ctx, dht, address)
		if err == nil && found {
			return item, nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = nil
		}
	}
	if lastErr != nil {
		return Item{}, fmt.Errorf("%w: %v", ErrDHTUnavailable, lastErr)
	}
	return Item{}, ErrFeedNotFound
}

type bootstrapObserved struct {
	statement keys.Statement
	source    StatementSource
}

type bootstrapAggregate struct {
	statement keys.Statement
	firstSeen time.Time
	sources   []StatementSource
}

// fetchBootstrapStatements asks the operator key for new-feed-key items and
// each trustee key for the two trustee-kind items, exactly as the lookup
// order names them.
func fetchBootstrapStatements(ctx context.Context, dht swarm.DHT, address keys.FeedAddress, root keys.RootStatement) ([]bootstrapObserved, []IgnoredStatement, []StatementItem, error) {
	type query struct {
		signer ed25519.PublicKey
		kind   keys.StatementKind
	}
	queries := make([]query, 0, 1+2*len(root.TrusteeKeys))
	queries = append(queries, query{signer: root.OperatorKey, kind: keys.KindNewFeedKey})
	for _, trustee := range root.TrusteeKeys {
		queries = append(queries,
			query{signer: trustee, kind: keys.KindNewTrustee},
			query{signer: trustee, kind: keys.KindNewOperatorKey},
		)
	}

	var observed []bootstrapObserved
	var ignored []IgnoredStatement
	var items []StatementItem
	for _, query := range queries {
		source := StatementSource{
			Origin: StatementFromDHT,
			Signer: append(ed25519.PublicKey(nil), query.signer...),
			Kind:   query.kind,
		}
		salt, err := StatementSalt(address.RootHash, query.kind)
		if err != nil {
			ignored = append(ignored, IgnoredStatement{
				Sources: []StatementSource{source},
				Reason:  fmt.Sprintf("key statement lookup: %v", err),
			})
			continue
		}
		var key [keys.PublicKeySize]byte
		copy(key[:], query.signer)
		value, sequence, signature, found, err := getBootstrapStatementItem(ctx, dht, key, salt)
		if err != nil {
			return nil, nil, nil, err
		}
		if !found {
			continue
		}
		item := Item{Key: key, Salt: salt, Sequence: sequence, Value: value, Signature: signature}
		if !item.Verify() {
			ignored = append(ignored, IgnoredStatement{
				Sources: []StatementSource{source},
				Reason:  "key statement item: BEP 44 signature does not verify",
			})
			continue
		}
		statementBytes, err := ParseStatementValue(value)
		if err != nil {
			ignored = append(ignored, IgnoredStatement{
				Sources: []StatementSource{source},
				Reason:  err.Error(),
			})
			continue
		}
		statement, err := keys.ParseStatement(statementBytes)
		if err != nil {
			ignored = append(ignored, IgnoredStatement{
				Sources: []StatementSource{source},
				Reason:  fmt.Sprintf("key statement: %v", err),
			})
			continue
		}
		observed = append(observed, bootstrapObserved{statement: statement, source: source})
		items = append(items, StatementItem{
			Item:      item.Clone(),
			Statement: statement,
			Signer:    append(ed25519.PublicKey(nil), query.signer...),
			Kind:      query.kind,
		})
	}
	return observed, ignored, items, nil
}

func getBootstrapStatementItem(ctx context.Context, dht swarm.DHT, key [keys.PublicKeySize]byte, salt []byte) ([]byte, int64, [keys.SignatureSize]byte, bool, error) {
	var lastErr error
	for attempt := 0; attempt < RootLookupAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, [keys.SignatureSize]byte{}, false, err
		}
		value, sequence, signature, err := dht.GetMutable(ctx, key, salt)
		if errors.Is(err, swarm.ErrNotFound) {
			return nil, 0, [keys.SignatureSize]byte{}, false, nil
		}
		if err == nil {
			return value, sequence, signature, true, nil
		}
		lastErr = err
	}
	return nil, 0, [keys.SignatureSize]byte{}, false, fmt.Errorf("%w: %v", ErrDHTUnavailable, lastErr)
}

// mergeBootstrapStatements unions held statements with the fetched ones. A
// held statement is never dropped because the DHT did not return it. Copies
// with one Statement ID share one aggregate and keep every source and the
// earliest first-seen time.
func mergeBootstrapStatements(held []keys.ObservedStatement, fetched []bootstrapObserved) (map[string]*bootstrapAggregate, []*bootstrapAggregate) {
	aggregates := make(map[string]*bootstrapAggregate)
	var order []*bootstrapAggregate

	add := func(statement keys.Statement, firstSeen time.Time, source StatementSource) {
		id := statement.StatementID()
		key := id
		if key == "" {
			// Malformed statements have no Statement ID and must not be
			// merged with one another by an empty map key.
			key = fmt.Sprintf("\x00malformed-%d", len(order))
		}
		if aggregate, ok := aggregates[key]; ok {
			aggregate.statement = mergeStatementCopies(aggregate.statement, statement)
			aggregate.firstSeen = earlierTime(aggregate.firstSeen, firstSeen)
			aggregate.sources = append(aggregate.sources, source)
			return
		}
		aggregate := &bootstrapAggregate{
			statement: statement,
			firstSeen: firstSeen,
			sources:   []StatementSource{source},
		}
		aggregates[key] = aggregate
		order = append(order, aggregate)
	}

	for _, observed := range held {
		add(observed.Statement, observed.FirstSeen, StatementSource{
			Origin: StatementFromHeld,
			Kind:   observed.Statement.Kind,
		})
	}
	for _, observed := range fetched {
		add(observed.statement, time.Time{}, observed.source)
	}
	return aggregates, order
}

func mergeStatementCopies(a, b keys.Statement) keys.Statement {
	if len(a.SignedBytes()) == 0 {
		return b
	}
	if len(b.SignedBytes()) == 0 {
		return a
	}
	combined := make([]keys.Signature, 0, len(a.Signatures)+len(b.Signatures))
	combined = append(combined, a.Signatures...)
	combined = append(combined, b.Signatures...)
	a.Signatures = combined
	return a
}

func earlierTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() {
		return a
	}
	if b.Before(a) {
		return b
	}
	return a
}

func recordBootstrapFirstSeen(order []*bootstrapAggregate, recorder FirstSeenRecorder, now time.Time) ([]FoundStatement, error) {
	statements := make([]FoundStatement, 0, len(order))
	for _, aggregate := range order {
		id := aggregate.statement.StatementID()
		seen := aggregate.firstSeen
		if id != "" && recorder != nil {
			recorded, err := recorder.RecordKeyStatementFirstSeen(id, now)
			if err != nil {
				return nil, fmt.Errorf("feed: record first-seen time for %s: %w", id, err)
			}
			seen = earlierTime(seen, recorded)
		}
		if seen.IsZero() {
			seen = now
		}
		aggregate.firstSeen = seen
		statements = append(statements, FoundStatement{
			Statement: aggregate.statement,
			FirstSeen: seen,
			Sources:   append([]StatementSource(nil), aggregate.sources...),
		})
	}
	return statements, nil
}

func bootstrapIgnored(set keys.KeySet, order []*bootstrapAggregate) []IgnoredStatement {
	byID := make(map[string]*bootstrapAggregate, len(order))
	for _, candidate := range order {
		id := candidate.statement.StatementID()
		if id == "" {
			id = "\x00" + string(candidate.statement.Encode())
		}
		byID[id] = candidate
	}
	ignored := make([]IgnoredStatement, 0, len(set.Ignored))
	for _, item := range set.Ignored {
		id := item.Statement.StatementID()
		lookup := id
		if lookup == "" {
			lookup = "\x00" + string(item.Statement.Encode())
		}
		aggregate := byID[lookup]
		entry := IgnoredStatement{
			Statement:    item.Statement,
			Reason:       item.Reason,
			Authorized:   item.Authorized,
			InKeyHistory: item.InKeyHistory,
		}
		if aggregate != nil {
			entry.FirstSeen = aggregate.firstSeen
			entry.Sources = append([]StatementSource(nil), aggregate.sources...)
		}
		ignored = append(ignored, entry)
	}
	return ignored
}
