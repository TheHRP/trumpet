//go:build network

// The test in this file uses the public BitTorrent DHT. It is behind the
// "network" build tag so make check never touches the network. Run it with:
//
//	make network-test
package spike_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/dht/v2/exts/getput"
	"github.com/anacrolix/torrent/bencode"
)

const (
	bootstrapTimeout = 2 * time.Minute
	queryTimeout     = 3 * time.Minute
)

type mutableItem struct {
	key    ed25519.PrivateKey
	pub    [32]byte
	salt   []byte
	target bep44.Target
}

func newMutableItem(t *testing.T, salt string) mutableItem {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generating ed25519 key: %v", err)
	}
	m := mutableItem{key: key, salt: []byte(salt)}
	copy(m.pub[:], pub)
	m.target = bep44.MakeMutableTarget(m.pub, m.salt)
	return m
}

func newServer(t *testing.T, name string) *dht.Server {
	t.Helper()
	s, err := dht.NewServer(nil)
	if err != nil {
		t.Fatalf("%s: starting DHT node: %v", name, err)
	}
	t.Cleanup(s.Close)
	ctx, cancel := context.WithTimeout(context.Background(), bootstrapTimeout)
	defer cancel()
	start := time.Now()
	if _, err := s.BootstrapContext(ctx); err != nil {
		t.Fatalf("%s: bootstrap: %v", name, err)
	}
	t.Logf("%s: bootstrapped in %s, %d nodes in table", name, time.Since(start).Round(time.Millisecond), s.NumNodes())
	return s
}

func (m mutableItem) signedPut(seq int64, v any) bep44.Put {
	p := bep44.Put{V: v, K: &m.pub, Salt: m.salt, Seq: seq}
	p.Sign(m.key)
	return p
}

func putMutable(ctx context.Context, s *dht.Server, m mutableItem, p bep44.Put) error {
	_, err := getput.Put(ctx, m.target, s, m.salt, func(int64) bep44.Put { return p })
	return err
}

func getMutable(ctx context.Context, s *dht.Server, m mutableItem) (getput.GetResult, error) {
	res, _, err := getput.Get(ctx, m.target, s, nil, m.salt)
	return res, err
}

// reputPublic republishes a mutable item without a private key. Its arguments
// are exactly the five public values a follower has after a get.
func reputPublic(ctx context.Context, s *dht.Server, pub [32]byte, salt []byte, seq int64, v bencode.Bytes, sig [64]byte) error {
	target := bep44.MakeMutableTarget(pub, salt)
	p := bep44.Put{V: v, K: &pub, Salt: salt, Seq: seq, Sig: sig}
	_, err := getput.Put(ctx, target, s, salt, func(int64) bep44.Put { return p })
	return err
}

func rawValue(v any) bencode.Bytes {
	return bencode.Bytes(bencode.MustMarshal(v))
}

func checkFetched(t *testing.T, what string, res getput.GetResult, wantSeq int64, want bencode.Bytes) {
	t.Helper()
	if !res.Mutable {
		t.Fatalf("%s: fetched item is not mutable", what)
	}
	if res.Seq != wantSeq {
		t.Fatalf("%s: fetched seq = %d, want %d", what, res.Seq, wantSeq)
	}
	if !bytes.Equal(res.V, want) {
		t.Fatalf("%s: fetched value = %q, want %q", what, []byte(res.V), []byte(want))
	}
}

