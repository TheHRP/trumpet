package index

import (
	"errors"
	"fmt"
)

// ErrBrokenChain marks an entry whose previous hash does not continue the
// chain.
var ErrBrokenChain = errors.New("index: broken entry chain")

// ChainError reports the first entry whose previous field does not equal the
// hash of the entry before it. Position is the entry number starting at 1;
// Index is the same position zero-based.
type ChainError struct {
	Position        int
	Index           int
	Expected        string
	Actual          string
	Err             error
	Segment         int
	SegmentPosition int
}

func (e *ChainError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("index: entry %d: %v", e.Position, e.Err)
	}
	return fmt.Sprintf("index: entry %d: previous hash is %q, want %q", e.Position, e.Actual, e.Expected)
}

func (e *ChainError) Unwrap() error { return e.Err }

// Is reports a bare chain mismatch as ErrBrokenChain without changing the
// historical Unwrap behaviour.
func (e *ChainError) Is(target error) bool {
	return e.Err == nil && target == ErrBrokenChain
}

// CheckChain confirms that each entry's previous hash is the hash of the
// entry before it, starting from startingHash. The first entry's previous
// must equal startingHash, which is the root Statement ID for the first
// entry of a log. The first break is returned; an empty list succeeds.
func CheckChain(entries []Entry, startingHash string) error {
	previous := startingHash
	for i, entry := range entries {
		if entry.Previous != previous {
			return &ChainError{
				Position: i + 1,
				Index:    i,
				Expected: previous,
				Actual:   entry.Previous,
			}
		}
		hash := entry.Hash()
		if hash == "" {
			return &ChainError{
				Position: i + 1,
				Index:    i,
				Expected: previous,
				Actual:   entry.Previous,
				Err:      ErrEntryFormat,
			}
		}
		previous = hash
	}
	return nil
}

// VerifyChain is an alias for CheckChain.
func VerifyChain(entries []Entry, startingHash string) error {
	return CheckChain(entries, startingHash)
}

// ChainCheck is an alias for CheckChain.
func ChainCheck(entries []Entry, startingHash string) error {
	return CheckChain(entries, startingHash)
}

// VerifyEntryChain is an alias for CheckChain.
func VerifyEntryChain(entries []Entry, startingHash string) error {
	return CheckChain(entries, startingHash)
}

// FirstChainBreak returns the 1-based position of the first chain break, or
// 0 when the list chains from startingHash.
func FirstChainBreak(entries []Entry, startingHash string) int {
	err := CheckChain(entries, startingHash)
	if err == nil {
		return 0
	}
	if chainErr, ok := err.(*ChainError); ok {
		return chainErr.Position
	}
	return 1
}

// As lets a caller inspect a chain failure as a segment-local error. The
// segment and position are zero when CheckChain ran on a bare entry slice.
func (e *ChainError) As(target any) bool {
	switch wanted := target.(type) {
	case **SegmentError:
		*wanted = &SegmentError{
			Segment:         e.Segment,
			Position:        e.Position,
			Index:           e.Index,
			SegmentPosition: e.SegmentPosition,
			Err:             e.Err,
		}
		return true
	default:
		return false
	}
}
