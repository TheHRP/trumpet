package keys

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"
)

var (
	// ErrInvalidRootStatement means the root statement cannot anchor a key
	// set. A resolver cannot trust any statement without a valid root.
	ErrInvalidRootStatement = errors.New("keys: invalid root statement for key set")
)

// ObservedStatement is one key statement and the time this client first saw
// it. FirstSeen is an input, not something the resolver reads from a clock.
// TOOT-24 does not start any timer; TOOT-71 uses these times for succession.
type ObservedStatement struct {
	Statement Statement
	FirstSeen time.Time
}

// StatementObservation is an alias for ObservedStatement.
type StatementObservation = ObservedStatement

// SeenStatement is an alias for ObservedStatement.
type SeenStatement = ObservedStatement

// TimedStatement is an alias for ObservedStatement.
type TimedStatement = ObservedStatement

// FeedKeyTerm is one valid new-feed-key statement in a feed's key history.
//
// The key may sign index entries strictly after Anchor, up to and including
// the next term's Anchor. The last term signs every entry after Anchor.
// Sequence 1 is anchored at the root Statement ID, as TOOT-19 and TOOT-25
// specify, or at the cutoff in a fork; later terms use the statement's after
// field.
type FeedKeyTerm struct {
	FeedKey     ed25519.PublicKey
	Statement   Statement
	StatementID string
	Sequence    uint64
	Anchor      string
}

// FeedKeyAuthorization is an alias for FeedKeyTerm.
type FeedKeyAuthorization = FeedKeyTerm

// Key returns a copy of the feed key named by this term.
func (t FeedKeyTerm) Key() ed25519.PublicKey {
	return clonePublicKey(t.FeedKey)
}

// PublicKey returns a copy of the feed key named by this term.
func (t FeedKeyTerm) PublicKey() ed25519.PublicKey {
	return clonePublicKey(t.FeedKey)
}

// After returns the entry-hash anchor after which this key signs. It is the
// root Statement ID for sequence 1.
func (t FeedKeyTerm) After() string {
	return t.Anchor
}

// SignsEntriesAfter returns the entry-hash anchor after which this key signs.
func (t FeedKeyTerm) SignsEntriesAfter() string {
	return t.Anchor
}

// KeyFreeze is one key that a freeze in force names. Entries that the key signed
// after the entry After do not count.
type KeyFreeze struct {
	Key ed25519.PublicKey
	// Operator is set for an operator key. Otherwise Key is a feed key.
	Operator bool
	// After is the cutoff: the hash of the last entry that still counts, or the
	// hash that the first entry of the feed's own log names as previous.
	After       string
	Statement   Statement
	StatementID string
}

// IgnoredStatement is a statement the resolver did not apply, with a reason a
// person can read. New-trustee, new-operator-key and veto statements are
// reported here as "not applied yet": this version recognises them but does
// not change the key set for them.
type IgnoredStatement struct {
	Statement Statement
	Reason    string
	// Authorized reports whether the statement's own signatures satisfy its
	// kind's signer rule, before key-history position is considered.
	Authorized bool
	// InKeyHistory reports whether the statement fits the gapless,
	// hash-linked key history, even when this version does not apply its
	// effect yet.
	InKeyHistory bool
}

// IgnoredKeyStatement is an alias for IgnoredStatement.
type IgnoredKeyStatement = IgnoredStatement

// StatementID returns the ignored statement's Statement ID, or "" when the
// statement is malformed.
func (i IgnoredStatement) StatementID() string {
	return i.Statement.StatementID()
}

// String returns the reason for ignoring the statement.
func (i IgnoredStatement) String() string {
	return i.Reason
}

// KeySet is the answer to "which keys does this client trust right now, and
// which key was allowed to sign what?".
//
// FeedKey is nil when no feed key has been named yet, and when the last one
// named is frozen: NamesFeedKey tells the two apart. OperatorKey and
// TrusteeKeys start at the root statement; this version does not apply
// new-operator-key or new-trustee statements. FeedKeyHistory holds every
// valid feed-key term in key-history order, so an entry verifier can keep
// accepting an earlier feed key's entries at or before the replacement's
// anchor.
type KeySet struct {
	FeedKey        ed25519.PublicKey
	OperatorKey    ed25519.PublicKey
	TrusteeKeys    []ed25519.PublicKey
	Ignored        []IgnoredStatement
	FeedKeyHistory []FeedKeyTerm
	// Freezes holds every freeze in force, one element for each key it names,
	// ordered by sequence and then by Statement ID. Several can name one key;
	// the earliest cutoff in the log then counts.
	Freezes []KeyFreeze
	// KeyHistoryStatements is every authorized statement that fits the
	// gapless chain or is an alternative at a fork, in resolver order. It
	// includes replacement kinds this version does not apply yet, so a
	// follower can compare a candidate's complete key history.
	KeyHistoryStatements []Statement
	// Forked reports that two valid statements compete for one key-history
	// position. The resolver does not choose between them.
	Forked bool
	// ForkSequence is the key-history sequence at which Forked was found.
	// It is 0 when no fork was found.
	ForkSequence uint64
	Err          error
}

