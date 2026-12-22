package swarm

import (
	"bytes"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

const (
	// DefaultPieceLength is the piece size of a dataset torrent: 4 MiB.
	DefaultPieceLength int64 = 4 << 20
	// DefaultPort is the port the client listens on when the caller does not
	// choose one. It is the BitTorrent library's default.
	DefaultPort = 42069
)

var (
	// ErrTorrentNotFound means the client does not have the torrent.
	ErrTorrentNotFound = errors.New("swarm: torrent not found")
	// ErrUnsafePath means a torrent's file list would write outside the
	// directory it was given to.
	ErrUnsafePath = errors.New("swarm: torrent file path escapes the target directory")
	// ErrNoPeer means no connected peer has the pieces a fetch needs.
	ErrNoPeer = errors.New("swarm: no peer has the requested pieces")
	// ErrInfoHashMismatch means a torrent's info dictionary does not hash to
	// the info hash the caller expected.
	ErrInfoHashMismatch = errors.New("swarm: torrent info hash does not match")
	// ErrInvalidBlock means a block request is outside the torrent's pieces.
	ErrInvalidBlock = errors.New("swarm: block is outside the torrent")
	// ErrPeerLacksPiece means the peer's piece set does not contain the
	// requested piece, so it is not a holder for this audit.
	ErrPeerLacksPiece = errors.New("swarm: peer does not hold the requested piece")
	// ErrNoBlockAnswer means the peer did not answer a block request in time.
	ErrNoBlockAnswer = errors.New("swarm: peer did not answer the block request")
)

// BlockRequest names one block of a torrent: a piece index, a byte offset in
// that piece, and a length. It is the unit of an audit exchange.
type BlockRequest struct {
	InfoHash [20]byte
	Index    int
	Begin    int
	Length   int
}

// Torrent is a public BitTorrent v1 torrent: its info hash and the bytes of
// its .torrent metadata. No library type is exposed.
type Torrent struct {
	InfoHash [20]byte
	Metadata []byte
}

// FetchProgress reports a fetch's completed bytes and its total. The total is
// the sum of the lengths of the selected files.
type FetchProgress struct {
	BytesCompleted int64
	BytesTotal     int64
}

// Peer is one connected BitTorrent peer. Address is an IP:port string.
// ClaimsAll reports whether the peer's piece set claims every piece. It is a
// claim, not proof: TERMINOLOGY.md calls such a peer a full-claim peer.
type Peer struct {
	Address   string
	ClaimsAll bool
}

// MetadataInfo is the library-independent view of a .torrent file needed by
// format checks. Files are slash-separated paths in info-dictionary order,
// and FileSizes holds each file's length in the same order. FileLengths is
// the same information under the name used by the index verifier.
type MetadataInfo struct {
	InfoHash     [20]byte
	Name         string
	PieceLength  int64
	Files        []string
	FileSizes    []int64
	FileLengths  []int64
	TotalLength  int64
	V1           bool
	V2           bool
	HasPrivate   bool
	Private      bool
	Announce     string
	AnnounceList [][]string
	WebSeeds     []string
	Nodes        int
	CreationDate int64
	Comment      string
	CreatedBy    string
}

// BuildOrderedTorrent creates a public v1 torrent whose file list is the
// exact order given, rather than a lexical directory walk. Index versions
// need this: their historical version-block order is what keeps earlier
// pieces unchanged. files are slash-separated paths relative to dir.
func BuildOrderedTorrent(dir, name string, pieceLength int64, files []string) (Torrent, error) {
	if len(files) == 0 {
		return Torrent{}, errors.New("swarm: a torrent needs at least one file")
	}
	if name != "" {
		if err := validatePathComponent(name); err != nil {
			return Torrent{}, fmt.Errorf("swarm: invalid torrent name: %w", err)
		}
	}
	if pieceLength <= 0 {
		pieceLength = DefaultPieceLength
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return Torrent{}, err
	}
	rootDir, err := os.OpenRoot(dir)
	if err != nil {
		return Torrent{}, err
	}
	defer rootDir.Close()
	info := &metainfo.Info{PieceLength: pieceLength}
	if name != "" {
		info.Name = name
	} else {
		info.Name = filepath.Base(root)
	}
	for _, relative := range files {
		if relative == "" || strings.HasPrefix(relative, "/") {
			return Torrent{}, fmt.Errorf("%w: %q", ErrUnsafePath, relative)
		}
		components := strings.Split(relative, "/")
		for _, component := range components {
			if err := validatePathComponent(component); err != nil {
				return Torrent{}, err
			}
		}
		fileInfo, err := rootDir.Lstat(filepath.Join(components...))
		if err != nil {
			return Torrent{}, err
		}
		if !fileInfo.Mode().IsRegular() {
			return Torrent{}, fmt.Errorf("swarm: %s is not a regular file", relative)
		}
		info.Files = append(info.Files, metainfo.FileInfo{
			Path:   components,
			Length: fileInfo.Size(),
		})
	}
	if err := validateTorrentInfo(info); err != nil {
		return Torrent{}, err
	}
	if err := info.GeneratePieces(func(fi metainfo.FileInfo) (io.ReadCloser, error) {
		return rootDir.Open(filepath.Join(fi.BestPath()...))
	}); err != nil {
		return Torrent{}, err
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		return Torrent{}, err
	}
	mi := metainfo.MetaInfo{InfoBytes: infoBytes}
	metadata, err := bencode.Marshal(mi)
	if err != nil {
		return Torrent{}, err
	}
	ih := mi.HashInfoBytes()
	torrent := Torrent{Metadata: metadata}
	copy(torrent.InfoHash[:], ih[:])
	return torrent, nil
}

// BuildOrdered is an alias for BuildOrderedTorrent.
func BuildOrdered(dir, name string, pieceLength int64, files []string) (Torrent, error) {
	return BuildOrderedTorrent(dir, name, pieceLength, files)
}

// buildTorrent creates a public v1 torrent from dir. The info dictionary's
// name is dir's base name; buildNamedTorrent overrides it.
func buildTorrent(dir string, pieceLength int64) (Torrent, *metainfo.Info, error) {
	return buildNamedTorrent(dir, "", pieceLength)
}

// buildNamedTorrent creates a public v1 torrent from dir. When name is not
// empty it replaces the base-name-derived info name.
//
// File order and every other field that affects the info hash are
// deterministic. BuildFromFilePath sorts files by slash-joined stored path
// using Go's byte-wise string comparison, which is independent of locale and
// of the host's path separator. The metadata is built only from InfoBytes:
// there is no tracker, DHT node, web seed, private flag, creation date,
// comment or "created by" field. Those optional metainfo fields are left
// out rather than merely left zero, so they cannot make two identical
// dataset directories produce different IDs.
func buildNamedTorrent(dir, name string, pieceLength int64) (Torrent, *metainfo.Info, error) {
	if pieceLength <= 0 {
		pieceLength = DefaultPieceLength
	}
	if name != "" {
		if err := validatePathComponent(name); err != nil {
			return Torrent{}, nil, fmt.Errorf("swarm: invalid torrent name: %w", err)
		}
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return Torrent{}, nil, err
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		return Torrent{}, nil, err
	}
	info := &metainfo.Info{PieceLength: pieceLength}
	if err := info.BuildFromFilePath(root); err != nil {
		return Torrent{}, nil, err
	}
	if name != "" {
		info.Name = name
		info.NameUtf8 = ""
	}
	if rootInfo.IsDir() && len(info.Files) == 0 {
		return Torrent{}, nil, fmt.Errorf("swarm: %s contains no files", dir)
	}
	if err := validateTorrentInfo(info); err != nil {
		return Torrent{}, nil, err
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		return Torrent{}, nil, err
	}
	// Do not call mi.SetDefaults: it would add a creation date and created-by
	// string. A dataset ID is a hash of InfoBytes, so those fields are
	// outside the ID's reach, but leaving them out makes the whole .torrent
	// file deterministic as well.
	mi := metainfo.MetaInfo{InfoBytes: infoBytes}
	metadata, err := bencode.Marshal(mi)
	if err != nil {
		return Torrent{}, nil, err
	}
	ih := mi.HashInfoBytes()
	t := Torrent{Metadata: metadata}
	copy(t.InfoHash[:], ih[:])
	return t, info, nil
}

// ReadMetadata decodes a .torrent file into a library-independent view. It
// preserves the info-dictionary file order and the presence of optional
// fields, so callers can prove which bytes determine an info hash.
func ReadMetadata(metadata []byte) (MetadataInfo, error) {
	var result MetadataInfo
	mi, err := metainfo.Load(bytes.NewReader(metadata))
	if err != nil {
		return result, err
	}
	if len(mi.InfoBytes) == 0 {
		return result, errors.New("swarm: torrent has no info dictionary")
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return result, err
	}
	ih := mi.HashInfoBytes()
	copy(result.InfoHash[:], ih[:])
	result.Name = info.BestName()
	result.PieceLength = info.PieceLength
	result.V1 = info.HasV1()
	result.V2 = info.HasV2()
	result.HasPrivate = info.Private != nil
	result.Private = info.Private != nil && *info.Private
	result.Announce = mi.Announce
	result.AnnounceList = append([][]string(nil), mi.AnnounceList...)
	result.WebSeeds = append([]string(nil), mi.UrlList...)
	result.Nodes = len(mi.Nodes)
	result.CreationDate = mi.CreationDate
	result.Comment = mi.Comment
	result.CreatedBy = mi.CreatedBy
	if len(info.Files) == 0 {
		if info.Length != 0 {
			result.Files = []string{info.BestName()}
			result.FileSizes = []int64{info.Length}
			result.FileLengths = []int64{info.Length}
			result.TotalLength = info.Length
		}
	} else {
		result.Files = make([]string, 0, len(info.Files))
		result.FileSizes = make([]int64, 0, len(info.Files))
		result.FileLengths = make([]int64, 0, len(info.Files))
		for _, file := range info.Files {
			result.Files = append(result.Files, strings.Join(file.BestPath(), "/"))
			result.FileSizes = append(result.FileSizes, file.Length)
			result.FileLengths = append(result.FileLengths, file.Length)
			result.TotalLength += file.Length
		}
	}
	return result, nil
}

// MetadataInfoHash returns the SHA-1 info hash of the info dictionary in
// metadata. It is the raw 20-byte form of a dataset ID.
func MetadataInfoHash(metadata []byte) ([20]byte, error) {
	var hash [20]byte
	mi, err := metainfo.Load(bytes.NewReader(metadata))
	if err != nil {
		return hash, err
	}
	if len(mi.InfoBytes) == 0 {
		return hash, errors.New("swarm: torrent has no info dictionary")
	}
	ih := mi.HashInfoBytes()
	copy(hash[:], ih[:])
	return hash, nil
}

// VerifyMetadata accepts metadata only when its info dictionary hashes to
// expected. The info hash commits every info-dictionary field, so this also
// authenticates the name, file order, piece length and piece hashes.
func VerifyMetadata(metadata []byte, expected [20]byte) error {
	actual, err := MetadataInfoHash(metadata)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("%w: got %x, want %x", ErrInfoHashMismatch, actual, expected)
	}
	return nil
}

