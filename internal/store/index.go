package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// CurrentIndexName is the file inside the feed's index area that names
	// the verified index version currently in use. It is replaced atomically
	// only after a candidate has passed every check.
	CurrentIndexName = "current"
	// CurrentIndexTempName is the temporary file used for that atomic
	// replacement. It lives in the same directory so the rename is atomic.
	CurrentIndexTempName = "current.tmp"

	currentIndexHeader = "trumpet-index-pointer 1"
)

// ErrInvalidIndexInfoHash means an index info hash is not 40 lower-case
// hexadecimal characters.
var ErrInvalidIndexInfoHash = errors.New("invalid index info hash")

func validIndexInfoHash(infoHash string) bool {
	return ValidDatasetID(infoHash)
}

func indexInfoHashError(infoHash string) error {
	return fmt.Errorf("%w: %q is not 40 lower-case hexadecimal characters", ErrInvalidIndexInfoHash, infoHash)
}

func validLowerHex20(text string) bool {
	if len(text) != 40 {
		return false
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// confinedDirectory resolves a directory inside the data directory and
// refuses a symbolic link or a resolved path that differs from the lexical
// path. It is the index-side counterpart of the dataset delete confinement:
// a planted link cannot redirect a write, rename or removal to another
// folder.
func (s *Store) confinedDirectory(relative string, mustExist bool) (string, error) {
	lexical := filepath.Join(s.root, filepath.FromSlash(relative))
	info, err := os.Lstat(lexical)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %s is a symbolic link", ErrOutside, relative)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%w: %s is not a directory", ErrInvalidPath, relative)
		}
	case errors.Is(err, fs.ErrNotExist):
		if mustExist {
			return "", err
		}
	default:
		return "", err
	}
	resolved, err := resolvePath(s.root, relative)
	if err != nil {
		return "", err
	}
	if filepath.Clean(resolved) != filepath.Clean(lexical) {
		return "", fmt.Errorf("%w: %s resolves to %s", ErrOutside, relative, resolved)
	}
	return lexical, nil
}

// confinedFile is confinedDirectory's file counterpart.
func (s *Store) confinedFile(relative string, mustExist bool) (string, error) {
	lexical := filepath.Join(s.root, filepath.FromSlash(relative))
	info, err := os.Lstat(lexical)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %s is a symbolic link", ErrOutside, relative)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: %s is not a regular file", ErrInvalidPath, relative)
		}
	case errors.Is(err, fs.ErrNotExist):
		if mustExist {
			return "", err
		}
	default:
		return "", err
	}
	resolved, err := resolvePath(s.root, relative)
	if err != nil {
		return "", err
	}
	if filepath.Clean(resolved) != filepath.Clean(lexical) {
		return "", fmt.Errorf("%w: %s resolves to %s", ErrOutside, relative, resolved)
	}
	return lexical, nil
}

func indexRelative(feedAddress, name string) string {
	return filepath.Join("feeds", feedAddress, "index", name)
}

func indexVersionRelative(feedAddress, infoHash string) string {
	return indexRelative(feedAddress, infoHash)
}

func indexScratchRelative(feedAddress, infoHash string) string {
	return indexRelative(feedAddress, ".scratch-"+infoHash)
}

func indexBackupRelative(feedAddress, infoHash string) string {
	return indexRelative(feedAddress, ".previous-"+infoHash)
}

// IndexVersionDir returns the folder holding one verified index version.
// Versions live under the feed's index area, named by their index info hash,
// so a candidate can be downloaded beside the current version without ever
// becoming current itself.
func (s *Store) IndexVersionDir(feedAddress, infoHash string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return "", indexInfoHashError(infoHash)
	}
	return s.confinedDirectory(indexVersionRelative(feedAddress, infoHash), false)
}

// CurrentIndexPath returns the atomic pointer file that names the current
// verified index version.
func (s *Store) CurrentIndexPath(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.confinedFile(indexRelative(feedAddress, CurrentIndexName), false)
}

