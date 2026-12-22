package keys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	// FeedAddressVersion is the version carried by the trumpet1 prefix and the
	// checksum domain.
	FeedAddressVersion = 1
	// FeedAddressPrefix is the literal prefix of every version-1 feed address.
	FeedAddressPrefix = "trumpet1"
	// FeedAddressPayloadLength is the number of Crockford base32 symbols in the
	// root hash and feed key hint.
	FeedAddressPayloadLength = 103
	// FeedAddressChecksumLength is the number of Crockford base32 symbols in
	// the checksum.
	FeedAddressChecksumLength = 7
	// FeedAddressLength is the complete length of the canonical text form.
	FeedAddressLength = len(FeedAddressPrefix) + 1 + FeedAddressPayloadLength + 1 + FeedAddressChecksumLength
	// FeedKeyHintSize is the size of the feed key hint in bytes.
	FeedKeyHintSize = PublicKeySize
	// FeedAddressChecksumSize is the size of the checksum in bytes.
	FeedAddressChecksumSize = 4
	// RootHashSize is the size of the root Statement ID in bytes.
	RootHashSize = sha256.Size
	// DatasetIDLength is the length of the lower-case hexadecimal text form of
	// a BitTorrent v1 info hash.
	DatasetIDLength = 40

	feedAddressChecksumDomain = "trumpet feed address\x00"
	crockfordAlphabet         = "0123456789abcdefghjkmnpqrstvwxyz"
)

var (
	// ErrFeedAddressPrefix means the text does not start with trumpet1-.
	ErrFeedAddressPrefix = errors.New("keys: feed address must start with trumpet1-")
	// ErrFeedAddressVersion means the address prefix names another version.
	ErrFeedAddressVersion = errors.New("keys: unsupported feed address version")
	// ErrFeedAddressLength means the address is not the version-1 length.
	ErrFeedAddressLength = errors.New("keys: feed address has the wrong length")
	// ErrFeedAddressFormat means the separators or component lengths are wrong.
	ErrFeedAddressFormat = errors.New("keys: malformed feed address")
	// ErrFeedAddressAlphabet means a character is outside the lower-case
	// Crockford base32 alphabet.
	ErrFeedAddressAlphabet = errors.New("keys: feed address uses a character outside Crockford base32")
	// ErrFeedAddressPadding means the base32 padding bits are not zero or the
	// encoding is not the one canonical spelling.
	ErrFeedAddressPadding = errors.New("keys: feed address has non-canonical base32 padding")
	// ErrFeedAddressChecksum means the checksum does not match the payload.
	ErrFeedAddressChecksum = errors.New("keys: feed address checksum does not match")
	// ErrFeedKeyHint means a feed key hint is not a 32-byte public key.
	ErrFeedKeyHint = errors.New("keys: feed key hint must be 32 bytes")

	errCrockfordAlphabet = errors.New("invalid Crockford base32 alphabet")
	errCrockfordPadding  = errors.New("non-zero Crockford base32 padding bits")
)

// FeedAddress is the text a volunteer obtains. RootHash is the root
// statement's Statement ID and is the feed's identity. FeedKeyHint finds the
// feed's root item; it is not trusted until the root hash and key history
// confirm it.
type FeedAddress struct {
	RootHash    [sha256.Size]byte
	FeedKeyHint ed25519.PublicKey
}

// AddressKind says whether retrieve's argument is a feed address, a dataset
// ID, or neither.
type AddressKind string

const (
	// AddressKindNeither means the text is neither form.
	AddressKindNeither AddressKind = "neither"
	// AddressKindFeedAddress means the text is a feed address.
	AddressKindFeedAddress AddressKind = "feed address"
	// AddressKindDatasetID means the text is a dataset ID.
	AddressKindDatasetID AddressKind = "dataset ID"
)

// String returns the words used in TERMINOLOGY.md.
func (k AddressKind) String() string {
	switch k {
	case AddressKindFeedAddress, AddressKindDatasetID, AddressKindNeither:
		return string(k)
	default:
		return "neither"
	}
}

// NewFeedAddress derives an address from the exact root statement bytes and a
// feed key hint. The hint is only a lookup hint; it does not enter the root
// Statement ID.
func NewFeedAddress(rootStatement []byte, feedKeyHint ed25519.PublicKey) (FeedAddress, error) {
	if len(feedKeyHint) != FeedKeyHintSize {
		return FeedAddress{}, fmt.Errorf("%w: got %d bytes", ErrFeedKeyHint, len(feedKeyHint))
	}
	address := FeedAddress{
		RootHash:    sha256.Sum256(rootStatement),
		FeedKeyHint: clonePublicKey(feedKeyHint),
	}
	return address, nil
}

// NewFeedAddressFromRoot derives an address from a RootStatement's exact
// preserved bytes.
func NewFeedAddressFromRoot(root RootStatement, feedKeyHint ed25519.PublicKey) (FeedAddress, error) {
	return NewFeedAddress(root.Bytes(), feedKeyHint)
}

