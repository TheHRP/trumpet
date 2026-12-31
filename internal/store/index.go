package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// CurrentIndexName is the file inside a feed's index area that names the
	// verified index version currently in use. It is replaced atomically only
	// after a candidate has passed every follow-side check.
	CurrentIndexName = "current"
	// CurrentIndexTempName is the temporary file used for that atomic
	// replacement. It lives in the same directory so the rename is atomic.
	CurrentIndexTempName = "current.tmp"

	currentIndexHeader = "trumpet-index-pointer 1"
	indexScratchPrefix = ".scratch-"
	indexBackupPrefix  = ".previous-"
)

// ErrInvalidIndexInfoHash means an index info hash is not 40 lower-case
// hexadecimal characters.
var ErrInvalidIndexInfoHash = errors.New("invalid index info hash")

// ErrMalformedIndexPointer means the current-index pointer was read but does
// not name an index version.
var ErrMalformedIndexPointer = errors.New("store: malformed current index pointer")

func validIndexInfoHash(infoHash string) bool {
	return ValidDatasetID(infoHash)
}

func indexInfoHashError(infoHash string) error {
	return fmt.Errorf("%w: %q is not 40 lower-case hexadecimal characters", ErrInvalidIndexInfoHash, infoHash)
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

func (s *Store) checkedDirectory(relative string, mustExist bool) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpenLocked(); err != nil {
		return "", err
	}
	return s.confinedDirectory(relative, mustExist)
}

func (s *Store) checkedFile(relative string, mustExist bool) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpenLocked(); err != nil {
		return "", err
	}
	return s.confinedFile(relative, mustExist)
}

func indexRelative(feedAddress, name string) string {
	return filepath.Join("feeds", feedAddress, "index", name)
}

func indexVersionRelative(feedAddress, infoHash string) string {
	return indexRelative(feedAddress, infoHash)
}

func indexVersionTorrentRelative(feedAddress, infoHash string) string {
	return indexRelative(feedAddress, infoHash+".torrent")
}

func indexVersionTorrentTempRelative(feedAddress, infoHash string) string {
	return indexRelative(feedAddress, "."+infoHash+".torrent.tmp")
}

// IndexVersionDir returns the folder holding one index version, named by its
// info hash. Versions live under the feed's index area so a candidate can be
// downloaded beside the current version without becoming current itself.
// The returned path is confined to the data directory and is never a
// symbolic link.
func (s *Store) IndexVersionDir(feedAddress, infoHash string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return "", indexInfoHashError(infoHash)
	}
	return s.checkedDirectory(indexVersionRelative(feedAddress, infoHash), false)
}

// IndexVersionTorrentPath returns the cached metadata sidecar for one index
// version. The sidecar is independent of the current pointer, so fetching a
// candidate cannot corrupt the metadata of the version still in use.
func (s *Store) IndexVersionTorrentPath(feedAddress, infoHash string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return "", indexInfoHashError(infoHash)
	}
	return s.checkedFile(indexVersionTorrentRelative(feedAddress, infoHash), false)
}

// SaveIndexVersionTorrent atomically caches the public .torrent metadata for
// one index version. It does not make that version current.
func (s *Store) SaveIndexVersionTorrent(feedAddress, infoHash string, metadata []byte) error {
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
	relative := indexVersionTorrentRelative(feedAddress, infoHash)
	if _, err := s.confinedFile(relative, false); err != nil {
		return err
	}
	if err := s.ensureParentDirLocked(relative); err != nil {
		return err
	}
	return s.replaceFileLocked(relative, indexVersionTorrentTempRelative(feedAddress, infoHash), metadata)
}

// LoadIndexVersionTorrent reads the cached metadata for one index version.
// The bytes are not trusted until the caller hashes their info dictionary to
// infoHash.
func (s *Store) LoadIndexVersionTorrent(feedAddress, infoHash string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	if !validPathComponent(feedAddress) {
		return nil, fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return nil, indexInfoHashError(infoHash)
	}
	path, err := s.confinedFile(indexVersionTorrentRelative(feedAddress, infoHash), false)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// SaveIndexTorrent atomically caches the metadata of the index version the
// current pointer names. It is a cache: losing it costs a metadata fetch,
// not trust.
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

// LoadIndexTorrent reads the cached current-index metadata. The bytes are
// not trusted until the caller hashes their info dictionary to the current
// pointer's info hash.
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

// CurrentIndexPath returns the atomic pointer file that names the current
// verified index version.
func (s *Store) CurrentIndexPath(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.checkedFile(indexRelative(feedAddress, CurrentIndexName), false)
}

// ReadCurrentIndex reads the info hash named by the current-index pointer.
// found is false when no pointer exists yet.
//
// The pointer is only a locator, never proof. The follow side must verify the
// named version's metadata and complete contents before using them; this
// function deliberately performs no such verification.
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
		return "", false, ErrMalformedIndexPointer
	}
	return lines[1], true, nil
}

