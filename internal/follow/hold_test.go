package follow

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	holdPiece = 1024
	holdSize  = 10 * holdPiece
	// Room for every dataset, and for two of them with the reserve and the
	// client's own files.
	roomForAll = 200_000
	roomForTwo = 30_000
)

// holdFixture is an archive's client that seeds tiny datasets.
type holdFixture struct {
	t        *testing.T
	swarm    *swarm.FakeSwarm
	source   *swarm.FakeClient
	root     string
	datasets []index.Dataset
	clock    *fakeClock
}

func newHoldFixture(t *testing.T, count int) *holdFixture {
	t.Helper()
	f := &holdFixture{t: t, swarm: swarm.NewFakeSwarm(), root: t.TempDir(), clock: newFakeClock(time.Unix(1_800_000_000, 0))}
	f.source = f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.root, Port: 43001, IP: "10.0.0.1"})
	for range count {
		f.add("data")
	}
	return f
}

func (f *holdFixture) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// add publishes one more dataset. It has two files, so a piece crosses from one
// into the other.
func (f *holdFixture) add(collection string) index.Dataset {
	f.t.Helper()
	return f.addSized(collection, holdSize)
}

func (f *holdFixture) addSized(collection string, size int) index.Dataset {
	f.t.Helper()
	name := fmt.Sprintf("%s-%06d", collection, len(f.datasets)+1)
	dir := filepath.Join(f.root, name)
	data := bytes.Repeat([]byte(name+"\n"), size)[:size]
	f.check(os.MkdirAll(filepath.Join(dir, "ab"), 0o700))
	f.check(os.WriteFile(filepath.Join(dir, "manifest"), data[:700], 0o600))
	f.check(os.WriteFile(filepath.Join(dir, "ab", "file"), data[700:], 0o600))
	torrent, err := f.source.Seed(context.Background(), dir, holdPiece)
	f.check(err)
	added := index.Dataset{
		DatasetID: dataset.FormatDatasetID(torrent.InfoHash), Name: name, Size: int64(size),
		Collection: collection, Weight: 1, Status: index.StatusListed,
	}
	f.datasets = append(f.datasets, added)
	return added
}

// ranked returns the datasets' IDs in one client's score order.
func (f *holdFixture) ranked(client place.ClientID) []string {
	f.t.Helper()
	ids := idsOf(f.datasets)
	slices.SortFunc(ids, func(a, b string) int {
		order, err := place.Compare(client,
			place.Dataset{ID: datasetInfoHash(a), Weight: 1}, place.Dataset{ID: datasetInfoHash(b), Weight: 1})
		f.check(err)
		return order
	})
	return ids
}

func idsOf(datasets []index.Dataset) []string {
	var ids []string
	for _, dataset := range datasets {
		ids = append(ids, dataset.DatasetID)
	}
	return ids
}

// holdClient is a volunteer's client. It checks the budget as bytes arrive and
// can misbehave.
type holdClient struct {
	*swarm.FakeClient
	v *volunteer
	// metadata replaces what FetchMetadata returns for a dataset.
	metadata map[string][]byte
	// metadataErr fails Metadata.
	metadataErr error
	// noMetadata is a dataset whose metadata nobody serves.
	noMetadata string
	// cut ends each Fetch after this many progress reports; 0 never does.
	cut int
	// hang makes Fetch wait for its context.
	hang bool
	// trustPartial makes the first Fetch succeed with the files as they are,
	// like the real client with files at their final names.
	trustPartial bool
	// verifying runs in the middle of each piece check, and verifyErr fails it.
	verifying func()
	verifyErr error
	// hangLookups makes FindPeers wait for its context.
	hangLookups bool
	// holders replaces the DHT's answer for a dataset by this many full-claim
	// peers.
	holders map[string]int
	// onBlock runs before each block request this client sends, and unanswered
	// counts the requests in a row that a peer has not answered.
	onBlock    func(id, peer string)
	unanswered map[string]int
	// releaseErr fails Release.
	releaseErr error
	// onAnnounce gets the ID of every announced dataset.
	onAnnounce chan string

	mu        sync.Mutex
	fetched   []string
	hashed    []string
	lookups   int
	announces map[string]int
}

