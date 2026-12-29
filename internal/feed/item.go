package feed

import (
	"bytes"
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	itemMagic       = "trumpet-dht-item 1"
	maxItemFileSize = 64 * 1024
)

var itemBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func encodeItemBase32(data []byte) string {
	return strings.ToLower(itemBase32.EncodeToString(data))
}

func decodeItemBase32(text string) ([]byte, error) {
	if text != strings.ToLower(text) {
		return nil, fmt.Errorf("not lower-case base32")
	}
	decoded, err := itemBase32.DecodeString(strings.ToUpper(text))
	if err != nil {
		return nil, err
	}
	if encodeItemBase32(decoded) != text {
		return nil, fmt.Errorf("non-canonical base32 encoding")
	}
	return decoded, nil
}

func decodeItemBase32Size(text string, size int) ([]byte, error) {
	decoded, err := decodeItemBase32(text)
	if err != nil {
		return nil, err
	}
	if len(decoded) != size {
		return nil, fmt.Errorf("decodes to %d bytes, want %d", len(decoded), size)
	}
	return decoded, nil
}

func itemTarget(key [keys.PublicKeySize]byte, salt []byte) [sha1.Size]byte {
	h := sha1.New()
	h.Write(key[:])
	h.Write(salt)
	var target [sha1.Size]byte
	copy(target[:], h.Sum(nil))
	return target
}

// MarshalItem encodes a complete signed item in the version-1 ready-to-put
// file format. The file is public: it holds no private key and can be copied
// to an online machine, which puts and re-puts it without being able to
// change it.
func MarshalItem(item Item) ([]byte, error) {
	if len(item.Salt) > swarm.MaxSaltSize {
		return nil, swarm.ErrSaltTooBig
	}
	if len(item.Value) == 0 {
		return nil, fmt.Errorf("%w: empty value", ErrInvalidItem)
	}
	if len(item.Value) > swarm.MaxValueSize {
		return nil, swarm.ErrValueTooBig
	}
	if item.Sequence < 1 || item.Sequence > maxSequence {
		return nil, fmt.Errorf("%w: sequence %d is outside 1..%d", ErrInvalidItem, item.Sequence, maxSequence)
	}
	if !item.Verify() {
		return nil, ErrBadSignature
	}
	target := itemTarget(item.Key, item.Salt)

	var text strings.Builder
	text.Grow(256)
	text.WriteString(itemMagic)
	text.WriteByte('\n')
	text.WriteString("target=")
	text.WriteString(hex.EncodeToString(target[:]))
	text.WriteString(" key=")
	text.WriteString(keys.EncodePublicKey(item.Key[:]))
	text.WriteString(" salt=")
	text.WriteString(encodeItemBase32(item.Salt))
	text.WriteString(" sequence=")
	text.WriteString(strconv.FormatInt(item.Sequence, 10))
	text.WriteString(" value=")
	text.WriteString(encodeItemBase32(item.Value))
	text.WriteString(" signature=")
	text.WriteString(encodeItemBase32(item.Signature[:]))
	text.WriteByte('\n')
	return []byte(text.String()), nil
}

