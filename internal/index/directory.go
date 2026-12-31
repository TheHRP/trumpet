package index

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TheHRP/trumpet/internal/keys"
)

// The index torrent's payload is a directory. These names are the complete
// version-1 layout from TOOT-25's question 7. root.txt and policy.txt appear
// in the first version block; segments and key statements are added in later
// blocks and old files are never rewritten.
const (
	// IndexRootFile is the root statement at the root of the index directory.
	IndexRootFile = "root.txt"
	// IndexPolicyFile is the content policy at the root of the index
	// directory.
	IndexPolicyFile = "policy.txt"
	// IndexSegmentsDirectory holds segments/000001 through segments/999999.
	IndexSegmentsDirectory = "segments"
	// IndexKeyStatementsDirectory holds every key statement since the root.
	IndexKeyStatementsDirectory = "key-statements"
	// IndexPaddingDirectory holds one zero-filled padding file per version.
	IndexPaddingDirectory = "padding"
	// IndexPieceSize is the index torrent's piece length. A version block is
	// padded to a whole number of these pieces.
	IndexPieceSize = 16_384

	// Short aliases for the layout names.
	RootFileName           = IndexRootFile
	PolicyFileName         = IndexPolicyFile
	SegmentsDirectory      = IndexSegmentsDirectory
	IndexSegmentDirectory  = IndexSegmentsDirectory
	KeyStatementsDirectory = IndexKeyStatementsDirectory
	KeyStatementsDir       = IndexKeyStatementsDirectory
	IndexKeyStatementDir   = IndexKeyStatementsDirectory
	PaddingDirectory       = IndexPaddingDirectory
	PaddingDir             = IndexPaddingDirectory
	IndexPieceLength       = IndexPieceSize
	IndexDirectoryPieces   = IndexPieceSize
	IndexPieceBytes        = IndexPieceSize
	MaxIndexPieceSize      = IndexPieceSize
)

// The four verification steps. A *DirectoryError names the step that failed.
const (
	DirectoryStepRoot          = 1
	DirectoryStepPolicy        = 2
	DirectoryStepKeyStatements = 3
	DirectoryStepLog           = 4
	StepRoot                   = DirectoryStepRoot
	StepPolicy                 = DirectoryStepPolicy
	StepKeyStatements          = DirectoryStepKeyStatements
	StepLog                    = DirectoryStepLog
	StepRootStatement          = DirectoryStepRoot
	StepContentPolicy          = DirectoryStepPolicy
	StepKeyStatement           = DirectoryStepKeyStatements
	VerificationStepRoot       = DirectoryStepRoot
	VerificationStepPolicy     = DirectoryStepPolicy
	VerificationStepKeyHistory = DirectoryStepKeyStatements
	VerificationStepLog        = DirectoryStepLog
)

var (
	// ErrDirectory marks an index directory that cannot be read or written.
	ErrDirectory = errors.New("index: invalid index directory")
	// ErrIndexDirectory is an alias for ErrDirectory.
	ErrIndexDirectory = ErrDirectory
	// ErrDirectoryVerification marks a verification failure in one of the
	// four steps.
	ErrDirectoryVerification = errors.New("index: index directory verification failed")
	// ErrDirectoryRoot marks step 1: root.txt does not hash to the address or
	// is not a root statement.
	ErrDirectoryRoot = errors.New("index: directory root statement step failed")
	// ErrDirectoryPolicy marks step 2: policy.txt does not hash to the root's
	// policy field.
	ErrDirectoryPolicy = errors.New("index: directory content policy step failed")
	// ErrDirectoryKeyStatements marks step 3: a key statement cannot be read
	// or parsed, or key history cannot be resolved.
	ErrDirectoryKeyStatements = errors.New("index: directory key statement step failed")
	// ErrDirectoryLog marks step 4: the log does not verify with the keys
	// resolved from the directory.
	ErrDirectoryLog = errors.New("index: directory log step failed")
	// ErrRootAddressMismatch means root.txt does not hash to the root
	// Statement ID in the feed address.
	ErrRootAddressMismatch = errors.New("index: root statement does not hash to the feed address")
	// ErrPolicyHashMismatch means policy.txt does not hash to the root's
	// policy field.
	ErrPolicyHashMismatch = errors.New("index: content policy does not hash to the root statement's policy field")
	// ErrDirectoryConflict means writing a new version would change an
	// existing file. Existing index files are immutable.
	ErrDirectoryConflict = errors.New("index: new index version would change an existing file")
	// ErrUnsafeDirectoryPath means a layout path is a symbolic link or is not
	// a regular file or directory. The verifier never follows it.
	ErrUnsafeDirectoryPath = errors.New("index: index directory path is not a confined regular file")
	// ErrNoFeedAddress means a verification call did not carry a feed
	// address.
	ErrNoFeedAddress = errors.New("index: a feed address is required")
	// ErrNoDirectory means a call did not name an index directory.
	ErrNoDirectory = errors.New("index: an index directory is required")

	// Step aliases, so callers can name the four checks directly.
	ErrStep1                    = ErrDirectoryRoot
	ErrStep2                    = ErrDirectoryPolicy
	ErrStep3                    = ErrDirectoryKeyStatements
	ErrStep4                    = ErrDirectoryLog
	ErrDirectoryStep1           = ErrDirectoryRoot
	ErrDirectoryStep2           = ErrDirectoryPolicy
	ErrDirectoryStep3           = ErrDirectoryKeyStatements
	ErrDirectoryStep4           = ErrDirectoryLog
	ErrWrongAddress             = ErrRootAddressMismatch
	ErrRootStatementMismatch    = ErrRootAddressMismatch
	ErrPolicyMismatch           = ErrPolicyHashMismatch
	ErrContentPolicyMismatch    = ErrPolicyHashMismatch
	ErrKeyStatementVerification = ErrDirectoryKeyStatements
	ErrLogVerification          = ErrDirectoryLog
)

// DirectoryError reports the verification step that failed. Steps 1 through
// 4 are root, content policy, key statements and log, in that order. Step 0
// means the call itself was malformed, for example a missing address.
type DirectoryError struct {
	Step int
	// StepName is root statement, content policy, key statements or log.
	StepName string
	Op       string
	Err      error
}

func (e *DirectoryError) Error() string {
	if e == nil {
		return ErrDirectoryVerification.Error()
	}
	step := e.StepName
	if step == "" {
		switch e.Step {
		case DirectoryStepRoot:
			step = "root statement"
		case DirectoryStepPolicy:
			step = "content policy"
		case DirectoryStepKeyStatements:
			step = "key statements"
		case DirectoryStepLog:
			step = "log"
		default:
			step = "call"
		}
	}
	where := fmt.Sprintf("index: directory verification step %d (%s)", e.Step, step)
	if e.Op != "" {
		where += ": " + e.Op
	}
	if e.Err != nil {
		return where + ": " + e.Err.Error()
	}
	return where
}

func (e *DirectoryError) Unwrap() error { return e.Err }

// Is lets errors.Is find ErrDirectoryVerification and the step sentinel.
func (e *DirectoryError) Is(target error) bool {
	switch target {
	case ErrDirectoryVerification, ErrDirectory:
		return true
	case ErrDirectoryRoot:
		return e.Step == DirectoryStepRoot
	case ErrDirectoryPolicy:
		return e.Step == DirectoryStepPolicy
	case ErrDirectoryKeyStatements:
		return e.Step == DirectoryStepKeyStatements
	case ErrDirectoryLog:
		return e.Step == DirectoryStepLog
	}
	return false
}

func directoryStepError(step int, op string, err error) error {
	return &DirectoryError{Step: step, StepName: directoryStepName(step), Op: op, Err: err}
}

func directoryStepName(step int) string {
	switch step {
	case DirectoryStepRoot:
		return "root statement"
	case DirectoryStepPolicy:
		return "content policy"
	case DirectoryStepKeyStatements:
		return "key statements"
	case DirectoryStepLog:
		return "log"
	default:
		return "call"
	}
}

// IgnoredFile is a directory entry the index layout does not name. It is
// reported, never trusted and never deleted by verification.
type IgnoredFile struct {
	Path   string
	Name   string
	Reason string
}

func (f IgnoredFile) String() string {
	if f.Reason == "" {
		return f.Path
	}
	return f.Path + ": " + f.Reason
}

// IgnoredPath is an alias for IgnoredFile.
type IgnoredPath = IgnoredFile

// IgnoredItem is one thing verification ignored. Kind is "file", "key
// statement" or "entry". Path is set for a file and a key statement; Position
// is set for an entry.
type IgnoredItem struct {
	Kind      string
	Path      string
	Name      string
	Reason    string
	Position  int
	Statement keys.Statement
	Entry     Entry
}

// Ignored is an alias for IgnoredItem.
type Ignored = IgnoredItem

// StatementID returns the ignored key statement's ID, or "" when the item is
// not a key statement.
func (i IgnoredItem) StatementID() string {
	return i.Statement.StatementID()
}

// EntryHash returns the ignored entry's hash, or "" when the item is not an
// entry.
func (i IgnoredItem) EntryHash() string {
	return i.Entry.Hash()
}

func (i IgnoredItem) String() string {
	switch i.Kind {
	case "entry":
		return fmt.Sprintf("entry %d: %s", i.Position, i.Reason)
	case "key statement":
		if i.Path != "" {
			return i.Path + ": " + i.Reason
		}
	}
	if i.Path != "" {
		if i.Reason == "" {
			return i.Path
		}
		return i.Path + ": " + i.Reason
	}
	return i.Reason
}

// IgnoredKeyStatement is a key statement the resolver did not apply, with
// the directory path it came from.
type IgnoredKeyStatement struct {
	Path      string
	Statement keys.Statement
	Reason    string
}

// DirectoryVerification is the result of verifying an index directory from a
// feed address. It contains the verified log, the key set, class, policy text
// and everything the directory reader ignored.
//
// Files is the ordered payload path list when the value came from a write:
// the earlier version blocks the writer could reconstruct, then the new
// block. It is empty for a verification read, because a filesystem does not
// record torrent file order.
type DirectoryVerification struct {
	Address keys.FeedAddress
	Root    keys.RootStatement
	// RootStatement is an alias for Root.
	RootStatement keys.RootStatement
	Policy        []byte
	// PolicyText is the exact content policy bytes.
	PolicyText []byte
	// PolicyString is Policy as a string.
	PolicyString string
	Class        string
	KeySet       keys.KeySet
	// Keys is an alias for KeySet.
	Keys          keys.KeySet
	KeyStatements []keys.Statement
	Statements    []keys.Statement
	// Adopted is the old feed a fork adopts, then the feeds that one adopted
	// itself, newest first.
	Adopted []AdoptedFeed
	Log     Log
	// VerifiedLog is an alias for Log.
	VerifiedLog Log
	Entries     []Entry
	Head        string
	// Ignored combines ignored files, ignored key statements and ignored log
	// entries. The separate fields keep each category available on its own.
	Ignored              []IgnoredItem
	AllIgnored           []IgnoredItem
	EverythingIgnored    []IgnoredItem
	IgnoredFiles         []string
	IgnoredPaths         []string
	IgnoredNames         []string
	IgnoredFilePaths     []string
	IgnoredFileDetails   []IgnoredFile
	IgnoredKeyStatements []IgnoredKeyStatement
	IgnoredStatements    []keys.IgnoredStatement
	IgnoredEntries       []IgnoredEntry
	Files                []string
	FileList             []string
	// VersionFiles is the new version block's file order, without the earlier
	// blocks. Files includes the earlier blocks too when the writer can read
	// their padding files.
	VersionFiles []string
}

// VerifiedDirectory is an alias for DirectoryVerification.
type VerifiedDirectory = DirectoryVerification

