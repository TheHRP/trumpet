package follow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// loopClient counts and fails the operations the feed loop depends on.
type loopClient struct {
	swarm.FollowerClient

	mu          sync.Mutex
	stalled     bool
	seedErr     error
	metadataErr error
	putErr      error
	gets        int
	puts        map[string]int
	fetches     map[[20]byte]int
}

func (c *loopClient) set(change func(*loopClient)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

func (c *loopClient) GetMutable(ctx context.Context, key [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	c.mu.Lock()
	c.gets++
	stalled := c.stalled
	c.mu.Unlock()
	if stalled {
		<-ctx.Done()
		return nil, 0, [64]byte{}, ctx.Err()
	}
	return c.FollowerClient.GetMutable(ctx, key, salt)
}

func (c *loopClient) PutMutable(ctx context.Context, key [32]byte, salt []byte, sequence int64, value []byte, signature [64]byte) error {
	c.mu.Lock()
	err := c.putErr
	if err == nil {
		c.puts[string(key[:])+string(salt)]++
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return c.FollowerClient.PutMutable(ctx, key, salt, sequence, value, signature)
}

func (c *loopClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	c.mu.Lock()
	err := c.seedErr
	c.mu.Unlock()
	if err != nil {
		return swarm.Torrent{}, err
	}
	return c.FollowerClient.SeedTorrent(ctx, metadata, dir)
}

func (c *loopClient) Metadata(infoHash [20]byte) (swarm.Torrent, bool, error) {
	c.mu.Lock()
	err := c.metadataErr
	c.mu.Unlock()
	if err != nil {
		return swarm.Torrent{}, false, err
	}
	return c.FollowerClient.Metadata(infoHash)
}

func (c *loopClient) FetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	c.mu.Lock()
	err := c.metadataErr
	c.mu.Unlock()
	if err != nil {
		return swarm.Torrent{}, err
	}
	return c.FollowerClient.FetchMetadata(ctx, infoHash)
}

func (c *loopClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	c.mu.Lock()
	c.fetches[infoHash]++
	c.mu.Unlock()
	return c.FollowerClient.Fetch(ctx, infoHash, dir, files, progress)
}

func (c *loopClient) fetchCount(infoHash [20]byte) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fetches[infoHash]
}

// putCounts returns the sorted number of puts of each DHT item.
func (c *loopClient) putCounts() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := []int{}
	for _, n := range c.puts {
		counts = append(counts, n)
	}
	slices.Sort(counts)
	return counts
}

// restart closes the running client and returns a fresh follower on the same
// data directory.
func (f *fixture) restart(t *testing.T) (*Follower, *loopClient) {
	t.Helper()
	f.client.Close()
	f.client = f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.store.Root(), Port: 43002, IP: "127.0.0.2"})
	client := &loopClient{FollowerClient: f.client, puts: make(map[string]int), fetches: make(map[[20]byte]int)}
	opts := f.opts
	opts.Client = client
	follower, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	f.follow = follower
	return follower, client
}

// adoptOne publishes and adopts version 1, and returns its log entry, info
// hash and version directory.
func (f *fixture) adoptOne(t *testing.T) (index.Entry, [20]byte, string) {
	t.Helper()
	entry := f.entry(f.root.StatementID(), 1)
	infoHash := f.publish(f.versionDir(1), f.log(t, []index.Entry{entry}), 1)
	mustCheck(t, f.follow)
	return entry, infoHash, f.currentDir(t)
}

// publishTwo publishes version 2, which extends version 1.
func (f *fixture) publishTwo(t *testing.T, first index.Entry) [20]byte {
	t.Helper()
	copyTree(t, f.versionDir(1), f.versionDir(2))
	return f.publish(f.versionDir(2), f.log(t, []index.Entry{first}, []index.Entry{f.entry(first.Hash(), 2)}), 2)
}

// versionDir is the publisher's own working copy of one version.
func (f *fixture) versionDir(n int) string {
	return filepath.Join(f.sourceRoot, fmt.Sprintf("work-%d", n))
}

