package dataset

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestGNUSHA256SumChecksWrittenManifest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test file names use Unix-only characters")
	}
	tool := requireGNUSHA256Sum(t)
	dir := t.TempDir()
	names := []string{
		"plain.txt",
		"dir/with space.txt",
		"-leading-dash",
		"unicodé/雪.txt",
		"line\nbreak.txt",
		`back\slash.txt`,
	}

	entries := make([]Entry, 0, len(names))
	for _, name := range names {
		data := []byte("contents of " + name)
		writeTestFile(t, dir, name, data)
		sum := sha256.Sum256(data)
		entries = append(entries, Entry{Hash: fmt.Sprintf("%x", sum), Path: name})
	}

	manifest, err := os.Create(filepath.Join(dir, "manifest"))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteManifest(manifest, entries); err != nil {
		manifest.Close()
		t.Fatalf("WriteManifest: %v", err)
	}
	if err := manifest.Close(); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(tool, "-c", "manifest")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s -c manifest: %v\n%s", tool, err, output)
	}
}

func TestGNUSHA256SumManifestIsRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test file names use Unix-only characters")
	}
	tool := requireGNUSHA256Sum(t)

	safeNames := []string{
		"plain.txt",
		"dir/with space.txt",
		"-leading-dash",
		"unicodé/雪.txt",
		"line\nbreak.txt",
	}
	allNames := append(append([]string(nil), safeNames...), `back\slash.txt`)

	for _, test := range []struct {
		name     string
		names    []string
		validate bool
	}{
		{name: "safe paths", names: safeNames, validate: true},
		{name: "GNU escaping", names: allNames, validate: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			want := make(map[string]string, len(test.names))
			for _, name := range test.names {
				data := []byte("from sha256sum: " + name)
				writeTestFile(t, dir, name, data)
				sum := sha256.Sum256(data)
				want[name] = fmt.Sprintf("%x", sum)
			}

			args := append([]string{"--"}, test.names...)
			cmd := exec.Command(tool, args...)
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", tool, err, output)
			}

			got, err := readEntries(bytes.NewReader(output), "manifest", test.validate)
			if err != nil {
				t.Fatalf("readEntries: %v\nmanifest:\n%s", err, output)
			}
			if len(got) != len(want) {
				t.Fatalf("got %d entries, want %d", len(got), len(want))
			}
			for _, entry := range got {
				if want[entry.Path] != entry.Hash {
					t.Errorf("path %q: got hash %s, want %s", entry.Path, entry.Hash, want[entry.Path])
				}
				delete(want, entry.Path)
			}
			if len(want) != 0 {
				t.Errorf("missing paths: %v", want)
			}
		})
	}
}

func requireGNUSHA256Sum(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"sha256sum", "gsha256sum"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		output, err := exec.Command(path, "--version").CombinedOutput()
		if err == nil && bytes.Contains(output, []byte("GNU coreutils")) {
			return path
		}
	}
	t.Skip("GNU sha256sum not found; skipping compatibility test")
	return ""
}

func writeTestFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
