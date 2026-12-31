package keys_test

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

var (
	toot24Now = time.Unix(1700000000, 0).UTC()
	toot24T0  = time.Unix(1699999000, 0).UTC()
)

func toot24Observation(statement keys.Statement, firstSeen time.Time) keys.ObservedStatement {
	return keys.ObservedStatement{Statement: statement, FirstSeen: firstSeen}
}

func toot24FeedKeyStatement(t *testing.T, root keys.RootStatement, sequence uint64, previous, keyRole string, signers ...string) keys.Statement {
	t.Helper()
	var after []string
	if sequence > 1 {
		after = append(after, toot22After)
	}
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), sequence, previous, toot22Public(t, keyRole), after...)
	if err != nil {
		t.Fatalf("NewFeedKeyStatement: %v", err)
	}
	for _, signer := range signers {
		statement = statement.AddSignature(toot22Key(t, signer))
	}
	return statement
}

func toot24Reasons(set keys.KeySet) []string {
	reasons := make([]string, len(set.Ignored))
	for i, ignored := range set.Ignored {
		reasons[i] = ignored.Reason
	}
	return reasons
}

func toot24HasReason(set keys.KeySet, words string) bool {
	for _, ignored := range set.Ignored {
		if strings.Contains(ignored.Reason, words) {
			return true
		}
	}
	return false
}

func TestTOOT24RootOnlyNamesNoFeedKey(t *testing.T) {
	root := toot21MustRoot(t)
	set := keys.ResolveKeySet(root, nil, toot24Now)

	if !set.OK() {
		t.Fatalf("OK = false, Err = %v", set.Err)
	}
	if set.HasFeedKey() || set.FeedKey != nil {
		t.Fatalf("feed key = %v, want none named yet", set.FeedKey)
	}
	if got := set.FeedKeyStatus(); got != "none named yet" {
		t.Fatalf("FeedKeyStatus = %q, want %q", got, "none named yet")
	}
	if !bytes.Equal(set.OperatorKey, root.OperatorKey) {
		t.Fatalf("operator key = %x, want root operator key", set.OperatorKey)
	}
	if len(set.TrusteeKeys) != keys.RootTrusteeCount {
		t.Fatalf("trustee keys = %d, want %d", len(set.TrusteeKeys), keys.RootTrusteeCount)
	}
	for i := range root.TrusteeKeys {
		if !bytes.Equal(set.TrusteeKeys[i], root.TrusteeKeys[i]) {
			t.Fatalf("trustee key %d = %x, want %x", i+1, set.TrusteeKeys[i], root.TrusteeKeys[i])
		}
	}
	if len(set.Ignored) != 0 {
		t.Fatalf("ignored = %v, want none", toot24Reasons(set))
	}
	if len(set.FeedKeyHistory) != 0 {
		t.Fatalf("feed key history = %d terms, want none", len(set.FeedKeyHistory))
	}
}

func TestTOOT24OneFeedKeyStatement(t *testing.T) {
	root := toot21MustRoot(t)
	sequence1 := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")
	set := keys.ResolveKeySet(root, []keys.ObservedStatement{
		toot24Observation(sequence1, toot24T0),
	}, toot24Now)

	if !set.HasFeedKey() {
		t.Fatalf("no current feed key, ignored = %v", toot24Reasons(set))
	}
	if want := toot22Public(t, "feedkey1"); !bytes.Equal(set.FeedKey, want) {
		t.Fatalf("feed key = %x, want %x", set.FeedKey, want)
	}
	if len(set.FeedKeyHistory) != 1 {
		t.Fatalf("feed key history = %d terms, want 1", len(set.FeedKeyHistory))
	}
	term := set.FeedKeyHistory[0]
	if term.Sequence != 1 || term.StatementID != sequence1.StatementID() {
		t.Fatalf("term sequence/ID = %d/%q, want 1/%q", term.Sequence, term.StatementID, sequence1.StatementID())
	}
	if term.Anchor != root.StatementID() {
		t.Fatalf("term anchor = %q, want root Statement ID %q", term.Anchor, root.StatementID())
	}
	if !set.WasFeedKey(toot22Public(t, "feedkey1")) {
		t.Fatal("WasFeedKey(feed key 1) = false")
	}
	if set.WasFeedKey(toot22Public(t, "feedkey2")) {
		t.Fatal("WasFeedKey(feed key 2) = true")
	}
	if _, ok := set.FeedKeyStatement(toot22Public(t, "feedkey1")); !ok {
		t.Fatal("FeedKeyStatement(feed key 1) did not find the statement")
	}
}

