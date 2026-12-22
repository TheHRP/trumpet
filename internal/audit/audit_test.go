package audit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/swarm"
)

type fakeLocal struct {
	complete     bool
	data         []byte
	readErr      error
	checkErr     error
	reads        int
	changeOnRead int
}

func (l *fakeLocal) Complete() bool { return l.complete }

func (l *fakeLocal) ReadBlock(piece, begin, length int) ([]byte, error) {
	l.reads++
	if l.readErr != nil {
		return nil, l.readErr
	}
	start := piece*int(BlockSize) + begin
	if piece < 0 || begin < 0 || length < 0 || start < 0 || start+length > len(l.data) {
		return nil, io.ErrUnexpectedEOF
	}
	block := append([]byte(nil), l.data[start:start+length]...)
	if l.changeOnRead > 0 && l.reads >= l.changeOnRead && len(block) > 0 {
		block[0] ^= 0xff
	}
	return block, nil
}

func (l *fakeLocal) CheckBlock(piece, begin, length int) error {
	return l.checkErr
}

type fakeBlocks struct {
	calls int
	fn    func(infoHash [20]byte, peer string, index, begin, length int) ([]byte, error)
}

func (f *fakeBlocks) RequestBlock(ctx context.Context, infoHash [20]byte, peer string, index, begin, length int) ([]byte, error) {
	f.calls++
	if f.fn == nil {
		return nil, swarm.ErrNoBlockAnswer
	}
	return f.fn(infoHash, peer, index, begin, length)
}

func testBytes(n int, seed byte) []byte {
	data := make([]byte, n)
	for i := range data {
		data[i] = seed + byte(i)
	}
	return data
}

func fixedClock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

func honestBlock(data []byte, pieceLength int64) func([20]byte, string, int, int, int) ([]byte, error) {
	return func(_ [20]byte, _ string, piece, begin, length int) ([]byte, error) {
		start := int64(piece)*pieceLength + int64(begin)
		if start < 0 || length < 0 || start+int64(length) > int64(len(data)) {
			return nil, io.ErrUnexpectedEOF
		}
		return append([]byte(nil), data[start:start+int64(length)]...), nil
	}
}

func TestAuditHonestPeerPasses(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	data := testBytes(2*int(BlockSize)+500, 1)
	datasetID := [20]byte{1, 2, 3}
	local := &fakeLocal{complete: true, data: data}
	blocks := &fakeBlocks{fn: honestBlock(data, BlockSize)}
	auditor := New(blocks, rand.New(rand.NewSource(1)), fixedClock(now))

	result, err := auditor.Audit(t.Context(), Request{
		Peer:        "192.0.2.1:42069",
		DatasetID:   datasetID,
		Size:        int64(len(data)),
		PieceLength: BlockSize,
		Local:       local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != Pass {
		t.Fatalf("outcome = %v (%v), want pass", result.Outcome, result.Err)
	}
	if result.Peer != "192.0.2.1:42069" || result.DatasetID != datasetID {
		t.Fatalf("result does not name the peer and dataset: %+v", result)
	}
	if !result.Time.Equal(now) {
		t.Fatalf("time = %v, want injected clock %v", result.Time, now)
	}
	if result.Block.Length <= 0 || int64(result.Block.Length) > BlockSize {
		t.Fatalf("block length = %d, want 1..%d", result.Block.Length, BlockSize)
	}
	if blocks.calls != 1 {
		t.Fatalf("peer requests = %d, want exactly one", blocks.calls)
	}
}

func TestAuditWrongBytesFails(t *testing.T) {
	data := testBytes(int(BlockSize), 2)
	local := &fakeLocal{complete: true, data: data}
	blocks := &fakeBlocks{fn: func(_ [20]byte, _ string, piece, begin, length int) ([]byte, error) {
		block := append([]byte(nil), data[piece*int(BlockSize)+begin:piece*int(BlockSize)+begin+length]...)
		block[0] ^= 0xff
		return block, nil
	}}
	auditor := New(blocks, rand.New(rand.NewSource(2)), nil)

	result, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.2:1", DatasetID: [20]byte{2}, Size: int64(len(data)), PieceLength: BlockSize, Local: local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != Fail {
		t.Fatalf("outcome = %v (%v), want fail", result.Outcome, result.Err)
	}
}

func TestAuditSilentPeerGivesNoAnswer(t *testing.T) {
	data := testBytes(int(BlockSize), 3)
	local := &fakeLocal{complete: true, data: data}
	blocks := &fakeBlocks{fn: func([20]byte, string, int, int, int) ([]byte, error) {
		return nil, swarm.ErrNoBlockAnswer
	}}
	auditor := New(blocks, rand.New(rand.NewSource(3)), nil)

	start := time.Now()
	result, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.3:1", DatasetID: [20]byte{3}, Size: int64(len(data)), PieceLength: BlockSize, Local: local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != NoAnswer {
		t.Fatalf("outcome = %v, want no answer", result.Outcome)
	}
	if !errors.Is(result.Err, swarm.ErrNoBlockAnswer) {
		t.Fatalf("result error = %v, want ErrNoBlockAnswer", result.Err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("a silent fake peer took %v; the test must not wait for a real timeout", elapsed)
	}
}

func TestAuditPeerLackingPieceGivesNoAnswer(t *testing.T) {
	data := testBytes(int(BlockSize), 4)
	local := &fakeLocal{complete: true, data: data}
	blocks := &fakeBlocks{fn: func([20]byte, string, int, int, int) ([]byte, error) {
		return nil, swarm.ErrPeerLacksPiece
	}}
	auditor := New(blocks, rand.New(rand.NewSource(4)), nil)

	result, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.4:1", DatasetID: [20]byte{4}, Size: int64(len(data)), PieceLength: BlockSize, Local: local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != NoAnswer {
		t.Fatalf("outcome = %v, want no answer", result.Outcome)
	}
}

