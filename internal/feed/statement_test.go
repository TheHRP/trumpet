package feed

import (
	"bytes"
	"context"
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