// OK reports whether the resolver had a valid root statement to work from.
func (k KeySet) OK() bool {
	return k.Err == nil
}

// HasFeedKey reports whether a feed key is current: named, and not frozen.
func (k KeySet) HasFeedKey() bool {
	return len(k.FeedKey) == PublicKeySize
}

// NamesFeedKey reports whether key history names a feed key, frozen or not. A
// freeze can cut even the first statement that named one, so any freeze in force
// counts too: a key set with a freeze never gives way to an older one without it.
func (k KeySet) NamesFeedKey() bool {
	return k.HasFeedKey() || len(k.FeedKeyHistory) > 0 || len(k.Freezes) > 0
}

// Cuts reports whether a freeze takes the effect from statement: a frozen
// operator key signed it, for a place after the statement the freeze hangs from.
func (k KeySet) Cuts(statement Statement) bool {
	return len(cutBy(k.Freezes, statement)) > 0
}

// CutFeedKey is a feed key that a cut statement names.
type CutFeedKey struct {
	Key ed25519.PublicKey
	// Freezes has the Statement IDs of the freezes that cut the statement.
	Freezes []string
}

// CutFeedKeys returns the feed keys that the statements a freeze cut name.
func (k KeySet) CutFeedKeys() []CutFeedKey {
	var cut []CutFeedKey
	for _, ignored := range k.Ignored {
		if by := cutBy(k.Freezes, ignored.Statement); ignored.Authorized && len(by) > 0 {
			cut = append(cut, CutFeedKey{Key: ignored.Statement.FeedKey, Freezes: by})
		}
	}
	return cut
}

// WithFreezes returns k with these freezes in force instead of its own. Feed-key
// terms that they cut are gone, and a frozen feed key is not current.
func (k KeySet) WithFreezes(freezes []KeyFreeze) KeySet {
	k.Freezes = freezes
	var terms []FeedKeyTerm
	for _, term := range k.FeedKeyHistory {
		if !k.Cuts(term.Statement) {
			terms = append(terms, term)
		}
	}
	k.FeedKeyHistory = terms
	k.FeedKey = nil
	if len(terms) > 0 {
		if last := terms[len(terms)-1].FeedKey; !k.frozenFeedKey(last) {
			k.FeedKey = clonePublicKey(last)
		}
	}
	return k
}

func (k KeySet) frozenFeedKey(public ed25519.PublicKey) bool {
	return slices.ContainsFunc(k.Freezes, func(freeze KeyFreeze) bool { return !freeze.Operator && bytes.Equal(freeze.Key, public) })
}

// cutBy returns the Statement IDs of the freezes that cut statement.
func cutBy(freezes []KeyFreeze, statement Statement) (ids []string) {
	if statement.Kind != KindNewFeedKey {
		return nil
	}
	for _, freeze := range freezes {
		if freeze.Operator && statement.Sequence >= freeze.Statement.Sequence && statement.CheckSignatures().Contains(freeze.Key) {
			ids = append(ids, freeze.StatementID)
		}
	}
	return ids
}

// FeedKeyNamed is an alias for HasFeedKey.
func (k KeySet) FeedKeyNamed() bool {
	return k.HasFeedKey()
}

// FeedKeyStatus returns the current feed key in its common text form, or
// "none named yet" when key history has not named one.
func (k KeySet) FeedKeyStatus() string {
	if !k.HasFeedKey() {
		return "none named yet"
	}
	return EncodePublicKey(k.FeedKey)
}

// CurrentFeedKey returns a copy of the current feed key, or nil when no feed
// key has been named yet.
func (k KeySet) CurrentFeedKey() ed25519.PublicKey {
	return clonePublicKey(k.FeedKey)
}

