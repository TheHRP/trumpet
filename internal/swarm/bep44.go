package swarm

import (
	"crypto/ed25519"
	"crypto/sha1"
	"strconv"
)

// SigningBytes returns the exact bytes BEP 44 says a mutable item's signature
// covers: the bencoded "salt" key and value when a salt is present, followed
// by the bencoded "seq" and "v" keys and values, concatenated in that order.
//
// value must be the bencoded v field. SigningBytes does not bencode it again.
func SigningBytes(salt []byte, seq int64, value []byte) []byte {
	var b []byte
	if len(salt) != 0 {
		b = append(b, "4:salt"...)
		b = appendByteString(b, salt)
	}
	b = append(b, "3:seqi"...)
	b = strconv.AppendInt(b, seq, 10)
	b = append(b, "e1:v"...)
	return append(b, value...)
}

// appendByteString appends the bencode byte-string form of v.
func appendByteString(b, v []byte) []byte {
	b = strconv.AppendInt(b, int64(len(v)), 10)
	b = append(b, ':')
	return append(b, v...)
}

func mutableTarget(publicKey [32]byte, salt []byte) [sha1.Size]byte {
	h := sha1.New()
	h.Write(publicKey[:])
	h.Write(salt)
	var target [sha1.Size]byte
	copy(target[:], h.Sum(nil))
	return target
}

func verifyMutable(publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) bool {
	return ed25519.Verify(publicKey[:], SigningBytes(salt, seq, value), signature[:])
}

func checkMutable(publicKey [32]byte, salt []byte, seq int64, value []byte, signature [64]byte) error {
	if len(value) > MaxValueSize {
		return ErrValueTooBig
	}
	if len(salt) > MaxSaltSize {
		return ErrSaltTooBig
	}
	if !verifyMutable(publicKey, salt, seq, value, signature) {
		return ErrInvalidSignature
	}
	return nil
}
