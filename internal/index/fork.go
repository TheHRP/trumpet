package index

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	// IndexAdoptedDirectory holds the old feed's root and key statements in a
	// fork's index. If the old feed was itself a fork, its own adopted folder
	// is inside this one.
	IndexAdoptedDirectory = "adopted"
	// MaxAdoptedDepth is how many adopted folders may sit inside each other.
	MaxAdoptedDepth = 8
)

var (
	// ErrAdoption means the adopted part of a fork's index does not match what
	// the fork's root statement commits to, or cannot be read by its own rules.
	ErrAdoption = errors.New("index: the adopted log does not match the fork's root statement")
	// ErrCutoffNotInLog means a cutoff is not an entry in the old feed's log.
	ErrCutoffNotInLog = fmt.Errorf("%w: the cutoff is not an entry in the old feed's log", ErrAdoption)
	// ErrAdoptedStatement means a key statement at or before the cutoff cannot
	// be adopted, because this release does not apply it.
	ErrAdoptedStatement = fmt.Errorf("%w: a key statement cannot be adopted", ErrAdoption)
)

// AdoptedFeed is one old feed whose log a fork adopts: its root statement and
// the key statements the fork commits to, in order of sequence and Statement ID.
type AdoptedFeed struct {
	Root       keys.RootStatement
	Statements []keys.Statement
}

// Adoption is what a new fork takes from a verified index of the old feed.
type Adoption struct {
	// Names is what the fork's root statement must say.
	Names keys.Adoption
	// Feeds is the old feed, then the feeds it adopted itself, newest first.
	Feeds []AdoptedFeed
	// Segments is the adopted log. The last segment ends at the cutoff.
	Segments []LogSegment
	// Left is every old entry after the cutoff, with the old feed's verdict.
	Left []LogEntry
	// Old is the old feed's whole verified index.
	Old DirectoryVerification
}

type adoptedFile struct {
	path string
	data []byte
}

// VerifyDirectoryRoot verifies an index directory against its own root
// statement. It says that the directory is consistent, not whose feed it is:
// the caller must show or compare Root.StatementID().
func VerifyDirectoryRoot(dir string, now time.Time) (DirectoryVerification, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return DirectoryVerification{}, directoryStepError(DirectoryStepRoot, "open directory", err)
	}
	defer root.Close()
	data, err := readDirectoryFile(root, IndexRootFile)
	if err != nil {
		return DirectoryVerification{}, directoryStepError(DirectoryStepRoot, "read "+IndexRootFile, err)
	}
	return VerifyDirectory(keys.FeedAddress{RootHash: keys.RootStatementHash(data)}, dir, now)
}

// Adopt verifies the old feed's index in dir and works out what a fork at
// cutoff adopts. It needs no key of the old feed and changes nothing in dir.
func Adopt(dir, cutoff string, now time.Time) (Adoption, error) {
	old, err := VerifyDirectoryRoot(dir, now)
	if err != nil {
		return Adoption{}, fmt.Errorf("index: the old feed's index does not verify: %w", err)
	}
	positions := entryPositions(old.Log.Entries)
	end := positions[cutoff]
	if end == 0 {
		return Adoption{}, fmt.Errorf("%w: %s", ErrCutoffNotInLog, cutoff)
	}
	base := 0
	if old.Root.IsFork() {
		base = positions[old.Root.Adoption.Cutoff]
	}
	if end < base {
		return Adoption{}, fmt.Errorf("%w: entry %d is before entry %d, where the old feed is itself a fork of %s; fork that feed instead", ErrAdoption, end, base, old.Root.Adoption.Feed)
	}
	statements, err := adoptableStatements(old, positions, end)
	if err != nil {
		return Adoption{}, err
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return Adoption{}, err
	}
	defer root.Close()
	feeds, _, err := readAdoptedFeeds(root, old.Root)
	if err != nil {
		return Adoption{}, err
	}
	if len(feeds) == MaxAdoptedDepth {
		return Adoption{}, fmt.Errorf("%w: the old feed already has %d adopted feeds inside each other", ErrAdoption, MaxAdoptedDepth)
	}

	adoption := Adoption{
		Names: keys.Adoption{
			Feed:       old.Root.StatementID(),
			Statements: keys.StatementSetHash(statements),
			Cutoff:     cutoff,
		},
		Feeds: append([]AdoptedFeed{{Root: old.Root, Statements: statements}}, feeds...),
		Left:  slices.Clone(old.Log.EntryInfo[end:]),
		Old:   old,
	}
	for _, segment := range old.Log.Segments {
		if segment.FirstPosition > end {
			break
		}
		segment.Entries = segment.Entries[:min(len(segment.Entries), end-segment.FirstPosition+1)]
		adoption.Segments = append(adoption.Segments, segment)
	}
	return adoption, nil
}