func (c *holdClient) Metadata(infoHash [20]byte) (swarm.Torrent, bool, error) {
	if c.metadataErr != nil {
		return swarm.Torrent{}, false, c.metadataErr
	}
	return c.FakeClient.Metadata(infoHash)
}

func (c *holdClient) FindPeers(ctx context.Context, infoHash [20]byte) ([]string, error) {
	c.mu.Lock()
	c.lookups++
	c.mu.Unlock()
	if c.hangLookups {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if n, ok := c.holders[dataset.FormatDatasetID(infoHash)]; ok {
		addresses := make([]string, n)
		for i := range addresses {
			addresses[i] = fmt.Sprintf("192.0.2.%d:1", i+1)
		}
		return addresses, nil
	}
	return c.FakeClient.FindPeers(ctx, infoHash)
}

func (c *holdClient) ClaimsAll(ctx context.Context, infoHash [20]byte, peer string, pieces int) (bool, error) {
	if strings.HasPrefix(peer, "192.0.2.") {
		return true, nil
	}
	return c.FakeClient.ClaimsAll(ctx, infoHash, peer, pieces)
}

func (c *holdClient) RequestBlock(ctx context.Context, infoHash [20]byte, peer string, index, begin, length int) ([]byte, error) {
	id := dataset.FormatDatasetID(infoHash)
	if c.onBlock != nil {
		c.onBlock(id, peer)
	}
	block, err := c.FakeClient.RequestBlock(ctx, infoHash, peer, index, begin, length)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		delete(c.unanswered, id+peer)
	} else {
		c.unanswered[id+peer]++
	}
	return block, err
}

func (c *holdClient) Release(infoHash [20]byte, dir string) error {
	if c.releaseErr != nil {
		return c.releaseErr
	}
	return c.FakeClient.Release(infoHash, dir)
}

func (c *holdClient) Announce(ctx context.Context, infoHash [20]byte) error {
	id := dataset.FormatDatasetID(infoHash)
	c.mu.Lock()
	c.announces[id]++
	c.mu.Unlock()
	if c.onAnnounce != nil {
		select {
		case c.onAnnounce <- id:
		default:
		}
	}
	return c.FakeClient.Announce(ctx, infoHash)
}

func (c *holdClient) FetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	if dataset.FormatDatasetID(infoHash) == c.noMetadata {
		return swarm.Torrent{}, swarm.ErrNoPeer
	}
	if metadata, ok := c.metadata[dataset.FormatDatasetID(infoHash)]; ok {
		return swarm.Torrent{InfoHash: infoHash, Metadata: metadata}, nil
	}
	return c.FakeClient.FetchMetadata(ctx, infoHash)
}

