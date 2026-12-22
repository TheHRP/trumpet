package index

import (
	"crypto/ed25519"
	"reflect"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	toot28implDatasetA = "0000000000000000000000000000000000000001"
	toot28implDatasetB = "0000000000000000000000000000000000000002"
	toot28implDatasetC = "0000000000000000000000000000000000000003"
)

type toot28implBuilder struct {
	t       *testing.T
	entries []Entry
}

func newLocal28Builder(t *testing.T) *toot28implBuilder {
	t.Helper()
	return &toot28implBuilder{t: t}
}

func (b *toot28implBuilder) head() string {
	b.t.Helper()
	if len(b.entries) == 0 {
		return workedRootID
	}
	return b.entries[len(b.entries)-1].Hash()
}

func (b *toot28implBuilder) append(entry Entry, err error) Entry {
	b.t.Helper()
	if err != nil {
		b.t.Fatalf("build entry: %v", err)
	}
	b.entries = append(b.entries, entry)
	return entry
}

func (b *toot28implBuilder) add(id, name string, size int64, collection string, weight int64, signers ...keys.Key) Entry {
	b.t.Helper()
	return b.append(NewAdd(b.head(), id, name, size, collection, weight, signers...))
}

func (b *toot28implBuilder) retire(id string, signers ...keys.Key) Entry {
	b.t.Helper()
	return b.append(NewRetire(b.head(), id, signers...))
}

func (b *toot28implBuilder) delete(id string, signers ...keys.Key) Entry {
	b.t.Helper()
	return b.append(NewDelete(b.head(), id, signers...))
}

func (b *toot28implBuilder) void(target string, signers ...keys.Key) Entry {
	b.t.Helper()
	return b.append(NewVoid(b.head(), target, signers...))
}

func (b *toot28implBuilder) statuses(segments ...int) []LogEntry {
	b.t.Helper()
	statuses := make([]LogEntry, len(b.entries))
	for i, entry := range b.entries {
		segment := 0
		if i < len(segments) {
			segment = segments[i]
		}
		statuses[i] = LogEntry{
			Entry:      entry,
			Position:   i + 1,
			Number:     i + 1,
			Index:      i,
			Segment:    segment,
			Hash:       entry.Hash(),
			Authorized: true,
		}
	}
	return statuses
}

func (b *toot28implBuilder) state(segments ...int) LogState {
	b.t.Helper()
	return FoldLog(b.statuses(segments...))
}

func toot28implFeedKey(t *testing.T) keys.Key {
	t.Helper()
	return testKey(t, feedKey1SeedHex)
}

func toot28implOperatorKey(t *testing.T) keys.Key {
	t.Helper()
	return testKey(t, operatorSeedHex)
}

func toot28implKeySet(t *testing.T) keys.KeySet {
	t.Helper()
	return keys.KeySet{
		FeedKey:     testPublic(t, feedKey1SeedHex),
		OperatorKey: testPublic(t, operatorSeedHex),
		TrusteeKeys: []ed25519.PublicKey{
			testPublic(t, trustee1SeedHex),
			testPublic(t, trustee2SeedHex),
			testPublic(t, trustee3SeedHex),
		},
		FeedKeyHistory: []keys.FeedKeyTerm{{
			FeedKey:  testPublic(t, feedKey1SeedHex),
			Sequence: 1,
			Anchor:   workedRootID,
		}},
	}
}

func toot28implWorkedKeySet(t *testing.T) keys.KeySet {
	t.Helper()
	return keys.KeySet{
		FeedKey:     testPublic(t, feedKey2SeedHex),
		OperatorKey: testPublic(t, operatorSeedHex),
		TrusteeKeys: []ed25519.PublicKey{
			testPublic(t, trustee1SeedHex),
			testPublic(t, trustee2SeedHex),
			testPublic(t, trustee3SeedHex),
		},
		FeedKeyHistory: []keys.FeedKeyTerm{
			{FeedKey: testPublic(t, feedKey1SeedHex), Sequence: 1, Anchor: workedRootID},
			{FeedKey: testPublic(t, feedKey2SeedHex), Sequence: 2, Anchor: workedHashes[5]},
		},
	}
}

