package keys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
)

const (
	// RootStatementVersion is the only root-statement format version defined.
	RootStatementVersion = 1
	// RootTrusteeCount is the exact number of trustee keys in a root statement.
	RootTrusteeCount = 5
	// PolicyHashSize is the size of the SHA-256 hash of a content policy.
	PolicyHashSize = sha256.Size

	rootStatementMagic       = "trumpet-root"
	rootStatementVersionLine = "trumpet-root 1"
	maxClassLength           = 32
)

var (
	// ErrRootTrusteeCount means a root statement does not name exactly five
	// trustee keys.
	ErrRootTrusteeCount = errors.New("keys: root statement must name exactly five trustee keys")
	// ErrRootTrusteeKey means one trustee key is not a 32-byte public key.
	ErrRootTrusteeKey = errors.New("keys: invalid trustee key in root statement")
	// ErrRootOperatorKey means the operator key is not a 32-byte public key.
	ErrRootOperatorKey = errors.New("keys: invalid operator key in root statement")
	// ErrRootDuplicateTrustee means two trustee positions name the same key.
	ErrRootDuplicateTrustee = errors.New("keys: root statement trustee keys must all differ")
	// ErrRootOperatorMatchesTrustee means the operator key is also a trustee key.
	ErrRootOperatorMatchesTrustee = errors.New("keys: root statement operator key must differ from every trustee key")
	// ErrRootClassEmpty means the class has no characters.
	ErrRootClassEmpty = errors.New("keys: root statement class is empty")
	// ErrRootClassInvalid means the class is outside the version-1 grammar.
	ErrRootClassInvalid = errors.New("keys: root statement class must match [a-z][a-z0-9-]{0,31}")
	// ErrRootPolicyHashLength means the content-policy hash is not 32 bytes.
	ErrRootPolicyHashLength = errors.New("keys: root statement policy hash must be 32 bytes")
	// ErrRootPolicyHashEncoding means the content-policy hash is not canonical
	// lower-case, unpadded RFC 4648 base32.
	ErrRootPolicyHashEncoding = errors.New("keys: invalid policy hash encoding in root statement")
	// ErrRootFormat means the root statement does not follow the common
	// statement encoding.
	ErrRootFormat = errors.New("keys: malformed root statement")
	// ErrRootVersion means the root statement uses an unsupported format
	// version.
	ErrRootVersion = errors.New("keys: unsupported root statement format version")
	// ErrRootFieldOrder means a known field is missing, repeated or out of the
	// order fixed by the format.
	ErrRootFieldOrder = errors.New("keys: root statement fields are missing, repeated or out of order")
	// ErrRootDuplicateField means a non-trustee field name occurs more than once.
	ErrRootDuplicateField = errors.New("keys: root statement field name occurs more than once")
)

// RootStatement is a feed's unsigned root statement. Its Statement ID is the
// SHA-256 hash of the exact encoded bytes; a parsed value keeps those bytes so
// hashing never depends on a second encoding.
//
// The fields of a parsed statement are available for inspection. Bytes is the
// authority for the statement's identity, so parsing preserves unknown fields
// and a non-canonical but accepted spelling exactly as received.
type RootStatement struct {
	Version     int
	TrusteeKeys []ed25519.PublicKey
	OperatorKey ed25519.PublicKey
	Class       string
	PolicyHash  []byte

	raw []byte
}

type rootField struct {
	name  string
	value string
}

// NewRootStatement builds and validates a version-1 root statement. The
// policy hash is the raw SHA-256 of the content policy's exact bytes.
func NewRootStatement(trusteeKeys []ed25519.PublicKey, operatorKey ed25519.PublicKey, class string, policyHash []byte) (RootStatement, error) {
	if err := validateRootParts(trusteeKeys, operatorKey, class, policyHash); err != nil {
		return RootStatement{}, err
	}

	root := RootStatement{
		Version:     RootStatementVersion,
		TrusteeKeys: make([]ed25519.PublicKey, RootTrusteeCount),
		OperatorKey: clonePublicKey(operatorKey),
		Class:       class,
		PolicyHash:  append([]byte(nil), policyHash...),
	}
	for i := 0; i < RootTrusteeCount; i++ {
		root.TrusteeKeys[i] = clonePublicKey(trusteeKeys[i])
	}

	encoded, err := root.encodeFields()
	if err != nil {
		return RootStatement{}, err
	}
	root.raw = encoded
	return root, nil
}

