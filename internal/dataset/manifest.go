// Package dataset packs directory trees into datasets, reads and writes the
// text files inside one, and makes the public BitTorrent v1 torrent whose
// info hash is the dataset ID.
//
// Manifests and wholes files use the sha256sum line format. Paths are
// restored only after they pass the target-independent safety rules, because
// a manifest can arrive from the network.
package dataset

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

const sha256HexLength = 64

var (
	// ErrInvalidManifest marks a line that is not in sha256sum format.
	ErrInvalidManifest = errors.New("invalid manifest")
	// ErrUnsafePath marks a path that cannot be restored safely on every
	// supported target.
	ErrUnsafePath = errors.New("unsafe path")
)

// Entry is one manifest line: the SHA-256 of a file and its path relative to
// the collection root. Hash is lower-case hexadecimal. Path holds the
// unescaped name bytes.
type Entry struct {
	Hash string
	Path string
}

// LineError reports a bad line in a manifest or wholes file.
type LineError struct {
	Kind string
	Line int
	Err  error
}

func (e *LineError) Error() string {
	kind := e.Kind
	if kind == "" {
		kind = "manifest"
	}
	return fmt.Sprintf("%s line %d: %v", kind, e.Line, e.Err)
}

// Unwrap returns the underlying format or path error.
func (e *LineError) Unwrap() error { return e.Err }

// PathError reports a manifest path that cannot be restored safely.
type PathError struct {
	Path   string
	Reason string
}

func (e *PathError) Error() string {
	return fmt.Sprintf("%v %q: %s", ErrUnsafePath, e.Path, e.Reason)
}

// Unwrap makes every path refusal match ErrUnsafePath.
func (e *PathError) Unwrap() error { return ErrUnsafePath }

// WriteManifest writes entries in the order and escaping of sha256sum. It
// sorts a copy of entries by unescaped path bytes, then by hash, as the
// dataset format requires; the caller's slice is not changed.
//
// The writer encodes names such as a literal backslash that the safe reader
// refuses during restoration. A producer of a manifest must validate paths
// with ValidatePath first.
func WriteManifest(w io.Writer, entries []Entry) error {
	return writeEntries(w, entries)
}

// ReadManifest reads a manifest and enforces the path safety rules. A
// refusal is a *LineError wrapping ErrUnsafePath.
func ReadManifest(r io.Reader) ([]Entry, error) {
	return readEntries(r, "manifest", true)
}

// WriteWholes writes a wholes file. Its format is the manifest format.
func WriteWholes(w io.Writer, entries []Entry) error {
	return writeEntries(w, entries)
}

// ReadWholes reads a wholes file and enforces the same path safety rules as
// ReadManifest. The wholes path is the original path, not a part path.
func ReadWholes(r io.Reader) ([]Entry, error) {
	return readEntries(r, "wholes", true)
}

func writeEntries(w io.Writer, entries []Entry) error {
	if w == nil {
		return errors.New("dataset: nil writer")
	}

	ordered := append([]Entry(nil), entries...)
	for i, entry := range ordered {
		if !validHash(entry.Hash) {
			return fmt.Errorf("dataset: entry %d: invalid SHA-256 %q", i, entry.Hash)
		}
		if entry.Path == "" {
			return fmt.Errorf("dataset: entry %d: %w: empty path", i, ErrUnsafePath)
		}
		if strings.IndexByte(entry.Path, 0) >= 0 {
			return fmt.Errorf("dataset: entry %d: %w: NUL byte", i, ErrUnsafePath)
		}
		if strings.IndexByte(entry.Path, '\r') >= 0 {
			return fmt.Errorf("dataset: entry %d: %w: carriage return", i, ErrInvalidManifest)
		}
	}

	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Path != ordered[j].Path {
			return ordered[i].Path < ordered[j].Path
		}
		return ordered[i].Hash < ordered[j].Hash
	})

	bw := bufio.NewWriter(w)
	for _, entry := range ordered {
		escape := strings.ContainsAny(entry.Path, "\\\n")
		if escape {
			// GNU sha256sum marks an escaped name with a backslash before
			// the hash. The marker is not part of the hash or the name.
			_, _ = bw.WriteString("\\")
		}
		_, _ = bw.WriteString(entry.Hash)
		_, _ = bw.WriteString("  ")
		if escape {
			writeEscapedPath(bw, entry.Path)
		} else {
			_, _ = bw.WriteString(entry.Path)
		}
		_ = bw.WriteByte('\n')
	}
	return bw.Flush()
}

