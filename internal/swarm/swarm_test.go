package swarm

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strconv"
	"testing"
	"time"
)

const testTimeout = 3 * time.Minute

func testContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), testTimeout)
}

func newTestKey(t *testing.T) (ed25519.PrivateKey, [32]byte) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generating ed25519 key: %v", err)
	}
	var publicKey [32]byte
	copy(publicKey[:], pub)
	return key, publicKey
}

// testValue returns the bencoded byte-string form of s.
func testValue(s string) []byte {
	return append([]byte(strconv.Itoa(len(s))+":"), []byte(s)...)
}

func signTestValue(t *testing.T, key ed25519.PrivateKey, salt []byte, seq int64, value []byte) [64]byte {
	t.Helper()
	sig := ed25519.Sign(key, SigningBytes(salt, seq, value))
	var signature [64]byte
	copy(signature[:], sig)
	return signature
}

func putTestMutable(t *testing.T, d DHT, key ed25519.PrivateKey, publicKey [32]byte, salt []byte, seq int64, value []byte) error {
	t.Helper()
	return d.PutMutable(t.Context(), publicKey, salt, seq, value, signTestValue(t, key, salt, seq, value))
}

func checkTestMutable(t *testing.T, d DHT, publicKey [32]byte, salt []byte, wantSeq int64, wantValue []byte) {
	t.Helper()
	value, seq, signature, err := d.GetMutable(t.Context(), publicKey, salt)
	if err != nil {
		t.Fatalf("get mutable: %v", err)
	}
	if seq != wantSeq {
		t.Fatalf("sequence = %d, want %d", seq, wantSeq)
	}
	if !bytes.Equal(value, wantValue) {
		t.Fatalf("value = %q, want %q", value, wantValue)
	}
	if !ed25519.Verify(publicKey[:], SigningBytes(salt, seq, value), signature[:]) {
		t.Fatal("returned signature does not verify")
	}
}

// testRoundTrip is shared by the fake tests and the network-tagged test of the
// real implementation.
func testRoundTrip(t *testing.T, d DHT) {
	t.Helper()
	ctx, cancel := testContext(t)
	defer cancel()
	key, publicKey := newTestKey(t)
	salt := []byte("toot-17/round-trip")
	value1 := testValue("trumpet shared round trip, sequence 1")
	value2 := testValue("trumpet shared round trip, sequence 2")

	signature1 := signTestValue(t, key, salt, 1, value1)
	if err := d.PutMutable(ctx, publicKey, salt, 1, value1, signature1); err != nil {
		t.Fatalf("put mutable seq 1: %v", err)
	}
	checkTestMutable(t, d, publicKey, salt, 1, value1)

	signature2 := signTestValue(t, key, salt, 2, value2)
	if err := d.PutMutable(ctx, publicKey, salt, 2, value2, signature2); err != nil {
		t.Fatalf("put mutable seq 2: %v", err)
	}
	checkTestMutable(t, d, publicKey, salt, 2, value2)

	// A lower sequence number must never replace the newer value. A real
	// storage node may refuse the put; the observable rule is the same.
	_ = d.PutMutable(ctx, publicKey, salt, 1, value1, signature1)
	checkTestMutable(t, d, publicKey, salt, 2, value2)

	immutableValue := testValue("trumpet shared immutable round trip")
	target, err := d.PutImmutable(ctx, immutableValue)
	if err != nil {
		t.Fatalf("put immutable: %v", err)
	}
	gotImmutable, err := d.GetImmutable(ctx, target)
	if err != nil {
		t.Fatalf("get immutable: %v", err)
	}
	if !bytes.Equal(gotImmutable, immutableValue) {
		t.Fatalf("immutable value = %q, want %q", gotImmutable, immutableValue)
	}
}

func testSequenceRules(t *testing.T, d DHT) {
	t.Helper()
	key, publicKey := newTestKey(t)
	salt := []byte("toot-17/sequence")
	value5 := testValue("sequence five")
	value6 := testValue("sequence six")

	if err := putTestMutable(t, d, key, publicKey, salt, 5, value5); err != nil {
		t.Fatalf("put seq 5: %v", err)
	}
	_ = putTestMutable(t, d, key, publicKey, salt, 4, testValue("sequence four"))
	checkTestMutable(t, d, publicKey, salt, 5, value5)

	// The same sequence and value may refresh the stored item.
	_ = putTestMutable(t, d, key, publicKey, salt, 5, value5)
	checkTestMutable(t, d, publicKey, salt, 5, value5)

	// The same sequence with a different value must not replace it.
	_ = putTestMutable(t, d, key, publicKey, salt, 5, testValue("impostor"))
	checkTestMutable(t, d, publicKey, salt, 5, value5)

	if err := putTestMutable(t, d, key, publicKey, salt, 6, value6); err != nil {
		t.Fatalf("put seq 6: %v", err)
	}
	checkTestMutable(t, d, publicKey, salt, 6, value6)
}

func testBadSignatureOnPut(t *testing.T, d DHT) {
	t.Helper()
	ctx, cancel := testContext(t)
	defer cancel()
	key, publicKey := newTestKey(t)
	salt := []byte("toot-17/bad-signature")
	value := testValue("bad signature")
	signature := signTestValue(t, key, salt, 1, value)
	signature[0] ^= 0xff

	if err := d.PutMutable(ctx, publicKey, salt, 1, value, signature); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("put with bad signature: error = %v, want ErrInvalidSignature", err)
	}
}

