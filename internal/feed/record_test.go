package feed

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	testRootHex = "5f7133124bf9cf1c825be1e860ec5f2104a6e18500e68eb4d8aafe79aed7796f"

	testFeedKey1Seed = "de47f5ca547b7aeb646812a368e5182681673e45d19d2f5a1cea1aae9bb7879f"
	testFeedKey2Seed = "c45e76f0e606a8f205e7dc471b16770a3e41db6f000bd4c80821b194b11de034"
	testOperatorSeed = "a9e8dfd6b3bd3baa6e3e1aa46df0d9aae1c64e65748da57be3644985d7cb198f"

	// testVectorItem is the ready-to-put item file printed in
	// ARCHITECTURE.md's TOOT-35 byte example.
	testVectorItem = "trumpet-dht-item 1\n" +
		"target=e9437fb67a9a7273f944f8839c17fd3957b3f12f " +
		"key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq " +
		"salt=orzhk3lqmv2c24tfmnxxezbnoyyqax3rgmjex6opdsbfxypimdwf6iieu3qykahgr22nrkx6pgxno6lp " +
		"sequence=1 " +
		"value=mqzdu2ligiyduaabaibqibiga4eascqlbqgq4dyqcejbgzi " +
		"signature=ngfmilebsj6vnvia4yqg6e4kfhi3fw2i54kcfohudjtm6ld4h7nlw34nzeiulggob4hfpnu6ntbvtvds5fwzxkqw3janjdi7wdvpgca\n"
)

func testBytes(t *testing.T, text string) []byte {
	t.Helper()
	decoded, err := hex.DecodeString(text)
	if err != nil {
		t.Fatalf("decoding hex: %v", err)
	}
	return decoded
}

func testRoot(t *testing.T) [32]byte {
	t.Helper()
	var root [32]byte
	copy(root[:], testBytes(t, testRootHex))
	return root
}

func testKey(t *testing.T, seedHex string) keys.Key {
	t.Helper()
	key, err := keys.NewFromSeed(testBytes(t, seedHex))
	if err != nil {
		t.Fatalf("key from seed: %v", err)
	}
	return key
}

func testInfoHash(first byte) [20]byte {
	var infoHash [20]byte
	for i := range infoHash {
		infoHash[i] = first + byte(i)
	}
	return infoHash
}

func testSignItem(t *testing.T, key keys.Key, salt []byte, sequence int64, value []byte) Item {
	t.Helper()
	item := Item{
		Salt:     append([]byte(nil), salt...),
		Sequence: sequence,
		Value:    append([]byte(nil), value...),
	}
	copy(item.Key[:], key.PublicKey())
	signature := key.Sign(swarm.SigningBytes(salt, sequence, value))
	if len(signature) != keys.SignatureSize {
		t.Fatal("test key could not sign")
	}
	copy(item.Signature[:], signature)
	return item
}