// CurrentOperatorKey returns a copy of the current operator key.
func (k KeySet) CurrentOperatorKey() ed25519.PublicKey {
	return clonePublicKey(k.OperatorKey)
}

// CurrentTrusteeKeys returns a copy of the current five trustee keys.
func (k KeySet) CurrentTrusteeKeys() []ed25519.PublicKey {
	return clonePublicKeys(k.TrusteeKeys)
}

// IgnoredStatements returns a copy of the statements that were not applied,
// with their reasons.
func (k KeySet) IgnoredStatements() []IgnoredStatement {
	return append([]IgnoredStatement(nil), k.Ignored...)
}

// FeedKeys returns the valid feed-key terms in key-history order.
func (k KeySet) FeedKeys() []FeedKeyTerm {
	return append([]FeedKeyTerm(nil), k.FeedKeyHistory...)
}

// FeedKeyFor answers whether public was ever a valid feed key for this feed
// and, if so, returns the term that named it. When a key is named by more than
// one statement, the first term is returned.
func (k KeySet) FeedKeyFor(public ed25519.PublicKey) (FeedKeyTerm, bool) {
	for _, term := range k.FeedKeyHistory {
		if bytes.Equal(term.FeedKey, public) {
			return term, true
		}
	}
	return FeedKeyTerm{}, false
}

// FeedKeyStatement returns the first statement in this feed's key history
// that named public as a feed key.
func (k KeySet) FeedKeyStatement(public ed25519.PublicKey) (Statement, bool) {
	term, ok := k.FeedKeyFor(public)
	if !ok {
		return Statement{}, false
	}
	return term.Statement, true
}

// WasFeedKey reports whether public was ever a valid feed key for this feed,
// including a key that a later statement replaced.
func (k KeySet) WasFeedKey(public ed25519.PublicKey) bool {
	_, ok := k.FeedKeyFor(public)
	return ok
}

// EverFeedKey is an alias for WasFeedKey.
func (k KeySet) EverFeedKey(public ed25519.PublicKey) bool {
	return k.WasFeedKey(public)
}