func testOversizeValue(t *testing.T, d DHT) {
	t.Helper()
	ctx, cancel := testContext(t)
	defer cancel()
	key, publicKey := newTestKey(t)
	salt := []byte("toot-17/oversize")
	// 997 bytes of payload need a 4-byte bencode prefix: 1001 bytes in all.
	value := append([]byte("997:"), bytes.Repeat([]byte("x"), 997)...)
	signature := signTestValue(t, key, salt, 1, value)

	if err := d.PutMutable(ctx, publicKey, salt, 1, value, signature); !errors.Is(err, ErrValueTooBig) {
		t.Fatalf("put of 1001-byte value: error = %v, want ErrValueTooBig", err)
	}
}

func testSaltSeparatesItems(t *testing.T, d DHT) {
	t.Helper()
	key, publicKey := newTestKey(t)
	saltA := []byte("toot-17/salt-a")
	saltB := []byte("toot-17/salt-b")
	valueA := testValue("value under salt A")
	valueB := testValue("value under salt B")

	if err := putTestMutable(t, d, key, publicKey, saltA, 1, valueA); err != nil {
		t.Fatalf("put under salt A: %v", err)
	}
	if err := putTestMutable(t, d, key, publicKey, saltB, 1, valueB); err != nil {
		t.Fatalf("put under salt B: %v", err)
	}
	checkTestMutable(t, d, publicKey, saltA, 1, valueA)
	checkTestMutable(t, d, publicKey, saltB, 1, valueB)
}

func TestSigningBytes(t *testing.T) {
	value := []byte("12:Hello World!")
	if got, want := string(SigningBytes(nil, 1, value)), "3:seqi1e1:v12:Hello World!"; got != want {
		t.Fatalf("SigningBytes without salt = %q, want %q", got, want)
	}
	if got, want := string(SigningBytes([]byte("foobar"), 1, value)), "4:salt6:foobar3:seqi1e1:v12:Hello World!"; got != want {
		t.Fatalf("SigningBytes with salt = %q, want %q", got, want)
	}
}

func TestFake(t *testing.T) {
	tests := []struct {
		name string
		run  func(*testing.T, *Fake)
	}{
		{"round trip", func(t *testing.T, f *Fake) { testRoundTrip(t, f) }},
		{"sequence number rules", func(t *testing.T, f *Fake) { testSequenceRules(t, f) }},
		{"bad signature rejected on put", func(t *testing.T, f *Fake) { testBadSignatureOnPut(t, f) }},
		{"bad signature rejected on get", testFakeBadSignatureOnGet},
		{"oversize value rejected", func(t *testing.T, f *Fake) { testOversizeValue(t, f) }},
		{"1000-byte value accepted", testFakeValueLimit},
		{"salt separates items", func(t *testing.T, f *Fake) { testSaltSeparatesItems(t, f) }},
		{"simulated lapse", testFakeLoseAll},
		{"simulated outage", testFakeSetFault},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.run(t, NewFake())
		})
	}
}

func testFakeValueLimit(t *testing.T, fake *Fake) {
	key, publicKey := newTestKey(t)
	salt := []byte("toot-17/value-limit")
	// 996 bytes of payload need a 4-byte bencode prefix: exactly 1000 bytes.
	value := append([]byte("996:"), bytes.Repeat([]byte("x"), 996)...)
	if err := putTestMutable(t, fake, key, publicKey, salt, 1, value); err != nil {
		t.Fatalf("put of exactly 1000 bencoded bytes: %v", err)
	}
}

func testFakeBadSignatureOnGet(t *testing.T, fake *Fake) {
	key, publicKey := newTestKey(t)
	salt := []byte("toot-17/bad-signature-on-get")
	value := testValue("stored value")
	if err := putTestMutable(t, fake, key, publicKey, salt, 1, value); err != nil {
		t.Fatalf("put: %v", err)
	}

	target := mutableTarget(publicKey, salt)
	fake.mu.Lock()
	stored := fake.mutable[target]
	stored.signature[0] ^= 0xff
	fake.mutable[target] = stored
	fake.mu.Unlock()

	if _, _, _, err := fake.GetMutable(context.Background(), publicKey, salt); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("get with corrupted stored signature: error = %v, want ErrInvalidSignature", err)
	}
}

func testFakeLoseAll(t *testing.T, fake *Fake) {
	key, publicKey := newTestKey(t)
	salt := []byte("toot-17/lapse")
	if err := putTestMutable(t, fake, key, publicKey, salt, 1, testValue("lapse")); err != nil {
		t.Fatalf("put: %v", err)
	}
	immutableTarget, err := fake.PutImmutable(context.Background(), testValue("lapse immutable"))
	if err != nil {
		t.Fatalf("put immutable: %v", err)
	}

	fake.LoseAll()

	if _, _, _, err := fake.GetMutable(context.Background(), publicKey, salt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after lapse: error = %v, want ErrNotFound", err)
	}
	if _, err := fake.GetImmutable(context.Background(), immutableTarget); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get immutable after lapse: error = %v, want ErrNotFound", err)
	}
}

func testFakeSetFault(t *testing.T, fake *Fake) {
	key, publicKey := newTestKey(t)
	salt := []byte("toot-17/outage")
	value := testValue("outage")
	fault := errors.New("simulated outage")
	fake.SetFault(fault)

	if err := putTestMutable(t, fake, key, publicKey, salt, 1, value); !errors.Is(err, fault) {
		t.Fatalf("put during outage: error = %v, want the simulated fault", err)
	}
	if _, _, _, err := fake.GetMutable(context.Background(), publicKey, salt); !errors.Is(err, fault) {
		t.Fatalf("get during outage: error = %v, want the simulated fault", err)
	}

	fake.SetFault(nil)
	if err := putTestMutable(t, fake, key, publicKey, salt, 1, value); err != nil {
		t.Fatalf("put after outage: %v", err)
	}
}