func writeEscapedPath(w *bufio.Writer, path string) {
	for i := 0; i < len(path); i++ {
		switch path[i] {
		case '\\':
			_, _ = w.WriteString(`\\`)
		case '\n':
			_, _ = w.WriteString(`\n`)
		default:
			_ = w.WriteByte(path[i])
		}
	}
}

func readEntries(r io.Reader, kind string, validatePaths bool) ([]Entry, error) {
	if r == nil {
		return nil, errors.New("dataset: nil reader")
	}

	br := bufio.NewReader(r)
	var entries []Entry
	for lineNumber := 1; ; lineNumber++ {
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, &LineError{Kind: kind, Line: lineNumber, Err: err}
		}
		if len(line) == 0 && errors.Is(err, io.EOF) {
			break
		}

		terminated := line[len(line)-1] == '\n'
		if terminated {
			line = line[:len(line)-1]
		}

		entry, parseErr := parseLine(line)
		if parseErr != nil {
			return nil, &LineError{Kind: kind, Line: lineNumber, Err: parseErr}
		}
		if validatePaths {
			if pathErr := ValidatePath(entry.Path); pathErr != nil {
				return nil, &LineError{Kind: kind, Line: lineNumber, Err: pathErr}
			}
		}
		entries = append(entries, entry)

		if errors.Is(err, io.EOF) {
			break
		}
	}
	return entries, nil
}

func parseLine(line string) (Entry, error) {
	if line == "" {
		return Entry{}, fmt.Errorf("%w: empty line", ErrInvalidManifest)
	}
	if strings.IndexByte(line, '\r') >= 0 {
		return Entry{}, fmt.Errorf("%w: carriage return", ErrInvalidManifest)
	}

	escaped := line[0] == '\\'
	if escaped {
		line = line[1:]
	}
	if len(line) < sha256HexLength+2 {
		return Entry{}, fmt.Errorf("%w: short line", ErrInvalidManifest)
	}

	hash := line[:sha256HexLength]
	if !validHash(hash) {
		return Entry{}, fmt.Errorf("%w: invalid SHA-256", ErrInvalidManifest)
	}
	marker := line[sha256HexLength : sha256HexLength+2]
	if marker != "  " && marker != " *" {
		return Entry{}, fmt.Errorf("%w: invalid mode marker", ErrInvalidManifest)
	}

	path := line[sha256HexLength+2:]
	if escaped {
		unescaped, err := unescapePath(path)
		if err != nil {
			return Entry{}, err
		}
		path = unescaped
	}
	return Entry{Hash: hash, Path: path}, nil
}

func unescapePath(path string) (string, error) {
	var b strings.Builder
	b.Grow(len(path))
	for i := 0; i < len(path); i++ {
		if path[i] != '\\' {
			b.WriteByte(path[i])
			continue
		}
		if i+1 >= len(path) {
			return "", fmt.Errorf("%w: truncated escape", ErrInvalidManifest)
		}
		i++
		switch path[i] {
		case '\\':
			b.WriteByte('\\')
		case 'n':
			b.WriteByte('\n')
		default:
			return "", fmt.Errorf("%w: unknown escape \\%c", ErrInvalidManifest, path[i])
		}
	}
	return b.String(), nil
}

func validHash(hash string) bool {
	if len(hash) != sha256HexLength {
		return false
	}
	for i := 0; i < len(hash); i++ {
		if (hash[i] < '0' || hash[i] > '9') && (hash[i] < 'a' || hash[i] > 'f') {
			return false
		}
	}
	return true
}