func (c *holdClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	c.mu.Lock()
	c.fetched = append(c.fetched, dataset.FormatDatasetID(infoHash))
	c.mu.Unlock()
	if c.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if c.trustPartial {
		c.trustPartial = false
		progress(swarm.FetchProgress{BytesCompleted: holdSize, BytesTotal: holdSize})
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reports := 0
	return c.FakeClient.Fetch(ctx, infoHash, dir, files, func(p swarm.FetchProgress) {
		c.v.checkBudget()
		if reports++; reports == c.cut {
			cancel()
		}
		progress(p)
	})
}

func (c *holdClient) Verify(ctx context.Context, infoHash [20]byte) ([]int, error) {
	if c.verifying != nil {
		c.verifying()
	}
	if c.verifyErr != nil {
		return nil, c.verifyErr
	}
	bad, err := c.FakeClient.Verify(ctx, infoHash)
	if errors.Is(err, swarm.ErrTorrentNotFound) {
		return []int{0}, nil // after trustPartial, the fake has not opened it
	}
	return bad, err
}

func (c *holdClient) SeedTorrent(ctx context.Context, metadata []byte, dir string) (swarm.Torrent, error) {
	c.mu.Lock()
	c.hashed = append(c.hashed, filepath.Base(dir))
	c.mu.Unlock()
	return c.FakeClient.SeedTorrent(ctx, metadata, dir)
}

// volunteer drives a holder one result at a time, so a test ends exactly when
// there is nothing left to do.
type volunteer struct {
	f      *holdFixture
	dir    string
	opts   HoldOptions
	store  *store.Store
	client *holdClient
	holder *holder
	events []Event
	// unlistable means that a folder's permissions keep it from being measured.
	unlistable bool
}

func (f *holdFixture) volunteer(id byte, budget int64) *volunteer {
	f.t.Helper()
	return f.volunteerWithID(place.ClientID{id}, budget)
}

func (f *holdFixture) volunteerWithID(id place.ClientID, budget int64) *volunteer {
	f.t.Helper()
	v := &volunteer{f: f, dir: filepath.Join(f.t.TempDir(), "data"), opts: HoldOptions{ClientID: id, Budget: budget}}
	v.start()
	f.t.Cleanup(v.stop)
	return v
}

func (v *volunteer) start() {
	v.f.t.Helper()
	data, err := store.Open(v.dir)
	v.f.check(err)
	v.store = data
	_, err = data.LoadDurable(v.f.clock.Now())
	v.f.check(err)
	port := 43002 + int(v.opts.ClientID[0])
	v.client = &holdClient{v: v, announces: make(map[string]int), unanswered: make(map[string]int), FakeClient: v.f.swarm.NewClient(swarm.FakeClientConfig{DataDir: data.Root(), Port: port, IP: "10.0.0.2"})}
	v.events = nil
	v.holder = newHolder("feed", v.opts, data, v.client, v.f.clock, func(event Event) {
		v.events = append(v.events, event)
		v.checkBudget()
	})
	v.holder.ownAddresses = ownAddresses("8.8.8.8", "2a00::1")
}

// newHolder returns the only feed of a hold step that no goroutine runs. It also
// does what belongs to no feed.
func newHolder(feed string, opts HoldOptions, data *store.Store, client swarm.FollowerClient, clock Clock, emit func(Event)) *holder {
	d := NewDisk(DiskOptions{Client: client, Store: data, Clock: clock})
	h := d.newHolder(feed, opts, emit)
	d.base, d.feeds = h, []*holder{h}
	return h
}

// ownAddresses stands in for this computer's interfaces.
func ownAddresses(addresses ...string) func() ([]netip.Addr, error) {
	var own []netip.Addr
	for _, address := range addresses {
		own = append(own, netip.MustParseAddr(address))
	}
	return func() ([]netip.Addr, error) { return own, nil }
}

func (v *volunteer) stop() {
	v.client.Close()
	v.store.Close()
}

func (v *volunteer) restart() {
	v.f.t.Helper()
	v.stop()
	v.start()
}

func (v *volunteer) checkBudget() {
	if v.unlistable {
		return
	}
	usage, err := v.store.DiskUsage()
	if err != nil {
		v.f.t.Error(err)
	} else if usage.Total > v.opts.Budget {
		v.f.t.Errorf("disk use is %d bytes, over the budget of %d", usage.Total, v.opts.Budget)
	}
}

// follow runs one feed check's hold step to the end and returns the position a
// further check with nothing to do reports.
func (v *volunteer) follow(datasets []index.Dataset) {
	v.f.t.Helper()
	v.holder.check(context.Background(), heldLog{datasets: datasets})
	v.settle()
}

func (v *volunteer) settle() {
	for v.holder.running > 0 {
		result := <-v.holder.results
		result.by.finish(context.Background(), result)
		v.checkBudget()
	}
}

func (v *volunteer) reasons(kind EventKind) []string {
	var reasons []string
	for _, event := range v.events {
		if event.Kind == kind {
			reasons = append(reasons, event.DatasetID+": "+event.Reason)
		}
	}
	return reasons
}

func (v *volunteer) summary() HoldSummary {
	v.f.t.Helper()
	for _, event := range slices.Backward(v.events) {
		if event.Kind == EventHoldSummary {
			return event.Hold
		}
	}
	v.f.t.Fatalf("no summary in %+v", v.events)
	return HoldSummary{}
}

// wantHeld checks the dataset folders on disk, and that each is recorded as
// complete and served.
func (v *volunteer) wantHeld(want ...string) {
	v.f.t.Helper()
	usage, err := v.store.DiskUsage()
	v.f.check(err)
	state, err := v.store.LoadState()
	v.f.check(err)
	var got []string
	for id, bytes := range usage.Datasets {
		got = append(got, id)
		if record, ok := state.Dataset(id); bytes != holdSize || !ok || !record.Complete {
			v.f.t.Errorf("dataset %s: %d bytes, state %+v", id, bytes, record)
		}
		if dir, err := v.store.DatasetDir(id); err != nil || v.client.StopSeedingFrom(datasetInfoHash(id), dir) != nil {
			v.f.t.Errorf("dataset %s is not seeded from its folder", id)
		} else if metadata, err := v.store.LoadDatasetTorrent(id); err != nil {
			v.f.t.Error(err)
		} else if _, err := v.client.FakeClient.ResumeSeeding(context.Background(), metadata, dir); err != nil {
			v.f.t.Error(err)
		}
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		v.f.t.Errorf("held datasets = %v, want %v\nevents: %+v", got, want, v.events)
	}
}

func wantReason(t *testing.T, reasons []string, id, part string) {
	t.Helper()
	if !slices.ContainsFunc(reasons, func(r string) bool { return strings.HasPrefix(r, id+": ") && strings.Contains(r, part) }) {
		t.Errorf("no report on %q with %q in %q", id, part, reasons)
	}
}

func TestHoldEverythingThatFits(t *testing.T) {
	f := newHoldFixture(t, 5)
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	v.wantHeld(idsOf(f.datasets)...)
	v.follow(f.datasets)
	if got := v.summary(); got.Held != 5 || got.Waiting != 0 || got.Budget != roomForAll || got.Used < 5*holdSize {
		t.Errorf("summary = %+v", got)
	}
	if len(v.client.fetched) != 5 || len(v.reasons(EventDatasetStarted)) != 5 || len(v.reasons(EventDatasetCompleted)) != 5 {
		t.Errorf("five datasets took %d fetches and gave the events %+v", len(v.client.fetched), v.events)
	}
}

func TestHoldTheBestThatFit(t *testing.T) {
	f := newHoldFixture(t, 5)
	first, second := f.volunteer(1, roomForTwo), f.volunteer(2, roomForTwo)
	first.follow(f.datasets)
	second.follow(f.datasets)
	a, b := f.ranked(first.opts.ClientID)[:2], f.ranked(second.opts.ClientID)[:2]
	first.wantHeld(a...)
	second.wantHeld(b...)
	if slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))) {
		t.Fatal("the test's two client IDs want the same datasets; choose others")
	}
}