// ResolveKeySet answers which keys this client trusts from root, a list of
// key statements with their first-seen times, and a clock reading.
//
// It is a pure function: it reads no clock, file or network, and it does not
// mutate root or statements. now is a parameter for the statement timer
// rules that TOOT-71 adds; this version has no timer, so now does not change
// the result.
//
// The rules are TOOT-19's key history, restricted to what TOOT-24 applies:
//
//   - The root supplies the operator key and the five trustee keys. It names
//     no feed key.
//   - Sequence 1 must be a new-feed-key statement signed by the root
//     operator key and naming the root Statement ID as previous. Each later
//     statement must take the next sequence and name the preceding valid
//     statement's ID. The last valid new-feed-key in that gapless history is
//     the current feed key; an older statement cannot undo a newer one.
//   - A new-feed-key statement must be signed by the operator key in force.
//     Because new-operator-key statements are not applied yet, that is the
//     root operator key in this version.
//   - A statement for another feed, a malformed statement, a statement with
//     no valid signature, an unauthorised statement and an unknown kind are
//     ignored with a reason. New-trustee, new-operator-key and veto statements
//     are recognised and reported as "not applied yet"; they change nothing.
//   - A freeze that a majority of the trustees signed is in force as soon as it
//     is in the list, whenever that is, and no veto changes that. It hangs from a
//     statement of the key history, or from the root, and must name a feed or
//     operator key named there or before. A frozen feed key is not current, and
//     a new-feed-key that a frozen operator key signed for a later place has no
//     effect. A freeze or a veto takes no place in key history.
//   - Every valid feed-key term is kept in FeedKeyHistory with the anchor
//     after which it signs, so an index verifier can tell which key was
//     allowed to sign an entry at a given position.
//
// A fork at a sequence stops the history at the last unambiguous statement;
// this version does not choose between two valid statements with the same
// sequence and parent.
func ResolveKeySet(root RootStatement, statements []ObservedStatement, now time.Time) KeySet {
	// now belongs to the signature so TOOT-71 can add timers without changing
	// callers. No rule in this version reads it.
	_ = now

	if err := ValidateRootStatement(root); err != nil {
		return KeySet{Err: fmt.Errorf("%w: %v", ErrInvalidRootStatement, err)}
	}

	set := KeySet{
		OperatorKey: clonePublicKey(root.OperatorKey),
		TrusteeKeys: clonePublicKeys(root.TrusteeKeys),
	}
	rootID := root.StatementID()

	candidates := mergeObservedStatements(statements)
	resolved := make([]*resolverCandidate, 0, len(candidates))
	for _, observed := range candidates {
		resolved = append(resolved, classifyStatement(root, rootID, observed))
	}
	sort.Slice(resolved, func(i, j int) bool {
		return resolverCandidateLess(resolved[i], resolved[j])
	})

	set.Freezes = resolveFreezes(root, resolved)
	// A cut statement gives way, unless trustees have built on it: it then keeps
	// its place, without effect.
	type place struct {
		id       string
		sequence uint64
	}
	builtOn := make(map[place]bool)
	for _, candidate := range resolved {
		if candidate.authorized && !candidate.kind.Side() && !candidate.kind.SignedByOperator() {
			builtOn[place{candidate.statement.Previous, candidate.sequence - 1}] = true
		}
	}

	// Walk the valid, gapless key history from the root. A statement that is
	// not the next link cannot extend it, whatever order it arrived in.
	alive := true
	previousSequence := uint64(0)
	previousID := rootID
	applied := make(map[*resolverCandidate]bool)
	// chainValid marks every statement, including replacement kinds this
	// version does not apply, that fits the gapless hash-linked chain.
	chainValid := make(map[*resolverCandidate]bool)
	historyStatements := make(map[*resolverCandidate]bool)
	forked := make(map[*resolverCandidate]bool)

	for start := 0; start < len(resolved); {
		end := start
		sequence := resolved[start].sequence
		for end < len(resolved) && resolved[end].sequence == sequence {
			end++
		}
		group := resolved[start:end]
		start = end

		if sequence == 0 {
			continue
		}
		if !alive {
			continue
		}
		if sequence != previousSequence+1 {
			alive = false
			continue
		}

		var links []*resolverCandidate
		for _, candidate := range group {
			if !candidate.authorized || candidate.kind.Side() {
				// A side statement takes no place in the chain, so it neither
				// extends key history nor forks it.
				continue
			}
			if sequence == 1 {
				// Sequence 1 must be the first feed key, anchored at the root.
				if candidate.kind != KindNewFeedKey || candidate.statement.Previous != rootID {
					continue
				}
			} else if candidate.statement.Previous != previousID {
				continue
			}
			if set.Cuts(candidate.statement) && !builtOn[place{candidate.id, sequence}] {
				continue
			}
			links = append(links, candidate)
		}

		if len(links) == 0 {
			alive = false
			continue
		}
		if len(links) > 1 {
			// Two different valid statements with the same sequence and
			// parent are a fork. Arrival order, hash order and signature
			// count must not choose between them.
			set.Forked = true
			set.ForkSequence = sequence
			for _, candidate := range links {
				forked[candidate] = true
				historyStatements[candidate] = true
			}
			alive = false
			continue
		}

		link := links[0]
		chainValid[link] = true
		historyStatements[link] = true
		previousSequence = sequence
		previousID = link.id
		if link.kind != KindNewFeedKey {
			// Recognised and reported as "not applied yet" by classify.
			continue
		}
		if set.Cuts(link.statement) {
			continue
		}

		applied[link] = true
		anchor := link.statement.After
		if sequence == 1 {
			anchor = rootID
			if root.IsFork() {
				anchor = root.Adoption.Cutoff
			}
		}
		set.FeedKeyHistory = append(set.FeedKeyHistory, FeedKeyTerm{
			FeedKey:     clonePublicKey(link.statement.FeedKey),
			Statement:   link.statement,
			StatementID: link.id,
			Sequence:    sequence,
			Anchor:      anchor,
		})
	}

	set = set.WithFreezes(set.Freezes)

	for _, candidate := range resolved {
		switch {
		case candidate.reason != "":
			set.Ignored = append(set.Ignored, IgnoredStatement{
				Statement:    candidate.statement,
				Reason:       candidate.reason,
				Authorized:   candidate.authorized,
				InKeyHistory: historyStatements[candidate],
			})
		case candidate.kind == KindNewFeedKey && !applied[candidate]:
			reason := "new feed key: not part of the valid key history"
			freeze := cutBy(set.Freezes, candidate.statement)
			switch {
			case len(freeze) > 0:
				reason = fmt.Sprintf("new feed key: signed by an operator key that freeze %s froze before sequence %d", freeze[0], candidate.sequence)
			case forked[candidate]:
				reason = fmt.Sprintf("new feed key: fork in key history at sequence %d", candidate.sequence)
			case candidate.sequence == 1 && candidate.statement.Previous != rootID:
				reason = "new feed key: sequence 1 must name the root Statement ID as previous"
			case candidate.sequence > 0:
				reason = fmt.Sprintf("new feed key: sequence %d does not extend the valid key history", candidate.sequence)
			}
			set.Ignored = append(set.Ignored, IgnoredStatement{
				Statement:    candidate.statement,
				Reason:       reason,
				Authorized:   candidate.authorized,
				InKeyHistory: historyStatements[candidate],
			})
		}
	}

	for _, candidate := range resolved {
		if historyStatements[candidate] {
			set.KeyHistoryStatements = append(set.KeyHistoryStatements, candidate.statement)
		}
	}
	return set
}