func TestTOOT24TwoFeedKeyStatementsAreIndependentOfArrivalOrder(t *testing.T) {
	root := toot21MustRoot(t)
	sequence1 := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")
	sequence2 := toot24FeedKeyStatement(t, root, 2, sequence1.StatementID(), "feedkey2", "operator1")
	first := toot24Observation(sequence1, toot24T0)
	second := toot24Observation(sequence2, toot24T0.Add(time.Minute))

	forward := keys.ResolveKeySet(root, []keys.ObservedStatement{first, second}, toot24Now)
	reverse := keys.ResolveKeySet(root, []keys.ObservedStatement{second, first}, toot24Now)

	if !reflect.DeepEqual(forward, reverse) {
		t.Fatalf("arrival order changed the result:\nforward = %+v\nreverse = %+v", forward, reverse)
	}
	if want := toot22Public(t, "feedkey2"); !bytes.Equal(forward.FeedKey, want) {
		t.Fatalf("current feed key = %x, want the newer key %x", forward.FeedKey, want)
	}
	if len(forward.FeedKeyHistory) != 2 {
		t.Fatalf("feed key history = %d terms, want 2", len(forward.FeedKeyHistory))
	}
	if got := forward.FeedKeyHistory[0].Anchor; got != root.StatementID() {
		t.Fatalf("first anchor = %q, want root Statement ID", got)
	}
	if got := forward.FeedKeyHistory[1].Anchor; got != toot22After {
		t.Fatalf("second anchor = %q, want %q", got, toot22After)
	}
	if len(forward.Ignored) != 0 {
		t.Fatalf("ignored = %v, want none", toot24Reasons(forward))
	}

	// Replaying the older statement cannot undo the newer one, in either
	// arrival order.
	replayForward := keys.ResolveKeySet(root, []keys.ObservedStatement{first, second, first}, toot24Now)
	replayReverse := keys.ResolveKeySet(root, []keys.ObservedStatement{first, first, second}, toot24Now)
	if !reflect.DeepEqual(replayForward, replayReverse) {
		t.Fatal("replaying the older statement changed the result")
	}
	if !bytes.Equal(replayForward.FeedKey, forward.FeedKey) {
		t.Fatalf("replayed feed key = %x, want %x", replayForward.FeedKey, forward.FeedKey)
	}
}

func TestTOOT24FeedKeyStatementWithWrongSignerIsIgnored(t *testing.T) {
	root := toot21MustRoot(t)

	t.Run("trustee", func(t *testing.T) {
		statement := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "trustee1")
		set := keys.ResolveKeySet(root, []keys.ObservedStatement{
			toot24Observation(statement, toot24T0),
		}, toot24Now)

		if set.HasFeedKey() {
			t.Fatalf("feed key = %x, want none", set.FeedKey)
		}
		if len(set.Ignored) != 1 || !strings.Contains(set.Ignored[0].Reason, "operator signature required") {
			t.Fatalf("ignored = %v, want an operator-signature reason", toot24Reasons(set))
		}
	})

	t.Run("old feed key", func(t *testing.T) {
		sequence1 := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")
		sequence2 := toot24FeedKeyStatement(t, root, 2, sequence1.StatementID(), "feedkey2", "feedkey1")
		set := keys.ResolveKeySet(root, []keys.ObservedStatement{
			toot24Observation(sequence1, toot24T0),
			toot24Observation(sequence2, toot24T0.Add(time.Minute)),
		}, toot24Now)

		if want := toot22Public(t, "feedkey1"); !bytes.Equal(set.FeedKey, want) {
			t.Fatalf("current feed key = %x, want %x", set.FeedKey, want)
		}
		if len(set.FeedKeyHistory) != 1 {
			t.Fatalf("feed key history = %d terms, want 1", len(set.FeedKeyHistory))
		}
		if len(set.Ignored) != 1 || !strings.Contains(set.Ignored[0].Reason, "operator signature required") {
			t.Fatalf("ignored = %v, want an operator-signature reason", toot24Reasons(set))
		}
	})
}

