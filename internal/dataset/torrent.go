package dataset

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	archivefs "github.com/TheHRP/trumpet/internal/archive/fs"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// DatasetIDLength is the number of characters in a dataset ID's text
	// form: 40 lower-case hexadecimal characters.
	DatasetIDLength = 40
	// DatasetIDBytes is the length of the raw BitTorrent v1 info hash.
	DatasetIDBytes = 20
)

var (
	// ErrInvalidDatasetID marks text that is not the canonical dataset ID
	// form.
	ErrInvalidDatasetID = errors.New("dataset: invalid dataset ID")
	// ErrDatasetIDLength marks a dataset ID of the wrong length.
	ErrDatasetIDLength = fmt.Errorf("%w: must be 40 lower-case hexadecimal characters", ErrInvalidDatasetID)
	// ErrDatasetIDEncoding marks a dataset ID with a non-lower-case-hex byte.
	ErrDatasetIDEncoding = fmt.Errorf("%w: must be lower-case hexadecimal", ErrInvalidDatasetID)
	// ErrDatasetIDMismatch means torrent metadata hashes to a different
	// dataset ID than the caller expected.
	ErrDatasetIDMismatch = errors.New("dataset: torrent metadata does not match dataset ID")
	// ErrTorrentFileExists means the destination .torrent path already holds
	// different bytes. A dataset ID names one immutable torrent, so a
	// collision is refused rather than overwritten.
	ErrTorrentFileExists = errors.New("dataset: torrent file already exists with different bytes")
)

// createTemp is os.CreateTemp, indirected so tests can observe where the
// temporary torrent file is staged.
var createTemp = os.CreateTemp

// DatasetID is the raw 20-byte BitTorrent v1 info hash of a dataset's
// torrent. Its text form is 40 lower-case hexadecimal characters.
type DatasetID [DatasetIDBytes]byte

// ParseDatasetID parses the canonical 40-character lower-case hexadecimal
// text form. Upper-case hex is refused so there is exactly one spelling.
func ParseDatasetID(text string) (DatasetID, error) {
	var id DatasetID
	if len(text) != DatasetIDLength {
		return id, ErrDatasetIDLength
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return id, ErrDatasetIDEncoding
		}
	}
	decoded, err := hex.DecodeString(text)
	if err != nil {
		return id, fmt.Errorf("%w: %v", ErrDatasetIDEncoding, err)
	}
	copy(id[:], decoded)
	return id, nil
}

// FormatDatasetID returns the canonical 40-character lower-case hexadecimal
// text form of an info hash.
func FormatDatasetID(infoHash [DatasetIDBytes]byte) string {
	return hex.EncodeToString(infoHash[:])
}

// ParseID is another name for ParseDatasetID.
func ParseID(text string) (DatasetID, error) { return ParseDatasetID(text) }

// FormatID is another name for FormatDatasetID.
func FormatID(infoHash [DatasetIDBytes]byte) string { return FormatDatasetID(infoHash) }

// ValidDatasetID reports whether text is the canonical 40-character
// lower-case hexadecimal dataset ID.
func ValidDatasetID(text string) bool {
	_, err := ParseDatasetID(text)
	return err == nil
}

// String returns the canonical 40-character lower-case hexadecimal form.
func (id DatasetID) String() string {
	return FormatDatasetID([DatasetIDBytes]byte(id))
}

// InfoHash returns the raw 20-byte info hash.
func (id DatasetID) InfoHash() [DatasetIDBytes]byte {
	return [DatasetIDBytes]byte(id)
}

// DatasetIDFromInfoHash converts a raw info hash to a DatasetID.
func DatasetIDFromInfoHash(infoHash [DatasetIDBytes]byte) DatasetID {
	return DatasetID(infoHash)
}

// TorrentInfoHash decodes metadata and returns its dataset ID.
func TorrentInfoHash(metadata []byte) (DatasetID, error) {
	var id DatasetID
	hash, err := swarm.MetadataInfoHash(metadata)
	if err != nil {
		return id, err
	}
	return DatasetID(hash), nil
}