// ParseItem decodes a version-1 ready-to-put item file, checks its target and
// verifies its BEP 44 signature. Unknown fields are ignored.
func ParseItem(data []byte) (Item, error) {
	if len(data) == 0 {
		return Item{}, fmt.Errorf("%w: empty file", ErrInvalidItem)
	}
	if len(data) > maxItemFileSize {
		return Item{}, fmt.Errorf("%w: file is too large", ErrInvalidItem)
	}
	if data[len(data)-1] != '\n' {
		return Item{}, fmt.Errorf("%w: no final LF", ErrInvalidItem)
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) != 3 || lines[2] != "" {
		return Item{}, fmt.Errorf("%w: want a version line and one field line", ErrInvalidItem)
	}
	if lines[0] != itemMagic {
		if strings.HasPrefix(lines[0], "trumpet-dht-item ") {
			return Item{}, fmt.Errorf("%w: %q", ErrItemVersion, lines[0])
		}
		return Item{}, fmt.Errorf("%w: first line is %q", ErrInvalidItem, lines[0])
	}

	fields := make(map[string]string)
	for _, part := range strings.Split(lines[1], " ") {
		if part == "" {
			return Item{}, fmt.Errorf("%w: empty field", ErrInvalidItem)
		}
		name, value, ok := strings.Cut(part, "=")
		if !ok || name == "" {
			return Item{}, fmt.Errorf("%w: %q is not name=value", ErrInvalidItem, part)
		}
		if _, exists := fields[name]; exists {
			return Item{}, fmt.Errorf("%w: duplicate field %q", ErrInvalidItem, name)
		}
		fields[name] = value
	}
	for _, name := range [...]string{"target", "key", "salt", "sequence", "value", "signature"} {
		if _, ok := fields[name]; !ok {
			return Item{}, fmt.Errorf("%w: missing %s", ErrInvalidItem, name)
		}
	}

	targetText := fields["target"]
	if len(targetText) != 2*sha1.Size || targetText != strings.ToLower(targetText) {
		return Item{}, fmt.Errorf("%w: target is not 40 lower-case hex characters", ErrInvalidItem)
	}
	targetBytes, err := hex.DecodeString(targetText)
	if err != nil {
		return Item{}, fmt.Errorf("%w: target: %v", ErrInvalidItem, err)
	}
	var target [sha1.Size]byte
	copy(target[:], targetBytes)

	public, err := keys.ParsePublicKey(fields["key"])
	if err != nil {
		return Item{}, fmt.Errorf("%w: key: %v", ErrInvalidItem, err)
	}
	var key [keys.PublicKeySize]byte
	copy(key[:], public)

	salt, err := decodeItemBase32(fields["salt"])
	if err != nil {
		return Item{}, fmt.Errorf("%w: salt: %v", ErrInvalidItem, err)
	}
	if len(salt) > swarm.MaxSaltSize {
		return Item{}, fmt.Errorf("%w: salt is %d bytes, want at most %d", ErrInvalidItem, len(salt), swarm.MaxSaltSize)
	}

	sequenceText := fields["sequence"]
	sequence, err := strconv.ParseInt(sequenceText, 10, 64)
	if err != nil || sequence < 1 || strconv.FormatInt(sequence, 10) != sequenceText {
		return Item{}, fmt.Errorf("%w: invalid sequence %q", ErrInvalidItem, sequenceText)
	}

	value, err := decodeItemBase32(fields["value"])
	if err != nil {
		return Item{}, fmt.Errorf("%w: value: %v", ErrInvalidItem, err)
	}
	if len(value) == 0 || len(value) > swarm.MaxValueSize {
		return Item{}, fmt.Errorf("%w: value is %d bytes, want 1..%d", ErrInvalidItem, len(value), swarm.MaxValueSize)
	}

	signatureBytes, err := decodeItemBase32Size(fields["signature"], keys.SignatureSize)
	if err != nil {
		return Item{}, fmt.Errorf("%w: signature: %v", ErrInvalidItem, err)
	}
	var signature [keys.SignatureSize]byte
	copy(signature[:], signatureBytes)

	if want := itemTarget(key, salt); !bytes.Equal(target[:], want[:]) {
		return Item{}, ErrItemTarget
	}

	item := Item{Key: key, Salt: salt, Sequence: sequence, Value: value, Signature: signature}
	if !item.Verify() {
		return Item{}, ErrBadSignature
	}
	return item, nil
}

// SaveItem writes item to path as a version-1 ready-to-put item file,
// replacing an earlier held item. The write stays at the path the caller
// supplies; confining it to the data directory is the caller's job.
func SaveItem(path string, item Item) error {
	data, err := MarshalItem(item)
	if err != nil {
		return err
	}
	return writeItemFile(path, data)
}

// LoadItem reads a version-1 ready-to-put item file, checks its target and
// verifies its signature.
func LoadItem(path string) (Item, error) {
	// A symbolic link can name a file outside the work directory. Only a
	// regular cache file is read.
	info, err := os.Lstat(path)
	if err != nil {
		return Item{}, err
	}
	if !info.Mode().IsRegular() {
		return Item{}, fmt.Errorf("feed: item file %q is not a regular file", path)
	}
	return loadCheckedItem(path, info)
}

// loadCheckedItem opens path and reads it only if it is still the regular
// file that checked describes. The path can be swapped after the check:
// O_NONBLOCK keeps a FIFO from blocking the open until a writer appears, and
// SameFile refuses a symbolic link to another file.
func loadCheckedItem(path string, checked os.FileInfo) (Item, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Item{}, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return Item{}, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(checked, info) {
		return Item{}, fmt.Errorf("feed: item file %q is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxItemFileSize+1))
	if err != nil {
		return Item{}, err
	}
	if len(data) > maxItemFileSize {
		return Item{}, fmt.Errorf("%w: file is too large", ErrInvalidItem)
	}
	return ParseItem(data)
}

// SaveRecord writes a held DHT record as a ready-to-put item file.
func SaveRecord(path string, record Record) error {
	return SaveItem(path, record.Item)
}

// LoadRecord reads a ready-to-put item file and parses it as a DHT record.
func LoadRecord(path string) (Record, error) {
	item, err := LoadItem(path)
	if err != nil {
		return Record{}, err
	}
	return ParseRecord(item)
}

// writeItemFile writes the item file. The held record is a rebuildable
// cache, so a torn write costs a refetch, not a key or a timer.
func writeItemFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