// ValidateRootStatement checks the field values of root. It does not check
// whether its preserved original bytes, if any, still correspond to those
// fields.
func ValidateRootStatement(root RootStatement) error {
	if root.Version != RootStatementVersion {
		return fmt.Errorf("%w: version %d", ErrRootVersion, root.Version)
	}
	return validateRootParts(root.TrusteeKeys, root.OperatorKey, root.Class, root.PolicyHash)
}

func validateRootParts(trusteeKeys []ed25519.PublicKey, operatorKey ed25519.PublicKey, class string, policyHash []byte) error {
	if len(trusteeKeys) != RootTrusteeCount {
		return fmt.Errorf("%w: got %d", ErrRootTrusteeCount, len(trusteeKeys))
	}
	for i, trustee := range trusteeKeys {
		if len(trustee) != PublicKeySize {
			return fmt.Errorf("%w: trustee %d is %d bytes, want %d", ErrRootTrusteeKey, i+1, len(trustee), PublicKeySize)
		}
	}
	if len(operatorKey) != PublicKeySize {
		return fmt.Errorf("%w: got %d bytes, want %d", ErrRootOperatorKey, len(operatorKey), PublicKeySize)
	}
	for i := 0; i < RootTrusteeCount; i++ {
		for j := i + 1; j < RootTrusteeCount; j++ {
			if bytes.Equal(trusteeKeys[i], trusteeKeys[j]) {
				return fmt.Errorf("%w: trustee %d and trustee %d", ErrRootDuplicateTrustee, i+1, j+1)
			}
		}
	}
	for i, trustee := range trusteeKeys {
		if bytes.Equal(operatorKey, trustee) {
			return fmt.Errorf("%w: trustee %d", ErrRootOperatorMatchesTrustee, i+1)
		}
	}
	if err := validateClass(class); err != nil {
		return err
	}
	if len(policyHash) != PolicyHashSize {
		return fmt.Errorf("%w: got %d bytes", ErrRootPolicyHashLength, len(policyHash))
	}
	return nil
}

func validateClass(class string) error {
	if class == "" {
		return ErrRootClassEmpty
	}
	if len(class) > maxClassLength {
		return fmt.Errorf("%w: %d characters, maximum %d", ErrRootClassInvalid, len(class), maxClassLength)
	}
	if class[0] < 'a' || class[0] > 'z' {
		return fmt.Errorf("%w: first character %q is not a lower-case letter", ErrRootClassInvalid, class[0])
	}
	for i := 1; i < len(class); i++ {
		c := class[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return fmt.Errorf("%w: character %q at position %d", ErrRootClassInvalid, c, i+1)
		}
	}
	return nil
}

func clonePublicKey(public ed25519.PublicKey) ed25519.PublicKey {
	return append(ed25519.PublicKey(nil), public...)
}

// Encode returns the exact bytes of root, or nil if a literal RootStatement
// has invalid fields. A statement returned by ParseRootStatement keeps its
// original bytes, including unknown fields, so re-encoding never changes the
// root Statement ID.
func (r RootStatement) Encode() []byte {
	encoded, err := r.encode()
	if err != nil {
		return nil
	}
	return encoded
}

// Bytes returns the exact root statement bytes, or nil if a literal
// RootStatement has invalid fields.
func (r RootStatement) Bytes() []byte {
	return r.Encode()
}

func (r RootStatement) encode() ([]byte, error) {
	if len(r.raw) != 0 {
		return append([]byte(nil), r.raw...), nil
	}
	return r.encodeFields()
}