// ResolveKeys is an alias for ResolveKeySet.
func ResolveKeys(root RootStatement, statements []ObservedStatement, now time.Time) KeySet {
	return ResolveKeySet(root, statements, now)
}

// Resolve is an alias for ResolveKeySet.
func Resolve(root RootStatement, statements []ObservedStatement, now time.Time) KeySet {
	return ResolveKeySet(root, statements, now)
}

// resolveFreezes returns the freezes in force. A freeze that is not gets its
// reason. The order in which statements arrived does not matter, and neither does
// a fork in key history: a freeze can hang from either branch.
func resolveFreezes(root RootStatement, resolved []*resolverCandidate) []KeyFreeze {
	rootID := root.StatementID()
	chain := make(map[string]Statement)
	for _, candidate := range resolved {
		if candidate.authorized && !candidate.kind.Side() {
			chain[candidate.id] = candidate.statement
		}
	}
	// named returns the feed and operator keys that key history names up to the
	// statement id, and false if that statement is not linked to the root.
	named := func(id string, sequence uint64) (feedKeys, operators []ed25519.PublicKey, ok bool) {
		operators = append(operators, root.OperatorKey)
		for ; sequence > 0; sequence-- {
			statement, held := chain[id]
			if !held || statement.Sequence != sequence || sequence == 1 && statement.Kind != KindNewFeedKey {
				return nil, nil, false
			}
			switch statement.Kind {
			case KindNewFeedKey:
				feedKeys = append(feedKeys, statement.FeedKey)
			case KindNewOperatorKey:
				operators = append(operators, statement.Operator)
			}
			id = statement.Previous
		}
		return feedKeys, operators, id == rootID
	}
	cutoff := func(after string) string {
		if after == rootID && root.IsFork() {
			return root.Adoption.Cutoff // before the fork's own first entry
		}
		return after
	}

	var freezes []KeyFreeze
	for _, candidate := range resolved {
		if candidate.kind != KindFreeze || !candidate.authorized {
			continue
		}
		statement := candidate.statement
		feedKeys, operators, ok := named(statement.Previous, statement.Sequence-1)
		switch {
		case !ok:
			candidate.reason = "freeze: the key statement it hangs from is not in the key history held here"
			continue
		case statement.FeedKey != nil && !containsPublicKey(feedKeys, statement.FeedKey),
			statement.Operator != nil && !containsPublicKey(operators, statement.Operator):
			candidate.reason = "freeze: names a key that key history does not name at or before the statement it hangs from"
			continue
		}
		if statement.FeedKey != nil {
			freezes = append(freezes, KeyFreeze{Key: clonePublicKey(statement.FeedKey), After: cutoff(statement.FeedAfter), Statement: statement, StatementID: candidate.id})
		}
		if statement.Operator != nil {
			freezes = append(freezes, KeyFreeze{Key: clonePublicKey(statement.Operator), Operator: true, After: cutoff(statement.OperatorAfter), Statement: statement, StatementID: candidate.id})
		}
	}
	return freezes
}

type resolverCandidate struct {
	statement  Statement
	observed   ObservedStatement
	id         string
	kind       StatementKind
	sequence   uint64
	authorized bool
	reason     string
}

