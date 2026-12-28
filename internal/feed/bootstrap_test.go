package feed

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var (
	testTrusteeSeeds = []string{
		"1111111111111111111111111111111111111111111111111111111111111111",
		"2222222222222222222222222222222222222222222222222222222222222222",
		"3333333333333333333333333333333333333333333333333333333333333333",
		"4444444444444444444444444444444444444444444444444444444444444444",
		"5555555555555555555555555555555555555555555555555555555555555555",
	}
	testStrangerSeed    = "6666666666666666666666666666666666666666666666666666666666666666"
	testNewTrusteeSeed  = "7777777777777777777777777777777777777777777777777777777777777777"
	testReplacedKeySeed = "8888888888888888888888888888888888888888888888888888888888888888"
	testBootstrapTime   = time.Unix(1700000000, 0).UTC()
	testBootstrapPolicy = []byte("Trumpet test content policy\n")
)

type fakeFirstSeen struct {
	times map[string]time.Time
	calls map[string]int
}

func newFakeFirstSeen() *fakeFirstSeen {
	return &fakeFirstSeen{
		times: make(map[string]time.Time),
		calls: make(map[string]int),
	}
}

func (f *fakeFirstSeen) RecordKeyStatementFirstSeen(hash string, now time.Time) (time.Time, error) {
	f.calls[hash]++
	if seen, ok := f.times[hash]; ok {
		return seen, nil
	}
	f.times[hash] = now
	return now, nil
}

type countingDHT struct {
	inner      swarm.DHT
	getMutable int
}

func (c *countingDHT) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	return c.inner.PutMutable(ctx, publicKey, salt, seq, value, signature)
}

func (c *countingDHT) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	c.getMutable++
	return c.inner.GetMutable(ctx, publicKey, salt)
}

func (c *countingDHT) PutImmutable(ctx context.Context, value []byte) ([20]byte, error) {
	return c.inner.PutImmutable(ctx, value)
}

func (c *countingDHT) GetImmutable(ctx context.Context, target [20]byte) ([]byte, error) {
	return c.inner.GetImmutable(ctx, target)
}

type flakyDHT struct {
	inner    swarm.DHT
	failures int
	calls    int
}

func (f *flakyDHT) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	return f.inner.PutMutable(ctx, publicKey, salt, seq, value, signature)
}

func (f *flakyDHT) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	f.calls++
	if f.failures > 0 {
		f.failures--
		return nil, 0, [64]byte{}, errors.New("temporary DHT failure")
	}
	return f.inner.GetMutable(ctx, publicKey, salt)
}

func (f *flakyDHT) PutImmutable(ctx context.Context, value []byte) ([20]byte, error) {
	return f.inner.PutImmutable(ctx, value)
}

func (f *flakyDHT) GetImmutable(ctx context.Context, target [20]byte) ([]byte, error) {
	return f.inner.GetImmutable(ctx, target)
}

type mutableOnlyDHT struct {
	*swarm.Fake
}

func (m mutableOnlyDHT) PutMutable(context.Context, [32]byte, []byte, int64, []byte, [64]byte) error {
	return errors.New("unexpected mutable put")
}

func (m mutableOnlyDHT) PutImmutable(context.Context, []byte) ([20]byte, error) {
	return [20]byte{}, errors.New("unexpected immutable put")
}