// FeedAddress derives an address from the root's exact preserved bytes.
func (r RootStatement) FeedAddress(feedKeyHint ed25519.PublicKey) (FeedAddress, error) {
	return NewFeedAddress(r.Bytes(), feedKeyHint)
}

// RootStatementHash returns the raw root Statement ID bytes as a slice.
func (a FeedAddress) RootStatementHash() []byte {
	return append([]byte(nil), a.RootHash[:]...)
}

// RootStatementID returns the root Statement ID in the common base32 form.
func (a FeedAddress) RootStatementID() string {
	return encodeBase32(a.RootHash[:])
}

func feedAddressChecksum(rootHash [RootHashSize]byte, feedKeyHint ed25519.PublicKey) [FeedAddressChecksumSize]byte {
	input := make([]byte, 0, len(feedAddressChecksumDomain)+1+RootHashSize+FeedKeyHintSize)
	input = append(input, feedAddressChecksumDomain...)
	input = append(input, byte(FeedAddressVersion))
	input = append(input, rootHash[:]...)
	input = append(input, feedKeyHint...)
	sum := sha256.Sum256(input)
	var checksum [FeedAddressChecksumSize]byte
	copy(checksum[:], sum[:len(checksum)])
	return checksum
}

// Text returns the canonical lower-case feed address text.
func (a FeedAddress) Text() (string, error) {
	if len(a.FeedKeyHint) != FeedKeyHintSize {
		return "", fmt.Errorf("%w: got %d bytes", ErrFeedKeyHint, len(a.FeedKeyHint))
	}
	payload := make([]byte, 0, sha256.Size+FeedKeyHintSize)
	payload = append(payload, a.RootHash[:]...)
	payload = append(payload, a.FeedKeyHint...)
	checksum := feedAddressChecksum(a.RootHash, a.FeedKeyHint)
	return FeedAddressPrefix + "-" + encodeCrockford(payload) + "-" + encodeCrockford(checksum[:]), nil
}

// String returns the canonical feed address, or a marked invalid value when
// the hint is not 32 bytes.
func (a FeedAddress) String() string {
	text, err := a.Text()
	if err != nil {
		return "trumpet feed address <invalid>"
	}
	return text
}

// MarshalText returns the canonical feed address bytes.
func (a FeedAddress) MarshalText() ([]byte, error) {
	text, err := a.Text()
	if err != nil {
		return nil, err
	}
	return []byte(text), nil
}

// FormatFeedAddress returns the canonical text of address.
func FormatFeedAddress(address FeedAddress) (string, error) {
	return address.Text()
}

// ParseFeedAddress parses a feed address and checks its prefix, version,
// length, Crockford base32 encoding and checksum. Upper-case letters and
// surrounding whitespace are accepted for typed input; the canonical form is
// lower-case with no surrounding whitespace.
func ParseFeedAddress(text string) (FeedAddress, error) {
	normalized := strings.ToLower(strings.TrimSpace(text))
	if !strings.HasPrefix(normalized, FeedAddressPrefix+"-") {
		if len(normalized) >= len(FeedAddressPrefix) &&
			normalized[:len(FeedAddressPrefix)-1] == "trumpet" &&
			normalized[len(FeedAddressPrefix)-1] >= '0' &&
			normalized[len(FeedAddressPrefix)-1] <= '9' {
			return FeedAddress{}, fmt.Errorf("%w: %q", ErrFeedAddressVersion, normalized[:len(FeedAddressPrefix)])
		}
		return FeedAddress{}, ErrFeedAddressPrefix
	}
	if len(normalized) != FeedAddressLength {
		return FeedAddress{}, fmt.Errorf("%w: got %d characters, want %d", ErrFeedAddressLength, len(normalized), FeedAddressLength)
	}
	if normalized[len(FeedAddressPrefix)] != '-' ||
		normalized[1+len(FeedAddressPrefix)+FeedAddressPayloadLength] != '-' {
		return FeedAddress{}, ErrFeedAddressFormat
	}

	payloadStart := len(FeedAddressPrefix) + 1
	payloadEnd := payloadStart + FeedAddressPayloadLength
	checksumStart := payloadEnd + 1
	payloadText := normalized[payloadStart:payloadEnd]
	checksumText := normalized[checksumStart:]
	if len(checksumText) != FeedAddressChecksumLength {
		return FeedAddress{}, ErrFeedAddressFormat
	}

	payload, err := decodeCrockford(payloadText, sha256.Size+FeedKeyHintSize)
	if err != nil {
		return FeedAddress{}, feedAddressDecodeError("payload", err)
	}
	checksumBytes, err := decodeCrockford(checksumText, 4)
	if err != nil {
		return FeedAddress{}, feedAddressDecodeError("checksum", err)
	}
	var checksum [4]byte
	copy(checksum[:], checksumBytes)

	address := FeedAddress{FeedKeyHint: append(ed25519.PublicKey(nil), payload[sha256.Size:]...)}
	copy(address.RootHash[:], payload[:sha256.Size])
	want := feedAddressChecksum(address.RootHash, address.FeedKeyHint)
	if subtle.ConstantTimeCompare(checksum[:], want[:]) != 1 {
		return FeedAddress{}, ErrFeedAddressChecksum
	}
	return address, nil
}