// CheckTorrent accepts metadata only when its info hash equals expected.
// expected may be a DatasetID, a raw [20]byte info hash, or the canonical
// 40-character text form. The info hash commits the torrent name, file order,
// piece length and piece hashes, so one comparison authenticates the whole
// info dictionary.
func CheckTorrent(metadata []byte, expected any) error {
	id, err := coerceDatasetID(expected)
	if err != nil {
		return err
	}
	if err := swarm.VerifyMetadata(metadata, id.InfoHash()); err != nil {
		if errors.Is(err, swarm.ErrInfoHashMismatch) {
			return fmt.Errorf("%w: %w", ErrDatasetIDMismatch, err)
		}
		return fmt.Errorf("dataset: invalid torrent metadata: %w", err)
	}
	return nil
}

// VerifyTorrent is another name for CheckTorrent.
func VerifyTorrent(metadata []byte, expected any) error {
	return CheckTorrent(metadata, expected)
}

// CheckTorrentMetadata is another name for CheckTorrent.
func CheckTorrentMetadata(metadata []byte, expected any) error {
	return CheckTorrent(metadata, expected)
}

// VerifyDatasetTorrent is another name for CheckTorrent.
func VerifyDatasetTorrent(metadata []byte, expected any) error {
	return CheckTorrent(metadata, expected)
}

// MetadataMatchesDatasetID reports whether CheckTorrent accepts metadata.
func MetadataMatchesDatasetID(metadata []byte, expected any) bool {
	return CheckTorrent(metadata, expected) == nil
}

// CreateDatasetTorrent builds the public BitTorrent v1 torrent for the
// dataset in datasetDir and gives it the dataset's torrent name. The torrent
// has 4 MiB pieces and no tracker or web seed. The .torrent file is written
// to <work-dir>/torrents/<dataset ID>.torrent, the archive layout's location.
//
// datasetDir and name are required. workDir is optional for compatibility
// with callers whose datasetDir is already <work-dir>/datasets/<name>; when
// omitted, that layout supplies the work directory. If datasetDir has any
// other shape, the work directory defaults to its parent, so the .torrent
// file is still written outside the dataset and cannot change its own ID.
//
// The returned swarm.Torrent carries the raw info hash (the dataset ID) and
// the exact metadata bytes that were saved.
func CreateDatasetTorrent(ctx context.Context, client swarm.Client, datasetDir, name string, workDir ...string) (swarm.Torrent, error) {
	return createDatasetTorrent(ctx, client, datasetDir, name, workDir, "")
}

// CreateDatasetTorrentWithTempDir is CreateDatasetTorrent with the
// temporary .torrent file staged in tempDir instead of beside its final
// destination. tempDir must be an existing directory inside workDir. A
// caller whose recovery owns tempDir can then clean up a crash during the
// write instead of leaving a .torrent-* file in torrents/.
func CreateDatasetTorrentWithTempDir(ctx context.Context, client swarm.Client, datasetDir, name, workDir, tempDir string) (swarm.Torrent, error) {
	if tempDir == "" {
		return swarm.Torrent{}, errors.New("dataset: temporary directory is empty")
	}
	return createDatasetTorrent(ctx, client, datasetDir, name, []string{workDir}, tempDir)
}