func TestHoldTakesABetterDatasetOnlyWithSpace(t *testing.T) {
	f := newHoldFixture(t, 5)
	better := func(client place.ClientID) (worst, all []index.Dataset) {
		ranked := f.ranked(client)
		for _, dataset := range f.datasets {
			if slices.Contains(ranked[3:], dataset.DatasetID) {
				worst = append(worst, dataset)
			}
		}
		return worst, f.datasets
	}

	roomy := f.volunteer(1, roomForAll)
	worst, all := better(roomy.opts.ClientID)
	roomy.follow(worst)
	roomy.wantHeld(idsOf(worst)...)
	roomy.follow(all)
	roomy.wantHeld(idsOf(all)...)

	full := f.volunteer(1, roomForTwo)
	full.follow(worst)
	full.follow(all)
	full.wantHeld(idsOf(worst)...)
	if got := full.summary(); got.Held != 2 || got.Waiting != 2 {
		t.Errorf("summary of a full client = %+v, want 2 held and 2 waiting", got)
	}
	if len(full.client.fetched) != 2 {
		t.Errorf("a full client fetched %v", full.client.fetched)
	}
}

func TestHoldRespectsSkipAndDrops(t *testing.T) {
	f := newHoldFixture(t, 2)
	skipped := f.add("music")
	v := f.volunteer(1, roomForAll)
	v.holder.opts.Skip = []string{"music", "no-such"}
	f.check(v.store.RecordDrop(f.datasets[0].DatasetID, f.clock.Now()))
	v.follow(f.datasets)
	v.follow(f.datasets)
	v.wantHeld(f.datasets[1].DatasetID)
	if slices.Contains(v.client.fetched, skipped.DatasetID) || slices.Contains(v.client.fetched, f.datasets[0].DatasetID) {
		t.Errorf("a skipped or dropped dataset was fetched: %v", v.client.fetched)
	}
	if got := v.reasons(EventHoldProblem); len(got) != 1 || !strings.Contains(got[0], "no-such") {
		t.Errorf("problems = %q, want one about the unknown collection", got)
	}

	// Without a trustworthy drop list nothing new is downloaded.
	blocked := f.volunteer(2, roomForAll)
	f.check(os.Remove(filepath.Join(blocked.dir, "drops")))
	blocked.follow(f.datasets)
	blocked.wantHeld()
}

