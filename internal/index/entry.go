// Package index builds and verifies the entries of a feed's append-only
// index and the directory that becomes the index torrent. Entry values are
// byte-only: exact bytes, the fields parsed from them and the signatures over
// them. The directory functions use the filesystem but never the network.
package index

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	// EntryVersion is the only entry format version defined.
	EntryVersion = 1

	// MaxBodyLineBytes is the largest body line, including its terminating LF.
	MaxBodyLineBytes = 4096
	// MaxLineLength is an alias for MaxBodyLineBytes.
	MaxLineLength = MaxBodyLineBytes
	// MaxSignatureLines is the largest number of signature lines on an entry.
	MaxSignatureLines = 4

	// DatasetIDLength is the number of lower-case hex characters in a dataset
	// ID, which is the info hash of the dataset's torrent.
	DatasetIDLength = 40
	// EntryHashLength is the number of base32 characters in an entry hash.
	EntryHashLength = 52
	// MaxDatasetSize is the largest stored-torrent size an add entry can name.
	MaxDatasetSize int64 = 10_000_000_000
	// MinWeight is the smallest weight an add entry can carry.
	MinWeight int64 = 1
	// MaxWeight is the largest weight an add entry can carry.
	MaxWeight int64 = 1_000_000
	// MaxCollectionLength is the largest collection name in bytes.
	MaxCollectionLength = 248
)

var (
	// ErrEntryFormat marks bytes that are not a syntactically valid entry.
	ErrEntryFormat = errors.New("index: malformed entry")
	// ErrEntryVersion marks an unsupported entry format version.
	ErrEntryVersion = errors.New("index: unsupported entry version")
	// ErrBodyLineTooLong marks a body line over MaxBodyLineBytes.
	ErrBodyLineTooLong = errors.New("index: body line is longer than 4096 bytes including LF")
	// ErrUnknownKind marks an entry kind this version does not define.
	ErrUnknownKind = errors.New("index: unknown kind")
	// ErrNoSignatures marks an entry with no signature line.
	ErrNoSignatures = errors.New("index: entry has no signature line")
	// ErrTooManySignatures marks an entry with more than four signature lines.
	ErrTooManySignatures = errors.New("index: entry has more than four signature lines")

	// ErrInvalidField marks a field that is not in the entry grammar.
	ErrInvalidField = errors.New("index: invalid field")
	// ErrMissingField marks a known field absent from an entry.
	ErrMissingField = errors.New("index: missing field")
	// ErrFieldOrder marks known fields out of their required order, or an
	// unknown field before the end of the known fields.
	ErrFieldOrder = errors.New("index: field out of order")
	// ErrDuplicateField marks a field name that occurs more than once.
	ErrDuplicateField = errors.New("index: duplicate field")

	// ErrInvalidDatasetID marks a dataset ID outside the version-1 form.
	ErrInvalidDatasetID = errors.New("index: invalid dataset ID")
	// ErrDatasetIDLength marks a dataset ID that is not 40 characters.
	ErrDatasetIDLength = fmt.Errorf("%w: must be 40 lower-case hexadecimal characters", ErrInvalidDatasetID)
	// ErrDatasetIDEncoding marks a dataset ID with a non-lower-case-hex byte.
	ErrDatasetIDEncoding = fmt.Errorf("%w: must be lower-case hexadecimal", ErrInvalidDatasetID)

	// ErrInvalidName marks a torrent name that does not match its collection
	// and six-digit sequence.
	ErrInvalidName = errors.New("index: invalid torrent name")
	// ErrInvalidSize marks a size that is not a decimal integer in range.
	ErrInvalidSize = errors.New("index: invalid size")
	// ErrInvalidCollection marks a collection outside the version-1 rule.
	ErrInvalidCollection = errors.New("index: invalid collection")
	// ErrInvalidWeight marks a weight outside 1 through 1,000,000.
	ErrInvalidWeight = errors.New("index: invalid weight")
	// ErrInvalidEntryHash marks a previous or void target hash that is not a
	// canonical 52-character entry hash.
	ErrInvalidEntryHash = errors.New("index: invalid entry hash")

	// ErrSignatureFormat marks a signature line that does not have the
	// "signature <key> <signature>" shape.
	ErrSignatureFormat = errors.New("index: malformed signature line")
	// ErrSignerEncoding marks a malformed signer public key.
	ErrSignerEncoding = errors.New("index: invalid signer public key")
	// ErrSignatureEncoding marks a malformed signature encoding.
	ErrSignatureEncoding = errors.New("index: invalid signature encoding")
	// ErrInvalidSignature marks a well-encoded signature that does not verify.
	ErrInvalidSignature = errors.New("index: signature does not verify")
	// ErrInvalidKey marks a signing call with an unusable key.
	ErrInvalidKey = errors.New("index: invalid signing key")

	// Short aliases kept for callers that name the format rather than the
	// field being checked.
	ErrFormat           = ErrEntryFormat
	ErrVersion          = ErrEntryVersion
	ErrLineTooLong      = ErrBodyLineTooLong
	ErrDatasetID        = ErrInvalidDatasetID
	ErrName             = ErrInvalidName
	ErrSize             = ErrInvalidSize
	ErrCollection       = ErrInvalidCollection
	ErrWeight           = ErrInvalidWeight
	ErrEntryHash        = ErrInvalidEntryHash
	ErrUnknownEntryKind = ErrUnknownKind
)

var entryBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// Kind is an entry kind. An unknown kind is carried as KindUnknown with the
// original name in Entry.RawKind.
type Kind string

const (
	KindAdd     Kind = "add"
	KindRetire  Kind = "retire"
	KindDelete  Kind = "delete"
	KindVoid    Kind = "void"
	KindUnknown Kind = "unknown kind"

	// Short aliases for the four defined kinds.
	Add    = KindAdd
	Retire = KindRetire
	Delete = KindDelete
	Void   = KindVoid
)

// String returns the kind's wire name. For KindUnknown it returns
// "unknown kind"; Entry.RawKind holds the original name.
func (k Kind) String() string { return string(k) }

// Known reports whether k is add, retire, delete or void.
func (k Kind) Known() bool {
	switch k {
	case KindAdd, KindRetire, KindDelete, KindVoid:
		return true
	default:
		return false
	}
}

// Field is one name=value field of an entry body line, in its original order.
type Field struct {
	Name  string
	Value string
}

// Signature is one signature line. It keeps the original signer and signature
// text even when they are malformed, because those bytes are part of the
// entry. Valid reports whether the signature verifies against the entry body
// and the signer named on the line; Signers and ValidSigners also use the
// accepted-key parameter to decide which signatures matter.
type Signature struct {
	Signer        ed25519.PublicKey
	PublicKey     ed25519.PublicKey
	Value         []byte
	Bytes         []byte
	SignerText    string
	SignatureText string
	Raw           string
	Valid         bool
	Duplicate     bool
	Err           error
}

// Entry is one index entry. For a parsed entry, the fields and Signatures are
// views of the exact bytes: Encode, EncodeBody, Hash and ValidSigners keep
// using those bytes even when unknown fields are present. A caller must not
// mutate an Entry and expect its raw bytes to change; construct a new Entry
// instead.
type Entry struct {
	Version int
	Kind    Kind
	// RawKind is the kind exactly as written. For an unknown kind it is the
	// only place the original name survives, because Kind is KindUnknown.
	RawKind string
	// UnknownKind is true when the kind is not add, retire, delete or void.
	UnknownKind bool
	// Unknown is an alias for UnknownKind.
	Unknown bool

	Previous   string
	DatasetID  string
	Name       string
	Size       int64
	Collection string
	Weight     int64
	// Target is the entry hash named by a void entry.
	Target string
	// TargetHash is an alias for Target.
	TargetHash string

	// Fields is every body field in its original order. ExtraFields contains
	// fields outside the known fields for the kind; both are preserved when
	// parsed entries are re-encoded.
	Fields      []Field
	ExtraFields []Field
	// RawFields is an alias for Fields.
	RawFields  []Field
	Signatures []Signature

	raw    []byte
	body   []byte
	parsed bool
}

// FieldError reports a validation failure and names the field that failed.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string {
	if e.Field == "" {
		return "index: " + e.Err.Error()
	}
	return "index: field " + e.Field + ": " + e.Err.Error()
}

func (e *FieldError) Unwrap() error { return e.Err }

// ValidationErrors is returned when more than one field or envelope rule
// fails. Each element is a *FieldError where a field can be named.
type ValidationErrors struct {
	Problems []error
}