// stopSource stops the publisher serving the nth index it seeded.
func (f *fixture) stopSource(t *testing.T, infoHash [20]byte, n int) {
	t.Helper()
	if err := f.source.Release(infoHash, filepath.Join(f.sourceRoot, fmt.Sprintf("index-%d", n))); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) dropSidecars(t *testing.T, infoHash [20]byte) {
	t.Helper()
	current, err := f.store.IndexTorrentPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	version, err := f.store.IndexVersionTorrentPath(f.address.String(), infoHashText(infoHash))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{current, version} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) pointerPath(t *testing.T) string {
	t.Helper()
	path, err := f.store.CurrentIndexPath(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *fixture) requireOnlyVersion(t *testing.T, infoHash [20]byte) {
	t.Helper()
	versions, err := f.store.IndexVersionHashes(f.address.String())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{infoHashText(infoHash)}; !slices.Equal(versions, want) {
		t.Fatalf("versions on disk = %v, want %v", versions, want)
	}
	if current, _, err := f.store.ReadCurrentIndex(f.address.String()); err != nil || current != infoHashText(infoHash) {
		t.Fatalf("pointer = %q, %v; want %x", current, err, infoHash)
	}
}

func mustCheck(t *testing.T, follower *Follower) Result {
	t.Helper()
	result, err := follower.CheckOnce(context.Background())
	if err != nil {
		t.Fatalf("CheckOnce: %v", err)
	}
	return result
}

func requireHeld(t *testing.T, follower *Follower, infoHash [20]byte) {
	t.Helper()
	if _, held := follower.CurrentIndex(); !held || follower.heldInfoHash != infoHash {
		t.Fatalf("held = %v %x, want %x", held, follower.heldInfoHash, infoHash)
	}
}

// damageFile flips the first byte of a file and returns an undo function.
func damageFile(t *testing.T, path string) func() {
	t.Helper()
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	damaged := slices.Clone(original)
	damaged[0] ^= 0xff
	write := func(data []byte) {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(damaged)
	return func() { write(original) }
}

func (c *fakeClock) pending(d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, timer := range c.timers {
		if !timer.fired && timer.after == d {
			return true
		}
	}
	return false
}

// waitPending waits, without sleeping, until something waits d on the clock.
func (c *fakeClock) waitPending(t *testing.T, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !c.pending(d); runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatalf("nothing waits %v on the clock", d)
		}
	}
}

func TestRunFollowsTheFeedEveryThirtyMinutes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newFixture(t)
	first := f.entry(f.root.StatementID(), 1)
	firstHash := f.publish(f.versionDir(1), f.log(t, []index.Entry{first}), 1)
	follower, client := f.restart(t)
	var adopted [][20]byte
	follower.opts.OnEvent = func(event Event) {
		if event.Kind != EventIndexAdopted {
			t.Errorf("unexpected event %s: %s", event.Kind, event.Reason)
			return
		}
		adopted = append(adopted, event.InfoHash)
	}

	done := make(chan error, 1)
	go func() { done <- follower.Run(ctx) }()
	// Run waits on the clock again only after a whole check, so the state
	// below is settled.
	f.clock.waitPending(t, DefaultCheckInterval)
	f.requireOnlyVersion(t, firstHash)

	secondHash := f.publishTwo(t, first)
	client.set(func(c *loopClient) { c.gets = 0 })
	f.clock.Advance(DefaultCheckInterval - time.Second)
	if !f.clock.pending(DefaultCheckInterval) {
		t.Fatal("a check started before the interval ended")
	}
	f.clock.Advance(time.Second)
	f.clock.waitPending(t, DefaultCheckInterval)
	f.requireOnlyVersion(t, secondHash)
	client.set(func(c *loopClient) {
		// One operator item, two items for each of five trustees, one record.
		if c.gets != 18 {
			t.Errorf("one interval made %d lookups, want 18", c.gets)
		}
	})

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v", err)
	}
	if !slices.Equal(adopted, [][20]byte{firstHash, secondHash}) {
		t.Fatalf("adoption events = %x", adopted)
	}
}

func TestDHTOutageForThreeTicksThenRecovery(t *testing.T) {
	f := newFixture(t)
	first, firstHash, _ := f.adoptOne(t)
	var failed int
	f.follow.opts.OnEvent = func(event Event) {
		if event.Kind == EventCheckFailed {
			failed++
		}
	}
	outage := errors.New("DHT down")
	f.dht.SetFault(outage)
	for tick := 1; tick <= 3; tick++ {
		f.clock.Advance(DefaultCheckInterval)
		result, err := f.follow.CheckOnce(context.Background())
		if err == nil {
			t.Fatalf("tick %d: outage was not reported", tick)
		}
		if result.IndexInfoHash != firstHash || !f.follow.seeded {
			t.Fatalf("tick %d: held index was given up", tick)
		}
		if failed != tick {
			t.Fatalf("tick %d: %d check-failed events", tick, failed)
		}
	}
	f.verifyCurrent(t)

	f.dht.SetFault(nil)
	secondHash := f.publishTwo(t, first)
	f.clock.Advance(DefaultCheckInterval)
	if result := mustCheck(t, f.follow); !result.Adopted {
		t.Fatal("new version was not adopted after the outage")
	}
	f.requireOnlyVersion(t, secondHash)
}