func TestHoldRefusesABadTorrent(t *testing.T) {
	f := newHoldFixture(t, 3)
	wrong, large := f.datasets[0], f.datasets[1]
	other, err := f.source.FetchMetadata(context.Background(), datasetInfoHash(f.datasets[2].DatasetID))
	f.check(err)
	f.datasets[1].Size--

	v := f.volunteer(1, roomForAll)
	v.client.metadata = map[string][]byte{wrong.DatasetID: other.Metadata}
	v.follow(f.datasets)
	v.follow(f.datasets)
	v.wantHeld(f.datasets[2].DatasetID)
	problems := v.reasons(EventHoldProblem)
	wantReason(t, problems, wrong.DatasetID, "info hash is "+f.datasets[2].DatasetID)
	wantReason(t, problems, large.DatasetID, "more than the")
	if len(problems) != 2 || len(v.client.fetched) != 1 {
		t.Errorf("problems = %q, fetched = %v", problems, v.client.fetched)
	}
}

// A refused dataset is no candidate, so it keeps no space from the next ones.
func TestHoldFillsTheSpaceOfARefusedDataset(t *testing.T) {
	f := newHoldFixture(t, 4)
	v := f.volunteer(1, roomForTwo)
	ranked := f.ranked(v.opts.ClientID)
	for i := range f.datasets {
		if f.datasets[i].DatasetID == ranked[0] {
			f.datasets[i].Size--
		}
	}
	v.follow(f.datasets)
	v.wantHeld(ranked[1:3]...)
	wantReason(t, v.reasons(EventHoldProblem), ranked[0], "more than the")
}

func TestHoldResumesAfterARestart(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	// The partial download and the rest of it need all the room there is.
	v := f.volunteer(1, 14_000)
	v.client.cut = 5 // the first report is before any piece
	v.follow(f.datasets)
	wantReason(t, v.reasons(EventDatasetStalled), id, "")
	usage, err := v.store.DiskUsage()
	f.check(err)
	if usage.Partials[id] == 0 || len(usage.Datasets) != 0 {
		t.Fatalf("disk use after a cut download = %+v", usage)
	}
	if got := v.client.PiecesFetched(datasetInfoHash(id)); got != 4 {
		t.Fatalf("the cut download got %d pieces, want 4", got)
	}

	v.restart()
	v.follow(f.datasets)
	v.wantHeld(id)
	if got := v.client.PiecesFetched(datasetInfoHash(id)); got != 6 {
		t.Errorf("the resumed download got %d pieces, want the missing 6", got)
	}

	// Held data is seeded again from disk, and read in full only when the
	// state cache does not vouch for it.
	f.source.Close()
	v.restart()
	v.follow(f.datasets)
	v.wantHeld(id)
	if len(v.client.fetched)+len(v.client.hashed) != 0 {
		t.Errorf("a clean restart fetched %v and hashed %v", v.client.fetched, v.client.hashed)
	}
	f.check(os.Remove(filepath.Join(v.dir, "state")))
	v.restart()
	v.follow(f.datasets)
	v.wantHeld(id)
	if len(v.client.fetched) != 0 || !slices.Equal(v.client.hashed, []string{id}) {
		t.Errorf("a restart without state fetched %v and hashed %v", v.client.fetched, v.client.hashed)
	}
}