func createDatasetTorrent(ctx context.Context, client swarm.Client, datasetDir, name string, workDir []string, tempDir string) (swarm.Torrent, error) {
	if client == nil {
		return swarm.Torrent{}, errors.New("dataset: nil swarm client")
	}
	if name == "" {
		return swarm.Torrent{}, errors.New("dataset: torrent name is empty")
	}
	if strings.ContainsAny(name, "/\\\x00") {
		return swarm.Torrent{}, fmt.Errorf("dataset: invalid torrent name %q", name)
	}
	work, err := resolveWorkDir(datasetDir, workDir)
	if err != nil {
		return swarm.Torrent{}, err
	}
	datasetInfo, err := os.Stat(datasetDir)
	if err != nil {
		return swarm.Torrent{}, fmt.Errorf("dataset: inspect dataset directory: %w", err)
	}
	if !datasetInfo.IsDir() {
		return swarm.Torrent{}, fmt.Errorf("dataset: %s is not a directory", datasetDir)
	}
	datasetAbs, err := filepath.Abs(datasetDir)
	if err != nil {
		return swarm.Torrent{}, err
	}
	workAbs, err := filepath.Abs(work)
	if err != nil {
		return swarm.Torrent{}, err
	}
	// Saving inside the dataset would change the bytes a second call hashes.
	// Resolve existing symlinks before comparing, so a work directory that
	// only appears to be outside cannot make the write land inside.
	resolvedDataset := resolvePathAllowMissing(datasetAbs)
	resolvedWork := resolvePathAllowMissing(workAbs)
	if pathWithin(resolvedDataset, resolvedWork) || pathInsideBySameFile(resolvedWork, resolvedDataset) {
		return swarm.Torrent{}, fmt.Errorf("dataset: work directory %s is inside dataset directory %s", work, datasetDir)
	}
	if tempDir != "" {
		tempAbs, err := filepath.Abs(tempDir)
		if err != nil {
			return swarm.Torrent{}, err
		}
		// A temporary file inside the dataset would change the bytes the
		// next call hashes, so it is refused like a work directory. The
		// identity check catches a case-varied path on a case-insensitive
		// filesystem, which the lexical comparison cannot see. Both
		// arguments are resolved first so a symbolic link that points out
		// of the dataset is not mistaken for a path inside it.
		resolvedTemp := resolvePathAllowMissing(tempAbs)
		if pathWithin(resolvedDataset, resolvedTemp) || pathInsideBySameFile(resolvedTemp, resolvedDataset) {
			return swarm.Torrent{}, fmt.Errorf("dataset: temporary directory %s is inside dataset directory %s", tempDir, datasetDir)
		}
	}

	created, err := client.CreateNamed(ctx, datasetDir, name, swarm.DefaultPieceLength)
	if err != nil {
		return swarm.Torrent{}, err
	}
	if _, err := SaveDatasetTorrent(work, created, tempDir); err != nil {
		return swarm.Torrent{}, err
	}
	return created, nil
}

// CreateTorrent is another name for CreateDatasetTorrent.
func CreateTorrent(ctx context.Context, client swarm.Client, datasetDir, name string, workDir ...string) (swarm.Torrent, error) {
	return CreateDatasetTorrent(ctx, client, datasetDir, name, workDir...)
}

// BuildDatasetTorrent is another name for CreateDatasetTorrent.
func BuildDatasetTorrent(ctx context.Context, client swarm.Client, datasetDir, name string, workDir ...string) (swarm.Torrent, error) {
	return CreateDatasetTorrent(ctx, client, datasetDir, name, workDir...)
}

// MakeDatasetTorrent is another name for CreateDatasetTorrent.
func MakeDatasetTorrent(ctx context.Context, client swarm.Client, datasetDir, name string, workDir ...string) (swarm.Torrent, error) {
	return CreateDatasetTorrent(ctx, client, datasetDir, name, workDir...)
}

// CreateDatasetTorrentInWorkDir is CreateDatasetTorrent with the work
// directory first, for callers that already hold both roots.
func CreateDatasetTorrentInWorkDir(ctx context.Context, client swarm.Client, workDir, datasetDir, name string) (swarm.Torrent, error) {
	return CreateDatasetTorrent(ctx, client, datasetDir, name, workDir)
}

// SaveDatasetTorrent writes torrent.Metadata to the archive layout's
// torrents/<dataset ID>.torrent and returns its path. Re-writing an
// identical file is a no-op; different bytes at the same ID are refused.
//
// The optional tempDir names an existing directory inside workDir where
// the temporary file is staged before the rename. Without it, the file is
// staged beside its destination in torrents/.
func SaveDatasetTorrent(workDir string, torrent swarm.Torrent, tempDir ...string) (string, error) {
	if workDir == "" {
		return "", errors.New("dataset: work directory is empty")
	}
	if len(tempDir) > 1 {
		return "", errors.New("dataset: more than one temporary directory")
	}
	staging := ""
	if len(tempDir) == 1 {
		staging = tempDir[0]
	}
	if err := swarm.VerifyMetadata(torrent.Metadata, torrent.InfoHash); err != nil {
		return "", fmt.Errorf("dataset: refusing to save inconsistent torrent: %w", err)
	}
	id := FormatDatasetID(torrent.InfoHash)
	relative := filepath.Join("torrents", id+".torrent")
	path := filepath.Join(workDir, relative)
	var err error
	if staging == "" {
		err = writeArchiveFile(workDir, relative, torrent.Metadata)
	} else {
		err = writeArchiveFileStaged(workDir, staging, relative, torrent.Metadata)
	}
	if err != nil {
		return "", err
	}
	return path, nil
}

