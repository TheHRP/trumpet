package keys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"sort"
	"strconv"
	"strings"
)

const (
	// StatementVersion is the only key-statement format version defined.
	StatementVersion = 1

	statementMagic       = "trumpet-statement"
	statementVersionLine = "trumpet-statement 1"

	// TrusteeThresholdDelayed is the authorization level of a statement
	// signed by three current trustee keys.
	TrusteeThresholdDelayed = "3 trustees"
	// TrusteeThresholdImmediate is the authorization level of a statement
	// signed by four or more current trustee keys.
	TrusteeThresholdImmediate = "4 or more trustees"
)

var (
	// ErrStatementFormat means a key statement does not follow the common
	// statement encoding.
	ErrStatementFormat = errors.New("keys: malformed key statement")
	// ErrStatementVersion means the statement uses an unsupported format
	// version.
	ErrStatementVersion = errors.New("keys: unsupported key statement format version")
	// ErrStatementFieldOrder means a common or kind-specific field is missing,
	// repeated or out of the order fixed by the format.
	ErrStatementFieldOrder = errors.New("keys: key statement fields are missing, repeated or out of order")
	// ErrStatementDuplicateField means a field name occurs more than once.
	ErrStatementDuplicateField = errors.New("keys: key statement field name occurs more than once")
	// ErrStatementSequence means the key-history sequence is not a decimal
	// integer from 1 through 18446744073709551615 with no leading zero.
	ErrStatementSequence = errors.New("keys: invalid key statement sequence")
	// ErrStatementFeed means the feed field is not a canonical root Statement
	// ID.
	ErrStatementFeed = errors.New("keys: invalid feed root Statement ID in key statement")
	// ErrStatementPrevious means the previous field is not a canonical
	// Statement ID.
	ErrStatementPrevious = errors.New("keys: invalid previous Statement ID in key statement")
	// ErrStatementKind means the kind field is outside the field-value grammar.
	ErrStatementKind = errors.New("keys: invalid key statement kind")
	// ErrStatementActivation means a new-operator-key statement does not say
	// activation=delayed or activation=immediate.
	ErrStatementActivation = errors.New("keys: invalid activation in new-operator-key statement")
	// ErrStatementAfter means a new-feed-key statement's after field is not a
	// canonical entry hash.
	ErrStatementAfter = errors.New("keys: invalid after entry hash in key statement")
	// ErrStatementSignature means a signature line is malformed.
	ErrStatementSignature = errors.New("keys: invalid signature line in key statement")
	// ErrUnknownStatementKind means the statement kind has no version-1
	// meaning. Parsing such a statement is allowed; acting on it is not.
	ErrUnknownStatementKind = errors.New("keys: unknown key statement kind")
	// ErrStatementFeedMismatch means the statement names another feed's root
	// Statement ID.
	ErrStatementFeedMismatch = errors.New("keys: key statement is for another feed")
	// ErrUnauthorized means the statement does not have the signatures its
	// kind requires.
	ErrUnauthorized = errors.New("keys: key statement is not authorised")
	// ErrSignatureInvalid means one signature does not verify over the
	// statement body. It is reported per signature and is not fatal to the
	// other signatures on the statement.
	ErrSignatureInvalid = errors.New("keys: signature does not verify")
)

// StatementKind is the kind field of a key statement. Only the five
// version-1 kinds have a meaning; an unknown kind is preserved, reported and
// never acted on.
type StatementKind string

const (
	// KindNewFeedKey names a new feed key. It needs the operator key.
	KindNewFeedKey StatementKind = "new-feed-key"
	// KindNewTrustee replaces one trustee key. It needs three trustee keys.
	KindNewTrustee StatementKind = "new-trustee"
	// KindNewOperatorKey names a new operator key. Three trustee keys give the
	// delayed form; four or more give the immediate form.
	KindNewOperatorKey StatementKind = "new-operator-key"
	// KindFreeze freezes the feed key, the operator key or both from a cutoff
	// entry on. It needs a majority of the trustee keys.
	KindFreeze StatementKind = "freeze"
	// KindVeto cancels the delayed statement its previous field names. It
	// needs one operator key.
	KindVeto StatementKind = "veto"
)

// Side reports whether k is a side statement. A side statement carries the
// sequence after the statement its previous field names, but takes no place in
// the chain: several may hang from one statement, and the next chain statement
// ignores them.
func (k StatementKind) Side() bool {
	return k == KindFreeze || k == KindVeto
}

// SignedByOperator reports whether k is authorised by an operator key rather
// than by trustee keys.
func (k StatementKind) SignedByOperator() bool {
	return k == KindNewFeedKey || k == KindVeto
}

// Majority returns how many of a feed's trustees sign a freeze.
func Majority(trustees int) int {
	return trustees/2 + 1
}

// String returns the exact kind value used in the statement body.
func (k StatementKind) String() string {
	return string(k)
}

// Known reports whether k is one of the version-1 kinds.
func (k StatementKind) Known() bool {
	switch k {
	case KindNewFeedKey, KindNewTrustee, KindNewOperatorKey, KindFreeze, KindVeto:
		return true
	default:
		return false
	}
}

// IsKnown is an alias for Known.
func (k StatementKind) IsKnown() bool {
	return k.Known()
}

// Name returns the TERMINOLOGY.md words for k, or "unknown kind" for a kind
// this version does not define.
func (k StatementKind) Name() string {
	switch k {
	case KindNewFeedKey:
		return "new feed key"
	case KindNewTrustee:
		return "new trustee"
	case KindNewOperatorKey:
		return "new operator key"
	case KindFreeze:
		return "freeze"
	case KindVeto:
		return "veto"
	default:
		return "unknown kind"
	}
}

// Activation is the declared form of a new-operator-key statement.
type Activation string

const (
	// ActivationDelayed declares the 30-day succession form.
	ActivationDelayed Activation = "delayed"
	// ActivationImmediate declares the at-once replacement form.
	ActivationImmediate Activation = "immediate"
)

func (a Activation) valid() bool {
	return a == ActivationDelayed || a == ActivationImmediate
}