// A link must not send a download into another folder, nor be served.
func TestHoldRefusesLinks(t *testing.T) {
	f := newHoldFixture(t, 4)
	served, written, plain := f.datasets[0].DatasetID, f.datasets[1].DatasetID, f.datasets[2].DatasetID
	elsewhere := f.datasets[3].DatasetID // the volunteer linked its whole folder
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets[:1])

	// The dataset has the right bytes, but one file is a link to them.
	manifest, copied := filepath.Join(v.dir, served, "manifest"), filepath.Join(v.dir, "copy")
	f.check(os.Rename(manifest, copied))
	if err := os.Symlink(copied, manifest); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	f.check(os.MkdirAll(filepath.Join(v.dir, "partial", written), 0o700))
	target := t.TempDir()
	f.check(os.Symlink(target, filepath.Join(v.dir, "partial", written, "ab")))
	f.check(os.Symlink(target, filepath.Join(v.dir, elsewhere)))

	v.restart()
	for range 2 {
		v.follow(f.datasets)
	}
	problems := v.reasons(EventHoldProblem)
	wantReason(t, problems, served, "is a link")
	wantReason(t, problems, written, "is a link")
	wantReason(t, problems, elsewhere, "is a symbolic link")
	// The other two are the rescan's own warnings.
	if len(problems) != 5 || !slices.Equal(v.client.fetched, []string{plain}) || len(v.client.hashed) != 0 {
		t.Errorf("problems = %q, fetched = %v, hashed = %v", problems, v.client.fetched, v.client.hashed)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Errorf("a download wrote through a link: %v, %v", entries, err)
	}
}

// Empty files cost no bytes, so only the file cap stops a torrent full of them.
func TestCheckTorrentEnforcesTheFileCap(t *testing.T) {
	torrent := func(files int) (index.Dataset, []byte) {
		list := strings.Builder{}
		list.WriteString("d5:filesld6:lengthi1e4:pathl8:manifestee")
		for n := range files {
			fmt.Fprintf(&list, "d6:lengthi0e4:pathl6:%06dee", n)
		}
		list.WriteString("e4:name4:data12:piece lengthi1024e6:pieces20:" + strings.Repeat("x", 20) + "e")
		id := sha1.Sum([]byte(list.String()))
		return index.Dataset{DatasetID: dataset.FormatDatasetID(id), Size: 1}, []byte("d4:info" + list.String() + "e")
	}
	if err := checkTorrent(torrent(dataset.DefaultFileCap)); err != nil {
		t.Errorf("a full dataset was refused: %v", err)
	}
	if err := checkTorrent(torrent(dataset.DefaultFileCap + 1)); !errors.Is(err, errBadTorrent) {
		t.Errorf("a dataset over the file cap gives %v", err)
	}
}

// A finished file inside a partial download is trusted by its name, so damage
// there must be found and replaced before the dataset is held.
func TestHoldRepairsADamagedPartialDownload(t *testing.T) {
	f := newHoldFixture(t, 1)
	id := f.datasets[0].DatasetID
	v := f.volunteer(1, roomForAll)
	partial, err := v.store.PartialDir(id)
	f.check(err)
	f.check(os.CopyFS(partial, os.DirFS(filepath.Join(f.root, f.datasets[0].Name))))
	f.check(os.WriteFile(filepath.Join(partial, "manifest"), bytes.Repeat([]byte("x"), 700), 0o600))
	v.client.trustPartial = true
	v.follow(f.datasets)
	v.wantHeld(id)
	if len(v.client.fetched) != 2 {
		t.Errorf("fetched %d times, want a second fetch for the bad piece", len(v.client.fetched))
	}
}