// SaveTorrent is another name for SaveDatasetTorrent.
func SaveTorrent(workDir string, torrent swarm.Torrent, tempDir ...string) (string, error) {
	return SaveDatasetTorrent(workDir, torrent, tempDir...)
}

// DatasetTorrentPath returns the archive layout's path for id. id may be a
// DatasetID, a raw [20]byte info hash, or canonical text. An invalid value
// gives an empty path.
func DatasetTorrentPath(workDir string, id any) string {
	text, err := datasetIDText(id)
	if err != nil {
		return ""
	}
	return filepath.Join(workDir, "torrents", text+".torrent")
}

// TorrentPath is another name for DatasetTorrentPath.
func TorrentPath(workDir string, id any) string {
	return DatasetTorrentPath(workDir, id)
}

func resolveWorkDir(datasetDir string, workDir []string) (string, error) {
	if len(workDir) > 1 {
		return "", errors.New("dataset: more than one work directory")
	}
	if len(workDir) == 1 {
		if workDir[0] == "" {
			return "", errors.New("dataset: work directory is empty")
		}
		return filepath.Clean(workDir[0]), nil
	}
	absolute, err := filepath.Abs(datasetDir)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(absolute)
	if filepath.Base(parent) == "datasets" {
		return filepath.Dir(parent), nil
	}
	return parent, nil
}

func coerceDatasetID(value any) (DatasetID, error) {
	switch typed := value.(type) {
	case DatasetID:
		return typed, nil
	case [DatasetIDBytes]byte:
		return DatasetID(typed), nil
	case string:
		return ParseDatasetID(typed)
	case []byte:
		if len(typed) != DatasetIDBytes {
			return DatasetID{}, ErrDatasetIDLength
		}
		var id DatasetID
		copy(id[:], typed)
		return id, nil
	default:
		return DatasetID{}, fmt.Errorf("%w: unsupported form %T", ErrInvalidDatasetID, value)
	}
}

