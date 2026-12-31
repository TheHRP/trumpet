// Package feed builds, signs, verifies, puts and gets the feed's DHT items.
//
// A root item is the feed key hint's BEP 44 mutable item. Its value is one
// bencoded byte string holding the exact root statement file. The address's
// root hash authenticates those bytes; the item's BEP 44 signature only
// locates them. A DHT record is the feed key's BEP 44 mutable item. Its value
// is BEP 46's "ih" dictionary, which names the current index torrent, and its
// BEP 44 sequence number counts index versions under that feed key. A key
// statement item is a BEP 44 mutable item whose value is one bencoded byte
// string holding the complete statement file.
//
// A follower holds complete signed items and re-puts them without a private
// key. Only SignRecord, SignRootItem and SignStatementItem need a private key:
// a publisher calls the first two, and an offline signer the last. No function
// here starts a timer or a goroutine that outlives its call.
package feed

import (
	"errors"
	"fmt"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// RecordSaltPrefix is the domain separator of the DHT record salt.
	RecordSaltPrefix = "trumpet-record-v1\x00"
	// StatementSaltPrefix is the domain separator of key-statement salts.
	StatementSaltPrefix = "trumpet-statement-v1\x00"
	// RecordSaltSize is the length of a record salt: the prefix and the raw
	// 32-byte root Statement ID.
	RecordSaltSize = len(RecordSaltPrefix) + 32
	// StatementSaltSize is the length of a key-statement salt: the prefix, the
	// raw 32-byte root Statement ID and one kind code.
	StatementSaltSize = len(StatementSaltPrefix) + 32 + 1

	// maxSequence is BEP 44's largest sequence number.
	maxSequence = int64(1<<63 - 1)
)

var (
	// ErrWrongKey means an item's public key is not the current feed key.
	ErrWrongKey = errors.New("feed: record is not signed by the current feed key")
	// ErrWrongSalt means an item is not under the feed's record salt.
	ErrWrongSalt = errors.New("feed: record salt is not the feed's record salt")
	// ErrBadSignature means an item's BEP 44 signature does not verify.
	ErrBadSignature = errors.New("feed: record signature does not verify")
	// ErrSequenceRollback means an item is older than the record held.
	ErrSequenceRollback = errors.New("feed: record sequence number is lower than the held record")
	// ErrSequenceConflict means an item has the held record's sequence number
	// but a different value.
	ErrSequenceConflict = errors.New("feed: record has the held sequence number but a different value")
	// ErrInvalidRecordValue means a DHT record value is not BEP 46's
	// dictionary with exactly one 20-byte ih byte string.
	ErrInvalidRecordValue = errors.New("feed: malformed DHT record value")
	// ErrInvalidStatementValue means a key-statement item value is not one
	// bencoded byte string holding a statement file.
	ErrInvalidStatementValue = errors.New("feed: malformed key statement value")
	// ErrStatementKind means a statement kind has no version-1 DHT salt.
	ErrStatementKind = errors.New("feed: key statement kind has no DHT salt")
	// ErrNotSigner means the key asked to sign a key-statement item has no
	// valid signature in the statement.
	ErrNotSigner = errors.New("feed: the key has not validly signed this statement")
	// ErrStatementFeed means a key statement is for another feed.
	ErrStatementFeed = errors.New("feed: key statement is for another feed")
	// ErrUnknownSigner means a key statement is validly signed, but by no key
	// that this feed's root or key history names for its kind.
	ErrUnknownSigner = errors.New("feed: no key named for this feed has signed this key statement")
	// ErrInvalidItem means a ready-to-put item file is malformed.
	ErrInvalidItem = errors.New("feed: malformed DHT item file")
	// ErrItemVersion means a ready-to-put item file has another version.
	ErrItemVersion = errors.New("feed: unsupported DHT item file version")
	// ErrItemTarget means an item's target does not match its key and salt.
	ErrItemTarget = errors.New("feed: DHT item target does not match its key and salt")
)

// Item is a complete signed BEP 44 mutable item: everything a keyless put
// needs, and everything a follower stores. Value is the bencoded v field.
type Item struct {
	Key       [keys.PublicKeySize]byte
	Salt      []byte
	Sequence  int64
	Value     []byte
	Signature [keys.SignatureSize]byte
}

// Verify reports whether item's BEP 44 signature verifies under its own key.
func (item Item) Verify() bool {
	return keys.Verify(item.Key[:], swarm.SigningBytes(item.Salt, item.Sequence, item.Value), item.Signature[:])
}

// Clone returns a copy whose byte slices do not alias item.
func (item Item) Clone() Item {
	item.Salt = append([]byte(nil), item.Salt...)
	item.Value = append([]byte(nil), item.Value...)
	return item
}

// RecordSalt returns the 50-byte salt of the DHT record for the feed whose
// root Statement ID is root.
func RecordSalt(root [32]byte) []byte {
	salt := make([]byte, 0, RecordSaltSize)
	salt = append(salt, RecordSaltPrefix...)
	salt = append(salt, root[:]...)
	return salt
}

// lastKindCode is the highest kind code this version knows.
const lastKindCode = 0x05

// StatementKindCode returns the version-1 DHT kind code for kind.
func StatementKindCode(kind keys.StatementKind) (byte, bool) {
	switch kind {
	case keys.KindNewFeedKey:
		return 0x01, true
	case keys.KindNewTrustee:
		return 0x02, true
	case keys.KindNewOperatorKey:
		return 0x03, true
	case keys.KindFreeze:
		return 0x04, true
	case keys.KindVeto:
		return 0x05, true
	default:
		return 0, false
	}
}

// StatementSalt returns the 54-byte salt for a key-statement item of kind,
// under the feed whose root Statement ID is root.
func StatementSalt(root [32]byte, kind keys.StatementKind) ([]byte, error) {
	code, ok := StatementKindCode(kind)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrStatementKind, string(kind))
	}
	salt := make([]byte, 0, StatementSaltSize)
	salt = append(salt, StatementSaltPrefix...)
	salt = append(salt, root[:]...)
	salt = append(salt, code)
	return salt, nil
}