// adoptableStatements returns the old feed's key statements that decide who
// signed the entries up to position end. A statement anchored after that is
// left out. One this release cannot apply is refused, because the fork would
// then read the old log differently from what the statement says.
func adoptableStatements(old DirectoryVerification, positions map[string]int, end int) ([]keys.Statement, error) {
	refuse := func(statement keys.Statement, reason string) error {
		return fmt.Errorf("%w: %s (%s): %s; if it is false, delete that file from a copy of the old index and fork the copy", ErrAdoptedStatement, KeyStatementPath(statement), statement.Kind, reason)
	}
	var adopted []keys.Statement
	left := false
	for _, statement := range old.KeySet.KeyHistoryStatements {
		if statement.Sequence > 1 {
			if positions[statementAnchor(statement)] > end {
				left = true
				continue
			}
		}
		if old.KeySet.Cuts(statement) {
			left = true // see below
			continue
		}
		switch {
		case left:
			return nil, refuse(statement, "it counts before the cutoff but is built on one that the fork leaves out")
		case old.KeySet.Forked && statement.Sequence == old.KeySet.ForkSequence:
			return nil, refuse(statement, "another valid statement has the same place in key history")
		case statement.Kind != keys.KindNewFeedKey:
			return nil, refuse(statement, "this release does not apply this kind")
		}
		adopted = append(adopted, statement)
	}
	for _, ignored := range old.KeySet.Ignored {
		statement := ignored.Statement
		if ignored.InKeyHistory || statement.Feed != old.Root.StatementID() {
			continue
		}
		switch statement.Kind {
		case keys.KindNewFeedKey, keys.KindNewTrustee, keys.KindNewOperatorKey, keys.KindFreeze:
			// It has too few signatures or no place in key history, so it
			// changes nothing in the old feed either. A freeze in force is not
			// among the ignored statements.
			continue
		}
		if statement.Kind.Known() && !ignored.Authorized {
			continue
		}
		return nil, refuse(statement, "this release does not apply this kind")
	}
	var counts []keys.KeyFreeze
	var freezes []keys.Statement
	for _, freeze := range freezeStatements(old.KeySet) {
		before, after := 0, 0
		for _, named := range old.KeySet.Freezes {
			if named.StatementID != freeze.StatementID() {
				continue
			}
			position, held := positions[named.After]
			switch {
			case !held && named.After != old.Log.StartingHash:
				return nil, refuse(freeze, "its cutoff is not in the old feed's index")
			case position > end:
				after++
			default:
				before++
			}
		}
		switch {
		case before == 0:
			continue // it changes nothing up to the cutoff
		case after > 0:
			return nil, refuse(freeze, "it has one cutoff before the fork's cutoff and one after it")
		}
		freezes = append(freezes, freeze)
		for _, named := range old.KeySet.Freezes {
			if named.StatementID == freeze.StatementID() {
				counts = append(counts, named)
			}
		}
	}
	// A new-feed-key that an adopted freeze cut goes with it, without effect, so that
	// the adds under its key still count as frozen. Any other cut one stays out.
	for _, ignored := range old.KeySet.Ignored {
		if ignored.Authorized && (keys.KeySet{Freezes: counts}).Cuts(ignored.Statement) && positions[statementAnchor(ignored.Statement)] <= end {
			adopted = append(adopted, ignored.Statement)
		}
	}
	for _, freeze := range freezes {
		if freeze.Previous != old.Root.StatementID() && !slices.ContainsFunc(adopted, func(link keys.Statement) bool { return link.StatementID() == freeze.Previous }) {
			if freeze.Operator == nil && !slices.ContainsFunc(adopted, func(link keys.Statement) bool { return bytes.Equal(link.FeedKey, freeze.FeedKey) }) {
				continue // the fork does not know the key it freezes
			}
			return nil, refuse(freeze, "it counts before the cutoff but hangs from a statement that is not adopted")
		}
		adopted = append(adopted, freeze)
	}
	keys.SortStatements(adopted)
	return adopted, nil
}

