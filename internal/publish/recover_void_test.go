package publish

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/TheHRP/trumpet/internal/index"
)

// TestRecoverScriptHonoursVoid checks the stock-tool fold against an
// operator void. The void names the add by entry hash, so this also checks
// that the script's sha256sum and base32 path finds the same entry.
func TestRecoverScriptHonoursVoid(t *testing.T) {
	sh := requireStockRecoveryTools(t)
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)

	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	verified := verifyWorkIndex(t, work, result.Address)
	target := ""
	for _, entry := range verified.Log.Entries {
		if entry.Kind == index.KindAdd && entry.DatasetID == result.Datasets[0].ID {
			target = entry.Hash()
		}
	}
	if target == "" {
		t.Fatal("add entry for the first dataset not found")
	}

	head := toot39ExportTestHead(t, work, filepath.Join(base, "head.txt"))
	void, err := index.NewVoid(head.Head, target, id.operator)
	if err != nil {
		t.Fatalf("sign void: %v", err)
	}
	entryPath := filepath.Join(base, "void.entry")
	toot39WriteEntryFile(t, entryPath, void)
	if _, err := Append(AppendOptions{
		WorkDir:    work,
		EntryPaths: []string{entryPath},
		NoSeed:     true,
		Now:        testNow,
	}); err != nil {
		t.Fatalf("append void: %v", err)
	}

	downloaded := filepath.Join(base, "downloaded")
	copyRecoveryTree(t, filepath.Join(work, IndexDirectory), filepath.Join(downloaded, "index"))
	copyRecoveryTree(t, filepath.Join(work, "datasets"), filepath.Join(downloaded, "datasets"))
	restored := filepath.Join(base, "restored")
	cmd := exec.Command(sh, recoverScriptPath,
		filepath.Join(downloaded, "index"),
		filepath.Join(downloaded, "datasets"),
		restored)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("recover.sh: %v\n%s", err, output)
	}

	// The first dataset held only a.txt; voiding its add must leave a.txt
	// out. The other datasets, including the split file, stay.
	if _, err := os.Stat(filepath.Join(restored, "demo", "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("a.txt exists after its add was voided: %v", err)
	}
	for _, path := range []string{"b.txt", "c.txt", "d.txt", "e/f.txt"} {
		if _, err := os.Stat(filepath.Join(restored, "demo", path)); err != nil {
			t.Errorf("%s missing after void: %v", path, err)
		}
	}
}