func TestStalledDHTDoesNotStopTheCheck(t *testing.T) {
	f := newFixture(t)
	_, firstHash, _ := f.adoptOne(t)
	follower, client := f.restart(t)
	client.set(func(c *loopClient) { c.stalled = true })
	done := make(chan error, 1)
	go func() {
		_, err := follower.CheckOnce(context.Background())
		done <- err
	}()
	for stopped := false; !stopped; runtime.Gosched() {
		select {
		case err := <-done:
			if !errors.Is(err, ErrDHTTimeout) {
				t.Fatalf("error = %v, want ErrDHTTimeout", err)
			}
			stopped = true
		default:
			if f.clock.pending(DHTTimeout) {
				f.clock.Advance(DHTTimeout)
			}
		}
	}
	requireHeld(t, follower, firstHash)
	client.set(func(c *loopClient) { c.stalled = false })
	mustCheck(t, follower)
}

func TestRestartWithValidPointer(t *testing.T) {
	f := newFixture(t)
	_, infoHash, _ := f.adoptOne(t)
	// A restart must need neither the DHT nor a peer.
	f.source.Close()
	f.dht.SetFault(errors.New("DHT down"))
	follower, client := f.restart(t)
	if _, err := follower.CheckOnce(context.Background()); err == nil {
		t.Fatal("outage was not reported")
	}
	requireHeld(t, follower, infoHash)
	if !follower.seeded || client.fetchCount(infoHash) != 0 {
		t.Fatalf("seeded = %v, fetches = %d", follower.seeded, client.fetchCount(infoHash))
	}
}

func TestRestartWithStalePointer(t *testing.T) {
	f := newFixture(t)
	first, _, _ := f.adoptOne(t)
	secondHash := f.publishTwo(t, first)
	// A crash left part of the next version behind.
	leftover, err := f.store.IndexVersionDir(f.address.String(), infoHashText(secondHash))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, index.IndexRootFile), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	follower, _ := f.restart(t)
	if result := mustCheck(t, follower); !result.Adopted {
		t.Fatal("newer version was not adopted")
	}
	f.requireOnlyVersion(t, secondHash)
	f.verifyCurrent(t)
}

// The DHT record has moved on, so repair cannot wait for a record that names
// the damaged version.
func TestRestartRepairsDamagedVersionBeforeNewerOne(t *testing.T) {
	for name, damage := range map[string]func(*testing.T, string){
		"changed bytes": func(t *testing.T, dir string) { damageFile(t, filepath.Join(dir, "segments", "000001")) },
		"missing directory": func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			first, firstHash, dir := f.adoptOne(t)
			secondHash := f.publishTwo(t, first)
			damage(t, dir)
			follower, client := f.restart(t)
			var kinds []EventKind
			follower.opts.OnEvent = func(event Event) { kinds = append(kinds, event.Kind) }
			mustCheck(t, follower)
			if want := []EventKind{EventIndexRepaired, EventIndexAdopted}; !slices.Equal(kinds, want) {
				t.Fatalf("events = %v, want %v", kinds, want)
			}
			if client.fetchCount(firstHash) != 1 {
				t.Fatalf("damaged version fetched %d times, want 1", client.fetchCount(firstHash))
			}
			f.requireOnlyVersion(t, secondHash)
		})
	}
}

func TestDamagedVersionWithoutPeersIsKeptAndBlocksOthers(t *testing.T) {
	f := newFixture(t)
	first, firstHash, dir := f.adoptOne(t)
	f.publishTwo(t, first)
	f.stopSource(t, firstHash, 1)
	undo := damageFile(t, filepath.Join(dir, "segments", "000001"))
	follower, _ := f.restart(t)
	for range 2 {
		result, err := follower.CheckOnce(context.Background())
		if !errors.Is(err, ErrUnverifiedIndex) || !errors.Is(err, ErrHeldIndexDamaged) {
			t.Fatalf("error = %v, want damaged and unverified", err)
		}
		if result.Adopted || follower.hasHeld {
			t.Fatal("a damaged version was used or replaced by another history")
		}
		f.requireOnlyVersion(t, firstHash)
		f.clock.Advance(DefaultCheckInterval)
	}
	undo()
	if result := mustCheck(t, follower); !result.Adopted {
		t.Fatal("adoption did not resume after the version verified")
	}
}