func (e *ValidationErrors) Error() string {
	parts := make([]string, 0, len(e.Problems))
	for _, problem := range e.Problems {
		parts = append(parts, problem.Error())
	}
	return strings.Join(parts, "; ")
}

func (e *ValidationErrors) Unwrap() []error { return e.Problems }

func fieldError(field string, err error) error {
	return &FieldError{Field: field, Err: err}
}

func combineErrors(problems []error) error {
	switch len(problems) {
	case 0:
		return nil
	case 1:
		return problems[0]
	default:
		return &ValidationErrors{Problems: problems}
	}
}

// NewAdd builds an unsigned add entry. Sign it before appending it to the
// index.
func NewAdd(previous, datasetID, name string, size int64, collection string, weight int64, signWith ...keys.Key) (Entry, error) {
	entry := Entry{
		Version:    EntryVersion,
		Kind:       KindAdd,
		Previous:   previous,
		DatasetID:  datasetID,
		Name:       name,
		Size:       size,
		Collection: collection,
		Weight:     weight,
	}
	if err := entry.validate(false); err != nil {
		return Entry{}, err
	}
	return signNewEntry(entry, signWith)
}

// NewAddEntry is an alias for NewAdd.
func NewAddEntry(previous, datasetID, name string, size int64, collection string, weight int64, signWith ...keys.Key) (Entry, error) {
	return NewAdd(previous, datasetID, name, size, collection, weight, signWith...)
}

// NewRetire builds an unsigned retire entry.
func NewRetire(previous, datasetID string, signWith ...keys.Key) (Entry, error) {
	entry := Entry{Version: EntryVersion, Kind: KindRetire, Previous: previous, DatasetID: datasetID}
	if err := entry.validate(false); err != nil {
		return Entry{}, err
	}
	return signNewEntry(entry, signWith)
}

// NewRetireEntry is an alias for NewRetire.
func NewRetireEntry(previous, datasetID string, signWith ...keys.Key) (Entry, error) {
	return NewRetire(previous, datasetID, signWith...)
}

// NewDelete builds an unsigned delete entry. Co-sign it with the operator and
// a majority of the trustees to make an emergency erase.
func NewDelete(previous, datasetID string, signWith ...keys.Key) (Entry, error) {
	entry := Entry{Version: EntryVersion, Kind: KindDelete, Previous: previous, DatasetID: datasetID}
	if err := entry.validate(false); err != nil {
		return Entry{}, err
	}
	return signNewEntry(entry, signWith)
}

// NewDeleteEntry is an alias for NewDelete.
func NewDeleteEntry(previous, datasetID string, signWith ...keys.Key) (Entry, error) {
	return NewDelete(previous, datasetID, signWith...)
}

// NewVoid builds an unsigned void entry that names target by entry hash.
func NewVoid(previous, target string, signWith ...keys.Key) (Entry, error) {
	entry := Entry{
		Version:    EntryVersion,
		Kind:       KindVoid,
		Previous:   previous,
		Target:     target,
		TargetHash: target,
	}
	if err := entry.validate(false); err != nil {
		return Entry{}, err
	}
	return signNewEntry(entry, signWith)
}

// NewVoidEntry is an alias for NewVoid.
func NewVoidEntry(previous, target string, signWith ...keys.Key) (Entry, error) {
	return NewVoid(previous, target, signWith...)
}

func signNewEntry(entry Entry, signWith []keys.Key) (Entry, error) {
	var err error
	for _, key := range signWith {
		entry, err = entry.Sign(key)
		if err != nil {
			return Entry{}, err
		}
	}
	return entry, nil
}

