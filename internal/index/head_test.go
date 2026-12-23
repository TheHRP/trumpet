package index

import (
	"bytes"
	"crypto/ed25519"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

func TestTOOT39DeleteSignersAuthorizedDeduplicatesTrustees(t *testing.T) {
	operator, err := keys.NewFromSeed(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	trustee1, _ := keys.NewFromSeed(bytes.Repeat([]byte{2}, 32))
	trustee2, _ := keys.NewFromSeed(bytes.Repeat([]byte{3}, 32))
	trustee3, _ := keys.NewFromSeed(bytes.Repeat([]byte{4}, 32))
	trustees := []ed25519.PublicKey{trustee1.PublicKey(), trustee2.PublicKey(), trustee3.PublicKey()}
	if DeleteSignersAuthorized([]ed25519.PublicKey{operator.PublicKey(), trustee1.PublicKey(), trustee1.PublicKey(), trustee1.PublicKey()}, operator.PublicKey(), trustees) {
		t.Fatal("one repeated trustee key met the three-trustee threshold")
	}
	if !DeleteSignersAuthorized([]ed25519.PublicKey{operator.PublicKey(), trustee1.PublicKey(), trustee2.PublicKey(), trustee3.PublicKey()}, operator.PublicKey(), trustees) {
		t.Fatal("operator and three distinct trustees were not authorized")
	}
	if !DeleteSignersAuthorized([]ed25519.PublicKey{operator.PublicKey()}, operator.PublicKey(), trustees) {
		t.Fatal("an ordinary operator delete was not authorized")
	}
}

func TestTOOT39HeadDatasetRowsSkipNoStateRows(t *testing.T) {
	rows := headDatasetRows([]Dataset{
		{DatasetID: strings.Repeat("01", 20), Name: "demo-000001", Status: StatusListed},
		{DatasetID: strings.Repeat("02", 20), Name: "demo-000002", Status: ""},
	})
	if len(rows) != 1 || rows[0].DatasetID != strings.Repeat("01", 20) {
		t.Fatalf("rows = %+v, want only the row with a valid status", rows)
	}
}

func TestTOOT39HeadExportRoundTripKeepsUnknownFields(t *testing.T) {
	key, err := keys.NewFromSeed(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	feed := HashBody([]byte("feed"))
	head := HashBody([]byte("head"))
	datasetID := strings.Repeat("01", 20)
	original := HeadExport{
		Version:     HeadVersion,
		Feed:        feed,
		Head:        head,
		Entries:     1,
		NextSegment: 2,
		Operator:    key.PublicKeyText(),
		Datasets: []HeadDataset{{
			DatasetID: datasetID,
			Name:      "demo-000001",
			Status:    StatusListed,
		}},
		EntryList: []HeadEntry{{
			Position:  1,
			Hash:      head,
			Kind:      KindRetire,
			RawKind:   "retire",
			DatasetID: datasetID,
			Target:    datasetID,
		}},
		ExtraFields: []Field{{Name: "future", Value: "x"}},
	}
	encoded := original.Encode()
	if len(encoded) == 0 {
		t.Fatal("Encode returned nil")
	}
	parsed, err := ParseHeadExport(encoded)
	if err != nil {
		t.Fatalf("ParseHeadExport: %v\n%s", err, encoded)
	}
	if parsed.Feed != feed || parsed.Head != head || parsed.Entries != 1 || parsed.NextSegment != 2 {
		t.Fatalf("header = %+v", parsed)
	}
	if parsed.Operator != key.PublicKeyText() {
		t.Fatalf("operator = %s", parsed.Operator)
	}
	if len(parsed.ExtraFields) != 1 || parsed.ExtraFields[0].Name != "future" || parsed.ExtraFields[0].Value != "x" {
		t.Fatalf("extra fields = %+v", parsed.ExtraFields)
	}
	if len(parsed.Datasets) != 1 || parsed.Datasets[0].DatasetID != datasetID || parsed.Datasets[0].Status != StatusListed {
		t.Fatalf("datasets = %+v", parsed.Datasets)
	}
	if len(parsed.EntryList) != 1 || parsed.EntryList[0].Kind != KindRetire || parsed.EntryList[0].Target != datasetID {
		t.Fatalf("entries = %+v", parsed.EntryList)
	}
	if !bytes.Equal(parsed.Encode(), encoded) {
		t.Fatal("round trip changed the handoff bytes")
	}
}

func TestTOOT39HeadExportCarriesUnknownEntryKind(t *testing.T) {
	key, err := keys.NewFromSeed(bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	feed := HashBody([]byte("feed"))
	head := HashBody([]byte("unknown entry"))
	original := HeadExport{
		Feed:        feed,
		Head:        head,
		Entries:     1,
		NextSegment: 1,
		Operator:    key.PublicKeyText(),
		EntryList: []HeadEntry{{
			Position: 1,
			Hash:     head,
			Kind:     KindUnknown,
			RawKind:  "freeze",
			Target:   "-",
		}},
	}
	encoded := original.Encode()
	if len(encoded) == 0 {
		t.Fatal("Encode returned nil")
	}
	parsed, err := ParseHeadExport(encoded)
	if err != nil {
		t.Fatalf("ParseHeadExport: %v\n%s", err, encoded)
	}
	if len(parsed.EntryList) != 1 || parsed.EntryList[0].Kind != KindUnknown || parsed.EntryList[0].RawKind != "freeze" || parsed.EntryList[0].Target != "-" {
		t.Fatalf("entry = %+v", parsed.EntryList)
	}
}
