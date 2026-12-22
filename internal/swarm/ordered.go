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
// file inside dir with no symbolic-link path components; escapes are refused.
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
	rootPath, err := filepath.Abs(dir)
	if err != nil {
		return Torrent{}, err
	}
	rootInfo, err := os.Stat(rootPath)
	if err != nil {
		return Torrent{}, err
	}
	if !rootInfo.IsDir() {
		return Torrent{}, fmt.Errorf("swarm: %s is not a directory", dir)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return Torrent{}, err
	}
	defer root.Close()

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
		fileInfo, err := lstatNoSymlinkComponents(root, name)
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
		name := strings.Join(file.BestPath(), "/")
		fileInfo, err := lstatNoSymlinkComponents(root, name)
		if err != nil {
			return nil, err
		}
		if !fileInfo.Mode().IsRegular() {
			return nil, fmt.Errorf("swarm: torrent file %q is not a regular file", name)
		}
		return root.Open(filepath.FromSlash(name))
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

// lstatNoSymlinkComponents inspects every component of a slash-separated
// relative path through root and returns the final component's FileInfo.
// It refuses symbolic links instead of following them, so a parent directory
// cannot redirect a torrent read outside the directory root was opened on.
func lstatNoSymlinkComponents(root *os.Root, name string) (os.FileInfo, error) {
	components := strings.Split(name, "/")
	var info os.FileInfo
	for i := range components {
		component := strings.Join(components[:i+1], "/")
		var err error
		info, err = root.Lstat(component)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %q has symbolic link component %q", ErrUnsafePath, name, component)
		}
	}
	return info, nil
}