func TestTOOT24StatementForAnotherFeedIsIgnored(t *testing.T) {
	root := toot21MustRoot(t)
	otherRoot, err := keys.NewRootStatement(
		toot22Trustees(t),
		toot22Public(t, "operator2"),
		"open",
		decodeBase32(t, toot21PolicyHash),
	)
	if err != nil {
		t.Fatalf("NewRootStatement: %v", err)
	}
	statement, err := keys.NewFeedKeyStatement(otherRoot.StatementID(), 1, otherRoot.StatementID(), toot22Public(t, "feedkey1"))
	if err != nil {
		t.Fatalf("NewFeedKeyStatement: %v", err)
	}
	statement = statement.AddSignature(toot22Key(t, "operator1"))

	set := keys.ResolveKeySet(root, []keys.ObservedStatement{
		toot24Observation(statement, toot24T0),
	}, toot24Now)

	if set.HasFeedKey() {
		t.Fatalf("feed key = %x, want none", set.FeedKey)
	}
	if len(set.Ignored) != 1 || !strings.Contains(set.Ignored[0].Reason, "another feed") {
		t.Fatalf("ignored = %v, want an another-feed reason", toot24Reasons(set))
	}
}

func TestTOOT24TrusteeAndOperatorStatementsAreNotAppliedYet(t *testing.T) {
	root := toot21MustRoot(t)
	sequence1 := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")

	trustee, err := keys.NewTrusteeStatement(
		root.StatementID(),
		2,
		sequence1.StatementID(),
		toot22Public(t, "trustee6"),
		toot22Public(t, "trustee5"),
	)
	if err != nil {
		t.Fatalf("NewTrusteeStatement: %v", err)
	}
	for _, signer := range []string{"trustee1", "trustee2", "trustee3"} {
		trustee = trustee.AddSignature(toot22Key(t, signer))
	}

	operator, err := keys.NewOperatorKeyStatement(
		root.StatementID(),
		3,
		trustee.StatementID(),
		toot22Public(t, "operator2"),
		keys.ActivationImmediate,
	)
	if err != nil {
		t.Fatalf("NewOperatorKeyStatement: %v", err)
	}
	for _, signer := range []string{"trustee1", "trustee2", "trustee3", "trustee4"} {
		operator = operator.AddSignature(toot22Key(t, signer))
	}

	set := keys.ResolveKeySet(root, []keys.ObservedStatement{
		toot24Observation(sequence1, toot24T0),
		toot24Observation(trustee, toot24T0.Add(time.Minute)),
		toot24Observation(operator, toot24T0.Add(2*time.Minute)),
	}, toot24Now)

	if want := toot22Public(t, "feedkey1"); !bytes.Equal(set.FeedKey, want) {
		t.Fatalf("feed key = %x, want unchanged %x", set.FeedKey, want)
	}
	if !bytes.Equal(set.OperatorKey, root.OperatorKey) {
		t.Fatalf("operator key changed to %x", set.OperatorKey)
	}
	for i := range root.TrusteeKeys {
		if !bytes.Equal(set.TrusteeKeys[i], root.TrusteeKeys[i]) {
			t.Fatalf("trustee keys changed at %d", i)
		}
	}
	if len(set.Ignored) != 2 {
		t.Fatalf("ignored = %v, want the trustee and operator statements", toot24Reasons(set))
	}
	for _, ignored := range set.Ignored {
		if !strings.Contains(ignored.Reason, "not applied yet") {
			t.Fatalf("reason = %q, want it to say not applied yet", ignored.Reason)
		}
		if ignored.Statement.Kind != keys.KindNewTrustee && ignored.Statement.Kind != keys.KindNewOperatorKey {
			t.Fatalf("ignored kind = %q, want trustee or operator", ignored.Statement.Kind)
		}
	}
}