func toot28implDataset(t *testing.T, state LogState, id string) Dataset {
	t.Helper()
	dataset, ok := state.Dataset(id)
	if !ok {
		t.Fatalf("dataset %s is missing from %+v", id, state.Datasets)
	}
	return dataset
}

func toot28implAssertDataset(t *testing.T, got Dataset, want toot28implWantDataset) {
	t.Helper()
	if got.DatasetID != want.id || got.ID != want.id || got.Name != want.name ||
		got.Size != want.size || got.Collection != want.collection ||
		got.Weight != want.weight || got.Status != want.status ||
		got.AddPosition != want.addPosition || got.Position != want.addPosition ||
		got.AddEntryPosition != want.addPosition ||
		got.DeletePosition != want.deletePosition ||
		got.DeleteEntryPosition != want.deletePosition ||
		got.VoidPosition != want.voidPosition ||
		got.VoidEntryPosition != want.voidPosition ||
		got.CoSigned != want.coSigned || got.CoSignedDelete != want.coSigned {
		t.Fatalf("dataset = %+v, want %+v", got, want)
	}
}

type toot28implWantDataset struct {
	id             string
	name           string
	size           int64
	collection     string
	weight         int64
	status         DatasetStatus
	addPosition    int
	deletePosition int
	voidPosition   int
	coSigned       bool
}

func TestTOOT28ImplementationFoldTable(t *testing.T) {
	feed := toot28implFeedKey(t)
	operator := toot28implOperatorKey(t)

	tests := []struct {
		name       string
		build      func(*toot28implBuilder)
		want       []toot28implWantDataset
		wantIssues int
	}{
		{
			name: "add only",
			build: func(b *toot28implBuilder) {
				b.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
			},
			want: []toot28implWantDataset{{
				id: toot28implDatasetA, name: "demo-000001", size: 100,
				collection: "demo", weight: 1, status: StatusListed, addPosition: 1,
			}},
		},
		{
			name: "add then retire",
			build: func(b *toot28implBuilder) {
				b.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
				b.retire(toot28implDatasetA, operator)
			},
			want: []toot28implWantDataset{{
				id: toot28implDatasetA, name: "demo-000001", size: 100,
				collection: "demo", weight: 1, status: StatusRetired, addPosition: 1,
			}},
		},
		{
			name: "add then delete",
			build: func(b *toot28implBuilder) {
				b.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
				b.delete(toot28implDatasetA, operator)
			},
			want: []toot28implWantDataset{{
				id: toot28implDatasetA, name: "demo-000001", size: 100,
				collection: "demo", weight: 1, status: StatusDeleted,
				addPosition: 1, deletePosition: 2,
			}},
		},
		{
			name: "add delete void the delete",
			build: func(b *toot28implBuilder) {
				b.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
				deleted := b.delete(toot28implDatasetA, operator)
				b.void(deleted.Hash(), operator)
			},
			want: []toot28implWantDataset{{
				id: toot28implDatasetA, name: "demo-000001", size: 100,
				collection: "demo", weight: 1, status: StatusListed, addPosition: 1,
			}},
		},
		{
			name: "add void the add",
			build: func(b *toot28implBuilder) {
				added := b.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
				b.void(added.Hash(), operator)
			},
			want: []toot28implWantDataset{{
				id: toot28implDatasetA, name: "demo-000001", size: 100,
				collection: "demo", weight: 1, status: StatusVoided,
				addPosition: 1, voidPosition: 2,
			}},
		},
		{
			name: "add delete add again",
			build: func(b *toot28implBuilder) {
				b.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
				b.delete(toot28implDatasetA, operator)
				b.add(toot28implDatasetA, "demo-000001", 100, "demo", 7, feed)
			},
			want: []toot28implWantDataset{{
				id: toot28implDatasetA, name: "demo-000001", size: 100,
				collection: "demo", weight: 7, status: StatusListed, addPosition: 3,
			}},
		},
		{
			name: "operations on unknown targets",
			build: func(b *toot28implBuilder) {
				b.retire(toot28implDatasetA, operator)
				b.delete(toot28implDatasetB, operator)
				b.void(workedHashes[0], operator)
			},
			wantIssues: 3,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			builder := newLocal28Builder(t)
			test.build(builder)
			state := builder.state()
			if len(state.Issues) != test.wantIssues {
				t.Fatalf("issues = %+v, want %d", state.Issues, test.wantIssues)
			}
			if len(state.Datasets) != len(test.want) {
				t.Fatalf("datasets = %+v, want %d", state.Datasets, len(test.want))
			}
			for i, want := range test.want {
				toot28implAssertDataset(t, state.Datasets[i], want)
			}
		})
	}
}

