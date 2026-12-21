// Package keys creates and uses the Ed25519 keys that sign Trumpet
// statements. One Key is one key pair: the same type is a feed key, an
// operator key or a trustee key.
package keys

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
)

const (
	// PublicKeySize is the size of an Ed25519 public key in bytes.
	PublicKeySize = ed25519.PublicKeySize
	// SignatureSize is the size of an Ed25519 signature in bytes.
	SignatureSize = ed25519.SignatureSize
)

var base32Encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// Key is an Ed25519 key pair. Its text form is the public key only; the
// private seed never appears in String or GoString output.
type Key struct {
	private ed25519.PrivateKey
}

// KeyPair is an alias for Key. A key is the same kind of object whichever
// role it plays, so there is no separate feed, operator or trustee type.
type KeyPair = Key

// Generate returns a new random key pair.
func Generate() (Key, error) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Key{}, fmt.Errorf("keys: generate: %w", err)
	}
	return Key{private: private}, nil
}

// NewFromSeed returns the key pair derived from a 32-byte Ed25519 seed.
func NewFromSeed(seed []byte) (Key, error) {
	if len(seed) != ed25519.SeedSize {
		return Key{}, fmt.Errorf("keys: seed is %d bytes, want %d", len(seed), ed25519.SeedSize)
	}
	return Key{private: ed25519.NewKeyFromSeed(seed)}, nil
}

// PublicKey returns a copy of the key's 32-byte public key.
func (k Key) PublicKey() ed25519.PublicKey {
	if len(k.private) != ed25519.PrivateKeySize {
		return nil
	}
	public := make(ed25519.PublicKey, PublicKeySize)
	copy(public, k.private[ed25519.SeedSize:])
	return public
}

// EncodePublicKey returns the canonical lower-case, unpadded RFC 4648 base32
// form of a public key.
func EncodePublicKey(public ed25519.PublicKey) string {
	return encodeBase32(public)
}

// PublicKeyText returns the canonical text form of the key's public key.
func (k Key) PublicKeyText() string {
	return EncodePublicKey(k.PublicKey())
}

// ParsePublicKey parses a 52-character lower-case, unpadded RFC 4648 base32
// public key. It rejects a wrong length, a wrong alphabet, non-zero padding
// bits and any other non-canonical spelling.
func ParsePublicKey(text string) (ed25519.PublicKey, error) {
	decoded, err := decodeBase32(text, PublicKeySize)
	if err != nil {
		return nil, fmt.Errorf("keys: invalid public key text: %w", err)
	}
	return ed25519.PublicKey(decoded), nil
}

// Sign signs message with the key and returns a 64-byte Ed25519 signature.
// The signature covers message directly, with no pre-hash.
func (k Key) Sign(message []byte) []byte {
	if len(k.private) != ed25519.PrivateKeySize {
		return nil
	}
	return ed25519.Sign(k.private, message)
}

// Sign is the package form of Key.Sign.
func Sign(key Key, message []byte) []byte {
	return key.Sign(message)
}

// Verify reports whether signature is valid for message under public.
func Verify(public ed25519.PublicKey, message, signature []byte) bool {
	if len(public) != PublicKeySize || len(signature) != SignatureSize {
		return false
	}
	return ed25519.Verify(public, message, signature)
}

// String never exposes private key bytes.
func (k Key) String() string {
	if len(k.private) != ed25519.PrivateKeySize {
		return "trumpet key <invalid>"
	}
	return "trumpet key " + k.PublicKeyText()
}

// GoString never exposes private key bytes.
func (k Key) GoString() string {
	return k.String()
}

func decodeBase32(text string, size int) ([]byte, error) {
	want := base32Encoding.EncodedLen(size)
	if len(text) != want {
		return nil, fmt.Errorf("length is %d characters, want %d", len(text), want)
	}
	if text != strings.ToLower(text) {
		return nil, errors.New("not lower-case base32")
	}
	decoded, err := base32Encoding.DecodeString(strings.ToUpper(text))
	if err != nil {
		return nil, err
	}
	if len(decoded) != size {
		return nil, fmt.Errorf("decodes to %d bytes, want %d", len(decoded), size)
	}
	if encodeBase32(decoded) != text {
		return nil, errors.New("non-canonical base32 encoding")
	}
	return decoded, nil
}

// encodeBase32 is the common key text encoding: lower-case RFC 4648 base32
// with padding removed. Go's standard base32 alphabet is upper-case, so the
// result is lowered.
func encodeBase32(data []byte) string {
	return strings.ToLower(base32Encoding.EncodeToString(data))
}
