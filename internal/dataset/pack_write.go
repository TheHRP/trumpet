package dataset

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	archivefs "github.com/TheHRP/trumpet/internal/archive/fs"
)

const (
	tempSuffix    = ".trumpet-tmp"
	ownerSuffix   = ".owner"
	ownerContents = "trumpet packing temporary directory\nformat 1\n"
)

func tempName(datasetName string) string {
	return "." + datasetName + tempSuffix
}

func ownerName(datasetName string) string {
	return tempName(datasetName) + ownerSuffix
}

// cleanTemporary removes only staging directories that carry the marker
// this package writes. A directory that merely looks similar is left alone.
func cleanTemporary(destination string, protected ...string) error {
	entries, err := os.ReadDir(destination)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read destination: %w", err)
	}
	dir, err := archivefs.Open(destination)
	if err != nil {
		return fmt.Errorf("open destination for cleanup: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, ".") ||
			!strings.HasSuffix(name, tempSuffix+ownerSuffix) {
			continue
		}
		ownerPath := filepath.Join(destination, name)
		ownerInfo, err := os.Lstat(ownerPath)
		if err != nil || !ownerInfo.Mode().IsRegular() {
			continue
		}
		contents, err := os.ReadFile(ownerPath)
		if err != nil || string(contents) != ownerContents {
			continue
		}
		temp := filepath.Join(destination, name[:len(name)-len(ownerSuffix)])
		resolvedTemp := resolvePathAllowMissing(temp)
		protectedPath := false
		for _, root := range protected {
			if pathsOverlap(resolvedTemp, root) {
				protectedPath = true
				break
			}
		}
		if protectedPath {
			// Never remove the collection being packed, even if a caller
			// chose a destination that contains it.
			continue
		}
		tempName := name[:len(name)-len(ownerSuffix)]
		info, err := os.Lstat(temp)
		if err == nil && info.IsDir() {
			if err := dir.RemoveAll(tempName); err != nil {
				return fmt.Errorf("remove interrupted packing directory %s: %w", temp, err)
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect interrupted packing directory %s: %w", temp, err)
		}
		if err := dir.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove packing marker %s: %w", ownerPath, err)
		}
	}
	return nil
}

func writeDatasetPlans(destination string, plans []*datasetPlan, copyMode bool, protected ...string) error {
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return fmt.Errorf("create destination: %w", err)
	}
	dir, err := archivefs.Open(destination)
	if err != nil {
		return fmt.Errorf("open destination for writing: %w", err)
	}
	if err := cleanTemporary(destination, protected...); err != nil {
		return err
	}
	for _, plan := range plans {
		if err := writeDatasetPlan(dir, destination, plan, copyMode); err != nil {
			_ = cleanTemporary(destination, protected...)
			return err
		}
	}
	return nil
}

func writeDatasetPlan(dir *archivefs.Dir, destination string, plan *datasetPlan, copyMode bool) error {
	final := filepath.Join(destination, plan.name)
	temp := filepath.Join(destination, tempName(plan.name))
	owner := filepath.Join(destination, ownerName(plan.name))

	if err := writeOwner(owner); err != nil {
		return err
	}
	keep := false
	createdTemp := false
	defer func() {
		if !keep {
			if createdTemp {
				_ = dir.RemoveAll(tempName(plan.name))
			}
			_ = dir.Remove(ownerName(plan.name))
		}
	}()

	if err := os.Mkdir(temp, 0o755); err != nil {
		return fmt.Errorf("create temporary dataset directory: %w", err)
	}
	createdTemp = true

	hashes := make([]string, 0, len(plan.stored))
	for hash := range plan.stored {
		hashes = append(hashes, hash)
	}
	sort.Strings(hashes)
	for _, hash := range hashes {
		stored := plan.stored[hash]
		dir := filepath.Join(temp, hash[:2])
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create stored file directory: %w", err)
		}
		path := filepath.Join(dir, hash)
		var err error
		switch {
		case stored.part:
			err = copyPart(path, stored)
		case copyMode:
			err = copyStoredFile(path, stored)
		default:
			err = linkStoredFile(path, stored)
		}
		if err != nil {
			return &FileError{Path: stored.entry.Path, Err: err}
		}
	}

	// Duplicate content is stored once, but every other path that names it
	// is still checked against the hash recorded at scan time.
	for _, entry := range plan.entries {
		stored, ok := plan.stored[entry.entry.Hash]
		if ok && sameSource(stored, entry) {
			continue
		}
		if err := verifyPlannedFile(entry); err != nil {
			return &FileError{Path: entry.entry.Path, Err: err}
		}
	}

	if err := writeMetadata(temp, plan); err != nil {
		return err
	}

	existing, err := os.Lstat(final)
	switch {
	case err == nil:
		if !existing.IsDir() {
			return fmt.Errorf("%w: %s is not a directory", ErrDatasetExists, final)
		}
		same, err := sameTree(temp, final)
		if err != nil {
			return err
		}
		if !same {
			return fmt.Errorf("%w: %s", ErrDatasetExists, final)
		}
		if err := dir.RemoveAll(tempName(plan.name)); err != nil {
			return fmt.Errorf("remove duplicate staging directory: %w", err)
		}
	case errors.Is(err, os.ErrNotExist):
		if err := dir.Rename(tempName(plan.name), plan.name); err != nil {
			return fmt.Errorf("rename dataset directory: %w", err)
		}
	default:
		return fmt.Errorf("inspect destination dataset: %w", err)
	}

	if err := dir.Remove(ownerName(plan.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove packing marker: %w", err)
	}
	keep = true
	return nil
}

