package follow

import (
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// checkIndexSize applies the configured ceiling to the total payload size the
// metadata names. The metadata is already tied to the info hash at this point,
// so the sum cannot be understated.
func checkIndexSize(metadata []byte, max int64) error {
	if len(metadata) > MaxIndexMetadataBytes {
		return fmt.Errorf("%w: metadata is %d bytes, limit is %d", ErrIndexTooLarge, len(metadata), MaxIndexMetadataBytes)
	}
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return err
	}
	if len(info.Files) > MaxIndexFiles {
		return fmt.Errorf("%w: index names %d files, limit is %d", ErrIndexTooLarge, len(info.Files), MaxIndexFiles)
	}
	var total int64
	for _, size := range info.FileSizes {
		if size < 0 || total > int64(^uint64(0)>>1)-size {
			return fmt.Errorf("follow: index size overflows int64")
		}
		total += size
	}
	if max > 0 && total > max {
		return fmt.Errorf("%w: index is %d bytes, limit is %d", ErrIndexTooLarge, total, max)
	}
	return nil
}

func validIndexLayoutPath(name string) bool {
	// A fork's index carries the old feed's root and key statements, one adopted
	// folder inside another for a fork of a fork.
	depth := 0
	for strings.HasPrefix(name, index.IndexAdoptedDirectory+"/") {
		name = strings.TrimPrefix(name, index.IndexAdoptedDirectory+"/")
		depth++
	}
	if depth > index.MaxAdoptedDepth {
		return false
	}
	if depth > 0 && name != index.IndexRootFile && !strings.HasPrefix(name, index.IndexKeyStatementsDirectory+"/") {
		return false
	}
	if name == "root.txt" || name == "policy.txt" {
		return true
	}
	if strings.HasPrefix(name, "segments/") {
		rest := strings.TrimPrefix(name, "segments/")
		if len(rest) != 6 {
			return false
		}
		for i := 0; i < len(rest); i++ {
			if rest[i] < '0' || rest[i] > '9' {
				return false
			}
		}
		return rest != "000000"
	}
	if strings.HasPrefix(name, "key-statements/") {
		rest := strings.TrimPrefix(name, "key-statements/")
		dash := strings.IndexByte(rest, '-')
		if dash <= 0 || dash == len(rest)-1 {
			return false
		}
		sequence, id := rest[:dash], rest[dash+1:]
		if !strings.HasSuffix(id, ".txt") {
			return false
		}
		id = strings.TrimSuffix(id, ".txt")
		if sequence[0] == '0' {
			return false
		}
		for i := 0; i < len(sequence); i++ {
			if sequence[i] < '0' || sequence[i] > '9' {
				return false
			}
		}
		if len(id) != 52 {
			return false
		}
		for i := 0; i < len(id); i++ {
			if (id[i] < 'a' || id[i] > 'z') && (id[i] < '2' || id[i] > '7') {
				return false
			}
		}
		return true
	}
	if strings.HasPrefix(name, "padding/") {
		rest := strings.TrimPrefix(name, "padding/")
		dash := strings.IndexByte(rest, '-')
		if dash <= 0 || dash == len(rest)-1 {
			return false
		}
		for _, part := range []string{rest[:dash], rest[dash+1:]} {
			if part == "" || (len(part) > 1 && part[0] == '0') {
				return false
			}
			for i := 0; i < len(part); i++ {
				if part[i] < '0' || part[i] > '9' {
					return false
				}
			}
		}
		return true
	}
	return false
}

// validateIndexMetadataFiles rejects a candidate whose file list can never
// form a safe directory: duplicate paths, unsafe paths, or a file that is also
// a parent directory of another file.
func validateIndexMetadataFiles(metadata []byte, rootID string) error {
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return err
	}
	if info.PieceLength != index.IndexPieceSize {
		return fmt.Errorf("%w: piece length is %d, want %d", errUnsafeIndexMetadata, info.PieceLength, index.IndexPieceSize)
	}
	if info.Name != "trumpet-index-"+rootID {
		return fmt.Errorf("%w: torrent name is %q", errUnsafeIndexMetadata, info.Name)
	}
	if len(info.Files) == 0 {
		return fmt.Errorf("%w: metadata names no files", errUnsafeIndexMetadata)
	}
	files := make(map[string]bool, len(info.Files))
	folded := make(map[string]bool, len(info.Files))
	directories := make(map[string]bool)
	for i, name := range info.Files {
		if name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, ":") || strings.Contains(name, "\\") || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("%w: unsafe path %q", errUnsafeIndexMetadata, name)
		}
		for _, part := range strings.Split(name, "/") {
			if len(part) > 255 {
				return fmt.Errorf("%w: path component in %q is too long", errUnsafeIndexMetadata, name)
			}
		}
		if !validIndexLayoutPath(name) {
			return fmt.Errorf("%w: %q is not an index layout path", errUnsafeIndexMetadata, name)
		}
		if info.FileSizes[i] == 0 && name != "policy.txt" {
			return fmt.Errorf("%w: %q is empty", errUnsafeIndexMetadata, name)
		}
		fold := strings.ToLower(name)
		if files[name] || folded[fold] {
			return fmt.Errorf("%w: duplicate path %q", errUnsafeIndexMetadata, name)
		}
		files[name] = true
		folded[fold] = true
		parts := strings.Split(name, "/")
		for i := 1; i < len(parts); i++ {
			directories[strings.Join(parts[:i], "/")] = true
		}
	}
	for name := range files {
		if directories[name] {
			return fmt.Errorf("%w: %q is both a file and a directory", errUnsafeIndexMetadata, name)
		}
	}
	return nil
}

// verifyIndexFileSet checks that dir contains exactly the files the torrent
// metadata names. A candidate that omits an old file must not pass by
// borrowing the held version's copy, and a folder with extra files is not a
// clean index directory.
func verifyIndexFileSet(dir string, metadata []byte) error {
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return err
	}
	if len(info.Files) == 0 || len(info.FileSizes) != len(info.Files) {
		return fmt.Errorf("follow: index metadata has no file lengths")
	}
	expected := make(map[string]int64, len(info.Files))
	for i, name := range info.Files {
		if _, exists := expected[name]; exists {
			return fmt.Errorf("follow: index metadata names %s twice", name)
		}
		expected[name] = info.FileSizes[i]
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
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("follow: index path %s is not a regular file", name)
		}
		want, ok := expected[name]
		if !ok {
			return fmt.Errorf("follow: index file %s is not named by the torrent", name)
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
