package index

import (
	"bytes"
	"crypto/ed25519"
	"fmt"
	"strconv"
	"strings"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	entryMagic       = "trumpet-entry 1"
	entryMagicPrefix = "trumpet-entry "
)

// ParseEntry parses one complete entry: its magic line, body line and all
// signature lines. For convenience it also accepts exactly one body line
// (with or without its final LF), which is equivalent to ParseBodyLine.
// Syntax errors are fatal. Field-validity errors and unknown kinds are not:
// the returned Entry keeps the exact bytes so the caller can still check its
// signature and carry it in a chain. Call Validate to inspect those semantic
// failures.
func ParseEntry(data []byte) (Entry, error) {
	if !bytes.HasPrefix(data, []byte(entryMagicPrefix)) {
		line := bytes.TrimSuffix(data, []byte{'\n'})
		if !bytes.Contains(line, []byte{'\n'}) {
			return parseBodyLine(line)
		}
	}
	return parseEntryBlock(data)
}

func parseEntryBlock(data []byte) (Entry, error) {
	if len(data) == 0 {
		return Entry{}, fmt.Errorf("%w: empty entry", ErrEntryFormat)
	}
	if data[len(data)-1] != '\n' {
		return Entry{}, fmt.Errorf("%w: no final LF", ErrEntryFormat)
	}
	for i, b := range data {
		if b == '\n' {
			continue
		}
		if b < 0x20 || b > 0x7e {
			return Entry{}, fmt.Errorf("%w: byte %d is not printable ASCII", ErrEntryFormat, i)
		}
	}

	lines := strings.Split(string(data[:len(data)-1]), "\n")
	if len(lines) < 2 {
		return Entry{}, fmt.Errorf("%w: an entry has a magic line and a body line", ErrEntryFormat)
	}
	for i, line := range lines {
		if line == "" {
			return Entry{}, fmt.Errorf("%w: blank line %d", ErrEntryFormat, i+1)
		}
		if strings.HasSuffix(line, " ") {
			return Entry{}, fmt.Errorf("%w: trailing space on line %d", ErrEntryFormat, i+1)
		}
	}

	if lines[0] != entryMagic {
		if strings.HasPrefix(lines[0], entryMagicPrefix) {
			return Entry{}, fmt.Errorf("%w: %q", ErrEntryVersion, lines[0])
		}
		return Entry{}, fmt.Errorf("%w: first line is %q", ErrEntryFormat, lines[0])
	}
	if len(lines[1])+1 > MaxBodyLineBytes {
		return Entry{}, fieldError("body line", ErrBodyLineTooLong)
	}

	firstLF := bytes.IndexByte(data, '\n')
	secondLF := bytes.IndexByte(data[firstLF+1:], '\n')
	if firstLF < 0 || secondLF < 0 {
		return Entry{}, fmt.Errorf("%w: missing body line", ErrEntryFormat)
	}
	secondLF += firstLF + 1
	body := append([]byte(nil), data[:secondLF+1]...)

	fields, err := parseEntryFields(lines[1])
	if err != nil {
		return Entry{}, err
	}

	entry := Entry{
		Version: EntryVersion,
		Fields:  append([]Field(nil), fields...),
		raw:     append([]byte(nil), data...),
		body:    body,
		parsed:  true,
	}
	entry.RawFields = append([]Field(nil), fields...)
	entry.applyFields()

	for _, line := range lines[2:] {
		if !strings.HasPrefix(line, "signature ") {
			return Entry{}, fmt.Errorf("%w: line after body is not a signature", ErrEntryFormat)
		}
		entry.Signatures = append(entry.Signatures, parseSignatureLine(line, body))
	}
	entry.markDuplicateSigners()
	return entry, nil
}

// ParseEntryBlock is an alias for ParseEntry.
func ParseEntryBlock(data []byte) (Entry, error) { return ParseEntry(data) }

// Parse is an alias for ParseEntry.
func Parse(data []byte) (Entry, error) { return ParseEntry(data) }

// ParseBody parses an entry's exact body bytes (magic line and body line).
// It is equivalent to ParseEntry for bytes with no signature lines.
func ParseBody(data []byte) (Entry, error) { return ParseEntry(data) }

// ParseBodyLine parses one body line, with or without its terminating LF.
// The returned Entry has no signature lines; its body still includes the
// magic line because that is what signatures and the entry hash cover.
func ParseBodyLine(line []byte) (Entry, error) {
	line = append([]byte(nil), line...)
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	if bytes.Contains(line, []byte{'\n'}) {
		return Entry{}, fmt.Errorf("%w: expected one body line", ErrEntryFormat)
	}
	if len(line)+1 > MaxBodyLineBytes {
		return Entry{}, fieldError("body line", ErrBodyLineTooLong)
	}
	data := make([]byte, 0, len(entryMagic)+1+len(line)+1)
	data = append(data, entryMagic...)
	data = append(data, '\n')
	data = append(data, line...)
	data = append(data, '\n')
	return parseEntryBlock(data)
}

