package store

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// Resolve resolves a relative path inside the data directory. It fails when
// the lexical path escapes, or when an existing symbolic link would take the
// result outside the data directory. A dangling symbolic link is also refused.
func (s *Store) Resolve(relative string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return "", err
	}
	return resolvePath(s.root, relative)
}

// MarkerPath returns the marker file's path.
func (s *Store) MarkerPath() (string, error) { return s.Resolve(MarkerName) }

// LockPath returns the lock file's path.
func (s *Store) LockPath() (string, error) { return s.Resolve(LockName) }

// ClientIDPath returns the durable client-ID file's path.
func (s *Store) ClientIDPath() (string, error) { return s.Resolve("client-id") }

// FirstSeenPath returns the durable first-seen log's path.
func (s *Store) FirstSeenPath() (string, error) { return s.Resolve("first-seen") }

// DropsPath returns the durable local-drop list's path.
func (s *Store) DropsPath() (string, error) { return s.Resolve("drops") }

// DropsBlockedPath returns the fail-closed drop-list latch's path.
func (s *Store) DropsBlockedPath() (string, error) { return s.Resolve("drops.blocked") }

// EvictionsPath returns the durable eviction ledger's path.
func (s *Store) EvictionsPath() (string, error) { return s.Resolve("evictions") }

// StatePath returns the global state-cache path.
func (s *Store) StatePath() (string, error) { return s.Resolve("state") }

// StateTempPath returns the temporary path used for an atomic state replace.
func (s *Store) StateTempPath() (string, error) { return s.Resolve("state.tmp") }

// ControlDir returns the short-lived command-handoff folder.
func (s *Store) ControlDir() (string, error) { return s.Resolve("control") }

// ControlRequestPath returns a command request's path.
func (s *Store) ControlRequestPath(token string) (string, error) {
	if !validPathComponent(token) {
		return "", fmt.Errorf("%w: invalid control token", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("control", token+".request"))
}

// ControlAckPath returns a command acknowledgement's path.
func (s *Store) ControlAckPath(token string) (string, error) {
	if !validPathComponent(token) {
		return "", fmt.Errorf("%w: invalid control token", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("control", token+".ack"))
}

// TorrentsDir returns the shared public torrent-metadata folder.
func (s *Store) TorrentsDir() (string, error) { return s.Resolve("torrents") }

// TorrentPath returns a dataset's public torrent-metadata path.
func (s *Store) TorrentPath(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	return s.Resolve(filepath.Join("torrents", datasetID+".torrent"))
}

// PartialDir returns a dataset's in-progress download folder.
func (s *Store) PartialDir(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	return s.Resolve(filepath.Join("partial", datasetID))
}

// QuarantineDir returns a dataset's quarantined payload folder.
func (s *Store) QuarantineDir(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	return s.Resolve(filepath.Join("quarantine", datasetID))
}

// QuarantineManifestPath returns a quarantined dataset's manifest path.
func (s *Store) QuarantineManifestPath(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	return s.Resolve(filepath.Join("quarantine", datasetID, "manifest"))
}

// QuarantineFilePath returns a file's path inside a quarantined dataset.
func (s *Store) QuarantineFilePath(datasetID, fileHash string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	if !validFileHash(fileHash) {
		return "", fmt.Errorf("%w: invalid file hash", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("quarantine", datasetID, fileHash[:2], fileHash))
}

// DatasetDir returns an active dataset's folder. A dataset ID is exactly 40
// lower-case hexadecimal characters, so it cannot contain a path separator.
func (s *Store) DatasetDir(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	return s.Resolve(datasetID)
}

// DatasetManifestPath returns an active dataset's manifest path.
func (s *Store) DatasetManifestPath(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	return s.Resolve(filepath.Join(datasetID, "manifest"))
}

// DatasetWholesPath returns an active dataset's wholes-file path.
func (s *Store) DatasetWholesPath(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	return s.Resolve(filepath.Join(datasetID, "wholes"))
}

// DatasetFilePath returns the stored path for a file's SHA-256 hash.
func (s *Store) DatasetFilePath(datasetID, fileHash string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	if !validFileHash(fileHash) {
		return "", fmt.Errorf("%w: invalid file hash", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join(datasetID, fileHash[:2], fileHash))
}

// FeedsDir returns the parent folder for all followed feeds.
func (s *Store) FeedsDir() (string, error) { return s.Resolve("feeds") }

// FeedDir returns one followed feed's folder.
//
// TOOT-19 fixes the full feed-address grammar. Until then the store requires
// one safe path component, as TOOT-40 specifies.
func (s *Store) FeedDir(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("feeds", feedAddress))
}

// IndexDir returns the feed's index area: one folder per index version and
// the current-index pointer. It is not itself an index torrent payload.
func (s *Store) IndexDir(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("feeds", feedAddress, "index"))
}

// IndexTorrentPath returns the feed's cached metadata path for the index
// version named by the current-index pointer.
func (s *Store) IndexTorrentPath(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("feeds", feedAddress, "index.torrent"))
}

// FeedStatePath returns the feed's state-cache path.
func (s *Store) FeedStatePath(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("feeds", feedAddress, "state"))
}