// StatementField is one name=value field in a statement body. Fields that
// this version does not define are kept in Statement.ExtraFields and remain
// part of the signed bytes.
type StatementField struct {
	Name  string
	Value string
}

// Signature is one signature line: the signer's public key and its Ed25519
// signature over the exact statement body.
type Signature struct {
	Signer ed25519.PublicKey
	Bytes  []byte
	// Err is non-nil when a parsed signature line's signer or signature text
	// is not canonical base32. The line is still preserved so the file
	// round-trips, and CheckSignatures reports it as invalid.
	Err error

	rawLine string
}

// PublicKey returns a copy of the signer's public key.
func (s Signature) PublicKey() ed25519.PublicKey {
	return append(ed25519.PublicKey(nil), s.Signer...)
}

// StatementSignature is an alias for Signature.
type StatementSignature = Signature

// Statement is a key statement: a signed body and zero or more signature
// lines. The body is the exact signed bytes, including any fields this
// version does not know, so parsing and re-encoding never change a
// Statement ID.
//
// Feed is the root Statement ID in the statement's feed field. That ID is the
// feed's identity, so a statement belongs to a feed address when this value
// equals the address's root Statement ID; a reissued feed key hint does not
// change the feed.
//
// The fields of a parsed statement are for inspection. Bytes is authoritative:
// changing an exported field after parsing does not change the preserved body.
type Statement struct {
	Version  int
	Feed     string
	Sequence uint64
	Previous string
	Kind     StatementKind

	// Kind-specific fields. Only the fields for Kind have a meaning. A freeze
	// names FeedKey, Operator or both, each with its cutoff: the last entry
	// that key may have signed.
	FeedKey       ed25519.PublicKey
	After         string
	Trustee       ed25519.PublicKey
	Replaces      ed25519.PublicKey
	Operator      ed25519.PublicKey
	Activation    Activation
	FeedAfter     string
	OperatorAfter string

	// ExtraFields holds fields this version does not define for Kind, in their
	// original order. They are ignored for authorization and preserved for
	// signing and encoding.
	ExtraFields []StatementField
	Signatures  []Signature

	rawBody []byte
}

// KeyStatement is an alias for Statement.
type KeyStatement = Statement

// InvalidSignature reports one signature that did not verify. The statement's
// other signatures remain usable.
type InvalidSignature struct {
	Signer ed25519.PublicKey
	Err    error
}

// SignatureCheck is the result of checking every signature line. Valid is the
// set of distinct public keys with at least one valid signature. Invalid holds
// each signature that failed; a duplicate signer with one valid signature is
// still in Valid once.
type SignatureCheck struct {
	Valid   []ed25519.PublicKey
	Invalid []InvalidSignature
}

// Signers returns the distinct public keys whose signatures verify.
func (c SignatureCheck) Signers() []ed25519.PublicKey {
	return c.Valid
}

// ValidSigners returns the distinct public keys whose signatures verify.
func (c SignatureCheck) ValidSigners() []ed25519.PublicKey {
	return c.Valid
}

// Contains reports whether public is one of the distinct valid signers.
func (c SignatureCheck) Contains(public ed25519.PublicKey) bool {
	for _, signer := range c.Valid {
		if bytes.Equal(signer, public) {
			return true
		}
	}
	return false
}

// Authorization is the result of checking a statement against the keys in
// force. For a new-operator-key statement, Threshold is "3 trustees" or
// "4 or more trustees" when authorized. Reason is empty when Authorized is
// true.
type Authorization struct {
	Kind              StatementKind
	Authorized        bool
	TrusteeSignatures int
	TrusteeCount      int
	RequiredTrustees  int
	Threshold         string
	ValidSigners      []ed25519.PublicKey
	Reason            string
}

// OK reports whether the statement is validly authorised.
func (a Authorization) OK() bool {
	return a.Authorized
}

// Valid reports whether the statement is validly authorised.
func (a Authorization) Valid() bool {
	return a.Authorized
}

// AuthorizationResult is an alias for Authorization.
type AuthorizationResult = Authorization

// AuthorizationError explains why a statement is not authorised. Its message
// names the kind and what was missing.
type AuthorizationError struct {
	Kind   StatementKind
	Reason string
	Err    error
}

func (e *AuthorizationError) Error() string {
	return e.Reason
}

// Unwrap lets callers test ErrUnauthorized, ErrUnknownStatementKind or
// ErrStatementFeedMismatch with errors.Is.
func (e *AuthorizationError) Unwrap() error {
	return e.Err
}

// NewStatement builds the common part of a version-1 key statement. The
// caller sets the kind-specific fields and then calls Encode or AddSignature.
func NewStatement(kind StatementKind, feed string, sequence uint64, previous string) (Statement, error) {
	statement := Statement{
		Version:  StatementVersion,
		Feed:     feed,
		Sequence: sequence,
		Previous: previous,
		Kind:     kind,
	}
	if err := validateStatementCommon(statement); err != nil {
		return Statement{}, err
	}
	return statement, nil
}

// NewKeyStatement is an alias for NewStatement.
func NewKeyStatement(kind StatementKind, feed string, sequence uint64, previous string) (Statement, error) {
	return NewStatement(kind, feed, sequence, previous)
}

// NewFeedKeyStatement builds an unsigned new-feed-key statement. The optional
// after argument is the entry-hash anchor defined by TOOT-25; sequence 1 has
// no anchor.
func NewFeedKeyStatement(feed string, sequence uint64, previous string, feedKey ed25519.PublicKey, after ...string) (Statement, error) {
	if len(after) > 1 {
		return Statement{}, errors.New("keys: NewFeedKeyStatement accepts at most one after anchor")
	}
	statement, err := NewStatement(KindNewFeedKey, feed, sequence, previous)
	if err != nil {
		return Statement{}, err
	}
	statement.FeedKey = append(ed25519.PublicKey(nil), feedKey...)
	if len(after) == 1 {
		statement.After = after[0]
	}
	if err := validateStatementKindFields(statement); err != nil {
		return Statement{}, err
	}
	return statement, nil
}