// VerifyDirectoryResult is an alias for DirectoryVerification.
type VerifyDirectoryResult = DirectoryVerification

// Directory is an alias for DirectoryVerification.
type Directory = DirectoryVerification

// VerificationError is an alias for DirectoryError.
type VerificationError = DirectoryError

// IndexDirectoryError is an alias for DirectoryError.
type IndexDirectoryError = DirectoryError

// IndexDirectory is an alias for DirectoryVerification.
type IndexDirectory = DirectoryVerification

// IndexVerification is an alias for DirectoryVerification.
type IndexVerification = DirectoryVerification

// VerifiedIndex is an alias for DirectoryVerification.
type VerifiedIndex = DirectoryVerification

// IndexVerifyResult is an alias for DirectoryVerification.
type IndexVerifyResult = DirectoryVerification

// VerifyDirectoryOptions supplies the caller's first-seen times and clock
// reading. A missing statement time means now. Verification never reads the
// clock itself. HeldLog asks for the append-only extension check as well.
type VerifyDirectoryOptions struct {
	FirstSeen map[string]time.Time
	Times     map[string]time.Time
	// FirstSeenList gives times in key-statement file order for callers that
	// do not key them by Statement ID.
	FirstSeenList []time.Time
	Now           time.Time
	HeldLog       *Log
	Held          *Log
	// Extend applies the append-only check against HeldLog.
	Extend bool
}

// DirectoryVerifyOptions is an alias for VerifyDirectoryOptions.
type DirectoryVerifyOptions = VerifyDirectoryOptions

// VerifyOptions is an alias for VerifyDirectoryOptions.
type VerifyOptions = VerifyDirectoryOptions

// FirstSeenTimes maps a key Statement ID (or a key-statement file path) to
// the time the caller first saw it.
type FirstSeenTimes map[string]time.Time

// FirstSeenMap is an alias for FirstSeenTimes.
type FirstSeenMap = FirstSeenTimes

// StatementTimes is an alias for FirstSeenTimes.
type StatementTimes = FirstSeenTimes

// WriteDirectoryOptions is the explicit form of WriteDirectory's arguments.
type WriteDirectoryOptions struct {
	Directory string
	Dir       string
	Root      keys.RootStatement
	// RootBytes may be used instead of Root.
	RootBytes     []byte
	KeyStatements []keys.Statement
	Statements    []keys.Statement
	Policy        []byte
	PolicyText    []byte
	Log           Log
	Entries       []Entry
	Segments      [][]Entry
}

// DirectoryWriteOptions is an alias for WriteDirectoryOptions.
type DirectoryWriteOptions = WriteDirectoryOptions

type directoryWriteRequest struct {
	dir              string
	root             keys.RootStatement
	rootBytes        []byte
	statements       []keys.Statement
	policy           []byte
	log              Log
	entries          []Entry
	segments         [][]Entry
	numberedSegments []numberedLogSegment
	// adopted is what a fork's first version carries from the old feed.
	adopted []AdoptedFeed
}

type numberedLogSegment struct {
	number  int
	entries []Entry
}

type directoryVerifyRequest struct {
	address    keys.FeedAddress
	dir        string
	firstSeen  map[string]time.Time
	timeList   []time.Time
	observed   []keys.ObservedStatement
	timeForID  func(string) time.Time
	timeForSTM func(keys.Statement) time.Time
	now        time.Time
	held       *Log
	extend     bool
}

// WriteDirectory writes a complete index directory or appends one version
// block to an existing one. It accepts, in any order:
//
//   - the destination directory name;
//   - a keys.RootStatement (or its exact bytes);
//   - the key statements, as []keys.Statement, []keys.ObservedStatement or
//     individual statements;
//   - the content policy bytes (or text);
//   - a Log, []Entry or [][]Entry for the log;
//   - for the first version of a fork, the []AdoptedFeed its root names.
//
// Existing segment and key-statement files are never opened for writing. A
// new version that would change one is refused with ErrDirectoryConflict.
// Padding follows the TOOT-25 layout exactly.
func WriteDirectory(args ...any) error {
	_, err := writeDirectory(args...)
	return err
}

// WriteIndexDirectory is an alias for WriteDirectory.
func WriteIndexDirectory(args ...any) error { return WriteDirectory(args...) }

// BuildDirectory writes the directory like WriteDirectory.
func BuildDirectory(args ...any) error { return WriteDirectory(args...) }

// BuildIndexDirectory writes the directory like WriteDirectory.
func BuildIndexDirectory(args ...any) error { return WriteDirectory(args...) }

// BuildIndexDir is an alias for WriteDirectory.
func BuildIndexDir(args ...any) error { return WriteDirectory(args...) }

// SaveDirectory is an alias for WriteDirectory.
func SaveDirectory(args ...any) error { return WriteDirectory(args...) }

// WriteIndex is an alias for WriteDirectory.
func WriteIndex(args ...any) error { return WriteDirectory(args...) }

// WriteIndexDir is an alias for WriteDirectory.
func WriteIndexDir(args ...any) error { return WriteDirectory(args...) }

// SaveIndexDirectory is an alias for WriteDirectory.
func SaveIndexDirectory(args ...any) error { return WriteDirectory(args...) }

// BuildIndex is an alias for WriteDirectory.
func BuildIndex(args ...any) error { return WriteDirectory(args...) }

// WriteDirectoryResult is WriteDirectory returning what it wrote, including
// the new version block's file order.
func WriteDirectoryResult(args ...any) (DirectoryVerification, error) {
	return writeDirectory(args...)
}

// PlanDirectory is an alias for WriteDirectoryResult.
func PlanDirectory(args ...any) (DirectoryVerification, error) {
	return writeDirectory(args...)
}

// DirectoryFileOrder returns the historical payload file order of an
// existing index directory, exactly as the writer reconstructs it from the
// padding files. It is the order an index torrent must use. The directory is
// not modified.
func DirectoryFileOrder(dir string) ([]string, error) {
	return directoryFileOrder(dir, 0)
}

// DirectoryFileOrderLegacy returns the order an old writer would have
// produced on its last append: it reconstructed every earlier block with the
// old lexical rule, then appended the final version's files in path-byte
// order. It exists only to match the info hash of an index made by that
// writer; new indexes use DirectoryFileOrder.
func DirectoryFileOrderLegacy(dir string) ([]string, error) {
	return directoryFileOrder(dir, 1)
}

// DirectoryFileOrderLegacyReconstruction returns the order produced by the
// old repair path: statement names are assigned to version blocks in global
// lexical order, and each block is sorted by path bytes. It exists only to
// recognise an index whose identity was already changed by that old bug.
func DirectoryFileOrderLegacyReconstruction(dir string) ([]string, error) {
	return directoryFileOrder(dir, 2)
}

func directoryFileOrder(dir string, mode int) ([]string, error) {
	if dir == "" {
		return nil, ErrNoDirectory
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	existing, err := inspectDirectoryForWrite(root)
	if err != nil {
		return nil, err
	}
	switch mode {
	case 1:
		return existing.legacyFileOrder(), nil
	case 2:
		return existing.legacyReconstructionFileOrder(), nil
	default:
		return existing.fileOrder(), nil
	}
}

// DirectoryFileOrderCandidates returns the canonical order and the two
// legacy orders from one inspection of dir. It is for matching an existing
// index identity without rereading the payload for every candidate.
func DirectoryFileOrderCandidates(dir string) (canonical, legacy, legacyReconstruction []string, err error) {
	canonical, legacy, legacyReconstruction, _, err = DirectoryFileOrderCandidatesWithCount(dir)
	return canonical, legacy, legacyReconstruction, err
}

// DirectoryOrderCandidates is one inspection of an index directory, with
// the canonical and legacy orders and the prefix orders derived from it.
type DirectoryOrderCandidates struct {
	Canonical            []string
	Legacy               []string
	LegacyReconstruction []string
	Versions             int
	existing             existingDirectory
}

// InspectDirectoryOrderCandidates reads the directory once for callers that
// may need several candidate orders.
func InspectDirectoryOrderCandidates(dir string) (*DirectoryOrderCandidates, error) {
	if dir == "" {
		return nil, ErrNoDirectory
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	existing, err := inspectDirectoryForWrite(root)
	if err != nil {
		return nil, err
	}
	return &DirectoryOrderCandidates{
		Canonical:            existing.fileOrder(),
		Legacy:               existing.legacyFileOrder(),
		LegacyReconstruction: existing.legacyReconstructionFileOrder(),
		Versions:             len(existing.paddingVersions),
		existing:             existing,
	}, nil
}

// KeyStatementVersions counts the version blocks that add key statements.
// More than one means the directory alone cannot say which statement
// arrived in which block when no order file or recorded identity survives.
func (candidates *DirectoryOrderCandidates) KeyStatementVersions() int {
	if candidates == nil {
		return 0
	}
	count, previous := 0, 0
	for _, version := range candidates.existing.paddingVersions {
		if version.statements > previous {
			count++
		}
		previous = version.statements
	}
	return count
}

// Prefix returns the candidate orders for the state after the first
// versions version blocks, from the same inspection.
func (candidates *DirectoryOrderCandidates) Prefix(versions int) (canonical, legacy, legacyReconstruction []string, err error) {
	if candidates == nil {
		return nil, nil, nil, ErrNoDirectory
	}
	if versions < 0 || versions > candidates.Versions {
		return nil, nil, nil, fmt.Errorf("index: version count %d is outside 0..%d", versions, candidates.Versions)
	}
	prefix := candidates.existing
	prefix.paddingVersions = append([]existingPadding(nil), candidates.existing.paddingVersions[:versions]...)
	statementCount := 0
	if versions > 0 {
		statementCount = prefix.paddingVersions[versions-1].statements
	}
	if statementCount > len(candidates.existing.statementPaths) {
		statementCount = len(candidates.existing.statementPaths)
	}
	prefix.statementPaths = append([]string(nil), candidates.existing.statementPaths[:statementCount]...)
	return prefix.fileOrder(), prefix.legacyFileOrder(), prefix.legacyReconstructionFileOrder(), nil
}

// DirectoryFileOrderCandidatesWithCount also returns the number of version
// blocks, so callers can try earlier versions without another inspection.
func DirectoryFileOrderCandidatesWithCount(dir string) (canonical, legacy, legacyReconstruction []string, versions int, err error) {
	candidates, err := InspectDirectoryOrderCandidates(dir)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	return candidates.Canonical, candidates.Legacy, candidates.LegacyReconstruction, candidates.Versions, nil
}

// DirectoryVersionCount returns the number of version blocks recorded by
// the directory's padding files.
func DirectoryVersionCount(dir string) (int, error) {
	if dir == "" {
		return 0, ErrNoDirectory
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	existing, err := inspectDirectoryForWrite(root)
	if err != nil {
		return 0, err
	}
	return len(existing.paddingVersions), nil
}

// DirectoryFileOrderCandidatesPrefix is DirectoryFileOrderCandidates for
// the state after the first versions version blocks. It is used to match an
// index identity recorded before a later version reached the directory.
func DirectoryFileOrderCandidatesPrefix(dir string, versions int) (canonical, legacy, legacyReconstruction []string, err error) {
	candidates, err := InspectDirectoryOrderCandidates(dir)
	if err != nil {
		return nil, nil, nil, err
	}
	return candidates.Prefix(versions)
}

// ValidateDirectoryFileOrder checks that order names every layout payload
// file in dir exactly once and no other path. It does not decide whether the
// order is historical: a caller may treat an order that passes this check as
// authoritative, for example the file list of an existing index torrent.
//
// The check lists directory names only. It does not read or parse the
// payload, so validating a large index does not build a second copy of it.
func ValidateDirectoryFileOrder(dir string, order []string) error {
	if dir == "" {
		return ErrNoDirectory
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	expected, err := directoryPayloadNames(root)
	if err != nil {
		return err
	}
	return validateFileOrderSet(expected, order)
}

func directoryPayloadNames(root *os.Root) (map[string]bool, error) {
	expected := make(map[string]bool)
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case IndexRootFile, IndexPolicyFile:
			info, err := entry.Info()
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, entry.Name())
			}
			expected[entry.Name()] = true
		}
	}

	feeds, err := existingAdoptedFeeds(root)
	if err != nil {
		return nil, err
	}
	for _, name := range adoptedPaths(feeds) {
		expected[name] = true
	}

	segments := make(map[int]bool)
	if ok, err := rootDirectory(root, IndexSegmentsDirectory); err != nil {
		return nil, err
	} else if ok {
		entries, err := fs.ReadDir(root.FS(), IndexSegmentsDirectory)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			number, valid := parseSegmentFileName(entry.Name())
			if !valid {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, path.Join(IndexSegmentsDirectory, entry.Name()))
			}
			segments[number] = true
			expected[path.Join(IndexSegmentsDirectory, entry.Name())] = true
		}
	}
	for number := 1; number <= len(segments); number++ {
		if !segments[number] {
			return nil, fmt.Errorf("%w: existing segment %06d is missing", ErrDirectoryConflict, number)
		}
	}

	if ok, err := rootDirectory(root, IndexKeyStatementsDirectory); err != nil {
		return nil, err
	} else if ok {
		entries, err := fs.ReadDir(root.FS(), IndexKeyStatementsDirectory)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if _, _, valid := parseKeyStatementFileName(entry.Name()); !valid {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, path.Join(IndexKeyStatementsDirectory, entry.Name()))
			}
			expected[path.Join(IndexKeyStatementsDirectory, entry.Name())] = true
		}
	}

	if ok, err := rootDirectory(root, IndexPaddingDirectory); err != nil {
		return nil, err
	} else if ok {
		entries, err := fs.ReadDir(root.FS(), IndexPaddingDirectory)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if _, _, valid := parsePaddingFileName(entry.Name()); !valid {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, path.Join(IndexPaddingDirectory, entry.Name()))
			}
			expected[path.Join(IndexPaddingDirectory, entry.Name())] = true
		}
	}
	return expected, nil
}

