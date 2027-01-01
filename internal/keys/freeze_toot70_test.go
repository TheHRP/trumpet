package keys_test

import (
	"bytes"
	"crypto/ed25519"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

var (
	toot70Majority = []string{"trustee1", "trustee2", "trustee3"}
	toot70Cutoff   = strings.Repeat("a", 51) + "q"
)

// toot70Freeze is a freeze that hangs from the statement or root with the ID
// previous. A role that is "" is left out.
func toot70Freeze(t *testing.T, feed string, sequence uint64, previous, feedKey, operator string, signers ...string) keys.Statement {
	t.Helper()
	var feedPublic, operatorPublic ed25519.PublicKey
	var feedAfter, operatorAfter string
	if feedKey != "" {
		feedPublic, feedAfter = toot22Public(t, feedKey), toot70Cutoff
	}
	if operator != "" {
		operatorPublic, operatorAfter = toot22Public(t, operator), toot70Cutoff
	}
	statement, err := keys.NewFreezeStatement(feed, sequence, previous, feedPublic, feedAfter, operatorPublic, operatorAfter)
	if err != nil {
		t.Fatal(err)
	}
	return toot22Sign(t, statement, signers...)
}

func toot70Resolve(root keys.RootStatement, statements ...keys.Statement) keys.KeySet {
	var observed []keys.ObservedStatement
	for _, statement := range statements {
		observed = append(observed, toot24Observation(statement, toot24T0))
	}
	return keys.ResolveKeySet(root, observed, toot24Now)
}

func TestFreezeNeedsThreeOfFiveTrustees(t *testing.T) {
	root := toot21MustRoot(t)
	id := root.StatementID()
	first := toot24FeedKeyStatement(t, root, 1, id, "feedkey1", "operator1")
	none := toot70Resolve(root, first)
	other := toot22Public(t, "trustee1")

	for _, test := range []struct {
		name   string
		freeze keys.Statement
		reason string // empty when the freeze is in force
	}{
		{"two signatures", toot70Freeze(t, id, 2, first.StatementID(), "feedkey1", "operator1", "trustee1", "trustee2"), "2 trustee signatures, need 3"},
		{"three signatures", toot70Freeze(t, id, 2, first.StatementID(), "feedkey1", "operator1", toot70Majority...), ""},
		{"signed by others", toot70Freeze(t, id, 2, first.StatementID(), "feedkey1", "operator1", "operator1", "feedkey1", "feedkey2"), "0 trustee signatures, need 3"},
		{"for another feed", toot70Freeze(t, keys.EncodePublicKey(other), 2, first.StatementID(), "feedkey1", "operator1", toot70Majority...), "another feed"},
		{"a feed key that was never named", toot70Freeze(t, id, 2, first.StatementID(), "feedkey2", "operator1", toot70Majority...), "does not name"},
		{"an operator key that was never named", toot70Freeze(t, id, 2, first.StatementID(), "feedkey1", "operator2", toot70Majority...), "does not name"},
		{"a feed key as an operator key", toot70Freeze(t, id, 2, first.StatementID(), "", "feedkey1", toot70Majority...), "does not name"},
		{"a feed key before it was named", toot70Freeze(t, id, 1, id, "feedkey1", "", toot70Majority...), "does not name"},
		{"an unknown statement to hang from", toot70Freeze(t, id, 3, toot22After, "feedkey1", "", toot70Majority...), "hangs from"},
		{"a sequence that does not follow", toot70Freeze(t, id, 5, first.StatementID(), "feedkey1", "", toot70Majority...), "hangs from"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := toot70Resolve(root, first, test.freeze)
			if test.reason != "" {
				if len(got.Freezes) != 0 || !toot24HasReason(got, test.reason) {
					t.Fatalf("freezes = %d, reasons = %q, want %q", len(got.Freezes), toot24Reasons(got), test.reason)
				}
				got.Ignored = none.Ignored
				if !reflect.DeepEqual(got, none) {
					t.Fatal("it changed the key set")
				}
				return
			}
			if len(got.Freezes) != 2 || got.Freezes[0].Operator || !got.Freezes[1].Operator || got.Freezes[0].After != toot70Cutoff || len(got.Ignored) != 0 {
				t.Fatalf("freezes = %+v, ignored = %q", got.Freezes, toot24Reasons(got))
			}
			if got.HasFeedKey() || !got.NamesFeedKey() || !bytes.Equal(got.OperatorKey, none.OperatorKey) {
				t.Fatalf("feed key %s, named = %v", got.FeedKeyStatus(), got.NamesFeedKey())
			}
			if !reflect.DeepEqual(got.FeedKeyHistory, none.FeedKeyHistory) || !reflect.DeepEqual(got.KeyHistoryStatements, none.KeyHistoryStatements) {
				t.Fatal("the freeze changed the key history")
			}
		})
	}
}