func TestAuditIncompleteLocalCopyIsRefused(t *testing.T) {
	local := &fakeLocal{complete: false, data: testBytes(int(BlockSize), 5)}
	blocks := &fakeBlocks{}
	auditor := New(blocks, rand.New(rand.NewSource(5)), nil)

	_, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.5:1", DatasetID: [20]byte{5}, Size: BlockSize, PieceLength: BlockSize, Local: local,
	})
	if !errors.Is(err, ErrLocalIncomplete) {
		t.Fatalf("error = %v, want ErrLocalIncomplete", err)
	}
	if blocks.calls != 0 {
		t.Fatalf("peer was asked %d times despite an incomplete local copy", blocks.calls)
	}
}

func TestAuditLocalReadErrorIsNotBlamedOnPeer(t *testing.T) {
	readErr := errors.New("disk read failed")
	local := &fakeLocal{complete: true, data: testBytes(int(BlockSize), 6), readErr: readErr}
	blocks := &fakeBlocks{}
	auditor := New(blocks, rand.New(rand.NewSource(6)), nil)

	result, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.6:1", DatasetID: [20]byte{6}, Size: BlockSize, PieceLength: BlockSize, Local: local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != LocalCopyUnusable {
		t.Fatalf("outcome = %v, want local copy unusable", result.Outcome)
	}
	if !errors.Is(result.Err, readErr) {
		t.Fatalf("result error = %v, want the local read error", result.Err)
	}
	if blocks.calls != 0 {
		t.Fatalf("peer was asked %d times after a local read failure", blocks.calls)
	}
}

func TestAuditLocalSelfCheckFailureIsNotBlamedOnPeer(t *testing.T) {
	data := testBytes(int(BlockSize), 7)
	local := &fakeLocal{complete: true, data: data, checkErr: errors.New("piece hash mismatch")}
	blocks := &fakeBlocks{fn: func(_ [20]byte, _ string, piece, begin, length int) ([]byte, error) {
		block := append([]byte(nil), data[piece*int(BlockSize)+begin:piece*int(BlockSize)+begin+length]...)
		block[0] ^= 0xff
		return block, nil
	}}
	auditor := New(blocks, rand.New(rand.NewSource(7)), nil)

	result, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.7:1", DatasetID: [20]byte{7}, Size: BlockSize, PieceLength: BlockSize, Local: local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != LocalCopyUnusable {
		t.Fatalf("outcome = %v (%v), want local copy unusable", result.Outcome, result.Err)
	}
	if blocks.calls != 1 {
		t.Fatalf("peer requests = %d, want one", blocks.calls)
	}
}