// MarshalText returns the exact root statement bytes.
func (r RootStatement) MarshalText() ([]byte, error) {
	return r.encode()
}

// MarshalBinary returns the exact root statement bytes.
func (r RootStatement) MarshalBinary() ([]byte, error) {
	return r.encode()
}

func (r RootStatement) encodeFields() ([]byte, error) {
	if err := ValidateRootStatement(r); err != nil {
		return nil, err
	}
	var text strings.Builder
	text.Grow(512)
	fmt.Fprintf(&text, "%s %d\n", rootStatementMagic, r.Version)
	for i, trustee := range r.TrusteeKeys {
		if i > 0 {
			text.WriteByte(' ')
		}
		text.WriteString("trustee=")
		text.WriteString(EncodePublicKey(trustee))
	}
	text.WriteString(" operator=")
	text.WriteString(EncodePublicKey(r.OperatorKey))
	text.WriteString(" class=")
	text.WriteString(r.Class)
	text.WriteString(" policy=")
	text.WriteString(encodeBase32(r.PolicyHash))
	text.WriteByte('\n')
	return []byte(text.String()), nil
}

// ParseRootStatement parses the exact bytes of a root statement. Unknown
// fields are allowed only after the known fields and are preserved in Bytes.
func ParseRootStatement(data []byte) (RootStatement, error) {
	if len(data) == 0 {
		return RootStatement{}, fmt.Errorf("%w: empty file", ErrRootFormat)
	}
	if data[len(data)-1] != '\n' {
		return RootStatement{}, fmt.Errorf("%w: no final LF", ErrRootFormat)
	}
	for i, b := range data {
		if b == '\n' {
			continue
		}
		if b < 0x20 || b > 0x7e {
			return RootStatement{}, fmt.Errorf("%w: byte %d is not printable ASCII", ErrRootFormat, i)
		}
	}

	lines := strings.Split(string(data), "\n")
	if len(lines) != 3 || lines[2] != "" {
		return RootStatement{}, fmt.Errorf("%w: a root statement has exactly two LF-terminated lines", ErrRootFormat)
	}
	if lines[0] != rootStatementVersionLine {
		if strings.HasPrefix(lines[0], rootStatementMagic+" ") {
			return RootStatement{}, fmt.Errorf("%w: %q", ErrRootVersion, lines[0])
		}
		return RootStatement{}, fmt.Errorf("%w: first line is %q", ErrRootFormat, lines[0])
	}
	if lines[1] == "" {
		return RootStatement{}, fmt.Errorf("%w: empty body line", ErrRootFormat)
	}

	fields, err := parseRootFields(lines[1])
	if err != nil {
		return RootStatement{}, err
	}

	trusteeFields := 0
	for _, field := range fields {
		if field.name == "trustee" {
			trusteeFields++
		}
	}
	if trusteeFields != RootTrusteeCount {
		return RootStatement{}, fmt.Errorf("%w: got %d", ErrRootTrusteeCount, trusteeFields)
	}

	knownOrder := [...]string{
		"trustee", "trustee", "trustee", "trustee", "trustee",
		"operator", "class", "policy",
	}
	if len(fields) < len(knownOrder) {
		return RootStatement{}, fmt.Errorf("%w: got %d fields, need at least %d", ErrRootFieldOrder, len(fields), len(knownOrder))
	}
	for i, want := range knownOrder {
		if fields[i].name != want {
			return RootStatement{}, fmt.Errorf("%w: field %d is %q, want %q", ErrRootFieldOrder, i+1, fields[i].name, want)
		}
	}

	root := RootStatement{
		Version:     RootStatementVersion,
		TrusteeKeys: make([]ed25519.PublicKey, RootTrusteeCount),
		Class:       fields[6].value,
		raw:         append([]byte(nil), data...),
	}
	for i := 0; i < RootTrusteeCount; i++ {
		trustee, err := ParsePublicKey(fields[i].value)
		if err != nil {
			return RootStatement{}, fmt.Errorf("%w: trustee %d: %v", ErrRootTrusteeKey, i+1, err)
		}
		root.TrusteeKeys[i] = trustee
	}
	operator, err := ParsePublicKey(fields[5].value)
	if err != nil {
		return RootStatement{}, fmt.Errorf("%w: %v", ErrRootOperatorKey, err)
	}
	root.OperatorKey = operator

	if err := validateClass(root.Class); err != nil {
		return RootStatement{}, err
	}
	if len(fields[7].value) != encodedBase32Length(PolicyHashSize) {
		return RootStatement{}, fmt.Errorf("%w: text is %d characters, want %d", ErrRootPolicyHashLength, len(fields[7].value), encodedBase32Length(PolicyHashSize))
	}
	policyHash, err := decodeBase32(fields[7].value, PolicyHashSize)
	if err != nil {
		return RootStatement{}, fmt.Errorf("%w: %v", ErrRootPolicyHashEncoding, err)
	}
	root.PolicyHash = append([]byte(nil), policyHash...)

	seen := make(map[string]bool, len(fields)-len(knownOrder))
	for _, field := range fields[len(knownOrder):] {
		switch field.name {
		case "trustee", "operator", "class", "policy":
			return RootStatement{}, fmt.Errorf("%w: %q", ErrRootDuplicateField, field.name)
		}
		if seen[field.name] {
			return RootStatement{}, fmt.Errorf("%w: %q", ErrRootDuplicateField, field.name)
		}
		seen[field.name] = true
	}

	// The known fields have been checked individually. Running the common
	// validation as well keeps construction and parsing on one rule set.
	if err := validateRootParts(root.TrusteeKeys, root.OperatorKey, root.Class, root.PolicyHash); err != nil {
		return RootStatement{}, err
	}
	return root, nil
}