func validateFileOrderSet(expected map[string]bool, order []string) error {
	if len(order) != len(expected) {
		return fmt.Errorf("index: file order names %d files, directory payload has %d", len(order), len(expected))
	}
	seen := make(map[string]bool, len(order))
	for _, name := range order {
		if !expected[name] {
			return fmt.Errorf("index: file order names %q, which is not an index payload file", name)
		}
		if seen[name] {
			return fmt.Errorf("index: file order names %q twice", name)
		}
		seen[name] = true
	}
	return nil
}

// ValidateDirectoryFileOrderStructure checks that order is a legal
// version-block layout: root.txt and policy.txt first, then blocks that end
// in their padding file, with contiguous segments and statements ordered
// either by key-history sequence or by the older path-byte rule. It is the
// structural companion to ValidateDirectoryFileOrder's exact set check.
func ValidateDirectoryFileOrderStructure(dir string, order []string) error {
	if dir == "" {
		return ErrNoDirectory
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	expected, err := directoryPayloadNames(root)
	if err != nil {
		return err
	}
	if err := validateFileOrderSet(expected, order); err != nil {
		return err
	}

	position := 0
	if expected[IndexRootFile] {
		if position >= len(order) || order[position] != IndexRootFile {
			return fmt.Errorf("index: file order does not start with %s", IndexRootFile)
		}
		position++
	}
	if expected[IndexPolicyFile] {
		if position >= len(order) || order[position] != IndexPolicyFile {
			return fmt.Errorf("index: file order does not put %s after %s", IndexPolicyFile, IndexRootFile)
		}
		position++
	}
	feeds, err := existingAdoptedFeeds(root)
	if err != nil {
		return err
	}
	for _, name := range adoptedPaths(feeds) {
		if position >= len(order) || order[position] != name {
			return fmt.Errorf("index: file order does not put %s in its place after %s", name, IndexPolicyFile)
		}
		position++
	}

	segmentTotal, statementTotal := 0, 0
	for position < len(order) {
		var block []string
		padded := false
		for position < len(order) {
			name := order[position]
			position++
			if path.Dir(name) == IndexPaddingDirectory {
				segments, statements, valid := parsePaddingFileName(path.Base(name))
				if !valid {
					return fmt.Errorf("index: invalid padding path %q", name)
				}
				if err := validateVersionBlock(block, segments, statements, &segmentTotal, &statementTotal); err != nil {
					return fmt.Errorf("index: %s: %w", name, err)
				}
				padded = true
				break
			}
			if name == IndexRootFile || name == IndexPolicyFile {
				return fmt.Errorf("index: %s appears outside the first version block", name)
			}
			block = append(block, name)
		}
		if !padded {
			return errors.New("index: file order ends without a padding file")
		}
	}
	return nil
}

// ValidateDirectoryFileOrderContents checks the bytes the structure rules
// cannot see: every padding file must be zero-filled and exactly the length
// its version block requires. The order must already have a valid structure.
func ValidateDirectoryFileOrderContents(dir string, order []string) error {
	if dir == "" {
		return ErrNoDirectory
	}
	if err := ValidateDirectoryFileOrderStructure(dir, order); err != nil {
		return err
	}
	return ValidateDirectoryFileOrderSuffix(dir, order, 0)
}

// ValidateDirectoryFileOrderSuffix checks padding for the blocks at and
// after start. start must be a version-block boundary in order. Earlier
// blocks are not rechecked, which lets a caller validate an appended suffix
// without re-deciding a legacy prefix's block assignment.
func ValidateDirectoryFileOrderSuffix(dir string, order []string, start int) error {
	if dir == "" {
		return ErrNoDirectory
	}
	if start < 0 || start > len(order) {
		return fmt.Errorf("index: suffix start %d is outside the file order", start)
	}
	if start > 0 && path.Dir(order[start-1]) != IndexPaddingDirectory {
		return errors.New("index: suffix does not start at a version block")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	blockBytes := int64(0)
	for _, name := range order[start:] {
		if path.Dir(name) != IndexPaddingDirectory {
			info, err := fs.Stat(root.FS(), name)
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, name)
			}
			blockBytes += info.Size()
			continue
		}
		want := IndexPieceSize - int(blockBytes%IndexPieceSize)
		info, err := fs.Stat(root.FS(), name)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, name)
		}
		if info.Size() != int64(want) {
			return fmt.Errorf("index: %s has length %d, want %d", name, info.Size(), want)
		}
		data, err := fs.ReadFile(root.FS(), name)
		if err != nil {
			return err
		}
		for _, b := range data {
			if b != 0 {
				return fmt.Errorf("index: %s is not zero-filled", name)
			}
		}
		blockBytes = 0
	}
	if blockBytes != 0 {
		return errors.New("index: suffix ends without a padding file")
	}
	return nil
}

func validateVersionBlock(block []string, segments, statements int, segmentTotal, statementTotal *int) error {
	segmentCount, statementCount := 0, 0
	seenSegment := false
	var sequenceOrder []uint64
	var pathOrder []string
	for _, name := range block {
		directory, base := path.Dir(name), path.Base(name)
		switch directory {
		case IndexSegmentsDirectory:
			seenSegment = true
			number, ok := parseSegmentFileName(base)
			if !ok || number != *segmentTotal+segmentCount+1 {
				return fmt.Errorf("unexpected segment %q", name)
			}
			segmentCount++
		case IndexKeyStatementsDirectory:
			if seenSegment {
				return errors.New("key statement follows a segment in its version block")
			}
			sequence, _, ok := parseKeyStatementFileName(base)
			if !ok {
				return fmt.Errorf("invalid key statement path %q", name)
			}
			sequenceOrder = append(sequenceOrder, sequence)
			pathOrder = append(pathOrder, name)
			statementCount++
		default:
			return fmt.Errorf("unexpected payload path %q", name)
		}
	}
	*segmentTotal += segmentCount
	*statementTotal += statementCount
	if segments != *segmentTotal || statements != *statementTotal {
		return fmt.Errorf("padding totals %d/%d do not match block totals %d/%d", segments, statements, *segmentTotal, *statementTotal)
	}
	if !nonDecreasingUint64(sequenceOrder) && !nonDecreasingStrings(pathOrder) {
		return errors.New("key statements are in neither sequence nor path order")
	}
	return nil
}

func nonDecreasingUint64(values []uint64) bool {
	for i := 1; i < len(values); i++ {
		if values[i] < values[i-1] {
			return false
		}
	}
	return true
}

func nonDecreasingStrings(values []string) bool {
	for i := 1; i < len(values); i++ {
		if values[i] < values[i-1] {
			return false
		}
	}
	return true
}

