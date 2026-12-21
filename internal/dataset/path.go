package dataset

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ValidatePath applies the target-independent path rules to a manifest path.
// It refuses absolute names, drive prefixes, traversal, empty elements, NUL
// bytes and backslashes. The last rule keeps a restored name from changing
// meaning on a platform where '\\' is a separator.
func ValidatePath(path string) error {
	switch {
	case path == "":
		return &PathError{Path: path, Reason: "empty path"}
	case strings.IndexByte(path, 0) >= 0:
		return &PathError{Path: path, Reason: "NUL byte"}
	case strings.Contains(path, `\`):
		return &PathError{Path: path, Reason: "backslash is not portable"}
	case hasDrivePrefix(path):
		return &PathError{Path: path, Reason: "drive-letter prefix"}
	case strings.HasPrefix(path, "/"):
		return &PathError{Path: path, Reason: "absolute path"}
	}

	for _, element := range strings.Split(path, "/") {
		switch element {
		case "":
			return &PathError{Path: path, Reason: "empty path element"}
		case ".":
			return &PathError{Path: path, Reason: "'.' path element"}
		case "..":
			return &PathError{Path: path, Reason: "'..' path element"}
		}
	}
	return nil
}

func hasDrivePrefix(path string) bool {
	return len(path) >= 2 && path[1] == ':' &&
		((path[0] >= 'a' && path[0] <= 'z') || (path[0] >= 'A' && path[0] <= 'Z'))
}

// SafeJoin joins a destination directory and a manifest path. It refuses an
// unsafe manifest path and verifies lexical containment after cleaning. The
// returned path is never outside destination. Callers must still avoid
// walking through symbolic links when they create directories or files.
func SafeJoin(destination, path string) (string, error) {
	if destination == "" {
		return "", errors.New("dataset: empty destination")
	}
	if err := ValidatePath(path); err != nil {
		return "", err
	}

	destination = filepath.Clean(destination)
	joined := filepath.Join(destination, filepath.FromSlash(path))
	rel, err := filepath.Rel(destination, joined)
	if err != nil {
		return "", fmt.Errorf("dataset: join %q: %w", path, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", &PathError{Path: path, Reason: "escapes destination"}
	}
	return joined, nil
}