func TestAuditLocalChangeDuringAuditIsNotBlamedOnPeer(t *testing.T) {
	data := testBytes(int(BlockSize), 8)
	local := &fakeLocal{complete: true, data: data, changeOnRead: 2}
	blocks := &fakeBlocks{fn: func(_ [20]byte, _ string, piece, begin, length int) ([]byte, error) {
		block := append([]byte(nil), data[piece*int(BlockSize)+begin:piece*int(BlockSize)+begin+length]...)
		block[0] ^= 0xff
		return block, nil
	}}
	auditor := New(blocks, rand.New(rand.NewSource(8)), nil)

	result, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.8:1", DatasetID: [20]byte{8}, Size: BlockSize, PieceLength: BlockSize, Local: local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != LocalCopyUnusable {
		t.Fatalf("outcome = %v, want local copy unusable", result.Outcome)
	}
}

func TestAuditShortFinalBlock(t *testing.T) {
	data := testBytes(int(BlockSize)+123, 9)
	local := &fakeLocal{complete: true, data: data}
	blocks := &fakeBlocks{fn: honestBlock(data, BlockSize)}
	// crypto/rand.Int masks this to 1 for a two-position dataset, selecting
	// the final short block.
	auditor := New(blocks, bytes.NewReader(bytes.Repeat([]byte{1}, 64)), nil)

	result, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.9:1", DatasetID: [20]byte{9}, Size: int64(len(data)), PieceLength: BlockSize, Local: local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != Pass {
		t.Fatalf("outcome = %v (%v), want pass", result.Outcome, result.Err)
	}
	if result.Block.Piece != 1 || result.Block.Begin != 0 || result.Block.Length != 123 {
		t.Fatalf("block = %+v, want the 123-byte final block", result.Block)
	}
}