// freezeStatements returns the freezes in force, each once.
func freezeStatements(set keys.KeySet) []keys.Statement {
	var statements []keys.Statement
	for i, freeze := range set.Freezes {
		if i == 0 || set.Freezes[i-1].StatementID != freeze.StatementID {
			statements = append(statements, freeze.Statement)
		}
	}
	return statements
}

// statementAnchor returns the entry a key statement counts after, also for a kind
// this release does not apply. It is empty when the statement names none.
func statementAnchor(statement keys.Statement) string {
	anchor := cmp.Or(statement.After, statement.FeedAfter, statement.OperatorAfter)
	for _, field := range statement.ExtraFields {
		if field.Name == "after" {
			anchor = field.Value
		}
	}
	return anchor
}

// entryPositions maps each entry hash to its 1-based position.
func entryPositions(entries []Entry) map[string]int {
	positions := make(map[string]int, len(entries))
	for i, entry := range entries {
		positions[entry.Hash()] = i + 1
	}
	return positions
}

// logStart is the hash the first entry of a feed's log names as previous: the
// root Statement ID of the oldest feed in it.
func logStart(root keys.RootStatement, feeds []AdoptedFeed) string {
	if len(feeds) > 0 {
		root = feeds[len(feeds)-1].Root
	}
	return root.StatementID()
}

// adoptedFiles returns the files of the adopted folder in the order the first
// version block lists them: each feed's root, then its key statements, and the
// folder inside it last.
func adoptedFiles(feeds []AdoptedFeed) []adoptedFile {
	var files []adoptedFile
	dir := ""
	for _, feed := range feeds {
		dir = path.Join(dir, IndexAdoptedDirectory)
		files = append(files, adoptedFile{path.Join(dir, IndexRootFile), feed.Root.Bytes()})
		for _, statement := range feed.Statements {
			files = append(files, adoptedFile{path.Join(dir, KeyStatementPath(statement)), statement.Encode()})
		}
	}
	return files
}

func adoptedPaths(feeds []AdoptedFeed) []string {
	var paths []string
	for _, file := range adoptedFiles(feeds) {
		paths = append(paths, file.path)
	}
	return paths
}

// checkAdoptedFeed checks a feed against the root statement of the fork that
// adopted it.
func checkAdoptedFeed(fork keys.RootStatement, feed AdoptedFeed) error {
	if feed.Root.StatementID() != fork.Adoption.Feed {
		return fmt.Errorf("%w: the old root statement is %s, want %s", ErrAdoption, feed.Root.StatementID(), fork.Adoption.Feed)
	}
	if got := keys.StatementSetHash(feed.Statements); got != fork.Adoption.Statements {
		return fmt.Errorf("%w: the adopted key statements hash to %s, want %s", ErrAdoption, got, fork.Adoption.Statements)
	}
	return nil
}