// DirectoryFileOrderPrefix checks that order names distinct payload files
// and returns the payload files it leaves out. It is for an index torrent or
// order log that was authoritative for an earlier version of a directory
// that has since gained files.
func DirectoryFileOrderPrefix(dir string, order []string) ([]string, error) {
	if dir == "" {
		return nil, ErrNoDirectory
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	expected, err := directoryPayloadNames(root)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(order))
	for _, name := range order {
		if !expected[name] {
			return nil, fmt.Errorf("index: file order names %q, which is not an index payload file", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("index: file order names %q twice", name)
		}
		seen[name] = true
	}
	var missing []string
	for name := range expected {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	return missing, nil
}

// VerifyDirectory verifies an index directory from a feed address alone. It
// accepts, in any order, the feed address (keys.FeedAddress or its text), the
// directory name, first-seen times and a clock reading. First-seen times may
// be a map[string]time.Time keyed by Statement ID or file path, a
// []keys.ObservedStatement, or a function; a statement with no recorded time
// uses now. Passing a Log or a VerifyDirectoryOptions with HeldLog also
// applies the append-only extension check.
//
// The four steps run in order and stop at the first failure. In particular,
// a wrong address fails step 1 before policy, key statements or the log are
// parsed. Verification uses no network, no clock and no state beyond its
// arguments, and every file access is confined to the directory.
func VerifyDirectory(args ...any) (DirectoryVerification, error) {
	req, err := parseDirectoryVerifyArgs(args)
	if err != nil {
		return DirectoryVerification{}, directoryStepError(0, "arguments", err)
	}
	return verifyDirectory(req)
}

// VerifyIndexDirectory is an alias for VerifyDirectory.
func VerifyIndexDirectory(args ...any) (DirectoryVerification, error) {
	return VerifyDirectory(args...)
}

// ReadIndexDirectory is an alias for VerifyDirectory.
func ReadIndexDirectory(args ...any) (DirectoryVerification, error) {
	return VerifyDirectory(args...)
}

// VerifyIndexDir is an alias for VerifyDirectory.
func VerifyIndexDir(args ...any) (DirectoryVerification, error) {
	return VerifyDirectory(args...)
}

// VerifyDirectoryWithAddress is an alias for VerifyDirectory.
func VerifyDirectoryWithAddress(args ...any) (DirectoryVerification, error) {
	return VerifyDirectory(args...)
}

// ReadDirectory is an alias for VerifyDirectory.
func ReadDirectory(args ...any) (DirectoryVerification, error) {
	return VerifyDirectory(args...)
}

// VerifyDirectoryFromAddress is an alias for VerifyDirectory.
func VerifyDirectoryFromAddress(args ...any) (DirectoryVerification, error) {
	return VerifyDirectory(args...)
}

// CheckDirectory is an alias for VerifyDirectory.
func CheckDirectory(args ...any) (DirectoryVerification, error) {
	return VerifyDirectory(args...)
}

// VerifyDirectoryExtension verifies a candidate directory and requires its
// log to be an append-only extension of the held log. The held log may be
// passed as a Log, *Log or DirectoryVerification; the rest of the arguments
// are VerifyDirectory's.
func VerifyDirectoryExtension(args ...any) (DirectoryVerification, error) {
	req, err := parseDirectoryVerifyArgs(args)
	if err != nil {
		return DirectoryVerification{}, directoryStepError(0, "arguments", err)
	}
	if req.held == nil {
		return DirectoryVerification{}, directoryStepError(0, "append-only check", errors.New("a held log is required"))
	}
	req.extend = true
	return verifyDirectory(req)
}

// VerifyIndexDirectoryExtension is an alias for VerifyDirectoryExtension.
func VerifyIndexDirectoryExtension(args ...any) (DirectoryVerification, error) {
	return VerifyDirectoryExtension(args...)
}

// VerifyIndexExtension is an alias for VerifyDirectoryExtension.
func VerifyIndexExtension(args ...any) (DirectoryVerification, error) {
	return VerifyDirectoryExtension(args...)
}

// CheckIndexExtension is an alias for VerifyDirectoryExtension.
func CheckIndexExtension(args ...any) (DirectoryVerification, error) {
	return VerifyDirectoryExtension(args...)
}

// VerifyDirectoryAsExtension is an alias for VerifyDirectoryExtension.
func VerifyDirectoryAsExtension(args ...any) (DirectoryVerification, error) {
	return VerifyDirectoryExtension(args...)
}

// VerifyExtension is an alias for VerifyDirectoryExtension.
func VerifyExtension(args ...any) (DirectoryVerification, error) {
	return VerifyDirectoryExtension(args...)
}

// CheckDirectoryExtension is an alias for VerifyDirectoryExtension.
func CheckDirectoryExtension(args ...any) (DirectoryVerification, error) {
	return VerifyDirectoryExtension(args...)
}

// VerifyExtensionOf checks a candidate directory against held. The argument
// order is held first, then VerifyDirectory's arguments.
func VerifyExtensionOf(held Log, args ...any) (DirectoryVerification, error) {
	req, err := parseDirectoryVerifyArgs(args)
	if err != nil {
		return DirectoryVerification{}, directoryStepError(0, "arguments", err)
	}
	req.held = &held
	req.extend = true
	return verifyDirectory(req)
}

// CheckDirectoryAppendOnly compares the logs in a verified candidate and a
// held log without reading a directory.
func CheckDirectoryAppendOnly(held, candidate DirectoryVerification) error {
	return CheckAppendOnly(held.Log, candidate.Log)
}

// CheckDirectoryExtensionLog compares a held log with a verified candidate
// directory's log.
func CheckDirectoryExtensionLog(held Log, candidate DirectoryVerification) error {
	return CheckAppendOnly(held, candidate.Log)
}

func verifyDirectory(req directoryVerifyRequest) (DirectoryVerification, error) {
	var result DirectoryVerification
	result.Address = req.address

	root, err := os.OpenRoot(req.dir)
	if err != nil {
		return result, directoryStepError(DirectoryStepRoot, "open directory", err)
	}
	defer root.Close()

	// Step 1: root.txt must hash to the address. Nothing else is read or
	// parsed before this check succeeds.
	rootBytes, err := readDirectoryFile(root, IndexRootFile)
	if err != nil {
		return result, directoryStepError(DirectoryStepRoot, "read "+IndexRootFile, err)
	}
	rootHash := sha256.Sum256(rootBytes)
	if subtle.ConstantTimeCompare(rootHash[:], req.address.RootHash[:]) != 1 {
		return result, directoryStepError(DirectoryStepRoot, IndexRootFile, ErrRootAddressMismatch)
	}
	parsedRoot, err := keys.ParseRootStatement(rootBytes)
	if err != nil {
		return result, directoryStepError(DirectoryStepRoot, "parse "+IndexRootFile, err)
	}
	result.Root = parsedRoot
	result.RootStatement = parsedRoot
	result.Class = parsedRoot.Class

	// Step 2: the exact policy bytes must hash to the root's policy field.
	policy, err := readDirectoryFile(root, IndexPolicyFile)
	if err != nil {
		return result, directoryStepError(DirectoryStepPolicy, "read "+IndexPolicyFile, err)
	}
	policyHash := sha256.Sum256(policy)
	if len(parsedRoot.PolicyHash) != sha256.Size || subtle.ConstantTimeCompare(policyHash[:], parsedRoot.PolicyHash) != 1 {
		return result, directoryStepError(DirectoryStepPolicy, IndexPolicyFile, ErrPolicyHashMismatch)
	}
	if !utf8.Valid(policy) {
		return result, directoryStepError(DirectoryStepPolicy, IndexPolicyFile, errors.New("content policy is not UTF-8"))
	}
	result.Policy = append([]byte(nil), policy...)
	result.PolicyText = append([]byte(nil), policy...)
	result.PolicyString = string(policy)

	// Steps 1 and 2 are done. Only now is any other file parsed.
	feeds, adoptedIgnored, err := readAdoptedFeeds(root, parsedRoot)
	if err != nil {
		return result, directoryStepError(DirectoryStepKeyStatements, "read "+IndexAdoptedDirectory, err)
	}
	result.Adopted = feeds
	layoutIgnored := append(readDirectoryLayoutIgnored(root, parsedRoot.IsFork()), adoptedIgnored...)
	ignored, keyStatements, observed, statementPaths, err := readDirectoryKeyStatements(root, req)
	if err != nil {
		return result, err
	}
	result.KeyStatements = append([]keys.Statement(nil), keyStatements...)
	result.Statements = append([]keys.Statement(nil), keyStatements...)
	for _, file := range append(layoutIgnored, ignored...) {
		result.Ignored = append(result.Ignored, IgnoredItem{
			Kind:   "file",
			Path:   file.Path,
			Name:   file.Name,
			Reason: file.Reason,
		})
	}

	keySet := keys.ResolveKeySet(parsedRoot, observed, req.now)
	result.KeySet = keySet
	result.Keys = keySet
	if keySet.Err != nil {
		return result, directoryStepError(DirectoryStepKeyStatements, "resolve key history", keySet.Err)
	}
	result.IgnoredStatements = append([]keys.IgnoredStatement(nil), keySet.Ignored...)
	for _, item := range keySet.Ignored {
		id := item.Statement.StatementID()
		statementPath := statementPaths[id]
		result.IgnoredKeyStatements = append(result.IgnoredKeyStatements, IgnoredKeyStatement{
			Path:      statementPath,
			Statement: item.Statement,
			Reason:    item.Reason,
		})
		result.Ignored = append(result.Ignored, IgnoredItem{
			Kind:      "key statement",
			Path:      statementPath,
			Reason:    item.Reason,
			Statement: item.Statement,
		})
	}

	// Step 4: read the segment directory without following any path out of
	// the index directory, then authorize the entries with the resolved keys.
	log, segmentIgnored, err := readDirectoryLog(root, logStart(parsedRoot, feeds))
	allIgnoredFiles := append(layoutIgnored, ignored...)
	result.IgnoredFiles = append(result.IgnoredFiles, ignoredFilePaths(allIgnoredFiles)...)
	result.IgnoredPaths = append(result.IgnoredPaths, ignoredFilePaths(allIgnoredFiles)...)
	result.IgnoredNames = append(result.IgnoredNames, ignoredFilePaths(allIgnoredFiles)...)
	result.IgnoredFilePaths = append(result.IgnoredFilePaths, ignoredFilePaths(allIgnoredFiles)...)
	for _, file := range segmentIgnored {
		result.IgnoredFiles = append(result.IgnoredFiles, file.Path)
		result.IgnoredPaths = append(result.IgnoredPaths, file.Path)
		result.IgnoredNames = append(result.IgnoredNames, file.Path)
		result.IgnoredFilePaths = append(result.IgnoredFilePaths, file.Path)
		result.Ignored = append(result.Ignored, IgnoredItem{
			Kind:   "file",
			Path:   file.Path,
			Name:   file.Name,
			Reason: file.Reason,
		})
	}
	result.IgnoredFileDetails = append(result.IgnoredFileDetails, ignoredDetails(allIgnoredFiles)...)
	result.IgnoredFileDetails = append(result.IgnoredFileDetails, segmentIgnored...)
	if err != nil {
		return result, directoryStepError(DirectoryStepLog, "read segments", err)
	}
	if parsedRoot.IsFork() {
		err = authorizeForkLog(&log, parsedRoot, keySet, feeds, req.now)
	} else {
		err = authorizeLogEntries(&log, keySet)
	}
	if err != nil {
		return result, directoryStepError(DirectoryStepLog, "authorize log", err)
	}
	log.Err = nil
	log.Valid = true
	result.Log = log
	result.VerifiedLog = log
	result.Entries = append([]Entry(nil), log.Entries...)
	result.Head = log.Head
	result.IgnoredEntries = append([]IgnoredEntry(nil), log.Ignored...)
	for _, entry := range log.Ignored {
		result.Ignored = append(result.Ignored, IgnoredItem{
			Kind:     "entry",
			Reason:   entry.Reason,
			Position: entry.Position,
			Entry:    entry.Entry,
		})
	}

	if req.extend {
		if req.held == nil {
			return result, directoryStepError(0, "append-only check", errors.New("a held log is required"))
		}
		if err := CheckAppendOnly(*req.held, log); err != nil {
			return result, directoryStepError(DirectoryStepLog, "append-only extension check", err)
		}
	}
	result.AllIgnored = append([]IgnoredItem(nil), result.Ignored...)
	result.EverythingIgnored = append([]IgnoredItem(nil), result.Ignored...)
	return result, nil
}

func ignoredFilePaths(files []IgnoredFile) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	return paths
}

func ignoredDetails(files []IgnoredFile) []IgnoredFile {
	return append([]IgnoredFile(nil), files...)
}

// readDirectoryLayoutIgnored reports files outside the version-1 layout at
// the top level and in the padding directory. It never opens an unknown file.
func readDirectoryLayoutIgnored(root *os.Root, fork bool) []IgnoredFile {
	var ignored []IgnoredFile
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return ignored
	}
	for _, entry := range entries {
		switch entry.Name() {
		case IndexRootFile, IndexPolicyFile, IndexSegmentsDirectory, IndexKeyStatementsDirectory, IndexPaddingDirectory:
			continue
		case IndexAdoptedDirectory:
			if fork {
				continue
			}
		}
		ignored = append(ignored, IgnoredFile{
			Path:   entry.Name(),
			Name:   entry.Name(),
			Reason: "not a path named by the index layout",
		})
	}

	ok, err := rootDirectory(root, IndexPaddingDirectory)
	if err != nil {
		ignored = append(ignored, IgnoredFile{
			Path:   IndexPaddingDirectory,
			Name:   IndexPaddingDirectory,
			Reason: "not a real directory named by the index layout",
		})
		return ignored
	}
	if !ok {
		return ignored
	}
	paddingEntries, err := fs.ReadDir(root.FS(), IndexPaddingDirectory)
	if err != nil {
		return ignored
	}
	for _, entry := range paddingEntries {
		name := entry.Name()
		if _, _, ok := parsePaddingFileName(name); ok {
			continue
		}
		ignored = append(ignored, IgnoredFile{
			Path:   path.Join(IndexPaddingDirectory, name),
			Name:   name,
			Reason: "not a padding path named by the index layout",
		})
	}
	return ignored
}

func parsePaddingFileName(name string) (int, int, bool) {
	dash := strings.IndexByte(name, '-')
	if dash <= 0 || dash == len(name)-1 {
		return 0, 0, false
	}
	parsePart := func(text string) (int, bool) {
		if text == "0" {
			return 0, true
		}
		if text[0] == '0' {
			return 0, false
		}
		for i := 0; i < len(text); i++ {
			if text[i] < '0' || text[i] > '9' {
				return 0, false
			}
		}
		value, err := strconv.Atoi(text)
		if err != nil {
			return 0, false
		}
		return value, true
	}
	segments, ok := parsePart(name[:dash])
	if !ok {
		return 0, 0, false
	}
	statements, ok := parsePart(name[dash+1:])
	if !ok {
		return 0, 0, false
	}
	return segments, statements, true
}

