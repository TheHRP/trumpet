package keys

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	// RootStatementVersion is the root-statement format for five trustees and
	// no fork.
	RootStatementVersion = 1
	// RootStatementVersion2 is the format for a fork, and for another number
	// of trustees.
	RootStatementVersion2 = 2
	// RootTrusteeCount is the exact number of trustee keys in a version-1 root
	// statement.
	RootTrusteeCount = 5
	// MinRootTrustees and MaxRootTrustees bound the trustee keys in a
	// version-2 root statement.
	MinRootTrustees = 3
	MaxRootTrustees = 9
	// PolicyHashSize is the size of the SHA-256 hash of a content policy.
	PolicyHashSize = sha256.Size

	rootStatementMagic = "trumpet-root"
	maxClassLength     = 32
)

var (
	// ErrRootTrusteeCount means a root statement does not name exactly five
	// trustee keys, or 3 to 9 in version 2.
	ErrRootTrusteeCount = errors.New("keys: root statement must name exactly five trustee keys, or 3 to 9 in version 2")
	// ErrRootAdoption means the fields that name what a fork adopts are
	// incomplete, malformed or in a version-1 root statement.
	ErrRootAdoption = errors.New("keys: a fork's root statement must name the old feed, the adopted key statements and the cutoff")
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
	// Adoption is what a fork adopts. It is the zero value for a feed that is
	// not a fork.
	Adoption Adoption

	raw []byte
}

// Adoption names the part of an old feed that a fork adopts. Every field is
// a hash in the common base32 text.
type Adoption struct {
	// Feed is the old feed's root Statement ID.
	Feed string
	// Statements is StatementSetHash of the adopted key statements.
	Statements string
	// Cutoff is the entry hash of the last adopted entry.
	Cutoff string
}

// IsFork reports whether the feed adopts another feed's log.
func (r RootStatement) IsFork() bool {
	return r.Adoption != Adoption{}
}

type rootField struct {
	name  string
	value string
}

// NewRootStatement builds and validates a version-1 root statement. The
// policy hash is the raw SHA-256 of the content policy's exact bytes.
func NewRootStatement(trusteeKeys []ed25519.PublicKey, operatorKey ed25519.PublicKey, class string, policyHash []byte) (RootStatement, error) {
	return newRootStatement(RootStatementVersion, trusteeKeys, operatorKey, class, policyHash, Adoption{})
}

// NewForkRootStatement builds and validates a fork's root statement, which is
// always version 2 and names 3 to 9 trustee keys.
func NewForkRootStatement(trusteeKeys []ed25519.PublicKey, operatorKey ed25519.PublicKey, class string, policyHash []byte, adoption Adoption) (RootStatement, error) {
	if adoption == (Adoption{}) {
		return RootStatement{}, ErrRootAdoption
	}
	return newRootStatement(RootStatementVersion2, trusteeKeys, operatorKey, class, policyHash, adoption)
}

