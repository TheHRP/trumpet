package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// ForkOptions are the inputs that start a fork. OldIndexDir is the old feed's
// index: a follower's index/<info hash> folder, or an archive's index folder.
type ForkOptions struct {
	OldIndexDir       string
	WorkDir           string
	FeedKeyPath       string
	RootPath          string
	PolicyPath        string
	KeyStatementPaths []string
	Now               time.Time
	Stderr            io.Writer
}

// ForkResult is the outcome of starting a fork.
type ForkResult struct {
	Result
	// OldFeed is the old feed's root Statement ID.
	OldFeed string
	// Adopted is the number of adopted entries, so also the cutoff's position.
	Adopted int
	// Left is every old entry after the cutoff.
	Left []index.LogEntry
	// State is the old feed's whole log state, for naming the datasets in Left.
	State index.LogState
}

// Fork writes the first index version of a fork in a new work directory. The
// fork's root statement names the old feed and the cutoff. It only reads the
// old index, needs no key of the old feed and opens no network connection.
func Fork(ctx context.Context, options ForkOptions) (ForkResult, error) {
	var result ForkResult
	switch {
	case options.WorkDir == "":
		return result, errors.New("publish: --work-dir is required")
	case options.FeedKeyPath == "":
		return result, errors.New("publish: --feed-key is required")
	}
	run := &publishRun{
		ctx: ctx,
		options: Options{
			WorkDir:           options.WorkDir,
			FeedKeyPath:       options.FeedKeyPath,
			RootPath:          options.RootPath,
			PolicyPath:        options.PolicyPath,
			KeyStatementPaths: options.KeyStatementPaths,
		},
		client: swarm.NewOfflineClient(),
		now:    options.Now,
		stderr: options.Stderr,
	}
	if run.now.IsZero() {
		run.now = time.Now().UTC()
	}
	if run.stderr == nil {
		run.stderr = io.Discard
	}
	defer func() {
		if run.work != nil {
			removeManagedTempDirIfEmpty(run.work.Root)
			_ = run.work.Unlock()
		}
	}()

	oldDir, err := filepath.Abs(options.OldIndexDir)
	if err != nil {
		return result, fmt.Errorf("publish: resolve old index directory: %w", err)
	}
	workDir, err := filepath.Abs(options.WorkDir)
	if err != nil {
		return result, fmt.Errorf("publish: resolve work directory: %w", err)
	}
	if pathInside(resolvePathAllowMissing(oldDir), resolvePathAllowMissing(workDir)) {
		return result, fmt.Errorf("publish: work directory %s is inside the old index %s, which --fork must not change", options.WorkDir, options.OldIndexDir)
	}
	first, err := workDirIsFirstMode(options.WorkDir, false)
	if err != nil {
		return result, err
	}
	// An interrupted first run leaves a managed temporary directory. Only
	// loadIdentity, which holds the lock, can say whether an index is there.
	if first || hasManagedTempDirs(options.WorkDir) {
		if err := run.loadIdentity(); err != nil {
			return result, err
		}
	}
	if !run.first {
		return result, fmt.Errorf("publish: work directory %s already holds a feed; --fork starts a new one", options.WorkDir)
	}
	if !run.root.IsFork() {
		return result, errors.New("publish: the root statement does not name an old feed; make it with `trumpet keys root --fork-of`")
	}

	adoption, err := index.Adopt(options.OldIndexDir, run.root.Adoption.Cutoff, run.now)
	if err != nil {
		return result, fmt.Errorf("publish: %w", err)
	}
	if adoption.Names != run.root.Adoption {
		return result, fmt.Errorf("publish: %w: %s gives feed %s with key statements %s, but the root statement names feed %s with %s",
			index.ErrAdoption, options.OldIndexDir, adoption.Names.Feed, adoption.Names.Statements, run.root.Adoption.Feed, run.root.Adoption.Statements)
	}
	run.adopted = adoption.Feeds
	for _, segment := range adoption.Segments {
		run.existingSegs = append(run.existingSegs, segment.Entries)
		result.Adopted += len(segment.Entries)
	}
	run.oldSegments = len(run.existingSegs)
	run.oldHead = run.root.Adoption.Cutoff
	if err := run.resolveKeys(nil); err != nil {
		return result, err
	}
	if result.Result, err = run.finish(); err != nil {
		return result, err
	}
	result.OldFeed = adoption.Names.Feed
	result.Left = adoption.Left
	result.State = adoption.Old.Log.State()
	return result, nil
}
