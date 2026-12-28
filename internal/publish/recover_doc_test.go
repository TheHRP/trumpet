package publish

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/index"
)

// TestRecoveryDocumentProcedure runs the commands printed in
// docs/recovery-without-trumpet.md against a published feed. It keeps the
// manual procedure and the tested script from drifting apart.
func TestRecoveryDocumentProcedure(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	doc, err := os.ReadFile("../../docs/recovery-without-trumpet.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := recoveryDocBlocks(t, string(doc))

	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	writeTestFile(t, filepath.Join(source, "a.txt"), []byte("old a\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "e", "f.txt"), []byte("nested\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "grow.txt"), []byte("small\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "shrink.txt"), bytes.Repeat([]byte("S"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "split\t1.bin"), bytes.Repeat([]byte("1"), 2500), 0o644)
	id := makeIdentity(t, base)
	first, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("first publish: %v", err)
	}
	requireContains(t, first.SplitFiles, "shrink.txt")
	requireContains(t, first.SplitFiles, "split\t1.bin")

	writeTestFile(t, filepath.Join(source, "a.txt"), []byte("new a\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "split\t1.bin"), bytes.Repeat([]byte("2"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "grow.txt"), bytes.Repeat([]byte("G"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "shrink.txt"), []byte("tiny\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new file\n"), 0o644)
	second, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	requireContains(t, second.SplitFiles, "grow.txt")
	requireContains(t, second.SplitFiles, "split\t1.bin")

	// The script's own layout: dataset folders named by dataset ID.
	byID := filepath.Join(base, "downloaded")
	copyRecoveryTree(t, filepath.Join(work, IndexDirectory), filepath.Join(byID, "index"))
	copyRecoveryTree(t, filepath.Join(work, "datasets"), filepath.Join(byID, "datasets"))
	runDocumentProcedure(t, sh, blocks, source,
		filepath.Join(byID, "index"),
		filepath.Join(byID, "datasets"),
		filepath.Join(base, "doc-out"),
		filepath.Join(base, "doc-work"))

	// A stock BitTorrent client names the payload folder by torrent name.
	byName := filepath.Join(base, "by-name")
	copyRecoveryTree(t, filepath.Join(work, IndexDirectory), filepath.Join(byName, "index"))
	for _, added := range append(append([]DatasetResult(nil), first.Datasets...), second.Datasets...) {
		copyRecoveryTree(t,
			filepath.Join(work, "datasets", added.ID),
			filepath.Join(byName, "datasets", added.Name))
	}
	runDocumentProcedure(t, sh, blocks, source,
		filepath.Join(byName, "index"),
		filepath.Join(byName, "datasets"),
		filepath.Join(base, "doc-out-by-name"),
		filepath.Join(base, "doc-work-by-name"))
}

func runDocumentProcedureResult(t *testing.T, sh string, blocks []string, indexDir, datasetsDir, out, work string) ([]byte, error) {
	t.Helper()
	variableBlock := recoveryDocBlock(t, blocks, "INDEX=/path/to/index", "output folder is not empty")
	entriesBlock := recoveryDocBlock(t, blocks, "done > \"$WORK/entries.list\"")
	helperBlock := recoveryDocBlock(t, blocks, "valid_path() {", "valid_component() {")
	activeBlock := recoveryDocBlock(t, blocks, "seen[dataset]++", "$WORK/active.list")
	storedRelBlock := recoveryDocBlock(t, blocks, "stored_rel() {", "printf '%s/%s'")
	copyBlock := recoveryDocBlock(t, blocks, "hash=${line%% *}", "checks=")
	splitBlock := recoveryDocBlock(t, blocks, "restore_split() {", "next=1")
	checkBlock := recoveryDocBlock(t, blocks, "latest[substr($0, 67)]")

	variableBlock = strings.Replace(variableBlock, "INDEX=/path/to/index", "INDEX="+shellQuote(indexDir), 1)
	variableBlock = strings.Replace(variableBlock, "DATASETS=/path/to/downloaded-datasets", "DATASETS="+shellQuote(datasetsDir), 1)
	variableBlock = strings.Replace(variableBlock, "OUT=/path/to/restored", "OUT="+shellQuote(out), 1)
	variableBlock = strings.Replace(variableBlock, "WORK=${TMPDIR:-/tmp}/trumpet-recover.$$", "WORK="+shellQuote(work), 1)

	script := strings.Join([]string{
		"#!/bin/sh",
		variableBlock,
		entriesBlock,
		helperBlock,
		activeBlock,
		storedRelBlock,
		copyBlock,
		splitBlock,
		checkBlock,
		"",
	}, "\n")
	scriptDir := t.TempDir()
	scriptPath := filepath.Join(scriptDir, "doc-procedure.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, scriptPath)
	return cmd.CombinedOutput()
}

func runDocumentProcedure(t *testing.T, sh string, blocks []string, source, indexDir, datasetsDir, out, work string) {
	t.Helper()
	output, err := runDocumentProcedureResult(t, sh, blocks, indexDir, datasetsDir, out, work)
	if err != nil {
		t.Fatalf("documented procedure: %v\n%s", err, output)
	}
	compareRecoveryTrees(t, source, filepath.Join(out, "demo"))
	assertOnlyCollection(t, out, "demo")
}

func recoveryDocBlocks(t *testing.T, doc string) []string {
	t.Helper()
	var blocks []string
	var current []string
	inside := false
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "```") {
			if inside {
				blocks = append(blocks, strings.Join(current, "\n"))
				current = nil
			}
			inside = !inside
			continue
		}
		if inside {
			current = append(current, line)
		}
	}
	if inside {
		t.Fatal("unterminated code block in recovery document")
	}
	return blocks
}

func recoveryDocBlock(t *testing.T, blocks []string, markers ...string) string {
	t.Helper()
	for _, block := range blocks {
		matched := true
		for _, marker := range markers {
			if !strings.Contains(block, marker) {
				matched = false
				break
			}
		}
		if matched {
			return block
		}
	}
	t.Fatalf("recovery document has no code block containing %q", markers)
	return ""
}

func shellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "'\"'\"'") + "'"
}

func writeDocTestFixture(t *testing.T, base string, manifest []byte, stored map[string][]byte) (string, string) {
	t.Helper()
	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	feed := testKey(t, 56)
	root := strings.Repeat("a", 52)
	id := strings.Repeat("ab", 20)
	add, err := index.NewAdd(root, id, "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.WriteSegmentFile(filepath.Join(indexDir, "segments", "000001"), []index.Entry{add}); err != nil {
		t.Fatal(err)
	}
	datasetsDir := filepath.Join(base, "datasets")
	dir := filepath.Join(datasetsDir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	for hash, contents := range stored {
		path := filepath.Join(dir, hash[:2], hash)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, contents, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return indexDir, datasetsDir
}

func TestRecoveryDocumentProcedureFailureGates(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	doc, err := os.ReadFile("../../docs/recovery-without-trumpet.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := recoveryDocBlocks(t, string(doc))

	t.Run("corrupt dataset", func(t *testing.T) {
		base := t.TempDir()
		contents := []byte("contents\n")
		sum := sha256.Sum256(contents)
		hash := fmt.Sprintf("%x", sum)
		manifest := []byte(fmt.Sprintf("%s  a.txt\n", hash))
		indexDir, datasetsDir := writeDocTestFixture(t, base, manifest, map[string][]byte{hash: contents})
		stored := filepath.Join(datasetsDir, strings.Repeat("ab", 20), hash[:2], hash)
		corrupt, err := os.ReadFile(stored)
		if err != nil {
			t.Fatal(err)
		}
		corrupt[0] ^= 0xff
		if err := os.Remove(stored); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stored, corrupt, 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(base, "out")
		output, err := runDocumentProcedureResult(t, sh, blocks, indexDir, datasetsDir, out, filepath.Join(base, "work"))
		if err == nil {
			t.Fatalf("documented procedure accepted a corrupt dataset:\n%s", output)
		}
		if !strings.Contains(string(output), "FAILED") {
			t.Fatalf("documented procedure did not report a checksum failure:\n%s", output)
		}
	})

	t.Run("traversal path", func(t *testing.T) {
		base := t.TempDir()
		contents := []byte("contents\n")
		sum := sha256.Sum256(contents)
		hash := fmt.Sprintf("%x", sum)
		manifest := []byte(fmt.Sprintf("%s  ../../escape\n", hash))
		indexDir, datasetsDir := writeDocTestFixture(t, base, manifest, map[string][]byte{hash: contents})
		out := filepath.Join(base, "out")
		output, err := runDocumentProcedureResult(t, sh, blocks, indexDir, datasetsDir, out, filepath.Join(base, "work"))
		if err == nil {
			t.Fatalf("documented procedure accepted a traversal path:\n%s", output)
		}
		if !strings.Contains(string(output), "unsafe manifest path") {
			t.Fatalf("documented procedure did not name the unsafe path:\n%s", output)
		}
		if _, err := os.Stat(filepath.Join(base, "escape")); !os.IsNotExist(err) {
			t.Fatalf("documented procedure wrote outside the output folder: %v", err)
		}
	})

	t.Run("duplicate manifest path", func(t *testing.T) {
		base := t.TempDir()
		manifest := []byte(strings.Repeat("11", 32) + "  same.txt\n" +
			strings.Repeat("22", 32) + "  same.txt\n")
		indexDir, datasetsDir := writeDocTestFixture(t, base, manifest, nil)
		out := filepath.Join(base, "out")
		output, err := runDocumentProcedureResult(t, sh, blocks, indexDir, datasetsDir, out, filepath.Join(base, "work"))
		if err == nil {
			t.Fatalf("documented procedure accepted a duplicate manifest path:\n%s", output)
		}
		if !strings.Contains(string(output), "duplicate manifest path") {
			t.Fatalf("documented procedure did not name the duplicate path:\n%s", output)
		}
	})

	t.Run("conflicting wholes", func(t *testing.T) {
		base := t.TempDir()
		partHash := strings.Repeat("33", 32)
		manifest := []byte(partHash + "  movie.part0001of0001\n")
		indexDir, datasetsDir := writeDocTestFixture(t, base, manifest, map[string][]byte{partHash: []byte("part\n")})
		datasetDir := filepath.Join(datasetsDir, strings.Repeat("ab", 20))
		wholes := []byte(strings.Repeat("44", 32) + "  movie\n" +
			strings.Repeat("55", 32) + "  movie\n")
		if err := os.WriteFile(filepath.Join(datasetDir, "wholes"), wholes, 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(base, "out")
		output, err := runDocumentProcedureResult(t, sh, blocks, indexDir, datasetsDir, out, filepath.Join(base, "work"))
		if err == nil {
			t.Fatalf("documented procedure accepted conflicting wholes lines:\n%s", output)
		}
		if !strings.Contains(string(output), "conflicting wholes") {
			t.Fatalf("documented procedure did not name the conflicting wholes lines:\n%s", output)
		}
	})
}

func TestRecoveryDocumentProcedureSplitTraversal(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	doc, err := os.ReadFile("../../docs/recovery-without-trumpet.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := recoveryDocBlocks(t, string(doc))
	base := t.TempDir()
	part := []byte("part\n")
	partSum := sha256.Sum256(part)
	partHash := fmt.Sprintf("%x", partSum)
	wholeSum := sha256.Sum256([]byte("whole\n"))
	wholeHash := fmt.Sprintf("%x", wholeSum)
	manifest := []byte(partHash + "  safe.part0001of0001\n")
	indexDir, datasetsDir := writeDocTestFixture(t, base, manifest, map[string][]byte{partHash: part})
	wholes := []byte(wholeHash + "  safe\n" +
		strings.Repeat("55", 32) + "  ../../escape\n")
	if err := os.WriteFile(filepath.Join(datasetsDir, strings.Repeat("ab", 20), "wholes"), wholes, 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(base, "out")
	output, err := runDocumentProcedureResult(t, sh, blocks, indexDir, datasetsDir, out, filepath.Join(base, "work"))
	if err == nil {
		t.Fatalf("documented procedure accepted a split traversal path:\n%s", output)
	}
	if !strings.Contains(string(output), "unsafe wholes path") {
		t.Fatalf("documented procedure did not name the unsafe split path:\n%s", output)
	}
	if _, err := os.Stat(filepath.Join(base, "escape")); !os.IsNotExist(err) {
		t.Fatalf("documented procedure wrote outside the output folder: %v", err)
	}
}
