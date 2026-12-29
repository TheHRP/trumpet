package feed

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const recordValueSize = 29

// Record is a verified DHT record: the complete signed item and the index
// info hash parsed from its value.
type Record struct {
	Item          Item
	IndexInfoHash [20]byte
}

// Sequence returns the record's BEP 44 sequence number, which counts index
// versions under the feed key.
func (r Record) Sequence() int64 {
	return r.Item.Sequence
}

// EncodeRecordValue returns BEP 46's d2:ih20:<info hash>e dictionary.
func EncodeRecordValue(indexInfoHash [20]byte) []byte {
	value := make([]byte, 0, recordValueSize)
	value = append(value, 'd', '2', ':', 'i', 'h', '2', '0', ':')
	value = append(value, indexInfoHash[:]...)
	value = append(value, 'e')
	return value
}

// ParseRecordValue reads the index info hash from a DHT record value.
// Unknown dictionary fields are ignored. A missing, duplicate or wrongly
// typed ih field is invalid.
func ParseRecordValue(value []byte) ([20]byte, error) {
	var infoHash [20]byte
	if len(value) < 2 || value[0] != 'd' {
		return infoHash, fmt.Errorf("%w: not a dictionary", ErrInvalidRecordValue)
	}
	found := false
	for i := 1; ; {
		if i >= len(value) {
			return infoHash, fmt.Errorf("%w: unterminated dictionary", ErrInvalidRecordValue)
		}
		if value[i] == 'e' {
			i++
			if i != len(value) {
				return infoHash, fmt.Errorf("%w: trailing bytes", ErrInvalidRecordValue)
			}
			break
		}
		key, end, err := bencodeByteString(value, i)
		if err != nil {
			return infoHash, fmt.Errorf("%w: %v", ErrInvalidRecordValue, err)
		}
		i = end
		if string(key) != "ih" {
			// Skip a field this version does not know. Its bytes stay in the
			// signed value; only its meaning is ignored.
			i, err = bencodeValueEnd(value, i, 0)
			if err != nil {
				return infoHash, fmt.Errorf("%w: %v", ErrInvalidRecordValue, err)
			}
			continue
		}
		if found {
			return infoHash, fmt.Errorf("%w: duplicate ih", ErrInvalidRecordValue)
		}
		if i >= len(value) || !isDigit(value[i]) {
			return infoHash, fmt.Errorf("%w: ih is not a byte string", ErrInvalidRecordValue)
		}
		raw, end, err := bencodeByteString(value, i)
		if err != nil {
			return infoHash, fmt.Errorf("%w: %v", ErrInvalidRecordValue, err)
		}
		if len(raw) != len(infoHash) {
			return infoHash, fmt.Errorf("%w: ih is %d bytes, want %d", ErrInvalidRecordValue, len(raw), len(infoHash))
		}
		copy(infoHash[:], raw)
		found = true
		i = end
	}
	if !found {
		return infoHash, fmt.Errorf("%w: missing ih", ErrInvalidRecordValue)
	}
	return infoHash, nil
}

// SignRecord builds and signs a DHT record for the index torrent whose v1
// info hash is indexInfoHash. sequence counts index versions under feedKey
// and starts at 1. Only a publisher calls it.
func SignRecord(root [32]byte, indexInfoHash [20]byte, sequence int64, feedKey keys.Key) (Record, error) {
	if sequence < 1 || sequence > maxSequence {
		return Record{}, fmt.Errorf("feed: record sequence %d is outside 1..%d", sequence, maxSequence)
	}
	public := feedKey.PublicKey()
	if len(public) != keys.PublicKeySize {
		return Record{}, errors.New("feed: cannot sign a record with an invalid feed key")
	}
	salt := RecordSalt(root)
	value := EncodeRecordValue(indexInfoHash)
	signature := feedKey.Sign(swarm.SigningBytes(salt, sequence, value))
	if len(signature) != keys.SignatureSize {
		return Record{}, errors.New("feed: feed key could not sign the record")
	}
	item := Item{Salt: salt, Sequence: sequence, Value: value}
	copy(item.Key[:], public)
	copy(item.Signature[:], signature)
	return ParseRecord(item)
}

// ParseRecord parses a fetched item's value into its index info hash. It does
// not decide whether the item is acceptable; AcceptRecord does that.
func ParseRecord(item Item) (Record, error) {
	infoHash, err := ParseRecordValue(item.Value)
	if err != nil {
		return Record{}, err
	}
	return Record{Item: item.Clone(), IndexInfoHash: infoHash}, nil
}