// Every byte is charged once, whether a partial download is running, about to
// go on, waiting for space or no longer wanted.
func TestHoldChargesPartialDownloads(t *testing.T) {
	f := newHoldFixture(t, 3)
	v := f.volunteer(1, 100)
	ranked := f.ranked(v.opts.ClientID)
	listed := func(rank int, size int64) index.Dataset {
		return index.Dataset{DatasetID: ranked[rank], Size: size, Collection: "data", Weight: 1, Status: index.StatusListed}
	}
	// With the reserve of 10, fill may use 90 bytes.
	for _, test := range []struct {
		name     string
		datasets []index.Dataset
		usage    store.DiskUsage
		active   map[string]int64
		fetch    []string
		waiting  int
	}{
		{"about to go on", []index.Dataset{listed(0, 60), listed(1, 30)},
			store.DiskUsage{Total: 50, Partials: map[string]int64{ranked[0]: 50}}, nil, ranked[:2], 0},
		{"running", []index.Dataset{listed(0, 60), listed(1, 30)},
			store.DiskUsage{Total: 5, Partials: map[string]int64{ranked[0]: 5}}, map[string]int64{ranked[0]: 60}, ranked[1:2], 0},
		{"waiting for space", []index.Dataset{listed(0, 60), listed(1, 25), listed(2, 40)},
			store.DiskUsage{Total: 70, Datasets: map[string]int64{ranked[2]: 40}, Partials: map[string]int64{ranked[0]: 30}}, nil, nil, 2},
		{"no longer listed", []index.Dataset{listed(1, 60), listed(2, 25)},
			store.DiskUsage{Total: 20, Partials: map[string]int64{ranked[0]: 20}}, nil, ranked[1:2], 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			v.holder.log, v.holder.active = heldLog{datasets: test.datasets}, test.active
			result, waiting := v.holder.fill(test.usage, nil)
			if got := idsOf(result.ToFetchNow); !slices.Equal(got, test.fetch) || len(waiting) != test.waiting {
				t.Errorf("fetch %v with %d waiting, want %v with %d", got, len(waiting), test.fetch, test.waiting)
			}
		})
	}
}

func TestHoldLeavesOtherDatasetsOnDiskAlone(t *testing.T) {
	f := newHoldFixture(t, 3)
	unlisted, damaged := f.datasets[0].DatasetID, f.datasets[2].DatasetID
	v := f.volunteer(1, roomForAll)
	v.follow(f.datasets)
	damagedFile := filepath.Join(v.dir, damaged, "manifest")
	f.check(os.WriteFile(damagedFile, bytes.Repeat([]byte("x"), 700), 0o600))
	f.check(os.Remove(filepath.Join(v.dir, "state")))

	v.restart()
	for range 2 {
		v.follow(f.datasets[1:])
	}
	problems := v.reasons(EventHoldProblem)
	wantReason(t, problems, unlisted, "not in this feed's index")
	if len(problems) != 1 {
		t.Errorf("each problem must be reported once: %q", problems)
	}
	usage, err := v.store.DiskUsage()
	f.check(err)
	// The damaged one is listed, so it is repaired; the other is not held.
	wantReason(t, v.reasons(EventDatasetDamaged), damaged, "piece check")
	if len(usage.Datasets) != 3 || !slices.Equal(v.client.fetched, []string{damaged}) || v.summary().Held != 2 {
		t.Errorf("disk use = %+v, fetched = %v, summary = %+v", usage, v.client.fetched, v.summary())
	}
}

// A dataset without a holder is retried at each check, but it does not keep its
// place from one that has a holder.
func TestHoldRetriesADatasetWithoutHolders(t *testing.T) {
	f := newHoldFixture(t, 3)
	v := f.volunteer(1, roomForAll)
	v.holder.opts.MaxDownloads = 1
	best := f.ranked(v.opts.ClientID)[0]
	f.check(f.source.StopSeeding(datasetInfoHash(best)))
	v.follow(f.datasets)
	v.wantHeld(f.ranked(v.opts.ClientID)[1:]...)
	wantReason(t, v.reasons(EventDatasetStalled), best, swarm.ErrNoPeer.Error())

	late := f.add("data")
	v.follow(f.datasets)
	if want := []string{late.DatasetID, best}; !slices.Equal(v.client.fetched[3:], want) {
		t.Errorf("the second check fetched %v, want the new dataset before the stalled one: %v", v.client.fetched[3:], want)
	}

	f.source.Close()
	f.source = f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.root, Port: 43001, IP: "10.0.0.1"})
	for _, dataset := range f.datasets {
		_, err := f.source.Seed(context.Background(), filepath.Join(f.root, dataset.Name), holdPiece)
		f.check(err)
	}
	v.follow(f.datasets)
	v.wantHeld(idsOf(f.datasets)...)
}