func feedAddressDecodeError(part string, err error) error {
	switch {
	case errors.Is(err, errCrockfordAlphabet):
		return fmt.Errorf("%w in %s: %v", ErrFeedAddressAlphabet, part, err)
	case errors.Is(err, errCrockfordPadding):
		return fmt.Errorf("%w in %s: %v", ErrFeedAddressPadding, part, err)
	default:
		return fmt.Errorf("%w: invalid %s: %v", ErrFeedAddressFormat, part, err)
	}
}

func encodeCrockford(data []byte) string {
	var text strings.Builder
	text.Grow((len(data)*8 + 4) / 5)
	var accumulator uint64
	bits := uint(0)
	for _, value := range data {
		accumulator = (accumulator << 8) | uint64(value)
		bits += 8
		for bits >= 5 {
			bits -= 5
			text.WriteByte(crockfordAlphabet[(accumulator>>bits)&31])
		}
		if bits == 0 {
			accumulator = 0
		} else {
			accumulator &= (uint64(1) << bits) - 1
		}
	}
	if bits != 0 {
		text.WriteByte(crockfordAlphabet[(accumulator<<(5-bits))&31])
	}
	return text.String()
}

func decodeCrockford(text string, size int) ([]byte, error) {
	wantLength := (size*8 + 4) / 5
	if len(text) != wantLength {
		return nil, fmt.Errorf("length is %d symbols, want %d", len(text), wantLength)
	}
	decoded := make([]byte, 0, size)
	var accumulator uint64
	bits := uint(0)
	for i := 0; i < len(text); i++ {
		value := strings.IndexByte(crockfordAlphabet, text[i])
		if value < 0 {
			return nil, errCrockfordAlphabet
		}
		accumulator = (accumulator << 5) | uint64(value)
		bits += 5
		if bits >= 8 {
			bits -= 8
			decoded = append(decoded, byte(accumulator>>bits))
			accumulator &= (uint64(1) << bits) - 1
		}
	}
	if len(decoded) != size {
		return nil, fmt.Errorf("decoded length is %d bytes, want %d", len(decoded), size)
	}
	if bits != 0 && accumulator != 0 {
		return nil, errCrockfordPadding
	}
	if encodeCrockford(decoded) != text {
		return nil, errCrockfordPadding
	}
	return decoded, nil
}

// VerifyRootStatement reports whether the exact candidate root statement
// bytes hash to the root Statement ID carried by address. The feed key hint
// is deliberately not part of this check: two hints with the same root hash
// name the same feed.
func VerifyRootStatement(address FeedAddress, rootStatement []byte) bool {
	hash := sha256.Sum256(rootStatement)
	return subtle.ConstantTimeCompare(hash[:], address.RootHash[:]) == 1
}

// VerifyRootStatementText parses address and then verifies the candidate root
// statement bytes. A malformed address does not verify.
func VerifyRootStatementText(addressText string, rootStatement []byte) bool {
	address, err := ParseFeedAddress(addressText)
	if err != nil {
		return false
	}
	return VerifyRootStatement(address, rootStatement)
}

// VerifyRootStatement reports whether root's exact preserved bytes match the
// address.
func (r RootStatement) VerifyRootStatement(address FeedAddress) bool {
	return VerifyRootStatement(address, r.Bytes())
}

// VerifyRootStatement reports whether the exact candidate root statement
// bytes match the address's root Statement ID.
func (a FeedAddress) VerifyRootStatement(rootStatement []byte) bool {
	return VerifyRootStatement(a, rootStatement)
}

// IsFeedAddress reports whether text parses as a feed address.
func IsFeedAddress(text string) bool {
	_, err := ParseFeedAddress(text)
	return err == nil
}

// IsDatasetID reports whether text is the canonical 40-character lower-case
// hexadecimal BitTorrent v1 info hash.
func IsDatasetID(text string) bool {
	if len(text) != DatasetIDLength || text != strings.ToLower(text) {
		return false
	}
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == 20
}

// ClassifyAddress reports whether text is a feed address, a dataset ID, or
// neither. It tries the complete feed-address grammar first, then the complete
// dataset-ID grammar, exactly as retrieve must.
func ClassifyAddress(text string) AddressKind {
	if IsFeedAddress(text) {
		return AddressKindFeedAddress
	}
	if IsDatasetID(text) {
		return AddressKindDatasetID
	}
	return AddressKindNeither
}

// SameFeed reports whether two address strings carry the same root Statement
// ID, regardless of their feed key hints.
func (a FeedAddress) SameFeed(other FeedAddress) bool {
	return bytes.Equal(a.RootHash[:], other.RootHash[:])
}