// readDirectoryKeyStatements performs step 3's file reads. It returns the
// ignored file list and the statements in directory order.
func readDirectoryKeyStatements(root *os.Root, req directoryVerifyRequest) ([]IgnoredFile, []keys.Statement, []keys.ObservedStatement, map[string]string, error) {
	var ignored []IgnoredFile
	statementPaths := make(map[string]string)

	exists, err := rootDirectory(root, IndexKeyStatementsDirectory)
	if err != nil {
		return ignored, nil, nil, statementPaths, directoryStepError(DirectoryStepKeyStatements, IndexKeyStatementsDirectory, err)
	}
	if !exists {
		return ignored, nil, nil, statementPaths, nil
	}
	entries, err := fs.ReadDir(root.FS(), IndexKeyStatementsDirectory)
	if err != nil {
		return ignored, nil, nil, statementPaths, directoryStepError(DirectoryStepKeyStatements, "read "+IndexKeyStatementsDirectory, err)
	}
	statements := make([]keys.Statement, 0, len(entries))
	observed := make([]keys.ObservedStatement, 0, len(entries))
	statementIndex := 0
	for _, entry := range entries {
		name := entry.Name()
		relative := path.Join(IndexKeyStatementsDirectory, name)
		sequence, id, ok := parseKeyStatementFileName(name)
		_ = sequence
		info, infoErr := entry.Info()
		if infoErr != nil {
			return ignored, nil, nil, statementPaths, directoryStepError(DirectoryStepKeyStatements, relative, infoErr)
		}
		if !ok {
			ignored = append(ignored, IgnoredFile{
				Path:   relative,
				Name:   name,
				Reason: "not a key statement path named by the index layout",
			})
			continue
		}
		if !info.Mode().IsRegular() {
			return ignored, nil, nil, statementPaths, directoryStepError(DirectoryStepKeyStatements, relative, ErrUnsafeDirectoryPath)
		}
		data, err := readDirectoryFile(root, relative)
		if err != nil {
			return ignored, nil, nil, statementPaths, directoryStepError(DirectoryStepKeyStatements, "read "+relative, err)
		}
		statement, err := keys.ParseStatement(data)
		if err != nil {
			return ignored, nil, nil, statementPaths, directoryStepError(DirectoryStepKeyStatements, "parse "+relative, err)
		}
		statements = append(statements, statement)
		if _, exists := statementPaths[id]; !exists {
			statementPaths[id] = relative
		}
		if actual := statement.StatementID(); actual != "" {
			if _, exists := statementPaths[actual]; !exists {
				statementPaths[actual] = relative
			}
		}
		firstSeen := time.Time{}
		if statementIndex < len(req.timeList) {
			firstSeen = req.timeList[statementIndex]
		}
		statementIndex++
		if firstSeen.IsZero() {
			firstSeen = req.firstSeenFor(statement, relative)
		}
		observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: firstSeen})
	}
	return ignored, statements, observed, statementPaths, nil
}

func (r directoryVerifyRequest) firstSeenFor(statement keys.Statement, relative string) time.Time {
	id := statement.StatementID()
	if r.timeForSTM != nil {
		if seen := r.timeForSTM(statement); !seen.IsZero() {
			return seen
		}
	}
	if r.timeForID != nil {
		if seen := r.timeForID(id); !seen.IsZero() {
			return seen
		}
	}
	if seen, ok := r.firstSeen[id]; ok && !seen.IsZero() {
		return seen
	}
	if seen, ok := r.firstSeen[relative]; ok && !seen.IsZero() {
		return seen
	}
	if seen, ok := r.firstSeen[path.Base(relative)]; ok && !seen.IsZero() {
		return seen
	}
	if seen, ok := r.firstSeen[strconv.FormatUint(statement.Sequence, 10)]; ok && !seen.IsZero() {
		return seen
	}
	for _, observed := range r.observed {
		if observed.Statement.StatementID() == id && !observed.FirstSeen.IsZero() {
			return observed.FirstSeen
		}
	}
	return r.now
}

// readDirectoryLog is ReadLog's confined equivalent for an index directory.
// Files the layout does not name are returned as ignored rather than read.
func readDirectoryLog(root *os.Root, startingHash string) (Log, []IgnoredFile, error) {
	log := Log{
		RootID:       startingHash,
		StartingHash: startingHash,
		Head:         startingHash,
	}
	var ignored []IgnoredFile

	exists, err := rootDirectory(root, IndexSegmentsDirectory)
	if err != nil {
		return log, ignored, err
	}
	if !exists {
		log.Valid = true
		return log, ignored, nil
	}
	entries, err := fs.ReadDir(root.FS(), IndexSegmentsDirectory)
	if err != nil {
		return log, ignored, err
	}

	type segmentFile struct {
		number int
		name   string
	}
	var files []segmentFile
	for _, entry := range entries {
		name := entry.Name()
		relative := path.Join(IndexSegmentsDirectory, name)
		number, ok := parseSegmentFileName(name)
		info, infoErr := entry.Info()
		if infoErr != nil {
			return log, ignored, infoErr
		}
		if !ok {
			ignored = append(ignored, IgnoredFile{
				Path:   relative,
				Name:   name,
				Reason: "not a segment path named by the index layout",
			})
			continue
		}
		if !info.Mode().IsRegular() {
			return log, ignored, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, relative)
		}
		files = append(files, segmentFile{number: number, name: name})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].number < files[j].number })

	expected := 1
	for _, file := range files {
		if file.number != expected {
			return log, ignored, &SegmentError{
				Segment:         expected,
				Position:        len(log.Entries) + 1,
				Index:           len(log.Entries),
				SegmentPosition: 1,
				Path:            filepath.Join(root.Name(), IndexSegmentsDirectory, file.name),
				Err:             fmt.Errorf("%w: segment %06d is missing before %06d", ErrSegmentMissing, expected, file.number),
			}
		}
		data, err := readDirectoryFile(root, path.Join(IndexSegmentsDirectory, file.name))
		if err != nil {
			return log, ignored, err
		}
		segmentEntries, parseErr := parseSegmentBytes(data, file.number, path.Join(IndexSegmentsDirectory, file.name))
		segment := LogSegment{
			Number:        file.number,
			Path:          filepath.Join(root.Name(), IndexSegmentsDirectory, file.name),
			FirstPosition: len(log.Entries) + 1,
		}
		log.Segments = append(log.Segments, segment)
		segmentIndex := len(log.Segments) - 1
		for i, entry := range segmentEntries {
			if err := appendEntryToLog(&log, entry, file.number, i+1); err != nil {
				log.Err = err
				return log, ignored, err
			}
			log.Segments[segmentIndex].Entries = append(log.Segments[segmentIndex].Entries, entry)
		}
		if parseErr != nil {
			var parsed *SegmentError
			if errors.As(parseErr, &parsed) {
				copied := *parsed
				copied.Segment = file.number
				copied.Path = filepath.Join(root.Name(), IndexSegmentsDirectory, file.name)
				copied.Position = len(log.Entries) + 1
				copied.Index = len(log.Entries)
				if copied.SegmentPosition < 1 {
					copied.SegmentPosition = len(segmentEntries) + 1
				}
				parseErr = &copied
			}
			log.Err = parseErr
			return log, ignored, parseErr
		}
		expected++
	}
	log.Valid = true
	return log, ignored, nil
}

func writeDirectory(args ...any) (DirectoryVerification, error) {
	req, err := parseDirectoryWriteArgs(args)
	if err != nil {
		return DirectoryVerification{}, err
	}
	rootID := req.root.StatementID()
	if rootID == "" {
		return DirectoryVerification{}, fmt.Errorf("%w: root statement is invalid", ErrDirectory)
	}
	entries := req.entries
	if len(entries) == 0 {
		entries = req.log.Entries
	}
	if len(entries) == 0 {
		for _, segment := range req.log.Segments {
			entries = append(entries, segment.Entries...)
		}
	}
	if len(req.log.Entries) == 0 && len(entries) > 0 {
		req.log.Entries = append([]Entry(nil), entries...)
		req.log.RootID = rootID
		req.log.StartingHash = rootID
		req.log.Head = entries[len(entries)-1].Hash()
	}
	if req.log.Head == "" {
		req.log.Head = rootID
	}
	if req.log.RootID == "" {
		req.log.RootID = rootID
	}
	if req.log.StartingHash == "" {
		req.log.StartingHash = rootID
	}
	result := DirectoryVerification{
		Root:          req.root,
		RootStatement: req.root,
		Policy:        append([]byte(nil), req.policy...),
		PolicyText:    append([]byte(nil), req.policy...),
		PolicyString:  string(req.policy),
		Class:         req.root.Class,
		Log:           req.log,
		VerifiedLog:   req.log,
		Entries:       append([]Entry(nil), entries...),
		Head:          req.log.Head,
		KeyStatements: append([]keys.Statement(nil), req.statements...),
		Statements:    append([]keys.Statement(nil), req.statements...),
	}
	if result.Head == "" {
		result.Head = rootID
	}

	if err := os.MkdirAll(req.dir, 0o755); err != nil {
		return result, err
	}
	root, err := os.OpenRoot(req.dir)
	if err != nil {
		return result, err
	}
	defer root.Close()

	existing, err := inspectDirectoryForWrite(root)
	if err != nil {
		return result, err
	}

	firstVersion, err := decideFirstVersion(root, req, existing)
	if err != nil {
		return result, err
	}
	if firstVersion {
		if len(req.adopted) > MaxAdoptedDepth {
			return result, fmt.Errorf("%w: more than %d adopted folders inside each other", ErrAdoption, MaxAdoptedDepth)
		}
		fork := req.root
		for _, feed := range req.adopted {
			if err := checkAdoptedFeed(fork, feed); err != nil {
				return result, err
			}
			fork = feed.Root
		}
		if fork.IsFork() {
			return result, fmt.Errorf("%w: a fork's first version needs the feed %s", ErrAdoption, fork.Adoption.Feed)
		}
	}

	newSegments, err := planNewSegments(req, existing, logStart(req.root, req.adopted))
	if err != nil {
		return result, err
	}
	newStatements, err := planNewKeyStatements(req, existing)
	if err != nil {
		return result, err
	}

	type newFile struct {
		path string
		data []byte
	}
	var newFiles []newFile
	for _, segment := range newSegments {
		newFiles = append(newFiles, newFile{
			path: path.Join(IndexSegmentsDirectory, SegmentFileName(segment.number)),
			data: segment.data,
		})
	}
	for _, statement := range newStatements {
		newFiles = append(newFiles, newFile{path: statement.path, data: statement.data})
	}
	sort.Slice(newFiles, func(i, j int) bool { return newIndexFileLess(newFiles[i].path, newFiles[j].path) })

	if !firstVersion && len(newFiles) == 0 {
		// The caller supplied only files that are already present. A new
		// version has nothing to add, so it must not add an empty block.
		result.Files = existing.fileOrder()
		result.FileList = append([]string(nil), result.Files...)
		return result, nil
	}

	oldOrder := existing.fileOrder()
	var block []newFile
	var adopted []adoptedFile
	blockBytes := 0
	if firstVersion {
		block = append(block,
			newFile{path: IndexRootFile, data: req.rootBytes},
			newFile{path: IndexPolicyFile, data: req.policy},
		)
		blockBytes += len(req.rootBytes) + len(req.policy)
		adopted = adoptedFiles(req.adopted)
		for _, file := range adopted {
			block = append(block, newFile{path: file.path, data: file.data})
			blockBytes += len(file.data)
		}
	}
	for _, file := range newFiles {
		block = append(block, file)
		blockBytes += len(file.data)
	}
	if len(block) == 0 {
		return result, nil
	}

	totalSegments := existing.segmentCount + len(newSegments)
	totalStatements := existing.statementCount + len(newStatements)
	paddingPath := directoryPaddingPath(totalSegments, totalStatements)
	paddingLength := IndexPieceSize - blockBytes%IndexPieceSize
	padding := make([]byte, paddingLength)

	// Create parent directories only after all conflict checks pass.
	if firstVersion {
		// root.txt and policy.txt live at the top level.
	} else {
		// No action needed for top-level files.
	}
	if firstVersion || len(newSegments) > 0 {
		if err := root.MkdirAll(IndexSegmentsDirectory, 0o755); err != nil {
			return result, err
		}
	}
	if firstVersion || len(newStatements) > 0 {
		if err := root.MkdirAll(IndexKeyStatementsDirectory, 0o755); err != nil {
			return result, err
		}
	}
	if err := root.MkdirAll(IndexPaddingDirectory, 0o755); err != nil {
		return result, err
	}
	for _, file := range adopted {
		if err := root.MkdirAll(path.Dir(file.path), 0o755); err != nil {
			return result, err
		}
	}

	for _, file := range block {
		if err := createDirectoryFile(root, file.path, file.data); err != nil {
			return result, err
		}
		result.VersionFiles = append(result.VersionFiles, file.path)
	}
	if err := createOrConfirmFile(root, paddingPath, padding); err != nil {
		return result, err
	}
	result.VersionFiles = append(result.VersionFiles, paddingPath)
	result.Files = append(result.Files, oldOrder...)
	result.Files = append(result.Files, result.VersionFiles...)
	result.FileList = append([]string(nil), result.Files...)
	return result, nil
}