func (m mutableOnlyDHT) GetImmutable(context.Context, [20]byte) ([]byte, error) {
	return nil, errors.New("unexpected immutable get")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func bootstrapMaterial(t *testing.T, hint keys.Key) (keys.RootStatement, keys.FeedAddress, keys.Key, []keys.Key) {
	t.Helper()
	operator := testKey(t, testOperatorSeed)
	trustees := make([]keys.Key, 0, len(testTrusteeSeeds))
	trusteeKeys := make([]ed25519.PublicKey, 0, len(testTrusteeSeeds))
	for _, seed := range testTrusteeSeeds {
		trustee := testKey(t, seed)
		trustees = append(trustees, trustee)
		trusteeKeys = append(trusteeKeys, trustee.PublicKey())
	}
	policyHash := sha256.Sum256(testBootstrapPolicy)
	root, err := keys.NewRootStatement(trusteeKeys, operator.PublicKey(), "open", policyHash[:])
	if err != nil {
		t.Fatalf("NewRootStatement: %v", err)
	}
	address, err := root.FeedAddress(hint.PublicKey())
	if err != nil {
		t.Fatalf("FeedAddress: %v", err)
	}
	return root, address, operator, trustees
}

func putBootstrapRoot(t *testing.T, ctx context.Context, dht swarm.DHT, address keys.FeedAddress, root keys.RootStatement, hint keys.Key) {
	t.Helper()
	item, err := SignRootItem(address, root, hint)
	if err != nil {
		t.Fatalf("SignRootItem: %v", err)
	}
	if err := PutRootItem(ctx, dht, item); err != nil {
		t.Fatalf("PutRootItem: %v", err)
	}
}

func putBootstrapStatement(t *testing.T, ctx context.Context, dht swarm.DHT, root [keys.RootHashSize]byte, transportSigner keys.Key, kind keys.StatementKind, sequence int64, statement keys.Statement) {
	t.Helper()
	salt, err := StatementSalt(root, kind)
	if err != nil {
		t.Fatalf("StatementSalt: %v", err)
	}
	item := testSignItem(t, transportSigner, salt, sequence, EncodeStatementValue(statement.Encode()))
	if err := PutStatementItem(ctx, dht, item); err != nil {
		t.Fatalf("PutStatementItem: %v", err)
	}
}

func bootstrapFeedKeyStatement(t *testing.T, root keys.RootStatement, sequence uint64, previous string, feedKey keys.Key, operator keys.Key) keys.Statement {
	t.Helper()
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), sequence, previous, feedKey.PublicKey(), afterForSequence(sequence, root)...)
	if err != nil {
		t.Fatalf("NewFeedKeyStatement: %v", err)
	}
	return statement.AddSignature(operator)
}

func afterForSequence(sequence uint64, root keys.RootStatement) []string {
	if sequence == 1 {
		return nil
	}
	return []string{root.StatementID()}
}

func TestBootstrapHappyPath(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, _ := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)

	statement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, statement)
	recorder := newFakeFirstSeen()

	result, err := Bootstrap(ctx, address.String(), fake, nil, recorder, testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if !bytes.Equal(result.Root.Bytes(), root.Bytes()) {
		t.Fatal("root statement does not match")
	}
	if result.Class != "open" {
		t.Fatalf("class = %q, want open", result.Class)
	}
	if !bytes.Equal(result.PolicyHash, root.PolicyHash) {
		t.Fatal("policy hash does not match the root")
	}
	if !result.KeySet.HasFeedKey() || !bytes.Equal(result.KeySet.FeedKey, feedKey.PublicKey()) {
		t.Fatalf("feed key = %s, want %s", result.KeySet.FeedKeyStatus(), feedKey.PublicKeyText())
	}
	if len(result.Statements) != 1 {
		t.Fatalf("found %d statements, want 1", len(result.Statements))
	}
	found := result.Statements[0]
	if found.Statement.StatementID() != statement.StatementID() {
		t.Fatalf("statement = %s, want %s", found.Statement.StatementID(), statement.StatementID())
	}
	if len(found.Sources) != 1 || found.Sources[0].Origin != StatementFromDHT {
		t.Fatalf("sources = %v, want one DHT source", found.Sources)
	}
	if !bytes.Equal(found.Sources[0].Signer, operator.PublicKey()) || found.Sources[0].Kind != keys.KindNewFeedKey {
		t.Fatalf("source = %v, want operator new-feed-key", found.Sources[0])
	}
	if !found.FirstSeen.Equal(testBootstrapTime) {
		t.Fatalf("first seen = %v, want %v", found.FirstSeen, testBootstrapTime)
	}
	if got := recorder.calls[statement.StatementID()]; got != 1 {
		t.Fatalf("first-seen recorded %d times, want 1", got)
	}
	if len(result.Ignored) != 0 {
		t.Fatalf("ignored = %v, want none", result.Ignored)
	}
}