func datasetIDText(value any) (string, error) {
	id, err := coerceDatasetID(value)
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// writeArchiveFile writes relative to the archive work directory, staging
// the temporary file beside its destination.
func writeArchiveFile(workDir, relative string, data []byte) error {
	return writeArchiveFileStaged(workDir, "", relative, data)
}

// writeArchiveFileStaged writes relative to the archive work directory. It
// refuses a path that resolves outside that directory, including through a
// symbolic link, and leaves an identical existing file untouched. A non-empty
// tempDir must be an existing directory inside workDir; the temporary file is
// staged there and renamed into place.
func writeArchiveFileStaged(workDir, tempDir, relative string, data []byte) error {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return fmt.Errorf("dataset: create work directory: %w", err)
	}
	work, err := archivefs.Open(workDir)
	if err != nil {
		return fmt.Errorf("dataset: open work directory: %w", err)
	}
	torrentsDir := filepath.Join(workDir, "torrents")
	info, err := os.Lstat(torrentsDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(torrentsDir, 0o755); err != nil {
			return fmt.Errorf("dataset: create torrents directory: %w", err)
		}
	case err != nil:
		return fmt.Errorf("dataset: inspect torrents directory: %w", err)
	case !info.IsDir() || info.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("dataset: %s is not a real directory", torrentsDir)
	}
	target, err := work.Resolve(relative)
	if err != nil {
		return fmt.Errorf("dataset: resolve torrent path: %w", err)
	}
	if existing, err := os.Lstat(target); err == nil {
		if !existing.Mode().IsRegular() {
			return fmt.Errorf("dataset: torrent path %s is not a regular file", target)
		}
		contents, err := os.ReadFile(target)
		if err != nil {
			return fmt.Errorf("dataset: read existing torrent: %w", err)
		}
		if bytes.Equal(contents, data) {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrTorrentFileExists, target)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("dataset: inspect torrent path: %w", err)
	}

	temporaryDir := filepath.Dir(target)
	temporaryRelativeDir := filepath.Dir(relative)
	if tempDir != "" {
		staging, stagingRelative, err := resolveTemporaryDir(workDir, tempDir)
		if err != nil {
			return err
		}
		temporaryDir = staging
		temporaryRelativeDir = stagingRelative
	}
	temporary, err := createTemp(temporaryDir, ".torrent-*")
	if err != nil {
		return fmt.Errorf("dataset: create temporary torrent: %w", err)
	}
	temporaryName := temporary.Name()
	temporaryRelative := filepath.Join(temporaryRelativeDir, filepath.Base(temporaryName))
	committed := false
	defer func() {
		_ = temporary.Close()
		if !committed {
			_ = work.Remove(temporaryRelative)
		}
	}()
	if err := temporary.Chmod(0o644); err != nil {
		return fmt.Errorf("dataset: set torrent permissions: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		return fmt.Errorf("dataset: write torrent: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("dataset: close torrent: %w", err)
	}
	if err := work.Rename(temporaryRelative, relative); err != nil {
		return fmt.Errorf("dataset: install torrent: %w", err)
	}
	committed = true
	return nil
}

// resolveTemporaryDir resolves tempDir and returns its canonical path and
// its name relative to workDir. It refuses a directory outside workDir, so
// a staged write can never leave the archive work directory.
func resolveTemporaryDir(workDir, tempDir string) (string, string, error) {
	workAbs, err := filepath.Abs(workDir)
	if err != nil {
		return "", "", fmt.Errorf("dataset: resolve work directory: %w", err)
	}
	workRoot, err := filepath.EvalSymlinks(workAbs)
	if err != nil {
		return "", "", fmt.Errorf("dataset: resolve work directory: %w", err)
	}
	tempAbs, err := filepath.Abs(tempDir)
	if err != nil {
		return "", "", fmt.Errorf("dataset: resolve temporary torrent directory: %w", err)
	}
	tempRoot, err := filepath.EvalSymlinks(tempAbs)
	if err != nil {
		return "", "", fmt.Errorf("dataset: resolve temporary torrent directory: %w", err)
	}
	info, err := os.Stat(tempRoot)
	if err != nil {
		return "", "", fmt.Errorf("dataset: inspect temporary torrent directory: %w", err)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("dataset: temporary torrent directory %s is not a directory", tempDir)
	}
	relative, ok := relativeInside(workRoot, tempRoot)
	if !ok {
		return "", "", fmt.Errorf("dataset: temporary torrent directory %s is outside work directory %s", tempDir, workDir)
	}
	return tempRoot, relative, nil
}

// relativeInside returns path relative to root when path is root or lies
// below it. The lexical comparison misses case-varied paths on a
// case-insensitive filesystem, so an identity check and an ancestor walk
// supply the relative name when the two spellings differ.
func relativeInside(root, path string) (string, bool) {
	root = resolvePathAllowMissing(root)
	path = resolvePathAllowMissing(path)
	rel, err := filepath.Rel(root, path)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
		return rel, true
	}
	if !pathInsideBySameFile(path, root) {
		return "", false
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		return "", false
	}
	var parts []string
	current := path
	for {
		info, err := os.Stat(current)
		if err == nil && os.SameFile(info, rootInfo) {
			if len(parts) == 0 {
				return ".", true
			}
			for left, right := 0, len(parts)-1; left < right; left, right = left+1, right-1 {
				parts[left], parts[right] = parts[right], parts[left]
			}
			return filepath.Join(parts...), true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", false
		}
		parts = append(parts, filepath.Base(current))
		current = parent
	}
}
