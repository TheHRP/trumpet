package follow

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// fork publishes a fork of the feed whose index is in oldDir, in the same swarm,
// and returns it as a feed of its own with the same volunteer. own adds the
// fork's entries after the cutoff.
func (f *fixture) fork(oldDir, cutoff string, own ...func(previous string, feedKey, operator keys.Key) (index.Entry, error)) *fixture {
	f.t.Helper()
	check := func(err error) {
		f.t.Helper()
		if err != nil {
			f.t.Fatal(err)
		}
	}
	key := func(role string) keys.Key {
		seed := sha256.Sum256([]byte("trumpet TOOT-75 test: " + role + " of a fork of " + f.root.StatementID()))
		key, err := keys.NewFromSeed(seed[:])
		check(err)
		return key
	}
	adoption, err := index.Adopt(oldDir, cutoff, f.clock.Now())
	check(err)
	b := *f
	b.operator, b.feedKey, b.policy = key("operator"), key("feed key"), []byte("The fork carries public-domain works only.\n")
	b.hint = b.feedKey
	policy := sha256.Sum256(b.policy)
	trustees := []ed25519.PublicKey{key("trustee 1").PublicKey(), key("trustee 2").PublicKey(), key("trustee 3").PublicKey()}
	b.root, err = keys.NewForkRootStatement(trustees, b.operator.PublicKey(), "open", policy[:], adoption.Names)
	check(err)
	b.address, err = keys.NewFeedAddress(b.root.Bytes(), b.feedKey.PublicKey())
	check(err)
	b.statement, err = keys.NewFeedKeyStatement(b.root.StatementID(), 1, b.root.StatementID(), b.feedKey.PublicKey())
	check(err)
	b.statement = b.statement.AddSignature(b.operator)

	b.sourceRoot = filepath.Join(f.sourceRoot, "fork")
	dir := filepath.Join(b.sourceRoot, "work")
	statements := []keys.Statement{b.statement}
	written, err := index.WriteDirectoryResult(dir, b.root, statements, b.policy, adoption.Segments, adoption.Feeds)
	check(err)
	b.putBootstrap(context.Background())
	b.publishWritten(dir, written, 1)
	if len(own) > 0 {
		var entries []index.Entry
		for _, make := range own {
			entry, err := make(cutoff, b.feedKey, b.operator)
			check(err)
			entries = append(entries, entry)
			cutoff = entry.Hash()
		}
		written, err = index.WriteDirectoryResult(dir, b.root, statements, b.policy, entries)
		check(err)
		b.publishWritten(dir, written, 2)
	}
	b.opts.Address = b.address.String()
	b.follow, err = New(b.opts)
	check(err)
	return &b
}

// runUntil runs a follower until OnEvent has reported done and the loop waits,
// and returns every event.
func (f *fixture) runUntil(done func(Event) bool) []Event {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	reported := make(chan Event, 1000)
	f.follow.opts.OnEvent = func(event Event) { reported <- event }
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = f.follow.Run(ctx)
	}()
	defer func() {
		cancel()
		<-ended
	}()
	var events []Event
	for {
		select {
		case event := <-reported:
			if events = append(events, event); done(event) {
				return events
			}
		case <-time.After(30 * time.Second):
			f.t.Fatalf("not done after %+v", events)
		}
	}
}

func eventIDs(events []Event, kind EventKind) []string {
	var ids []string
	for _, event := range events {
		if event.Kind == kind {
			ids = append(ids, event.DatasetID)
		}
	}
	slices.Sort(ids)
	return ids
}

// listFiles returns the size and time of every file in a folder of the data
// directory, by its path there. A file that was written again differs.
func listFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, name)
		files[filepath.ToSlash(relative)] = info.ModTime().String() + " " + info.Mode().String()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestFollowAForkOfAHeldFeed is the whole path: a volunteer of feed A holds three