// TestBEP44Mutable covers the first two behaviours: a put with a salt and
// sequence number 1 read back by a second DHT node, then a sequence-2 update
// and a lower-sequence put that must not replace it.
func TestBEP44Mutable(t *testing.T) {
	nodeA := newServer(t, "node A")
	nodeB := newServer(t, "node B")
	m := newMutableItem(t, "toot-15/mutable")
	value1 := rawValue("trumpet TOOT-15 mutable value, sequence 1")
	value2 := rawValue("trumpet TOOT-15 mutable value, sequence 2")

	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()

	start := time.Now()
	if err := putMutable(ctx, nodeA, m, m.signedPut(1, value1)); err != nil {
		t.Fatalf("put seq 1: %v", err)
	}
	put1 := time.Since(start)
	t.Logf("put seq 1 took %s", put1.Round(time.Millisecond))

	start = time.Now()
	res, err := getMutable(ctx, nodeB, m)
	if err != nil {
		t.Fatalf("get seq 1 from node B: %v", err)
	}
	get1 := time.Since(start)
	checkFetched(t, "get seq 1", res, 1, value1)
	t.Logf("get seq 1 from node B took %s", get1.Round(time.Millisecond))

	start = time.Now()
	if err := putMutable(ctx, nodeA, m, m.signedPut(2, value2)); err != nil {
		t.Fatalf("put seq 2: %v", err)
	}
	put2 := time.Since(start)
	t.Logf("put seq 2 took %s", put2.Round(time.Millisecond))

	start = time.Now()
	res, err = getMutable(ctx, nodeB, m)
	if err != nil {
		t.Fatalf("get seq 2 from node B: %v", err)
	}
	get2 := time.Since(start)
	checkFetched(t, "get seq 2", res, 2, value2)
	t.Logf("get seq 2 from node B took %s", get2.Round(time.Millisecond))

	// A lower sequence number must not replace the newer value. Whether the
	// put is accepted by some node or refused, the getter must still see seq 2.
	lowerErr := putMutable(ctx, nodeA, m, m.signedPut(1, value1))
	t.Logf("put seq 1 over seq 2 returned: %v", lowerErr)
	res, err = getMutable(ctx, nodeB, m)
	if err != nil {
		t.Fatalf("get after lower-sequence put: %v", err)
	}
	checkFetched(t, "get after lower-sequence put", res, 2, value2)

	fmt.Printf("RESULT mutable: seq 1 put %s, get %s; seq 2 put %s, get %s; lower-seq put error=%v; getter still sees seq 2 and the seq 2 value\n",
		put1.Round(time.Millisecond), get1.Round(time.Millisecond),
		put2.Round(time.Millisecond), get2.Round(time.Millisecond), lowerErr)
}

// TestBEP44KeylessReput covers the third behaviour: a node that has only the
// public key, salt, sequence number, value and signature republishes the item.
// The private key is not passed to this function at all.
func TestBEP44KeylessReput(t *testing.T) {
	nodeA := newServer(t, "node A")
	nodeB := newServer(t, "node B")
	m := newMutableItem(t, "toot-15/keyless-reput")
	value := rawValue("trumpet TOOT-15 keyless republish")

	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()

	if err := putMutable(ctx, nodeA, m, m.signedPut(7, value)); err != nil {
		t.Fatalf("put seq 7: %v", err)
	}
	res, err := getMutable(ctx, nodeB, m)
	if err != nil {
		t.Fatalf("get from node B: %v", err)
	}
	checkFetched(t, "get before keyless re-put", res, 7, value)

	// From here on only public material is used. Node A, the only node that
	// ever held the private key, is shut down first.
	pub, salt, seq, v, sig := m.pub, m.salt, res.Seq, res.V, res.Sig
	nodeA.Close()

	start := time.Now()
	if err := reputPublic(ctx, nodeB, pub, salt, seq, v, sig); err != nil {
		t.Fatalf("keyless re-put: %v", err)
	}
	reputTime := time.Since(start)

	nodeC := newServer(t, "node C")
	res, err = getMutable(ctx, nodeC, m)
	if err != nil {
		t.Fatalf("get after keyless re-put: %v", err)
	}
	checkFetched(t, "get after keyless re-put", res, 7, value)
	fmt.Printf("RESULT keyless re-put: re-put with public key, salt, seq, value and signature only (private-key node closed) took %s; a third node read the value back\n",
		reputTime.Round(time.Millisecond))
}

// TestBEP44Immutable covers the fourth behaviour: an immutable item, which the
// root statement may need, is stored under the SHA-1 of its bencoded value.
func TestBEP44Immutable(t *testing.T) {
	nodeA := newServer(t, "node A")
	nodeB := newServer(t, "node B")
	value := rawValue("trumpet TOOT-15 immutable item")
	p := bep44.Put{V: value}
	target := p.Target()

	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()

	start := time.Now()
	_, err := getput.Put(ctx, target, nodeA, nil, func(int64) bep44.Put { return p })
	if err != nil {
		t.Fatalf("immutable put: %v", err)
	}
	putTime := time.Since(start)

	start = time.Now()
	res, _, err := getput.Get(ctx, target, nodeB, nil, nil)
	if err != nil {
		t.Fatalf("immutable get: %v", err)
	}
	getTime := time.Since(start)
	if res.Mutable {
		t.Fatalf("immutable get returned a mutable item")
	}
	if !bytes.Equal(res.V, value) {
		t.Fatalf("immutable value = %q, want %q", []byte(res.V), []byte(value))
	}
	fmt.Printf("RESULT immutable: put %s, get %s, value round-tripped under target %x\n",
		putTime.Round(time.Millisecond), getTime.Round(time.Millisecond), target)
}