// NewTrusteeStatement builds an unsigned new-trustee statement.
func NewTrusteeStatement(feed string, sequence uint64, previous string, trustee, replaces ed25519.PublicKey) (Statement, error) {
	statement, err := NewStatement(KindNewTrustee, feed, sequence, previous)
	if err != nil {
		return Statement{}, err
	}
	statement.Trustee = append(ed25519.PublicKey(nil), trustee...)
	statement.Replaces = append(ed25519.PublicKey(nil), replaces...)
	if err := validateStatementKindFields(statement); err != nil {
		return Statement{}, err
	}
	return statement, nil
}

// NewOperatorKeyStatement builds an unsigned new-operator-key statement.
func NewOperatorKeyStatement(feed string, sequence uint64, previous string, operator ed25519.PublicKey, activation Activation) (Statement, error) {
	statement, err := NewStatement(KindNewOperatorKey, feed, sequence, previous)
	if err != nil {
		return Statement{}, err
	}
	statement.Operator = append(ed25519.PublicKey(nil), operator...)
	statement.Activation = activation
	if err := validateStatementKindFields(statement); err != nil {
		return Statement{}, err
	}
	return statement, nil
}

// NewFreezeStatement builds an unsigned freeze that hangs from previous, the
// last key statement its signers trust, whose sequence is sequence - 1. Either
// key, with its cutoff, may be left out, but not both.
func NewFreezeStatement(feed string, sequence uint64, previous string, feedKey ed25519.PublicKey, feedAfter string, operator ed25519.PublicKey, operatorAfter string) (Statement, error) {
	statement, err := NewStatement(KindFreeze, feed, sequence, previous)
	if err != nil {
		return Statement{}, err
	}
	statement.FeedKey = clonePublicKey(feedKey)
	statement.FeedAfter = feedAfter
	statement.Operator = clonePublicKey(operator)
	statement.OperatorAfter = operatorAfter
	if err := validateStatementKindFields(statement); err != nil {
		return Statement{}, err
	}
	return statement, nil
}

// NewVetoStatement builds an unsigned veto of the statement given.
func NewVetoStatement(vetoed Statement) (Statement, error) {
	if vetoed.Sequence == math.MaxUint64 {
		return Statement{}, fmt.Errorf("%w: no sequence follows %d", ErrStatementSequence, vetoed.Sequence)
	}
	return NewStatement(KindVeto, vetoed.Feed, vetoed.Sequence+1, vetoed.StatementID())
}

// SignedBytes returns the exact statement body: the version line, the body
// line and the LF ending it. Signatures cover these bytes directly. The
// returned slice is a copy.
func (s Statement) SignedBytes() []byte {
	body, err := s.bodyBytes()
	if err != nil {
		return nil
	}
	return body
}

// Body returns the exact signed statement body. It is an alias for
// SignedBytes.
func (s Statement) Body() []byte {
	return s.SignedBytes()
}

// BodyBytes returns the exact signed statement body. It is an alias for
// SignedBytes.
func (s Statement) BodyBytes() []byte {
	return s.SignedBytes()
}

// FormatVersion returns the statement's format version.
func (s Statement) FormatVersion() int {
	return effectiveStatementVersion(s.Version)
}

// KindName returns the TERMINOLOGY.md words for the kind, or "unknown kind".
func (s Statement) KindName() string {
	return s.Kind.Name()
}

// StatementID returns the base32 Statement ID of the exact signed body.
// Signature lines are not included, so adding a signature does not change it.
func (s Statement) StatementID() string {
	body := s.SignedBytes()
	if body == nil {
		return ""
	}
	return StatementID(body)
}

// KeyStatementID returns the base32 Statement ID of the exact signed body.
func (s Statement) KeyStatementID() string {
	return s.StatementID()
}

// StatementID returns the base32 SHA-256 Statement ID of a statement body.
func StatementID(statementBody []byte) string {
	hash := sha256.Sum256(statementBody)
	return encodeBase32(hash[:])
}

// KeyStatementID returns the base32 SHA-256 Statement ID of a statement body.
func KeyStatementID(statementBody []byte) string {
	return StatementID(statementBody)
}

// Encode returns the complete statement file, including signature lines, or
// nil if the statement is invalid. A parsed statement keeps its exact body
// bytes and signature order.
func (s Statement) Encode() []byte {
	encoded, err := s.encode()
	if err != nil {
		return nil
	}
	return encoded
}

// Bytes returns the complete statement file, including signature lines.
func (s Statement) Bytes() []byte {
	return s.Encode()
}

// String returns the complete statement file as text.
func (s Statement) String() string {
	return string(s.Encode())
}

// MarshalText returns the complete statement file.
func (s Statement) MarshalText() ([]byte, error) {
	return s.encode()
}

// MarshalBinary returns the complete statement file.
func (s Statement) MarshalBinary() ([]byte, error) {
	return s.encode()
}

// AddSignature returns a copy of s with key's signature appended over the
// exact signed body. Adding the same signer twice changes nothing. An invalid
// key or an invalid statement also changes nothing; use AddSignatureChecked
// when an error is needed.
func (s Statement) AddSignature(key Key) Statement {
	signed, _ := s.AddSignatureChecked(key)
	return signed
}

// AddSignatureChecked returns a copy of s with key's signature appended. It
// reports an invalid key or an unencodable statement. If the signer is
// already present it returns s unchanged.
func (s Statement) AddSignatureChecked(key Key) (Statement, error) {
	if len(key.private) != ed25519.PrivateKeySize {
		return s, errors.New("keys: cannot sign with an invalid key")
	}
	public := key.PublicKey()
	for _, signature := range s.Signatures {
		if bytes.Equal(signature.Signer, public) {
			return s, nil
		}
	}
	body := s.SignedBytes()
	if body == nil {
		return s, ErrStatementFormat
	}

	signed := s
	signed.Signatures = append([]Signature(nil), s.Signatures...)
	signed.Signatures = append(signed.Signatures, Signature{
		Signer: public,
		Bytes:  key.Sign(body),
	})
	return signed, nil
}

// AddSignature returns a copy of statement with key's signature appended.
func AddSignature(statement Statement, key Key) Statement {
	return statement.AddSignature(key)
}