// Sign returns a copy of e with key's signature appended. Existing signatures
// are kept, so signing an already signed entry adds a co-signature. The entry
// body is the exact magic line and body line; unknown fields stay covered.
func (e Entry) Sign(key keys.Key) (Entry, error) {
	if len(e.Signatures) >= MaxSignatureLines {
		return Entry{}, ErrTooManySignatures
	}
	body, err := e.signingBody()
	if err != nil {
		return Entry{}, err
	}
	public := key.PublicKey()
	if len(public) != keys.PublicKeySize {
		return Entry{}, ErrInvalidKey
	}
	signature := keys.Sign(key, body)
	if len(signature) != keys.SignatureSize {
		return Entry{}, ErrInvalidKey
	}

	signed := e.clone()
	if len(signed.body) == 0 {
		signed.body = append([]byte(nil), body...)
	}
	line := Signature{
		Signer:        append(ed25519.PublicKey(nil), public...),
		PublicKey:     append(ed25519.PublicKey(nil), public...),
		Value:         append([]byte(nil), signature...),
		Bytes:         append([]byte(nil), signature...),
		SignerText:    keys.EncodePublicKey(public),
		SignatureText: encodeEntryBase32(signature),
		Valid:         true,
	}
	line.Raw = "signature " + line.SignerText + " " + line.SignatureText
	signed.Signatures = append(signed.Signatures, line)

	if len(signed.raw) == 0 {
		signed.raw = append([]byte(nil), signed.body...)
	}
	if len(signed.raw) == 0 || signed.raw[len(signed.raw)-1] != '\n' {
		return Entry{}, ErrEntryFormat
	}
	signed.raw = append(signed.raw, line.Raw...)
	signed.raw = append(signed.raw, '\n')
	signed.parsed = true
	fields := signed.Fields
	if !e.parsed {
		fields, err = signed.buildFields()
		if err != nil {
			return Entry{}, err
		}
	}
	signed.Fields = append([]Field(nil), fields...)
	signed.RawFields = append([]Field(nil), fields...)
	return signed, nil
}

// AddSignature is an alias for Sign: it adds a co-signature while keeping the
// existing signatures.
func (e Entry) AddSignature(key keys.Key) (Entry, error) { return e.Sign(key) }

// CoSign is an alias for Sign: it adds a co-signature while keeping the
// existing signatures.
func (e Entry) CoSign(key keys.Key) (Entry, error) { return e.Sign(key) }

// Sign returns a copy of entry signed by key.
func Sign(entry Entry, key keys.Key) (Entry, error) { return entry.Sign(key) }

// AddSignature returns a copy of entry with key's co-signature.
func AddSignature(entry Entry, key keys.Key) (Entry, error) { return entry.Sign(key) }

// CoSign returns a copy of entry with key's co-signature.
func CoSign(entry Entry, key keys.Key) (Entry, error) { return entry.Sign(key) }

// Encode returns the complete entry bytes: magic line, body line and every
// signature line. A parsed entry is returned byte-for-byte. It returns nil
// when a constructed entry has no valid encoding.
func (e Entry) Encode() []byte {
	encoded, err := e.MarshalBinary()
	if err != nil {
		return nil
	}
	return encoded
}

// EncodeE is Encode with the validation error returned.
func (e Entry) EncodeE() ([]byte, error) { return e.MarshalBinary() }

// Bytes is an alias for Encode.
func (e Entry) Bytes() []byte { return e.Encode() }

// MarshalText returns the complete entry bytes.
func (e Entry) MarshalText() ([]byte, error) { return e.MarshalBinary() }

// MarshalBinary returns the complete entry bytes.
func (e Entry) MarshalBinary() ([]byte, error) {
	if len(e.raw) != 0 {
		return append([]byte(nil), e.raw...), nil
	}
	body, err := e.EncodeBodyE()
	if err != nil {
		return nil, err
	}
	encoded := append([]byte(nil), body...)
	for _, signature := range e.Signatures {
		line, err := signature.encode()
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, line...)
		encoded = append(encoded, '\n')
	}
	return encoded, nil
}

// EncodeBody returns the exact bytes covered by every signature and by the
// entry hash: the magic line, the body line, and both LFs. It returns nil
// when a constructed entry has no valid encoding.
func (e Entry) EncodeBody() []byte {
	body, err := e.EncodeBodyE()
	if err != nil {
		return nil
	}
	return body
}

// BodyBytes is an alias for EncodeBody.
func (e Entry) BodyBytes() []byte { return e.EncodeBody() }

// EncodeBodyE is EncodeBody with the validation error returned.
func (e Entry) EncodeBodyE() ([]byte, error) {
	if len(e.body) != 0 {
		return append([]byte(nil), e.body...), nil
	}
	fields, err := e.buildFields()
	if err != nil {
		return nil, err
	}
	if err := validateFields(fields, false); err != nil {
		return nil, err
	}
	line := encodeFields(fields)
	if len(line)+1 > MaxBodyLineBytes {
		return nil, fieldError("body line", ErrBodyLineTooLong)
	}
	body := make([]byte, 0, len(entryMagic)+1+len(line)+1)
	body = append(body, entryMagic...)
	body = append(body, '\n')
	body = append(body, line...)
	body = append(body, '\n')
	return body, nil
}