func TestTOOT28ImplementationStatusTransitionListedToRetired(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.retire(toot28implDatasetA, operator)
	if got := toot28implDataset(t, builder.state(), toot28implDatasetA).Status; got != StatusRetired {
		t.Fatalf("status = %q, want %q", got, StatusRetired)
	}
}

func TestTOOT28ImplementationStatusTransitionListedToDeleted(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.delete(toot28implDatasetA, operator)
	if got := toot28implDataset(t, builder.state(), toot28implDatasetA).Status; got != StatusDeleted {
		t.Fatalf("status = %q, want %q", got, StatusDeleted)
	}
}

func TestTOOT28ImplementationStatusTransitionListedToVoided(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	added := builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.void(added.Hash(), operator)
	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusVoided || dataset.VoidPosition != 2 {
		t.Fatalf("dataset = %+v, want voided at 2", dataset)
	}
}

func TestTOOT28ImplementationStatusTransitionRetiredToListed(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	retired := builder.retire(toot28implDatasetA, operator)
	builder.void(retired.Hash(), operator)
	if got := toot28implDataset(t, builder.state(), toot28implDatasetA).Status; got != StatusListed {
		t.Fatalf("status = %q, want %q", got, StatusListed)
	}
}

func TestTOOT28ImplementationStatusTransitionRetiredToDeleted(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.retire(toot28implDatasetA, operator)
	builder.delete(toot28implDatasetA, operator)
	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusDeleted || dataset.DeletePosition != 3 {
		t.Fatalf("dataset = %+v, want deleted at 3", dataset)
	}
}

func TestTOOT28ImplementationStatusTransitionRetiredToVoided(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	added := builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	retired := builder.retire(toot28implDatasetA, operator)
	builder.void(added.Hash(), operator)
	builder.void(retired.Hash(), operator)
	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusVoided || dataset.VoidPosition != 4 {
		t.Fatalf("dataset = %+v, want voided at 4", dataset)
	}
}

func TestTOOT28ImplementationStatusTransitionDeletedToListed(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	deleted := builder.delete(toot28implDatasetA, operator)
	builder.void(deleted.Hash(), operator)
	if got := toot28implDataset(t, builder.state(), toot28implDatasetA).Status; got != StatusListed {
		t.Fatalf("status = %q, want %q", got, StatusListed)
	}
}

func TestTOOT28ImplementationStatusTransitionDeletedToRetired(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.retire(toot28implDatasetA, operator)
	deleted := builder.delete(toot28implDatasetA, operator)
	builder.void(deleted.Hash(), operator)
	if got := toot28implDataset(t, builder.state(), toot28implDatasetA).Status; got != StatusRetired {
		t.Fatalf("status = %q, want %q", got, StatusRetired)
	}
}

func TestTOOT28ImplementationStatusTransitionDeletedToVoided(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	added := builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	deleted := builder.delete(toot28implDatasetA, operator)
	builder.void(added.Hash(), operator)
	builder.void(deleted.Hash(), operator)
	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusVoided || dataset.VoidPosition != 4 {
		t.Fatalf("dataset = %+v, want voided at 4", dataset)
	}
}

func TestTOOT28ImplementationStatusTransitionVoidedToListed(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	added := builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.void(added.Hash(), operator)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 3, feed)
	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusListed || dataset.Weight != 3 || dataset.AddPosition != 3 {
		t.Fatalf("dataset = %+v, want listed at 3 with weight 3", dataset)
	}
}

