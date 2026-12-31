//go:build e2e

package e2e

import (
	"crypto/sha256"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
)

// A second `trumpet follow` hands its feed to the one that runs on the same data
// directory. That holds both feeds, and keeps a dataset that only one of them
// deletes.
func TestTwoFeeds(t *testing.T) {
	w := newWorld(t)
	w.step("two archives that both hold one collection")
	const collectionC = "maps"
	first, second := newArchive(w, "first"), newArchive(w, "second")
	first.write(collectionA, smallFile, 200_000)
	second.write(collectionC, "north.bin", megabyte)
	for _, a := range []*archive{first, second} {
		a.write(collectionB, "box-1.bin", megabyte)
	}
	first.publishFirst(collectionA)
	second.publishFirst(collectionC)
	listed := first.datasets()
	all := append(slices.Clone(listed), newDatasets(second.datasets(), listed)...)
	shared := listed[slices.IndexFunc(listed, func(d index.Dataset) bool { return d.Collection == collectionB })].DatasetID
	if !slices.ContainsFunc(second.datasets(), func(d index.Dataset) bool { return d.DatasetID == shared }) {
		t.Fatalf("the second feed does not list %s", shared)
	}
	seeder := first.seed("first archive", "publish", "--seed-only")
	second.seed("second archive", "publish", "--seed-only")

	w.step("one client, then the second command")
	f := w.follow(first, "client", "200G", place.ClientID(sha256.Sum256([]byte("TOOT-125"))))
	w.wait("the client to follow the first feed", time.Minute, func() string {
		if _, groups := f.find(`^following the feed`); groups == nil {
			return "its report"
		}
		return ""
	})
	output := w.run("follow", second.address, "--space", "100G", "--data-dir", f.dir)
	for _, want := range []string{"feed: " + second.address, "for second.", "the running client follows the feed with a budget of 100000000 bytes"} {
		if !strings.Contains(output, want) {
			t.Fatalf("the second command does not say %q:\n%s", want, output)
		}
	}
	w.wait("the datasets of both feeds", 2*time.Minute, func() string { return compareHeld(f, all, "") })

	w.step("the first feed deletes the dataset that both list, and one of its own")
	own := listed[slices.IndexFunc(listed, func(d index.Dataset) bool { return d.Collection == collectionA })].DatasetID
	w.interrupt(seeder)
	head := first.key("head.txt")
	w.run("publish", "--export-head", head, "--work-dir", first.work)
	entries := []string{first.key("shared.entry"), first.key("own.entry")}
	w.run("keys", "entry", "delete", "--dataset", shared, "--head", head, "--key", first.key("operator.key"), "--out", entries[0])
	w.run("keys", "entry", "delete", "--dataset", own, "--head", head, "--key", first.key("operator.key"), "--out", entries[1], "--previous", entries[0])
	first.seed("first archive, version 2", append([]string{"publish", "--append"}, entries...)...)
	// Both deletes come in one index, so one plan decides about both datasets.
	w.wait("the quarantine of the first feed's own dataset", 2*time.Minute, func() string {
		if exists(f.dir, own) || !exists(f.dir, "quarantine", own) {
			return own
		}
		return ""
	})
	if !exists(f.dir, shared) {
		t.Fatal("the dataset that the second feed still lists is gone")
	}
	if _, groups := f.find(`dataset stopped: ` + shared); groups != nil {
		t.Fatalf("the client says %q", groups[0])
	}
	w.interrupt(f.process)
}