// datasets, A's operator key deletes one, and the volunteer moves to the fork B,
// which lists it. Then only B is followed, for more than 30 days.
func TestFollowAForkOfAHeldFeed(t *testing.T) {
	f := newOrderFixture(t, 3)
	a := f.keys
	source := a.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.root, Port: 43009, IP: "127.0.0.9"})
	seed := func(d index.Dataset) {
		_, err := source.Seed(context.Background(), filepath.Join(f.root, d.Name), holdPiece)
		f.check(err)
	}
	for _, d := range f.datasets {
		seed(d)
	}
	ids := idsOf(f.datasets)
	deleted, onlyOld := ids[0], ids[2]
	// The fork adopts the first two adds. The third dataset stays only in A.
	cutoff := f.entries[1].Hash()
	a.follow.opts.Hold = &HoldOptions{ClientID: place.ClientID{7}, Budget: 1_000_000}
	a.opts.Hold = a.follow.opts.Hold

	a.publish(a.versionDir(1), a.log(t, f.entries[:2], f.entries[2:]), 1)
	count := 0
	a.runUntil(func(event Event) bool {
		if event.Kind == EventDatasetCompleted {
			count++
		}
		return count == 3
	})
	firstSeen := a.clock.Now()

	// Day 10: the delete arrives.
	a.clock.Advance(10 * day)
	f.delete(deleted)
	copyTree(t, a.versionDir(1), a.versionDir(2))
	a.publish(a.versionDir(2), a.log(t, f.entries[:2], f.entries[2:3], f.entries[3:]), 2)
	a.follow, _ = a.reopen(t)
	a.runUntil(func(event Event) bool { return event.Kind == EventDatasetQuarantined })
	quarantine, err := a.store.QuarantineDir(deleted)
	f.check(err)
	if _, err := os.Stat(quarantine); err != nil {
		t.Fatal(err)
	}

	b := a.fork(a.versionDir(2), cutoff)
	b.follow, b.client = b.reopen(t)
	before := listFiles(t, b.store.Root())
	if _, err := b.follow.CheckOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	segment := "segments/000001"
	if got := indexFile(t, b, segment); got != indexFile(t, a, segment) {
		t.Errorf("the adopted segment differs")
	}
	check, isFork, err := b.follow.CheckFork()
	f.check(err)
	if !isFork || check.Result != index.ForkMatches || !check.CutoffSeen.Equal(firstSeen) || len(check.Left) != 2 || check.Left[1].Entry.DatasetID != deleted {
		t.Fatalf("fork = %v, check = %+v", isFork, check)
	}

	// All three are held once the restored one has passed its piece check. A
	// summary comes with each feed check.
	allHeld := func(event Event) bool {
		if event.Kind != EventHoldSummary || event.Hold.Held == 3 {
			return event.Kind == EventHoldSummary
		}
		b.clock.waitPending(t, DefaultCheckInterval)
		b.clock.Advance(DefaultCheckInterval)
		return false
	}
	events := b.runUntil(allHeld)
	if got := eventIDs(events, EventDatasetRestored); !slices.Equal(got, []string{deleted}) {
		t.Errorf("restored %v, want %s", got, deleted)
	}
	for _, id := range ids {
		if n := b.client.PiecesFetched(datasetInfoHash(id)); n != 0 {
			t.Errorf("%d pieces of %s were downloaded, although it was on disk", n, id)
		}
	}

	// More than 30 days after the delete, the fork still lists the dataset.
	b.clock.Advance(31 * day)
	b.follow, b.client = b.reopen(t)
	events = b.runUntil(allHeld)
	if got := eventIDs(events, EventDatasetErased); len(got) != 0 {
		t.Errorf("erased %v", got)
	}
	// Nothing left the disk, and no dataset file was written again: the ones
	// only A listed are where they were.
	after := listFiles(t, b.store.Root())
	for name, info := range before {
		moved := strings.TrimPrefix(name, "quarantine/")
		if !strings.HasPrefix(moved, onlyOld) && !strings.HasPrefix(moved, ids[0]) && !strings.HasPrefix(moved, ids[1]) {
			continue
		}
		if after[moved] != info {
			t.Errorf("%s: %q before the fork, %q after", name, info, after[moved])
		}
	}
	if metadata, known, _ := b.client.Metadata(datasetInfoHash(onlyOld)); known {
		t.Errorf("a dataset only the old feed lists is seeded: %v", metadata.InfoHash)
	}
}