// metadataInfoBytes returns the info dictionary bytes inside a .torrent file.
func metadataInfoBytes(metadata []byte) ([]byte, error) {
	mi, err := metainfo.Load(bytes.NewReader(metadata))
	if err != nil {
		return nil, err
	}
	return mi.InfoBytes, nil
}

// parseMetadata reads a .torrent file and returns its info dictionary.
func parseMetadata(metadata []byte) (*metainfo.Info, error) {
	mi, err := metainfo.Load(bytes.NewReader(metadata))
	if err != nil {
		return nil, err
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return nil, err
	}
	if !info.HasV1() || info.HasV2() {
		return nil, errors.New("swarm: torrent is not a BitTorrent v1 torrent")
	}
	return &info, nil
}

// validateTorrentInfo refuses file paths that could escape the directory the
// torrent is written into. It runs before any file is created.
func validateTorrentInfo(info *metainfo.Info) error {
	if info == nil {
		return errors.New("swarm: torrent has no info dictionary")
	}
	if len(info.Files) == 0 {
		return validatePathComponent(info.BestName())
	}
	for _, fi := range info.Files {
		components := fi.BestPath()
		if len(components) == 0 {
			return fmt.Errorf("%w: empty path", ErrUnsafePath)
		}
		for _, component := range components {
			if err := validatePathComponent(component); err != nil {
				return err
			}
		}
	}
	return nil
}