// EncodeLine returns exactly one body line, including its LF. It has no magic
// line and no signature lines.
func (e Entry) EncodeLine() []byte {
	body := e.EncodeBody()
	if len(body) == 0 {
		return nil
	}
	firstLF := bytes.IndexByte(body, '\n')
	if firstLF < 0 || firstLF+1 >= len(body) {
		return nil
	}
	return append([]byte(nil), body[firstLF+1:]...)
}

// BodyLine returns the body line without its terminating LF.
func (e Entry) BodyLine() []byte {
	line := e.EncodeLine()
	if len(line) == 0 {
		return nil
	}
	return append([]byte(nil), line[:len(line)-1]...)
}

func (e Entry) signingBody() ([]byte, error) {
	if len(e.body) != 0 {
		return append([]byte(nil), e.body...), nil
	}
	return e.EncodeBodyE()
}

// Hash returns the entry hash: SHA-256 of the exact body bytes in lower-case,
// unpadded base32. Signature lines are not included.
func (e Entry) Hash() string {
	hash, err := e.hash()
	if err != nil {
		return ""
	}
	return encodeEntryBase32(hash[:])
}

// EntryHash is an alias for Hash.
func (e Entry) EntryHash() string { return e.Hash() }

// HashBytes returns the raw SHA-256 entry hash. It returns the zero hash if a
// constructed entry has no valid encoding.
func (e Entry) HashBytes() [sha256.Size]byte {
	hash, err := e.hash()
	if err != nil {
		return [sha256.Size]byte{}
	}
	return hash
}

func (e Entry) hash() ([sha256.Size]byte, error) {
	body, err := e.signingBody()
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(body), nil
}

// Hash returns the entry hash of entry.
func Hash(entry Entry) string { return entry.Hash() }

// EntryHash returns the entry hash of entry.
func EntryHash(entry Entry) string { return entry.Hash() }

// HashBody returns the entry hash of exact body bytes (magic line and body
// line, without signature lines).
func HashBody(body []byte) string {
	hash := sha256.Sum256(body)
	return encodeEntryBase32(hash[:])
}

// HashBodyBytes returns the raw SHA-256 of exact body bytes.
func HashBodyBytes(body []byte) [sha256.Size]byte {
	return sha256.Sum256(body)
}

// Validate checks the format rules for an entry's fields and envelope. It
// does not decide whether any signer is allowed for the kind, and it does not
// treat a bad signature as malformed: ValidSigners reports those separately.
// Unknown kinds are carried by the parser and flagged here.
func (e Entry) Validate() error { return e.validate(true) }

func (e Entry) validate(strict bool) error {
	fields, err := e.currentFields()
	if err != nil {
		return err
	}
	problems := validateFieldSyntaxAndValues(fields, strict)
	if strict {
		switch {
		case len(e.Signatures) == 0:
			problems = append(problems, fieldError("signature", ErrNoSignatures))
		case len(e.Signatures) > MaxSignatureLines:
			problems = append(problems, fieldError("signature", ErrTooManySignatures))
		}
	}
	return combineErrors(problems)
}

func (e Entry) currentFields() ([]Field, error) {
	if e.parsed {
		return append([]Field(nil), e.Fields...), nil
	}
	return e.buildFields()
}

func (e Entry) buildFields() ([]Field, error) {
	if e.Previous == "" {
		return nil, fieldError("previous", ErrMissingField)
	}
	kindText := string(e.Kind)
	if !e.Kind.Known() && e.RawKind != "" {
		kindText = e.RawKind
	}
	if kindText == "" {
		return nil, fieldError("kind", ErrMissingField)
	}
	if !validFieldValue(kindText) {
		return nil, fieldError("kind", ErrInvalidField)
	}
	fields := []Field{{Name: "previous", Value: e.Previous}, {Name: "kind", Value: kindText}}

	if e.Kind.Known() {
		switch e.Kind {
		case KindAdd:
			fields = append(fields,
				Field{Name: "dataset", Value: e.DatasetID},
				Field{Name: "name", Value: e.Name},
				Field{Name: "size", Value: strconv.FormatInt(e.Size, 10)},
				Field{Name: "collection", Value: e.Collection},
				Field{Name: "weight", Value: strconv.FormatInt(e.Weight, 10)},
			)
		case KindRetire, KindDelete:
			fields = append(fields, Field{Name: "dataset", Value: e.DatasetID})
		case KindVoid:
			target := e.Target
			if target == "" {
				target = e.TargetHash
			}
			fields = append(fields, Field{Name: "entry", Value: target})
		}
	}
	fields = append(fields, e.ExtraFields...)
	return fields, nil
}