func indexFile(t *testing.T, f *fixture, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.currentDir(t), filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// reopen starts the feed's follower again on a new client.
func (f *fixture) reopen(t *testing.T) (*Follower, *swarm.FakeClient) {
	t.Helper()
	f.client.Close()
	client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.store.Root(), Port: 43002, IP: "127.0.0.2"})
	f.client, f.opts.Client = client, client
	follower, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	return follower, client
}

// A fork's index reuses the old feed's whole segments from disk.
func TestAForksIndexReusesTheOldSegments(t *testing.T) {
	a := newFixture(t)
	var first, second []index.Entry
	previous := a.root.StatementID()
	for n := range 3000 {
		entry := a.entry(previous, n+1)
		previous = entry.Hash()
		first = append(first, entry)
	}
	second = append(second, a.entry(previous, 4000))
	a.publish(a.versionDir(1), a.log(t, first, second), 1)
	if _, err := a.follow.CheckOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	withCopy := a.fork(a.versionDir(1), previous)
	hash := indexHash(t, withCopy)
	total := withCopy.client.PiecesFetched(hash)

	// The same fork on a volunteer with an empty data directory.
	follower, client, _ := withCopy.newPeer(t, 43005)
	if _, err := follower.CheckOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if all := client.PiecesFetched(hash); total >= all {
		t.Errorf("%d index pieces were downloaded with the old index on disk, %d without", total, all)
	}
}

func indexHash(t *testing.T, f *fixture) [20]byte {
	t.Helper()
	result, err := f.follow.CheckOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return result.IndexInfoHash
}

// The wanted set is a matter of the client ID, the dataset IDs and the budget,
// so a fork that lists the same datasets wants the same ones, and a shared
// dataset counts in full against the fork's own budget.
func TestAForkWantsTheSameDatasets(t *testing.T) {
	f := newOrderFixture(t, 5)
	v := f.volunteer(3, roomForTwo)
	v.apply(f)
	wanted := maps.Clone(v.holder.wanted)
	use := func() map[string]int64 {
		usage, err := v.store.DiskUsage()
		f.check(err)
		return usage.Datasets
	}
	used := use()
	if len(wanted) == 0 || len(wanted) == 5 {
		t.Fatalf("wanted = %v, want some of the five", wanted)
	}

	dir := filepath.Join(t.TempDir(), "old")
	f.keys.writeIndex(dir, f.log())
	b := f.keys.fork(dir, f.head())
	result, err := b.follow.CheckOnce(context.Background())
	f.check(err)
	log, ok := newHeldLog(result.Log, f.clock.Now())
	if !ok {
		t.Fatal("the fork's log is not authorized")
	}
	log.outdated = func() bool { return false }
	v.restart()
	v.holder.check(context.Background(), log)
	v.settle()
	if !maps.Equal(v.holder.wanted, wanted) {
		t.Errorf("wanted = %v in the fork, %v in the old feed", v.holder.wanted, wanted)
	}
	if got := v.summary(); !maps.Equal(use(), used) || got.Used < int64(len(used))*holdSize || len(v.client.fetched) != 0 {
		t.Errorf("summary = %+v; datasets on disk %v, were %v; fetched %v", got, use(), used, v.client.fetched)
	}
}

