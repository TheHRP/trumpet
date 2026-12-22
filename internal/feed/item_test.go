package feed

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testVectorRecord(t *testing.T) Record {
	t.Helper()
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	var indexInfoHash [20]byte
	for i := range indexInfoHash {
		indexInfoHash[i] = byte(i)
	}
	record, err := SignRecord(root, indexInfoHash, 1, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	return record
}

func TestItemSaveLoadRoundTrip(t *testing.T) {
	record := testVectorRecord(t)
	path := filepath.Join(t.TempDir(), "dht-record.item")

	if err := SaveRecord(path, record); err != nil {
		t.Fatalf("SaveRecord: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != testVectorItem {
		t.Fatalf("saved file:\n%s\nwant:\n%s", data, testVectorItem)
	}

	loaded, err := LoadRecord(path)
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	if loaded.IndexInfoHash != record.IndexInfoHash {
		t.Fatalf("index info hash = %x, want %x", loaded.IndexInfoHash, record.IndexInfoHash)
	}
	if loaded.Item.Sequence != record.Item.Sequence {
		t.Fatalf("sequence = %d, want %d", loaded.Item.Sequence, record.Item.Sequence)
	}
	if !bytes.Equal(loaded.Item.Salt, record.Item.Salt) || !bytes.Equal(loaded.Item.Value, record.Item.Value) {
		t.Fatal("loaded item bytes differ from the saved item")
	}
	if loaded.Item.Key != record.Item.Key || loaded.Item.Signature != record.Item.Signature {
		t.Fatal("loaded key or signature differs from the saved item")
	}
}

func TestItemSaveReplacesHeldRecord(t *testing.T) {
	root := testRoot(t)
	feedKey := testKey(t, testFeedKey2Seed)
	first := testVectorRecord(t)
	second, err := SignRecord(root, testInfoHash(9), 2, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	path := filepath.Join(t.TempDir(), "dht-record.item")

	if err := SaveItem(path, first.Item); err != nil {
		t.Fatalf("SaveItem first: %v", err)
	}
	if err := SaveItem(path, second.Item); err != nil {
		t.Fatalf("SaveItem second: %v", err)
	}
	loaded, err := LoadItem(path)
	if err != nil {
		t.Fatalf("LoadItem: %v", err)
	}
	if loaded.Sequence != 2 || !bytes.Equal(loaded.Value, second.Item.Value) {
		t.Fatal("second save did not replace the held record")
	}
}

func TestItemSaveRejectsInvalidSignature(t *testing.T) {
	record := testVectorRecord(t)
	record.Item.Signature[0] ^= 0xff
	path := filepath.Join(t.TempDir(), "dht-record.item")
	if err := SaveItem(path, record.Item); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("SaveItem error = %v, want ErrBadSignature", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("SaveItem wrote an invalid item")
	}
}

func TestItemFileRejectsBadTarget(t *testing.T) {
	bad := strings.Replace(testVectorItem, "e9437fb67a9a7273f944f8839c17fd3957b3f12f", "0000000000000000000000000000000000000000", 1)
	if _, err := ParseItem([]byte(bad)); !errors.Is(err, ErrItemTarget) {
		t.Fatalf("ParseItem error = %v, want ErrItemTarget", err)
	}
}

func TestItemFileRejectsBadSignature(t *testing.T) {
	bad := strings.Replace(testVectorItem, "signature=n", "signature=o", 1)
	if _, err := ParseItem([]byte(bad)); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("ParseItem error = %v, want ErrBadSignature", err)
	}
}

func TestItemFileRejectsOtherVersion(t *testing.T) {
	bad := strings.Replace(testVectorItem, "trumpet-dht-item 1", "trumpet-dht-item 2", 1)
	if _, err := ParseItem([]byte(bad)); !errors.Is(err, ErrItemVersion) {
		t.Fatalf("ParseItem error = %v, want ErrItemVersion", err)
	}
}

func TestItemFileRejectsTrailingLine(t *testing.T) {
	if _, err := ParseItem([]byte(testVectorItem + "extra\n")); !errors.Is(err, ErrInvalidItem) {
		t.Fatalf("ParseItem error = %v, want ErrInvalidItem", err)
	}
}

func TestItemFileIgnoresUnknownFields(t *testing.T) {
	withUnknown := strings.Replace(testVectorItem, " signature=", " note=hello signature=", 1)
	item, err := ParseItem([]byte(withUnknown))
	if err != nil {
		t.Fatalf("ParseItem: %v", err)
	}
	canonical, err := MarshalItem(item)
	if err != nil {
		t.Fatalf("MarshalItem: %v", err)
	}
	if string(canonical) != testVectorItem {
		t.Fatalf("canonical item:\n%s\nwant:\n%s", canonical, testVectorItem)
	}
}
