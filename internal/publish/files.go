package publish

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// copyTree copies src into dst without following symbolic links. Existing
// regular files are hard-linked when possible because index versions are
// immutable; a copy fallback keeps the staging step portable.
func copyTree(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		from := filepath.Join(src, name)
		to := filepath.Join(dst, name)
		info, err := os.Lstat(from)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if err := os.Mkdir(to, info.Mode().Perm()); err != nil {
				return err
			}
			if err := copyTree(from, to); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := copyFile(from, to, info.Mode().Perm()); err != nil {
				return err
			}
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(from)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, to); err != nil {
				return err
			}
		default:
			return fmt.Errorf("publish: %s is not a regular file or directory", from)
		}
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = out.Close()
		if !ok {
			_ = os.Remove(dst)
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}

// commitDatasetDirectory moves a packed dataset directory to its
// content-addressed final name. It returns same == true when the final
// directory already existed with the same bytes and the staging directory
// was removed.
func commitDatasetDirectory(source, final string) (same bool, err error) {
	info, err := os.Lstat(final)
	switch {
	case err == nil:
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("publish: %s exists and is not a real directory", final)
		}
		equal, err := sameTree(source, final)
		if err != nil {
			return false, err
		}
		if !equal {
			return false, fmt.Errorf("publish: dataset directory %s already exists with different bytes", final)
		}
		if err := os.RemoveAll(source); err != nil {
			return false, err
		}
		return true, nil
	case !os.IsNotExist(err):
		return false, err
	}
	if err := os.Rename(source, final); err != nil {
		return false, err
	}
	return false, nil
}

func sameTree(a, b string) (bool, error) {
	left, err := treeFiles(a)
	if err != nil {
		return false, err
	}
	right, err := treeFiles(b)
	if err != nil {
		return false, err
	}
	if len(left) != len(right) {
		return false, nil
	}
	for name, leftInfo := range left {
		rightInfo, ok := right[name]
		if !ok || leftInfo.dir != rightInfo.dir {
			return false, nil
		}
		if leftInfo.dir {
			continue
		}
		if leftInfo.size != rightInfo.size {
			return false, nil
		}
		same, err := sameFileContents(filepath.Join(a, name), filepath.Join(b, name))
		if err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

type treeEntry struct {
	dir  bool
	size int64
	mode os.FileMode
}

func treeFiles(root string) (map[string]treeEntry, error) {
	result := make(map[string]treeEntry)
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("publish: %s is a symbolic link", path)
		}
		result[rel] = treeEntry{dir: info.IsDir(), size: info.Size(), mode: info.Mode()}
		return nil
	})
	return result, err
}

func sameFileContents(a, b string) (bool, error) {
	left, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer left.Close()
	right, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer right.Close()

	leftBuffer := make([]byte, 128*1024)
	rightBuffer := make([]byte, 128*1024)
	for {
		leftN, leftErr := left.Read(leftBuffer)
		rightN, rightErr := right.Read(rightBuffer)
		if leftN != rightN || !bytes.Equal(leftBuffer[:leftN], rightBuffer[:rightN]) {
			return false, nil
		}
		if leftErr != nil || rightErr != nil {
			if leftErr != nil && rightErr != nil {
				return true, nil
			}
			return false, nil
		}
	}
}

// ensureRealDir requires path to be a real directory, never a symbolic
// link. When create is true it creates the directory first; the check is
// repeated afterwards so a link cannot redirect the write.
func ensureRealDir(path string, create bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && create {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("publish: %s is not a real directory", path)
	}
	return nil
}