func TestTOOT24UnknownKindIsIgnored(t *testing.T) {
	root := toot21MustRoot(t)
	statement, err := keys.NewStatement(keys.StatementKind("future-kind"), root.StatementID(), 1, root.StatementID())
	if err != nil {
		t.Fatalf("NewStatement: %v", err)
	}
	statement = statement.AddSignature(toot22Key(t, "operator1"))

	set := keys.ResolveKeySet(root, []keys.ObservedStatement{
		toot24Observation(statement, toot24T0),
	}, toot24Now)

	if set.HasFeedKey() {
		t.Fatalf("feed key = %x, want none", set.FeedKey)
	}
	if len(set.Ignored) != 1 || !strings.Contains(set.Ignored[0].Reason, "unknown key statement kind") {
		t.Fatalf("ignored = %v, want an unknown-kind reason", toot24Reasons(set))
	}
}

func TestTOOT24SameInputsGiveSameOutputAndDoNotChangeInputs(t *testing.T) {
	root := toot21MustRoot(t)
	sequence1 := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")
	sequence2 := toot24FeedKeyStatement(t, root, 2, sequence1.StatementID(), "feedkey2", "operator1")
	observations := []keys.ObservedStatement{
		toot24Observation(sequence1, toot24T0),
		toot24Observation(sequence2, toot24T0.Add(time.Minute)),
	}

	rootBefore := append([]byte(nil), root.Bytes()...)
	statement1Before := append([]byte(nil), sequence1.Bytes()...)
	statement2Before := append([]byte(nil), sequence2.Bytes()...)
	observationsBefore := append([]keys.ObservedStatement(nil), observations...)

	first := keys.ResolveKeySet(root, observations, toot24Now)
	second := keys.ResolveKeySet(root, observations, toot24Now)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("same inputs gave different results")
	}
	if !bytes.Equal(root.Bytes(), rootBefore) {
		t.Fatal("resolver changed the root statement")
	}
	if !bytes.Equal(sequence1.Bytes(), statement1Before) || !bytes.Equal(sequence2.Bytes(), statement2Before) {
		t.Fatal("resolver changed a statement")
	}
	for i := range observations {
		if !reflect.DeepEqual(observations[i], observationsBefore[i]) {
			t.Fatalf("resolver changed observation %d", i)
		}
	}
}

func TestTOOT24InvalidRootIsReported(t *testing.T) {
	set := keys.ResolveKeySet(keys.RootStatement{}, nil, toot24Now)
	if set.OK() {
		t.Fatal("OK = true for an invalid root")
	}
	if !errors.Is(set.Err, keys.ErrInvalidRootStatement) {
		t.Fatalf("Err = %v, want ErrInvalidRootStatement", set.Err)
	}
	if set.HasFeedKey() {
		t.Fatal("invalid root named a feed key")
	}
}

func TestTOOT24FeedKeyTermHelpers(t *testing.T) {
	term := keys.FeedKeyTerm{
		FeedKey:     toot22Public(t, "feedkey1"),
		Statement:   keys.Statement{},
		StatementID: "term-id",
		Sequence:    1,
		Anchor:      "anchor",
	}
	if !bytes.Equal(term.Key(), term.FeedKey) || !bytes.Equal(term.PublicKey(), term.FeedKey) {
		t.Fatal("term key helpers returned a different key")
	}
	if term.After() != "anchor" || term.SignsEntriesAfter() != "anchor" {
		t.Fatalf("term anchor helpers = %q/%q, want anchor", term.After(), term.SignsEntriesAfter())
	}

	set := keys.KeySet{}
	if _, ok := set.FeedKeyFor(ed25519.PublicKey{}); ok {
		t.Fatal("empty key set found a feed key")
	}
}
