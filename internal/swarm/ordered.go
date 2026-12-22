package swarm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// BuildOrderedTorrent builds a public BitTorrent v1 torrent whose file list
// is exactly files, in that order, rather than a lexical sort of dir.
//
// It is for formats whose file order is part of the format. The index
// torrent is the example: its files are appended in version blocks, with
// each block padded to a piece boundary, so old pieces never move. Dataset
// torrents use Create/CreateNamed, which sorts by stored path.
//
// files are slash-separated relative paths. Every one must name a regular
// file directly inside dir; symbolic links and escapes are refused.
func BuildOrderedTorrent(ctx context.Context, dir, name string, pieceLength int64, files []string) (Torrent, error) {
	if err := ctx.Err(); err != nil {
		return Torrent{}, err
	}
	if pieceLength <= 0 {
		return Torrent{}, errors.New("swarm: piece length is not positive")
	}
	if err := validatePathComponent(name); err != nil {
		return Torrent{}, fmt.Errorf("swarm: invalid torrent name: %w", err)
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return Torrent{}, err
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		return Torrent{}, err
	}
	if !rootInfo.IsDir() {
		return Torrent{}, fmt.Errorf("swarm: %s is not a directory", dir)
	}

	info := &metainfo.Info{
		PieceLength: pieceLength,
		Name:        name,
		Files:       make([]metainfo.FileInfo, 0, len(files)),
	}
	seen := make(map[string]bool, len(files))
	for _, name := range files {
		if name == "" || strings.Contains(name, "\\") || path.IsAbs(name) || path.Clean(name) != name {
			return Torrent{}, fmt.Errorf("%w: %q", ErrUnsafePath, name)
		}
		if seen[name] {
			return Torrent{}, fmt.Errorf("swarm: duplicate torrent file %q", name)
		}
		seen[name] = true
		full := filepath.Join(root, filepath.FromSlash(name))
		if !pathInside(root, full) {
			return Torrent{}, fmt.Errorf("%w: %q", ErrUnsafePath, name)
		}
		fileInfo, err := os.Lstat(full)
		if err != nil {
			return Torrent{}, fmt.Errorf("swarm: torrent file %q: %w", name, err)
		}
		if !fileInfo.Mode().IsRegular() {
			return Torrent{}, fmt.Errorf("swarm: torrent file %q is not a regular file", name)
		}
		info.Files = append(info.Files, metainfo.FileInfo{
			Length: fileInfo.Size(),
			Path:   strings.Split(name, "/"),
		})
	}
	if len(info.Files) == 0 {
		return Torrent{}, fmt.Errorf("swarm: %s has no files", dir)
	}
	if err := validateTorrentInfo(info); err != nil {
		return Torrent{}, err
	}
	if err := info.GeneratePieces(func(file metainfo.FileInfo) (io.ReadCloser, error) {
		return os.Open(filepath.Join(root, filepath.FromSlash(strings.Join(file.BestPath(), "/"))))
	}); err != nil {
		return Torrent{}, fmt.Errorf("swarm: generate pieces: %w", err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		return Torrent{}, err
	}
	meta := metainfo.MetaInfo{InfoBytes: infoBytes}
	metadata, err := bencode.Marshal(meta)
	if err != nil {
		return Torrent{}, err
	}
	torrent := Torrent{Metadata: metadata}
	hash := meta.HashInfoBytes()
	copy(torrent.InfoHash[:], hash[:])
	return torrent, nil
}

type readCloser interface {
	Read(p []byte) (int, error)
	Close() error
}