// WriteCurrentIndex atomically points the feed at infoHash. The caller must
// have verified the version first: this function only writes the locator and
// is the last step of adoption.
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
	temp := indexRelative(feedAddress, CurrentIndexTempName)
	contents := []byte(currentIndexHeader + "\n" + infoHash + "\n")
	return s.replaceFileLocked(relative, temp, contents)
}

// IndexVersionNames lists the directory names directly inside the feed's
// index area, sorted by name. Only valid info-hash names are index versions;
// other names are reported so a caller can leave unknown files and crash
// leftovers alone rather than deleting them blindly.
func (s *Store) IndexVersionNames(feedAddress string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	if !validPathComponent(feedAddress) {
		return nil, fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	dir, err := s.confinedDirectory(indexRelative(feedAddress, ""), false)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// FeedAddresses lists the names in feeds/. It also names a file or a link: leaving
// it out would hide that a feed's folder cannot be read.
func (s *Store) FeedAddresses() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	dir, err := s.confinedDirectory("feeds", false)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var addresses []string
	for _, entry := range entries {
		addresses = append(addresses, entry.Name())
	}
	return addresses, err
}

// IndexVersionHashes lists, sorted and without duplicates, the info hash of
// every index version that has anything in the feed's index area: a version
// directory, a crash-leftover scratch or previous directory, or a metadata
// sidecar. Unknown names are left out.
func (s *Store) IndexVersionHashes(feedAddress string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	if !validPathComponent(feedAddress) {
		return nil, fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	dir, err := s.confinedDirectory(indexRelative(feedAddress, ""), false)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var infoHashes []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			name = strings.TrimPrefix(strings.TrimPrefix(name, indexScratchPrefix), indexBackupPrefix)
		} else {
			name = strings.TrimSuffix(name, ".torrent")
		}
		if validIndexInfoHash(name) {
			infoHashes = append(infoHashes, name)
		}
	}
	slices.Sort(infoHashes)
	return slices.Compact(infoHashes), nil
}

// RestoreIndexVersion recovers a version directory left missing by a crash
// between ReplaceIndexVersion's two renames. It prefers the verified scratch
// copy, then the previous copy. It never touches an existing final directory.
func (s *Store) RestoreIndexVersion(feedAddress, infoHash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return false, err
	}
	if !validPathComponent(feedAddress) {
		return false, fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return false, indexInfoHashError(infoHash)
	}
	final, err := s.confinedDirectory(indexVersionRelative(feedAddress, infoHash), false)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(final); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	for _, relative := range []string{indexScratchRelative(feedAddress, infoHash), indexBackupRelative(feedAddress, infoHash)} {
		source, err := s.confinedDirectory(relative, false)
		if err != nil {
			return false, err
		}
		if _, err := os.Lstat(source); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return false, err
		}
		if err := os.Rename(source, final); err != nil {
			return false, err
		}
		return true, syncDirectory(filepath.Dir(final))
	}
	return false, nil
}

