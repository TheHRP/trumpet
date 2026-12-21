package dataset

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func testHash(n int) string {
	return fmt.Sprintf("%064x", n)
}

func TestManifestRoundTrip(t *testing.T) {
	input := []Entry{
		{Hash: testHash(5), Path: "unicodé/雪.txt"},
		{Hash: testHash(2), Path: "dir/space name.txt"},
		{Hash: testHash(1), Path: "a.txt"},
		{Hash: testHash(3), Path: "-leading-dash"},
		{Hash: testHash(4), Path: "line\nbreak.txt"},
	}
	before := append([]Entry(nil), input...)

	var buf bytes.Buffer
	if err := WriteManifest(&buf, input); err != nil {
		t.Fatalf("WriteManifest: %v", err)
	}
	if !reflect.DeepEqual(input, before) {
		t.Fatalf("WriteManifest changed its input: got %v, want %v", input, before)
	}
	if !strings.HasSuffix(buf.String(), "\n") {
		t.Fatal("manifest does not end in LF")
	}

	got, err := ReadManifest(&buf)
	if err != nil {
		t.Fatalf("ReadManifest: %v", err)
	}
	want := []Entry{
		{Hash: testHash(3), Path: "-leading-dash"},
		{Hash: testHash(1), Path: "a.txt"},
		{Hash: testHash(2), Path: "dir/space name.txt"},
		{Hash: testHash(4), Path: "line\nbreak.txt"},
		{Hash: testHash(5), Path: "unicodé/雪.txt"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip:\n got %#v\nwant %#v", got, want)
	}
}

func TestManifestSortsByPathThenHash(t *testing.T) {
	input := []Entry{
		{Hash: testHash(2), Path: "same"},
		{Hash: testHash(9), Path: "z"},
		{Hash: testHash(1), Path: "same"},
	}
	var buf bytes.Buffer
	if err := WriteManifest(&buf, input); err != nil {
		t.Fatal(err)
	}
	got, err := ReadManifest(&buf)
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{Hash: testHash(1), Path: "same"},
		{Hash: testHash(2), Path: "same"},
		{Hash: testHash(9), Path: "z"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestManifestEscapingMatchesGNU(t *testing.T) {
	hash := testHash(7)
	entry := Entry{Hash: hash, Path: "a\\b\nc"}
	var buf bytes.Buffer
	if err := WriteManifest(&buf, []Entry{entry}); err != nil {
		t.Fatal(err)
	}
	want := "\\" + hash + "  a\\\\b\\nc\n"
	if buf.String() != want {
		t.Fatalf("escaped manifest:\n got %q\nwant %q", buf.String(), want)
	}

	got, err := readEntries(&buf, "manifest", false)
	if err != nil {
		t.Fatalf("wire round trip: %v", err)
	}
	if !reflect.DeepEqual(got, []Entry{entry}) {
		t.Fatalf("wire round trip: got %#v, want %#v", got, []Entry{entry})
	}
}

func TestManifestBackslashRoundTripAndSafeRead(t *testing.T) {
	input := []Entry{
		{Hash: testHash(2), Path: "line\nbreak.txt"},
		{Hash: testHash(1), Path: `dir\name.txt`},
	}
	var buf bytes.Buffer
	if err := WriteManifest(&buf, input); err != nil {
		t.Fatal(err)
	}
	wire := append([]byte(nil), buf.Bytes()...)

	// The escaping format can carry a backslash. The restoring reader must
	// nevertheless refuse it on every target.
	got, err := readEntries(bytes.NewReader(wire), "manifest", false)
	if err != nil {
		t.Fatalf("wire read: %v", err)
	}
	sort.Slice(got, func(i, j int) bool { return got[i].Path < got[j].Path })
	want := append([]Entry(nil), input...)
	sort.Slice(want, func(i, j int) bool { return want[i].Path < want[j].Path })
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("wire round trip:\n got %#v\nwant %#v", got, want)
	}

	_, err = ReadManifest(bytes.NewReader(wire))
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("safe read error = %v, want ErrUnsafePath", err)
	}
}

func TestReadManifestAcceptsBinaryMarker(t *testing.T) {
	line := testHash(1) + " *binary.txt\n"
	got, err := ReadManifest(strings.NewReader(line))
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{{Hash: testHash(1), Path: "binary.txt"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestReadManifestAcceptsFinalLineWithoutLF(t *testing.T) {
	line := testHash(1) + "  final.txt"
	got, err := ReadManifest(strings.NewReader(line))
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{{Hash: testHash(1), Path: "final.txt"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestReadManifestRejectsMalformedLines(t *testing.T) {
	hash := testHash(1)
	tests := []struct {
		name string
		text string
	}{
		{"empty line", "\n"},
		{"short line", "abc\n"},
		{"bad hash", strings.Repeat("g", 64) + "  x\n"},
		{"upper-case hash", strings.Repeat("A", 64) + "  x\n"},
		{"bad marker", hash + " x\n"},
		{"unknown escape", "\\" + hash + "  a\\qb\n"},
		{"truncated escape", "\\" + hash + "  abc\\"},
		{"CRLF line", hash + "  a\r\n"},
		{"blank line after entry", hash + "  a\n\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ReadManifest(strings.NewReader(test.text))
			if !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("error = %v, want ErrInvalidManifest", err)
			}
			var lineErr *LineError
			if !errors.As(err, &lineErr) {
				t.Fatalf("error = %T, want *LineError", err)
			}
			if lineErr.Line < 1 {
				t.Fatalf("line = %d, want a positive number", lineErr.Line)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("line %d", lineErr.Line)) {
				t.Fatalf("error %q does not name its line", err)
			}
		})
	}
}

func TestReadManifestRefusesUnsafePaths(t *testing.T) {
	tests := []string{
		"",
		"/absolute",
		"//server/share",
		`\absolute`,
		`C:/drive-absolute`,
		`c:drive-relative`,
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
	}
	for _, path := range tests {
		t.Run(fmt.Sprintf("%q", path), func(t *testing.T) {
			input := testManifestLine(path)
			_, err := ReadManifest(strings.NewReader(input))
			if !errors.Is(err, ErrUnsafePath) {
				t.Fatalf("error = %v, want ErrUnsafePath", err)
			}
		})
	}
}

func TestReadManifestErrorNamesLine(t *testing.T) {
	input := testHash(1) + "  ok.txt\n" + testManifestLine("../escape")
	_, err := ReadManifest(strings.NewReader(input))
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("error = %v, want ErrUnsafePath", err)
	}
	var lineErr *LineError
	if !errors.As(err, &lineErr) || lineErr.Line != 2 {
		t.Fatalf("error = %#v, want line 2", err)
	}
}

func TestWholesRoundTrip(t *testing.T) {
	input := []Entry{
		{Hash: testHash(2), Path: "z.txt"},
		{Hash: testHash(1), Path: "a.txt"},
	}
	var buf bytes.Buffer
	if err := WriteWholes(&buf, input); err != nil {
		t.Fatalf("WriteWholes: %v", err)
	}
	got, err := ReadWholes(&buf)
	if err != nil {
		t.Fatalf("ReadWholes: %v", err)
	}
	want := []Entry{
		{Hash: testHash(1), Path: "a.txt"},
		{Hash: testHash(2), Path: "z.txt"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestWholesErrorNamesWholesLine(t *testing.T) {
	_, err := ReadWholes(strings.NewReader(testManifestLine("../escape")))
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("error = %v, want ErrUnsafePath", err)
	}
	var lineErr *LineError
	if !errors.As(err, &lineErr) || lineErr.Kind != "wholes" || lineErr.Line != 1 {
		t.Fatalf("error = %#v, want wholes line 1", err)
	}
	if !strings.Contains(err.Error(), "wholes line 1") {
		t.Fatalf("error %q does not name the wholes line", err)
	}
}

func testManifestLine(path string) string {
	hash := testHash(99)
	if strings.ContainsAny(path, "\\\n") {
		escaped := strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(path)
		return "\\" + hash + "  " + escaped + "\n"
	}
	return hash + "  " + path + "\n"
}