func TestAVetoDoesNotStopAFreeze(t *testing.T) {
	root := toot21MustRoot(t)
	first := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")
	freeze := toot70Freeze(t, root.StatementID(), 2, first.StatementID(), "feedkey1", "operator1", toot70Majority...)
	want := toot70Resolve(root, first, freeze)
	veto, err := keys.NewVetoStatement(freeze)
	if err != nil {
		t.Fatal(err)
	}
	veto = toot22Sign(t, veto, "operator1")
	for _, statements := range [][]keys.Statement{{first, freeze, veto}, {veto, freeze, first}} {
		got := toot70Resolve(root, statements...)
		if len(got.Ignored) != 1 || got.Ignored[0].Statement.Kind != keys.KindVeto {
			t.Fatalf("reasons = %q, want only the veto's", toot24Reasons(got))
		}
		got.Ignored = want.Ignored
		if !reflect.DeepEqual(got, want) {
			t.Fatal("the veto changed the key set")
		}
	}
}

// A thief with the operator key names their own feed key. The trustees hang the
// freeze from the last statement they trust, in whatever order it all arrives.
func TestAFreezeOfTheOperatorKeyCutsItsLaterStatements(t *testing.T) {
	root := toot21MustRoot(t)
	id := root.StatementID()
	first := toot24FeedKeyStatement(t, root, 1, id, "feedkey1", "operator1")
	stolen := toot24FeedKeyStatement(t, root, 2, first.StatementID(), "feedkey2", "operator1")
	later := toot24FeedKeyStatement(t, root, 3, stolen.StatementID(), "operator2", "operator1")
	freeze := toot70Freeze(t, id, 2, first.StatementID(), "", "operator1", toot70Majority...)

	want := toot70Resolve(root, first, freeze)
	if !bytes.Equal(want.FeedKey, toot22Public(t, "feedkey1")) {
		t.Fatalf("feed key = %s", want.FeedKeyStatus())
	}
	for _, statements := range [][]keys.Statement{
		{first, stolen, later, freeze}, {freeze, later, stolen, first}, {stolen, freeze, first, later},
	} {
		got := toot70Resolve(root, statements...)
		if len(got.Ignored) != 2 || !toot24HasReason(got, "froze") {
			t.Fatalf("reasons = %q", toot24Reasons(got))
		}
		if !got.Cuts(stolen) || !got.Cuts(later) || got.Cuts(first) {
			t.Fatal("the wrong statements are cut")
		}
		got.Ignored = want.Ignored
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got feed key %s and %d terms", got.FeedKeyStatus(), len(got.FeedKeyHistory))
		}
	}

	// A cut statement gives way to one by the trustees, and to nothing when they
	// have built on it.
	successor := func(previous string, sequence uint64) keys.Statement {
		statement, err := keys.NewOperatorKeyStatement(id, sequence, previous, toot22Public(t, "operator2"), keys.ActivationDelayed)
		if err != nil {
			t.Fatal(err)
		}
		return toot22Sign(t, statement, toot70Majority...)
	}
	rival := successor(first.StatementID(), 2)
	if got := toot70Resolve(root, first, stolen, rival, freeze); got.Forked || len(got.KeyHistoryStatements) != 2 || got.KeyHistoryStatements[1].StatementID() != rival.StatementID() {
		t.Fatalf("forked = %v, history has %d statements", got.Forked, len(got.KeyHistoryStatements))
	}
	// One that names it at another sequence is not built on it.
	if got := toot70Resolve(root, first, stolen, rival, successor(stolen.StatementID(), 4), freeze); got.Forked {
		t.Fatal("a statement with a wrong sequence keeps a cut one in key history")
	}
	built := successor(stolen.StatementID(), 3)
	if got := toot70Resolve(root, first, stolen, built, freeze); got.Forked || len(got.KeyHistoryStatements) != 3 || !bytes.Equal(got.FeedKey, want.FeedKey) || len(got.FeedKeyHistory) != 1 {
		t.Fatalf("forked = %v, history has %d statements, feed key %s", got.Forked, len(got.KeyHistoryStatements), got.FeedKeyStatus())
	}
}