type existingDirectory struct {
	rootBytes       []byte
	policyBytes     []byte
	hasRoot         bool
	hasPolicy       bool
	segments        map[int][]byte
	segmentEntries  []Entry
	segmentCount    int
	statements      map[string][]byte
	statementPaths  []string
	statementCount  int
	paddingVersions []existingPadding
	// adoptedPaths is a fork's adopted folder, in its order in the first
	// version block.
	adoptedPaths []string
}

type existingPadding struct {
	segments   int
	statements int
	path       string
}

func inspectDirectoryForWrite(root *os.Root) (existingDirectory, error) {
	existing := existingDirectory{
		segments:   make(map[int][]byte),
		statements: make(map[string][]byte),
	}
	var err error
	existing.rootBytes, existing.hasRoot, err = readOptionalDirectoryFile(root, IndexRootFile)
	if err != nil {
		return existing, err
	}
	existing.policyBytes, existing.hasPolicy, err = readOptionalDirectoryFile(root, IndexPolicyFile)
	if err != nil {
		return existing, err
	}

	feeds, err := existingAdoptedFeeds(root)
	if err != nil {
		return existing, err
	}
	existing.adoptedPaths = adoptedPaths(feeds)

	if ok, err := rootDirectory(root, IndexSegmentsDirectory); err != nil {
		return existing, err
	} else if ok {
		entries, err := fs.ReadDir(root.FS(), IndexSegmentsDirectory)
		if err != nil {
			return existing, err
		}
		for _, entry := range entries {
			name := entry.Name()
			number, valid := parseSegmentFileName(name)
			if !valid {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return existing, err
			}
			if !info.Mode().IsRegular() {
				return existing, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, path.Join(IndexSegmentsDirectory, name))
			}
			data, err := readDirectoryFile(root, path.Join(IndexSegmentsDirectory, name))
			if err != nil {
				return existing, err
			}
			entries, err := ParseSegment(data)
			if err != nil {
				return existing, fmt.Errorf("index: existing segment %s: %w", name, err)
			}
			existing.segments[number] = data
			existing.segmentEntries = append(existing.segmentEntries, entries...)
		}
		for number := 1; number <= len(existing.segments); number++ {
			if _, ok := existing.segments[number]; !ok {
				return existing, fmt.Errorf("%w: existing segment %06d is missing", ErrDirectoryConflict, number)
			}
		}
		existing.segmentCount = len(existing.segments)
	}

	if ok, err := rootDirectory(root, IndexKeyStatementsDirectory); err != nil {
		return existing, err
	} else if ok {
		entries, err := fs.ReadDir(root.FS(), IndexKeyStatementsDirectory)
		if err != nil {
			return existing, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if _, _, valid := parseKeyStatementFileName(name); !valid {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return existing, err
			}
			if !info.Mode().IsRegular() {
				return existing, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, path.Join(IndexKeyStatementsDirectory, name))
			}
			data, err := readDirectoryFile(root, path.Join(IndexKeyStatementsDirectory, name))
			if err != nil {
				return existing, err
			}
			existing.statements[path.Join(IndexKeyStatementsDirectory, name)] = data
		}
		existing.statementCount = len(existing.statements)
		for name := range existing.statements {
			existing.statementPaths = append(existing.statementPaths, name)
		}
		sort.Slice(existing.statementPaths, func(i, j int) bool {
			return keyStatementFileLess(existing.statementPaths[i], existing.statementPaths[j])
		})
	}

	if ok, err := rootDirectory(root, IndexPaddingDirectory); err != nil {
		return existing, err
	} else if ok {
		entries, err := fs.ReadDir(root.FS(), IndexPaddingDirectory)
		if err != nil {
			return existing, err
		}
		for _, entry := range entries {
			segments, statements, valid := parsePaddingFileName(entry.Name())
			if !valid {
				continue
			}
			existing.paddingVersions = append(existing.paddingVersions, existingPadding{
				segments:   segments,
				statements: statements,
				path:       path.Join(IndexPaddingDirectory, entry.Name()),
			})
		}
		sort.Slice(existing.paddingVersions, func(i, j int) bool {
			if existing.paddingVersions[i].segments != existing.paddingVersions[j].segments {
				return existing.paddingVersions[i].segments < existing.paddingVersions[j].segments
			}
			return existing.paddingVersions[i].statements < existing.paddingVersions[j].statements
		})
	}
	return existing, nil
}

// fileOrder reconstructs the payload order of the blocks already in the
// directory from their padding files. A directory written elsewhere without
func (existing existingDirectory) fileOrder() []string {
	return existing.fileOrderWith(existing.statementPaths, newIndexFileLess)
}

// legacyFileOrder is the order the old writer produced on its final append:
// the old lexical reconstruction of all earlier versions, then the new
// version's files in path-byte order.
func (existing existingDirectory) legacyFileOrder() []string {
	if len(existing.paddingVersions) == 0 {
		return nil
	}
	last := existing.paddingVersions[len(existing.paddingVersions)-1]
	pathLess := func(a, b string) bool { return a < b }

	var block []string
	addSegments := func(from, to int) {
		for number := from; number <= to; number++ {
			if _, ok := existing.segments[number]; ok {
				block = append(block, path.Join(IndexSegmentsDirectory, SegmentFileName(number)))
			}
		}
	}
	addStatements := func(from, to int) {
		for i := from; i < to && i < len(existing.statementPaths); i++ {
			block = append(block, existing.statementPaths[i])
		}
	}

	if len(existing.paddingVersions) == 1 {
		var order []string
		if existing.hasRoot {
			order = append(order, IndexRootFile)
		}
		if existing.hasPolicy {
			order = append(order, IndexPolicyFile)
		}
		order = append(order, existing.adoptedPaths...)
		addSegments(1, last.segments)
		addStatements(0, last.statements)
		sort.Slice(block, func(i, j int) bool { return pathLess(block[i], block[j]) })
		order = append(order, block...)
		return append(order, last.path)
	}

	previous := existing.paddingVersions[len(existing.paddingVersions)-2]
	prefix := existing
	prefix.paddingVersions = append([]existingPadding(nil), existing.paddingVersions[:len(existing.paddingVersions)-1]...)
	statementCount := previous.statements
	if statementCount > len(existing.statementPaths) {
		statementCount = len(existing.statementPaths)
	}
	prefix.statementPaths = append([]string(nil), existing.statementPaths[:statementCount]...)
	order := prefix.legacyReconstructionFileOrder()

	addSegments(previous.segments+1, last.segments)
	addStatements(previous.statements, last.statements)
	sort.Slice(block, func(i, j int) bool { return pathLess(block[i], block[j]) })
	order = append(order, block...)
	return append(order, last.path)
}

// legacyReconstructionFileOrder is the old repair path: statement names were
// assigned to version blocks in global lexical order, and each block was
// then sorted by path bytes.
func (existing existingDirectory) legacyReconstructionFileOrder() []string {
	statementPaths := append([]string(nil), existing.statementPaths...)
	sort.Strings(statementPaths)
	return existing.fileOrderWith(statementPaths, func(a, b string) bool { return a < b })
}

func (existing existingDirectory) fileOrderWith(statementPaths []string, less func(a, b string) bool) []string {
	if len(existing.paddingVersions) == 0 {
		return nil
	}
	var order []string
	statementAt := 0
	previousSegments, previousStatements := 0, 0
	for i, version := range existing.paddingVersions {
		if i == 0 {
			if existing.hasRoot {
				order = append(order, IndexRootFile)
			}
			if existing.hasPolicy {
				order = append(order, IndexPolicyFile)
			}
			order = append(order, existing.adoptedPaths...)
		}
		var block []string
		for number := previousSegments + 1; number <= version.segments; number++ {
			name := path.Join(IndexSegmentsDirectory, SegmentFileName(number))
			if _, ok := existing.segments[number]; ok {
				block = append(block, name)
			}
		}
		for count := previousStatements; count < version.statements && statementAt < len(statementPaths); count++ {
			block = append(block, statementPaths[statementAt])
			statementAt++
		}
		sort.Slice(block, func(i, j int) bool { return less(block[i], block[j]) })
		order = append(order, block...)
		order = append(order, version.path)
		previousSegments, previousStatements = version.segments, version.statements
	}
	return order
}

func decideFirstVersion(root *os.Root, req directoryWriteRequest, existing existingDirectory) (bool, error) {
	if existing.hasRoot != existing.hasPolicy {
		return false, fmt.Errorf("%w: only one of %s and %s exists", ErrDirectoryConflict, IndexRootFile, IndexPolicyFile)
	}
	if existing.hasRoot {
		if !bytes.Equal(existing.rootBytes, req.rootBytes) {
			return false, fmt.Errorf("%w: %s", ErrDirectoryConflict, IndexRootFile)
		}
		if !bytes.Equal(existing.policyBytes, req.policy) {
			return false, fmt.Errorf("%w: %s", ErrDirectoryConflict, IndexPolicyFile)
		}
		return false, nil
	}
	if existing.segmentCount != 0 || existing.statementCount != 0 {
		return false, fmt.Errorf("%w: existing index files have no %s", ErrDirectoryConflict, IndexRootFile)
	}
	return true, nil
}

type plannedSegment struct {
	number int
	data   []byte
}

type plannedStatement struct {
	path string
	data []byte
}

