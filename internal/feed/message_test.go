package feed

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
)

// TestRecordMessageMatchesTheDocumentedExample compares the name and the bytes
// with the ones printed in ARCHITECTURE.md.
func TestRecordMessageMatchesTheDocumentedExample(t *testing.T) {
	document, err := os.ReadFile("../../ARCHITECTURE.md")
	if err != nil {
		t.Fatal(err)
	}
	item, err := ParseItem([]byte(testVectorItem))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := EncodeRecordMessage(item)
	if err != nil {
		t.Fatal(err)
	}
	if len(payload) != 211 {
		t.Fatalf("payload is %d bytes, want 211", len(payload))
	}
	text := hex.EncodeToString(payload)
	for _, want := range []string{
		"\n" + text + "\n",
		"\n000000d51401" + text + "\n",
		"\nd1:md13:" + RecordMessageName + "i1eee\n",
	} {
		if !strings.Contains(string(document), want) {
			t.Errorf("ARCHITECTURE.md does not contain %q", want)
		}
	}
	decoded, err := DecodeRecordMessage(payload)
	if err != nil {
		t.Fatal(err)
	}
	record, err := AcceptRecord(decoded, testRoot(t), testKey(t, testFeedKey2Seed).PublicKey(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if record.IndexInfoHash != testInfoHash(0) || record.Sequence() != 1 {
		t.Fatalf("decoded record = %x sequence %d", record.IndexInfoHash, record.Sequence())
	}
}

func TestDecodeRecordMessageRefusesMalformedPayloads(t *testing.T) {
	item, err := ParseItem([]byte(testVectorItem))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := EncodeRecordMessage(item)
	if err != nil {
		t.Fatal(err)
	}
	good := string(payload)
	change := func(old, replacement string) string {
		t.Helper()
		if strings.Count(good, old) != 1 {
			t.Fatalf("%q is not in the payload once", old)
		}
		return strings.Replace(good, old, replacement, 1)
	}
	for name, bad := range map[string]string{
		"empty":            "",
		"not a dictionary": "le",
		"unterminated":     good[:len(good)-1],
		"trailing bytes":   good + "e",
		"missing k":        "d" + good[1+len("1:k32:")+32:],
		"short k":          change("1:k32:", "1:k31:"),
		"sequence zero":    change("3:seqi1e", "3:seqi0e"),
		"negative":         change("3:seqi1e", "3:seqi-1e"),
		"leading zero":     change("3:seqi1e", "3:seqi01e"),
		"too large":        change("3:seqi1e", "3:seqi9223372036854775808e"),
		"seq is a string":  change("3:seqi1e", "3:seq1:1"),
		"duplicate key":    change("3:seqi1e", "3:seqi1e3:seqi1e"),
		"keys not sorted":  change("3:seqi1e", "3:seqi1e1:ai1e"),
		"oversize":         change("3:seqi1e", "3:seqi1e4:seqx1200:"+strings.Repeat("x", 1200)),
	} {
		if _, err := DecodeRecordMessage([]byte(bad)); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: error = %v", name, err)
		}
	}

	extended := change("3:seqi1e", "3:seqi1e4:seqxli1ed1:a0:ee")
	decoded, err := DecodeRecordMessage([]byte(extended))
	if err != nil {
		t.Fatalf("an unknown field was refused: %v", err)
	}
	if !decoded.Verify() || !bytes.Equal(decoded.Value, item.Value) {
		t.Fatal("an unknown field changed the item")
	}
}