func TestLostPointerRecoversTheLongestVersion(t *testing.T) {
	for name, lose := range map[string]func(string) error{
		"missing":   os.Remove,
		"malformed": func(path string) error { return os.WriteFile(path, []byte("not a pointer"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			first, firstHash, dir := f.adoptOne(t)
			saved := filepath.Join(t.TempDir(), "first")
			copyTree(t, dir, saved)
			secondHash := f.publishTwo(t, first)
			mustCheck(t, f.follow)
			copyTree(t, saved, dir)
			if err := lose(f.pointerPath(t)); err != nil {
				t.Fatal(err)
			}
			// The DHT is down, so only the disk can answer.
			f.dht.SetFault(errors.New("DHT down"))
			follower, client := f.restart(t)
			if _, err := follower.CheckOnce(context.Background()); err == nil {
				t.Fatal("outage was not reported")
			}
			requireHeld(t, follower, secondHash)
			f.requireOnlyVersion(t, secondHash)
			if client.fetchCount(firstHash)+client.fetchCount(secondHash) != 0 {
				t.Fatal("recovery downloaded a version that was on disk")
			}
		})
	}
}

func TestAmbiguousVersionsAreKeptAndBlockAdoption(t *testing.T) {
	f := newFixture(t)
	_, firstHash, firstDir := f.adoptOne(t)
	// A second valid index whose log does not extend the first.
	otherHash := f.publish(f.versionDir(3), f.log(t, []index.Entry{f.entry(f.root.StatementID(), 9)}), 2)
	otherDir, err := f.store.IndexVersionDir(f.address.String(), infoHashText(otherHash))
	if err != nil {
		t.Fatal(err)
	}
	copyTree(t, f.versionDir(3), otherDir)
	if err := os.Remove(f.pointerPath(t)); err != nil {
		t.Fatal(err)
	}
	follower, client := f.restart(t)
	for range 2 {
		result, err := follower.CheckOnce(context.Background())
		if !errors.Is(err, ErrAmbiguousIndex) || result.Adopted || follower.hasHeld {
			t.Fatalf("result = %+v, error = %v, want ErrAmbiguousIndex", result, err)
		}
		if client.fetchCount(otherHash) != 0 {
			t.Fatal("ambiguous state downloaded a candidate")
		}
		for _, dir := range []string{firstDir, otherDir} {
			if _, err := os.Stat(filepath.Join(dir, index.IndexRootFile)); err != nil {
				t.Fatalf("ambiguous version was removed: %v", err)
			}
		}
	}
	if _, found, err := f.store.ReadCurrentIndex(f.address.String()); found || err != nil {
		t.Fatalf("pointer was written: found=%v err=%v", found, err)
	}
	// Once a person removes one version, the other is recovered.
	if err := f.store.RemoveIndexVersion(f.address.String(), infoHashText(otherHash)); err != nil {
		t.Fatal(err)
	}
	if _, err := follower.CheckOnce(context.Background()); !errors.Is(err, ErrCandidateRejected) {
		t.Fatalf("error = %v, want the rewritten history rejected", err)
	}
	f.requireOnlyVersion(t, firstHash)
}

// A first download that a crash cut short has no pointer and no metadata. It
// must not stop a new follower.
func TestPartialFirstDownloadIsReplaced(t *testing.T) {
	f := newFixture(t)
	gone := fmt.Sprintf("%040x", 7)
	partial, err := f.store.IndexVersionDir(f.address.String(), gone)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(partial, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partial, index.IndexRootFile), f.root.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	_, infoHash, _ := f.adoptOne(t)
	f.requireOnlyVersion(t, infoHash)
}

func TestMetadataOutageDoesNotMakeAVersionHeld(t *testing.T) {
	f := newFixture(t)
	entry, infoHash, dir := f.adoptOne(t)
	f.dropSidecars(t, infoHash)
	if err := os.Remove(filepath.Join(f.store.Root(), "first-seen")); err != nil {
		t.Fatal(err)
	}
	follower, client := f.restart(t)
	client.set(func(c *loopClient) { c.metadataErr = errors.New("metadata offline") })
	follower.opts.FirstSeen = &memoryFirstSeen{}
	if _, err := follower.CheckOnce(context.Background()); !errors.Is(err, ErrUnverifiedIndex) {
		t.Fatalf("error = %v, want ErrUnverifiedIndex", err)
	}
	if _, held := follower.CurrentIndex(); held {
		t.Fatal("an unverified directory became the held index")
	}
	recorded := follower.opts.FirstSeen.(*memoryFirstSeen)
	if recorded.seen[entryFirstSeenKey(entry.Hash())] {
		t.Fatal("first-seen times were restored from an unverified directory")
	}
	if current, _, _ := f.store.ReadCurrentIndex(f.address.String()); current != infoHashText(infoHash) {
		t.Fatalf("pointer = %q", current)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}

	client.set(func(c *loopClient) { c.metadataErr = nil })
	mustCheck(t, follower)
	requireHeld(t, follower, infoHash)
	if client.fetchCount(infoHash) != 0 {
		t.Fatal("the payload was downloaded again")
	}
	if !recorded.seen[entryFirstSeenKey(entry.Hash())] {
		t.Fatal("first-seen times were not restored after verification")
	}
}

type memoryFirstSeen struct{ seen map[store.FirstSeenKey]bool }

func (m *memoryFirstSeen) RecordFirstSeenBatch(keys []store.FirstSeenKey, now time.Time) (map[store.FirstSeenKey]time.Time, error) {
	times := make(map[store.FirstSeenKey]time.Time)
	if m.seen == nil {
		m.seen = make(map[store.FirstSeenKey]bool)
	}
	for _, key := range keys {
		m.seen[key] = true
		times[key] = now
	}
	return times, nil
}

func TestTransientSeedFailureKeepsHeldState(t *testing.T) {
	f := newFixture(t)
	_, infoHash, dir := f.adoptOne(t)
	transient := errors.New("client busy")

	// At startup nothing is proven, so the version is neither used nor
	// downloaded again.
	follower, client := f.restart(t)
	client.set(func(c *loopClient) { c.seedErr = transient })
	if _, err := follower.CheckOnce(context.Background()); !errors.Is(err, transient) {
		t.Fatalf("error = %v, want the seed failure", err)
	}
	if follower.hasHeld || client.fetchCount(infoHash) != 0 {
		t.Fatalf("held = %v, fetches = %d after a transient failure", follower.hasHeld, client.fetchCount(infoHash))
	}
	client.set(func(c *loopClient) { c.seedErr = nil })
	mustCheck(t, follower)
	requireHeld(t, follower, infoHash)

	// While running, the verified index stays held.
	follower.seeded = false
	client.set(func(c *loopClient) { c.seedErr = transient })
	if _, err := follower.CheckOnce(context.Background()); !errors.Is(err, transient) {
		t.Fatalf("error = %v, want the seed failure", err)
	}
	requireHeld(t, follower, infoHash)

	// Proven damage does clear it, and the exact version is rebuilt.
	client.set(func(c *loopClient) { c.seedErr = nil })
	damageFile(t, filepath.Join(dir, "segments", "000001"))
	if result := mustCheck(t, follower); !result.Adopted || client.fetchCount(infoHash) != 1 {
		t.Fatalf("adopted = %v, fetches = %d after damage", result.Adopted, client.fetchCount(infoHash))
	}
	requireHeld(t, follower, infoHash)
	f.verifyCurrent(t)
}

func TestRepublishAtMostHourlyFromLastSuccess(t *testing.T) {
	f := newFixture(t)
	f.adoptOne(t)
	follower, client := f.restart(t)
	// The record, the root item and the operator's feed-key statement.
	check := func(when string, want ...int) {
		t.Helper()
		mustCheck(t, follower)
		if got := client.putCounts(); !slices.Equal(got, want) {
			t.Fatalf("%s: puts per item = %v, want %v", when, got, want)
		}
	}
	check("start", 1, 1, 1)
	f.clock.Advance(DefaultCheckInterval)
	check("30 minutes", 1, 1, 1)
	f.clock.Advance(DefaultCheckInterval)
	check("60 minutes", 2, 2, 2)

	// A failed put is retried at the next check, and the hour then runs from
	// that success.
	f.clock.Advance(RepublishInterval)
	var upkeep int
	follower.opts.OnEvent = func(event Event) {
		if event.Kind == EventUpkeepFailed {
			upkeep++
		}
	}
	client.set(func(c *loopClient) { c.putErr = errors.New("no storage node") })
	check("failed put", 2, 2, 2)
	if upkeep != 1 {
		t.Fatalf("%d upkeep events, want 1", upkeep)
	}
	client.set(func(c *loopClient) { c.putErr = nil })
	f.clock.Advance(DefaultCheckInterval)
	check("retry", 3, 3, 3)
	f.clock.Advance(DefaultCheckInterval)
	check("30 minutes after the retry", 3, 3, 3)

	f.clock.Advance(-24 * time.Hour)
	check("clock set back", 4, 4, 4)
}

func TestRepublishDuringSlowIndexDownload(t *testing.T) {
	for _, test := range []struct {
		name   string
		putErr error
		puts   []int
		failed int
	}{
		// Progress comes every fourth minute, so upkeep runs at 4, 36, 68 and
		// 100 minutes. Items put at the start are due at 68. The DHT refuses
		// the old record at 68 and 100, and gets the new one after adoption.
		{"puts work", nil, []int{2, 2, 4}, 0},
		// Failing puts are tried at 68, 100 and the end, not at every step.
		{"puts fail", errors.New("no storage node"), []int{1, 1, 1}, 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			first, _, _ := f.adoptOne(t)
			follower, client := f.restart(t)
			mustCheck(t, follower)
			f.publishTwo(t, first)
			second := f.entry(first.Hash(), 2)
			client.set(func(c *loopClient) { c.putErr = test.putErr })
			var failed int
			var adopted time.Time
			follower.opts.OnEvent = func(event Event) {
				switch event.Kind {
				case EventUpkeepFailed:
					failed++
				case EventIndexAdopted:
					adopted = event.Time
				}
			}

			var steps []int64
			for minute := int64(1); minute <= 125; minute++ {
				steps = append(steps, minute/4*indexProgressStep)
			}
			follower.opts.Client = &progressClient{FollowerClient: client, clock: f.clock, steps: steps, wait: 100 * time.Millisecond}
			mustCheck(t, follower)

			if got := client.putCounts(); !slices.Equal(got, test.puts) || failed != test.failed {
				t.Fatalf("puts per item = %v, failed rounds = %d, want %v and %d", got, failed, test.puts, test.failed)
			}
			// What the download brought is dated when it ended.
			seen, _, err := f.store.FirstSeen(store.FirstSeenEntry, second.Hash())
			if want := f.clock.Now(); err != nil || !seen.Equal(want) || !adopted.Equal(want) {
				t.Fatalf("entry first seen at %v, %v, adopted at %v, want %v", seen, err, adopted, want)
			}
		})
	}
}