func TestTOOT28ImplementationStatusTransitionVoidedToDeleted(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	added := builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.void(added.Hash(), operator)
	builder.delete(toot28implDatasetA, operator)
	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusDeleted || dataset.DeletePosition != 3 {
		t.Fatalf("dataset = %+v, want deleted at 3", dataset)
	}
}

func TestTOOT28ImplementationAddAfterRetireRestoresListed(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.retire(toot28implDatasetA, operator)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 4, feed)

	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusListed || dataset.AddPosition != 3 || dataset.Weight != 4 {
		t.Fatalf("dataset = %+v, want listed at 3 with weight 4", dataset)
	}
}

func TestTOOT28ImplementationDeleteWhileDeletedReplacesDelete(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.delete(toot28implDatasetA, operator)
	builder.delete(toot28implDatasetA, operator)

	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusDeleted || dataset.DeletePosition != 3 {
		t.Fatalf("dataset = %+v, want the replacement delete at 3", dataset)
	}
}

func TestTOOT28ImplementationIgnoredJunkAddHasNoEffect(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, operator)
	builder.add(toot28implDatasetB, "demo-000002", 200, "demo", 2, feed)
	builder.retire(toot28implDatasetA, operator)

	log, err := VerifyEntries(builder.entries, workedRootID, toot28implKeySet(t))
	if err != nil {
		t.Fatalf("VerifyEntries: %v", err)
	}
	if len(log.Ignored) != 1 || log.Ignored[0].Position != 1 {
		t.Fatalf("ignored = %+v, want entry 1", log.Ignored)
	}
	state := FoldLog(log)
	if len(state.Datasets) != 1 || state.Datasets[0].DatasetID != toot28implDatasetB {
		t.Fatalf("datasets = %+v, want only B", state.Datasets)
	}
	if len(state.Ignored) != 1 || state.Ignored[0].Position != 1 {
		t.Fatalf("ignored = %+v, want entry 1", state.Ignored)
	}
	if len(state.Issues) != 1 || state.Issues[0].Position != 3 {
		t.Fatalf("issues = %+v, want the retire of unknown A", state.Issues)
	}
}

func TestTOOT28ImplementationWorkedVectorFoldsToApprovedState(t *testing.T) {
	entries := parseWorkedEntries(t)
	log, err := VerifyEntries(entries, workedRootID, toot28implWorkedKeySet(t))
	if err != nil {
		t.Fatalf("VerifyEntries: %v", err)
	}
	if len(log.Ignored) != 0 {
		t.Fatalf("ignored = %+v, want none", log.Ignored)
	}
	state := FoldLog(log)
	if got := state.DatasetIDs(); !reflect.DeepEqual(got, []string{toot28implDatasetA, toot28implDatasetB, toot28implDatasetC}) {
		t.Fatalf("dataset order = %v", got)
	}

	a := toot28implDataset(t, state, toot28implDatasetA)
	if a.Status != StatusDeleted || a.DeletePosition != 9 || !a.CoSigned || a.AddPosition != 1 {
		t.Fatalf("A = %+v, want co-signed deleted at 9", a)
	}
	b := toot28implDataset(t, state, toot28implDatasetB)
	if b.Status != StatusListed || b.AddPosition != 2 || b.Weight != 2 {
		t.Fatalf("B = %+v, want listed at 2 with weight 2", b)
	}
	c := toot28implDataset(t, state, toot28implDatasetC)
	if c.Status != StatusVoided || c.VoidPosition != 8 || c.AddPosition != 7 {
		t.Fatalf("C = %+v, want voided at 8", c)
	}
}

func TestTOOT28ImplementationOrderIsLogOrderAndLaterWins(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.add(toot28implDatasetB, "demo-000002", 200, "demo", 2, feed)
	builder.add(toot28implDatasetC, "other-000003", 300, "other", 3, feed)
	builder.delete(toot28implDatasetA, operator)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 9, feed)

	state := builder.state(1, 1, 1, 2, 3)
	wantOrder := []string{toot28implDatasetA, toot28implDatasetB, toot28implDatasetC}
	if got := state.DatasetIDs(); !reflect.DeepEqual(got, wantOrder) {
		t.Fatalf("dataset order = %v, want %v", got, wantOrder)
	}

	later := state.LaterWinsOrder()
	wantLater := []string{toot28implDatasetB, toot28implDatasetC, toot28implDatasetA}
	gotLater := []string{later[0].DatasetID, later[1].DatasetID, later[2].DatasetID}
	if !reflect.DeepEqual(gotLater, wantLater) {
		t.Fatalf("later-wins order = %v, want %v", gotLater, wantLater)
	}
	if CompareLogOrder(later[2], later[0]) <= 0 {
		t.Fatal("the re-added dataset must be later than the first add")
	}
}