// UnknownFields returns the fields that the version-1 format does not give a
// meaning for this entry's kind. They remain part of the signed and hashed
// bytes.
func (e Entry) UnknownFields() []Field {
	fields, err := e.currentFields()
	if err != nil {
		return nil
	}
	known := knownFieldNames(e.kindFromFields(fields))
	knownSet := make(map[string]bool, len(known))
	for _, name := range known {
		knownSet[name] = true
	}
	extra := make([]Field, 0)
	for _, field := range fields {
		if !knownSet[field.Name] {
			extra = append(extra, field)
		}
	}
	return extra
}

func (e Entry) kindFromFields(fields []Field) Kind {
	for _, field := range fields {
		if field.Name == "kind" {
			switch Kind(field.Value) {
			case KindAdd, KindRetire, KindDelete, KindVoid:
				return Kind(field.Value)
			default:
				return KindUnknown
			}
		}
	}
	return ""
}

func knownFieldNames(kind Kind) []string {
	switch kind {
	case KindAdd:
		return []string{"previous", "kind", "dataset", "name", "size", "collection", "weight"}
	case KindRetire, KindDelete:
		return []string{"previous", "kind", "dataset"}
	case KindVoid:
		return []string{"previous", "kind", "entry"}
	default:
		return []string{"previous", "kind"}
	}
}

func validateFieldSyntaxAndValues(fields []Field, strict bool) []error {
	var problems []error

	for i, field := range fields {
		if !validFieldName(field.Name) {
			problems = append(problems, fieldError(field.Name, fmt.Errorf("%w: name at position %d", ErrInvalidField, i+1)))
		}
		if !validFieldValue(field.Value) {
			problems = append(problems, fieldError(field.Name, fmt.Errorf("%w: value at position %d", ErrInvalidField, i+1)))
		}
	}
	if len(encodeFields(fields))+1 > MaxBodyLineBytes {
		problems = append(problems, fieldError("body line", ErrBodyLineTooLong))
	}

	values := make(map[string]string, len(fields))
	kind := Kind("")
	for _, field := range fields {
		if _, exists := values[field.Name]; !exists {
			values[field.Name] = field.Value
		}
		if field.Name == "kind" {
			kind = Kind(field.Value)
		}
	}

	known := knownFieldNames(kind)
	knownSet := make(map[string]bool, len(known))
	for _, name := range known {
		knownSet[name] = true
	}
	if !kind.Known() {
		known = knownFieldNames(KindUnknown)
		knownSet = make(map[string]bool, len(known))
		for _, name := range known {
			knownSet[name] = true
		}
		// A constructed unknown-kind entry can still be signed and
		// carried; Validate is what marks it as having no meaning in
		// this version.
		if kind != "" && strict {
			problems = append(problems, fieldError("kind", fmt.Errorf("%w: %q", ErrUnknownKind, kind)))
		}
	}

	// A repeated name is invalid wherever it occurs.
	counts := make(map[string]int, len(fields))
	for _, field := range fields {
		counts[field.Name]++
	}
	for _, field := range fields {
		if counts[field.Name] > 1 {
			problems = append(problems, fieldError(field.Name, ErrDuplicateField))
			counts[field.Name] = 0
		}
	}

	for _, name := range known {
		if _, exists := values[name]; !exists {
			problems = append(problems, fieldError(name, ErrMissingField))
		}
	}

	// Known fields must be the exact prefix for their kind, and unknown
	// fields may only follow that prefix.
	lastKnown := -1
	for i, field := range fields {
		if knownSet[field.Name] {
			lastKnown = i
		}
	}
	for i, field := range fields {
		if i < lastKnown && !knownSet[field.Name] {
			problems = append(problems, fieldError(field.Name, fmt.Errorf("%w: unknown field before known fields", ErrFieldOrder)))
		}
	}
	actualKnown := make([]string, 0, len(known))
	for _, field := range fields {
		if knownSet[field.Name] {
			actualKnown = append(actualKnown, field.Name)
		}
	}
	for i := 0; i < len(known) && i < len(actualKnown); i++ {
		if actualKnown[i] != known[i] {
			problems = append(problems, fieldError(known[i], fmt.Errorf("%w: expected position %d", ErrFieldOrder, i+1)))
			break
		}
	}

	if previous, exists := values["previous"]; exists {
		if err := validateEntryHash(previous); err != nil {
			problems = append(problems, fieldError("previous", err))
		}
	}

	switch kind {
	case KindAdd:
		if dataset, exists := values["dataset"]; exists {
			if err := validateDatasetID(dataset); err != nil {
				problems = append(problems, fieldError("dataset", err))
			}
		}
		if size, exists := values["size"]; exists {
			if err := validateDecimal("size", size, 1, MaxDatasetSize, ErrInvalidSize); err != nil {
				problems = append(problems, err)
			}
		}
		collection := values["collection"]
		if collectionText, exists := values["collection"]; exists {
			collection = collectionText
			if err := validateCollection(collectionText); err != nil {
				problems = append(problems, fieldError("collection", err))
			}
		}
		if name, exists := values["name"]; exists {
			if err := validateTorrentName(name, collection); err != nil {
				problems = append(problems, fieldError("name", err))
			}
		}
		if weight, exists := values["weight"]; exists {
			if err := validateDecimal("weight", weight, MinWeight, MaxWeight, ErrInvalidWeight); err != nil {
				problems = append(problems, err)
			}
		}
	case KindRetire, KindDelete:
		if dataset, exists := values["dataset"]; exists {
			if err := validateDatasetID(dataset); err != nil {
				problems = append(problems, fieldError("dataset", err))
			}
		}
	case KindVoid:
		if target, exists := values["entry"]; exists {
			if err := validateEntryHash(target); err != nil {
				problems = append(problems, fieldError("entry", err))
			}
		}
	}

	return problems
}