func writeOwner(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create packing marker: %w", err)
	}
	_, writeErr := io.WriteString(file, ownerContents)
	closeErr := file.Close()
	if writeErr != nil {
		return fmt.Errorf("write packing marker: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close packing marker: %w", closeErr)
	}
	return nil
}

func sameSource(a, b plannedEntry) bool {
	return a.source == b.source && a.offset == b.offset && a.size == b.size
}

func copyStoredFile(destination string, stored plannedEntry) error {
	source, before, err := openSource(stored.source, stored.info, stored.fullSize)
	if err != nil {
		return err
	}
	defer source.Close()

	target, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(target, hash), source)
	closeErr := target.Close()
	after, statErr := source.Stat()

	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if statErr != nil {
		return statErr
	}
	if written != stored.size || !sameReadSnapshot(before, after) {
		return ErrFileChanged
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != stored.entry.Hash {
		return ErrFileChanged
	}
	return nil
}

func linkStoredFile(destination string, stored plannedEntry) error {
	source, _, err := openSource(stored.source, stored.info, stored.fullSize)
	if err != nil {
		return err
	}
	if err := source.Close(); err != nil {
		return err
	}

	if err := os.Link(stored.source, destination); err != nil {
		return fmt.Errorf("hard link: %w (use copy mode across filesystems)", err)
	}
	if err := verifyStoredFile(destination, stored); err != nil {
		return err
	}
	after, err := os.Lstat(stored.source)
	if err != nil {
		return err
	}
	if !os.SameFile(stored.info, after) || after.Size() != stored.fullSize {
		return ErrFileChanged
	}
	return nil
}

func verifyStoredFile(path string, stored plannedEntry) error {
	file, before, err := openSource(path, stored.info, stored.fullSize)
	if err != nil {
		return err
	}
	defer file.Close()

	hash := sha256.New()
	read, err := io.Copy(hash, file)
	after, statErr := file.Stat()
	if err != nil {
		return err
	}
	if statErr != nil {
		return statErr
	}
	if read != stored.size || !sameReadSnapshot(before, after) {
		return ErrFileChanged
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != stored.entry.Hash {
		return ErrFileChanged
	}
	return nil
}

func copyPart(destination string, part plannedEntry) error {
	source, before, err := openSource(part.source, part.info, part.fullSize)
	if err != nil {
		return err
	}
	defer source.Close()

	target, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	hash := sha256.New()
	section := io.NewSectionReader(source, part.offset, part.size)
	written, copyErr := io.Copy(io.MultiWriter(target, hash), section)
	closeErr := target.Close()
	after, statErr := source.Stat()

	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if statErr != nil {
		return statErr
	}
	if written != part.size || !sameReadSnapshot(before, after) {
		return ErrFileChanged
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != part.entry.Hash {
		return ErrFileChanged
	}
	return nil
}

func verifyPlannedFile(entry plannedEntry) error {
	if entry.part {
		// A part's bytes are verified while its dataset is written.
		return nil
	}
	return verifyStoredFile(entry.source, entry)
}

func writeMetadata(temp string, plan *datasetPlan) error {
	manifest, err := os.OpenFile(filepath.Join(temp, "manifest"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create manifest: %w", err)
	}
	writeErr := WriteManifest(manifest, plan.manifest)
	closeErr := manifest.Close()
	if writeErr != nil {
		return fmt.Errorf("write manifest: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close manifest: %w", closeErr)
	}

	if len(plan.wholes) == 0 {
		return nil
	}
	wholes, err := os.OpenFile(filepath.Join(temp, "wholes"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create wholes: %w", err)
	}
	writeErr = WriteWholes(wholes, plan.wholes)
	closeErr = wholes.Close()
	if writeErr != nil {
		return fmt.Errorf("write wholes: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close wholes: %w", closeErr)
	}
	return nil
}

// sameTree compares the exact file names and bytes of two directories.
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
	for path, leftInfo := range left {
		rightInfo, ok := right[path]
		if !ok || leftInfo.dir != rightInfo.dir {
			return false, nil
		}
		if leftInfo.dir {
			continue
		}
		if leftInfo.size != rightInfo.size {
			return false, nil
		}
		same, err := sameFileContents(filepath.Join(a, path), filepath.Join(b, path))
		if err != nil {
			return false, err
		}
		if !same {
			return false, nil
		}
	}
	return true, nil
}

type treeEntry struct {
	dir  bool
	size int64
}

func treeFiles(root string) (map[string]treeEntry, error) {
	entries := make(map[string]treeEntry)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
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
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return fmt.Errorf("unexpected entry in dataset: %s", path)
		}
		entries[filepath.ToSlash(rel)] = treeEntry{dir: info.IsDir(), size: info.Size()}
		if info.IsDir() {
			entries[filepath.ToSlash(rel)] = treeEntry{dir: true}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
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

	leftHash := sha256.New()
	rightHash := sha256.New()
	if _, err := io.Copy(leftHash, left); err != nil {
		return false, err
	}
	if _, err := io.Copy(rightHash, right); err != nil {
		return false, err
	}
	return string(leftHash.Sum(nil)) == string(rightHash.Sum(nil)), nil
}