func TestBootstrapMistypedAddressStopsBeforeAnyLookup(t *testing.T) {
	feedKey := testKey(t, testFeedKey1Seed)
	_, address, _, _ := bootstrapMaterial(t, feedKey)
	text, err := address.Text()
	if err != nil {
		t.Fatalf("Text: %v", err)
	}
	last := text[len(text)-1]
	replacement := byte('0')
	if last == replacement {
		replacement = '1'
	}
	mistyped := text[:len(text)-1] + string(replacement)

	fake := &countingDHT{inner: swarm.NewFake()}
	_, err = Bootstrap(context.Background(), mistyped, fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if !errors.Is(err, ErrAddressTyping) {
		t.Fatalf("error = %v, want ErrAddressTyping", err)
	}
	if fake.getMutable != 0 {
		t.Fatalf("DHT lookups = %d, want 0", fake.getMutable)
	}
}

func TestBootstrapRootNotFoundAfterTries(t *testing.T) {
	feedKey := testKey(t, testFeedKey1Seed)
	_, address, _, _ := bootstrapMaterial(t, feedKey)
	fake := &countingDHT{inner: swarm.NewFake()}

	_, err := Bootstrap(context.Background(), address.String(), fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if !errors.Is(err, ErrFeedNotFound) {
		t.Fatalf("error = %v, want ErrFeedNotFound", err)
	}
	if err.Error() != "feed not found in the DHT yet" {
		t.Fatalf("error text = %q", err)
	}
	if fake.getMutable != RootLookupAttempts {
		t.Fatalf("DHT lookups = %d, want %d", fake.getMutable, RootLookupAttempts)
	}
}

func TestBootstrapRejectsDifferentValidRootWithoutRetry(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	_, address, operator, _ := bootstrapMaterial(t, feedKey)

	otherTrustees := make([]ed25519.PublicKey, 0, len(testTrusteeSeeds))
	for _, seed := range []string{
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
		"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
	} {
		otherTrustees = append(otherTrustees, testKey(t, seed).PublicKey())
	}
	policyHash := sha256.Sum256([]byte("another policy"))
	otherRoot, err := keys.NewRootStatement(otherTrustees, operator.PublicKey(), "other", policyHash[:])
	if err != nil {
		t.Fatalf("NewRootStatement: %v", err)
	}
	value, err := EncodeRootValue(otherRoot.Bytes())
	if err != nil {
		t.Fatalf("EncodeRootValue: %v", err)
	}
	fake := &countingDHT{inner: swarm.NewFake()}
	item := testSignItem(t, feedKey, RootSalt(address.RootHash), RootItemSequence, value)
	if err := fake.PutMutable(ctx, item.Key, item.Salt, item.Sequence, item.Value, item.Signature); err != nil {
		t.Fatalf("PutMutable: %v", err)
	}

	result, err := Bootstrap(ctx, address.String(), fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if !errors.Is(err, ErrRootMismatch) {
		t.Fatalf("error = %v, want ErrRootMismatch", err)
	}
	if result.KeySet.HasFeedKey() || len(result.KeySet.OperatorKey) != 0 {
		t.Fatalf("key set = %+v, want no key set for a mismatched root", result.KeySet)
	}
	if fake.getMutable != 1 {
		t.Fatalf("DHT lookups = %d, want 1 (no retry after a mismatch)", fake.getMutable)
	}
}

func TestBootstrapFeedKeyStatementMissing(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, _ := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)

	result, err := Bootstrap(ctx, address.String(), fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if !errors.Is(err, ErrNoFeedKeyNamed) {
		t.Fatalf("error = %v, want ErrNoFeedKeyNamed", err)
	}
	if err.Error() != "no feed key named" {
		t.Fatalf("error text = %q", err)
	}
	if !result.KeySet.OK() || result.KeySet.HasFeedKey() {
		t.Fatalf("key set = %+v, want root keys and no feed key", result.KeySet)
	}
	if !bytes.Equal(result.KeySet.OperatorKey, operator.PublicKey()) {
		t.Fatal("operator key does not come from the root")
	}
}

func TestBootstrapTwoFeedKeyStatementsResolveToNewer(t *testing.T) {
	ctx := context.Background()
	feedKey1 := testKey(t, testFeedKey1Seed)
	feedKey2 := testKey(t, testFeedKey2Seed)
	root, address, operator, _ := bootstrapMaterial(t, feedKey1)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey1)

	first := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey1, operator)
	second := bootstrapFeedKeyStatement(t, root, 2, first.StatementID(), feedKey2, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 2, second)

	held := []keys.ObservedStatement{{Statement: first, FirstSeen: testBootstrapTime.Add(-time.Hour)}}
	result, err := Bootstrap(ctx, address.String(), fake, held, newFakeFirstSeen(), testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if !result.KeySet.HasFeedKey() || !bytes.Equal(result.KeySet.FeedKey, feedKey2.PublicKey()) {
		t.Fatalf("current feed key = %s, want feed key 2", result.KeySet.FeedKeyStatus())
	}
	if len(result.KeySet.FeedKeyHistory) != 2 {
		t.Fatalf("key history has %d terms, want 2", len(result.KeySet.FeedKeyHistory))
	}
	if len(result.Statements) != 2 {
		t.Fatalf("found %d statements, want 2", len(result.Statements))
	}
	var heldFound bool
	for _, found := range result.Statements {
		if found.Statement.StatementID() == first.StatementID() {
			heldFound = len(found.Sources) == 1 && found.Sources[0].Origin == StatementFromHeld
			if !found.FirstSeen.Equal(testBootstrapTime.Add(-time.Hour)) {
				t.Fatalf("held first-seen = %v, want the earlier held time", found.FirstSeen)
			}
		}
	}
	if !heldFound {
		t.Fatal("held statement did not survive the merge with its held source")
	}
}

func TestBootstrapStatementSignedOutsideRootKeysIsIgnoredAndListed(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	stranger := testKey(t, testStrangerSeed)
	root, address, operator, _ := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)

	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), feedKey.PublicKey())
	if err != nil {
		t.Fatalf("NewFeedKeyStatement: %v", err)
	}
	statement = statement.AddSignature(stranger)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, statement)

	result, err := Bootstrap(ctx, address.String(), fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if !errors.Is(err, ErrNoFeedKeyNamed) {
		t.Fatalf("error = %v, want ErrNoFeedKeyNamed", err)
	}
	if len(result.Statements) != 1 || result.Statements[0].Statement.StatementID() != statement.StatementID() {
		t.Fatalf("statements = %v, want the fetched statement", result.Statements)
	}
	if len(result.Ignored) != 1 {
		t.Fatalf("ignored = %d, want 1", len(result.Ignored))
	}
	ignored := result.Ignored[0]
	if ignored.Statement.StatementID() != statement.StatementID() {
		t.Fatalf("ignored statement = %s, want %s", ignored.Statement.StatementID(), statement.StatementID())
	}
	if ignored.Reason == "" {
		t.Fatal("ignored statement has no reason")
	}
	if len(ignored.Sources) != 1 || ignored.Sources[0].Origin != StatementFromDHT {
		t.Fatalf("ignored sources = %v, want the DHT source", ignored.Sources)
	}
}