func TestANewFeedKeyFollowsAFrozenOne(t *testing.T) {
	root := toot21MustRoot(t)
	first := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")
	freeze := toot70Freeze(t, root.StatementID(), 2, first.StatementID(), "feedkey1", "", toot70Majority...)
	second := toot24FeedKeyStatement(t, root, 2, first.StatementID(), "feedkey2", "operator1")
	if got := toot70Resolve(root, second, freeze, first); !bytes.Equal(got.FeedKey, toot22Public(t, "feedkey2")) || len(got.FeedKeyHistory) != 2 || len(got.Freezes) != 1 {
		t.Fatalf("feed key = %s", got.FeedKeyStatus())
	}
	// The frozen key itself can never come back.
	again := toot24FeedKeyStatement(t, root, 2, first.StatementID(), "feedkey1", "operator1")
	if got := toot70Resolve(root, first, freeze, again); got.HasFeedKey() {
		t.Fatal("a frozen feed key is current again")
	}
}

// A fork in key history leaves no unique feed key, but freezes still count,
// whichever branch they hang from.
func TestAFreezeHoldsInAForkedKeyHistory(t *testing.T) {
	root := toot21MustRoot(t)
	id := root.StatementID()
	first := toot24FeedKeyStatement(t, root, 1, id, "feedkey1", "operator1")
	a := toot24FeedKeyStatement(t, root, 2, first.StatementID(), "feedkey2", "operator1")
	b := toot24FeedKeyStatement(t, root, 2, first.StatementID(), "operator2", "operator1")
	freeze := toot70Freeze(t, id, 3, a.StatementID(), "feedkey2", "", toot70Majority...)
	got := toot70Resolve(root, first, a, b, freeze)
	if !got.Forked || len(got.Freezes) != 1 || !bytes.Equal(got.Freezes[0].Key, toot22Public(t, "feedkey2")) {
		t.Fatalf("forked = %v, freezes = %+v", got.Forked, got.Freezes)
	}
	// A freeze of the operator key before the fork settles it.
	settled := toot70Resolve(root, first, a, b, toot70Freeze(t, id, 2, first.StatementID(), "", "operator1", toot70Majority...))
	if settled.Forked || !bytes.Equal(settled.FeedKey, toot22Public(t, "feedkey1")) {
		t.Fatalf("forked = %v, feed key %s", settled.Forked, settled.FeedKeyStatus())
	}
}

func TestTheResolverDoesNotChangeItsInputs(t *testing.T) {
	root := toot21MustRoot(t)
	first := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")
	freeze := toot70Freeze(t, root.StatementID(), 2, first.StatementID(), "feedkey1", "operator1", toot70Majority...)
	before := slices.Clone(freeze.Encode())
	set := toot70Resolve(root, first, freeze)
	set.Freezes[0].Key[0] ^= 1
	if !bytes.Equal(freeze.Encode(), before) || !bytes.Equal(freeze.FeedKey, toot22Public(t, "feedkey1")) {
		t.Fatal("the statement changed with the result")
	}
}