func TestAuditDatasetSmallerThanOneBlock(t *testing.T) {
	data := testBytes(100, 10)
	local := &fakeLocal{complete: true, data: data}
	blocks := &fakeBlocks{fn: honestBlock(data, BlockSize)}
	auditor := New(blocks, bytes.NewReader(make([]byte, 64)), nil)

	result, err := auditor.Audit(t.Context(), Request{
		Peer: "192.0.2.10:1", DatasetID: [20]byte{10}, Size: int64(len(data)), PieceLength: BlockSize, Local: local,
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != Pass || result.Block.Length != 100 {
		t.Fatalf("result = %+v, want one 100-byte pass", result)
	}
}

func TestChooseBlockCoversDatasetAndNeverRepeatsForPeer(t *testing.T) {
	size := 5*BlockSize + 777
	pieceLength := BlockSize
	count, err := BlockCount(size, pieceLength)
	if err != nil {
		t.Fatal(err)
	}
	if count != 6 {
		t.Fatalf("block count = %d, want 6", count)
	}
	random := rand.New(rand.NewSource(42))
	seen := make(map[Block]bool)
	var previous *Block
	for i := 0; i < 300; i++ {
		block, err := ChooseBlock(random, size, pieceLength, previous)
		if err != nil {
			t.Fatalf("choose %d: %v", i, err)
		}
		if previous != nil && block == *previous {
			t.Fatalf("chose the same block twice in a row: %+v", block)
		}
		seen[block] = true
		previous = &block
	}
	if len(seen) != int(count) {
		t.Fatalf("saw %d distinct blocks, want all %d: %v", len(seen), count, seen)
	}
	if len(seen) == 1 {
		t.Fatal("block choice is constant")
	}
}

func TestChooseBlockRefusesToRepeatOnlyBlock(t *testing.T) {
	only := Block{Piece: 0, Begin: 0, Length: 100}
	_, err := ChooseBlock(bytes.NewReader(make([]byte, 64)), 100, BlockSize, &only)
	if !errors.Is(err, ErrNoAlternativeBlock) {
		t.Fatalf("error = %v, want ErrNoAlternativeBlock", err)
	}
}

func TestAuditDoesNotRepeatThePeersPreviousBlock(t *testing.T) {
	data := testBytes(2*int(BlockSize), 13)
	local := &fakeLocal{complete: true, data: data}
	blocks := &fakeBlocks{fn: honestBlock(data, BlockSize)}
	newAuditor := func() *Auditor {
		return New(blocks, bytes.NewReader(bytes.Repeat([]byte{0}, 64)), nil)
	}
	request := Request{
		Peer: "192.0.2.13:1", DatasetID: [20]byte{13}, Size: int64(len(data)), PieceLength: BlockSize, Local: local,
	}

	first, err := newAuditor().Audit(t.Context(), request)
	if err != nil {
		t.Fatalf("first audit: %v", err)
	}
	if first.Outcome != Pass || first.Block.Piece != 0 {
		t.Fatalf("first result = %+v, want a pass on piece 0", first)
	}
	request.PreviousBlock = &first.Block
	second, err := newAuditor().Audit(t.Context(), request)
	if err != nil {
		t.Fatalf("second audit: %v", err)
	}
	if second.Outcome != Pass {
		t.Fatalf("second outcome = %v, want pass", second.Outcome)
	}
	if second.Block == first.Block {
		t.Fatalf("second audit repeated block %+v", second.Block)
	}
}

func TestAuditWithFakeSwarmReachesOnlyNamedPeer(t *testing.T) {
	ctx := t.Context()
	fakeSwarm := swarm.NewFakeSwarm()
	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()
	a := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: dirA, Port: 4301, IP: "10.0.0.1"})
	b := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: dirB, Port: 4302, IP: "10.0.0.2"})
	c := fakeSwarm.NewClient(swarm.FakeClientConfig{DataDir: dirC, Port: 4303, IP: "10.0.0.3"})
	t.Cleanup(func() { a.Close(); b.Close(); c.Close() })

	data := testBytes(int(BlockSize)+99, 11)
	for _, dir := range []string{dirA, dirB, dirC} {
		writeTestFile(t, dir+"/payload/data.bin", data)
	}
	seededA, err := a.Seed(ctx, dirA+"/payload", BlockSize)
	if err != nil {
		t.Fatalf("seed a: %v", err)
	}
	if _, err := b.Seed(ctx, dirB+"/payload", BlockSize); err != nil {
		t.Fatalf("seed b: %v", err)
	}
	if _, err := c.Seed(ctx, dirC+"/payload", BlockSize); err != nil {
		t.Fatalf("seed c: %v", err)
	}

	local := &fakeLocal{complete: true, data: data}
	auditor := New(b, rand.New(rand.NewSource(11)), nil)
	request := Request{
		Peer:        "10.0.0.1:4301",
		DatasetID:   seededA.InfoHash,
		Size:        int64(len(data)),
		PieceLength: BlockSize,
		Local:       local,
	}

	result, err := auditor.Audit(ctx, request)
	if err != nil {
		t.Fatalf("honest audit: %v", err)
	}
	if result.Outcome != Pass {
		t.Fatalf("honest outcome = %v (%v), want pass", result.Outcome, result.Err)
	}
	if got := len(a.BlockRequests()); got != 1 {
		t.Fatalf("named peer received %d requests, want 1", got)
	}
	if got := len(b.BlockRequests()); got != 0 {
		t.Fatalf("auditing client received %d requests, want 0", got)
	}
	if got := len(c.BlockRequests()); got != 0 {
		t.Fatalf("unrelated peer received %d requests, want 0", got)
	}

	a.SetBlockBehavior(swarm.FakeBlockWrongBytes)
	result, err = auditor.Audit(ctx, request)
	if err != nil {
		t.Fatalf("wrong-bytes audit: %v", err)
	}
	if result.Outcome != Fail {
		t.Fatalf("wrong-bytes outcome = %v, want fail", result.Outcome)
	}

	a.SetBlockBehavior(swarm.FakeBlockSilent)
	result, err = auditor.Audit(ctx, request)
	if err != nil {
		t.Fatalf("silent audit: %v", err)
	}
	if result.Outcome != NoAnswer {
		t.Fatalf("silent outcome = %v, want no answer", result.Outcome)
	}

	a.SetBlockBehavior(swarm.FakeBlockMissingPiece)
	result, err = auditor.Audit(ctx, request)
	if err != nil {
		t.Fatalf("missing-piece audit: %v", err)
	}
	if result.Outcome != NoAnswer {
		t.Fatalf("missing-piece outcome = %v, want no answer", result.Outcome)
	}
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