// TestBEP44SizeLimit covers the fifth behaviour. BEP 44 limits the bencoded
// form of v to 1000 bytes, so an exactly-1000-byte bencoded value is a byte
// string of 996 bytes ("996:" plus the bytes).
func TestBEP44SizeLimit(t *testing.T) {
	nodeA := newServer(t, "node A")
	nodeB := newServer(t, "node B")

	value1000 := bencode.Bytes(append([]byte("996:"), bytes.Repeat([]byte("x"), 996)...))
	value1001 := bencode.Bytes(append([]byte("997:"), bytes.Repeat([]byte("x"), 997)...))
	if len(value1000) != 1000 || len(value1001) != 1001 {
		t.Fatalf("bad test values: len(value1000)=%d len(value1001)=%d", len(value1000), len(value1001))
	}

	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()

	m1000 := newMutableItem(t, "toot-15/size-1000")
	p1000 := m1000.signedPut(1, value1000)
	if err := bep44.Check(p1000.ToItem()); err != nil {
		t.Fatalf("local check of 1000-byte value: %v", err)
	}
	start := time.Now()
	if err := putMutable(ctx, nodeA, m1000, p1000); err != nil {
		t.Fatalf("put of 1000-byte bencoded value: %v", err)
	}
	put1000 := time.Since(start)
	res, err := getMutable(ctx, nodeB, m1000)
	if err != nil {
		t.Fatalf("get of 1000-byte bencoded value: %v", err)
	}
	checkFetched(t, "1000-byte value", res, 1, value1000)

	m1001 := newMutableItem(t, "toot-15/size-1001")
	p1001 := m1001.signedPut(1, value1001)
	checkErr := bep44.Check(p1001.ToItem())
	putErr := putMutable(ctx, nodeA, m1001, p1001)
	tooBig := errors.Is(checkErr, bep44.ErrValueFieldTooBig) || errors.Is(putErr, bep44.ErrValueFieldTooBig)
	fmt.Printf("RESULT size: 1000 bencoded bytes put %s and read back; 1001 bytes: local check error=%v, network put error=%v (BEP 44 error 205 seen=%v)\n",
		put1000.Round(time.Millisecond), checkErr, putErr, tooBig)
	t.Logf("1001-byte value: local check=%v, network put=%v", checkErr, putErr)

	// A Go string of 1000 bytes is 1005 bytes once bencoded, so it is over
	// the limit too. Report this because the ticket says "1000 bytes".
	string1000 := string(bytes.Repeat([]byte("s"), 1000))
	encoded := bencode.MustMarshal(string1000)
	t.Logf("a 1000-byte Go string bencodes to %d bytes", len(encoded))
}

// TestRetention measures how long an item remains retrievable without being
// re-put. It is skipped unless TRUMPET_SPIKE_RETENTION=1 because it takes two
// hours. Run it with:
//
//	TRUMPET_SPIKE_RETENTION=1 go test -tags network -count=1 -v -timeout 3h \
//		-run '^TestRetention$' ./internal/swarm/spike
func TestRetention(t *testing.T) {
	if testing.Short() {
		t.Skip("retention measurement takes two hours")
	}
	if v := os.Getenv("TRUMPET_SPIKE_RETENTION"); v != "1" {
		t.Skip("set TRUMPET_SPIKE_RETENTION=1 to run the two-hour retention measurement")
	}

	nodeA := newServer(t, "node A")
	m := newMutableItem(t, "toot-15/retention")
	value := rawValue("trumpet TOOT-15 retention probe")

	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	if err := putMutable(ctx, nodeA, m, m.signedPut(1, value)); err != nil {
		t.Fatalf("retention put: %v", err)
	}
	putAt := time.Now()
	nodeA.Close() // the item is not re-put after this
	fmt.Printf("RETENTION put at %s, target %x\n", putAt.Format(time.RFC3339), m.target)

	for _, check := range []struct {
		name  string
		after time.Duration
	}{
		{"30m", 30 * time.Minute},
		{"1h", time.Hour},
		{"2h", 2 * time.Hour},
	} {
		if wait := time.Until(putAt.Add(check.after)); wait > 0 {
			time.Sleep(wait)
		}
		node := newServer(t, "retention checker "+check.name)
		getCtx, getCancel := context.WithTimeout(context.Background(), queryTimeout)
		start := time.Now()
		res, err := getMutable(getCtx, node, m)
		getCancel()
		elapsed := time.Since(start)
		found := err == nil && res.Mutable && res.Seq == 1 && bytes.Equal(res.V, value)
		fmt.Printf("RETENTION at %s (elapsed %s): found=%v get took %s err=%v\n",
			check.name, time.Since(putAt).Round(time.Second), found, elapsed.Round(time.Millisecond), err)
		node.Close()
	}
}
