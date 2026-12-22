package index

import (
	"crypto/ed25519"

	"github.com/TheHRP/trumpet/internal/keys"
)

// ValidSigners verifies every signature over the entry's exact body bytes and
// returns the subset of accepted public keys that validly signed. The order is
// the accepted slice's order, with duplicates removed. A malformed signature,
// a repeated signer, or a signature by a key not in accepted does not count.
//
// The caller decides which keys are allowed for the kind; this function only
// reports which of the keys it was given produced a valid signature.
func (e Entry) ValidSigners(accepted []ed25519.PublicKey) []ed25519.PublicKey {
	body, err := e.signingBody()
	if err != nil {
		return nil
	}
	wanted := make(map[string]bool, len(accepted))
	for _, public := range accepted {
		if len(public) == keys.PublicKeySize {
			wanted[string(public)] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}

	found := make(map[string]bool, len(e.Signatures))
	seenSigners := make(map[string]bool, len(e.Signatures))
	for _, signature := range e.Signatures {
		signer := signature.key()
		if len(signer) != keys.PublicKeySize {
			continue
		}
		id := string(signer)
		if seenSigners[id] {
			continue
		}
		seenSigners[id] = true
		if signature.Duplicate || !wanted[id] {
			continue
		}
		value := signature.value()
		if len(value) != keys.SignatureSize {
			continue
		}
		if keys.Verify(signer, body, value) {
			found[id] = true
		}
	}

	signers := make([]ed25519.PublicKey, 0, len(found))
	returned := make(map[string]bool, len(found))
	for _, public := range accepted {
		if len(public) != keys.PublicKeySize {
			continue
		}
		id := string(public)
		if !found[id] || returned[id] {
			continue
		}
		returned[id] = true
		signers = append(signers, append(ed25519.PublicKey(nil), public...))
	}
	return signers
}

// CheckSignatures is an alias for ValidSigners.
func (e Entry) CheckSignatures(accepted []ed25519.PublicKey) []ed25519.PublicKey {
	return e.ValidSigners(accepted)
}

// VerifySignatures is an alias for ValidSigners.
func (e Entry) VerifySignatures(accepted []ed25519.PublicKey) []ed25519.PublicKey {
	return e.ValidSigners(accepted)
}

// ValidSignerKeys is an alias for ValidSigners.
func (e Entry) ValidSignerKeys(accepted []ed25519.PublicKey) []ed25519.PublicKey {
	return e.ValidSigners(accepted)
}

// ValidSigners is the package form of Entry.ValidSigners.
func ValidSigners(entry Entry, accepted []ed25519.PublicKey) []ed25519.PublicKey {
	return entry.ValidSigners(accepted)
}

// CheckSignatures is the package form of Entry.ValidSigners.
func CheckSignatures(entry Entry, accepted []ed25519.PublicKey) []ed25519.PublicKey {
	return entry.ValidSigners(accepted)
}

// Signers returns every distinct key that validly signed the entry, in
// signature order, without an accepted-key filter. It does not decide whether
// any of those keys is allowed for the entry kind.
func (e Entry) Signers() []ed25519.PublicKey {
	body, err := e.signingBody()
	if err != nil {
		return nil
	}
	seen := make(map[string]bool, len(e.Signatures))
	signers := make([]ed25519.PublicKey, 0, len(e.Signatures))
	for _, signature := range e.Signatures {
		signer := signature.key()
		if len(signer) != keys.PublicKeySize {
			continue
		}
		id := string(signer)
		if seen[id] {
			continue
		}
		seen[id] = true
		if signature.Duplicate {
			continue
		}
		value := signature.value()
		if len(value) != keys.SignatureSize || !keys.Verify(signer, body, value) {
			continue
		}
		signers = append(signers, append(ed25519.PublicKey(nil), signer...))
	}
	return signers
}

// SignedBy reports whether public validly signed the entry. It does not
// decide whether that key is allowed for the kind.
func (e Entry) SignedBy(public ed25519.PublicKey) bool {
	return len(e.ValidSigners([]ed25519.PublicKey{public})) != 0
}

// HasValidSignature is an alias for SignedBy.
func (e Entry) HasValidSignature(public ed25519.PublicKey) bool {
	return e.SignedBy(public)
}