func TestBootstrapHeldStatementsMergedWithFetched(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, trustees := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)

	feedKeyStatement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, feedKeyStatement)

	trusteeStatement, err := keys.NewTrusteeStatement(
		root.StatementID(),
		2,
		feedKeyStatement.StatementID(),
		testKey(t, testNewTrusteeSeed).PublicKey(),
		testKey(t, testReplacedKeySeed).PublicKey(),
	)
	if err != nil {
		t.Fatalf("NewTrusteeStatement: %v", err)
	}
	for _, trustee := range trustees[:3] {
		trusteeStatement = trusteeStatement.AddSignature(trustee)
	}
	held := []keys.ObservedStatement{{Statement: trusteeStatement, FirstSeen: testBootstrapTime.Add(-time.Hour)}}
	recorder := newFakeFirstSeen()
	result, err := Bootstrap(ctx, address.String(), fake, held, recorder, testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if len(result.Statements) != 2 {
		t.Fatalf("found %d statements, want 2", len(result.Statements))
	}
	var foundHeld bool
	for _, found := range result.Statements {
		if found.Statement.StatementID() == trusteeStatement.StatementID() {
			foundHeld = true
			if len(found.Sources) != 1 || found.Sources[0].Origin != StatementFromHeld {
				t.Fatalf("held sources = %v, want held", found.Sources)
			}
		}
	}
	if !foundHeld {
		t.Fatal("held statement missing from the result")
	}
}