// CheckSignatures verifies every signature line over the exact signed body.
// Invalid signatures are dropped from Valid and reported in Invalid; one bad
// co-signature does not hide the valid signatures beside it.
func (s Statement) CheckSignatures() SignatureCheck {
	body := s.SignedBytes()
	check := SignatureCheck{}
	seen := make(map[string]bool, len(s.Signatures))
	for _, signature := range s.Signatures {
		if signature.Err != nil {
			check.Invalid = append(check.Invalid, InvalidSignature{
				Signer: append(ed25519.PublicKey(nil), signature.Signer...),
				Err:    signature.Err,
			})
			continue
		}
		if len(signature.Signer) != PublicKeySize {
			check.Invalid = append(check.Invalid, InvalidSignature{
				Signer: append(ed25519.PublicKey(nil), signature.Signer...),
				Err:    ErrStatementSignature,
			})
			continue
		}
		if len(signature.Bytes) != SignatureSize {
			check.Invalid = append(check.Invalid, InvalidSignature{
				Signer: append(ed25519.PublicKey(nil), signature.Signer...),
				Err:    ErrStatementSignature,
			})
			continue
		}
		if body != nil && Verify(signature.Signer, body, signature.Bytes) {
			id := string(signature.Signer)
			if !seen[id] {
				seen[id] = true
				check.Valid = append(check.Valid, append(ed25519.PublicKey(nil), signature.Signer...))
			}
			continue
		}
		check.Invalid = append(check.Invalid, InvalidSignature{
			Signer: append(ed25519.PublicKey(nil), signature.Signer...),
			Err:    ErrSignatureInvalid,
		})
	}
	// A set has no signature order. Sorting makes the same signer set compare
	// equal whichever order the signatures arrived in.
	sort.Slice(check.Valid, func(i, j int) bool {
		return bytes.Compare(check.Valid[i], check.Valid[j]) < 0
	})
	return check
}

// VerifySignatures is an alias for CheckSignatures.
func (s Statement) VerifySignatures() SignatureCheck {
	return s.CheckSignatures()
}

// Verify is an alias for CheckSignatures.
func (s Statement) Verify() SignatureCheck {
	return s.CheckSignatures()
}

// ValidSigners returns the distinct public keys whose signatures verify.
func (s Statement) ValidSigners() []ed25519.PublicKey {
	return s.CheckSignatures().Valid
}

// CountTrustees returns how many distinct current trustee keys validly signed
// the statement. A valid signer outside currentTrustees counts for nothing,
// and a trustee that signed more than once counts once.
func (s Statement) CountTrustees(currentTrustees []ed25519.PublicKey) int {
	trustees := make(map[string]bool, len(currentTrustees))
	for _, trustee := range currentTrustees {
		if len(trustee) == PublicKeySize {
			trustees[string(trustee)] = true
		}
	}
	count := 0
	for _, signer := range s.CheckSignatures().Valid {
		if trustees[string(signer)] {
			count++
		}
	}
	return count
}

// TrusteeSignatureCount is an alias for CountTrustees.
func (s Statement) TrusteeSignatureCount(currentTrustees []ed25519.PublicKey) int {
	return s.CountTrustees(currentTrustees)
}

// ValidTrustees returns the distinct current trustee keys that validly signed.
func (s Statement) ValidTrustees(currentTrustees []ed25519.PublicKey) []ed25519.PublicKey {
	trustees := make(map[string]bool, len(currentTrustees))
	for _, trustee := range currentTrustees {
		if len(trustee) == PublicKeySize {
			trustees[string(trustee)] = true
		}
	}
	var valid []ed25519.PublicKey
	for _, signer := range s.CheckSignatures().Valid {
		if trustees[string(signer)] {
			valid = append(valid, append(ed25519.PublicKey(nil), signer...))
		}
	}
	return valid
}

// Authorize checks the statement against the operator key and trustee set in
// force. It returns an AuthorizationError naming the kind and what was
// missing when the statement is not authorised.
//
// This function does not decide which keys are current and does not apply the
// statement; TOOT-24 and TOOT-71 do that.
func (s Statement) Authorize(currentOperator ed25519.PublicKey, currentTrustees []ed25519.PublicKey) (Authorization, error) {
	check := s.CheckSignatures()
	authorization := Authorization{
		Kind:         s.Kind,
		ValidSigners: append([]ed25519.PublicKey(nil), check.Valid...),
	}
	// A fork names 3 to 9 trustees, so neither level is a constant.
	n := len(currentTrustees)
	majority, fourFifths := n/2+1, (4*n+4)/5

	switch s.Kind {
	case KindNewFeedKey, KindVeto:
		authorization.RequiredTrustees = 0
		if containsPublicKey(check.Valid, currentOperator) {
			authorization.Authorized = true
			return authorization, nil
		}
		authorization.Reason = s.Kind.Name() + ": operator signature required"
		return authorization, &AuthorizationError{
			Kind:   s.Kind,
			Reason: authorization.Reason,
			Err:    ErrUnauthorized,
		}

	case KindNewTrustee:
		count := s.countTrusteesInCheck(check, currentTrustees)
		authorization.TrusteeSignatures = count
		authorization.TrusteeCount = count
		authorization.RequiredTrustees = majority
		if count >= majority {
			authorization.Authorized = true
			return authorization, nil
		}
		authorization.Reason = fmt.Sprintf("new trustee: %d trustee signatures, need %d", count, majority)
		return authorization, &AuthorizationError{
			Kind:   s.Kind,
			Reason: authorization.Reason,
			Err:    ErrUnauthorized,
		}

	case KindNewOperatorKey:
		count := s.countTrusteesInCheck(check, currentTrustees)
		authorization.TrusteeSignatures = count
		authorization.TrusteeCount = count
		switch {
		case count >= fourFifths:
			authorization.Authorized = true
			authorization.RequiredTrustees = fourFifths
			authorization.Threshold = TrusteeThresholdImmediate
			return authorization, nil
		case count >= majority:
			authorization.Authorized = true
			authorization.RequiredTrustees = majority
			authorization.Threshold = TrusteeThresholdDelayed
			return authorization, nil
		default:
			authorization.RequiredTrustees = majority
			authorization.Reason = fmt.Sprintf("new operator key: %d trustee signatures, need %d", count, majority)
			return authorization, &AuthorizationError{
				Kind:   s.Kind,
				Reason: authorization.Reason,
				Err:    ErrUnauthorized,
			}
		}

	case KindFreeze:
		count := s.countTrusteesInCheck(check, currentTrustees)
		authorization.TrusteeSignatures = count
		authorization.TrusteeCount = count
		authorization.RequiredTrustees = Majority(len(currentTrustees))
		if count >= authorization.RequiredTrustees {
			authorization.Authorized = true
			return authorization, nil
		}
		authorization.Reason = fmt.Sprintf("freeze: %d trustee signatures, need %d", count, authorization.RequiredTrustees)
		return authorization, &AuthorizationError{
			Kind:   s.Kind,
			Reason: authorization.Reason,
			Err:    ErrUnauthorized,
		}

	default:
		authorization.Reason = fmt.Sprintf("unknown kind %q", string(s.Kind))
		return authorization, &AuthorizationError{
			Kind:   s.Kind,
			Reason: authorization.Reason,
			Err:    ErrUnknownStatementKind,
		}
	}
}