func validateFields(fields []Field, strict bool) error {
	// Constructed entries are checked before signing. Signature-line counts
	// belong to Validate on the Entry, which can see the Signatures slice.
	return combineErrors(validateFieldSyntaxAndValues(fields, strict))
}

func validateDatasetID(dataset string) error {
	if len(dataset) != DatasetIDLength {
		return ErrDatasetIDLength
	}
	for i := 0; i < len(dataset); i++ {
		c := dataset[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ErrDatasetIDEncoding
		}
	}
	return nil
}

func validateCollection(collection string) error {
	if len(collection) < 1 || len(collection) > MaxCollectionLength {
		return fmt.Errorf("%w: length must be 1 through %d bytes", ErrInvalidCollection, MaxCollectionLength)
	}
	if collection == "." || collection == ".." {
		return fmt.Errorf("%w: %q is not a safe path segment", ErrInvalidCollection, collection)
	}
	for i := 0; i < len(collection); i++ {
		c := collection[i]
		if c < 0x21 || c > 0x7e || c == '=' || c == '/' || c == '\\' {
			return fmt.Errorf("%w: byte %d is not allowed", ErrInvalidCollection, i+1)
		}
	}
	return nil
}

func validateTorrentName(name, collection string) error {
	if len(collection) == 0 || len(name) != len(collection)+7 {
		return fmt.Errorf("%w: must be collection, a hyphen and six digits", ErrInvalidName)
	}
	if !strings.HasPrefix(name, collection+"-") {
		return fmt.Errorf("%w: collection part is %q", ErrInvalidName, collection)
	}
	sequence := name[len(name)-6:]
	for i := 0; i < len(sequence); i++ {
		if sequence[i] < '0' || sequence[i] > '9' {
			return fmt.Errorf("%w: sequence is not six digits", ErrInvalidName)
		}
	}
	if sequence == "000000" {
		return fmt.Errorf("%w: sequence starts at 000001", ErrInvalidName)
	}
	return nil
}

