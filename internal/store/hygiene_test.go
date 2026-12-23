package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// destructiveOperationExemptPaths lists the only non-test code allowed to
// call os.Remove, os.RemoveAll or os.Rename:
//
//   - internal/store/ is TOOT-41's single deletion implementation for the
//     volunteer data directory.
//   - internal/swarm/ is TOOT-18's BitTorrent client. It owns the files
//     of the torrents it seeds and fetches inside the data directory, so
//     removing a torrent also removes its files. It confines every path to
//     the data directory it was given; its tests prove a hostile torrent
//     cannot escape it.
//   - internal/publish/, internal/archive/ and cmd/trumpet/publish* are the
//     TOOT-37 archive work-directory code. That is a separate archive-side
//     root, not the volunteer data directory; its atomic index replacement
//     needs rename.
//   - internal/keys/file.go writes a private key to the path the user names,
//     which is explicit output outside the volunteer data directory. TOOT-20's
//     Save creates that file with O_EXCL and only removes that same new file
//     when a later step fails, so a partial private key never remains. It
//     cannot use the store's data-directory confinement, and an unconfined
//     delete helper in the store would weaken rule 7 more. TOOT-83 records
//     this private-key output exception.
//   - internal/follow/ writes a one-shot retrieve/rebuild/survey destination
//     only after the candidate has verified. Rule 7 makes that destination
//     an explicit output exception. It refuses a non-empty destination, never
//     replaces an existing file, and removes only paths its own copy created.
//
// Test files are excluded everywhere because test cleanup legitimately
// removes its own temporary directories.
var destructiveOperationExemptPaths = []string{
	"internal/store/",
	"internal/swarm/",
	"internal/publish/",
	"internal/archive/",
	"cmd/trumpet/publish",
	"internal/keys/file.go",
	"internal/follow/",
}

func TestDestructiveFileOperationsOnlyLiveInStore(t *testing.T) {
	root := repositoryRoot(t)
	var violations []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if destructiveOperationExempt(rel) {
			return nil
		}
		violations = append(violations, destructiveCalls(path, rel)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("destructive calls outside the store (AGENTS.md rule 7):\n%s", strings.Join(violations, "\n"))
	}
}

func destructiveOperationExempt(rel string) bool {
	for _, prefix := range destructiveOperationExemptPaths {
		if strings.HasPrefix(rel, prefix) {
			return true
		}
	}
	return false
}

func destructiveCalls(path, rel string) []string {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return []string{rel + ": parse error: " + err.Error()}
	}
	var calls []string
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := selector.X.(*ast.Ident)
		if !ok || pkg.Name != "os" {
			return true
		}
		switch selector.Sel.Name {
		case "Remove", "RemoveAll", "Rename":
			calls = append(calls, rel+": os."+selector.Sel.Name)
		}
		return true
	})
	return calls
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}
