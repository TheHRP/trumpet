package feed

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestStatementSalts(t *testing.T) {
	root := testRoot(t)
	cases := []struct {
		kind keys.StatementKind
		code byte
	}{
		{keys.KindNewFeedKey, 0x01},
		{keys.KindNewTrustee, 0x02},
		{keys.KindNewOperatorKey, 0x03},
		{keys.KindFreeze, 0x04},
		{keys.KindVeto, 0x05},
	}
	for _, tc := range cases {
		salt, err := StatementSalt(root, tc.kind)
		if err != nil {
			t.Fatalf("StatementSalt(%s): %v", tc.kind, err)
		}
		if len(salt) != StatementSaltSize {
			t.Fatalf("salt length = %d, want %d", len(salt), StatementSaltSize)
		}
		if string(salt[:len(StatementSaltPrefix)]) != StatementSaltPrefix {
			t.Fatalf("salt prefix = %q", salt[:len(StatementSaltPrefix)])
		}
		if !bytes.Equal(salt[len(StatementSaltPrefix):len(StatementSaltPrefix)+32], root[:]) {
			t.Fatal("salt does not carry the root Statement ID")
		}
		if salt[len(salt)-1] != tc.code {
			t.Fatalf("kind code = %#x, want %#x", salt[len(salt)-1], tc.code)
		}
	}

	if _, err := StatementSalt(root, keys.StatementKind("new-unknown")); !errors.Is(err, ErrStatementKind) {
		t.Fatalf("unknown kind error = %v, want ErrStatementKind", err)
	}
}

func TestStatementValueRoundTrip(t *testing.T) {
	statement := []byte("trumpet-statement 1\nfeed=x sequence=1 previous=y kind=new-feed-key feed-key=z\nsignature a b\n")
	value := EncodeStatementValue(statement)
	got, err := ParseStatementValue(value)
	if err != nil {
		t.Fatalf("ParseStatementValue: %v", err)
	}
	if !bytes.Equal(got, statement) {
		t.Fatalf("statement = %q, want %q", got, statement)
	}

	if _, err := ParseStatementValue([]byte("d2:ih20:01234567890123456789e")); !errors.Is(err, ErrInvalidStatementValue) {
		t.Fatalf("dictionary value error = %v, want ErrInvalidStatementValue", err)
	}
	if _, err := ParseStatementValue(append(append([]byte(nil), value...), 'x')); !errors.Is(err, ErrInvalidStatementValue) {
		t.Fatalf("trailing value error = %v, want ErrInvalidStatementValue", err)
	}
}

