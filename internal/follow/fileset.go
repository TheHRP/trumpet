package follow

import (
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/TheHRP/trumpet/internal/swarm"
)

// verifyIndexFileSet checks that dir contains exactly the files the torrent
// metadata names. A candidate that omits an old file must not pass by
// borrowing the held version's copy, and a folder with extra files is not a
// clean index directory.
func verifyIndexFileSet(dir string, metadata []byte) error {
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return err
	}
	if len(info.Files) == 0 || len(info.FileLengths) != len(info.Files) {
		return fmt.Errorf("follow: index metadata has no file lengths")
	}
	expected := make(map[string]int64, len(info.Files))
	for i, name := range info.Files {
		expected[name] = info.FileLengths[i]
	}
	seen := make(map[string]bool, len(expected))
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("follow: index path %s is not a regular file", name)
		}
		want, ok := expected[name]
		if !ok {
			return fmt.Errorf("follow: index file %s is not named by the torrent", name)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() != want {
			return fmt.Errorf("follow: index file %s is %d bytes, torrent names %d", name, info.Size(), want)
		}
		seen[name] = true
		return nil
	})
	if err != nil {
		return err
	}
	for name := range expected {
		if !seen[name] {
			return fmt.Errorf("follow: index file %s named by the torrent is missing", name)
		}
	}
	return nil
}