// ReadCurrentIndex reads the info hash of the current verified index
// version. found is false when no pointer exists yet.
func (s *Store) ReadCurrentIndex(feedAddress string) (infoHash string, found bool, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return "", false, err
	}
	if !validPathComponent(feedAddress) {
		return "", false, fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	path, err := s.confinedFile(indexRelative(feedAddress, CurrentIndexName), false)
	if err != nil {
		return "", false, err
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	lines := strings.Split(string(contents), "\n")
	if len(lines) != 3 || lines[2] != "" || lines[0] != currentIndexHeader || !validIndexInfoHash(lines[1]) {
		return "", false, fmt.Errorf("store: malformed current index pointer")
	}
	return lines[1], true, nil
}

// WriteCurrentIndex atomically points the feed at infoHash. The caller must
// have verified the version first: this function changes which index is
// current and is the last step of adoption.
func (s *Store) WriteCurrentIndex(feedAddress, infoHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !validPathComponent(feedAddress) {
		return fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return indexInfoHashError(infoHash)
	}
	relative := indexRelative(feedAddress, CurrentIndexName)
	if _, err := s.confinedDirectory(indexRelative(feedAddress, ""), false); err != nil {
		return err
	}
	if err := s.ensureParentDirLocked(relative); err != nil {
		return err
	}
	temp := filepath.Join("feeds", feedAddress, "index", CurrentIndexTempName)
	contents := []byte(currentIndexHeader + "\n" + infoHash + "\n")
	return s.replaceFileLocked(relative, temp, contents)
}

// RemoveIndexVersion removes one index version folder. It is used for the
// old version after the pointer has moved and for a candidate that failed
// verification. The info hash must be exact, so the current pointer file and
// other versions cannot be named.
func (s *Store) RemoveIndexVersion(feedAddress, infoHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !validPathComponent(feedAddress) {
		return fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return indexInfoHashError(infoHash)
	}
	path, err := s.confinedDirectory(indexVersionRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	return os.RemoveAll(path)
}

// RootItemPath returns the cached complete signed root item for a feed.
func (s *Store) RootItemPath(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.confinedFile(filepath.Join("feeds", feedAddress, "root-item"), false)
}

// KeyStatementItemsDir returns the folder holding complete signed
// key-statement transport items, which a follower re-puts without a private
// key. Statement text itself stays in the index and in KeyStatementsDir.
func (s *Store) KeyStatementItemsDir(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.confinedDirectory(filepath.Join("feeds", feedAddress, "key-statement-items"), false)
}

// KeyStatementItemPath returns one key-statement transport-item path. target
// is the BEP 44 target, 40 lower-case hexadecimal characters.
func (s *Store) KeyStatementItemPath(feedAddress, target string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validLowerHex20(target) {
		return "", fmt.Errorf("%w: invalid BEP 44 target", ErrInvalidPath)
	}
	return s.confinedFile(filepath.Join("feeds", feedAddress, "key-statement-items", target+".dht-item"), false)
}

// IndexScratchDir returns a temporary folder under the feed's index area
// for fetching metadata or repairing a version without touching the
// current version's files.
func (s *Store) IndexScratchDir(feedAddress, infoHash string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return "", indexInfoHashError(infoHash)
	}
	return s.confinedDirectory(indexScratchRelative(feedAddress, infoHash), false)
}

// RemoveIndexScratch removes the temporary folder for infoHash.
func (s *Store) RemoveIndexScratch(feedAddress, infoHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !validPathComponent(feedAddress) {
		return fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return indexInfoHashError(infoHash)
	}
	path, err := s.confinedDirectory(indexScratchRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	return os.RemoveAll(path)
}

// ReplaceIndexVersion moves the verified scratch directory for infoHash
// into the version directory. If a previous version directory exists, it is
// moved aside first and restored if the replacement cannot be renamed into
// place. It never deletes the previous copy before the new one is ready.
func (s *Store) ReplaceIndexVersion(feedAddress, infoHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !validPathComponent(feedAddress) {
		return fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return indexInfoHashError(infoHash)
	}
	final, err := s.confinedDirectory(indexVersionRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	scratch, err := s.confinedDirectory(indexScratchRelative(feedAddress, infoHash), true)
	if err != nil {
		return err
	}
	backup, err := s.confinedDirectory(indexBackupRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(backup); err != nil {
		return err
	}
	hadFinal := false
	if _, err := os.Lstat(final); err == nil {
		hadFinal = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if hadFinal {
		if err := os.Rename(final, backup); err != nil {
			return err
		}
	}
	if err := os.Rename(scratch, final); err != nil {
		if hadFinal {
			_ = os.Rename(backup, final)
		}
		return err
	}
	if hadFinal {
		if err := os.RemoveAll(backup); err != nil {
			return err
		}
	}
	return syncDirectory(filepath.Dir(final))
}

// SaveIndexTorrent caches the current index's public .torrent metadata
// atomically. It is a cache: losing it costs a metadata fetch, not trust.
func (s *Store) SaveIndexTorrent(feedAddress string, metadata []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !validPathComponent(feedAddress) {
		return fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	relative := filepath.Join("feeds", feedAddress, "index.torrent")
	if _, err := s.confinedFile(relative, false); err != nil {
		return err
	}
	if err := s.ensureParentDirLocked(relative); err != nil {
		return err
	}
	temp := filepath.Join("feeds", feedAddress, "index.torrent.tmp")
	return s.replaceFileLocked(relative, temp, metadata)
}

// LoadIndexTorrent reads the cached current index metadata.
func (s *Store) LoadIndexTorrent(feedAddress string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	if !validPathComponent(feedAddress) {
		return nil, fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	path, err := s.confinedFile(filepath.Join("feeds", feedAddress, "index.torrent"), false)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}