func (s Statement) countTrusteesInCheck(check SignatureCheck, currentTrustees []ed25519.PublicKey) int {
	trustees := make(map[string]bool, len(currentTrustees))
	for _, trustee := range currentTrustees {
		if len(trustee) == PublicKeySize {
			trustees[string(trustee)] = true
		}
	}
	count := 0
	for _, signer := range check.Valid {
		if trustees[string(signer)] {
			count++
		}
	}
	return count
}

func containsPublicKey(publicKeys []ed25519.PublicKey, wanted ed25519.PublicKey) bool {
	if len(wanted) != PublicKeySize {
		return false
	}
	for _, public := range publicKeys {
		if bytes.Equal(public, wanted) {
			return true
		}
	}
	return false
}

// BelongsToFeed reports whether the statement's feed field is the root
// Statement ID carried by address. The feed key hint is deliberately ignored:
// two addresses with the same root hash name the same feed.
func (s Statement) BelongsToFeed(address FeedAddress) bool {
	if _, err := decodeBase32(s.Feed, sha256.Size); err != nil {
		return false
	}
	return s.Feed == address.RootStatementID()
}

// IsForFeed is an alias for BelongsToFeed.
func (s Statement) IsForFeed(address FeedAddress) bool {
	return s.BelongsToFeed(address)
}

// VerifyFeed is an alias for VerifyFeedAddress.
func (s Statement) VerifyFeed(address FeedAddress) error {
	return s.VerifyFeedAddress(address)
}

// VerifyFeedAddress rejects a statement that names another feed.
func (s Statement) VerifyFeedAddress(address FeedAddress) error {
	if !s.BelongsToFeed(address) {
		return fmt.Errorf("%w: statement feed %s, address root %s", ErrStatementFeedMismatch, s.Feed, address.RootStatementID())
	}
	return nil
}

// AuthorizeForFeed first rejects a statement for another feed, then checks
// its authorization against the keys in force.
func (s Statement) AuthorizeForFeed(address FeedAddress, currentOperator ed25519.PublicKey, currentTrustees []ed25519.PublicKey) (Authorization, error) {
	if err := s.VerifyFeedAddress(address); err != nil {
		reason := fmt.Sprintf("%s: statement is for another feed address", s.Kind.Name())
		authorization := Authorization{Kind: s.Kind, Reason: reason}
		return authorization, &AuthorizationError{
			Kind:   s.Kind,
			Reason: reason,
			Err:    ErrStatementFeedMismatch,
		}
	}
	return s.Authorize(currentOperator, currentTrustees)
}

// AuthorizeStatement is the package form of Statement.AuthorizeForFeed.
func AuthorizeStatement(statement Statement, address FeedAddress, currentOperator ed25519.PublicKey, currentTrustees []ed25519.PublicKey) (Authorization, error) {
	return statement.AuthorizeForFeed(address, currentOperator, currentTrustees)
}

// CheckSignatures is the package form of Statement.CheckSignatures.
func CheckSignatures(statement Statement) SignatureCheck {
	return statement.CheckSignatures()
}

// VerifySignatures is the package form of Statement.CheckSignatures.
func VerifySignatures(statement Statement) SignatureCheck {
	return statement.CheckSignatures()
}

// CountTrustees is the package form of Statement.CountTrustees.
func CountTrustees(statement Statement, currentTrustees []ed25519.PublicKey) int {
	return statement.CountTrustees(currentTrustees)
}