// readAdoptedFeeds reads the adopted folder that a fork's root statement names
// and checks it against that root. It returns no feeds for any other root.
func readAdoptedFeeds(root *os.Root, fork keys.RootStatement) ([]AdoptedFeed, []IgnoredFile, error) {
	var feeds []AdoptedFeed
	var ignored []IgnoredFile
	dir := ""
	for fork.IsFork() {
		if len(feeds) == MaxAdoptedDepth {
			return nil, nil, fmt.Errorf("%w: more than %d adopted folders inside each other", ErrAdoption, MaxAdoptedDepth)
		}
		dir = path.Join(dir, IndexAdoptedDirectory)
		if ok, err := rootDirectory(root, dir); err != nil {
			return nil, nil, err
		} else if !ok {
			return nil, nil, fmt.Errorf("%w: %s is missing", ErrAdoption, dir)
		}
		data, err := readDirectoryFile(root, path.Join(dir, IndexRootFile))
		if err != nil {
			return nil, nil, err
		}
		var feed AdoptedFeed
		if feed.Root, err = keys.ParseRootStatement(data); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path.Join(dir, IndexRootFile), err)
		}

		statementDir := path.Join(dir, IndexKeyStatementsDirectory)
		if ok, err := rootDirectory(root, statementDir); err != nil {
			return nil, nil, err
		} else if ok {
			entries, err := fs.ReadDir(root.FS(), statementDir)
			if err != nil {
				return nil, nil, err
			}
			for _, entry := range entries {
				name := path.Join(statementDir, entry.Name())
				if _, _, ok := parseKeyStatementFileName(entry.Name()); !ok {
					ignored = append(ignored, IgnoredFile{Path: name, Name: entry.Name(), Reason: "not a key statement path named by the index layout"})
					continue
				}
				data, err := readDirectoryFile(root, name)
				if err != nil {
					return nil, nil, err
				}
				statement, err := keys.ParseStatement(data)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: %w", name, err)
				}
				// The fork commits to each Statement ID once, and the name is
				// how the file order finds the file again.
				if KeyStatementFileName(statement.Sequence, statement.StatementID()) != entry.Name() {
					return nil, nil, fmt.Errorf("%w: %s holds statement %s", ErrAdoption, name, statement.StatementID())
				}
				feed.Statements = append(feed.Statements, statement)
			}
		}
		keys.SortStatements(feed.Statements)
		if err := checkAdoptedFeed(fork, feed); err != nil {
			return nil, nil, err
		}

		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range entries {
			switch name := entry.Name(); {
			case name == IndexRootFile, name == IndexKeyStatementsDirectory, name == IndexAdoptedDirectory && feed.Root.IsFork():
			default:
				ignored = append(ignored, IgnoredFile{Path: path.Join(dir, name), Name: name, Reason: "not a path named by the index layout"})
			}
		}
		feeds = append(feeds, feed)
		fork = feed.Root
	}
	return feeds, ignored, nil
}

// existingAdoptedFeeds is readAdoptedFeeds for a directory whose root has not
// been parsed yet. A directory with no readable root has no adopted folder.
func existingAdoptedFeeds(root *os.Root) ([]AdoptedFeed, error) {
	data, found, err := readOptionalDirectoryFile(root, IndexRootFile)
	if err != nil || !found {
		return nil, err
	}
	parsed, err := keys.ParseRootStatement(data)
	if err != nil {
		return nil, nil
	}
	feeds, _, err := readAdoptedFeeds(root, parsed)
	return feeds, err
}

// authorizeForkLog decides which entries of a fork's log count. Each feed's
// keys decide only its own stretch: from the cutoff it was forked at, up to
// and including the cutoff at which the next feed forked it.
func authorizeForkLog(log *Log, root keys.RootStatement, set keys.KeySet, feeds []AdoptedFeed, now time.Time) error {
	log.EntryInfo, log.Ignored = nil, nil
	// Only the cutoffs are looked up, so a large log needs no map of its own.
	cutoffs := map[string]int{root.Adoption.Cutoff: 0}
	for _, feed := range feeds {
		cutoffs[feed.Root.Adoption.Cutoff] = 0
	}
	for i, location := range log.locations {
		if _, wanted := cutoffs[location.hash]; wanted {
			cutoffs[location.hash] = i + 1
		}
	}
	base := 0
	for i, feed := range slices.Backward(feeds) {
		fork := root
		if i > 0 {
			fork = feeds[i-1].Root
		}
		end := cutoffs[fork.Adoption.Cutoff]
		if end == 0 {
			return fmt.Errorf("%w: %s", ErrCutoffNotInLog, fork.Adoption.Cutoff)
		}
		if end < base {
			return fmt.Errorf("%w: cutoff %s is before the old feed's own cutoff", ErrAdoption, fork.Adoption.Cutoff)
		}
		old, err := resolveAdoptedKeys(feed, now)
		if err != nil {
			return err
		}
		if err := log.authorizeStretch(base, end, old); err != nil {
			return fmt.Errorf("adopted log of %s: %w", feed.Root.StatementID(), err)
		}
		if len(log.UnplacedFreezes) > 0 {
			return fmt.Errorf("%w: freeze %s has a cutoff that is not at or before the fork's cutoff", ErrAdoptedStatement, log.UnplacedFreezes[0].StatementID)
		}
		base = end
	}
	log.adopted = base
	return log.authorizeStretch(base, len(log.Entries), set)
}

