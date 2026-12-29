package feed

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// EncodeStatementValue returns the key-statement item value: one bencoded
// byte string holding the complete statement file, including its signature
// lines. The file bytes are not re-encoded.
func EncodeStatementValue(statement []byte) []byte {
	value := make([]byte, 0, len(statement)+24)
	value = strconv.AppendInt(value, int64(len(statement)), 10)
	value = append(value, ':')
	value = append(value, statement...)
	return value
}

// ParseStatementValue extracts the complete statement file from a
// key-statement item value.
func ParseStatementValue(value []byte) ([]byte, error) {
	statement, end, err := bencodeByteString(value, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidStatementValue, err)
	}
	if end != len(value) {
		return nil, fmt.Errorf("%w: trailing bytes after the statement", ErrInvalidStatementValue)
	}
	return append([]byte(nil), statement...), nil
}

// NextStatementSequence returns the transport sequence of a signer's next
// key-statement item for one target: max(previous + 1, now). previous is the
// greatest sequence that signer has emitted for the target, or 0 for the
// first, and now is Unix seconds.
func NextStatementSequence(previous, now int64) (int64, error) {
	if previous < 0 || previous == maxSequence {
		return 0, fmt.Errorf("feed: no transport sequence follows %d", previous)
	}
	return max(previous+1, now), nil
}

// SignStatementItem builds and signs the key-statement item that puts
// statement under key. key must already be one of the statement's valid
// signers. Invalid signature lines are left out and the rest are sorted by
// signer. When the file does not fit in one item, key's own line is kept and
// then as many others as fit, in ascending key order. It opens no connection.
func SignStatementItem(statement keys.Statement, key keys.Key, sequence int64) (Item, error) {
	if sequence < 1 {
		return Item{}, fmt.Errorf("feed: transport sequence %d is outside 1..%d", sequence, maxSequence)
	}
	rootBytes, err := decodeItemBase32Size(statement.Feed, 32)
	if err != nil {
		return Item{}, fmt.Errorf("feed: statement feed: %w", err)
	}
	salt, err := StatementSalt([32]byte(rootBytes), statement.Kind)
	if err != nil {
		return Item{}, err
	}

	public := key.PublicKey()
	body := statement.SignedBytes()
	var own, others []keys.Signature
	seen := make(map[string]bool)
	for _, signature := range statement.Signatures {
		if signature.Err != nil || seen[string(signature.Signer)] || !keys.Verify(signature.Signer, body, signature.Bytes) {
			continue
		}
		seen[string(signature.Signer)] = true
		if bytes.Equal(signature.Signer, public) {
			own = append(own, signature)
		} else {
			others = append(others, signature)
		}
	}
	if len(own) == 0 {
		return Item{}, ErrNotSigner
	}
	bySigner := func(s []keys.Signature) func(i, j int) bool {
		return func(i, j int) bool { return bytes.Compare(s[i].Signer, s[j].Signer) < 0 }
	}
	sort.Slice(others, bySigner(others))

	// Count up, so a file with many signature lines costs only the few
	// encodings that fit.
	var value []byte
	for count := 0; count <= len(others); count++ {
		lines := append(append([]keys.Signature(nil), own...), others[:count]...)
		sort.Slice(lines, bySigner(lines))
		statement.Signatures = lines
		file := statement.Encode()
		if file == nil {
			return Item{}, errors.New("feed: statement cannot be encoded")
		}
		larger := EncodeStatementValue(file)
		if len(larger) > swarm.MaxValueSize {
			break
		}
		value = larger
	}
	if value == nil {
		return Item{}, swarm.ErrValueTooBig
	}
	item := Item{Salt: salt, Sequence: sequence, Value: value}
	copy(item.Key[:], public)
	copy(item.Signature[:], key.Sign(swarm.SigningBytes(salt, sequence, value)))
	return item, nil
}

// PutStatementItem puts a ready-made key-statement item. It needs no private
// key: the offline signer already signed both the statement file and the
// BEP 44 item. Verification of the statement itself stays in internal/keys.
func PutStatementItem(ctx context.Context, dht swarm.DHT, item Item) error {
	if len(item.Value) > swarm.MaxValueSize {
		return swarm.ErrValueTooBig
	}
	if len(item.Salt) > swarm.MaxSaltSize {
		return swarm.ErrSaltTooBig
	}
	if !item.Verify() {
		return ErrBadSignature
	}
	if _, err := ParseStatementValue(item.Value); err != nil {
		return err
	}
	return dht.PutMutable(ctx, item.Key, item.Salt, item.Sequence, item.Value, item.Signature)
}

// GetStatementItems fetches the key-statement items stored under signer for
// the feed whose root Statement ID is root and returns the parsed statements.
// With no kinds it queries every version-1 kind; a caller following the
// lookup plan passes the kind or kinds that signer can publish: new-feed-key
// for the operator, and new-trustee and new-operator-key for a trustee. A
// missing item is skipped. Statement authorization and key-history checks
// stay in internal/keys.
func GetStatementItems(ctx context.Context, dht swarm.DHT, root [32]byte, signer ed25519.PublicKey, kinds ...keys.StatementKind) ([]keys.Statement, error) {
	if len(signer) != keys.PublicKeySize {
		return nil, fmt.Errorf("feed: signer public key must be %d bytes, got %d", keys.PublicKeySize, len(signer))
	}
	var key [keys.PublicKeySize]byte
	copy(key[:], signer)

	if len(kinds) == 0 {
		kinds = []keys.StatementKind{
			keys.KindNewFeedKey,
			keys.KindNewTrustee,
			keys.KindNewOperatorKey,
		}
	}
	var statements []keys.Statement
	for _, kind := range kinds {
		salt, err := StatementSalt(root, kind)
		if err != nil {
			return nil, err
		}
		value, _, _, err := dht.GetMutable(ctx, key, salt)
		if errors.Is(err, swarm.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		file, err := ParseStatementValue(value)
		if err != nil {
			return nil, err
		}
		statement, err := keys.ParseStatement(file)
		if err != nil {
			return nil, err
		}
		statements = append(statements, statement)
	}
	return statements, nil
}