func planNewSegments(req directoryWriteRequest, existing existingDirectory, rootID string) ([]plannedSegment, error) {
	sourceSegments := req.numberedSegments
	if len(sourceSegments) == 0 && len(req.log.Segments) > 0 {
		sourceSegments = make([]numberedLogSegment, 0, len(req.log.Segments))
		for i, segment := range req.log.Segments {
			number := segment.Number
			if number == 0 {
				number = i + 1
			}
			sourceSegments = append(sourceSegments, numberedLogSegment{
				number:  number,
				entries: append([]Entry(nil), segment.Entries...),
			})
		}
	}

	existingHead := rootID
	if len(existing.segmentEntries) > 0 {
		existingHead = existing.segmentEntries[len(existing.segmentEntries)-1].Hash()
	}

	var newSegments []plannedSegment
	if len(sourceSegments) > 0 {
		// Segments carry their own boundaries. Check every old segment
		// against the immutable bytes before planning the new ones.
		covered := make(map[int]bool, len(sourceSegments))
		firstNumber := sourceSegments[0].number
		if firstNumber < 1 {
			return nil, fmt.Errorf("%w: source segment number %d", ErrInvalidSegmentNumber, firstNumber)
		}
		tail := false
		if existing.segmentCount > 0 && len(sourceSegments[0].entries) > 0 && sourceSegments[0].entries[0].Previous == existingHead {
			// A caller may pass only the new segments, without their
			// numbers. Their first entry names the head we already hold.
			tail = true
			copied := append([]numberedLogSegment(nil), sourceSegments...)
			for i := range copied {
				copied[i].number = existing.segmentCount + i + 1
			}
			sourceSegments = copied
			firstNumber = sourceSegments[0].number
		}
		if firstNumber > 1 && firstNumber != existing.segmentCount+1 {
			return nil, fmt.Errorf("%w: supplied log starts at segment %06d", ErrDirectoryConflict, firstNumber)
		}
		for _, source := range sourceSegments {
			number := source.number
			covered[number] = true
			encoded, err := EncodeSegment(source.entries)
			if err != nil {
				return nil, fmt.Errorf("index: new segment %06d: %w", number, err)
			}
			if number <= existing.segmentCount {
				if !bytes.Equal(existing.segments[number], encoded) {
					return nil, fmt.Errorf("%w: %s/%06d", ErrDirectoryConflict, IndexSegmentsDirectory, number)
				}
				continue
			}
			expectedNumber := existing.segmentCount + len(newSegments) + 1
			if number != expectedNumber {
				return nil, fmt.Errorf("%w: new segment is %06d, want %06d", ErrInvalidSegmentNumber, number, expectedNumber)
			}
			newSegments = append(newSegments, plannedSegment{number: number, data: encoded})
		}
		if !tail && firstNumber == 1 {
			for number := 1; number <= existing.segmentCount; number++ {
				if !covered[number] {
					return nil, fmt.Errorf("%w: supplied log omits existing segment %06d", ErrDirectoryConflict, number)
				}
			}
		}
	} else {
		entries := req.entries
		if len(entries) == 0 {
			entries = req.log.Entries
		}
		var newEntries []Entry
		switch {
		case len(entries) == 0:
			// A key-statement-only version writes no segment.
		case len(existing.segmentEntries) > 0 && entries[0].Previous == existingHead:
			// A caller may pass only the new tail, whatever its length.
			newEntries = entries
		case len(entries) < len(existing.segmentEntries):
			return nil, fmt.Errorf("%w: supplied log is shorter than the directory's log", ErrDirectoryConflict)
		default:
			for i, old := range existing.segmentEntries {
				if !bytes.Equal(entries[i].Encode(), old.Encode()) {
					return nil, fmt.Errorf("%w: log entry %d differs", ErrDirectoryConflict, i+1)
				}
			}
			newEntries = entries[len(existing.segmentEntries):]
		}
		for start := 0; start < len(newEntries); start += MaxSegmentEntries {
			end := start + MaxSegmentEntries
			if end > len(newEntries) {
				end = len(newEntries)
			}
			encoded, err := EncodeSegment(newEntries[start:end])
			if err != nil {
				return nil, err
			}
			newSegments = append(newSegments, plannedSegment{
				number: existing.segmentCount + len(newSegments) + 1,
				data:   encoded,
			})
		}
	}

	if len(newSegments) > 0 {
		// The first new entry must chain from the head the directory already
		// holds. This does not authorize it; the keys do that at read time.
		entries := make([]Entry, 0)
		for _, segment := range newSegments {
			parsed, err := ParseSegment(segment.data)
			if err != nil {
				return nil, err
			}
			entries = append(entries, parsed...)
		}
		if err := CheckChain(entries, existingHead); err != nil {
			return nil, fmt.Errorf("index: new segment does not extend the directory: %w", err)
		}
	}
	return newSegments, nil
}

func planNewKeyStatements(req directoryWriteRequest, existing existingDirectory) ([]plannedStatement, error) {
	seen := make(map[string][]byte, len(req.statements))
	var planned []plannedStatement
	for _, statement := range req.statements {
		if statement.Sequence == 0 {
			return nil, fmt.Errorf("index: key statement has invalid sequence 0")
		}
		id := statement.StatementID()
		if id == "" {
			return nil, fmt.Errorf("index: key statement is invalid")
		}
		encoded := statement.Encode()
		if len(encoded) == 0 {
			return nil, fmt.Errorf("index: key statement %s has no encoding", id)
		}
		name := KeyStatementFileName(statement.Sequence, id)
		relative := path.Join(IndexKeyStatementsDirectory, name)
		if old, ok := existing.statements[relative]; ok {
			if !bytes.Equal(old, encoded) {
				return nil, fmt.Errorf("%w: %s", ErrDirectoryConflict, relative)
			}
			continue
		}
		if previous, ok := seen[relative]; ok {
			if !bytes.Equal(previous, encoded) {
				return nil, fmt.Errorf("%w: two key statements name %s with different bytes", ErrDirectoryConflict, relative)
			}
			continue
		}
		seen[relative] = encoded
		planned = append(planned, plannedStatement{path: relative, data: encoded})
	}
	return planned, nil
}

func parseDirectoryWriteArgs(args []any) (directoryWriteRequest, error) {
	var req directoryWriteRequest
	var stringArgs []string
	var byteArgs [][]byte
	var rootSet bool

	for _, arg := range args {
		switch value := arg.(type) {
		case nil:
		case time.Time:
			// A write needs no clock; accept one for call-shape symmetry.
		case keys.FeedAddress:
			// The root statement is the writer's authority.
		case string:
			stringArgs = append(stringArgs, value)
		case []byte:
			byteArgs = append(byteArgs, append([]byte(nil), value...))
		case keys.RootStatement:
			req.root = value
			req.rootBytes = value.Bytes()
			rootSet = true
		case *keys.RootStatement:
			if value == nil {
				return req, fmt.Errorf("index: nil root statement")
			}
			req.root = *value
			req.rootBytes = value.Bytes()
			rootSet = true
		case keys.Statement:
			req.statements = append(req.statements, value)
		case *keys.Statement:
			if value == nil {
				return req, fmt.Errorf("index: nil key statement")
			}
			req.statements = append(req.statements, *value)
		case []keys.Statement:
			req.statements = append(req.statements, value...)
		case []*keys.Statement:
			for _, statement := range value {
				if statement == nil {
					return req, fmt.Errorf("index: nil key statement")
				}
				req.statements = append(req.statements, *statement)
			}
		case keys.ObservedStatement:
			req.statements = append(req.statements, value.Statement)
		case []keys.ObservedStatement:
			for _, observed := range value {
				req.statements = append(req.statements, observed.Statement)
			}
		case Log:
			req.log = value
		case *Log:
			if value == nil {
				return req, fmt.Errorf("index: nil log")
			}
			req.log = *value
		case []Entry:
			req.entries = append([]Entry(nil), value...)
		case [][]Entry:
			for i, entries := range value {
				number := i + 1
				if len(req.numberedSegments) > 0 {
					number = req.numberedSegments[len(req.numberedSegments)-1].number + 1
				}
				req.segments = append(req.segments, append([]Entry(nil), entries...))
				req.numberedSegments = append(req.numberedSegments, numberedLogSegment{
					number:  number,
					entries: append([]Entry(nil), entries...),
				})
			}
		case []AdoptedFeed:
			req.adopted = value
		case []LogSegment:
			for i, segment := range value {
				number := segment.Number
				if number == 0 {
					number = i + 1
				}
				req.segments = append(req.segments, append([]Entry(nil), segment.Entries...))
				req.numberedSegments = append(req.numberedSegments, numberedLogSegment{
					number:  number,
					entries: append([]Entry(nil), segment.Entries...),
				})
			}
		case DirectoryVerification:
			mergeDirectoryValue(&req, value)
		case *DirectoryVerification:
			if value == nil {
				return req, fmt.Errorf("index: nil directory value")
			}
			mergeDirectoryValue(&req, *value)
		case WriteDirectoryOptions:
			mergeWriteOptions(&req, value)
		case *WriteDirectoryOptions:
			if value == nil {
				return req, fmt.Errorf("index: nil write options")
			}
			mergeWriteOptions(&req, *value)
		default:
			return req, fmt.Errorf("index: unsupported WriteDirectory argument %T", arg)
		}
	}

	if !rootSet && len(req.rootBytes) > 0 {
		parsed, err := keys.ParseRootStatement(req.rootBytes)
		if err != nil {
			return req, fmt.Errorf("index: invalid root statement in write options: %w", err)
		}
		req.root = parsed
		rootSet = true
	}

	// A root may be passed as its exact bytes or text. Identify it by
	// parsing, not by position, so policy bytes are never mistaken for it.
	if !rootSet {
		for i, data := range byteArgs {
			parsed, err := keys.ParseRootStatement(data)
			if err == nil {
				req.root = parsed
				req.rootBytes = append([]byte(nil), data...)
				rootSet = true
				byteArgs = append(byteArgs[:i], byteArgs[i+1:]...)
				break
			}
		}
	}
	if !rootSet {
		for i, text := range stringArgs {
			if !strings.HasPrefix(text, "trumpet-root ") {
				continue
			}
			parsed, err := keys.ParseRootStatement([]byte(text))
			if err == nil {
				req.root = parsed
				req.rootBytes = []byte(text)
				rootSet = true
				stringArgs = append(stringArgs[:i], stringArgs[i+1:]...)
				break
			}
		}
	}
	if !rootSet {
		return req, fmt.Errorf("index: WriteDirectory needs a root statement")
	}
	if len(req.rootBytes) == 0 {
		req.rootBytes = req.root.Bytes()
	}
	if len(req.rootBytes) == 0 {
		return req, fmt.Errorf("index: root statement has no encoding")
	}

	if req.dir == "" {
		dir, remainingStrings, err := takeDirectoryName(stringArgs)
		if err != nil {
			return req, err
		}
		req.dir = dir
		stringArgs = remainingStrings
	}

	if req.policy == nil {
		switch {
		case len(byteArgs) == 1:
			req.policy = byteArgs[0]
		case len(byteArgs) > 1:
			return req, fmt.Errorf("index: WriteDirectory received more than one policy byte slice")
		case len(stringArgs) == 1:
			req.policy = []byte(stringArgs[0])
			stringArgs = nil
		case len(stringArgs) > 1:
			return req, fmt.Errorf("index: WriteDirectory received more than one policy text")
		}
	}
	if len(stringArgs) != 0 {
		return req, fmt.Errorf("index: WriteDirectory has unused string argument %q", stringArgs[0])
	}
	if len(byteArgs) > 1 {
		return req, fmt.Errorf("index: WriteDirectory has unused byte arguments")
	}
	if req.dir == "" {
		return req, ErrNoDirectory
	}
	return req, nil
}

func mergeDirectoryValue(req *directoryWriteRequest, value DirectoryVerification) {
	if len(value.Root.Bytes()) > 0 {
		req.root = value.Root
		req.rootBytes = value.Root.Bytes()
	} else if len(value.RootStatement.Bytes()) > 0 {
		req.root = value.RootStatement
		req.rootBytes = value.RootStatement.Bytes()
	}
	req.statements = append(req.statements, value.KeyStatements...)
	if len(req.statements) == 0 {
		req.statements = append(req.statements, value.Statements...)
	}
	if value.Policy != nil {
		req.policy = append([]byte(nil), value.Policy...)
	} else if value.PolicyText != nil {
		req.policy = append([]byte(nil), value.PolicyText...)
	}
	if len(value.Log.Segments) > 0 || len(value.Log.Entries) > 0 {
		req.log = value.Log
	} else if len(value.Entries) > 0 {
		req.entries = append([]Entry(nil), value.Entries...)
	}
}

