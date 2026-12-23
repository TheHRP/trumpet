package publish

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
	writeTestFile(t, filepath.Join(source, "split\t1.bin"), bytes.Repeat([]byte("1"), 2500), 0o644)
	id := makeIdentity(t, base)
	first, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("first publish: %v", err)
	}
	requireContains(t, first.SplitFiles, "split\t1.bin")

	writeTestFile(t, filepath.Join(source, "a.txt"), []byte("new a\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new file\n"), 0o644)
	second, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if len(second.SplitFiles) != 0 {
		t.Fatalf("second publish split files = %v, want none", second.SplitFiles)
	}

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

func runDocumentProcedure(t *testing.T, sh string, blocks []string, source, indexDir, datasetsDir, out, work string) {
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
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("documented procedure: %v\n%s\n--- script ---\n%s", err, output, script)
	}
	compareRecoveryTrees(t, source, filepath.Join(out, "demo"))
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
