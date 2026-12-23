package publish

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/index"
)

type recoveryFixtureDataset struct {
	id         string
	name       string
	collection string
	path       string
	contents   []byte
}

func writeRecoveryFixtureDataset(t *testing.T, root string, dataset recoveryFixtureDataset) int64 {
	t.Helper()
	dir := filepath.Join(root, dataset.id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(dataset.contents)
	hash := fmt.Sprintf("%x", sum)
	manifest := fmt.Sprintf("%s  %s\n", hash, dataset.path)
	if err := os.WriteFile(filepath.Join(dir, "manifest"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(dir, hash[:2], hash)
	if err := os.MkdirAll(filepath.Dir(stored), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, dataset.contents, 0o644); err != nil {
		t.Fatal(err)
	}
	return int64(len(manifest) + len(dataset.contents))
}

func runSyntheticRecoverySegments(t *testing.T, segments map[string][]index.Entry, datasets []recoveryFixtureDataset) (string, []byte, error) {
	t.Helper()
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, entries := range segments {
		if err := index.WriteSegmentFile(filepath.Join(indexDir, "segments", name), entries); err != nil {
			t.Fatalf("write segment %s: %v", name, err)
		}
	}
	datasetsDir := filepath.Join(base, "datasets")
	if err := os.MkdirAll(datasetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dataset := range datasets {
		writeRecoveryFixtureDataset(t, datasetsDir, dataset)
	}
	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath, indexDir, datasetsDir, out)
	output, err := cmd.CombinedOutput()
	return out, output, err
}

func runSyntheticRecoveryResult(t *testing.T, entries []index.Entry, datasets []recoveryFixtureDataset) (string, []byte, error) {
	t.Helper()
	return runSyntheticRecoverySegments(t, map[string][]index.Entry{"000001": entries}, datasets)
}

func writeRecoveryFiles(t *testing.T, root, id string, files map[string][]byte) {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var manifest strings.Builder
	for path, contents := range files {
		sum := sha256.Sum256(contents)
		hash := fmt.Sprintf("%x", sum)
		fmt.Fprintf(&manifest, "%s  %s\n", hash, path)
		stored := filepath.Join(dir, hash[:2], hash)
		if err := os.MkdirAll(filepath.Dir(stored), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stored, contents, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest"), []byte(manifest.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runSyntheticRecovery(t *testing.T, entries []index.Entry, datasets []recoveryFixtureDataset) string {
	t.Helper()
	out, output, err := runSyntheticRecoveryResult(t, entries, datasets)
	if err != nil {
		t.Fatalf("recover.sh: %v\n%s", err, output)
	}
	return out
}

func TestRecoverScriptRefusesAddAfterDelete(t *testing.T) {
	feed := testKey(t, 31)
	operator := testKey(t, 32)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("11", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("old version\n"),
	}
	y := recoveryFixtureDataset{
		id:         strings.Repeat("22", 20),
		name:       "demo-000002",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("new version\n"),
	}

	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	addY, err := index.NewAdd(addX.Hash(), y.id, y.name, 1, y.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	deleteX, err := index.NewDelete(addY.Hash(), x.id, operator)
	if err != nil {
		t.Fatal(err)
	}
	reAddX, err := index.NewAdd(deleteX.Hash(), x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	voidDelete, err := index.NewVoid(reAddX.Hash(), deleteX.Hash(), operator)
	if err != nil {
		t.Fatal(err)
	}

	out, output, err := runSyntheticRecoveryResult(t,
		[]index.Entry{addX, addY, deleteX, reAddX, voidDelete},
		[]recoveryFixtureDataset{x, y})
	if err == nil {
		t.Fatalf("recover.sh restored an add after a delete:\n%s", output)
	}
	if !strings.Contains(string(output), "emergency erase") {
		t.Fatalf("recover.sh error does not explain the emergency-erase risk:\n%s", output)
	}
	if _, statErr := os.Stat(filepath.Join(out, "demo", "same.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("recover.sh wrote a file from an add after a delete: %v", statErr)
	}
}

func TestRecoverScriptVoidOfCurrentDeleteRestoresAdd(t *testing.T) {
	feed := testKey(t, 33)
	operator := testKey(t, 34)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("33", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("restored after delete void\n"),
	}

	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	deleteX, err := index.NewDelete(addX.Hash(), x.id, operator)
	if err != nil {
		t.Fatal(err)
	}
	voidDelete, err := index.NewVoid(deleteX.Hash(), deleteX.Hash(), operator)
	if err != nil {
		t.Fatal(err)
	}

	out := runSyntheticRecovery(t,
		[]index.Entry{addX, deleteX, voidDelete},
		[]recoveryFixtureDataset{x})
	got, err := os.ReadFile(filepath.Join(out, "demo", "same.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "restored after delete void\n" {
		t.Fatalf("restored %q, want the add restored by the delete void", got)
	}
}

func TestRecoverScriptVoidOfRetireRestoresAdd(t *testing.T) {
	feed := testKey(t, 35)
	operator := testKey(t, 36)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("44", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("listed again\n"),
	}

	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	retireX, err := index.NewRetire(addX.Hash(), x.id, operator)
	if err != nil {
		t.Fatal(err)
	}
	voidRetire, err := index.NewVoid(retireX.Hash(), retireX.Hash(), operator)
	if err != nil {
		t.Fatal(err)
	}

	out := runSyntheticRecovery(t,
		[]index.Entry{addX, retireX, voidRetire},
		[]recoveryFixtureDataset{x})
	got, err := os.ReadFile(filepath.Join(out, "demo", "same.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "listed again\n" {
		t.Fatalf("restored %q, want the add restored by the retire void", got)
	}
}

func TestRecoverScriptVoidedAddIsVoidedWhenRevealed(t *testing.T) {
	feed := testKey(t, 37)
	operator := testKey(t, 38)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("55", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("must not be restored\n"),
	}

	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	deleteX, err := index.NewDelete(addX.Hash(), x.id, operator)
	if err != nil {
		t.Fatal(err)
	}
	voidAdd, err := index.NewVoid(deleteX.Hash(), addX.Hash(), operator)
	if err != nil {
		t.Fatal(err)
	}
	voidDelete, err := index.NewVoid(voidAdd.Hash(), deleteX.Hash(), operator)
	if err != nil {
		t.Fatal(err)
	}

	out := runSyntheticRecovery(t,
		[]index.Entry{addX, deleteX, voidAdd, voidDelete},
		[]recoveryFixtureDataset{x})
	if _, err := os.Stat(filepath.Join(out, "demo", "same.txt")); !os.IsNotExist(err) {
		t.Fatalf("file exists after a voided add was revealed: %v", err)
	}
}

func TestRecoverScriptRefusesTraversalPaths(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	feed := testKey(t, 39)
	root := strings.Repeat("a", 52)
	id := strings.Repeat("66", 20)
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
	contents := []byte("unsafe\n")
	sum := sha256.Sum256(contents)
	hash := fmt.Sprintf("%x", sum)
	manifest := fmt.Sprintf("%s  ../../escape\n", hash)
	if err := os.WriteFile(filepath.Join(dir, "manifest"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(dir, hash[:2], hash)
	if err := os.MkdirAll(filepath.Dir(stored), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, contents, 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath, indexDir, datasetsDir, out)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("recover.sh accepted a manifest path with ..:\n%s", output)
	}
	if !strings.Contains(string(output), "unsafe path") {
		t.Fatalf("recover.sh error does not name the unsafe path:\n%s", output)
	}
	if _, statErr := os.Stat(filepath.Join(base, "escape")); !os.IsNotExist(statErr) {
		t.Fatalf("recover.sh wrote outside the output folder: %v", statErr)
	}
}

func TestRecoverScriptAddThenDeleteRestoresNothing(t *testing.T) {
	feed := testKey(t, 40)
	operator := testKey(t, 41)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("77", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("deleted\n"),
	}
	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	deleteX, err := index.NewDelete(addX.Hash(), x.id, operator)
	if err != nil {
		t.Fatal(err)
	}

	out := runSyntheticRecovery(t, []index.Entry{addX, deleteX}, []recoveryFixtureDataset{x})
	if _, err := os.Stat(filepath.Join(out, "demo", "same.txt")); !os.IsNotExist(err) {
		t.Fatalf("a deleted dataset was restored: %v", err)
	}
}

func TestRecoverScriptAddThenRetireRestoresNothing(t *testing.T) {
	feed := testKey(t, 42)
	operator := testKey(t, 43)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("88", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("retired\n"),
	}
	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	retireX, err := index.NewRetire(addX.Hash(), x.id, operator)
	if err != nil {
		t.Fatal(err)
	}

	out := runSyntheticRecovery(t, []index.Entry{addX, retireX}, []recoveryFixtureDataset{x})
	if _, err := os.Stat(filepath.Join(out, "demo", "same.txt")); !os.IsNotExist(err) {
		t.Fatalf("a retired dataset was restored: %v", err)
	}
}

func TestRecoverScriptMissingDatasetFails(t *testing.T) {
	feed := testKey(t, 44)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("99", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "x.txt",
		contents:   []byte("x\n"),
	}
	y := recoveryFixtureDataset{
		id:         strings.Repeat("aa", 20),
		name:       "demo-000002",
		collection: "demo",
		path:       "y.txt",
		contents:   []byte("y\n"),
	}
	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	addY, err := index.NewAdd(addX.Hash(), y.id, y.name, 1, y.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}

	out, output, err := runSyntheticRecoveryResult(t, []index.Entry{addX, addY}, []recoveryFixtureDataset{x})
	if err == nil {
		t.Fatalf("recover.sh succeeded with a missing dataset:\n%s", output)
	}
	if !strings.Contains(string(output), y.id) {
		t.Fatalf("recover.sh error does not name missing dataset %s:\n%s", y.id, output)
	}
	if _, statErr := os.Stat(filepath.Join(out, "demo", "x.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("recover.sh wrote a partial tree after a missing dataset: %v", statErr)
	}
}

func TestRecoverScriptIgnoresNonSegmentFiles(t *testing.T) {
	feed := testKey(t, 45)
	operator := testKey(t, 46)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("bb", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("listed\n"),
	}
	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	deleteX, err := index.NewDelete(addX.Hash(), x.id, operator)
	if err != nil {
		t.Fatal(err)
	}

	out, output, err := runSyntheticRecoverySegments(t,
		map[string][]index.Entry{
			"000001":     {addX},
			"000001.bak": {deleteX},
		},
		[]recoveryFixtureDataset{x})
	if err != nil {
		t.Fatalf("recover.sh: %v\n%s", err, output)
	}
	got, err := os.ReadFile(filepath.Join(out, "demo", "same.txt"))
	if err != nil {
		t.Fatalf("listed dataset was hidden by an ignored segment file: %v", err)
	}
	if string(got) != "listed\n" {
		t.Fatalf("restored %q, want the listed dataset", got)
	}
}

func TestRecoverScriptRefusesCaseCollision(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()

	probe := filepath.Join(base, "probe")
	if err := os.MkdirAll(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probe, "CaseProbe"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, probeErr := os.Stat(filepath.Join(probe, "caseprobe"))
	caseInsensitive := probeErr == nil

	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	feed := testKey(t, 47)
	root := strings.Repeat("a", 52)
	id := strings.Repeat("cc", 20)
	add, err := index.NewAdd(root, id, "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.WriteSegmentFile(filepath.Join(indexDir, "segments", "000001"), []index.Entry{add}); err != nil {
		t.Fatal(err)
	}
	datasetsDir := filepath.Join(base, "datasets")
	writeRecoveryFiles(t, datasetsDir, id, map[string][]byte{
		"README": []byte("same\n"),
		"Readme": []byte("same\n"),
	})

	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath, indexDir, datasetsDir, out)
	output, err := cmd.CombinedOutput()
	if caseInsensitive {
		if err == nil {
			t.Fatalf("recover.sh overwrote a case-colliding path:\n%s", output)
		}
		if !strings.Contains(string(output), "collision") {
			t.Fatalf("recover.sh error does not name the collision:\n%s", output)
		}
		return
	}
	if err != nil {
		t.Fatalf("recover.sh on a case-sensitive filesystem: %v\n%s", err, output)
	}
	for _, name := range []string{"README", "Readme"} {
		if _, err := os.Stat(filepath.Join(out, "demo", name)); err != nil {
			t.Fatalf("%s missing on a case-sensitive filesystem: %v", name, err)
		}
	}
}

func runRawManifestRecovery(t *testing.T, manifest []byte) (string, []byte, error) {
	t.Helper()
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	feed := testKey(t, 48)
	root := strings.Repeat("a", 52)
	id := strings.Repeat("dd", 20)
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
	hash := string(manifest[:64])
	stored := filepath.Join(dir, hash[:2], hash)
	if err := os.MkdirAll(filepath.Dir(stored), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, []byte("contents\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath, indexDir, datasetsDir, out)
	output, err := cmd.CombinedOutput()
	return out, output, err
}

func TestRecoverScriptRefusesNULPath(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	contents := []byte("contents\n")
	sum := sha256.Sum256(contents)
	hash := fmt.Sprintf("%x", sum)
	var manifest strings.Builder
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&manifest, "%s  filler-%02d.txt\n", hash, i)
	}
	manifest.WriteString(hash + "  late")
	manifest.WriteByte(0)
	manifest.WriteString(".txt\n")
	indexDir, datasetsDir := writeDocTestFixture(t, base, []byte(manifest.String()), map[string][]byte{hash: contents})

	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath, indexDir, datasetsDir, out)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("recover.sh accepted a NUL path after valid lines:\n%s", output)
	}
	if !strings.Contains(string(output), "NUL") {
		t.Fatalf("recover.sh error does not name the NUL byte:\n%s", output)
	}
	if _, statErr := os.Stat(filepath.Join(out, "demo")); !os.IsNotExist(statErr) {
		t.Fatalf("recover.sh wrote output for a NUL path: %v", statErr)
	}
}

func TestRecoverScriptRejectsTrailingSlashPath(t *testing.T) {
	manifest := []byte(strings.Repeat("ab", 32) + "  bad/\n")
	out, output, err := runRawManifestRecovery(t, manifest)
	if err == nil {
		t.Fatalf("recover.sh accepted a trailing-slash path:\n%s", output)
	}
	if !strings.Contains(string(output), "unsafe path") {
		t.Fatalf("recover.sh error does not name the unsafe path:\n%s", output)
	}
	if _, statErr := os.Stat(filepath.Join(out, "demo")); !os.IsNotExist(statErr) {
		t.Fatalf("recover.sh wrote output for a trailing-slash path: %v", statErr)
	}
}

func TestRecoverScriptRejectsSegmentsFile(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "segments"), []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	datasetsDir := filepath.Join(base, "datasets")
	if err := os.MkdirAll(datasetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath, indexDir, datasetsDir, out)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("recover.sh accepted a segments file:\n%s", output)
	}
	if !strings.Contains(string(output), "not a directory") {
		t.Fatalf("recover.sh error does not name the segments problem:\n%s", output)
	}
}

func runMultiFileRecovery(t *testing.T, files map[string][]byte) (string, []byte, error, string) {
	t.Helper()
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	feed := testKey(t, 49)
	root := strings.Repeat("a", 52)
	id := strings.Repeat("ee", 20)
	add, err := index.NewAdd(root, id, "demo-000001", 1, "demo", 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.WriteSegmentFile(filepath.Join(indexDir, "segments", "000001"), []index.Entry{add}); err != nil {
		t.Fatal(err)
	}
	datasetsDir := filepath.Join(base, "datasets")
	writeRecoveryFiles(t, datasetsDir, id, files)
	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath, indexDir, datasetsDir, out)
	output, err := cmd.CombinedOutput()
	return out, output, err, base
}

func testCaseInsensitive(t *testing.T, base string) bool {
	t.Helper()
	probe := filepath.Join(base, "probe")
	if err := os.MkdirAll(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probe, "CaseProbe"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(probe, "caseprobe"))
	return err == nil
}

func TestRecoverScriptRefusesDirectoryCaseCollision(t *testing.T) {
	files := map[string][]byte{
		"Dir/a.txt": []byte("a\n"),
		"dir/b.txt": []byte("b\n"),
	}
	out, output, err, base := runMultiFileRecovery(t, files)
	if testCaseInsensitive(t, base) {
		if err == nil {
			t.Fatalf("recover.sh merged case-colliding directories:\n%s", output)
		}
		if !strings.Contains(string(output), "collision") {
			t.Fatalf("recover.sh error does not name the directory collision:\n%s", output)
		}
		return
	}
	if err != nil {
		t.Fatalf("recover.sh on a case-sensitive filesystem: %v\n%s", err, output)
	}
	for _, path := range []string{"Dir/a.txt", "dir/b.txt"} {
		if _, err := os.Stat(filepath.Join(out, "demo", path)); err != nil {
			t.Fatalf("%s missing on a case-sensitive filesystem: %v", path, err)
		}
	}
}

func TestRecoverScriptReAddAfterRetire(t *testing.T) {
	feed := testKey(t, 50)
	operator := testKey(t, 51)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("ff", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("listed again\n"),
	}
	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	retireX, err := index.NewRetire(addX.Hash(), x.id, operator)
	if err != nil {
		t.Fatal(err)
	}
	reAddX, err := index.NewAdd(retireX.Hash(), x.id, x.name, 1, x.collection, 2, feed)
	if err != nil {
		t.Fatal(err)
	}

	out := runSyntheticRecovery(t,
		[]index.Entry{addX, retireX, reAddX},
		[]recoveryFixtureDataset{x})
	got, err := os.ReadFile(filepath.Join(out, "demo", "same.txt"))
	if err != nil {
		t.Fatalf("re-added dataset was not restored: %v", err)
	}
	if string(got) != "listed again\n" {
		t.Fatalf("restored %q, want the re-added dataset", got)
	}
}

func runRawSegmentRecovery(t *testing.T, segments map[string][]byte, datasets []recoveryFixtureDataset) (string, []byte, error) {
	t.Helper()
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	indexDir := filepath.Join(base, "index")
	if err := os.MkdirAll(filepath.Join(indexDir, "segments"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "root.txt"), []byte("test root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, data := range segments {
		if err := os.WriteFile(filepath.Join(indexDir, "segments", name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	datasetsDir := filepath.Join(base, "datasets")
	if err := os.MkdirAll(datasetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dataset := range datasets {
		writeRecoveryFiles(t, datasetsDir, dataset.id, map[string][]byte{dataset.path: dataset.contents})
	}
	out := filepath.Join(base, "out")
	cmd := exec.Command(sh, recoverScriptPath, indexDir, datasetsDir, out)
	output, err := cmd.CombinedOutput()
	return out, output, err
}

func TestRecoverScriptIgnoresInvalidEntries(t *testing.T) {
	root := strings.Repeat("a", 52)
	ids := make([]string, 19)
	for i := range ids {
		ids[i] = fmt.Sprintf("%040x", i+1)
	}
	datasets := make([]recoveryFixtureDataset, 0, len(ids))
	valid := make([]index.Entry, 0, 6)
	for i := 0; i < 6; i++ {
		dataset := recoveryFixtureDataset{
			id:         ids[i],
			name:       fmt.Sprintf("demo-%06d", i+1),
			collection: "demo",
			path:       fmt.Sprintf("f%d.txt", i+1),
			contents:   []byte(fmt.Sprintf("file %d\n", i+1)),
		}
		entry, err := index.NewAdd(root, dataset.id, dataset.name, 1, dataset.collection, 1, testKey(t, byte(60+i)))
		if err != nil {
			t.Fatal(err)
		}
		valid = append(valid, entry)
		datasets = append(datasets, dataset)
	}
	// A valid entry may carry an unknown field after the known prefix.
	datasets = append(datasets, recoveryFixtureDataset{
		id:         ids[6],
		name:       "demo-000007",
		collection: "demo",
		path:       "f7.txt",
		contents:   []byte("file 7\n"),
	})
	validUnknown := "trumpet-segment 1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=add dataset=" + ids[6] +
		" name=demo-000007 size=1 collection=demo weight=1 future=\\000\n"
	validSegment, err := index.EncodeSegment(valid)
	if err != nil {
		t.Fatal(err)
	}

	// Each malformed entry has otherwise valid fields and its own dataset,
	// so accepting it would put a file in the evil collection.
	for i := 7; i < 17; i++ {
		datasets = append(datasets, recoveryFixtureDataset{
			id:         ids[i],
			name:       fmt.Sprintf("evil-%06d", i-6),
			collection: "evil",
			path:       fmt.Sprintf("evil%d.txt", i-6),
			contents:   []byte("invalid\n"),
		})
	}
	datasets = append(datasets,
		recoveryFixtureDataset{
			id:         ids[17],
			name:       "demo-000018",
			collection: "demo",
			path:       "boundary.txt",
			contents:   []byte("boundary\n"),
		},
		recoveryFixtureDataset{
			id:         ids[18],
			name:       "evil-000019",
			collection: "evil",
			path:       "boundary.txt",
			contents:   []byte("invalid\n"),
		})
	boundaryBase := "previous=" + root + " kind=add dataset=" + ids[17] + " name=demo-000018 size=1 collection=demo weight=1"
	boundaryPad := 4095 - len(boundaryBase) - len(" future=")
	boundaryValid := "trumpet-segment 1\n" +
		"trumpet-entry 1\n" +
		boundaryBase + " future=" + strings.Repeat("x", boundaryPad) + "\n"
	boundaryInvalidBase := "previous=" + root + " kind=add dataset=" + ids[18] + " name=evil-000019 size=1 collection=evil weight=1"
	boundaryInvalidPad := 4096 - len(boundaryInvalidBase) - len(" future=")
	boundaryInvalid := "trumpet-segment 1\n" +
		"trumpet-entry 1\n" +
		boundaryInvalidBase + " future=" + strings.Repeat("x", boundaryInvalidPad) + "\n"
	invalid := "trumpet-segment 1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=add dataset=" + ids[7] + " name=evil-000000 size=1 collection=evil weight=1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " dataset=" + ids[8] + " kind=add name=evil-000002 size=1 collection=evil weight=1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=add kind=add dataset=" + ids[9] + " name=evil-000003 size=1 collection=evil weight=1\n" +
		"trumpet-entry 2\n" +
		"previous=" + root + " kind=add dataset=" + ids[10] + " name=evil-000004 size=1 collection=evil weight=1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=add future=x dataset=" + ids[11] + " name=evil-000005 size=1 collection=evil weight=1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + "  kind=add dataset=" + ids[12] + " name=evil-000006 size=1 collection=evil weight=1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=add dataset=" + ids[13] + " dataset=" + ids[13] + " name=evil-000007 size=1 collection=evil weight=1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=add dataset=" + ids[14] + " name=evil-000008 size=1 collection=evil weight=1 Future=x\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=add dataset=" + ids[15] + " name=evil-000009 size=1 collection=evil weight=1 future=\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=add dataset=" + ids[0] + " name=demo-000001 size=1 collection=demo weight=1\n" +
		"previous=" + root + " kind=add dataset=" + ids[16] + " name=evil-000010 size=1 collection=evil weight=1\n"

	segments := map[string][]byte{
		"000001": []byte(invalid),
		"000002": validSegment,
		"000003": []byte(validUnknown),
		"000004": []byte(boundaryValid),
		"000005": []byte(boundaryInvalid),
	}
	assertResult := func(out string, output []byte, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("recover.sh rejected valid entries or accepted invalid ones: %v\n%s", err, output)
		}
		entries, err := os.ReadDir(out)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "demo" {
			t.Fatalf("output contains more than the demo collection: %v", entries)
		}
		want := []string{"boundary.txt", "f1.txt", "f2.txt", "f3.txt", "f4.txt", "f5.txt", "f6.txt", "f7.txt"}
		entries, err = os.ReadDir(filepath.Join(out, "demo"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != len(want) {
			t.Fatalf("restored demo files = %v, want %v", entries, want)
		}
		for i, entry := range entries {
			if entry.Name() != want[i] {
				t.Fatalf("restored demo files = %v, want %v", entries, want)
			}
		}
	}

	out, output, err := runRawSegmentRecovery(t, segments, datasets)
	assertResult(out, output, err)

	// The same malformed segment must be rejected when a void makes the
	// script use the hashing entry reader.
	segments["000006"] = []byte("trumpet-segment 1\n" +
		"trumpet-entry 1\n" +
		"previous=" + root + " kind=void entry=" + strings.Repeat("a", 52) + "\n")
	out, output, err = runRawSegmentRecovery(t, segments, datasets)
	assertResult(out, output, err)
}

func TestRecoverScriptRejectsDuplicateManifestPath(t *testing.T) {
	manifest := []byte(strings.Repeat("11", 32) + "  same.txt\n" +
		strings.Repeat("22", 32) + "  same.txt\n")
	out, output, err := runRawManifestRecovery(t, manifest)
	if err == nil {
		t.Fatalf("recover.sh accepted a duplicate manifest path:\n%s", output)
	}
	if !strings.Contains(string(output), "duplicate manifest path") {
		t.Fatalf("recover.sh error does not name the duplicate path:\n%s", output)
	}
	if _, statErr := os.Stat(filepath.Join(out, "demo")); !os.IsNotExist(statErr) {
		t.Fatalf("recover.sh wrote output for a duplicate manifest path: %v", statErr)
	}
}

func TestRecoverScriptIgnoresAddWhileListed(t *testing.T) {
	feed := testKey(t, 53)
	root := strings.Repeat("a", 52)
	x := recoveryFixtureDataset{
		id:         strings.Repeat("12", 20),
		name:       "demo-000001",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("first add\n"),
	}
	y := recoveryFixtureDataset{
		id:         strings.Repeat("13", 20),
		name:       "demo-000002",
		collection: "demo",
		path:       "same.txt",
		contents:   []byte("second add\n"),
	}
	addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	addY, err := index.NewAdd(addX.Hash(), y.id, y.name, 1, y.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}
	addXAgain, err := index.NewAdd(addY.Hash(), x.id, x.name, 1, x.collection, 1, feed)
	if err != nil {
		t.Fatal(err)
	}

	out := runSyntheticRecovery(t,
		[]index.Entry{addX, addY, addXAgain},
		[]recoveryFixtureDataset{x, y})
	got, err := os.ReadFile(filepath.Join(out, "demo", "same.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second add\n" {
		t.Fatalf("restored %q, want the later dataset; the duplicate add must be ignored", got)
	}
}

func TestRecoverScriptRejectsReAddWithChangedMetadata(t *testing.T) {
	feed := testKey(t, 54)
	operator := testKey(t, 55)
	root := strings.Repeat("a", 52)
	cases := []struct {
		name       string
		torrent    string
		size       int64
		collection string
	}{
		{name: "name", torrent: "demo-000002", size: 1, collection: "demo"},
		{name: "size", torrent: "demo-000001", size: 2, collection: "demo"},
		{name: "collection", torrent: "other-000001", size: 1, collection: "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := recoveryFixtureDataset{
				id:         strings.Repeat("14", 20),
				name:       "demo-000001",
				collection: "demo",
				path:       "same.txt",
				contents:   []byte("must not be restored\n"),
			}
			addX, err := index.NewAdd(root, x.id, x.name, 1, x.collection, 1, feed)
			if err != nil {
				t.Fatal(err)
			}
			retireX, err := index.NewRetire(addX.Hash(), x.id, operator)
			if err != nil {
				t.Fatal(err)
			}
			reAddX, err := index.NewAdd(retireX.Hash(), x.id, tc.torrent, tc.size, tc.collection, 1, feed)
			if err != nil {
				t.Fatal(err)
			}

			out := runSyntheticRecovery(t,
				[]index.Entry{addX, retireX, reAddX},
				[]recoveryFixtureDataset{x})
			entries, err := os.ReadDir(out)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("a re-add with changed %s was restored: %v", tc.name, entries)
			}
		})
	}
}