func TestStatementItemsPutGetRoundTrip(t *testing.T) {
	ctx := context.Background()
	root := testRoot(t)
	rootID := keys.RootStatementID(root[:])
	operatorKey := testKey(t, testOperatorSeed)
	feedKey1 := testKey(t, testFeedKey1Seed)
	feedKey2 := testKey(t, testFeedKey2Seed)

	feedKeyStatement, err := keys.NewFeedKeyStatement(rootID, 1, rootID, feedKey1.PublicKey())
	if err != nil {
		t.Fatalf("NewFeedKeyStatement: %v", err)
	}
	feedKeyStatement = feedKeyStatement.AddSignature(operatorKey)

	trusteeStatement, err := keys.NewTrusteeStatement(rootID, 2, feedKeyStatement.StatementID(), feedKey1.PublicKey(), feedKey2.PublicKey())
	if err != nil {
		t.Fatalf("NewTrusteeStatement: %v", err)
	}
	trusteeStatement = trusteeStatement.AddSignature(operatorKey)

	operatorStatement, err := keys.NewOperatorKeyStatement(rootID, 3, trusteeStatement.StatementID(), feedKey1.PublicKey(), keys.ActivationDelayed)
	if err != nil {
		t.Fatalf("NewOperatorKeyStatement: %v", err)
	}
	operatorStatement = operatorStatement.AddSignature(operatorKey)

	fake := swarm.NewFake()
	put := func(kind keys.StatementKind, sequence int64, statement keys.Statement) {
		t.Helper()
		salt, err := StatementSalt(root, kind)
		if err != nil {
			t.Fatalf("StatementSalt(%s): %v", kind, err)
		}
		item := testSignItem(t, operatorKey, salt, sequence, EncodeStatementValue(statement.Encode()))
		if err := PutStatementItem(ctx, fake, item); err != nil {
			t.Fatalf("PutStatementItem(%s): %v", kind, err)
		}
	}
	put(keys.KindNewFeedKey, 10, feedKeyStatement)
	put(keys.KindNewTrustee, 11, trusteeStatement)
	put(keys.KindNewOperatorKey, 12, operatorStatement)

	statements, err := GetStatementItems(ctx, fake, root, operatorKey.PublicKey())
	if err != nil {
		t.Fatalf("GetStatementItems: %v", err)
	}
	if len(statements) != 3 {
		t.Fatalf("got %d statements, want 3", len(statements))
	}
	byKind := make(map[keys.StatementKind]keys.Statement, len(statements))
	for _, statement := range statements {
		byKind[statement.Kind] = statement
	}
	for _, kind := range []keys.StatementKind{keys.KindNewFeedKey, keys.KindNewTrustee, keys.KindNewOperatorKey} {
		if _, ok := byKind[kind]; !ok {
			t.Errorf("no %s statement returned", kind)
		}
	}
	got := byKind[keys.KindNewFeedKey]
	if got.StatementID() != feedKeyStatement.StatementID() {
		t.Fatalf("statement ID = %s, want %s", got.StatementID(), feedKeyStatement.StatementID())
	}
	if !got.CheckSignatures().Contains(operatorKey.PublicKey()) {
		t.Fatal("statement lost its operator signature")
	}

	// A caller following the lookup plan asks only for the kinds a signer
	// can publish; the other items under the key are not fetched.
	onlyFeedKey, err := GetStatementItems(ctx, fake, root, operatorKey.PublicKey(), keys.KindNewFeedKey)
	if err != nil {
		t.Fatalf("GetStatementItems one kind: %v", err)
	}
	if len(onlyFeedKey) != 1 || onlyFeedKey[0].Kind != keys.KindNewFeedKey {
		t.Fatalf("one-kind lookup = %v, want one new-feed-key statement", onlyFeedKey)
	}
}

func TestStatementItemsMissingIsNotAnError(t *testing.T) {
	ctx := context.Background()
	root := testRoot(t)
	signer := testKey(t, testOperatorSeed)
	statements, err := GetStatementItems(ctx, swarm.NewFake(), root, signer.PublicKey())
	if err != nil {
		t.Fatalf("GetStatementItems: %v", err)
	}
	if len(statements) != 0 {
		t.Fatalf("got %d statements, want 0", len(statements))
	}
}

func TestStatementItemsRejectBadValue(t *testing.T) {
	ctx := context.Background()
	root := testRoot(t)
	signer := testKey(t, testOperatorSeed)
	salt, err := StatementSalt(root, keys.KindNewFeedKey)
	if err != nil {
		t.Fatalf("StatementSalt: %v", err)
	}
	item := testSignItem(t, signer, salt, 1, []byte("d2:ih20:01234567890123456789e"))
	if err := PutStatementItem(ctx, swarm.NewFake(), item); !errors.Is(err, ErrInvalidStatementValue) {
		t.Fatalf("PutStatementItem error = %v, want ErrInvalidStatementValue", err)
	}
}

