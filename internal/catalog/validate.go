package catalog

import (
	"bytes"
	"fmt"
	"os"
	"strconv"

	"github.com/TheHRP/trumpet/internal/dataset"
)

// ValidateCollection applies the index's version-1 collection-name rule to an
// ordinary collection. The reserved catalog collection is refused: ordinary
// data may not use it.
func ValidateCollection(name string) error {
	return validateCollection(name, false)
}

// ValidCollection reports whether name is an ordinary collection name.
func ValidCollection(name string) bool { return ValidateCollection(name) == nil }

func validateCollection(name string, allowCatalog bool) error {
	if len(name) < 1 || len(name) > 248 {
		return fmt.Errorf("collection name length must be 1 through 248 bytes")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("collection name %q is not a safe path segment", name)
	}
	if name == Collection && !allowCatalog {
		return ErrCatalogRecursion
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x21 || c > 0x7e || c == '=' || c == '/' || c == '\\' {
			return fmt.Errorf("collection name byte %d is not allowed", i+1)
		}
	}
	return nil
}

// ValidateDatasetName checks the version-1 torrent name form:
// collection, one hyphen and six digits from 000001 through 999999.
func ValidateDatasetName(name, collection string) error {
	if err := validateCollection(collection, true); err != nil {
		return err
	}
	gotCollection, _, err := SplitTorrentName(name)
	if err != nil {
		return err
	}
	if gotCollection != collection {
		return fmt.Errorf("torrent name %q does not belong to collection %q", name, collection)
	}
	return nil
}

// ValidDatasetName reports whether name is collection's canonical torrent
// name.
func ValidDatasetName(name, collection string) bool {
	return ValidateDatasetName(name, collection) == nil
}

// SplitTorrentName splits the final -NNNNNN from a torrent name and returns
// its collection and sequence number. A collection may itself end in digits
// or hyphens, so the final seven bytes are always the sequence.
func SplitTorrentName(name string) (collection string, sequence int, err error) {
	if len(name) < len("-000001") {
		return "", 0, fmt.Errorf("torrent name %q is too short", name)
	}
	sequenceText := name[len(name)-6:]
	collection = name[:len(name)-7]
	if name[len(name)-7] != '-' {
		return "", 0, fmt.Errorf("torrent name %q lacks the sequence hyphen", name)
	}
	if err := validateCollection(collection, true); err != nil {
		return "", 0, fmt.Errorf("torrent name %q: %w", name, err)
	}
	for i := 0; i < len(sequenceText); i++ {
		if sequenceText[i] < '0' || sequenceText[i] > '9' {
			return "", 0, fmt.Errorf("torrent name %q has a non-decimal sequence", name)
		}
	}
	sequence, err = strconv.Atoi(sequenceText)
	if err != nil || sequence < 1 || sequence > 999999 {
		return "", 0, fmt.Errorf("torrent name %q has an invalid sequence", name)
	}
	return collection, sequence, nil
}

// TorrentName forms collection's sequence-numbered torrent name.
func TorrentName(collection string, sequence int) (string, error) {
	if err := ValidateCollection(collection); err != nil {
		return "", err
	}
	if sequence < 1 || sequence > 999999 {
		return "", fmt.Errorf("sequence %d is outside 1..999999", sequence)
	}
	return fmt.Sprintf("%s-%06d", collection, sequence), nil
}

func validateEntries(entries []dataset.Entry, kind string) error {
	// WriteManifest validates hashes and the line-level escapes. Then apply
	// the reader's path rules to the producer too: a catalog must never be
	// written with a path that Read has to refuse.
	var buffer bytes.Buffer
	if err := dataset.WriteManifest(&buffer, entries); err != nil {
		return err
	}
	for i, entry := range entries {
		if err := dataset.ValidatePath(entry.Path); err != nil {
			return &dataset.LineError{Kind: kind, Line: i + 1, Err: err}
		}
	}
	return nil
}

func entriesBytes(entries []dataset.Entry) ([]byte, error) {
	var buffer bytes.Buffer
	if err := dataset.WriteManifest(&buffer, entries); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func validateRawEntries(data []byte, kind string) error {
	if kind == "wholes" {
		_, err := dataset.ReadWholes(bytes.NewReader(data))
		return err
	}
	_, err := dataset.ReadManifest(bytes.NewReader(data))
	return err
}

func describeDataset(d Dataset) (collection string, manifest, wholes []byte, err error) {
	collection = d.Collection
	if collection == "" {
		collection, _, err = SplitTorrentName(d.Name)
		if err != nil {
			return "", nil, nil, err
		}
	}
	if err := validateCollection(collection, false); err != nil {
		return "", nil, nil, err
	}
	if err := ValidateDatasetName(d.Name, collection); err != nil {
		return "", nil, nil, err
	}

	manifest, err = sourceBytes(d.ManifestBytes, d.ManifestFile, d.Manifest, "manifest")
	if err != nil {
		return "", nil, nil, err
	}
	wholes, err = sourceBytes(d.WholesBytes, d.WholesFile, d.Wholes, "wholes")
	if err != nil {
		return "", nil, nil, err
	}
	return collection, manifest, wholes, nil
}

func sourceBytes(raw []byte, path string, entries []dataset.Entry, kind string) ([]byte, error) {
	sources := 0
	if len(raw) != 0 {
		sources++
	}
	if path != "" {
		sources++
	}
	if len(entries) != 0 {
		sources++
	}
	if sources > 1 {
		return nil, fmt.Errorf("more than one %s source", kind)
	}

	switch {
	case path != "":
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s source: %w", kind, err)
		}
		if err := validateRawEntries(data, kind); err != nil {
			return nil, fmt.Errorf("invalid %s source %s: %w", kind, path, err)
		}
		return data, nil
	case len(raw) != 0:
		if err := validateRawEntries(raw, kind); err != nil {
			return nil, fmt.Errorf("invalid %s source: %w", kind, err)
		}
		return append([]byte(nil), raw...), nil
	default:
		if err := validateEntries(entries, kind); err != nil {
			return nil, err
		}
		return entriesBytes(entries)
	}
}