func TestCheckForkOnThisClientsEvidence(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, f *fixture, want index.ForkResult) index.ForkCheck {
		t.Helper()
		if _, err := f.follow.CheckOnce(ctx); err != nil {
			t.Fatal(err)
		}
		got, isFork, err := f.follow.CheckFork()
		if err != nil || !isFork || got.Result != want {
			t.Fatalf("check = %+v, %v, %v; want result %d", got, isFork, err, want)
		}
		return got
	}
	// oldFeed publishes two entries, and the volunteer follows it when held.
	oldFeed := func(t *testing.T, held bool) (*fixture, []index.Entry) {
		a := newFixture(t)
		one := a.entry(a.root.StatementID(), 1)
		two := a.entry(one.Hash(), 2)
		a.publish(a.versionDir(1), a.log(t, []index.Entry{one, two}), 1)
		if held {
			if _, err := a.follow.CheckOnce(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if _, isFork, err := a.follow.CheckFork(); isFork || err != nil {
			t.Fatalf("a feed that is no fork: %v, %v", isFork, err)
		}
		a.clock.Advance(time.Hour)
		return a, []index.Entry{one, two}
	}
	feedDir := func(t *testing.T, f *fixture) string {
		dir, err := f.store.FeedDir(f.address.String())
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}

	t.Run("a new volunteer", func(t *testing.T) {
		a, entries := oldFeed(t, false)
		a.opts.Hold = &HoldOptions{Budget: 1_000_000}
		b := a.fork(a.versionDir(1), entries[1].Hash())
		check(t, b, index.ForkUnknown)
		// Following the fork records its entries as seen. A later start must
		// not take that for a history of the old feed.
		// That holds with a clock that was set back in between, too.
		b.clock.Advance(-day)
		b.runUntil(func(event Event) bool { return event.Kind == EventHoldSummary })
		b.clock.Advance(day)
		if _, seen, err := b.store.FirstSeen(store.FirstSeenEntry, entries[1].Hash()); !seen || err != nil {
			t.Fatalf("a followed fork's entry has a first-seen time: %v, %v", seen, err)
		}
		b.clock.Advance(day)
		b.follow, b.client = b.reopen(t)
		check(t, b, index.ForkUnknown)
	})
	t.Run("the command that asked for the fork has gone", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		longer := filepath.Join(t.TempDir(), "longer")
		three := a.entry(entries[1].Hash(), 3)
		a.writeIndex(longer, a.log(t, entries, []index.Entry{three}))
		b := a.fork(longer, three.Hash())
		if _, err := b.follow.CheckOnce(ctx); err != nil {
			t.Fatal(err)
		}
		read := func() string {
			data, err := os.ReadFile(filepath.Join(b.store.Root(), "first-seen"))
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		before, gone := read(), errors.New("gone")
		err := b.follow.StartFollowing(func() error {
			if !strings.Contains(read(), three.Hash()) {
				t.Error("accepted before the times were recorded")
			}
			return gone
		})
		if !errors.Is(err, gone) || read() != before {
			t.Errorf("err = %v; first-seen:\n%s\nwant:\n%s", err, read(), before)
		}
		if _, seen, err := b.store.FirstSeen(store.FirstSeenEntry, three.Hash()); seen || err != nil {
			t.Errorf("an entry of the fork still has a time: %v, %v", seen, err)
		}
	})
	t.Run("the old feed's folder is gone", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		if err := os.RemoveAll(feedDir(t, a)); err != nil {
			t.Fatal(err)
		}
		b := a.fork(a.versionDir(1), entries[1].Hash())
		if got := check(t, b, index.ForkSeenOnly); !got.CutoffSeen.Equal(a.clock.Now().Add(-time.Hour)) {
			t.Errorf("cutoff first seen %v", got.CutoffSeen)
		}
	})
	for name, want := range map[string]index.ForkResult{
		"the old feed's log is damaged":                     index.ForkSeenOnly,
		"the old feed's log is damaged and first-seen lost": index.ForkUnreadable,
	} {
		t.Run(name, func(t *testing.T) {
			a, entries := oldFeed(t, true)
			if err := os.WriteFile(filepath.Join(a.currentDir(t), "segments", "000001"), []byte("damaged\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if want == index.ForkUnreadable {
				if err := os.Remove(filepath.Join(a.store.Root(), "first-seen")); err != nil {
					t.Fatal(err)
				}
			}
			got := check(t, a.fork(a.versionDir(1), entries[1].Hash()), want)
			if got.Err == nil || got.Result.Refused() != (want == index.ForkUnreadable) {
				t.Errorf("check = %+v", got)
			}
		})
	}
	t.Run("a line of the old feed's log is damaged", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		statement := filepath.Join(a.currentDir(t), filepath.FromSlash(index.KeyStatementPath(a.statement)))
		data, err := os.ReadFile(statement)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statement, append(data, "signature x\n"...), 0o600); err != nil {
			t.Fatal(err)
		}
		check(t, a.fork(a.versionDir(1), entries[1].Hash()), index.ForkSeenOnly)
	})
	t.Run("a file in the place of the old feed's folder", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		dir := feedDir(t, a)
		if err := errors.Join(os.RemoveAll(dir), os.WriteFile(dir, nil, 0o600), os.Remove(filepath.Join(a.store.Root(), "first-seen"))); err != nil {
			t.Fatal(err)
		}
		check(t, a.fork(a.versionDir(1), entries[1].Hash()), index.ForkUnreadable)
	})
	t.Run("a file was added to the old feed's index", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		three := a.entry(entries[1].Hash(), 3)
		longer := filepath.Join(t.TempDir(), "longer")
		a.writeIndex(longer, a.log(t, entries, []index.Entry{three}))
		added, err := os.ReadFile(filepath.Join(longer, "segments", "000002"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(a.currentDir(t), "segments", "000002"), added, 0o600); err != nil {
			t.Fatal(err)
		}
		check(t, a.fork(longer, three.Hash()), index.ForkUnreadable)
	})
	t.Run("the old feed's torrent metadata is lost", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		old, err := a.follow.CheckOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		a.dropSidecars(t, old.IndexInfoHash)
		b := a.fork(a.versionDir(1), entries[1].Hash())
		b.follow, b.client = b.reopen(t)
		check(t, b, index.ForkSeenOnly)
	})
	t.Run("two copies of the old feed", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		// The same feed under an address with another feed key hint. That copy
		// is newer, so the older one must not decide.
		three := a.entry(entries[1].Hash(), 3)
		copyTree(t, a.versionDir(1), a.versionDir(2))
		a.publish(a.versionDir(2), a.log(t, entries, []index.Entry{three}), 2)
		address, err := keys.NewFeedAddress(a.root.Bytes(), a.operator.PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		newer := *a
		newer.address, newer.opts.Address = address, address.String()
		newer.hint = a.operator
		newer.putBootstrap(ctx)
		newer.follow, newer.client = newer.reopen(t)
		if _, err := newer.follow.CheckOnce(ctx); err != nil {
			t.Fatal(err)
		}
		a.opts.Client = newer.client
		a.client = newer.client
		if got := check(t, a.fork(a.versionDir(2), three.Hash()), index.ForkMatches); len(got.New) != 0 {
			t.Errorf("new = %+v", got.New)
		}
	})
	t.Run("a refused fork vouches for no other fork", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		if err := os.WriteFile(filepath.Join(a.currentDir(t), "segments", "000001"), []byte("damaged\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(a.store.Root(), "first-seen")); err != nil {
			t.Fatal(err)
		}
		first := a.fork(a.versionDir(1), entries[1].Hash())
		check(t, first, index.ForkUnreadable)
		if _, seen, _ := a.store.FirstSeen(store.FirstSeenEntry, entries[1].Hash()); seen {
			t.Error("a fork that is only checked records when its entries were seen")
		}
		a.clock.Advance(time.Hour)
		second := first.fork(filepath.Join(first.sourceRoot, "work"), entries[1].Hash())
		if got := check(t, second, index.ForkUnreadable); got.OldFeed != a.root.StatementID() {
			t.Errorf("check = %+v", got)
		}
	})
	t.Run("rewritten history", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		rewritten := filepath.Join(t.TempDir(), "rewritten")
		a.writeIndex(rewritten, a.log(t, []index.Entry{entries[0], a.entry(entries[0].Hash(), 9)}))
		old, err := index.VerifyDirectoryRoot(rewritten, a.clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		held := listFiles(t, feedDir(t, a))
		b := a.fork(rewritten, old.Head)
		got := check(t, b, index.ForkLogDiffers)
		if !got.Result.Refused() || got.Difference.Held.Position != 2 {
			t.Errorf("check = %+v", got)
		}
		if after := listFiles(t, feedDir(t, a)); !maps.Equal(after, held) {
			t.Errorf("the old feed's folder changed: %v, was %v", after, held)
		}
	})
	t.Run("the client was behind", func(t *testing.T) {
		a, entries := oldFeed(t, true)
		longer := filepath.Join(t.TempDir(), "longer")
		three := a.entry(entries[1].Hash(), 3)
		a.writeIndex(longer, a.log(t, append(slices.Clone(entries), three)))
		if got := check(t, a.fork(longer, three.Hash()), index.ForkAhead); len(got.New) != 1 {
			t.Errorf("new = %+v", got.New)
		}
	})
}