// ParseStatement parses a complete key-statement file. Unknown fields and
// unknown kinds are accepted and preserved. Invalid signatures are not a
// parse error: CheckSignatures reports them while the valid co-signatures
// remain usable.
func ParseStatement(data []byte) (Statement, error) {
	if len(data) == 0 {
		return Statement{}, fmt.Errorf("%w: empty file", ErrStatementFormat)
	}
	if data[len(data)-1] != '\n' {
		return Statement{}, fmt.Errorf("%w: no final LF", ErrStatementFormat)
	}
	for i, b := range data {
		if b == '\n' {
			continue
		}
		if b < 0x20 || b > 0x7e {
			return Statement{}, fmt.Errorf("%w: byte %d is not printable ASCII", ErrStatementFormat, i)
		}
	}

	lines := strings.Split(string(data), "\n")
	if len(lines) < 3 || lines[len(lines)-1] != "" {
		return Statement{}, fmt.Errorf("%w: expected a version line, a body line and a final LF", ErrStatementFormat)
	}
	for i, line := range lines[1 : len(lines)-1] {
		if line == "" {
			return Statement{}, fmt.Errorf("%w: blank line %d", ErrStatementFormat, i+2)
		}
	}
	if lines[0] != statementVersionLine {
		if strings.HasPrefix(lines[0], statementMagic+" ") {
			return Statement{}, fmt.Errorf("%w: %q", ErrStatementVersion, lines[0])
		}
		return Statement{}, fmt.Errorf("%w: first line is %q", ErrStatementFormat, lines[0])
	}

	fields, err := parseStatementFields(lines[1])
	if err != nil {
		return Statement{}, err
	}
	if len(fields) < 4 {
		return Statement{}, fmt.Errorf("%w: got %d fields, need at least 4", ErrStatementFieldOrder, len(fields))
	}
	for i, want := range [...]string{"feed", "sequence", "previous", "kind"} {
		if fields[i].Name != want {
			return Statement{}, fmt.Errorf("%w: field %d is %q, want %q", ErrStatementFieldOrder, i+1, fields[i].Name, want)
		}
	}

	feed, err := parseStatementIDField(fields[0].Value)
	if err != nil {
		return Statement{}, fmt.Errorf("%w: %v", ErrStatementFeed, err)
	}
	sequence, err := parseStatementSequence(fields[1].Value)
	if err != nil {
		return Statement{}, err
	}
	previous, err := parseStatementIDField(fields[2].Value)
	if err != nil {
		return Statement{}, fmt.Errorf("%w: %v", ErrStatementPrevious, err)
	}
	kind := StatementKind(fields[3].Value)
	if !validStatementFieldName(string(kind)) {
		return Statement{}, fmt.Errorf("%w: %q", ErrStatementKind, fields[3].Value)
	}

	statement := Statement{
		Version:  StatementVersion,
		Feed:     feed,
		Sequence: sequence,
		Previous: previous,
		Kind:     kind,
		rawBody:  []byte(strings.Join(lines[:2], "\n") + "\n"),
	}

	knownCount, err := statement.parseKindFields(fields[4:])
	if err != nil {
		return Statement{}, err
	}
	extraStart := 4 + knownCount
	seen := make(map[string]bool, len(fields))
	for _, field := range fields[:extraStart] {
		seen[field.Name] = true
	}
	for _, field := range fields[extraStart:] {
		if seen[field.Name] {
			return Statement{}, fmt.Errorf("%w: %q", ErrStatementDuplicateField, field.Name)
		}
		seen[field.Name] = true
		statement.ExtraFields = append(statement.ExtraFields, field)
	}

	for _, line := range lines[2 : len(lines)-1] {
		signature, err := parseSignatureLine(line)
		if err != nil {
			return Statement{}, err
		}
		statement.Signatures = append(statement.Signatures, signature)
	}
	return statement, nil
}

// ParseKeyStatement is an alias for ParseStatement.
func ParseKeyStatement(data []byte) (Statement, error) {
	return ParseStatement(data)
}

func parseStatementFields(body string) ([]StatementField, error) {
	if body == "" {
		return nil, fmt.Errorf("%w: empty body line", ErrStatementFormat)
	}
	parts := strings.Split(body, " ")
	fields := make([]StatementField, 0, len(parts))
	for i, part := range parts {
		if part == "" {
			return nil, fmt.Errorf("%w: empty field at position %d", ErrStatementFormat, i+1)
		}
		name, value, ok := strings.Cut(part, "=")
		if !ok || name == "" || value == "" {
			return nil, fmt.Errorf("%w: field %d is not name=value", ErrStatementFormat, i+1)
		}
		if !validStatementFieldName(name) {
			return nil, fmt.Errorf("%w: invalid field name %q", ErrStatementFormat, name)
		}
		if !validStatementFieldValue(value) {
			return nil, fmt.Errorf("%w: invalid value for field %q", ErrStatementFormat, name)
		}
		fields = append(fields, StatementField{Name: name, Value: value})
	}
	return fields, nil
}