func TestCheckTimeMovesOnAfterSlowRepair(t *testing.T) {
	f := newFixture(t)
	_, _, dir := f.adoptOne(t)
	damageFile(t, filepath.Join(dir, "segments", "000001"))
	follower, client := f.restart(t)
	follower.opts.Client = &progressClient{FollowerClient: client, clock: f.clock, steps: []int64{0, 0, 0}}
	var repaired time.Time
	follower.opts.OnEvent = func(event Event) {
		if event.Kind == EventIndexRepaired {
			repaired = event.Time
		}
	}
	mustCheck(t, follower)
	if want := f.clock.Now(); !repaired.Equal(want) {
		t.Fatalf("repaired at %v, want %v, when the download ended", repaired, want)
	}
}

func TestSupersededStatementIsNotRepublished(t *testing.T) {
	f := newFixture(t)
	first, _, _ := f.adoptOne(t)
	var old feed.StatementItem
	for _, item := range f.follow.statementItems {
		old = item
	}
	if !f.follow.mayRepublish(old) {
		t.Fatal("current feed-key statement is not re-put")
	}
	f.putRotation(first.Hash())
	mustCheck(t, f.follow)
	if f.follow.mayRepublish(old) {
		t.Fatal("a superseded statement is still re-put")
	}
	if len(f.follow.statementItems) != 1 {
		t.Fatalf("%d statement items, want 1", len(f.follow.statementItems))
	}
	for _, item := range f.follow.statementItems {
		if !f.follow.mayRepublish(item) {
			t.Fatal("the new feed-key statement is not re-put")
		}
	}
	stranger, err := keys.NewFeedKeyStatement(f.root.StatementID(), 1, f.root.StatementID(), f.trustees[0].PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if f.follow.mayRepublish(feed.StatementItem{Statement: stranger}) {
		t.Fatal("a statement outside key history is re-put")
	}
}

func TestRejectedCandidateIsReportedOnceAndNotFetchedAgain(t *testing.T) {
	f := newFixture(t)
	_, firstHash, _ := f.adoptOne(t)
	follower, client := f.restart(t)
	var kinds []EventKind
	follower.opts.OnEvent = func(event Event) { kinds = append(kinds, event.Kind) }
	badHash := f.publish(f.versionDir(3), f.log(t, []index.Entry{f.entry(f.root.StatementID(), 3)}), 2)
	for tick := range 4 {
		result, err := follower.CheckOnce(context.Background())
		if !result.Rejected || (tick == 0) != errors.Is(err, ErrCandidateRejected) {
			t.Fatalf("tick %d: rejected = %v, error = %v", tick, result.Rejected, err)
		}
		f.clock.Advance(DefaultCheckInterval)
	}
	if client.fetchCount(badHash) != 1 {
		t.Fatalf("rejected candidate fetched %d times, want 1", client.fetchCount(badHash))
	}
	if want := []EventKind{EventCandidateRejected}; !slices.Equal(kinds, want) {
		t.Fatalf("events = %v, want %v", kinds, want)
	}
	f.requireOnlyVersion(t, firstHash)
}

func TestCleanupRemovesLeftoversOnly(t *testing.T) {
	f := newFixture(t)
	_, infoHash, dir := f.adoptOne(t)
	area := filepath.Dir(dir)
	gone, held := fmt.Sprintf("%040x", 7), infoHashText(infoHash)
	for _, name := range []string{gone, ".scratch-" + gone, ".previous-" + held, "volunteer-notes"} {
		if err := os.MkdirAll(filepath.Join(area, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(area, fmt.Sprintf("%040x.torrent", 8)), []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	follower, _ := f.restart(t)
	mustCheck(t, follower)
	entries, err := os.ReadDir(area)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	want := []string{held, held + ".torrent", "current", "volunteer-notes"}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("index area = %v, want %v", names, want)
	}
}

// vanishClient deletes the data directory during or just after a download.
type vanishClient struct {
	*loopClient
	duringFetch func()
	afterFetch  func()
}

func (c *vanishClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	if c.duringFetch == nil {
		return c.loopClient.Fetch(ctx, infoHash, dir, files, progress)
	}
	c.duringFetch()
	progress(swarm.FetchProgress{BytesTotal: 1})
	if ctx.Err() == nil {
		// The BitTorrent library would now recreate the folder.
		return os.MkdirAll(dir, 0o700)
	}
	return ctx.Err()
}

func (c *vanishClient) Verify(ctx context.Context, infoHash [20]byte) ([]int, error) {
	if c.afterFetch == nil {
		return c.loopClient.Verify(ctx, infoHash)
	}
	c.afterFetch()
	return nil, errors.New("files are gone")
}

func TestRunStopsWhenTheDataDirectoryDisappears(t *testing.T) {
	for _, when := range []string{"between checks", "during a download", "after a download"} {
		t.Run(when, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			f := newFixture(t)
			first, _, _ := f.adoptOne(t)
			follower, loop := f.restart(t)
			client := &vanishClient{loopClient: loop}
			follower.opts.Client = client

			done := make(chan error, 1)
			go func() { done <- follower.Run(ctx) }()
			f.clock.waitPending(t, DefaultCheckInterval)

			f.publishTwo(t, first)
			vanish := func() {
				if err := os.RemoveAll(f.store.Root()); err != nil {
					t.Error(err)
				}
			}
			switch when {
			case "between checks":
				vanish()
			case "during a download":
				client.duringFetch = vanish
			case "after a download":
				client.afterFetch = vanish
			}
			f.clock.Advance(DefaultCheckInterval)
			if err := <-done; !errors.Is(err, store.ErrDirectoryGone) {
				t.Fatalf("Run returned %v, want ErrDirectoryGone", err)
			}
			if _, err := os.Lstat(f.store.Root()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the data directory was recreated: %v", err)
			}
		})
	}
}
