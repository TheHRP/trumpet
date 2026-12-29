// Package audit runs one block audit against one peer.
//
// A holder picks one random 16 KiB block of a dataset, reads the same block
// from its own complete, verified copy, and asks one named peer for it. The
// answer is pass, fail, no answer, or local copy unusable. An audit keeps no
// state between calls: the caller supplies the local copy, the random source,
// the clock, and the block used for this peer last time.
//
// The package also holds the ledger of those results, which is the only source
// of a verified-holder count, and the schedule that says what to audit next.
// Both are plain data and pure functions: the caller runs the audits and saves
// the ledger.
package audit

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"time"
)

// BlockSize is the normal audit block: 16 KiB. The final block of a dataset
// may be shorter.
const BlockSize int64 = 16 << 10

var (
	// ErrLocalIncomplete means the local copy is not complete and verified.
	// The audit refuses rather than guessing.
	ErrLocalIncomplete = errors.New("audit: local copy is incomplete or not verified")
	// ErrLocalCopyUnusable means a local read or self-check failed, so a
	// mismatch cannot be blamed on the peer.
	ErrLocalCopyUnusable = errors.New("audit: local copy is unusable")
	// ErrInvalidDataset means the dataset size or piece length is not usable.
	ErrInvalidDataset = errors.New("audit: invalid dataset size or piece length")
	// ErrInvalidPreviousBlock means the previous block does not name a block
	// position in this dataset.
	ErrInvalidPreviousBlock = errors.New("audit: previous block is not in this dataset")
	// ErrNoAlternativeBlock means the dataset has one block and the peer was
	// asked for it last time, so no different block exists.
	ErrNoAlternativeBlock = errors.New("audit: no different block is available for this peer")
)

// Outcome is the result of one audit.
type Outcome int

const (
	// Unknown is the zero outcome, used when no audit ran.
	Unknown Outcome = iota
	// Pass means the peer returned exactly the local bytes.
	Pass
	// Fail means the peer returned different bytes.
	Fail
	// NoAnswer covers timeout, refusal, disconnect, wrong info hash, an
	// incomplete piece set, and any other protocol failure.
	NoAnswer
	// LocalCopyUnusable means the local copy failed a read or self-check, so
	// a difference is not evidence against the peer.
	LocalCopyUnusable
)

func (o Outcome) String() string {
	switch o {
	case Pass:
		return "pass"
	case Fail:
		return "fail"
	case NoAnswer:
		return "no answer"
	case LocalCopyUnusable:
		return "local copy unusable"
	default:
		return "unknown"
	}
}

// Block is one block position in a dataset: a piece index, a byte offset in
// that piece, and an exact length. A dataset's last block may be shorter than
// BlockSize.
type Block struct {
	Piece  int
	Begin  int
	Length int
}

// Result is one audit outcome. Peer is the address that was asked,
// DatasetID is the raw 20-byte info hash, Block is the block that was asked,
// and Time is when the outcome was reached. Err carries the underlying
// transport or local error for no-answer and local-copy-unusable outcomes.
type Result struct {
	Outcome   Outcome
	Peer      string
	DatasetID [20]byte
	Block     Block
	Time      time.Time
	Err       error
}

// BlockRequester is the one swarm operation an audit needs.
type BlockRequester interface {
	RequestBlock(ctx context.Context, infoHash [20]byte, peer string, index, begin, length int) ([]byte, error)
}

// LocalCopy is the auditor's own copy of one dataset.
type LocalCopy interface {
	// Complete reports whether every piece is present and passed the last
	// self-check. An audit refuses when this is false.
	Complete() bool
	// ReadBlock returns exactly length bytes at piece/begin. A short read is
	// an error.
	ReadBlock(piece, begin, length int) ([]byte, error)
	// CheckBlock re-reads the piece holding the block and verifies it against
	// the verified torrent metadata. It is called only when the peer's bytes
	// differ, so local damage is not blamed on the peer.
	CheckBlock(piece, begin, length int) error
}

// Auditor runs audits with injected dependencies. It holds no per-peer or
// per-dataset state, so the same Auditor may be reused for every audit.
type Auditor struct {
	Blocks BlockRequester
	Random io.Reader
	Now    func() time.Time
}

