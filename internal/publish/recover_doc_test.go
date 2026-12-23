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
	variableBlock := recoveryDocBlock(t, blocks, "INDEX=/path/to/index", "output folder is not empty")
	entriesBlock := recoveryDocBlock(t, blocks, "done > \"$WORK/entries.list\"")
	helperBlock := recoveryDocBlock(t, blocks, "valid_path() {", "valid_component() {")
	activeBlock := recoveryDocBlock(t, blocks, "awk '!seen[$1]++'", "$WORK/active.list")
	storedRelBlock := recoveryDocBlock(t, blocks, "stored_rel() {", "printf '%s/%s'")
	copyBlock := recoveryDocBlock(t, blocks, "hash=${line%% *}", "checks=")
	splitListBlock := recoveryDocBlock(t, blocks, "awk '!seen[$0]++'", "$WORK/split.list")
	splitBlock := recoveryDocBlock(t, blocks, "restore_split() {", "next=1")
	checkBlock := recoveryDocBlock(t, blocks, "latest[substr($0, 67)]")

	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	writeTestFile(t, filepath.Join(source, "grow.txt"), []byte("small\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "shrink.txt"), bytes.Repeat([]byte("S"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "tab\tname.txt"), []byte("tab\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "split\t1.bin"), bytes.Repeat([]byte("1"), 2500), 0o644)
	id := makeIdentity(t, base)
	first, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("first publish: %v", err)
	}
	requireContains(t, first.SplitFiles, "shrink.txt")
	requireContains(t, first.SplitFiles, "split\t1.bin")

	writeTestFile(t, filepath.Join(source, "a.txt"), []byte("new a\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "b.txt"), bytes.Repeat([]byte("Q"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "grow.txt"), bytes.Repeat([]byte("G"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "shrink.txt"), []byte("tiny\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new file\n"), 0o644)
	second, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	requireContains(t, second.SplitFiles, "grow.txt")

	downloaded := filepath.Join(base, "downloaded")
	copyRecoveryTree(t, filepath.Join(work, IndexDirectory), filepath.Join(downloaded, "index"))
	copyRecoveryTree(t, filepath.Join(work, "datasets"), filepath.Join(downloaded, "datasets"))
	out := filepath.Join(base, "doc-out")

	variableBlock = strings.Replace(variableBlock, "INDEX=/path/to/index", "INDEX="+shellQuote(filepath.Join(downloaded, "index")), 1)
	variableBlock = strings.Replace(variableBlock, "DATASETS=/path/to/downloaded-datasets", "DATASETS="+shellQuote(filepath.Join(downloaded, "datasets")), 1)
	variableBlock = strings.Replace(variableBlock, "OUT=/path/to/restored", "OUT="+shellQuote(out), 1)
	variableBlock = strings.Replace(variableBlock, "WORK=${TMPDIR:-/tmp}/trumpet-recover.$$", "WORK="+shellQuote(filepath.Join(base, "doc-work")), 1)

	script := strings.Join([]string{
		"#!/bin/sh",
		variableBlock,
		entriesBlock,
		helperBlock,
		activeBlock,
		storedRelBlock,
		copyBlock,
		splitListBlock,
		splitBlock,
		checkBlock,
		"",
	}, "\n")
	scriptPath := filepath.Join(base, "doc-procedure.sh")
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