func TestBootstrapFirstSeenRecordedOnceForStatementUnderThreeSigners(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, trustees := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)

	feedKeyStatement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, feedKeyStatement)

	trusteeStatement, err := keys.NewTrusteeStatement(
		root.StatementID(),
		2,
		feedKeyStatement.StatementID(),
		testKey(t, testNewTrusteeSeed).PublicKey(),
		testKey(t, testReplacedKeySeed).PublicKey(),
	)
	if err != nil {
		t.Fatalf("NewTrusteeStatement: %v", err)
	}
	for _, trustee := range trustees[:3] {
		trusteeStatement = trusteeStatement.AddSignature(trustee)
	}
	for i, trustee := range trustees[:3] {
		putBootstrapStatement(t, ctx, fake, address.RootHash, trustee, keys.KindNewTrustee, int64(10+i), trusteeStatement)
	}

	recorder := newFakeFirstSeen()
	result, err := Bootstrap(ctx, address.String(), fake, nil, recorder, testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if got := recorder.calls[trusteeStatement.StatementID()]; got != 1 {
		t.Fatalf("first-seen recorded %d times, want once", got)
	}
	var sources int
	for _, found := range result.Statements {
		if found.Statement.StatementID() == trusteeStatement.StatementID() {
			sources = len(found.Sources)
		}
	}
	if sources != 3 {
		t.Fatalf("statement sources = %d, want 3 signer sources", sources)
	}
}

func TestBootstrapFakeDHTFailingThenRecovering(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, _ := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)
	statement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, statement)

	flaky := &flakyDHT{inner: fake, failures: RootLookupAttempts - 1}
	result, err := Bootstrap(ctx, address.String(), flaky, nil, newFakeFirstSeen(), testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if !result.KeySet.HasFeedKey() || !bytes.Equal(result.KeySet.FeedKey, feedKey.PublicKey()) {
		t.Fatal("bootstrap did not recover to the feed key")
	}
	if flaky.calls < RootLookupAttempts {
		t.Fatalf("DHT calls = %d, want at least %d", flaky.calls, RootLookupAttempts)
	}
}

func TestBootstrapUsesOnlyTheDHTInterface(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, _ := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)
	statement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, statement)

	oldTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		panic("bootstrap made an HTTP request")
	})
	defer func() { http.DefaultTransport = oldTransport }()

	result, err := Bootstrap(ctx, address.String(), mutableOnlyDHT{fake}, nil, newFakeFirstSeen(), testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if !result.KeySet.HasFeedKey() {
		t.Fatal("bootstrap did not resolve the feed key")
	}
}

func TestRefreshKeySetUsesRootBytesNotMutableFields(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, _ := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	statement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, statement)

	mutated := root
	mutated.OperatorKey = testKey(t, testStrangerSeed).PublicKey()
	result, err := RefreshKeySet(ctx, address, mutated, fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if err != nil {
		t.Fatalf("RefreshKeySet with mutated parsed fields: %v", err)
	}
	if !bytes.Equal(result.Root.Bytes(), root.Bytes()) {
		t.Fatal("refresh did not re-parse the committed root bytes")
	}
	if !bytes.Equal(result.KeySet.OperatorKey, operator.PublicKey()) {
		t.Fatalf("operator = %x, want committed operator %x", result.KeySet.OperatorKey, operator.PublicKey())
	}
	if !result.KeySet.HasFeedKey() || !bytes.Equal(result.KeySet.FeedKey, feedKey.PublicKey()) {
		t.Fatalf("feed key = %s, want %s", result.KeySet.FeedKeyStatus(), feedKey.PublicKeyText())
	}
}