// New returns an Auditor. A nil random source uses crypto/rand.Reader and a
// nil clock uses time.Now. Production must keep the cryptographic random
// source: the audited peer must not be able to predict the block. Fixed
// random sources are for tests.
func New(blocks BlockRequester, random io.Reader, now func() time.Time) *Auditor {
	if random == nil {
		random = cryptorand.Reader
	}
	if now == nil {
		now = time.Now
	}
	return &Auditor{Blocks: blocks, Random: random, Now: now}
}

// Request describes one audit. Size is the dataset's exact stored-torrent
// byte count and PieceLength its piece size (4 MiB for a dataset). Previous
// is the block this peer was asked for last time; it must not be chosen
// again. The caller keeps that one-block history because this package keeps
// no state.
type Request struct {
	Peer          string
	DatasetID     [20]byte
	Size          int64
	PieceLength   int64
	Local         LocalCopy
	PreviousBlock *Block
}

// Audit runs one audit. It makes one request, never retries, and records
// nothing. A local copy that is not complete and verified is refused with
// ErrLocalIncomplete. A local read or self-check failure returns a result
// with outcome LocalCopyUnusable instead of blaming the peer.
func (a *Auditor) Audit(ctx context.Context, req Request) (Result, error) {
	result := Result{
		Peer:      req.Peer,
		DatasetID: req.DatasetID,
		Time:      a.now(),
	}
	if req.Local == nil || !req.Local.Complete() {
		return result, ErrLocalIncomplete
	}
	block, err := ChooseBlock(a.random(), req.Size, req.PieceLength, req.PreviousBlock)
	if err != nil {
		return result, err
	}
	result.Block = block

	local, err := req.Local.ReadBlock(block.Piece, block.Begin, block.Length)
	if err != nil {
		return a.finish(req, block, LocalCopyUnusable, localUnusable(err)), nil
	}
	if len(local) != block.Length {
		return a.finish(req, block, LocalCopyUnusable,
			fmt.Errorf("%w: local block has %d bytes, want %d", ErrLocalCopyUnusable, len(local), block.Length)), nil
	}
	if a.Blocks == nil {
		return result, errors.New("audit: no block requester")
	}

	peer, err := a.Blocks.RequestBlock(ctx, req.DatasetID, req.Peer, block.Piece, block.Begin, block.Length)
	if err != nil {
		return a.finish(req, block, NoAnswer, err), nil
	}
	if len(peer) != block.Length {
		// A piece message for the requested position with the wrong length
		// is wrong data, not a missing answer.
		return a.finish(req, block, Fail, fmt.Errorf("peer returned %d bytes, want %d", len(peer), block.Length)), nil
	}
	if bytes.Equal(peer, local) {
		return a.finish(req, block, Pass, nil), nil
	}

	// The peer's bytes differ. Before blaming the peer, prove the local
	// bytes are still the verified bytes: re-read them and run the caller's
	// piece self-check. Local damage produces LocalCopyUnusable, not Fail.
	again, readErr := req.Local.ReadBlock(block.Piece, block.Begin, block.Length)
	if readErr != nil {
		return a.finish(req, block, LocalCopyUnusable, localUnusable(readErr)), nil
	}
	if len(again) != block.Length || !bytes.Equal(again, local) {
		return a.finish(req, block, LocalCopyUnusable,
			fmt.Errorf("%w: local block changed during the audit", ErrLocalCopyUnusable)), nil
	}
	if err := req.Local.CheckBlock(block.Piece, block.Begin, block.Length); err != nil {
		return a.finish(req, block, LocalCopyUnusable, localUnusable(err)), nil
	}
	return a.finish(req, block, Fail, nil), nil
}

func localUnusable(err error) error {
	return fmt.Errorf("%w: %w", ErrLocalCopyUnusable, err)
}

func (a *Auditor) finish(req Request, block Block, outcome Outcome, err error) Result {
	return Result{
		Outcome:   outcome,
		Peer:      req.Peer,
		DatasetID: req.DatasetID,
		Block:     block,
		Time:      a.now(),
		Err:       err,
	}
}

func (a *Auditor) random() io.Reader {
	if a.Random == nil {
		return cryptorand.Reader
	}
	return a.Random
}

func (a *Auditor) now() time.Time {
	if a.Now == nil {
		return time.Now()
	}
	return a.Now()
}