func TestRecordMatchesApprovedVector(t *testing.T) {
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	var indexInfoHash [20]byte
	for i := range indexInfoHash {
		indexInfoHash[i] = byte(i)
	}

	record, err := SignRecord(root, indexInfoHash, 1, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	if got, want := hex.EncodeToString(record.Item.Value), "64323a696832303a000102030405060708090a0b0c0d0e0f1011121365"; got != want {
		t.Fatalf("value = %s, want %s", got, want)
	}
	if got, want := hex.EncodeToString(record.Item.Salt), "7472756d7065742d7265636f72642d7631005f7133124bf9cf1c825be1e860ec5f2104a6e18500e68eb4d8aafe79aed7796f"; got != want {
		t.Fatalf("salt = %s, want %s", got, want)
	}
	target := itemTarget(record.Item.Key, record.Item.Salt)
	if got, want := hex.EncodeToString(target[:]), "e9437fb67a9a7273f944f8839c17fd3957b3f12f"; got != want {
		t.Fatalf("target = %s, want %s", got, want)
	}
	text, err := MarshalItem(record.Item)
	if err != nil {
		t.Fatalf("MarshalItem: %v", err)
	}
	if string(text) != testVectorItem {
		t.Fatalf("item file:\n%s\nwant:\n%s", text, testVectorItem)
	}
	parsed, err := ParseItem(text)
	if err != nil {
		t.Fatalf("ParseItem: %v", err)
	}
	if parsed.Sequence != 1 || !bytes.Equal(parsed.Value, record.Item.Value) || !bytes.Equal(parsed.Signature[:], record.Item.Signature[:]) {
		t.Fatal("parsed item does not match the signed item")
	}
}

func TestRecordSignPutGetRoundTrip(t *testing.T) {
	ctx := context.Background()
	fake := swarm.NewFake()
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	indexInfoHash := testInfoHash(1)

	record, err := SignRecord(root, indexInfoHash, 3, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	if err := PutRecord(ctx, fake, record.Item); err != nil {
		t.Fatalf("PutRecord: %v", err)
	}
	got, found, err := GetRecord(ctx, fake, root, feedKey.PublicKey(), nil)
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if !found {
		t.Fatal("GetRecord found no record")
	}
	if got.IndexInfoHash != indexInfoHash {
		t.Fatalf("index info hash = %x, want %x", got.IndexInfoHash, indexInfoHash)
	}
	if got.Item.Sequence != 3 {
		t.Fatalf("sequence = %d, want 3", got.Item.Sequence)
	}
	if !bytes.Equal(got.Item.Signature[:], record.Item.Signature[:]) {
		t.Fatal("retrieved signature differs from the signed one")
	}
}

func TestRecordUnderAnotherKeyIgnored(t *testing.T) {
	ctx := context.Background()
	root := testRoot(t)
	currentKey := testKey(t, testFeedKey2Seed)
	otherKey := testKey(t, testFeedKey1Seed)

	record, err := SignRecord(root, testInfoHash(1), 1, otherKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	if _, err := AcceptRecord(record.Item, root, currentKey.PublicKey(), nil); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("AcceptRecord error = %v, want ErrWrongKey", err)
	}

	// The record is under the other key's target, so a lookup under the
	// current feed key finds nothing and does not use it.
	fake := swarm.NewFake()
	if err := PutRecord(ctx, fake, record.Item); err != nil {
		t.Fatalf("PutRecord: %v", err)
	}
	_, found, err := GetRecord(ctx, fake, root, currentKey.PublicKey(), nil)
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if found {
		t.Fatal("GetRecord used a record under another key")
	}
}

func TestRecordBadSignatureIgnored(t *testing.T) {
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	record, err := SignRecord(root, testInfoHash(1), 1, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	record.Item.Signature[0] ^= 0xff
	if _, err := AcceptRecord(record.Item, root, feedKey.PublicKey(), nil); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("AcceptRecord error = %v, want ErrBadSignature", err)
	}
}

func TestRecordRollbackIgnored(t *testing.T) {
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	held, err := SignRecord(root, testInfoHash(1), 5, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	older, err := SignRecord(root, testInfoHash(9), 4, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	if _, err := AcceptRecord(older.Item, root, feedKey.PublicKey(), &held); !errors.Is(err, ErrSequenceRollback) {
		t.Fatalf("AcceptRecord error = %v, want ErrSequenceRollback", err)
	}
}

func TestRecordEqualSequenceDifferentValueConflict(t *testing.T) {
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	held, err := SignRecord(root, testInfoHash(1), 5, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	conflict, err := SignRecord(root, testInfoHash(2), 5, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	if _, err := AcceptRecord(conflict.Item, root, feedKey.PublicKey(), &held); !errors.Is(err, ErrSequenceConflict) {
		t.Fatalf("AcceptRecord error = %v, want ErrSequenceConflict", err)
	}

	// The same value at the same sequence is a refresh, not a conflict.
	refresh, err := SignRecord(root, testInfoHash(1), 5, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	if _, err := AcceptRecord(refresh.Item, root, feedKey.PublicKey(), &held); err != nil {
		t.Fatalf("AcceptRecord refresh: %v", err)
	}
}

func TestRecordUnknownFieldTolerated(t *testing.T) {
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	indexInfoHash := testInfoHash(3)
	base := EncodeRecordValue(indexInfoHash)

	values := [][]byte{
		append(append(append([]byte(nil), base[:len(base)-1]...), []byte("4:note5:hello")...), 'e'),
		append(append([]byte("d4:note5:hello"), base[1:len(base)-1]...), 'e'),
	}
	for _, value := range values {
		item := testSignItem(t, feedKey, RecordSalt(root), 1, value)
		record, err := ParseRecord(item)
		if err != nil {
			t.Fatalf("ParseRecord(%q): %v", value, err)
		}
		if record.IndexInfoHash != indexInfoHash {
			t.Fatalf("index info hash = %x, want %x", record.IndexInfoHash, indexInfoHash)
		}
		if _, err := AcceptRecord(item, root, feedKey.PublicKey(), nil); err != nil {
			t.Fatalf("AcceptRecord(%q): %v", value, err)
		}
	}
}

func TestRecordWrongSaltRejected(t *testing.T) {
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	item := testSignItem(t, feedKey, []byte("some other salt"), 1, EncodeRecordValue(testInfoHash(1)))
	if _, err := AcceptRecord(item, root, feedKey.PublicKey(), nil); !errors.Is(err, ErrWrongSalt) {
		t.Fatalf("AcceptRecord error = %v, want ErrWrongSalt", err)
	}
}

func TestRecordRePutWithoutPrivateKey(t *testing.T) {
	ctx := context.Background()
	root := testRoot(t)
	publisherKey := testKey(t, testFeedKey2Seed)

	record, err := SignRecord(root, testInfoHash(7), 2, publisherKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	publisherDHT := swarm.NewFake()
	if err := PutRecord(ctx, publisherDHT, record.Item); err != nil {
		t.Fatalf("publisher PutRecord: %v", err)
	}

	// A follower fetches the complete item and re-puts it with no private
	// key. A third client then finds it.
	followerView, found, err := GetRecord(ctx, publisherDHT, root, publisherKey.PublicKey(), nil)
	if err != nil || !found {
		t.Fatalf("follower GetRecord: found=%v err=%v", found, err)
	}
	followerDHT := swarm.NewFake()
	if err := PutRecord(ctx, followerDHT, followerView.Item); err != nil {
		t.Fatalf("follower PutRecord: %v", err)
	}
	thirdView, found, err := GetRecord(ctx, followerDHT, root, publisherKey.PublicKey(), nil)
	if err != nil || !found {
		t.Fatalf("third GetRecord: found=%v err=%v", found, err)
	}
	if thirdView.IndexInfoHash != record.IndexInfoHash || thirdView.Item.Sequence != record.Item.Sequence {
		t.Fatal("third client did not retrieve the re-put record")
	}
	if !bytes.Equal(thirdView.Item.Signature[:], record.Item.Signature[:]) {
		t.Fatal("re-put changed the signature")
	}
}

func TestRecordLostReturnsNoneFound(t *testing.T) {
	ctx := context.Background()
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	fake := swarm.NewFake()
	record, err := SignRecord(root, testInfoHash(1), 1, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	if err := PutRecord(ctx, fake, record.Item); err != nil {
		t.Fatalf("PutRecord: %v", err)
	}
	fake.LoseAll()

	_, found, err := GetRecord(ctx, fake, root, feedKey.PublicKey(), nil)
	if err != nil {
		t.Fatalf("GetRecord after loss returned an error: %v", err)
	}
	if found {
		t.Fatal("GetRecord found a lost record")
	}
}

func TestRecordGetIgnoresUnacceptableItem(t *testing.T) {
	ctx := context.Background()
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	fake := swarm.NewFake()

	held, err := SignRecord(root, testInfoHash(1), 5, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	stale, err := SignRecord(root, testInfoHash(2), 4, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	// The fake refuses a lower sequence, so put the stale record first and
	// then let the higher one replace it; Get with the high held record must
	// still ignore the lower sequence the DHT returns.
	if err := PutRecord(ctx, fake, stale.Item); err != nil {
		t.Fatalf("PutRecord stale: %v", err)
	}
	_, found, err := GetRecord(ctx, fake, root, feedKey.PublicKey(), &held)
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if found {
		t.Fatal("GetRecord accepted a record older than the held one")
	}
}

func TestParseRecordValueRejectsMalformed(t *testing.T) {
	valid := EncodeRecordValue(testInfoHash(1))
	duplicate := append([]byte(nil), valid[:len(valid)-1]...)
	duplicate = append(duplicate, []byte("2:ih20:01234567890123456789")...)
	duplicate = append(duplicate, 'e')

	cases := map[string][]byte{
		"empty":          nil,
		"not dictionary": []byte("29:aaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
		"missing ih":     []byte("d1:x1:ae"),
		"duplicate ih":   duplicate,
		"short ih":       []byte("d2:ih19:0123456789012345678e"),
		"integer ih":     []byte("d2:ihi1ee"),
		"trailing":       append(append([]byte(nil), valid...), 'x'),
		"bad bencode":    []byte("d2:ih20:short"),
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseRecordValue(value); !errors.Is(err, ErrInvalidRecordValue) {
				t.Fatalf("ParseRecordValue error = %v, want ErrInvalidRecordValue", err)
			}
		})
	}
}