// AcceptRecord decides whether a fetched item is usable as the DHT record.
// currentFeedKey comes from the key-set resolver and held is the record
// already verified, or nil. A rejected item never replaces the held record.
//
// Each rejection reason is a distinct sentinel error:
//
//   - ErrWrongKey: the item is signed by another key.
//   - ErrWrongSalt: the item is not under this feed's record salt.
//   - ErrBadSignature: the BEP 44 signature does not verify.
//   - ErrInvalidRecordValue: the value is malformed.
//   - ErrSequenceRollback: the sequence is lower than the held record's.
//   - ErrSequenceConflict: the sequence equals the held record's but the
//     value differs.
//
// An equal sequence with an identical value is a refresh and is accepted.
func AcceptRecord(item Item, root [32]byte, currentFeedKey ed25519.PublicKey, held *Record) (Record, error) {
	if len(currentFeedKey) != keys.PublicKeySize || !bytes.Equal(item.Key[:], currentFeedKey) {
		return Record{}, ErrWrongKey
	}
	if !bytes.Equal(item.Salt, RecordSalt(root)) {
		return Record{}, ErrWrongSalt
	}
	if !item.Verify() {
		return Record{}, ErrBadSignature
	}
	record, err := ParseRecord(item)
	if err != nil {
		return Record{}, err
	}
	if held != nil {
		switch {
		case item.Sequence < held.Item.Sequence:
			return Record{}, ErrSequenceRollback
		case item.Sequence == held.Item.Sequence && !bytes.Equal(item.Value, held.Item.Value):
			return Record{}, ErrSequenceConflict
		}
	}
	return record, nil
}

// PutRecord puts a complete signed DHT record. It needs no private key: a
// follower uses it to re-put a held record exactly as received.
func PutRecord(ctx context.Context, dht swarm.DHT, item Item) error {
	if len(item.Value) > swarm.MaxValueSize {
		return swarm.ErrValueTooBig
	}
	if len(item.Salt) > swarm.MaxSaltSize {
		return swarm.ErrSaltTooBig
	}
	if !item.Verify() {
		return ErrBadSignature
	}
	if _, err := ParseRecordValue(item.Value); err != nil {
		return err
	}
	return dht.PutMutable(ctx, item.Key, item.Salt, item.Sequence, item.Value, item.Signature)
}

// GetRecord fetches the DHT record for currentFeedKey under the record salt
// derived from root. It returns found=false and a nil error when the DHT has
// no acceptable record, including when the item lapsed or fails acceptance.
// held is the record already verified, or nil. Callers that need the reason
// an item was not accepted use GetRecordDetailed.
func GetRecord(ctx context.Context, dht swarm.DHT, root [32]byte, currentFeedKey ed25519.PublicKey, held *Record) (Record, bool, error) {
	record, found, err := GetRecordDetailed(ctx, dht, root, currentFeedKey, held)
	if err != nil {
		if found {
			// An item that fails acceptance is not a usable record. Keep the
			// held record and the historical GetRecord contract.
			return Record{}, false, nil
		}
		return Record{}, false, err
	}
	return record, found, nil
}

// GetRecordDetailed is GetRecord with the acceptance failure exposed. found
// is true when the DHT returned an item, even if AcceptRecord rejected it;
// err then carries the reason, such as ErrSequenceConflict.
func GetRecordDetailed(ctx context.Context, dht swarm.DHT, root [32]byte, currentFeedKey ed25519.PublicKey, held *Record) (Record, bool, error) {
	if len(currentFeedKey) != keys.PublicKeySize {
		return Record{}, false, ErrWrongKey
	}
	var key [keys.PublicKeySize]byte
	copy(key[:], currentFeedKey)
	salt := RecordSalt(root)
	value, sequence, signature, err := dht.GetMutable(ctx, key, salt)
	if errors.Is(err, swarm.ErrNotFound) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("%w: %w", ErrDHTUnavailable, err)
	}
	item := Item{
		Key:       key,
		Salt:      salt,
		Sequence:  sequence,
		Value:     value,
		Signature: signature,
	}
	record, err := AcceptRecord(item, root, currentFeedKey, held)
	if err != nil {
		return Record{}, true, err
	}
	return record, true, nil
}