// FeedStateTempPath returns the temporary path for an atomic feed-state replace.
func (s *Store) FeedStateTempPath(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("feeds", feedAddress, "state.tmp"))
}

// DHTRecordPath returns the feed's last verified DHT-record path.
func (s *Store) DHTRecordPath(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("feeds", feedAddress, "dht-record"))
}

// KeyStatementsDir returns the feed's verified key-statement folder.
func (s *Store) KeyStatementsDir(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("feeds", feedAddress, "key-statements"))
}

// KeyStatementPath returns one verified key statement's path.
func (s *Store) KeyStatementPath(feedAddress, statementHash string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validPathComponent(statementHash) {
		return "", fmt.Errorf("%w: invalid statement hash", ErrInvalidPath)
	}
	return s.Resolve(filepath.Join("feeds", feedAddress, "key-statements", statementHash))
}

// ValidDatasetID reports whether id is a version-1 BitTorrent info hash in the
// canonical form used by the layout: 40 lower-case hexadecimal characters.
func ValidDatasetID(id string) bool {
	if len(id) != 40 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validFileHash(hash string) bool {
	if len(hash) != 64 {
		return false
	}
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validPathComponent(component string) bool {
	if component == "" || component == "." || component == ".." {
		return false
	}
	for i := 0; i < len(component); i++ {
		c := component[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	if runtime.GOOS == "windows" {
		base := strings.ToUpper(strings.SplitN(component, ".", 2)[0])
		switch base {
		case "CON", "PRN", "AUX", "NUL",
			"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
			"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
			return false
		}
	}
	return true
}

func invalidDatasetIDError(id string) error {
	return fmt.Errorf("%w: %q is not 40 lower-case hexadecimal characters", ErrInvalidDatasetID, id)
}

// resolvePath is the single confinement function used by Store.Resolve and by
// Open before a Store exists. Every store write and delete goes through it.
func resolvePath(root, relative string) (string, error) {
	if relative == "" {
		return "", fmt.Errorf("%w: the relative path is empty", ErrInvalidPath)
	}
	if strings.IndexByte(relative, 0) >= 0 {
		return "", fmt.Errorf("%w: the path contains NUL", ErrInvalidPath)
	}
	if filepath.IsAbs(relative) || filepath.VolumeName(relative) != "" || hasPortableAbsoluteForm(relative) {
		return "", fmt.Errorf("%w: %q is absolute", ErrOutside, relative)
	}
	if startsWithParent(relative) {
		return "", fmt.Errorf("%w: %q escapes through a parent directory", ErrOutside, relative)
	}

	clean := filepath.Clean(relative)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q escapes through a parent directory", ErrOutside, relative)
	}

	candidate := filepath.Join(root, clean)
	if !pathWithin(root, candidate) {
		return "", fmt.Errorf("%w: %q", ErrOutside, relative)
	}
	resolved, err := resolveWithMissing(candidate)
	if err != nil {
		return "", fmt.Errorf("%w: %q cannot be resolved safely: %v", ErrOutside, relative, err)
	}
	if !pathWithin(root, resolved) {
		return "", fmt.Errorf("%w: %q resolves to %s", ErrOutside, relative, resolved)
	}
	return resolved, nil
}

func hasPortableAbsoluteForm(path string) bool {
	if path == "" {
		return false
	}
	if path[0] == '/' || path[0] == '\\' {
		return true
	}
	// A drive prefix is absolute or drive-relative on Windows. Refuse it on
	// every target so a path can never change meaning when moved between them.
	return len(path) >= 2 && path[1] == ':' &&
		((path[0] >= 'a' && path[0] <= 'z') || (path[0] >= 'A' && path[0] <= 'Z'))
}

func startsWithParent(path string) bool {
	return path == ".." || strings.HasPrefix(path, "../") || strings.HasPrefix(path, `..\`)
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