func validStatementFieldName(name string) bool {
	if name == "" || name[0] < 'a' || name[0] > 'z' {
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

func validStatementFieldValue(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e || value[i] == '=' {
			return false
		}
	}
	return true
}

func parseStatementIDField(text string) (string, error) {
	if _, err := decodeBase32(text, sha256.Size); err != nil {
		return "", err
	}
	return text, nil
}

func parseStatementSequence(text string) (uint64, error) {
	if text == "" || (len(text) > 1 && text[0] == '0') {
		return 0, fmt.Errorf("%w: %q", ErrStatementSequence, text)
	}
	sequence, err := strconv.ParseUint(text, 10, 64)
	if err != nil || sequence == 0 || strconv.FormatUint(sequence, 10) != text {
		return 0, fmt.Errorf("%w: %q", ErrStatementSequence, text)
	}
	return sequence, nil
}

func (s *Statement) parseKindFields(fields []StatementField) (int, error) {
	switch s.Kind {
	case KindNewFeedKey:
		if len(fields) < 1 || fields[0].Name != "feed-key" {
			return 0, fmt.Errorf("%w: new-feed-key needs feed-key", ErrStatementFieldOrder)
		}
		feedKey, err := ParsePublicKey(fields[0].Value)
		if err != nil {
			return 0, fmt.Errorf("%w: new-feed-key feed-key: %v", ErrStatementFieldOrder, err)
		}
		s.FeedKey = feedKey
		if len(fields) >= 2 && fields[1].Name == "after" {
			after, err := parseStatementIDField(fields[1].Value)
			if err != nil {
				return 0, fmt.Errorf("%w: %v", ErrStatementAfter, err)
			}
			if s.Sequence == 1 {
				return 0, fmt.Errorf("%w: sequence 1 must not have an after anchor", ErrStatementFieldOrder)
			}
			s.After = after
			return 2, nil
		}
		for _, field := range fields[1:] {
			if field.Name == "after" {
				return 0, fmt.Errorf("%w: new-feed-key after must follow feed-key", ErrStatementFieldOrder)
			}
		}
		return 1, nil

	case KindNewTrustee:
		if len(fields) < 2 || fields[0].Name != "trustee" || fields[1].Name != "replaces" {
			return 0, fmt.Errorf("%w: new-trustee needs trustee and replaces", ErrStatementFieldOrder)
		}
		trustee, err := ParsePublicKey(fields[0].Value)
		if err != nil {
			return 0, fmt.Errorf("%w: new-trustee trustee: %v", ErrStatementFieldOrder, err)
		}
		replaces, err := ParsePublicKey(fields[1].Value)
		if err != nil {
			return 0, fmt.Errorf("%w: new-trustee replaces: %v", ErrStatementFieldOrder, err)
		}
		s.Trustee = trustee
		s.Replaces = replaces
		return 2, nil

	case KindNewOperatorKey:
		if len(fields) < 2 || fields[0].Name != "operator" || fields[1].Name != "activation" {
			return 0, fmt.Errorf("%w: new-operator-key needs operator and activation", ErrStatementFieldOrder)
		}
		operator, err := ParsePublicKey(fields[0].Value)
		if err != nil {
			return 0, fmt.Errorf("%w: new-operator-key operator: %v", ErrStatementFieldOrder, err)
		}
		activation := Activation(fields[1].Value)
		if !activation.valid() {
			return 0, fmt.Errorf("%w: %q", ErrStatementActivation, fields[1].Value)
		}
		s.Operator = operator
		s.Activation = activation
		return 2, nil

	case KindFreeze:
		count := 0
		pair := func(keyName, afterName string) (ed25519.PublicKey, string, error) {
			if len(fields) < count+2 || fields[count].Name != keyName || fields[count+1].Name != afterName {
				return nil, "", nil
			}
			public, err := ParsePublicKey(fields[count].Value)
			if err != nil {
				return nil, "", fmt.Errorf("%w: freeze %s: %v", ErrStatementFieldOrder, keyName, err)
			}
			after, err := parseStatementIDField(fields[count+1].Value)
			if err != nil {
				return nil, "", fmt.Errorf("%w: freeze %s: %v", ErrStatementAfter, afterName, err)
			}
			count += 2
			return public, after, nil
		}
		var err error
		if s.FeedKey, s.FeedAfter, err = pair("feed-key", "feed-after"); err != nil {
			return 0, err
		}
		if s.Operator, s.OperatorAfter, err = pair("operator", "operator-after"); err != nil {
			return 0, err
		}
		if count == 0 {
			return 0, fmt.Errorf("%w: freeze needs feed-key and feed-after, or operator and operator-after", ErrStatementFieldOrder)
		}
		for _, field := range fields[count:] {
			if freezeFields[field.Name] {
				return 0, fmt.Errorf("%w: freeze %s", ErrStatementFieldOrder, field.Name)
			}
		}
		return count, nil

	default:
		// A veto has no kind-specific fields, and an unknown kind has none this
		// version knows. Everything after the common fields is unknown and
		// stays signed.
		return 0, nil
	}
}

func parseSignatureLine(line string) (Signature, error) {
	parts := strings.Split(line, " ")
	if len(parts) != 3 || parts[0] != "signature" || parts[1] == "" || parts[2] == "" {
		return Signature{}, fmt.Errorf("%w: %q", ErrStatementSignature, line)
	}
	if len(parts[1]) != encodedBase32Length(PublicKeySize) {
		return Signature{}, fmt.Errorf("%w: signer is %d characters, want %d", ErrStatementSignature, len(parts[1]), encodedBase32Length(PublicKeySize))
	}
	if len(parts[2]) != encodedBase32Length(SignatureSize) {
		return Signature{}, fmt.Errorf("%w: signature is %d characters, want %d", ErrStatementSignature, len(parts[2]), encodedBase32Length(SignatureSize))
	}
	// Keep the exact line so a signature with bad encoding still
	// round-trips. It is an invalid signature, not a reason to lose the
	// statement's valid co-signatures.
	signature := Signature{rawLine: line}
	signer, err := ParsePublicKey(parts[1])
	if err != nil {
		signature.Err = fmt.Errorf("%w: signer: %v", ErrStatementSignature, err)
		return signature, nil
	}
	signature.Signer = signer
	decoded, err := decodeBase32(parts[2], SignatureSize)
	if err != nil {
		signature.Err = fmt.Errorf("%w: %v", ErrStatementSignature, err)
		return signature, nil
	}
	signature.Bytes = append([]byte(nil), decoded...)
	return signature, nil
}

func (s Statement) encode() ([]byte, error) {
	if len(s.rawBody) == 0 {
		if err := validateStatement(s); err != nil {
			return nil, err
		}
	}
	body, err := s.bodyBytes()
	if err != nil {
		return nil, err
	}
	var file bytes.Buffer
	file.Grow(len(body) + len(s.Signatures)*120)
	file.Write(body)
	for _, signature := range s.Signatures {
		if signature.rawLine != "" {
			file.WriteString(signature.rawLine)
			file.WriteByte('\n')
			continue
		}
		if signature.Err != nil {
			return nil, signature.Err
		}
		if len(signature.Signer) != PublicKeySize || len(signature.Bytes) != SignatureSize {
			return nil, ErrStatementSignature
		}
		file.WriteString("signature ")
		file.WriteString(EncodePublicKey(signature.Signer))
		file.WriteByte(' ')
		file.WriteString(encodeBase32(signature.Bytes))
		file.WriteByte('\n')
	}
	return file.Bytes(), nil
}

func (s Statement) bodyBytes() ([]byte, error) {
	if len(s.rawBody) != 0 {
		return append([]byte(nil), s.rawBody...), nil
	}
	if err := validateStatement(s); err != nil {
		return nil, err
	}

	var body strings.Builder
	body.Grow(256)
	fmt.Fprintf(&body, "%s %d\n", statementMagic, effectiveStatementVersion(s.Version))
	body.WriteString("feed=")
	body.WriteString(s.Feed)
	body.WriteString(" sequence=")
	body.WriteString(strconv.FormatUint(s.Sequence, 10))
	body.WriteString(" previous=")
	body.WriteString(s.Previous)
	body.WriteString(" kind=")
	body.WriteString(string(s.Kind))
	switch s.Kind {
	case KindNewFeedKey:
		body.WriteString(" feed-key=")
		body.WriteString(EncodePublicKey(s.FeedKey))
		if s.After != "" {
			body.WriteString(" after=")
			body.WriteString(s.After)
		}
	case KindNewTrustee:
		body.WriteString(" trustee=")
		body.WriteString(EncodePublicKey(s.Trustee))
		body.WriteString(" replaces=")
		body.WriteString(EncodePublicKey(s.Replaces))
	case KindNewOperatorKey:
		body.WriteString(" operator=")
		body.WriteString(EncodePublicKey(s.Operator))
		body.WriteString(" activation=")
		body.WriteString(string(s.Activation))
	case KindFreeze:
		if len(s.FeedKey) != 0 {
			fmt.Fprintf(&body, " feed-key=%s feed-after=%s", EncodePublicKey(s.FeedKey), s.FeedAfter)
		}
		if len(s.Operator) != 0 {
			fmt.Fprintf(&body, " operator=%s operator-after=%s", EncodePublicKey(s.Operator), s.OperatorAfter)
		}
	}
	for _, field := range s.ExtraFields {
		body.WriteByte(' ')
		body.WriteString(field.Name)
		body.WriteByte('=')
		body.WriteString(field.Value)
	}
	body.WriteByte('\n')
	return []byte(body.String()), nil
}

func effectiveStatementVersion(version int) int {
	if version == 0 {
		return StatementVersion
	}
	return version
}

func validateStatement(statement Statement) error {
	if err := validateStatementCommon(statement); err != nil {
		return err
	}
	if err := validateStatementKindFields(statement); err != nil {
		return err
	}
	return validateStatementExtraFields(statement)
}

func validateStatementCommon(statement Statement) error {
	if effectiveStatementVersion(statement.Version) != StatementVersion {
		return fmt.Errorf("%w: version %d", ErrStatementVersion, statement.Version)
	}
	if _, err := parseStatementIDField(statement.Feed); err != nil {
		return fmt.Errorf("%w: %v", ErrStatementFeed, err)
	}
	if statement.Sequence == 0 {
		return fmt.Errorf("%w: %d", ErrStatementSequence, statement.Sequence)
	}
	if _, err := parseStatementIDField(statement.Previous); err != nil {
		return fmt.Errorf("%w: %v", ErrStatementPrevious, err)
	}
	if !validStatementFieldName(string(statement.Kind)) {
		return fmt.Errorf("%w: %q", ErrStatementKind, string(statement.Kind))
	}
	return nil
}

func validateStatementKindFields(statement Statement) error {
	switch statement.Kind {
	case KindNewFeedKey:
		if len(statement.FeedKey) != PublicKeySize {
			return fmt.Errorf("%w: new-feed-key feed-key must be %d bytes, got %d", ErrStatementFieldOrder, PublicKeySize, len(statement.FeedKey))
		}
		if statement.After != "" {
			if _, err := parseStatementIDField(statement.After); err != nil {
				return fmt.Errorf("%w: %v", ErrStatementAfter, err)
			}
			if statement.Sequence == 1 {
				return fmt.Errorf("%w: sequence 1 must not have an after anchor", ErrStatementFieldOrder)
			}
		}
	case KindNewTrustee:
		if len(statement.Trustee) != PublicKeySize {
			return fmt.Errorf("%w: new-trustee trustee must be %d bytes, got %d", ErrStatementFieldOrder, PublicKeySize, len(statement.Trustee))
		}
		if len(statement.Replaces) != PublicKeySize {
			return fmt.Errorf("%w: new-trustee replaces must be %d bytes, got %d", ErrStatementFieldOrder, PublicKeySize, len(statement.Replaces))
		}
	case KindNewOperatorKey:
		if len(statement.Operator) != PublicKeySize {
			return fmt.Errorf("%w: new-operator-key operator must be %d bytes, got %d", ErrStatementFieldOrder, PublicKeySize, len(statement.Operator))
		}
		if !statement.Activation.valid() {
			return fmt.Errorf("%w: %q", ErrStatementActivation, string(statement.Activation))
		}
	case KindFreeze:
		if len(statement.FeedKey) == 0 && len(statement.Operator) == 0 {
			return fmt.Errorf("%w: freeze names no key", ErrStatementFieldOrder)
		}
		for _, frozen := range []struct {
			name  string
			key   ed25519.PublicKey
			after string
		}{{"feed", statement.FeedKey, statement.FeedAfter}, {"operator", statement.Operator, statement.OperatorAfter}} {
			if len(frozen.key) == 0 && frozen.after == "" {
				continue
			}
			if len(frozen.key) != PublicKeySize {
				return fmt.Errorf("%w: freeze %s key must be %d bytes, got %d", ErrStatementFieldOrder, frozen.name, PublicKeySize, len(frozen.key))
			}
			if _, err := parseStatementIDField(frozen.after); err != nil {
				return fmt.Errorf("%w: freeze %s-after: %v", ErrStatementAfter, frozen.name, err)
			}
		}
	}
	return nil
}

// freezeFields are the kind-specific fields of a freeze.
var freezeFields = map[string]bool{"feed-key": true, "feed-after": true, "operator": true, "operator-after": true}

func validateStatementExtraFields(statement Statement) error {
	known := map[string]bool{
		"feed":     true,
		"sequence": true,
		"previous": true,
		"kind":     true,
	}
	switch statement.Kind {
	case KindNewFeedKey:
		known["feed-key"] = true
		known["after"] = true
	case KindNewTrustee:
		known["trustee"] = true
		known["replaces"] = true
	case KindNewOperatorKey:
		known["operator"] = true
		known["activation"] = true
	case KindFreeze:
		maps.Copy(known, freezeFields)
	}
	seen := make(map[string]bool, len(statement.ExtraFields))
	for _, field := range statement.ExtraFields {
		if !validStatementFieldName(field.Name) {
			return fmt.Errorf("%w: invalid field name %q", ErrStatementFormat, field.Name)
		}
		if !validStatementFieldValue(field.Value) {
			return fmt.Errorf("%w: invalid value for field %q", ErrStatementFormat, field.Name)
		}
		if known[field.Name] || seen[field.Name] {
			return fmt.Errorf("%w: %q", ErrStatementDuplicateField, field.Name)
		}
		seen[field.Name] = true
	}
	return nil
}
