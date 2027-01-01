package publish

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/index"
)

const recoverScriptPath = "../../scripts/recover.sh"

// requireStockRecoveryTools skips the test where the stock tools are not
// available. Windows has neither sh nor sha256sum or shasum in a plain install,
// so the test skips there and runs on the Linux CI runner.
func requireStockRecoveryTools(t *testing.T) string {
	t.Helper()
	tools := []string{"sh", "awk", "grep", "sed", "cat", "mkdir", "cp"}
	var missing []string
	sh := ""
	for _, tool := range tools {
		path, err := exec.LookPath(tool)
		if err != nil {
			missing = append(missing, tool)
			continue
		}
		if tool == "sh" {
			sh = path
		}
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		if _, err := exec.LookPath("shasum"); err != nil {
			missing = append(missing, "sha256sum or shasum")
		}
	}
	if len(missing) > 0 {
		t.Skipf("stock recovery tools are missing (%s); this test runs on Linux CI", strings.Join(missing, ", "))
	}
	return sh
}

func copyRecoveryTree(t *testing.T, source, destination string) {
	t.Helper()
	if err := os.MkdirAll(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(source, destination); err != nil {
		t.Fatalf("copy %s: %v", source, err)
	}
}

func recoveryTreeHashes(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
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
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[rel] = fmt.Sprintf("%x", sha256.Sum256(contents))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return files
}

func assertOnlyCollection(t *testing.T, out, want string) {
	t.Helper()
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("read output folder: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != want {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("output folder contains %v, want only %s", names, want)
	}
}

func compareRecoveryTrees(t *testing.T, want, got string) {
	t.Helper()
	wantFiles := recoveryTreeHashes(t, want)
	gotFiles := recoveryTreeHashes(t, got)
	if len(wantFiles) != len(gotFiles) {
		t.Fatalf("restored tree has %d files, want %d\nrestored: %v\nwant: %v", len(gotFiles), len(wantFiles), gotFiles, wantFiles)
	}
	for path, wantHash := range wantFiles {
		gotHash, ok := gotFiles[path]
		if !ok {
			t.Errorf("restored tree is missing %s", path)
			continue
		}
		if gotHash != wantHash {
			t.Errorf("restored %s has SHA-256 %s, want %s", path, gotHash, wantHash)
		}
	}
}

func requireContains(t *testing.T, values []string, want string) {
	t.Helper()
	for _, value := range values {
		if value == want {
			return
		}
	}
	t.Fatalf("%v does not contain %q", values, want)
}

func TestRecoverScriptRestoresPublishedTree(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	writeTestFile(t, filepath.Join(source, "grow.txt"), []byte("small\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "shrink.txt"), bytes.Repeat([]byte("S"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "tab\tname.txt"), []byte("tab\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "tab\t1.txt"), []byte("tab one\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "tab\t7.txt"), []byte("tab seven\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "del\x7fname.txt"), []byte("del\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "split\t1.bin"), bytes.Repeat([]byte("1"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "split\t7.bin"), bytes.Repeat([]byte("7"), 2500), 0o644)
	id := makeIdentity(t, base)

	first, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("first publish: %v", err)
	}
	requireContains(t, first.SplitFiles, "b.txt")
	requireContains(t, first.SplitFiles, "shrink.txt")
	requireContains(t, first.SplitFiles, "split\t1.bin")
	requireContains(t, first.SplitFiles, "split\t7.bin")

	// A later run changes one file, adds another, grows one file past the
	// split threshold and shrinks another below it. Recovery must apply
	// "later wins" for ordinary and split versions alike.
	writeTestFile(t, filepath.Join(source, "a.txt"), []byte("new a\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "b.txt"), bytes.Repeat([]byte("Q"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "grow.txt"), bytes.Repeat([]byte("G"), 2500), 0o644)
	writeTestFile(t, filepath.Join(source, "shrink.txt"), []byte("tiny\n"), 0o644)
	writeTestFile(t, filepath.Join(source, "new.txt"), []byte("new file\n"), 0o644)
	second, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if second.NothingNew {
		t.Fatal("second publish found nothing new")
	}
	requireContains(t, second.SplitFiles, "b.txt")
	requireContains(t, second.SplitFiles, "grow.txt")

	downloaded := filepath.Join(base, "downloaded")
	copyRecoveryTree(t, filepath.Join(work, IndexDirectory), filepath.Join(downloaded, "index"))
	copyRecoveryTree(t, filepath.Join(work, "datasets"), filepath.Join(downloaded, "datasets"))

	restored := filepath.Join(base, "restored")
	cmd := exec.Command(sh, recoverScriptPath,
		filepath.Join(downloaded, "index"),
		filepath.Join(downloaded, "datasets"),
		restored)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recover.sh: %v\n%s", err, output)
	}
	compareRecoveryTrees(t, source, filepath.Join(restored, "demo"))
	assertOnlyCollection(t, restored, "demo")

	// A stock BitTorrent client names a downloaded payload folder by the
	// torrent name, not by the dataset ID. Exercise that layout too.
	byName := filepath.Join(base, "by-name")
	copyRecoveryTree(t, filepath.Join(work, IndexDirectory), filepath.Join(byName, "index"))
	for _, added := range append(append([]DatasetResult(nil), first.Datasets...), second.Datasets...) {
		copyRecoveryTree(t,
			filepath.Join(work, "datasets", added.ID),
			filepath.Join(byName, "datasets", added.Name))
	}
	restoredByName := filepath.Join(base, "restored-by-name")
	nameCmd := exec.Command(sh, recoverScriptPath,
		filepath.Join(byName, "index"),
		filepath.Join(byName, "datasets"),
		restoredByName)
	nameOutput, err := nameCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recover.sh with torrent-name directories: %v\n%s", err, nameOutput)
	}
	compareRecoveryTrees(t, source, filepath.Join(restoredByName, "demo"))
	assertOnlyCollection(t, restoredByName, "demo")
}

func TestRecoverScriptUsesOnlyStockTools(t *testing.T) {
	script, err := os.ReadFile(recoverScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	// The entry format's magic marker is data, not a call to the binary.
	withoutMagic := strings.ReplaceAll(text, "trumpet-entry 1", "")
	if strings.Contains(strings.ToLower(withoutMagic), "trumpet") {
		t.Error("recover.sh names the trumpet binary; it must run without it")
	}
	// These are common tools outside the ticket's allowlist. The script may
	// use sh, grep, sed, awk, cat, mkdir, cp and sha256sum only.
	forbidden := []string{
		"rm", "mv", "find", "dirname", "basename", "cut", "sort", "xargs",
		"tr", "head", "tail", "wc", "ls", "cpio", "tar", "gzip", "python",
		"perl", "ruby", "node", "wget", "curl", "openssl", "dd", "install",
		"ln", "readlink", "realpath", "mktemp", "tee", "chmod", "chown",
		"stat", "diff", "cmp", "comm", "paste", "uniq", "tac", "nl", "od",
		"hexdump", "touch", "rmdir", "unlink", "env", "base64",
		"expr", "bc", "ssh", "scp", "rsync", "zip", "unzip", "bzip2", "xz",
	}
	for _, tool := range forbidden {
		pattern := regexp.MustCompile(`\b` + regexp.QuoteMeta(tool) + `\b`)
		if pattern.Match(script) {
			t.Errorf("recover.sh mentions %q, which is outside the stock-tool allowlist", tool)
		}
	}
}

func TestRecoverScriptRejectsWrongIndexFolder(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	// The payload is one level below the folder named here, so the script
	// must not mistake it for a valid but empty index.
	if err := os.MkdirAll(filepath.Join(base, "parent", "index", "segments"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "datasets"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath,
		filepath.Join(base, "parent"),
		filepath.Join(base, "datasets"),
		out)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("recover.sh accepted an index folder with no root.txt:\n%s", output)
	}
	if !strings.Contains(string(output), "root.txt") {
		t.Fatalf("recover.sh error does not name root.txt:\n%s", output)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("recover.sh created the output folder for a bad index: %v", statErr)
	}
}

func TestRecoverScriptRejectsEmptyOutput(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	cmd := exec.Command(sh, recoverScriptPath, base, base, "")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("recover.sh accepted an empty output folder:\n%s", output)
	}
	if !strings.Contains(string(output), "output folder is empty") {
		t.Fatalf("recover.sh error does not name the empty output folder:\n%s", output)
	}
}

func publishOnce(t *testing.T, base string) (string, string, Result) {
	t.Helper()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	result, err := Run(t.Context(), id.options(source, work))
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	return source, work, result
}

func TestRecoverScriptDetectsCorruptDataset(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	_, work, result := publishOnce(t, base)
	downloaded := filepath.Join(base, "downloaded")
	copyRecoveryTree(t, filepath.Join(work, IndexDirectory), filepath.Join(downloaded, "index"))
	copyRecoveryTree(t, filepath.Join(work, "datasets"), filepath.Join(downloaded, "datasets"))

	datasetDir := filepath.Join(downloaded, "datasets", result.Datasets[0].ID)
	victim := ""
	err := filepath.WalkDir(datasetDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if victim != "" || entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(datasetDir, path)
		if err != nil {
			return err
		}
		if strings.ContainsRune(filepath.ToSlash(rel), '/') {
			victim = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if victim == "" {
		t.Fatal("no stored file found to corrupt")
	}
	contents, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	contents[0] ^= 0xff
	if err := os.Remove(victim); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, contents, 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath,
		filepath.Join(downloaded, "index"),
		filepath.Join(downloaded, "datasets"),
		out)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("recover.sh accepted a corrupt dataset:\n%s", output)
	}
	if !strings.Contains(string(output), "FAILED") {
		t.Fatalf("recover.sh error does not report a checksum failure:\n%s", output)
	}
}

func TestRecoverScriptRefusesNonEmptyOutput(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	_, work, _ := publishOnce(t, base)
	downloaded := filepath.Join(base, "downloaded")
	copyRecoveryTree(t, filepath.Join(work, IndexDirectory), filepath.Join(downloaded, "index"))
	copyRecoveryTree(t, filepath.Join(work, "datasets"), filepath.Join(downloaded, "datasets"))

	out := filepath.Join(base, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(out, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, recoverScriptPath,
		filepath.Join(downloaded, "index"),
		filepath.Join(downloaded, "datasets"),
		out)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("recover.sh accepted a non-empty output folder:\n%s", output)
	}
	if !strings.Contains(string(output), "not empty") {
		t.Fatalf("recover.sh error does not name the non-empty output:\n%s", output)
	}
	contents, err := os.ReadFile(keep)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "keep me\n" {
		t.Fatalf("recover.sh changed an existing file: %q", contents)
	}
}

func TestRecoverScriptRunsWithOnlyAllowedToolsOnPath(t *testing.T) {
	tools := []string{"sh", "grep", "sed", "awk", "cat", "mkdir", "cp"}
	// Run with sha256sum where it exists, and with shasum alone where it does,
	// so the macOS fallback is exercised on any host that has shasum.
	var checksums []string
	for _, tool := range []string{"sha256sum", "shasum"} {
		if _, err := exec.LookPath(tool); err == nil {
			checksums = append(checksums, tool)
		}
	}
	if len(checksums) == 0 {
		t.Skip("neither sha256sum nor shasum is available")
	}

	base := t.TempDir()
	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	feed := testKey(t, 52)
	operator := testKey(t, 57)
	root := strings.Repeat("a", 52)
	id := strings.Repeat("77", 20)
	add, err := index.NewAdd(root, id, "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	retire, err := index.NewRetire(add.Hash(), id, operator)
	if err != nil {
		t.Fatal(err)
	}
	voidRetire, err := index.NewVoid(retire.Hash(), retire.Hash(), operator)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.WriteSegmentFile(filepath.Join(indexDir, "segments", "000001"), []index.Entry{add, retire, voidRetire}); err != nil {
		t.Fatal(err)
	}
	datasetsDir := filepath.Join(base, "datasets")
	writeRecoveryFiles(t, datasetsDir, id, map[string][]byte{"a.txt": []byte("contents\n")})

	for _, checksum := range checksums {
		t.Run(checksum, func(t *testing.T) {
			bin := t.TempDir()
			for _, tool := range append(append([]string(nil), tools...), checksum) {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Skipf("stock recovery tool %s is missing", tool)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Skipf("cannot build a restricted tool directory: %v", err)
				}
			}
			out := filepath.Join(t.TempDir(), "out")
			cmd := exec.Command(filepath.Join(bin, "sh"), recoverScriptPath, indexDir, datasetsDir, out)
			cmd.Env = []string{"PATH=" + bin, "LC_ALL=C"}
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("recover.sh needs a tool outside the allowlist: %v\n%s", err, output)
			}
			contents, err := os.ReadFile(filepath.Join(out, "demo", "a.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if string(contents) != "contents\n" {
				t.Fatalf("restored %q, want the published file", contents)
			}
		})
	}
}