func TestTOOT28ImplementationCollectionsAndSegments(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.add(toot28implDatasetB, "other-000001", 200, "other", 2, feed)
	builder.add(toot28implDatasetC, "demo-000002", 300, "demo", 3, feed)
	builder.delete(toot28implDatasetA, operator)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 9, feed)

	state := builder.state(1, 1, 2, 2, 3)
	collections := state.Collections()
	if len(collections) != 2 || collections[0].Name != "demo" || collections[1].Name != "other" {
		t.Fatalf("collections = %+v", collections)
	}
	if got := collections[0].Datasets; len(got) != 2 || got[0].DatasetID != toot28implDatasetA || got[1].DatasetID != toot28implDatasetC {
		t.Fatalf("demo datasets = %+v", got)
	}
	if got := state.CollectionNames(); !reflect.DeepEqual(got, []string{"demo", "other"}) {
		t.Fatalf("collection names = %v", got)
	}

	segment1 := state.DatasetsInSegment(1)
	if len(segment1) != 1 || segment1[0].DatasetID != toot28implDatasetB {
		t.Fatalf("segment 1 datasets = %+v", segment1)
	}
	segment2 := state.DatasetsInSegment(2)
	if len(segment2) != 1 || segment2[0].DatasetID != toot28implDatasetC {
		t.Fatalf("segment 2 datasets = %+v", segment2)
	}
	segment3 := state.DatasetsInSegment(3)
	if len(segment3) != 1 || segment3[0].DatasetID != toot28implDatasetA || segment3[0].Weight != 9 {
		t.Fatalf("segment 3 datasets = %+v", segment3)
	}
	if got := DatasetsInSegment(state.Datasets, 3); len(got) != 1 || got[0].DatasetID != toot28implDatasetA {
		t.Fatalf("slice segment helper = %+v", got)
	}
}

func TestTOOT28ImplementationReAddValidationAndListedAddIsIgnored(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 2, feed)
	builder.retire(toot28implDatasetA, operator)
	builder.add(toot28implDatasetA, "demo-000002", 100, "demo", 3, feed)

	state := builder.state()
	dataset := toot28implDataset(t, state, toot28implDatasetA)
	if dataset.Status != StatusRetired || dataset.AddPosition != 1 || dataset.Weight != 1 {
		t.Fatalf("dataset = %+v, want the first add left in force", dataset)
	}
	if len(state.Issues) != 1 || state.Issues[0].Position != 4 {
		t.Fatalf("issues = %+v, want the mismatched re-add at 4", state.Issues)
	}
}

func TestTOOT28ImplementationVoidOfNonCurrentEntryLeavesStatusAlone(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	added := builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.delete(toot28implDatasetA, operator)
	builder.void(added.Hash(), operator)

	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusDeleted || dataset.DeletePosition != 2 || dataset.VoidPosition != 0 {
		t.Fatalf("dataset = %+v, want deleted at 2", dataset)
	}
}

func TestTOOT28ImplementationRetireOfDeletedDatasetHasNoEffect(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.delete(toot28implDatasetA, operator)
	builder.retire(toot28implDatasetA, operator)

	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusDeleted || dataset.DeletePosition != 2 {
		t.Fatalf("dataset = %+v, want deleted at 2", dataset)
	}
}

func TestTOOT28ImplementationVoidCurrentDeleteRestoresPreviousDelete(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.delete(toot28implDatasetA, operator)
	second := builder.delete(toot28implDatasetA, operator)
	builder.void(second.Hash(), operator)

	dataset := toot28implDataset(t, builder.state(), toot28implDatasetA)
	if dataset.Status != StatusDeleted || dataset.DeletePosition != 2 {
		t.Fatalf("dataset = %+v, want the first delete at 2", dataset)
	}
}