// classifyStatement applies the checks that do not depend on key-history
// position. Chain linkage is decided by ResolveKeySet.
func classifyStatement(root RootStatement, rootID string, observed ObservedStatement) *resolverCandidate {
	statement := observed.Statement
	candidate := &resolverCandidate{
		statement: statement,
		observed:  observed,
		id:        statement.StatementID(),
		kind:      statement.Kind,
		sequence:  statement.Sequence,
	}

	if candidate.id == "" || statement.SignedBytes() == nil {
		candidate.reason = "key statement: malformed statement"
		return candidate
	}
	if statement.Sequence == 0 {
		candidate.reason = fmt.Sprintf("%s: invalid sequence 0", statement.Kind.Name())
		return candidate
	}
	if statement.Feed != rootID {
		candidate.reason = fmt.Sprintf("%s: statement is for another feed", statement.Kind.Name())
		return candidate
	}
	if !statement.Kind.Known() {
		candidate.reason = fmt.Sprintf("unknown key statement kind %q", string(statement.Kind))
		return candidate
	}

	check := statement.CheckSignatures()
	authorization, err := statement.Authorize(root.OperatorKey, root.TrusteeKeys)

	if statement.Kind != KindNewFeedKey && statement.Kind != KindFreeze {
		// This version recognises these kinds but does not apply them. Keep the
		// exact phrase "not applied yet" in every reason for them, and add
		// the authorization detail so the report is useful to a person.
		switch {
		case err == nil:
			candidate.authorized = true
			candidate.reason = fmt.Sprintf("%s: not applied yet", statement.Kind.Name())
		case len(check.Valid) == 0:
			candidate.reason = fmt.Sprintf("%s: not applied yet; no valid signature", statement.Kind.Name())
		default:
			candidate.reason = fmt.Sprintf("%s: not applied yet; %s", statement.Kind.Name(), authorization.Reason)
		}
		return candidate
	}

	if err != nil {
		if len(check.Valid) == 0 {
			candidate.reason = fmt.Sprintf("%s: no valid signature", statement.Kind.Name())
		} else {
			candidate.reason = authorization.Reason
		}
		return candidate
	}
	candidate.authorized = true
	return candidate
}

// mergeObservedStatements unions copies of one statement, which may have
// arrived with different signature lines, without mutating the caller's
// statements. Signature unions are part of TOOT-19: signers can exchange one
// file offline and a partially signed statement is not a fork.
func mergeObservedStatements(statements []ObservedStatement) []ObservedStatement {
	merged := make([]ObservedStatement, 0, len(statements))
	byID := make(map[string]int, len(statements))
	for _, observed := range statements {
		id := observed.Statement.StatementID()
		if id == "" {
			merged = append(merged, observed)
			continue
		}
		if index, ok := byID[id]; ok {
			existing := &merged[index]
			combined := make([]Signature, 0, len(existing.Statement.Signatures)+len(observed.Statement.Signatures))
			combined = append(combined, existing.Statement.Signatures...)
			combined = append(combined, observed.Statement.Signatures...)
			existing.Statement.Signatures = combined
			if observed.FirstSeen.Before(existing.FirstSeen) {
				existing.FirstSeen = observed.FirstSeen
			}
			continue
		}
		byID[id] = len(merged)
		merged = append(merged, observed)
	}
	for i := range merged {
		signatures := append([]Signature(nil), merged[i].Statement.Signatures...)
		sort.Slice(signatures, func(a, b int) bool {
			return signatureLess(signatures[a], signatures[b])
		})
		merged[i].Statement.Signatures = signatures
	}
	return merged
}

func signatureLess(a, b Signature) bool {
	if c := bytes.Compare(a.Signer, b.Signer); c != 0 {
		return c < 0
	}
	if c := bytes.Compare(a.Bytes, b.Bytes); c != 0 {
		return c < 0
	}
	return errorString(a.Err) < errorString(b.Err)
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func resolverCandidateLess(a, b *resolverCandidate) bool {
	if a.sequence != b.sequence {
		return a.sequence < b.sequence
	}
	if a.id != b.id {
		return a.id < b.id
	}
	if a.kind != b.kind {
		return a.kind < b.kind
	}
	if a.statement.Feed != b.statement.Feed {
		return a.statement.Feed < b.statement.Feed
	}
	if a.statement.Previous != b.statement.Previous {
		return a.statement.Previous < b.statement.Previous
	}
	if c := bytes.Compare(a.statement.Encode(), b.statement.Encode()); c != 0 {
		return c < 0
	}
	return a.observed.FirstSeen.Before(b.observed.FirstSeen)
}

func clonePublicKeys(publicKeys []ed25519.PublicKey) []ed25519.PublicKey {
	cloned := make([]ed25519.PublicKey, len(publicKeys))
	for i, public := range publicKeys {
		cloned[i] = clonePublicKey(public)
	}
	return cloned
}