func validatePathComponent(component string) error {
	switch component {
	case "", ".", "..":
		return fmt.Errorf("%w: %q", ErrUnsafePath, component)
	}
	// A slash or backslash would change the path shape; a colon is a Windows
	// volume separator. Both are rejected on every target so a torrent is
	// safe on all of them.
	if strings.ContainsAny(component, "/\\:") || strings.ContainsRune(component, 0) {
		return fmt.Errorf("%w: %q", ErrUnsafePath, component)
	}
	if filepath.IsAbs(component) {
		return fmt.Errorf("%w: %q", ErrUnsafePath, component)
	}
	return nil
}

// confineDir resolves dir and requires it to be inside dataDir. The data
// directory is the only place a client writes.
func confineDir(dataDir, dir string) (string, error) {
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	target, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	root = resolveExistingPath(root)
	target = resolveExistingPath(target)
	if !pathInside(root, target) {
		return "", fmt.Errorf("%w: %s is outside %s", ErrUnsafePath, dir, dataDir)
	}
	return target, nil
}

// resolveExistingPath resolves symlinks in the longest existing prefix of
// path. It keeps the rest of the path unchanged.
func resolveExistingPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolveExistingPath(parent), filepath.Base(path))
}

func pathInside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// resolveTorrentPath joins a validated torrent file path to root and proves
// the result stays inside root.
func resolveTorrentPath(root, name string) (string, error) {
	if name == "" {
		return "", ErrUnsafePath
	}
	path := filepath.Join(root, filepath.FromSlash(name))
	if !pathInside(root, path) {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	return path, nil
}

type torrentFile struct {
	path   string // slash-separated, relative to the torrent root
	offset int64
	length int64
}

type torrentLayout struct {
	pieceLength int64
	pieces      [][sha1.Size]byte
	files       []torrentFile
	total       int64
	name        string // multi-file torrent name; empty for a single file
}

func newTorrentLayout(info *metainfo.Info) (*torrentLayout, error) {
	if err := validateTorrentInfo(info); err != nil {
		return nil, err
	}
	layout := &torrentLayout{pieceLength: info.PieceLength}
	if info.HasV2() {
		return nil, errors.New("swarm: torrent is not a BitTorrent v1 torrent")
	}
	if len(info.Files) > 0 {
		layout.name = info.BestName()
	}
	if layout.pieceLength <= 0 {
		return nil, errors.New("swarm: torrent has no piece length")
	}
	if len(info.Pieces)%sha1.Size != 0 {
		return nil, errors.New("swarm: torrent has a truncated piece hash list")
	}
	layout.pieces = make([][sha1.Size]byte, len(info.Pieces)/sha1.Size)
	for i := range layout.pieces {
		copy(layout.pieces[i][:], info.Pieces[i*sha1.Size:(i+1)*sha1.Size])
	}
	for _, fi := range info.UpvertedFiles() {
		name := ""
		if len(info.Files) == 0 {
			name = info.BestName()
		} else {
			name = strings.Join(fi.BestPath(), "/")
		}
		layout.files = append(layout.files, torrentFile{
			path:   name,
			offset: fi.TorrentOffset,
			length: fi.Length,
		})
		layout.total += fi.Length
	}
	wantPieces := 0
	if layout.pieceLength > 0 {
		wantPieces = int((layout.total + layout.pieceLength - 1) / layout.pieceLength)
	}
	if len(layout.pieces) != wantPieces {
		return nil, fmt.Errorf("swarm: torrent has %d piece hashes, want %d", len(layout.pieces), wantPieces)
	}
	return layout, nil
}

// selectedFiles returns indexes into layout.files. An empty names list selects
// every file.
func (l *torrentLayout) selectedFiles(names []string) ([]int, error) {
	if len(names) == 0 {
		selected := make([]int, len(l.files))
		for i := range l.files {
			selected[i] = i
		}
		return selected, nil
	}
	byName := make(map[string]int, len(l.files))
	for i, f := range l.files {
		byName[f.path] = i
	}
	if l.name != "" {
		for i, f := range l.files {
			key := l.name + "/" + f.path
			if _, exists := byName[key]; !exists {
				byName[key] = i
			}
		}
	}
	selected := make([]int, 0, len(names))
	seen := make(map[int]bool, len(names))
	for _, name := range names {
		i, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("swarm: file %q is not in the torrent", name)
		}
		if !seen[i] {
			selected = append(selected, i)
			seen[i] = true
		}
	}
	return selected, nil
}