func parseRootFields(body string) ([]rootField, error) {
	parts := strings.Split(body, " ")
	fields := make([]rootField, 0, len(parts))
	for i, part := range parts {
		if part == "" {
			return nil, fmt.Errorf("%w: empty field at position %d", ErrRootFormat, i+1)
		}
		name, value, ok := strings.Cut(part, "=")
		if !ok || name == "" || value == "" {
			return nil, fmt.Errorf("%w: field %d is not name=value", ErrRootFormat, i+1)
		}
		if !validRootFieldName(name) {
			return nil, fmt.Errorf("%w: invalid field name %q", ErrRootFormat, name)
		}
		if !validRootFieldValue(value) {
			return nil, fmt.Errorf("%w: invalid value for field %q", ErrRootFormat, name)
		}
		fields = append(fields, rootField{name: name, value: value})
	}
	return fields, nil
}

func validRootFieldName(name string) bool {
	if name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func validRootFieldValue(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e || value[i] == '=' {
			return false
		}
	}
	return true
}

func encodedBase32Length(size int) int {
	return base32Encoding.EncodedLen(size)
}

// RootStatementHash returns SHA-256 over the exact root statement bytes.
func RootStatementHash(rootStatement []byte) [sha256.Size]byte {
	return sha256.Sum256(rootStatement)
}

// RootStatementID returns the base32 Statement ID of the exact root statement
// bytes.
func RootStatementID(rootStatement []byte) string {
	hash := RootStatementHash(rootStatement)
	return encodeBase32(hash[:])
}

// RootHash returns SHA-256 over the root's exact preserved bytes.
func (r RootStatement) RootHash() [sha256.Size]byte {
	return RootStatementHash(r.Bytes())
}

// StatementID returns the root's base32 Statement ID.
func (r RootStatement) StatementID() string {
	return RootStatementID(r.Bytes())
}

// PolicyHashText returns the policy hash in the common lower-case, unpadded
// RFC 4648 base32 encoding.
func (r RootStatement) PolicyHashText() string {
	return encodeBase32(r.PolicyHash)
}

// String returns the root statement file text.
func (r RootStatement) String() string {
	return string(r.Bytes())
}