// authorizeStretch authorizes the entries after position base, up to and
// including position end, and adds their statuses to the log's.
func (l *Log) authorizeStretch(base, end int, set keys.KeySet) error {
	part := Log{
		StartingHash:  l.StartingHash,
		Entries:       l.Entries[base:end],
		locations:     l.locations[base:end],
		earlier:       l.locations[:base],
		start:         l.StartingHash,
		startsAtEntry: base > 0,
	}
	if base > 0 {
		part.StartingHash = l.locations[base-1].hash
	}
	if err := authorizeLogEntries(&part, set); err != nil {
		return err
	}
	l.UnplacedFreezes = part.UnplacedFreezes
	for _, status := range part.EntryInfo {
		status.Position += base
		status.Number += base
		status.Index += base
		l.EntryInfo = append(l.EntryInfo, status)
	}
	for _, entry := range part.Ignored {
		entry.Position += base
		entry.Number += base
		entry.Index += base
		l.Ignored = append(l.Ignored, entry)
	}
	return nil
}

// authorizeAfterCutoff applies a fork's own keys again, after its cutoff only.
// What the adopted entries do was decided by the old feed's keys and is kept.
func (l *Log) authorizeAfterCutoff(set keys.KeySet) error {
	if l.adopted > min(len(l.Entries), len(l.EntryInfo)) {
		return errors.New("index: a fork's log has lost the statuses of its adopted entries")
	}
	l.EntryInfo = slices.Clone(l.EntryInfo[:l.adopted])
	l.Ignored = slices.DeleteFunc(slices.Clone(l.Ignored), func(entry IgnoredEntry) bool { return entry.Position > l.adopted })
	return l.authorizeStretch(l.adopted, len(l.Entries), set)
}

// resolveAdoptedKeys works out an old feed's keys from exactly the statements
// the fork commits to. It fails closed on a history it cannot fully apply.
func resolveAdoptedKeys(feed AdoptedFeed, now time.Time) (keys.KeySet, error) {
	observed := make([]keys.ObservedStatement, 0, len(feed.Statements))
	for _, statement := range feed.Statements {
		if statement.Kind != keys.KindNewFeedKey && statement.Kind != keys.KindFreeze {
			return keys.KeySet{}, fmt.Errorf("%w: %s: this release does not apply kind %s", ErrAdoptedStatement, KeyStatementPath(statement), statement.Kind)
		}
		observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: now})
	}
	set := keys.ResolveKeySet(feed.Root, observed, now)
	if set.Err != nil {
		return set, set.Err
	}
	if set.Forked {
		return set, fmt.Errorf("%w: two valid statements have sequence %d", ErrAdoptedStatement, set.ForkSequence)
	}
	// The fork commits to Statement IDs, which do not cover signature lines. A
	// statement that no longer counts has lost one, so the copy was altered.
	if count := len(set.KeyHistoryStatements) + len(freezeStatements(set)) + len(set.CutFeedKeys()); count != len(feed.Statements) {
		return set, fmt.Errorf("%w: %d of the %d adopted statements count", ErrAdoptedStatement, count, len(feed.Statements))
	}
	return set, nil
}