// neededPieces returns the pieces that contain at least one byte of the
// selected files.
func (l *torrentLayout) neededPieces(selected []int) []int {
	seen := make(map[int]bool)
	var pieces []int
	for _, i := range selected {
		f := l.files[i]
		if f.length == 0 {
			continue
		}
		first := int(f.offset / l.pieceLength)
		last := int((f.offset + f.length - 1) / l.pieceLength)
		for p := first; p <= last; p++ {
			if !seen[p] {
				seen[p] = true
				pieces = append(pieces, p)
			}
		}
	}
	sort.Ints(pieces)
	return pieces
}

func (l *torrentLayout) selectedBytes(selected []int) int64 {
	var total int64
	for _, i := range selected {
		total += l.files[i].length
	}
	return total
}

// completedBytes reports the selected files whose every piece is complete.
func (l *torrentLayout) completedBytes(pieces []bool, selected []int) int64 {
	var completed int64
	for _, i := range selected {
		f := l.files[i]
		if f.length == 0 {
			completed += 0
			continue
		}
		first := int(f.offset / l.pieceLength)
		last := int((f.offset + f.length - 1) / l.pieceLength)
		all := true
		for p := first; p <= last; p++ {
			if p >= len(pieces) || !pieces[p] {
				all = false
				break
			}
		}
		if all {
			completed += f.length
		}
	}
	return completed
}
