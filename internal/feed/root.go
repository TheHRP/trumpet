package feed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// RootSaltPrefix is the domain separator of the root-item salt.
	RootSaltPrefix = "trumpet-root-v1\x00"
	// RootSaltSize is the length of a root-item salt: the prefix and the raw
	// 32-byte root Statement ID.
	RootSaltSize = len(RootSaltPrefix) + keys.RootHashSize
	// MaxRootStatementSize is the largest root file that fits in a BEP 44
	// value: 1000 bytes including the bencoded byte-string prefix.
	MaxRootStatementSize = 996
	// RootItemSequence is the transport sequence of a root item. A feed has
	// exactly one root, so the item's value never changes.
	RootItemSequence = int64(1)
)

var (
	// ErrInvalidRootValue means a root-item value is not one bencoded byte
	// string holding a root statement of at most MaxRootStatementSize bytes.
	ErrInvalidRootValue = errors.New("feed: malformed root statement value")
	// ErrRootItemKey means a root item is not under the feed key hint from
	// the address.
	ErrRootItemKey = errors.New("feed: root item key is not the feed key hint")
	// ErrRootItemSalt means a root item is not under the feed's root salt.
	ErrRootItemSalt = errors.New("feed: root item salt is not the feed's root salt")
	// ErrRootMismatch means an item found under the address's root target is
	// not the root statement the address commits to. This is a possible attack,
	// not a missing item: callers must not retry with relaxed checks.
	ErrRootMismatch = errors.New("root statement found in the DHT does not match the feed address; possible attack")
)

// RootSalt returns the 48-byte salt of the root item for the feed whose root
// Statement ID is root.
func RootSalt(root [keys.RootHashSize]byte) []byte {
	salt := make([]byte, 0, RootSaltSize)
	salt = append(salt, RootSaltPrefix...)
	salt = append(salt, root[:]...)
	return salt
}

// EncodeRootValue returns the root-item value: one bencoded byte string
// holding the complete root statement file. The file bytes are not
// re-encoded.
func EncodeRootValue(rootStatement []byte) ([]byte, error) {
	if len(rootStatement) == 0 || len(rootStatement) > MaxRootStatementSize {
		return nil, fmt.Errorf("%w: root statement is %d bytes, want 1..%d", ErrInvalidRootValue, len(rootStatement), MaxRootStatementSize)
	}
	value := make([]byte, 0, len(rootStatement)+4)
	value = strconv.AppendInt(value, int64(len(rootStatement)), 10)
	value = append(value, ':')
	value = append(value, rootStatement...)
	return value, nil
}

// ParseRootValue extracts the complete root statement file from a root-item
// value.
func ParseRootValue(value []byte) ([]byte, error) {
	rootStatement, end, err := bencodeByteString(value, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRootValue, err)
	}
	if end != len(value) {
		return nil, fmt.Errorf("%w: trailing bytes after the root statement", ErrInvalidRootValue)
	}
	if len(rootStatement) == 0 || len(rootStatement) > MaxRootStatementSize {
		return nil, fmt.Errorf("%w: root statement is %d bytes, want 1..%d", ErrInvalidRootValue, len(rootStatement), MaxRootStatementSize)
	}
	return append([]byte(nil), rootStatement...), nil
}

// SignRootItem builds the complete root item for address. hintKey must be the
// private half of the feed key hint in address. The root statement must hash
// to the address. The item is public and can be re-put without a private key;
// the BEP 44 signature is only a transport check, and the root hash is what
// authenticates the root.
func SignRootItem(address keys.FeedAddress, root keys.RootStatement, hintKey keys.Key) (Item, error) {
	rootStatement := root.Bytes()
	if len(rootStatement) == 0 {
		return Item{}, fmt.Errorf("feed: root statement is invalid")
	}
	if !keys.VerifyRootStatement(address, rootStatement) {
		return Item{}, ErrRootMismatch
	}
	public := hintKey.PublicKey()
	if len(public) != keys.PublicKeySize || !bytes.Equal(public, address.FeedKeyHint) {
		return Item{}, ErrRootItemKey
	}
	value, err := EncodeRootValue(rootStatement)
	if err != nil {
		return Item{}, err
	}
	salt := RootSalt(address.RootHash)
	signature := hintKey.Sign(swarm.SigningBytes(salt, RootItemSequence, value))
	if len(signature) != keys.SignatureSize {
		return Item{}, fmt.Errorf("feed: feed key hint could not sign the root item")
	}
	item := Item{Salt: salt, Sequence: RootItemSequence, Value: value}
	copy(item.Key[:], public)
	copy(item.Signature[:], signature)
	return item, nil
}

// VerifyRootItem checks a fetched root item against address and returns the
// root statement. The hint key, root salt, BEP 44 signature and the root's
// exact bytes must all match. A valid item carrying another root is not
// accepted: it is ErrRootMismatch, a possible attack.
func VerifyRootItem(item Item, address keys.FeedAddress) (keys.RootStatement, error) {
	if !bytes.Equal(item.Key[:], address.FeedKeyHint) {
		return keys.RootStatement{}, ErrRootItemKey
	}
	if !bytes.Equal(item.Salt, RootSalt(address.RootHash)) {
		return keys.RootStatement{}, ErrRootItemSalt
	}
	if !item.Verify() {
		return keys.RootStatement{}, ErrBadSignature
	}
	rootStatement, err := ParseRootValue(item.Value)
	if err != nil {
		return keys.RootStatement{}, fmt.Errorf("%w: %v", ErrRootMismatch, err)
	}
	if !keys.VerifyRootStatement(address, rootStatement) {
		return keys.RootStatement{}, ErrRootMismatch
	}
	root, err := keys.ParseRootStatement(rootStatement)
	if err != nil {
		return keys.RootStatement{}, fmt.Errorf("%w: %v", ErrRootMismatch, err)
	}
	return root, nil
}

// PutRootItem puts a complete signed root item. It needs no private key: the
// signature is already on the item, so a follower can re-put it exactly as
// received.
func PutRootItem(ctx context.Context, dht swarm.DHT, item Item) error {
	if len(item.Value) > swarm.MaxValueSize {
		return swarm.ErrValueTooBig
	}
	if len(item.Salt) > swarm.MaxSaltSize {
		return swarm.ErrSaltTooBig
	}
	if !item.Verify() {
		return ErrBadSignature
	}
	if _, err := ParseRootValue(item.Value); err != nil {
		return err
	}
	return dht.PutMutable(ctx, item.Key, item.Salt, item.Sequence, item.Value, item.Signature)
}

// GetRootItem fetches the root item under the feed key hint and root salt
// from address. It returns found=false and a nil error when the DHT has no
// item. It does not decide whether the item or the root is the one the
// address commits to; VerifyRootItem does that.
func GetRootItem(ctx context.Context, dht swarm.DHT, address keys.FeedAddress) (Item, bool, error) {
	if len(address.FeedKeyHint) != keys.PublicKeySize {
		return Item{}, false, ErrRootItemKey
	}
	var key [keys.PublicKeySize]byte
	copy(key[:], address.FeedKeyHint)
	salt := RootSalt(address.RootHash)
	value, sequence, signature, err := dht.GetMutable(ctx, key, salt)
	if errors.Is(err, swarm.ErrNotFound) {
		return Item{}, false, nil
	}
	if err != nil {
		return Item{}, false, err
	}
	return Item{
		Key:       key,
		Salt:      salt,
		Sequence:  sequence,
		Value:     value,
		Signature: signature,
	}, true, nil
}