// BlockCount returns how many audit block positions a dataset has. Every
// piece contributes ceil(piece length / 16 KiB) positions, so a short tail is
// always included.
func BlockCount(size, pieceLength int64) (int64, error) {
	if size <= 0 || pieceLength <= 0 {
		return 0, ErrInvalidDataset
	}
	wholePieces := size / pieceLength
	tail := size % pieceLength
	perWholePiece := (pieceLength + BlockSize - 1) / BlockSize
	count := wholePieces * perWholePiece
	if tail > 0 {
		count += (tail + BlockSize - 1) / BlockSize
	}
	if count <= 0 {
		return 0, ErrInvalidDataset
	}
	return count, nil
}

// ChooseBlock picks one block position uniformly. If previous is non-nil, its
// position is excluded, so the same peer is never asked for the same block
// twice in a row. If the dataset has only that one position, it returns
// ErrNoAlternativeBlock rather than repeating it.
func ChooseBlock(random io.Reader, size, pieceLength int64, previous *Block) (Block, error) {
	count, err := BlockCount(size, pieceLength)
	if err != nil {
		return Block{}, err
	}
	if previous == nil {
		ordinal, err := randomIndex(random, count)
		if err != nil {
			return Block{}, err
		}
		return blockAt(ordinal, size, pieceLength), nil
	}

	previousOrdinal, ok := blockOrdinal(*previous, size, pieceLength)
	if !ok {
		return Block{}, ErrInvalidPreviousBlock
	}
	if count == 1 {
		return Block{}, ErrNoAlternativeBlock
	}
	ordinal, err := randomIndex(random, count-1)
	if err != nil {
		return Block{}, err
	}
	if ordinal >= previousOrdinal {
		ordinal++
	}
	return blockAt(ordinal, size, pieceLength), nil
}

// randomIndex returns a uniform integer in [0, n). It uses crypto/rand's
// rejection sampling even when the injected source is deterministic, so the
// result has no modulo bias.
func randomIndex(random io.Reader, n int64) (int64, error) {
	if n <= 0 {
		return 0, ErrInvalidDataset
	}
	if random == nil {
		random = cryptorand.Reader
	}
	value, err := cryptorand.Int(random, big.NewInt(n))
	if err != nil {
		return 0, fmt.Errorf("audit: random block choice: %w", err)
	}
	return value.Int64(), nil
}

func blockAt(ordinal, size, pieceLength int64) Block {
	wholePieces := size / pieceLength
	perWholePiece := (pieceLength + BlockSize - 1) / BlockSize
	fullPositions := wholePieces * perWholePiece
	if ordinal < fullPositions {
		piece := ordinal / perWholePiece
		begin := (ordinal % perWholePiece) * BlockSize
		return Block{
			Piece:  int(piece),
			Begin:  int(begin),
			Length: int(min(BlockSize, pieceLength-begin)),
		}
	}
	tail := size - wholePieces*pieceLength
	begin := (ordinal - fullPositions) * BlockSize
	return Block{
		Piece:  int(wholePieces),
		Begin:  int(begin),
		Length: int(min(BlockSize, tail-begin)),
	}
}

func blockOrdinal(block Block, size, pieceLength int64) (int64, bool) {
	if block.Piece < 0 || block.Begin < 0 || block.Length <= 0 || block.Begin%int(BlockSize) != 0 {
		return 0, false
	}
	wholePieces := size / pieceLength
	tail := size % pieceLength
	perWholePiece := (pieceLength + BlockSize - 1) / BlockSize
	if int64(block.Piece) < wholePieces {
		begin := int64(block.Begin)
		if begin >= pieceLength {
			return 0, false
		}
		want := min(BlockSize, pieceLength-begin)
		if int64(block.Length) != want {
			return 0, false
		}
		return int64(block.Piece)*perWholePiece + begin/BlockSize, true
	}
	if tail == 0 || int64(block.Piece) != wholePieces {
		return 0, false
	}
	begin := int64(block.Begin)
	if begin >= tail {
		return 0, false
	}
	want := min(BlockSize, tail-begin)
	if int64(block.Length) != want {
		return 0, false
	}
	return wholePieces*perWholePiece + begin/BlockSize, true
}