func mergeWriteOptions(req *directoryWriteRequest, options WriteDirectoryOptions) {
	if options.Directory != "" {
		req.dir = options.Directory
	} else if options.Dir != "" {
		req.dir = options.Dir
	}
	if len(options.RootBytes) > 0 {
		if parsed, err := keys.ParseRootStatement(options.RootBytes); err == nil {
			req.root = parsed
		}
		req.rootBytes = append([]byte(nil), options.RootBytes...)
	} else if len(options.Root.Bytes()) > 0 {
		req.root = options.Root
		req.rootBytes = options.Root.Bytes()
	}
	req.statements = append(req.statements, options.KeyStatements...)
	req.statements = append(req.statements, options.Statements...)
	if options.Policy != nil {
		req.policy = append([]byte(nil), options.Policy...)
	} else if options.PolicyText != nil {
		req.policy = append([]byte(nil), options.PolicyText...)
	}
	if len(options.Segments) > 0 {
		for i, entries := range options.Segments {
			number := i + 1
			if len(req.numberedSegments) > 0 {
				number = req.numberedSegments[len(req.numberedSegments)-1].number + 1
			}
			req.segments = append(req.segments, append([]Entry(nil), entries...))
			req.numberedSegments = append(req.numberedSegments, numberedLogSegment{number: number, entries: append([]Entry(nil), entries...)})
		}
	} else if len(options.Entries) > 0 {
		req.entries = append([]Entry(nil), options.Entries...)
	} else if len(options.Log.Entries) > 0 || len(options.Log.Segments) > 0 {
		req.log = options.Log
	}
}

func takeDirectoryName(values []string) (string, []string, error) {
	if len(values) == 0 {
		return "", nil, ErrNoDirectory
	}
	if len(values) == 1 {
		return values[0], nil, nil
	}
	// A directory that already exists is the destination. This keeps the
	// common (dir, root, statements, policy text, log) call unambiguous even
	// when the policy is a string.
	for i, value := range values {
		if info, err := os.Stat(value); err == nil && info.IsDir() {
			return value, append(append([]string(nil), values[:i]...), values[i+1:]...), nil
		}
	}
	// Otherwise the first argument is the destination, matching every
	// other writer in this package.
	return values[0], values[1:], nil
}

func parseDirectoryVerifyArgs(args []any) (directoryVerifyRequest, error) {
	var req directoryVerifyRequest
	var stringArgs []string
	var haveAddress bool

	for _, arg := range args {
		switch value := arg.(type) {
		case nil:
		case keys.FeedAddress:
			req.address = value
			haveAddress = true
		case *keys.FeedAddress:
			if value == nil {
				return req, fmt.Errorf("index: nil feed address")
			}
			req.address = *value
			haveAddress = true
		case string:
			stringArgs = append(stringArgs, value)
		case time.Time:
			req.now = value
		case map[string]time.Time:
			req.firstSeen = value
		case FirstSeenTimes:
			req.firstSeen = map[string]time.Time(value)
		case []time.Time:
			req.timeList = append([]time.Time(nil), value...)
		case keys.ObservedStatement:
			req.observed = append(req.observed, value)
		case []keys.ObservedStatement:
			req.observed = append(req.observed, value...)
		case keys.Statement:
			req.observed = append(req.observed, keys.ObservedStatement{Statement: value})
		case []keys.Statement:
			for _, statement := range value {
				req.observed = append(req.observed, keys.ObservedStatement{Statement: statement})
			}
		case func(string) time.Time:
			req.timeForID = value
		case func(keys.Statement) time.Time:
			req.timeForSTM = value
		case Log:
			held := value
			req.held = &held
			req.extend = true
		case []Entry:
			held := Log{Entries: append([]Entry(nil), value...)}
			if len(value) > 0 {
				held.StartingHash = value[0].Previous
				held.RootID = value[0].Previous
				held.Head = value[len(value)-1].Hash()
			}
			req.held = &held
			req.extend = true
		case *Log:
			if value == nil {
				return req, fmt.Errorf("index: nil held log")
			}
			held := *value
			req.held = &held
			req.extend = true
		case DirectoryVerification:
			held := value.Log
			req.held = &held
			req.extend = true
		case *DirectoryVerification:
			if value == nil {
				return req, fmt.Errorf("index: nil held directory")
			}
			held := value.Log
			req.held = &held
			req.extend = true
		case VerifyDirectoryOptions:
			mergeVerifyOptions(&req, value)
		case *VerifyDirectoryOptions:
			if value == nil {
				return req, fmt.Errorf("index: nil verify options")
			}
			mergeVerifyOptions(&req, *value)
		default:
			return req, fmt.Errorf("index: unsupported VerifyDirectory argument %T", arg)
		}
	}

	var remaining []string
	for _, text := range stringArgs {
		normalized := strings.ToLower(strings.TrimSpace(text))
		if !haveAddress && strings.HasPrefix(normalized, keys.FeedAddressPrefix+"-") {
			address, err := keys.ParseFeedAddress(text)
			if err != nil {
				return req, fmt.Errorf("%w: %v", ErrNoFeedAddress, err)
			}
			req.address = address
			haveAddress = true
			continue
		}
		remaining = append(remaining, text)
	}
	if !haveAddress {
		return req, ErrNoFeedAddress
	}
	if len(remaining) == 0 {
		return req, ErrNoDirectory
	}
	if len(remaining) > 1 {
		return req, fmt.Errorf("index: VerifyDirectory received more than one directory name")
	}
	req.dir = remaining[0]
	return req, nil
}

func mergeVerifyOptions(req *directoryVerifyRequest, options VerifyDirectoryOptions) {
	if len(options.FirstSeen) > 0 {
		req.firstSeen = options.FirstSeen
	} else if len(options.Times) > 0 {
		req.firstSeen = options.Times
	}
	if len(options.FirstSeenList) > 0 {
		req.timeList = append([]time.Time(nil), options.FirstSeenList...)
	}
	if !options.Now.IsZero() {
		req.now = options.Now
	}
	if options.HeldLog != nil {
		req.held = options.HeldLog
		req.extend = true
	} else if options.Held != nil {
		req.held = options.Held
		req.extend = true
	}
	if options.Extend {
		req.extend = true
	}
}

// KeyStatementFileName returns the index path name for a key statement
// sequence and Statement ID.
func KeyStatementFileName(sequence uint64, statementID string) string {
	return strconv.FormatUint(sequence, 10) + "-" + statementID + ".txt"
}

// KeyStatementPath returns key-statements/<sequence>-<Statement ID>.txt.
func KeyStatementPath(statement keys.Statement) string {
	return path.Join(IndexKeyStatementsDirectory, KeyStatementFileName(statement.Sequence, statement.StatementID()))
}

// newIndexFileLess orders the files of one version block. Key statements
// follow key-history sequence order, not the lexical order of their decimal
// names, so 9 sorts before 10. Segment names have fixed-width numbers, so
// their lexical order is already their sequence order.
func newIndexFileLess(a, b string) bool {
	aDir, bDir := path.Dir(a), path.Dir(b)
	if aDir != bDir {
		return aDir < bDir
	}
	if aDir == IndexKeyStatementsDirectory {
		return keyStatementFileLess(a, b)
	}
	return a < b
}

func keyStatementFileLess(a, b string) bool {
	aSequence, aID, aOK := parseKeyStatementFileName(path.Base(a))
	bSequence, bID, bOK := parseKeyStatementFileName(path.Base(b))
	if aOK && bOK {
		if aSequence != bSequence {
			return aSequence < bSequence
		}
		if aID != bID {
			return aID < bID
		}
	}
	return a < b
}

// KeyStatementFilePath is an alias for KeyStatementPath.
func KeyStatementFilePath(statement keys.Statement) string { return KeyStatementPath(statement) }

// StatementPath is an alias for KeyStatementPath.
func StatementPath(statement keys.Statement) string { return KeyStatementPath(statement) }

// PaddingFileName returns the bare <S>-<K> padding name.
func PaddingFileName(segmentCount, keyStatementCount int) string {
	return strconv.Itoa(segmentCount) + "-" + strconv.Itoa(keyStatementCount)
}

// DirectoryPaddingPath returns padding/<S>-<K> for the totals after a
// version.
func DirectoryPaddingPath(segmentCount, keyStatementCount int) string {
	return path.Join(IndexPaddingDirectory, strconv.Itoa(segmentCount)+"-"+strconv.Itoa(keyStatementCount))
}

func directoryPaddingPath(segmentCount, keyStatementCount int) string {
	return DirectoryPaddingPath(segmentCount, keyStatementCount)
}

// PaddingLength returns the length of the padding file for a version block
// whose other files total blockBytes.
func PaddingLength(blockBytes int) int {
	if blockBytes < 0 {
		return 0
	}
	return IndexPieceSize - blockBytes%IndexPieceSize
}

func parseSegmentFileName(name string) (int, bool) {
	if len(name) != 6 {
		return 0, false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return 0, false
		}
	}
	number := 0
	for i := 0; i < len(name); i++ {
		number = number*10 + int(name[i]-'0')
	}
	if number < 1 || number > MaxSegments {
		return 0, false
	}
	return number, true
}

func parseKeyStatementFileName(name string) (uint64, string, bool) {
	if !strings.HasSuffix(name, ".txt") {
		return 0, "", false
	}
	stem := strings.TrimSuffix(name, ".txt")
	dash := strings.IndexByte(stem, '-')
	if dash <= 0 || dash == len(stem)-1 {
		return 0, "", false
	}
	sequenceText := stem[:dash]
	id := stem[dash+1:]
	if sequenceText == "0" || (len(sequenceText) > 1 && sequenceText[0] == '0') {
		return 0, "", false
	}
	for i := 0; i < len(sequenceText); i++ {
		if sequenceText[i] < '0' || sequenceText[i] > '9' {
			return 0, "", false
		}
	}
	sequence, err := strconv.ParseUint(sequenceText, 10, 64)
	if err != nil || sequence == 0 {
		return 0, "", false
	}
	if _, err := keys.ParsePublicKey(id); err != nil {
		return 0, "", false
	}
	if KeyStatementFileName(sequence, id) != name {
		return 0, "", false
	}
	return sequence, id, true
}

func rootDirectory(root *os.Root, name string) (bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%w: %s is not a real directory", ErrUnsafeDirectoryPath, name)
	}
	return true, nil
}

// readDirectoryFile reads a regular file through an os.Root. Lstat rejects a
// symbolic link before ReadFile can follow it; os.Root keeps every component
// beneath the directory it was opened on.
func readDirectoryFile(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, name)
	}
	return root.ReadFile(name)
}

func readOptionalDirectoryFile(root *os.Root, name string) ([]byte, bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%w: %s", ErrUnsafeDirectoryPath, name)
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func createDirectoryFile(root *os.Root, name string, data []byte) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %s", ErrDirectoryConflict, name)
		}
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = file.Close()
		}
	}()
	for len(data) > 0 {
		n, err := file.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return fmt.Errorf("index: short write to %s", name)
		}
		data = data[n:]
	}
	if err := file.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}

func createOrConfirmFile(root *os.Root, name string, data []byte) error {
	existing, found, err := readOptionalDirectoryFile(root, name)
	if err != nil {
		return err
	}
	if found {
		if !bytes.Equal(existing, data) {
			return fmt.Errorf("%w: %s", ErrDirectoryConflict, name)
		}
		return nil
	}
	return createDirectoryFile(root, name, data)
}
