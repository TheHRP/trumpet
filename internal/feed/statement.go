package feed

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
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