func TestHoldStallsOnTheClock(t *testing.T) {
	f := newHoldFixture(t, 1)
	v := f.volunteer(1, roomForAll)
	v.client.hang = true
	// With the metadata cached, the download is all that waits on the clock.
	id := f.datasets[0].DatasetID
	torrent, err := f.source.FetchMetadata(context.Background(), datasetInfoHash(id))
	f.check(err)
	f.check(v.store.SaveDatasetTorrent(id, torrent.Metadata))
	v.holder.check(context.Background(), heldLog{datasets: f.datasets})
	f.clock.waitPending(t, DatasetStallTimeout)
	f.clock.Advance(DatasetStallTimeout)
	v.settle()
	if len(v.events) == 0 || !errors.Is(v.events[len(v.events)-1].Err, ErrDatasetStalled) {
		t.Errorf("events = %+v, want a stall at the end", v.events)
	}
}

// TestPublishFollowAndLeave is the whole path: an archive publishes, a follower
// takes everything, the archive goes away and a second follower still gets the
// index and the data.
func TestPublishFollowAndLeave(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	paths := map[string][]byte{"root": f.root.Bytes(), "policy": f.policy, "statement": f.statement.Encode()}
	for name, data := range paths {
		check(os.WriteFile(filepath.Join(f.sourceRoot, name), data, 0o600))
	}
	in := func(name string) string { return filepath.Join(f.sourceRoot, name) }
	check(f.feedKey.Save(in("feed.key")))
	check(os.Mkdir(in("books"), 0o700))
	for n := range 4 {
		check(os.WriteFile(filepath.Join(in("books"), fmt.Sprintf("book-%d", n)), bytes.Repeat([]byte{byte(n)}, 800), 0o600))
	}
	published, err := publish.Run(ctx, publish.Options{
		SourceDir: in("books"), Collection: "books", Weight: 1, WorkDir: in("work"), Copy: true, SizeCap: 1200,
		FeedKeyPath: in("feed.key"), RootPath: in("root"), PolicyPath: in("policy"),
		KeyStatementPaths: []string{in("statement")}, Now: f.clock.Now(),
	})
	check(err)
	online, err := publish.OpenOnline(publish.OnlineOptions{WorkDir: in("work"), FeedKeyPath: in("feed.key"), Client: f.source})
	check(err)
	check(online.Start(ctx))

	var want []string
	for _, result := range published.Datasets {
		want = append(want, result.ID)
	}
	slices.Sort(want)
	if len(want) < 5 {
		t.Fatalf("published %v, want four datasets and a catalog", want)
	}

	// followUntilHeld runs a follower until it has every dataset, and leaves it
	// running.
	followUntilHeld := func(name string, port int) {
		t.Helper()
		follower, _, data := f.newPeer(t, port)
		const budget = 1_000_000
		completed := make(chan string, len(want))
		follower.opts.Hold = &HoldOptions{ClientID: place.ClientID{byte(port)}, Budget: budget}
		follower.opts.OnEvent = func(event Event) {
			usage, err := data.DiskUsage()
			if err != nil || usage.Total > budget {
				t.Errorf("%s: disk use = %d, %v", name, usage.Total, err)
			}
			if event.Kind == EventDatasetCompleted {
				completed <- event.DatasetID
			}
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = follower.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		var got []string
		for range want {
			select {
			case id := <-completed:
				got = append(got, id)
			case <-time.After(30 * time.Second):
				t.Fatalf("%s holds only %v of %v", name, got, want)
			}
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Fatalf("%s holds %v, want %v", name, got, want)
		}
	}
	followUntilHeld("the first follower", 43003)
	check(online.Close())
	f.source.Close()
	followUntilHeld("the second follower", 43004)
}