func TestTOOT28ImplementationVoidOfVoidHasNoEffect(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	added := builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	voided := builder.void(added.Hash(), operator)
	builder.void(voided.Hash(), operator)

	state := builder.state()
	dataset := toot28implDataset(t, state, toot28implDatasetA)
	if dataset.Status != StatusVoided || dataset.VoidPosition != 2 {
		t.Fatalf("dataset = %+v, want voided at 2", dataset)
	}
	if len(state.Issues) != 1 || state.Issues[0].Position != 3 {
		t.Fatalf("issues = %+v, want the void-of-void report", state.Issues)
	}
}

func TestTOOT28ImplementationDeterministicAndDoesNotMutateInput(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.add(toot28implDatasetB, "demo-000002", 200, "demo", 2, feed)
	retired := builder.retire(toot28implDatasetA, operator)
	builder.void(retired.Hash(), operator)
	builder.delete(toot28implDatasetB, operator)

	statuses := builder.statuses(1, 1, 2, 2, 3)
	before := make([]string, len(statuses))
	for i := range statuses {
		before[i] = string(statuses[i].Entry.Encode())
	}
	first := FoldLog(statuses)
	second := FoldLog(statuses)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("same input produced different states:\n%+v\n%+v", first, second)
	}
	for i := range statuses {
		if after := string(statuses[i].Entry.Encode()); after != before[i] {
			t.Fatalf("entry %d changed during fold", i+1)
		}
	}
}

func TestTOOT28ImplementationDatasetHasNoTimeField(t *testing.T) {
	typeOfDataset := reflect.TypeOf(Dataset{})
	for i := 0; i < typeOfDataset.NumField(); i++ {
		if name := strings.ToLower(typeOfDataset.Field(i).Name); strings.Contains(name, "time") {
			t.Fatalf("Dataset has a time field %q; timers belong to the store", typeOfDataset.Field(i).Name)
		}
	}
}

func TestTOOT28ImplementationLogAndStatusesAgree(t *testing.T) {
	feed, operator := toot28implFeedKey(t), toot28implOperatorKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.add(toot28implDatasetB, "demo-000002", 200, "demo", 2, feed)
	builder.retire(toot28implDatasetB, operator)

	statuses := builder.statuses(1, 1, 2)
	statuses[0].Ignored = true
	statuses[0].Reason = "junk"
	fromStatuses := FoldLog(statuses)
	fromLog := FoldLog(Log{Entries: builder.entries, EntryInfo: statuses})
	if !reflect.DeepEqual(fromStatuses, fromLog) {
		t.Fatalf("Log and statuses differ:\n%+v\n%+v", fromLog, fromStatuses)
	}

	fromReport := FoldLog(Log{
		Entries: builder.entries,
		Ignored: []IgnoredEntry{{Position: 1, Reason: "junk"}},
		Segments: []LogSegment{
			{Number: 1, FirstPosition: 1, Entries: builder.entries[:2]},
			{Number: 2, FirstPosition: 3, Entries: builder.entries[2:]},
		},
	})
	if !reflect.DeepEqual(fromStatuses, fromReport) {
		t.Fatalf("ignored report and status marks differ:\n%+v\n%+v", fromReport, fromStatuses)
	}
}

func TestTOOT28ImplementationExtraIgnoredMarks(t *testing.T) {
	feed := toot28implFeedKey(t)
	builder := newLocal28Builder(t)
	builder.add(toot28implDatasetA, "demo-000001", 100, "demo", 1, feed)
	builder.add(toot28implDatasetB, "demo-000002", 200, "demo", 2, feed)

	state := FoldLog(builder.entries, []IgnoredEntry{{Position: 1, Reason: "junk"}})
	if len(state.Datasets) != 1 || state.Datasets[0].DatasetID != toot28implDatasetB {
		t.Fatalf("datasets = %+v, want only B", state.Datasets)
	}
	if len(state.Ignored) != 1 || state.Ignored[0].Reason != "junk" {
		t.Fatalf("ignored = %+v", state.Ignored)
	}
}
