// Package archivefs confines the destructive filesystem operations of the
// archive's work directory. AGENTS.md rule 7 keeps os.Remove, os.RemoveAll
// and os.Rename in internal/store and the archive work-directory packages;
// this is the archive-side boundary used by dataset packing.
package archivefs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrOutside means a path would leave the archive work directory.
var ErrOutside = errors.New("path escapes the archive work directory")

// Dir is an archive work directory. Its destructive methods accept paths
// relative to the directory and refuse lexical or symbolic-link escapes.
type Dir struct {
	root string
}

// Open resolves an existing archive work directory.
func Open(root string) (*Dir, error) {
	if root == "" {
		return nil, errors.New("archive work directory is empty")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("archive work directory %s is not a directory", root)
	}
	return &Dir{root: resolved}, nil
}

// Resolve returns the absolute path of a relative name, refusing a name
// that could leave the work directory through a symbolic link.
func (d *Dir) Resolve(name string) (string, error) {
	if d == nil || d.root == "" {
		return "", errors.New("archive work directory is not open")
	}
	if name == "" || filepath.IsAbs(name) {
		return "", fmt.Errorf("%w: %q", ErrOutside, name)
	}
	clean := filepath.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q", ErrOutside, name)
	}

	path := filepath.Join(d.root, clean)
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	if !pathWithin(d.root, parent) {
		return "", fmt.Errorf("%w: %q", ErrOutside, name)
	}
	return path, nil
}

// Remove deletes one file or empty directory inside the work directory.
func (d *Dir) Remove(name string) error {
	path, err := d.Resolve(name)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// RemoveAll deletes a file or directory tree inside the work directory.
func (d *Dir) RemoveAll(name string) error {
	path, err := d.Resolve(name)
	if err != nil {
		return err
	}
	return os.RemoveAll(path)
}

// Rename moves a file or directory within the work directory.
func (d *Dir) Rename(oldName, newName string) error {
	oldPath, err := d.Resolve(oldName)
	if err != nil {
		return err
	}
	newPath, err := d.Resolve(newName)
	if err != nil {
		return err
	}
	return os.Rename(oldPath, newPath)
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}
