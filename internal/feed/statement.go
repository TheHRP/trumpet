package feed

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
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
	var own, others []keys.Signature
	for _, signature := range validSignatures(statement) {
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

// StatementSigners are the keys that count as signers of a feed's key
// statements: the operator and trustee keys in force, and every other one the
// root or key history names. A key that was replaced can still sign a valid
// freeze or veto.
type StatementSigners struct {
	Operators []ed25519.PublicKey
	Trustees  []ed25519.PublicKey

	inForce []statementSlot
	others  []statementSlot // of the other keys, the last named first
}

// SignersOf returns the statement signers of the feed with this root. The keys
// in force are those of the first set, or the root's when there is none.
func SignersOf(root keys.RootStatement, sets ...keys.KeySet) StatementSigners {
	var signers StatementSigners
	slots := &signers.inForce
	add := func(to *[]ed25519.PublicKey, public ed25519.PublicKey, kinds ...keys.StatementKind) {
		if len(public) != keys.PublicKeySize || hasKey(*to, public) {
			return
		}
		*to = append(*to, public)
		for _, kind := range kinds {
			*slots = append(*slots, statementSlot{public, kind})
		}
	}
	operator := func(public ed25519.PublicKey) {
		add(&signers.Operators, public, keys.KindNewFeedKey, keys.KindVeto)
	}
	trustee := func(public ed25519.PublicKey) {
		add(&signers.Trustees, public, keys.KindNewTrustee, keys.KindNewOperatorKey, keys.KindFreeze)
	}
	named := append(slices.Clone(sets), keys.KeySet{OperatorKey: root.OperatorKey, TrusteeKeys: root.TrusteeKeys})
	addSet := func(set keys.KeySet) {
		operator(set.OperatorKey)
		for _, public := range set.TrusteeKeys {
			trustee(public)
		}
	}
	addSet(named[0])
	if len(signers.Operators) > 0 {
		slots = &signers.others
	}
	for _, set := range sets {
		for _, statement := range slices.Backward(set.KeyHistoryStatements) {
			switch statement.Kind {
			case keys.KindNewOperatorKey:
				operator(statement.Operator)
			case keys.KindNewTrustee:
				trustee(statement.Trustee)
			}
		}
	}
	for _, set := range named[1:] {
		addSet(set)
	}
	return signers
}

func hasKey(publicKeys []ed25519.PublicKey, wanted []byte) bool {
	return slices.ContainsFunc(publicKeys, func(public ed25519.PublicKey) bool { return bytes.Equal(public, wanted) })
}

// allowed reports whether public can sign a statement of kind. Nothing says
// who signs an unknown kind, so any named key can.
func (s StatementSigners) allowed(kind keys.StatementKind, public []byte) bool {
	return (kind.SignedByOperator() || !kind.Known()) && hasKey(s.Operators, public) ||
		!kind.SignedByOperator() && hasKey(s.Trustees, public)
}

// maxOtherSlots is the most lookups one feed check spends on keys that are not
// in force.
const maxOtherSlots = 8

// statementSlot is one key-statement target: a signer and a kind.
type statementSlot struct {
	signer ed25519.PublicKey
	kind   keys.StatementKind
}

// slots returns the targets one feed check looks up: every slot of the keys in
// force, and up to maxOtherSlots of the other keys, which take turns.
func (s StatementSigners) slots(turn int64) []statementSlot {
	slots := slices.Clone(s.inForce)
	for i := range min(maxOtherSlots, len(s.others)) {
		next := (turn%int64(len(s.others))*maxOtherSlots + int64(i)) % int64(len(s.others))
		slots = append(slots, s.others[next])
	}
	return slots
}

// newlyNamed returns the slots of the keys that s names and before does not.
func (s StatementSigners) newlyNamed(before StatementSigners) []statementSlot {
	id := func(slot statementSlot) string { return string(slot.signer) + string(slot.kind) }
	old := make(map[string]bool)
	for _, slot := range slices.Concat(before.inForce, before.others) {
		old[id(slot)] = true
	}
	return slices.DeleteFunc(slices.Concat(s.inForce, s.others), func(slot statementSlot) bool { return old[id(slot)] })
}

// CheckStatement is the test every key statement passes before a client stores
// it, whatever brought it: it is for the feed with this root, and a key named
// for its kind has validly signed it. It does not ask for enough signatures,
// because the rest can arrive later. The returned copy keeps one valid
// signature line of each such key, sorted by signer, so nobody else can make a
// stored statement grow.
func CheckStatement(statement keys.Statement, root [32]byte, signers StatementSigners) (keys.Statement, error) {
	if statement.StatementID() == "" {
		return keys.Statement{}, keys.ErrStatementFormat
	}
	if statement.Feed != encodeItemBase32(root[:]) {
		return keys.Statement{}, ErrStatementFeed
	}
	valid := validSignatures(statement)
	if len(valid) == 0 {
		return keys.Statement{}, keys.ErrSignatureInvalid
	}
	statement.Signatures = slices.DeleteFunc(valid, func(signature keys.Signature) bool {
		return !signers.allowed(statement.Kind, signature.Signer)
	})
	if len(statement.Signatures) == 0 {
		return keys.Statement{}, ErrUnknownSigner
	}
	return statement, nil
}

// validSignatures returns the first valid signature line of each signer, sorted
// by signer.
func validSignatures(statement keys.Statement) []keys.Signature {
	body := statement.SignedBytes()
	seen := make(map[string]bool)
	var valid []keys.Signature
	for _, signature := range statement.Signatures {
		if signature.Err != nil || seen[string(signature.Signer)] || !keys.Verify(signature.Signer, body, signature.Bytes) {
			continue
		}
		seen[string(signature.Signer)] = true
		valid = append(valid, signature)
	}
	slices.SortFunc(valid, func(a, b keys.Signature) int { return bytes.Compare(a.Signer, b.Signer) })
	return valid
}

// AcceptStatementItem runs the checks on a key-statement item from the DHT or a
// peer: the BEP 44 signature before anything else, then the salt, the file, that
// the item's own signer signed the statement, and CheckStatement. A kind this
// version does not know is accepted under a kind code it does not know.
// ErrUnknownSigner and keys.ErrStatementVersion are the two errors an honest
// client that knows more than this one can cause.
func AcceptStatementItem(item Item, root [32]byte, signers StatementSigners) (StatementItem, error) {
	if !item.Verify() {
		return StatementItem{}, ErrBadSignature
	}
	prefix := append([]byte(StatementSaltPrefix), root[:]...)
	if len(item.Salt) != StatementSaltSize || !bytes.HasPrefix(item.Salt, prefix) {
		return StatementItem{}, ErrWrongSalt
	}
	if item.Sequence < 1 {
		return StatementItem{}, fmt.Errorf("%w: sequence %d", ErrInvalidItem, item.Sequence)
	}
	file, err := ParseStatementValue(item.Value)
	if err != nil {
		return StatementItem{}, err
	}
	statement, err := keys.ParseStatement(file)
	if err != nil {
		return StatementItem{}, err
	}
	code := item.Salt[StatementSaltSize-1]
	if want, known := StatementKindCode(statement.Kind); known && want != code || !known && code <= lastKindCode {
		return StatementItem{}, fmt.Errorf("%w: a %q statement under kind code %d", ErrWrongSalt, string(statement.Kind), code)
	}
	if !statement.CheckSignatures().Contains(item.Key[:]) {
		return StatementItem{}, ErrNotSigner
	}
	if !signers.allowed(statement.Kind, item.Key[:]) {
		return StatementItem{}, ErrUnknownSigner
	}
	statement, err = CheckStatement(statement, root, signers)
	if err != nil {
		return StatementItem{}, err
	}
	item = item.Clone()
	return StatementItem{Item: item, Statement: statement, Signer: item.Key[:], Kind: statement.Kind}, nil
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
// and veto for the operator, and the other three for a trustee. A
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
			keys.KindFreeze,
			keys.KindVeto,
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
