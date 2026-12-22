package index_test

import (
	"io/fs"
	"path/filepath"
)

// scaleDirectoryUsage returns the sum of file lengths and the blocks the
// filesystem actually allocated for them.
func scaleDirectoryUsage(dir string) (int64, int64) {
	var bytes, allocated int64
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		bytes += info.Size()
		allocated += scaleAllocatedBytes(info)
		return nil
	})
	if allocated < bytes {
		allocated = bytes
	}
	return bytes, allocated
}
