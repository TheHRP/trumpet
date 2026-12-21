package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	toot21RootPolicy = "Carry public-domain and openly licensed works only.\n"
	toot21Root       = "trumpet-root 1\n" +
		"trustee=fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka trustee=n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a trustee=6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa trustee=qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta trustee=btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq operator=3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q class=open policy=5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga\n"
	toot21RootAddress = "trumpet1-bxrk64jbz77hs0jvw7m61v2z442adrc503k8xd6rnbz7kbpqf5qn5p9gav0spj50x854smkfkvqzx3bva7jzmp0gxjz7cvrx53xcswr-tb5fxx8"
	toot21PolicyHash  = "5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga"
)

var toot21RootTrustees = []string{
	"fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka",
	"n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a",
	"6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa",
	"qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta",
	"btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq",
}

func toot21KeysRootArgs(out, policy string, trusteeCount int, includeFeedKey bool) []string {
	args := []string{"keys", "root"}
	trustees := append(append([]string(nil), toot21RootTrustees...), toot21RootTrustees[0])
	for _, trustee := range trustees[:trusteeCount] {
		args = append(args, "--trustee", trustee)
	}
	args = append(args,
		"--operator", "3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q",
		"--class", "open",
		"--policy", policy,
		"--out", out,
	)
	if includeFeedKey {
		args = append(args, "--feed-key", "klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq")
	}
	return args
}

func TestTOOT21KeysRoot(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.txt")
	if err := os.WriteFile(policy, []byte(toot21RootPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "root.txt")

	var stdout, stderr bytes.Buffer
	if code := run(toot21KeysRootArgs(out, policy, 5, true), &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("stdout has %d lines, want 3:\n%s", len(lines), stdout.String())
	}
	if lines[0] != toot21RootAddress {
		t.Fatalf("printed address = %q, want %q", lines[0], toot21RootAddress)
	}
	if lines[1] != "class: open" {
		t.Fatalf("class line = %q", lines[1])
	}
	if lines[2] != "policy: "+toot21PolicyHash {
		t.Fatalf("policy line = %q", lines[2])
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != toot21Root {
		t.Fatalf("root file:\n%s\nwant:\n%s", data, toot21Root)
	}
	root, err := keys.ParseRootStatement(data)
	if err != nil {
		t.Fatalf("ParseRootStatement: %v", err)
	}
	if !keys.VerifyRootStatementText(lines[0], data) {
		t.Fatal("the printed address does not verify the root file")
	}
	if root.Class != "open" {
		t.Fatalf("root class = %q, want open", root.Class)
	}

	// The same inputs produce byte-identical root files and addresses.
	secondOut := filepath.Join(dir, "root-second.txt")
	var secondStdout, secondStderr bytes.Buffer
	if code := run(toot21KeysRootArgs(secondOut, policy, 5, true), &secondStdout, &secondStderr); code != 0 {
		t.Fatalf("second run exit code = %d; stderr:\n%s", code, secondStderr.String())
	}
	secondData, err := os.ReadFile(secondOut)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(secondData, data) {
		t.Fatal("the same inputs produced different root files")
	}
	if secondStdout.String() != stdout.String() {
		t.Fatalf("the same inputs produced different output:\n%q\nvs\n%q", secondStdout.String(), stdout.String())
	}
}

func TestTOOT21KeysRootRefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.txt")
	if err := os.WriteFile(policy, []byte(toot21RootPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "root.txt")
	original := []byte("keep this file\n")
	if err := os.WriteFile(out, original, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run(toot21KeysRootArgs(out, policy, 5, true), &stdout, &stderr); code == 0 {
		t.Fatal("keys root overwrote an existing file")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want nothing for a refused write", stdout.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, original) {
		t.Fatalf("existing file changed to %q", data)
	}
}

func TestTOOT21KeysRootRequiresFeedKey(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.txt")
	if err := os.WriteFile(policy, []byte(toot21RootPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "root.txt")

	var stdout, stderr bytes.Buffer
	if code := run(toot21KeysRootArgs(out, policy, 5, false), &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "--feed-key is required") {
		t.Fatalf("stderr lacks --feed-key error:\n%s", stderr.String())
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("root file was created without a feed key: %v", err)
	}
}

func TestTOOT21KeysRootRejectsWrongTrusteeCount(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.txt")
	if err := os.WriteFile(policy, []byte(toot21RootPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, count := range []int{4, 6} {
		// Six uses a repeated key here, which is still a command-line count
		// failure before key validation.
		args := toot21KeysRootArgs(filepath.Join(dir, "root.txt"), policy, count, true)
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("trustee count %d: exit code = %d, want 2", count, code)
		}
		if !strings.Contains(stderr.String(), "exactly five") {
			t.Errorf("trustee count %d: stderr lacks count error:\n%s", count, stderr.String())
		}
	}
}