func parseBodyLine(line []byte) (Entry, error) {
	line = append([]byte(nil), line...)
	if bytes.Contains(line, []byte{'\n'}) {
		return Entry{}, fmt.Errorf("%w: expected one body line", ErrEntryFormat)
	}
	if len(line)+1 > MaxBodyLineBytes {
		return Entry{}, fieldError("body line", ErrBodyLineTooLong)
	}
	data := make([]byte, 0, len(entryMagic)+1+len(line)+1)
	data = append(data, entryMagic...)
	data = append(data, '\n')
	data = append(data, line...)
	data = append(data, '\n')
	return parseEntryBlock(data)
}

// ParseLine is an alias for ParseBodyLine.
func ParseLine(line []byte) (Entry, error) { return ParseBodyLine(line) }

// ParseEntryLine is an alias for ParseBodyLine.
func ParseEntryLine(line []byte) (Entry, error) { return ParseBodyLine(line) }

func parseEntryFields(line string) ([]Field, error) {
	if line == "" {
		return nil, fmt.Errorf("%w: empty body line", ErrEntryFormat)
	}
	parts := strings.Split(line, " ")
	fields := make([]Field, 0, len(parts))
	for i, part := range parts {
		if part == "" {
			return nil, fmt.Errorf("%w: empty field at position %d", ErrEntryFormat, i+1)
		}
		name, value, ok := strings.Cut(part, "=")
		if !ok || name == "" || value == "" {
			return nil, fmt.Errorf("%w: field %d is not name=value", ErrEntryFormat, i+1)
		}
		if !validFieldName(name) {
			return nil, fmt.Errorf("%w: invalid field name %q", ErrEntryFormat, name)
		}
		if !validFieldValue(value) {
			return nil, fmt.Errorf("%w: invalid value for field %q", ErrEntryFormat, name)
		}
		fields = append(fields, Field{Name: name, Value: value})
	}
	return fields, nil
}

func (e *Entry) applyFields() {
	kindText := ""
	for _, field := range e.Fields {
		switch field.Name {
		case "previous":
			if e.Previous == "" {
				e.Previous = field.Value
			}
		case "kind":
			if kindText == "" {
				kindText = field.Value
			}
		}
	}
	e.RawKind = kindText

	if kindText == "" {
		e.Kind = ""
		return
	}
	kind := Kind(kindText)
	if !kind.Known() {
		e.Kind = KindUnknown
		e.UnknownKind = true
		e.Unknown = true
		e.ExtraFields = unknownFieldsFor(e.Fields, KindUnknown)
		return
	}
	e.Kind = kind
	e.ExtraFields = unknownFieldsFor(e.Fields, kind)

	seen := make(map[string]bool, len(e.Fields))
	for _, field := range e.Fields {
		if seen[field.Name] {
			continue
		}
		seen[field.Name] = true
		switch field.Name {
		case "dataset":
			if kind == KindAdd || kind == KindRetire || kind == KindDelete {
				e.DatasetID = field.Value
			}
		case "name":
			if kind == KindAdd {
				e.Name = field.Value
			}
		case "size":
			if kind == KindAdd {
				if size, err := strconv.ParseInt(field.Value, 10, 64); err == nil {
					e.Size = size
				}
			}
		case "collection":
			if kind == KindAdd {
				e.Collection = field.Value
			}
		case "weight":
			if kind == KindAdd {
				if weight, err := strconv.ParseInt(field.Value, 10, 64); err == nil {
					e.Weight = weight
				}
			}
		case "entry":
			if kind == KindVoid {
				e.Target = field.Value
				e.TargetHash = field.Value
			}
		}
	}
}

func unknownFieldsFor(fields []Field, kind Kind) []Field {
	known := knownFieldNames(kind)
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

func parseSignatureLine(line string, body []byte) Signature {
	signature := Signature{Raw: line}
	parts := strings.Split(line, " ")
	if len(parts) != 3 || parts[0] != "signature" || parts[1] == "" || parts[2] == "" {
		signature.Err = ErrSignatureFormat
		return signature
	}
	signature.SignerText = parts[1]
	signature.SignatureText = parts[2]

	public, err := keys.ParsePublicKey(parts[1])
	if err != nil {
		signature.Err = fmt.Errorf("%w: %v", ErrSignerEncoding, err)
		return signature
	}
	value, err := decodeEntryBase32(parts[2], keys.SignatureSize)
	if err != nil {
		signature.Err = fmt.Errorf("%w: %v", ErrSignatureEncoding, err)
		return signature
	}
	signature.Signer = append(ed25519.PublicKey(nil), public...)
	signature.PublicKey = append(ed25519.PublicKey(nil), public...)
	signature.Value = append([]byte(nil), value...)
	signature.Bytes = append([]byte(nil), value...)
	if !keys.Verify(public, body, value) {
		signature.Err = ErrInvalidSignature
		return signature
	}
	signature.Valid = true
	return signature
}

func (e *Entry) markDuplicateSigners() {
	seen := make(map[string]bool, len(e.Signatures))
	for i := range e.Signatures {
		signer := e.Signatures[i].key()
		if len(signer) == 0 {
			continue
		}
		id := string(signer)
		if seen[id] {
			e.Signatures[i].Duplicate = true
			continue
		}
		seen[id] = true
	}
}

// Valid reports whether the signature line verified when parsed and was not
// a repeated signer.
func (s Signature) Verifies() bool {
	return s.Err == nil && s.Valid && !s.Duplicate
}
