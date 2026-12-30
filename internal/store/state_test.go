package store

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStateRoundTripPreservesUnknownRecordsAndFields(t *testing.T) {
	s := openTestStore(t)
	state := NewState()
	datasetID := strings.Repeat("a", 40)
	lastCheck := time.Unix(1_700_000_100, 0)

	if err := state.SetDataset(DatasetState{ID: datasetID, Bytes: 1234, Complete: true, LastCheck: lastCheck}); err != nil {
		t.Fatal(err)
	}
	if err := state.SetIndex(IndexState{InfoHash: strings.Repeat("b", 40), Sequence: 9, Checked: time.Unix(1_700_000_050, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := state.SetRecord(RecordState{Key: strings.Repeat("c", 52), Sequence: 12, Fetched: time.Unix(1_700_000_060, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := state.SetQuarantine(QuarantineState{DatasetID: datasetID, EntryHash: strings.Repeat("d", 52)}); err != nil {
		t.Fatal(err)
	}
	if err := state.PutRecord(StateRecord{
		Type:   "future-record",
		Key:    "future-key",
		Fields: []StateField{{Name: "unknown", Value: "keep-me"}},
	}); err != nil {
		t.Fatal(err)
	}

	record, _ := state.Record("dataset", datasetID)
	record.Fields = append(record.Fields, StateField{Name: "future-field", Value: "also-kept"})
	if err := state.PutRecord(record); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveState(state); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), "state.tmp")); !os.IsNotExist(err) {
		t.Fatalf("state.tmp survived the atomic write: %v", err)
	}
	path, _ := s.StatePath()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(contents), stateHeader+"\n") {
		t.Fatalf("state header missing:\n%s", contents)
	}

	loaded, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if loaded.Report.Status != StateOK {
		t.Fatalf("state status = %v, want ok", loaded.Report.Status)
	}
	got, ok := loaded.Dataset(datasetID)
	if !ok || got.Bytes != 1234 || !got.Complete || !got.LastCheck.Equal(lastCheck) {
		t.Fatalf("dataset round trip = %+v, %v", got, ok)
	}
	if _, ok := loaded.Record("future-record", "future-key"); !ok {
		t.Fatal("unknown record was not preserved")
	}
	if _, ok := loaded.Record("dataset", datasetID); !ok {
		t.Fatal("dataset record missing")
	}
	record, _ = loaded.Record("dataset", datasetID)
	if value, ok := fieldValue(record.Fields, "future-field"); !ok || value != "also-kept" {
		t.Fatalf("unknown field was not preserved: %+v", record.Fields)
	}

	// Updating a known field keeps unknown fields on the same record.
	got.Complete = false
	if err := loaded.SetDataset(got); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := s.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := reloaded.Dataset(datasetID); got.Complete {
		t.Fatal("known field update was not written")
	}
	record, _ = reloaded.Record("dataset", datasetID)
	if value, ok := fieldValue(record.Fields, "future-field"); !ok || value != "also-kept" {
		t.Fatalf("unknown field lost after update: %+v", record.Fields)
	}
}

func TestFeedStateRoundTrip(t *testing.T) {
	s := openTestStore(t)
	state := NewState()
	if err := state.SetIndex(IndexState{InfoHash: strings.Repeat("1", 40), Sequence: 3, Checked: time.Unix(10, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFeedState("feed-one", state); err != nil {
		t.Fatalf("SaveFeedState: %v", err)
	}
	loaded, err := s.LoadFeedState("feed-one")
	if err != nil {
		t.Fatalf("LoadFeedState: %v", err)
	}
	index, ok := loaded.Index(strings.Repeat("1", 40))
	if !ok || index.Sequence != 3 || !index.Checked.Equal(time.Unix(10, 0)) {
		t.Fatalf("feed index = %+v, %v", index, ok)
	}
}

func TestStateDuplicateRecordLastWinsAndWriterSorts(t *testing.T) {
	s := openTestStore(t)
	id := strings.Repeat("2", 40)
	raw := "" +
		stateHeader + "\n" +
		"dataset " + id + "\tbytes=1\tcomplete=no\tlast-check=0\n" +
		"future x\ta=b\n" +
		"dataset " + id + "\tbytes=2\tcomplete=yes\tlast-check=0\n"
	path, _ := s.StatePath()
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := s.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	dataset, ok := state.Dataset(id)
	if !ok || dataset.Bytes != 2 || !dataset.Complete {
		t.Fatalf("later duplicate did not win: %+v", dataset)
	}
	if err := s.SaveState(state); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	firstDataset := strings.Index(string(contents), "dataset ")
	future := strings.Index(string(contents), "future ")
	if firstDataset < 0 || future < 0 || firstDataset > future {
		t.Fatalf("records are not sorted by type:\n%s", contents)
	}
}

func TestHolderSamplesRecord(t *testing.T) {
	id, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	line := func(id, fields string) string { return stateHeader + "\nholders " + id + "\t" + fields + "\n" }
	for _, test := range []struct {
		fields string
		want   []int
	}{{"start=1800000000\tcounts=2,0,65", []int{2, 0, 65}}, {"start=1800000000\tcounts=", nil}} {
		state, err := parseState([]byte(line(id, test.fields)))
		if err != nil {
			t.Fatal(err)
		}
		samples := state.HolderSamples(id)
		if samples.DatasetID != id || samples.Start.Unix() != 1800000000 || !slices.Equal(samples.Counts, test.want) {
			t.Errorf("%q reads as %+v", test.fields, samples)
		}
		written := NewState()
		if err := written.SetHolderSamples(samples); err != nil {
			t.Fatal(err)
		}
		if text, err := written.MarshalText(); err != nil || string(text) != line(id, test.fields) {
			t.Errorf("%q is written as %q, %v", test.fields, text, err)
		}
	}
	for _, fields := range []string{"counts=1", "start=1", "start=x\tcounts=1", "start=1\tcounts=-1", "start=1\tcounts=1,,2", "start=1\tcounts=2147483647", "start=1\tcounts=1,1,1,1,1,1,1,1,1"} {
		if _, err := parseState([]byte(line(id, fields))); !errors.Is(err, ErrStateCorrupt) {
			t.Errorf("%q gives %v", fields, err)
		}
	}
	state := NewState()
	for _, id := range []string{id, other} {
		if err := state.SetHolderSamples(HolderSamples{DatasetID: id, Start: time.Unix(1, 0)}); err != nil {
			t.Fatal(err)
		}
	}
	state.KeepHolderSamples(func(kept string) bool { return kept == other })
	if !state.HolderSamples(id).Start.IsZero() || state.HolderSamples(other).Start.IsZero() {
		t.Errorf("records left: %+v", state.Records())
	}
}

func TestRescueRecord(t *testing.T) {
	id := strings.Repeat("a", 40)
	line := func(fields string) string { return stateHeader + "\nrescue " + id + "\t" + fields + "\n" }
	start := time.Unix(1800000000, 0)
	for fields, want := range map[string]Rescue{
		"start=1800000000\tjoined=no":   {id, start, RescueNotJoined},
		"start=1800000000\tjoined=done": {id, start, RescueDone},
		"start=0\tjoined=yes":           {id, time.Time{}, RescueJoining},
	} {
		state, err := parseState([]byte(line(fields)))
		if err != nil {
			t.Fatal(err)
		}
		if got := state.Rescue(id); got != want {
			t.Errorf("%q reads as %+v, want %+v", fields, got, want)
		}
		written := NewState()
		if err := written.SetRescue(want); err != nil {
			t.Fatal(err)
		}
		if text, err := written.MarshalText(); err != nil || string(text) != line(fields) {
			t.Errorf("%+v is written as %q, %v", want, text, err)
		}
		if written.KeepRescues(func(string) bool { return true }) || !written.KeepRescues(func(string) bool { return false }) || len(written.Records()) != 0 {
			t.Errorf("records left: %+v", written.Records())
		}
	}
	for _, fields := range []string{"start=1", "joined=no", "start=x\tjoined=no", "start=1\tjoined=maybe", "start=0\tjoined=no", "start=0\tjoined=done"} {
		if _, err := parseState([]byte(line(fields))); !errors.Is(err, ErrStateCorrupt) {
			t.Errorf("%q gives %v", fields, err)
		}
	}
	for _, joined := range []RescueJoin{-1, 3} {
		if err := NewState().SetRescue(Rescue{id, start, joined}); err == nil {
			t.Errorf("SetRescue takes the join value %d", joined)
		}
	}
}
