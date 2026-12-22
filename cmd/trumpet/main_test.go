package main

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

func TestRunPrintsUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"follow"}, &stdout, &stderr); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	for _, want := range []string{"usage: trumpet", `"follow" is not implemented yet`} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
}

func TestKeysUsage(t *testing.T) {
	for _, args := range [][]string{{"keys"}, {"keys", "unknown"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("run(%q) exit code = %d, want 2", args, code)
		}
		if !strings.Contains(stderr.String(), "usage: trumpet keys") {
			t.Errorf("run(%q) stderr lacks keys usage:\n%s", args, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("run(%q) wrote to stdout: %q", args, stdout.String())
		}
	}
}

func TestKeysNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"keys", "new", "--out", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	publicText := strings.TrimSpace(stdout.String())
	public, err := keys.ParsePublicKey(publicText)
	if err != nil {
		t.Fatalf("printed public key %q does not parse: %v", publicText, err)
	}
	loaded, err := keys.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !bytes.Equal(public, loaded.PublicKey()) {
		t.Fatal("printed public key does not match the private key file")
	}
	if strings.Contains(stdout.String(), "seed=") {
		t.Fatalf("stdout contains private key material: %q", stdout.String())
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("file mode = %04o, want 0600", got)
		}
	}
}

func TestKeysNewRequiresOut(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"keys", "new"}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "--out is required") {
		t.Fatalf("stderr lacks --out error:\n%s", stderr.String())
	}
}

func TestKeysNewRefusesToOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	original := []byte("keep this file\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"keys", "new", "--out", path}, &stdout, &stderr); code == 0 {
		t.Fatal("keys new overwrote an existing file")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want no public key for a refused write", stdout.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, original) {
		t.Fatalf("existing file changed to %q", data)
	}
}

// TestKeysPackageDoesNotImportSwarm guards the offline promise: the keys
// package must not carry the BitTorrent/DHT stack. The one binary also
// contains publish and retrieve now, so the check is on the keys package
// itself rather than on the whole command.
func TestKeysPackageDoesNotImportSwarm(t *testing.T) {
	command := exec.Command("go", "list", "-deps", "github.com/TheHRP/trumpet/internal/keys")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v\n%s", err, output)
	}
	for _, imported := range strings.Split(string(output), "\n") {
		imported = strings.TrimSpace(imported)
		if imported == "github.com/TheHRP/trumpet/internal/swarm" ||
			strings.HasPrefix(imported, "github.com/TheHRP/trumpet/internal/swarm/") {
			t.Fatalf("internal/keys imports %s; the keys command must not touch the swarm", imported)
		}
	}
}

// TestKeysFilesDoNotImportPublishOrSwarm guards the offline promise at the
// command-source level: the keys command's own source must not reach the
// publish pipeline or the BitTorrent/DHT stack. The binary as a whole now
// carries them because publish and retrieve build torrents, but no keys
// path calls them.
func TestKeysFilesDoNotImportPublishOrSwarm(t *testing.T) {
	files, err := filepath.Glob("keys*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imported := range parsed.Imports {
			name, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if name == "github.com/TheHRP/trumpet/internal/publish" ||
				name == "github.com/TheHRP/trumpet/internal/swarm" ||
				strings.HasPrefix(name, "github.com/TheHRP/trumpet/internal/swarm/") {
				t.Fatalf("%s imports %s; the keys command must not touch publish or the swarm", path, name)
			}
		}
	}
}