func TestRefreshKeySetRejectsInvalidRootBeforeLookup(t *testing.T) {
	feedKey := testKey(t, testFeedKey1Seed)
	emptyHash := sha256.Sum256(nil)
	address := keys.FeedAddress{RootHash: emptyHash, FeedKeyHint: feedKey.PublicKey()}
	fake := &countingDHT{inner: swarm.NewFake()}

	_, err := RefreshKeySet(context.Background(), address, keys.RootStatement{}, fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if err == nil {
		t.Fatal("invalid root was accepted")
	}
	if fake.getMutable != 0 {
		t.Fatalf("DHT lookups = %d, want 0", fake.getMutable)
	}
}

func TestBootstrapStatementItemsExcludeUnauthorizedAndSequenceZero(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	stranger := testKey(t, testStrangerSeed)
	root, address, operator, trustees := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)

	feedKeyStatement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	// A sequence-0 transport item is not a version-1 item the follower may
	// cache, even though the statement inside is valid.
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 0, feedKeyStatement)

	trusteeStatement, err := keys.NewTrusteeStatement(
		root.StatementID(),
		2,
		feedKeyStatement.StatementID(),
		testKey(t, testNewTrusteeSeed).PublicKey(),
		testKey(t, testReplacedKeySeed).PublicKey(),
	)
	if err != nil {
		t.Fatalf("NewTrusteeStatement: %v", err)
	}
	trusteeStatement = trusteeStatement.AddSignature(stranger)
	putBootstrapStatement(t, ctx, fake, address.RootHash, trustees[0], keys.KindNewTrustee, 1, trusteeStatement)

	result, err := Bootstrap(ctx, address.String(), fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	for _, item := range result.StatementItems {
		id := item.Statement.StatementID()
		if id == trusteeStatement.StatementID() {
			t.Fatal("unauthorized trustee statement was exposed for caching")
		}
		if id == feedKeyStatement.StatementID() {
			t.Fatal("sequence-0 transport item was exposed for caching")
		}
	}
}

func TestBootstrapStatementItemsIncludeValidAuthorizedReplacement(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, trustees := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)

	feedKeyStatement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, feedKeyStatement)

	trusteeStatement, err := keys.NewTrusteeStatement(
		root.StatementID(),
		2,
		feedKeyStatement.StatementID(),
		testKey(t, testNewTrusteeSeed).PublicKey(),
		testKey(t, testReplacedKeySeed).PublicKey(),
	)
	if err != nil {
		t.Fatalf("NewTrusteeStatement: %v", err)
	}
	for _, trustee := range trustees[:3] {
		trusteeStatement = trusteeStatement.AddSignature(trustee)
	}
	putBootstrapStatement(t, ctx, fake, address.RootHash, trustees[0], keys.KindNewTrustee, 1, trusteeStatement)

	result, err := Bootstrap(ctx, address.String(), fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	var foundFeedKey, foundTrustee bool
	for _, item := range result.StatementItems {
		switch item.Statement.StatementID() {
		case feedKeyStatement.StatementID():
			foundFeedKey = true
		case trusteeStatement.StatementID():
			foundTrustee = true
		}
	}
	if !foundFeedKey || !foundTrustee {
		t.Fatalf("statement items: feed key=%v trustee=%v, want both", foundFeedKey, foundTrustee)
	}
}

func TestBootstrapStatementItemsExcludeAuthorizedStatementOutsideHistory(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, trustees := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)

	feedKeyStatement := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, feedKeyStatement)

	// Authorized by three trustees, but sequence 99 and the root as previous
	// do not extend the key history the resolver holds.
	outside, err := keys.NewTrusteeStatement(
		root.StatementID(),
		99,
		root.StatementID(),
		testKey(t, testNewTrusteeSeed).PublicKey(),
		testKey(t, testReplacedKeySeed).PublicKey(),
	)
	if err != nil {
		t.Fatalf("NewTrusteeStatement: %v", err)
	}
	for _, trustee := range trustees[:3] {
		outside = outside.AddSignature(trustee)
	}
	putBootstrapStatement(t, ctx, fake, address.RootHash, trustees[0], keys.KindNewTrustee, 1, outside)

	result, err := Bootstrap(ctx, address.String(), fake, nil, newFakeFirstSeen(), testBootstrapTime)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	for _, item := range result.StatementItems {
		if item.Statement.StatementID() == outside.StatementID() {
			t.Fatal("out-of-history statement was exposed for caching")
		}
	}
	var found bool
	for _, ignored := range result.Ignored {
		if ignored.Statement.StatementID() == outside.StatementID() {
			found = true
			if !ignored.Authorized {
				t.Fatal("resolver did not report the trustee authorization")
			}
			if ignored.InKeyHistory {
				t.Fatal("resolver placed a sequence-99 wrong-previous statement in key history")
			}
		}
	}
	if !found {
		t.Fatal("out-of-history statement was not reported as ignored")
	}
}