// Five trustee signatures do not fit in one item. Each signer's item keeps
// its own line and the lowest other keys that fit, and together they carry
// every signature.
func TestSignStatementItemPacksSignatures(t *testing.T) {
	var signers []keys.Key
	for i := byte(1); i <= 5; i++ {
		key, err := keys.NewFromSeed(bytes.Repeat([]byte{i}, 32))
		if err != nil {
			t.Fatal(err)
		}
		signers = append(signers, key)
	}
	root := keys.StatementID([]byte("root"))
	statement, err := keys.NewOperatorKeyStatement(root, 1, root, signers[0].PublicKey(), keys.Activation("immediate"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range signers {
		statement = statement.AddSignature(key)
	}
	carried := make(map[string]bool)
	for _, key := range signers {
		item, err := SignStatementItem(statement, key, 7)
		if err != nil {
			t.Fatal(err)
		}
		if !item.Verify() || len(item.Value) > swarm.MaxValueSize {
			t.Fatalf("item does not verify or is too big: %d bytes", len(item.Value))
		}
		file, err := ParseStatementValue(item.Value)
		if err != nil {
			t.Fatal(err)
		}
		packed, err := keys.ParseStatement(file)
		if err != nil {
			t.Fatal(err)
		}
		if packed.StatementID() != statement.StatementID() || len(packed.Signatures) != 4 {
			t.Fatalf("item holds %d signatures of %s", len(packed.Signatures), packed.StatementID())
		}
		own := false
		for i, signature := range packed.Signatures {
			if i > 0 && bytes.Compare(packed.Signatures[i-1].Signer, signature.Signer) >= 0 {
				t.Fatal("signature lines are not in ascending key order")
			}
			own = own || bytes.Equal(signature.Signer, key.PublicKey())
			carried[string(signature.Signer)] = true
		}
		if !own {
			t.Fatal("item lacks its own signer's line")
		}
	}
	if len(carried) != 5 || len(statement.Signatures) != 5 {
		t.Fatalf("items carry %d signers, want 5", len(carried))
	}
}

// The freeze of ARCHITECTURE.md, "Worked test vector for key compromise", as
// trustee 1 puts it.
func TestFreezeItemMatchesTheDocumentedExample(t *testing.T) {
	const freeze = "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za kind=freeze feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq feed-after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q operator=3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q operator-after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q\n" +
		"signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka mfyjkgyysal22lfhamiebfu2kvrbtjpr7re6jns3blngz7ktnxj5ps7lwxczovwzbd7g3refqtykwlz2giqpr6ydzxaxopx5kmlfiaa\n" +
		"signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a y6yjigvqhql72sabq77hlpoedmvken22lnqpxd4miczw7jhmqfkmnoa6ndge77ucov5y3txfsalpxbmrwed2e763fgzbattsxms2way\n" +
		"signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa ty76sc4i4s4ujdqizd2ofvd7j467z3upo47wmwsl4pvm6kjkyqahswd3qwnrd77jd56ayrjjwknpewpwtpkimxrfumo5qsau6o4eqaa\n"
	statement, err := keys.ParseStatement([]byte(freeze))
	if err != nil {
		t.Fatal(err)
	}
	trustee1, err := keys.NewFromSeed(testBytes(t, "1317b193d1915e5a9a77c4c9b572c8cd621c56f5834d2c4a9a7eff5a4937e60e"))
	if err != nil {
		t.Fatal(err)
	}
	item, err := SignStatementItem(statement, trustee1, 1)
	if err != nil {
		t.Fatal(err)
	}
	target := itemTarget(item.Key, item.Salt)
	if got := hex.EncodeToString(target[:]); got != "6e3cd7d5d0245878fe5a8c4ea76db65cb49ef32a" || len(item.Value) != 924 || len(item.Salt) != 54 {
		t.Fatalf("target %s, value of %d bytes, salt of %d", got, len(item.Value), len(item.Salt))
	}
	if file, err := ParseStatementValue(item.Value); err != nil || string(file) != freeze {
		t.Fatalf("value holds %q, %v", file, err)
	}
	root := [32]byte(item.Salt[len(StatementSaltPrefix):])
	accepted, err := AcceptStatementItem(item, root, StatementSigners{Trustees: []ed25519.PublicKey{trustee1.PublicKey()}})
	if err != nil || accepted.Statement.StatementID() != statement.StatementID() || len(accepted.Statement.Signatures) != 1 {
		t.Fatalf("accepted %d signature lines, %v; want only the named trustee's", len(accepted.Statement.Signatures), err)
	}
	if _, err := AcceptStatementItem(item, root, StatementSigners{Operators: []ed25519.PublicKey{trustee1.PublicKey()}}); !errors.Is(err, ErrUnknownSigner) {
		t.Fatalf("a freeze by the operator key: %v, want ErrUnknownSigner", err)
	}
}

// The keys that are not in force take turns, the last named first whatever its
// role.
func TestSlotsTakeTurns(t *testing.T) {
	keyOf := func(n byte) ed25519.PublicKey { return bytes.Repeat([]byte{n}, keys.PublicKeySize) }
	root := keys.RootStatement{OperatorKey: keyOf(1)}
	for i := range byte(5) {
		root.TrusteeKeys = append(root.TrusteeKeys, keyOf(10+i))
	}
	const inForce, others = 17, 14
	if slots := SignersOf(root).slots(7); len(slots) != inForce {
		t.Fatalf("%d slots with no replaced key, want %d", len(slots), inForce)
	}
	// Four pending trustees with three kinds, and one operator key with two.
	signers := SignersOf(root, keys.KeySet{OperatorKey: root.OperatorKey, TrusteeKeys: root.TrusteeKeys, KeyHistoryStatements: []keys.Statement{
		{Kind: keys.KindNewTrustee, Trustee: keyOf(20)},
		{Kind: keys.KindNewTrustee, Trustee: keyOf(21)},
		{Kind: keys.KindNewTrustee, Trustee: keyOf(22)},
		{Kind: keys.KindNewOperatorKey, Operator: keyOf(2)},
		{Kind: keys.KindNewTrustee, Trustee: keyOf(23)},
	}})
	seen := make(map[string]bool)
	for turn := range int64(2) {
		slots := signers.slots(turn)
		if len(slots) != inForce+maxOtherSlots {
			t.Fatalf("check %d looks up %d slots, want %d", turn, len(slots), inForce+maxOtherSlots)
		}
		if turn == 0 && (slots[inForce].signer[0] != 23 || slots[inForce+3].signer[0] != 2 || slots[inForce+5].signer[0] != 22) {
			t.Fatalf("the last named keys are not first: %v", slots[inForce:])
		}
		for _, slot := range slots {
			seen[string(slot.signer)+string(slot.kind)] = true
		}
	}
	if len(seen) != inForce+others {
		t.Fatalf("two checks looked up %d slots, want all %d", len(seen), inForce+others)
	}
}

// A bootstrap asks the keys it finds along the way: the item of a new trustee
// names a new operator key, whose own item is found too.
func TestBootstrapAsksTheKeysItFinds(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, trustees := bootstrapMaterial(t, feedKey)
	fake := swarm.NewFake()
	putBootstrapRoot(t, ctx, fake, address, root, feedKey)
	newKey := func(seed byte) keys.Key {
		key, err := keys.NewFromSeed(bytes.Repeat([]byte{seed}, 32))
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	must := func(statement keys.Statement, err error) keys.Statement {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return statement
	}
	sign := func(statement keys.Statement, signers ...keys.Key) keys.Statement {
		for _, signer := range signers {
			statement = statement.AddSignature(signer)
		}
		return statement
	}
	trustee, nextOperator := newKey(0x71), newKey(0x72)
	first := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	second := sign(must(keys.NewTrusteeStatement(root.StatementID(), 2, first.StatementID(), trustee.PublicKey(), trustees[4].PublicKey())), trustees[:3]...)
	third := sign(must(keys.NewOperatorKeyStatement(root.StatementID(), 3, second.StatementID(), nextOperator.PublicKey(), keys.ActivationDelayed)), append(trustees[:3:3], trustee)...)
	veto := sign(must(keys.NewVetoStatement(third)), nextOperator)
	putBootstrapStatement(t, ctx, fake, address.RootHash, operator, keys.KindNewFeedKey, 1, first)
	putBootstrapStatement(t, ctx, fake, address.RootHash, trustees[0], keys.KindNewTrustee, 1, second)
	putBootstrapStatement(t, ctx, fake, address.RootHash, trustee, keys.KindNewOperatorKey, 1, third)
	putBootstrapStatement(t, ctx, fake, address.RootHash, nextOperator, keys.KindVeto, 1, veto)

	counting := &countingDHT{inner: fake}
	result, err := Bootstrap(ctx, address.String(), counting, nil, newFakeFirstSeen(), testBootstrapTime)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.StatementItems) != 4 || result.StatementItems[3].Statement.StatementID() != veto.StatementID() {
		t.Fatalf("found %d items, want the four with the veto last", len(result.StatementItems))
	}
	// The root item, 17 slots in force and five of the two new keys.
	if counting.getMutable != 23 {
		t.Fatalf("%d lookups, want 23", counting.getMutable)
	}
}

// After a fork the resolver stops before the statement that names a trustee.
// The follower still knows the key, so its freeze is found.
func TestRefreshAsksTheKeysFromBeforeAFork(t *testing.T) {
	ctx := context.Background()
	feedKey := testKey(t, testFeedKey1Seed)
	root, address, operator, trustees := bootstrapMaterial(t, feedKey)
	trustee, err := keys.NewFromSeed(bytes.Repeat([]byte{0x73}, 32))
	if err != nil {
		t.Fatal(err)
	}
	replacement := func(sequence uint64, previous string, public, replaces ed25519.PublicKey) keys.Statement {
		statement, err := keys.NewTrusteeStatement(root.StatementID(), sequence, previous, public, replaces)
		if err != nil {
			t.Fatal(err)
		}
		for _, signer := range trustees[:3] {
			statement = statement.AddSignature(signer)
		}
		return statement
	}
	first := bootstrapFeedKeyStatement(t, root, 1, root.StatementID(), feedKey, operator)
	second := replacement(2, first.StatementID(), testKey(t, testFeedKey1Seed).PublicKey(), trustees[4].PublicKey())
	third := replacement(3, second.StatementID(), trustee.PublicKey(), trustees[3].PublicKey())
	rival := replacement(2, first.StatementID(), operator.PublicKey(), trustees[4].PublicKey())
	var held []keys.ObservedStatement
	for _, statement := range []keys.Statement{first, second, third} {
		held = append(held, keys.ObservedStatement{Statement: statement, FirstSeen: testBootstrapTime})
	}
	before := keys.ResolveKeySet(root, held, testBootstrapTime)
	held = append(held, keys.ObservedStatement{Statement: rival, FirstSeen: testBootstrapTime})
	if set := keys.ResolveKeySet(root, held, testBootstrapTime); !set.Forked || len(before.KeyHistoryStatements) != 3 {
		t.Fatalf("forked = %v after %d statements", set.Forked, len(before.KeyHistoryStatements))
	}
	freeze, err := keys.NewFreezeStatement(root.StatementID(), 2, first.StatementID(), feedKey.PublicKey(), root.StatementID(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	fake := swarm.NewFake()
	putBootstrapStatement(t, ctx, fake, address.RootHash, trustee, keys.KindFreeze, 1, freeze.AddSignature(trustee))
	found := 0
	for turn := range int64(2) {
		result, _ := RefreshKeySet(ctx, address, root, fake, held, newFakeFirstSeen(), testBootstrapTime, turn, before)
		found += len(result.StatementItems)
	}
	if found == 0 {
		t.Fatal("the freeze under the trustee's key was not found")
	}
}
