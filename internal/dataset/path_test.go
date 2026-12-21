package dataset

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidatePathAcceptsSafePaths(t *testing.T) {
	for _, path := range []string{
		"a.txt",
		"dir/file.txt",
		"dir/space name.txt",
		"-leading-dash",
		"unicodé/雪.txt",
		"line\nbreak.txt",
		".hidden",
		"dir/.hidden",
		"...",
	} {
		if err := ValidatePath(path); err != nil {
			t.Errorf("ValidatePath(%q): %v", path, err)
		}
	}
}

func TestValidatePathRefusesUnsafePaths(t *testing.T) {
	for _, path := range []string{
		"",
		"/absolute",
		"//server/share",
		`\absolute`,
		`C:\drive-absolute`,
		"C:/drive-absolute",
		"c:drive-relative",
		"a:b",
		"../parent",
		"a/../../parent",
		"a/../parent",
		"a/./current",
		".",
		"..",
		"a//b",
		"a/",
		`a\b`,
		"a\x00b",
	} {
		if err := ValidatePath(path); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("ValidatePath(%q) = %v, want ErrUnsafePath", path, err)
		}
	}
}

func TestSafeJoin(t *testing.T) {
	tests := []struct {
		destination string
		path        string
		want        string
	}{
		{"out", "a.txt", filepath.Join("out", "a.txt")},
		{"out", "dir/a.txt", filepath.Join("out", "dir", "a.txt")},
		{filepath.Join("out", "..", "dest"), "a.txt", filepath.Join("dest", "a.txt")},
	}
	for _, test := range tests {
		got, err := SafeJoin(test.destination, test.path)
		if err != nil {
			t.Errorf("SafeJoin(%q, %q): %v", test.destination, test.path, err)
			continue
		}
		if got != test.want {
			t.Errorf("SafeJoin(%q, %q) = %q, want %q", test.destination, test.path, got, test.want)
		}
	}
}

func TestSafeJoinRefusesUnsafePaths(t *testing.T) {
	for _, path := range []string{
		"",
		"/absolute",
		`C:\drive`,
		"../escape",
		"a/../../escape",
		`..\escape`,
		"a\x00b",
	} {
		if _, err := SafeJoin("dest", path); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("SafeJoin(%q) error = %v, want ErrUnsafePath", path, err)
		}
	}
	if _, err := SafeJoin("", "a.txt"); err == nil {
		t.Error("SafeJoin with empty destination succeeded")
	}
}

func TestSafeJoinStaysInsideDestination(t *testing.T) {
	paths := []string{
		"a.txt",
		"dir/file.txt",
		"../escape",
		"a/../../escape",
		"/absolute",
		`..\escape`,
		`C:\drive`,
		"a//b",
		"a/./b",
		"a/b/../c",
	}
	for _, path := range paths {
		joined, err := SafeJoin("dest", path)
		if err != nil {
			continue
		}
		assertInside(t, "dest", joined)
	}
}

func FuzzSafeJoin(f *testing.F) {
	seeds := [][2]string{
		{"dest", "a.txt"},
		{"dest", "dir/file.txt"},
		{"dest", "../escape"},
		{"dest", "a/../../escape"},
		{"dest", "/absolute"},
		{"dest", `..\escape`},
		{"dest", `C:\drive`},
		{"dest", "a//b"},
		{"dest", "a/./b"},
		{"dest", "a\x00b"},
		{"dest", ""},
		{"", "a.txt"},
		{"..", "a.txt"},
		{".", "a.txt"},
	}
	for _, seed := range seeds {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, destination, path string) {
		joined, err := SafeJoin(destination, path)
		if err != nil {
			return
		}
		if destination == "" {
			t.Fatal("empty destination accepted")
		}
		if ValidatePath(path) != nil {
			t.Fatalf("unsafe path %q accepted as %q", path, joined)
		}
		assertInside(t, destination, joined)
	})
}

func assertInside(t *testing.T, destination, joined string) {
	t.Helper()
	rel, err := filepath.Rel(filepath.Clean(destination), joined)
	if err != nil {
		t.Fatalf("filepath.Rel(%q, %q): %v", destination, joined, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		t.Fatalf("SafeJoin(%q) escaped to %q", destination, joined)
	}
}