func validateDecimal(field, value string, min, max int64, kind error) error {
	if value == "" {
		return fieldError(field, fmt.Errorf("%w: empty", kind))
	}
	if value[0] == '-' {
		return fieldError(field, fmt.Errorf("%w: must not be negative", kind))
	}
	if len(value) > 1 && value[0] == '0' {
		return fieldError(field, fmt.Errorf("%w: no leading zero", kind))
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return fieldError(field, fmt.Errorf("%w: not a decimal integer", kind))
	}
	if number < min || number > max {
		return fieldError(field, fmt.Errorf("%w: %d is outside %d..%d", kind, number, min, max))
	}
	return nil
}

func validateEntryHash(hash string) error {
	if len(hash) != EntryHashLength {
		return fmt.Errorf("%w: length is %d, want %d", ErrInvalidEntryHash, len(hash), EntryHashLength)
	}
	if _, err := decodeEntryBase32(hash, sha256.Size); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidEntryHash, err)
	}
	return nil
}

func validFieldName(name string) bool {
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

func validFieldValue(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < 0x21 || c > 0x7e || c == '=' {
			return false
		}
	}
	return true
}

func encodeFields(fields []Field) string {
	var text strings.Builder
	for i, field := range fields {
		if i > 0 {
			text.WriteByte(' ')
		}
		text.WriteString(field.Name)
		text.WriteByte('=')
		text.WriteString(field.Value)
	}
	return text.String()
}

func encodeEntryBase32(data []byte) string {
	return strings.ToLower(entryBase32.EncodeToString(data))
}

func decodeEntryBase32(text string, size int) ([]byte, error) {
	if len(text) != entryBase32.EncodedLen(size) {
		return nil, fmt.Errorf("length is %d characters, want %d", len(text), entryBase32.EncodedLen(size))
	}
	if text != strings.ToLower(text) {
		return nil, errors.New("not lower-case base32")
	}
	decoded, err := entryBase32.DecodeString(strings.ToUpper(text))
	if err != nil {
		return nil, err
	}
	if len(decoded) != size {
		return nil, fmt.Errorf("decodes to %d bytes, want %d", len(decoded), size)
	}
	if encodeEntryBase32(decoded) != text {
		return nil, errors.New("non-canonical base32 encoding")
	}
	return decoded, nil
}

func (e Entry) clone() Entry {
	clone := e
	clone.Fields = append([]Field(nil), e.Fields...)
	clone.RawFields = append([]Field(nil), e.RawFields...)
	clone.ExtraFields = append([]Field(nil), e.ExtraFields...)
	clone.Signatures = make([]Signature, len(e.Signatures))
	for i, signature := range e.Signatures {
		clone.Signatures[i] = signature.clone()
	}
	clone.raw = append([]byte(nil), e.raw...)
	clone.body = append([]byte(nil), e.body...)
	return clone
}

func (s Signature) clone() Signature {
	clone := s
	clone.Signer = append(ed25519.PublicKey(nil), s.Signer...)
	clone.PublicKey = append(ed25519.PublicKey(nil), s.PublicKey...)
	clone.Value = append([]byte(nil), s.Value...)
	clone.Bytes = append([]byte(nil), s.Bytes...)
	return clone
}

func (s Signature) key() ed25519.PublicKey {
	if len(s.Signer) != 0 {
		return s.Signer
	}
	return s.PublicKey
}

func (s Signature) value() []byte {
	if len(s.Value) != 0 {
		return s.Value
	}
	return s.Bytes
}

func (s Signature) encode() (string, error) {
	if s.Raw != "" {
		if strings.ContainsAny(s.Raw, "\r\n") {
			return "", ErrSignatureFormat
		}
		return s.Raw, nil
	}
	signerText := s.SignerText
	if signerText == "" {
		public := s.key()
		if len(public) == 0 {
			return "", ErrSignerEncoding
		}
		signerText = keys.EncodePublicKey(public)
	}
	signatureText := s.SignatureText
	if signatureText == "" {
		value := s.value()
		if len(value) == 0 {
			return "", ErrSignatureEncoding
		}
		signatureText = encodeEntryBase32(value)
	}
	if !validSignatureText(signerText) || !validSignatureText(signatureText) {
		return "", ErrSignatureFormat
	}
	return "signature " + signerText + " " + signatureText, nil
}

func validSignatureText(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < 0x21 || text[i] > 0x7e || text[i] == ' ' {
			return false
		}
	}
	return true
}