// CleanupIndexVersion removes the temporary scratch and crash-backup
// directories for one index version. It never touches the version itself or
// the current pointer.
func (s *Store) CleanupIndexVersion(feedAddress, infoHash string) error {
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
	scratch, err := s.confinedDirectory(indexScratchRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	backup, err := s.confinedDirectory(indexBackupRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(scratch); err != nil {
		return err
	}
	return os.RemoveAll(backup)
}

// RemoveIndexVersion removes one index version directory and its metadata
// sidecar. It never touches the current pointer, another version, or an
// unknown file or directory. The info hash must be exact, so the pointer and
// arbitrary names cannot be selected.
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
	version, err := s.confinedDirectory(indexVersionRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	// Resolve both paths before removing either, so an unsafe sidecar cannot
	// leave half of the version removed.
	torrent, err := s.confinedFile(indexVersionTorrentRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(version); err != nil {
		return err
	}
	if err := os.Remove(torrent); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	scratch, err := s.confinedDirectory(indexScratchRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	backup, err := s.confinedDirectory(indexBackupRelative(feedAddress, infoHash), false)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(scratch); err != nil {
		return err
	}
	return os.RemoveAll(backup)
}

func indexScratchRelative(feedAddress, infoHash string) string {
	return indexRelative(feedAddress, indexScratchPrefix+infoHash)
}

// IndexScratchDir returns a temporary index-version directory for a candidate
// that is being fetched or verified. It is inside the feed's index area but is
// never named by the current pointer.
func (s *Store) IndexScratchDir(feedAddress, infoHash string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(infoHash) {
		return "", indexInfoHashError(infoHash)
	}
	return s.checkedDirectory(indexScratchRelative(feedAddress, infoHash), false)
}

// RemoveIndexScratch removes the temporary candidate directory for infoHash.
// It never touches the current pointer or a version directory.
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

func indexBackupRelative(feedAddress, infoHash string) string {
	return indexRelative(feedAddress, indexBackupPrefix+infoHash)
}

// ReplaceIndexVersion moves the verified scratch directory for infoHash into
// the version directory. If a previous version directory exists, it is moved
// aside first and restored if the replacement cannot be renamed into place.
// It never deletes the previous copy before the new one is ready.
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
	hadFinal := false
	if _, err := os.Lstat(final); err == nil {
		hadFinal = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	hadBackup := false
	if _, err := os.Lstat(backup); err == nil {
		hadBackup = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if hadFinal {
		// The current final directory is the newest complete copy. Replace
		// an older crash backup with it before moving it aside.
		if hadBackup {
			if err := os.RemoveAll(backup); err != nil {
				return err
			}
		}
		if err := os.Rename(final, backup); err != nil {
			return err
		}
		hadBackup = true
	}
	if err := os.Rename(scratch, final); err != nil {
		if hadBackup {
			_ = os.Rename(backup, final)
		}
		return err
	}
	// Make the new final directory durable before dropping the backup.
	// Otherwise a power loss could lose both copies.
	if err := syncDirectory(filepath.Dir(final)); err != nil {
		return err
	}
	if hadBackup {
		if err := os.RemoveAll(backup); err != nil {
			return err
		}
	}
	return syncDirectory(filepath.Dir(final))
}

// SaveDHTRecord atomically writes the feed's cached DHT record. The path is
// confined and an existing symbolic link is refused rather than followed.
func (s *Store) SaveDHTRecord(feedAddress string, data []byte) error {
	return s.saveFeedCacheFile(feedAddress, "dht-record", "dht-record.tmp", data)
}

// SaveRootItem atomically writes the feed's cached signed root item.
func (s *Store) SaveRootItem(feedAddress string, data []byte) error {
	return s.saveFeedCacheFile(feedAddress, "root-item", "root-item.tmp", data)
}

// SaveKeyStatement atomically writes one verified key-statement file.
func (s *Store) SaveKeyStatement(feedAddress, statementHash string, data []byte) error {
	if !validPathComponent(statementHash) {
		return fmt.Errorf("%w: invalid statement hash", ErrInvalidPath)
	}
	return s.saveFeedCacheFile(feedAddress, filepath.Join("key-statements", statementHash), filepath.Join("key-statements", "."+statementHash+".tmp"), data)
}

func (s *Store) saveFeedCacheFile(feedAddress, relative, tempRelative string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !validPathComponent(feedAddress) {
		return fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	relative = filepath.Join("feeds", feedAddress, relative)
	tempRelative = filepath.Join("feeds", feedAddress, tempRelative)
	if _, err := s.confinedFile(relative, false); err != nil {
		return err
	}
	if err := s.ensureParentDirLocked(relative); err != nil {
		return err
	}
	return s.replaceFileLocked(relative, tempRelative, data)
}

// RootItemPath returns the feed's cached complete signed root item. The
// address hash, not this cache, authenticates the root; losing the file costs
// one root-item lookup unless the verified root is already held.
func (s *Store) RootItemPath(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.checkedFile(filepath.Join("feeds", feedAddress, "root-item"), false)
}

// KeyStatementItemsDir returns the feed's cached complete signed
// key-statement transport items. A statement's text remains in the index and
// in key-statements; these items make keyless re-puts possible.
func (s *Store) KeyStatementItemsDir(feedAddress string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.checkedDirectory(filepath.Join("feeds", feedAddress, "key-statement-items"), false)
}

// KeyStatementItemPath returns one key-statement transport-item path. target
// is the item's BEP 44 target: 40 lower-case hexadecimal characters.
func (s *Store) KeyStatementItemPath(feedAddress, target string) (string, error) {
	if !validPathComponent(feedAddress) {
		return "", fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	if !validIndexInfoHash(target) {
		return "", fmt.Errorf("%w: invalid BEP 44 target", ErrInvalidPath)
	}
	return s.checkedFile(filepath.Join("feeds", feedAddress, "key-statement-items", target+".dht-item"), false)
}
