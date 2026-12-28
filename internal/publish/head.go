package publish

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
)

// ExportHeadOptions names the ingest machine's work directory and the
// handoff file to create. Export needs no private key and no network.
type ExportHeadOptions struct {
	WorkDir string
	OutPath string
	// Out is an alias for OutPath.
	Out string
	Now time.Time
}

// ExportHeadResult is the handoff written by ExportHead.
type ExportHeadResult struct {
	Head    index.HeadExport
	Path    string
	WorkDir string
}

// ExportHead writes the current verified head and the dataset and entry rows
// an offline operator needs. It reads the work directory only. It accepts an
// optional context for symmetry with the other publish entry points.
func ExportHead(args ...any) (ExportHeadResult, error) {
	var options ExportHeadOptions
	for _, arg := range args {
		switch value := arg.(type) {
		case ExportHeadOptions:
			options = value
		case *ExportHeadOptions:
			if value != nil {
				options = *value
			}
		case context.Context:
			// Export reads no network, so the context only makes the call
			// shape match the other publish operations.
		case nil:
		default:
			return ExportHeadResult{}, fmt.Errorf("publish: unsupported ExportHead argument %T", arg)
		}
	}
	var result ExportHeadResult
	if options.WorkDir == "" {
		return result, errors.New("publish: --work-dir is required")
	}
	if options.OutPath == "" {
		options.OutPath = options.Out
	}
	if options.OutPath == "" {
		return result, errors.New("publish: --export-head requires a file")
	}
	now := options.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	work, verified, _, err := openVerifiedIndex(options.WorkDir, now)
	if err != nil {
		return result, err
	}
	defer work.Unlock()
	head, err := index.BuildHeadExport(verified.Root.StatementID(), verified.Log, verified.KeySet)
	if err != nil {
		return result, fmt.Errorf("publish: build head handoff: %w", err)
	}
	data := head.Encode()
	if data == nil {
		return result, errors.New("publish: head handoff cannot be encoded")
	}
	if err := writeNewPublicFile(options.OutPath, data, 0o600); err != nil {
		return result, fmt.Errorf("publish: write head handoff %q: %w", options.OutPath, err)
	}
	result.Head = head
	result.Path = options.OutPath
	result.WorkDir = work.Root
	return result, nil
}

// openVerifiedIndex opens an existing archive work directory and verifies its
// index without reading a private key. The feed address is only a container
// for the root hash during verification; the hint does not enter any check.
func openVerifiedIndex(workDir string, now time.Time) (work *WorkDir, verified index.DirectoryVerification, address keys.FeedAddress, err error) {
	work, err = OpenWorkDir(workDir, false)
	if err != nil {
		return nil, verified, address, err
	}
	lockedWork := work
	release := true
	defer func() {
		if release && lockedWork != nil {
			_ = lockedWork.Unlock()
		}
	}()
	if err = work.Lock(); err != nil {
		return nil, verified, address, err
	}
	if err = recoverInterruptedCommit(work.Root); err != nil {
		return nil, verified, address, fmt.Errorf("publish: recover interrupted commit: %w", err)
	}
	indexPath := work.IndexDir()
	info, err := os.Lstat(indexPath)
	if err != nil {
		return nil, verified, address, fmt.Errorf("publish: inspect existing index: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, verified, address, fmt.Errorf("publish: %s is not a real directory", indexPath)
	}
	rootBytes, err := readFileIfRegular(filepath.Join(indexPath, index.IndexRootFile))
	if err != nil {
		return nil, verified, address, fmt.Errorf("publish: read existing root statement: %w", err)
	}
	root, err := keys.ParseRootStatement(rootBytes)
	if err != nil {
		return nil, verified, address, fmt.Errorf("publish: parse existing root statement: %w", err)
	}

	state, haveState, stateErr := readPublishState(work)
	if stateErr != nil {
		var parseErr *publishStateParseError
		if !errors.As(stateErr, &parseErr) {
			return nil, verified, address, stateErr
		}
		// publish-state is a cache; a malformed file is rebuilt from the
		// verified index and the signed record.
		haveState = false
	}
	rootHash := sha256.Sum256(rootBytes)
	verifyAddress, err := keys.NewFeedAddress(rootBytes, root.OperatorKey)
	if err != nil {
		return nil, verified, address, fmt.Errorf("publish: build feed address: %w", err)
	}
	verified, err = index.VerifyDirectory(verifyAddress, indexPath, now)
	if err != nil {
		return nil, verified, address, fmt.Errorf("publish: existing index directory does not verify: %w", err)
	}

	// The state is a cache: a wrong feed's address must not block the
	// verified index. Keep a matching address for its hint, and rebuild
	// any other one from the verified root and the original feed key
	// hint in key history, not from the current key after a rotation.
	address = verifyAddress
	usedState := false
	if haveState {
		if parsed, err := keys.ParseFeedAddress(state.Address); err == nil && parsed.RootHash == rootHash {
			address = parsed
			usedState = true
		}
	}
	if !usedState {
		if cached, ok := addressFromRootItem(work, rootBytes); ok {
			address = cached
		} else if len(verified.KeySet.FeedKey) == keys.PublicKeySize {
			address, err = keys.NewFeedAddress(rootBytes, verified.KeySet.FeedKey)
			if err != nil {
				return nil, verified, address, fmt.Errorf("publish: build feed address: %w", err)
			}
		}
	}
	release = false
	return work, verified, address, nil
}

func writeNewPublicFile(path string, data []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	// The caller named this output path. Leave a partially written new
	// file for them to inspect rather than deleting a path outside the
	// data directory.
	if err := writeAll(file, data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