func newRootStatement(version int, trusteeKeys []ed25519.PublicKey, operatorKey ed25519.PublicKey, class string, policyHash []byte, adoption Adoption) (RootStatement, error) {
	root := RootStatement{
		Version:     version,
		TrusteeKeys: clonePublicKeys(trusteeKeys),
		OperatorKey: clonePublicKey(operatorKey),
		Class:       class,
		PolicyHash:  append([]byte(nil), policyHash...),
		Adoption:    adoption,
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
	if err := validateTrusteeCount(root.Version, len(root.TrusteeKeys)); err != nil {
		return err
	}
	if err := validateRootParts(root.TrusteeKeys, root.OperatorKey, root.Class, root.PolicyHash); err != nil {
		return err
	}
	if !root.IsFork() {
		return nil
	}
	if root.Version != RootStatementVersion2 {
		return fmt.Errorf("%w: version %d cannot name a fork", ErrRootAdoption, root.Version)
	}
	for _, field := range []struct{ name, value string }{
		{"adopts", root.Adoption.Feed},
		{"statements", root.Adoption.Statements},
		{"cutoff", root.Adoption.Cutoff},
	} {
		if _, err := decodeBase32(field.value, sha256.Size); err != nil {
			return fmt.Errorf("%w: %s: %v", ErrRootAdoption, field.name, err)
		}
	}
	return nil
}

func validateTrusteeCount(version, count int) error {
	switch version {
	case RootStatementVersion:
		if count == RootTrusteeCount {
			return nil
		}
	case RootStatementVersion2:
		if count >= MinRootTrustees && count <= MaxRootTrustees {
			return nil
		}
	default:
		return fmt.Errorf("%w: version %d", ErrRootVersion, version)
	}
	return fmt.Errorf("%w: got %d", ErrRootTrusteeCount, count)
}

func validateRootParts(trusteeKeys []ed25519.PublicKey, operatorKey ed25519.PublicKey, class string, policyHash []byte) error {
	for i, trustee := range trusteeKeys {
		if len(trustee) != PublicKeySize {
			return fmt.Errorf("%w: trustee %d is %d bytes, want %d", ErrRootTrusteeKey, i+1, len(trustee), PublicKeySize)
		}
	}
	if len(operatorKey) != PublicKeySize {
		return fmt.Errorf("%w: got %d bytes, want %d", ErrRootOperatorKey, len(operatorKey), PublicKeySize)
	}
	for i := range trusteeKeys {
		for j := i + 1; j < len(trusteeKeys); j++ {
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
	if r.IsFork() {
		fmt.Fprintf(&text, " adopts=%s statements=%s cutoff=%s", r.Adoption.Feed, r.Adoption.Statements, r.Adoption.Cutoff)
	}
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
	version := 0
	switch lines[0] {
	case rootStatementMagic + " 1":
		version = RootStatementVersion
	case rootStatementMagic + " 2":
		version = RootStatementVersion2
	default:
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
	if err := validateTrusteeCount(version, trusteeFields); err != nil {
		return RootStatement{}, err
	}

	knownOrder := slices.Repeat([]string{"trustee"}, trusteeFields)
	knownOrder = append(knownOrder, "operator", "class", "policy")
	if len(fields) < len(knownOrder) {
		return RootStatement{}, fmt.Errorf("%w: got %d fields, need at least %d", ErrRootFieldOrder, len(fields), len(knownOrder))
	}
	for i, want := range knownOrder {
		if fields[i].name != want {
			return RootStatement{}, fmt.Errorf("%w: field %d is %q, want %q", ErrRootFieldOrder, i+1, fields[i].name, want)
		}
	}

	root := RootStatement{
		Version:     version,
		TrusteeKeys: make([]ed25519.PublicKey, trusteeFields),
		Class:       fields[trusteeFields+1].value,
		raw:         append([]byte(nil), data...),
	}
	for i := range trusteeFields {
		trustee, err := ParsePublicKey(fields[i].value)
		if err != nil {
			return RootStatement{}, fmt.Errorf("%w: trustee %d: %v", ErrRootTrusteeKey, i+1, err)
		}
		root.TrusteeKeys[i] = trustee
	}
	operator, err := ParsePublicKey(fields[trusteeFields].value)
	if err != nil {
		return RootStatement{}, fmt.Errorf("%w: %v", ErrRootOperatorKey, err)
	}
	root.OperatorKey = operator

	if err := validateClass(root.Class); err != nil {
		return RootStatement{}, err
	}
	policyText := fields[trusteeFields+2].value
	if len(policyText) != encodedBase32Length(PolicyHashSize) {
		return RootStatement{}, fmt.Errorf("%w: text is %d characters, want %d", ErrRootPolicyHashLength, len(policyText), encodedBase32Length(PolicyHashSize))
	}
	policyHash, err := decodeBase32(policyText, PolicyHashSize)
	if err != nil {
		return RootStatement{}, fmt.Errorf("%w: %v", ErrRootPolicyHashEncoding, err)
	}
	root.PolicyHash = append([]byte(nil), policyHash...)

	// The three fields of a fork come together, right after policy. In
	// version 1 the same names are unknown fields and have no meaning.
	extra := fields[len(knownOrder):]
	if version == RootStatementVersion2 {
		if len(extra) >= 3 && extra[0].name == "adopts" && extra[1].name == "statements" && extra[2].name == "cutoff" {
			root.Adoption = Adoption{Feed: extra[0].value, Statements: extra[1].value, Cutoff: extra[2].value}
			extra = extra[3:]
		}
		for _, field := range extra {
			switch field.name {
			case "adopts", "statements", "cutoff":
				return RootStatement{}, fmt.Errorf("%w: field %q is out of place", ErrRootAdoption, field.name)
			}
		}
	}

	seen := make(map[string]bool, len(extra))
	for _, field := range extra {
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
	if err := ValidateRootStatement(root); err != nil {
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

// StatementSetHash is the hash by which a fork's root statement commits to the
// adopted key statements: SHA-256 over their Statement IDs, each followed by
// LF, in order of sequence and then of the ID's text.
func StatementSetHash(statements []Statement) string {
	sorted := slices.Clone(statements)
	SortStatements(sorted)
	hash := sha256.New()
	for _, statement := range sorted {
		fmt.Fprintf(hash, "%s\n", statement.StatementID())
	}
	return encodeBase32(hash.Sum(nil))
}

// SortStatements puts key statements in order of sequence and then of
// Statement ID.
func SortStatements(statements []Statement) {
	slices.SortFunc(statements, func(a, b Statement) int {
		return cmp.Or(cmp.Compare(a.Sequence, b.Sequence), strings.Compare(a.StatementID(), b.StatementID()))
	})
}