// The fork's keys are applied to a held log again whenever they change. The
// adopted entries, signed by the old feed's keys, must keep their effect then,
// and so must one-shot copies for retrieve, rebuild and survey.
func TestAForksHeldLogKeepsTheAdoptedEntries(t *testing.T) {
	a := newFixture(t)
	one := a.entry(a.root.StatementID(), 1)
	a.publish(a.versionDir(1), a.log(t, []index.Entry{one}), 1)
	b := a.fork(a.versionDir(1), one.Hash(), func(previous string, feedKey, _ keys.Key) (index.Entry, error) {
		return index.NewAdd(previous, strings.Repeat("ab", 20), "own-000001", 1000, "own", 1, feedKey)
	}, func(previous string, _, operator keys.Key) (index.Entry, error) {
		return index.NewDelete(previous, one.DatasetID, operator)
	})
	want := func(log index.Log) {
		t.Helper()
		state := index.FoldLog(log)
		deleted, _ := state.Dataset(one.DatasetID)
		if len(log.Entries) != 3 || len(log.Ignored) != 0 || deleted.Status != index.StatusDeleted {
			t.Fatalf("%d entries, ignored %v, dataset %+v", len(log.Entries), log.Ignored, deleted)
		}
	}
	result, err := b.follow.CheckOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want(result.Log)
	peer, _, _ := b.newPeer(t, 43006)
	copied, err := peer.FetchOnce(context.Background(), filepath.Join(t.TempDir(), "copy"))
	if err != nil {
		t.Fatal(err)
	}
	want(copied.Log)
}

func TestForkIndexLayout(t *testing.T) {
	statement := "key-statements/1-" + strings.Repeat("a", 52) + ".txt"
	deepest := strings.Repeat("adopted/", index.MaxAdoptedDepth)
	for name, want := range map[string]bool{
		"adopted/root.txt": true, "adopted/" + statement: true, "adopted/adopted/root.txt": true, deepest + statement: true,
		"adopted/" + deepest + "root.txt": false, "adopted/policy.txt": false, "adopted/segments/000001": false,
		"adopted/padding/1-1": false, "adopted/": false, "adopted": false, "adopted/other": false, "segments/000001/x": false,
	} {
		if got := validIndexLayoutPath(name); got != want {
			t.Errorf("validIndexLayoutPath(%q) = %v, want %v", name, got, want)
		}
	}
}
