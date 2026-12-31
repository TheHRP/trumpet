package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/survey"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var surveyTestNow = time.Unix(1_797_890_000, 0)

// surveyFeed is an archive that publishes with the real publish code under a
// small cap into a fake swarm, and the settings of the surveys of it.
type surveyFeed struct {
	t        *testing.T
	swarm    *swarm.FakeSwarm
	base     string
	work     string
	id       toot39Identity
	seeder   *swarm.FakeClient
	sequence int64
	networks int // the number of peers sets made, for distinct addresses

	// Set for each survey.
	clock   follow.Clock
	failing map[string]bool // dataset names whose DHT lookup fails
	delay   time.Duration   // how long a connection stays open
	onClaim func()

	mu       sync.Mutex
	lookups  []surveyLookup
	open     map[netip.Addr]int
	mostOpen int
}

type surveyLookup struct {
	name string
	at   time.Time
}

func newSurveyFeed(t *testing.T) *surveyFeed {
	t.Helper()
	base := t.TempDir()
	f := &surveyFeed{
		t: t, base: base, work: filepath.Join(base, "trumpet-work"), id: toot39IdentityFor(t, base),
		swarm: swarm.NewFakeSwarm(), open: make(map[netip.Addr]int),
	}
	// It answers for the index only: nothing announces it for a dataset.
	f.seeder = f.swarm.NewClient(swarm.FakeClientConfig{DataDir: base, Port: 4201, IP: "10.0.0.1"})
	ctx := context.Background()
	rootItem, err := feed.SignRootItem(f.id.address, f.id.root, f.id.feed)
	f.check(err)
	f.check(feed.PutRootItem(ctx, f.swarm.DHT, rootItem))
	statement, err := os.ReadFile(f.id.stmtPath)
	f.check(err)
	salt, err := feed.StatementSalt(f.id.address.RootHash, keys.KindNewFeedKey)
	f.check(err)
	item := feed.Item{Salt: salt, Sequence: 1, Value: feed.EncodeStatementValue(statement)}
	copy(item.Key[:], f.id.operator.PublicKey())
	copy(item.Signature[:], f.id.operator.Sign(swarm.SigningBytes(salt, 1, item.Value)))
	f.check(feed.PutStatementItem(ctx, f.swarm.DHT, item))
	return f
}

func (f *surveyFeed) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// publish adds files, by path and size, to a collection and publishes it.
func (f *surveyFeed) publish(collection string, files map[string]int) {
	f.t.Helper()
	source := filepath.Join(f.base, "source", collection)
	for path, size := range files {
		// Contents differ by path and by publish run.
		pattern := sha256.Sum256(fmt.Append(nil, collection, path, f.sequence))
		data := bytes.Repeat(pattern[:], size/len(pattern)+1)[:size]
		toot39WriteFile(f.t, filepath.Join(source, filepath.FromSlash(path)), data, 0o644)
	}
	_, err := publish.Run(context.Background(), publish.Options{
		SourceDir: source, Collection: collection, Weight: 1, WorkDir: f.work, Copy: true, SizeCap: 4000,
		FeedKeyPath: f.id.feedPath, RootPath: f.id.rootPath, PolicyPath: f.id.policyPath,
		KeyStatementPaths: []string{f.id.stmtPath}, Now: surveyTestNow.Add(-time.Hour),
	})
	f.check(err)
	f.putRecord()
}

// operate appends one operator entry about a dataset.
func (f *surveyFeed) operate(newEntry func(previous, target string, signWith ...keys.Key) (index.Entry, error), name string) {
	f.t.Helper()
	entry, err := newEntry(toot39Verify(f.t, f.work, f.id).Log.Head, f.dataset(name).DatasetID, f.id.operator)
	f.check(err)
	path := filepath.Join(f.t.TempDir(), "entry")
	toot39WriteFile(f.t, path, entry.Bytes(), 0o644)
	_, err = publish.Append(publish.AppendOptions{WorkDir: f.work, EntryPaths: []string{path}, NoSeed: true, Now: surveyTestNow.Add(-time.Hour)})
	f.check(err)
	f.putRecord()
}

func (f *surveyFeed) putRecord() {
	f.t.Helper()
	f.sequence++
	dir := filepath.Join(f.base, fmt.Sprintf("index-%d", f.sequence))
	f.check(os.CopyFS(dir, os.DirFS(filepath.Join(f.work, publish.IndexDirectory))))
	metadata, err := os.ReadFile(filepath.Join(f.work, publish.IndexTorrentFile))
	f.check(err)
	torrent, err := f.seeder.SeedTorrent(context.Background(), metadata, dir)
	f.check(err)
	record, err := feed.SignRecord(f.id.address.RootHash, torrent.InfoHash, f.sequence, f.id.feed)
	f.check(err)
	f.check(feed.PutRecord(context.Background(), f.swarm.DHT, record.Item))
}

func (f *surveyFeed) dataset(name string) index.Dataset {
	f.t.Helper()
	for _, row := range toot39Verify(f.t, f.work, f.id).Log.State().Datasets {
		if row.Name == name {
			return row
		}
	}
	f.t.Fatalf("the feed has no dataset %s", name)
	return index.Dataset{}
}

func (f *surveyFeed) infoHash(name string) [20]byte {
	f.t.Helper()
	id, err := dataset.ParseDatasetID(f.dataset(name).DatasetID)
	f.check(err)
	return id.InfoHash()
}

// peers gives a dataset peers, one word each: the number of a /24 network and
// what the peer does. "c" serves correct pieces, "f" claims every piece but
// serves wrong ones, and "p" only announces.
func (f *surveyFeed) peers(name, words string) {
	f.t.Helper()
	f.networks++
	ctx := context.Background()
	row := f.dataset(name)
	for i, word := range strings.Fields(words) {
		network, kind := word[:len(word)-1], word[len(word)-1]
		peer := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.base, Port: 6881, IP: fmt.Sprintf("45.%d.%s.%d", f.networks, network, i+1)})
		if kind != 'p' {
			metadata, err := os.ReadFile(filepath.Join(f.work, "torrents", row.DatasetID+".torrent"))
			f.check(err)
			_, err = peer.SeedTorrent(ctx, metadata, filepath.Join(f.work, "datasets", row.DatasetID))
			f.check(err)
		}
		if kind == 'f' {
			peer.SetBlockBehavior(swarm.FakeBlockWrongBytes)
		}
		f.check(peer.Announce(ctx, f.infoHash(name)))
	}
}

// surveyTestClient records what a survey asks, and fails the test when it does
// what a survey must not do.
type surveyTestClient struct {
	*swarm.FakeClient
	f     *surveyFeed
	names map[[20]byte]string
}

func (c *surveyTestClient) Announce(context.Context, [20]byte) error {
	c.f.t.Error("the survey announced a torrent")
	return errors.New("no")
}

func (c *surveyTestClient) FindPeers(ctx context.Context, infoHash [20]byte) ([]string, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	name := c.names[infoHash]
	c.f.lookups = append(c.f.lookups, surveyLookup{name, time.Now()})
	if c.f.failing[name] {
		return nil, swarm.ErrNoDHTAnswer
	}
	return c.FakeClient.FindPeers(ctx, infoHash)
}

func (c *surveyTestClient) connection(peer string) func() {
	address := netip.MustParseAddrPort(peer).Addr()
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.f.open[address]++; c.f.open[address] > 1 {
		c.f.t.Errorf("two connections to %s at once", address)
	}
	total := 0
	for _, n := range c.f.open {
		total += n
	}
	c.f.mostOpen = max(c.f.mostOpen, total)
	return func() {
		time.Sleep(c.f.delay)
		c.f.mu.Lock()
		defer c.f.mu.Unlock()
		c.f.open[address]--
	}
}

func (c *surveyTestClient) ClaimsAll(ctx context.Context, infoHash [20]byte, peer string, pieces int) (bool, error) {
	defer c.connection(peer)()
	if c.f.onClaim != nil {
		c.f.onClaim()
	}
	if pieces != 1 {
		c.f.t.Errorf("asked %s for %d pieces, want 1", peer, pieces)
	}
	return c.FakeClient.ClaimsAll(ctx, infoHash, peer, pieces)
}

func (c *surveyTestClient) PeerMetadata(ctx context.Context, infoHash [20]byte, peer string) ([]byte, error) {
	defer c.connection(peer)()
	return c.FakeClient.PeerMetadata(ctx, infoHash, peer)
}

func (c *surveyTestClient) RequestPiece(ctx context.Context, metadata []byte, peer string, index int) ([]byte, error) {
	defer c.connection(peer)()
	return c.FakeClient.RequestPiece(ctx, metadata, peer, index)
}

// survey runs `trumpet survey` on a simulated clock.
func (f *surveyFeed) survey(args ...string) (code int, stdout, stderr string) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	return f.surveyIn(ctx, args...)
}

func (f *surveyFeed) surveyIn(ctx context.Context, args ...string) (code int, stdout, stderr string) {
	f.t.Helper()
	temp := f.t.TempDir()
	f.t.Setenv("TMPDIR", temp)
	f.t.Setenv("TMP", temp)
	names := make(map[[20]byte]string)
	if f.sequence > 0 {
		for _, row := range toot39Verify(f.t, f.work, f.id).Log.State().Datasets {
			id, err := dataset.ParseDatasetID(row.DatasetID)
			f.check(err)
			names[id.InfoHash()] = row.Name
		}
	}
	f.lookups, f.mostOpen = nil, 0
	oldOpen, oldClock, oldContext := openSurveyClient, surveyClock, retrieveSignalContext
	defer func() { openSurveyClient, surveyClock, retrieveSignalContext = oldOpen, oldClock, oldContext }()
	openSurveyClient = func(dataDir string) (survey.Client, func(), error) {
		client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: dataDir, Port: 4202, IP: "10.0.0.2"})
		return &surveyTestClient{FakeClient: client, f: f, names: names}, client.Close, nil
	}
	if surveyClock = f.clock; f.clock == nil {
		surveyClock = follow.ClockFunc{NowFunc: func() time.Time { return surveyTestNow }, AfterFunc: time.After}
	}
	synctest.Test(f.t, func(t *testing.T) {
		inner, cancel := context.WithCancel(context.WithoutCancel(ctx))
		defer cancel()
		retrieveSignalContext = func() (context.Context, context.CancelFunc) { return inner, cancel }
		if f.onClaim != nil {
			claimed := f.onClaim
			f.onClaim = func() {
				claimed()
				if ctx.Err() != nil {
					cancel()
				}
			}
			defer func() { f.onClaim = claimed }()
		}
		code, stdout, stderr = toot39Run(t, append([]string{"survey", f.id.address.String()}, args...)...)
	})
	if left, _ := os.ReadDir(temp); len(left) != 0 {
		f.t.Errorf("the survey left %v in the temporary folder", left)
	}
	return code, stdout, stderr
}

// must is survey for a crawl that finishes.
func (f *surveyFeed) must(args ...string) string {
	f.t.Helper()
	code, stdout, stderr := f.survey(args...)
	if code != 0 {
		f.t.Fatalf("survey %v: exit code %d; stderr:\n%s", args, code, stderr)
	}
	return stdout
}

// ledger writes an audit ledger with the given number of passing groups.
func (f *surveyFeed) ledger(passes map[string]int) *store.State {
	f.t.Helper()
	tallies := make(map[[20]byte]audit.Tally)
	var records []audit.PassRecord
	for name, groups := range passes {
		tallies[f.infoHash(name)] = audit.Tally{Passed: uint64(groups)}
		for i := range groups {
			records = append(records, audit.PassRecord{
				DatasetID: f.infoHash(name), Time: surveyTestNow.Add(-time.Hour),
				Peer: netip.AddrPortFrom(netip.AddrFrom4([4]byte{46, 1, byte(i), 1}), 6881),
			})
		}
	}
	ledger := audit.NewLedger(records, tallies)
	ledger.LearnOwn(netip.MustParseAddr("45.255.9.1"))
	state := store.NewState()
	f.check(state.SetAuditLedger(ledger))
	return state
}

// sampleFeed is the feed of the sample output in ARCHITECTURE.md.
func sampleFeed(t *testing.T) *surveyFeed {
	f := newSurveyFeed(t)
	f.publish("demo", map[string]int{"a.txt": 3500, "b.txt": 6000, "c.txt": 3500, "d.txt": 3500})
	f.peers("demo-000001", "1c 1c 2c 3c 4c 1f 5p 5p")
	f.peers("demo-000002", "1c 2c 1f 3p 3p")
	f.peers("demo-000003", "1c 2c 3c 1p")
	f.peers("demo-000005", "1c 2c 3c 4c 5c 6f 1p")
	f.peers("catalog-000001", "1c 1c 2c 2c 3c 4c 5c 6c 1p")
	contents, err := f.ledger(map[string]int{
		"demo-000001": 3, "demo-000002": 1, "demo-000003": 2, "demo-000004": 0, "demo-000005": 4, "catalog-000001": 5,
	}).MarshalText()
	f.check(err)
	toot39WriteFile(t, filepath.Join(f.work, publish.WorkStateFile), contents, 0o644)
	t.Chdir(f.base)
	return f
}

// sampleBlock returns the text block of ARCHITECTURE.md that starts with prefix,
// with this feed's values in place of the sample's.
func (f *surveyFeed) sampleBlock(prefix string) string {
	f.t.Helper()
	contents, err := os.ReadFile(architecturePath)
	f.check(err)
	_, block, found := strings.Cut(string(contents), "```text\n"+prefix)
	if !found {
		f.t.Fatalf("ARCHITECTURE.md has no block that starts with %q", prefix)
	}
	block, _, _ = strings.Cut(block, "```\n")
	metadata, err := os.ReadFile(filepath.Join(f.work, publish.IndexTorrentFile))
	f.check(err)
	indexHash, err := swarm.MetadataInfoHash(metadata)
	f.check(err)
	whole, err := os.ReadFile(filepath.Join(f.base, "source", "demo", "b.txt"))
	f.check(err)
	return strings.NewReplacer(
		"<address>", f.id.address.String(),
		"0123456789abcdef0123456789abcdef01234567", dataset.FormatDatasetID(indexHash),
		strings.Repeat("1", 40), f.dataset("demo-000001").DatasetID,
		strings.Repeat("2", 64), fmt.Sprintf("%x", sha256.Sum256(whole)),
	).Replace(block)
}

var architecturePath = func() string {
	path, err := filepath.Abs("../../ARCHITECTURE.md")
	if err != nil {
		panic(err)
	}
	return path
}()

// tree lists every file below dir with its contents and times.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var contents []byte
		if info.Mode().IsRegular() {
			contents, err = os.ReadFile(path)
		}
		files[path] = fmt.Sprintf("%v %v %x", info.Mode(), info.ModTime(), sha256.Sum256(contents))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func TestSurveyPrintsTheSampleReport(t *testing.T) {
	f := sampleFeed(t)
	before := tree(t, f.work)
	args := []string{"--piece-check", "--data-dir", "./trumpet-work"}
	_, want, _ := strings.Cut(f.sampleBlock("$ trumpet survey"), "\n")
	code, got, stderr := f.survey(args...)
	if code != 0 || got != want {
		t.Fatalf("exit code %d, report:\n%s\nwant:\n%s\nstderr:\n%s", code, got, want, stderr)
	}
	wantText(t, "stderr", stderr, "Carry public-domain works only.", "a claim by the peer, not proof", "surveying 6 datasets")
	if again := f.must(args...); again != got {
		t.Errorf("a second survey of the same swarm differs:\n%s", again)
	}
	if after := tree(t, f.work); !maps.Equal(before, after) {
		t.Error("the survey changed the directory it read the ledger from")
	}

	tsv := f.must(append(args, "--format", "tsv")...)
	if again := f.must(append(args, "--format", "tsv")...); again != tsv {
		t.Errorf("a second TSV survey of the same swarm differs:\n%s", again)
	}
	lines := strings.Split(tsv, "\n")
	for _, line := range strings.Split(strings.TrimSuffix(f.sampleBlock("trumpet-survey"), "\n"), "\n") {
		if !slices.Contains(lines, line) && !strings.HasPrefix(line, "meta\tfinished") && line != "\t1" {
			t.Errorf("the TSV form lacks the sample line %q:\n%s", line, tsv)
		}
	}
	if !strings.HasPrefix(tsv, "trumpet-survey\t1\nmeta\tfeed\t") {
		t.Errorf("the TSV form starts with %.60q", tsv)
	}

	// The numbers of both forms are the same.
	compared := 0
	rows := parseTSV(t, tsv)
	numbers := []string{"peers", "peer_groups", "full", "full_groups", "piece_checked", "piece_checked_groups", "verified_holders"}
	for _, line := range strings.Split(got, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 || strings.Trim(fields[1], "0123456789") != "" {
			continue // not a row of numbers
		}
		at := slices.IndexFunc(rows, func(row map[string]string) bool { return row["dataset"] == fields[0] || row["path"] == fields[0] })
		if at < 0 {
			t.Errorf("the TSV form has no row for %s", fields[0])
			continue
		}
		columns := numbers
		if rows[at]["path"] != "" {
			columns = append([]string{"parts"}, numbers...)
		}
		compared++
		for i, name := range columns {
			if rows[at][name] != fields[i+1] {
				t.Errorf("%s: %s is %q in TSV and %q in text", fields[0], name, rows[at][name], fields[i+1])
			}
		}
	}
	if compared != 7 {
		t.Errorf("compared %d rows of the two forms, want 7", compared)
	}
	wantRecords := []string{"dataset", "dataset", "dataset", "dataset", "dataset", "file", "dataset",
		"collection", "collection", "feed", "collection_files", "collection_files", "feed_files",
		"collection_checked", "collection_checked", "feed_checked", "collection_verified", "collection_verified", "feed_verified"}
	var records []string
	for _, row := range rows {
		records = append(records, row["record"])
	}
	if !slices.Equal(records, wantRecords) {
		t.Errorf("records %v, want %v", records, wantRecords)
	}
}

// parseTSV reads the records of the TSV form by column name.
func parseTSV(t *testing.T, tsv string) (rows []map[string]string) {
	t.Helper()
	var header []string
	for _, line := range strings.Split(strings.TrimSuffix(tsv, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		switch {
		case fields[0] == "record":
			header = fields
		case header != nil:
			row := make(map[string]string)
			for i, field := range fields {
				row[header[i]] = field
			}
			rows = append(rows, row)
		}
	}
	return rows
}

// find returns the TSV row whose dataset, path or record is name.
func find(t *testing.T, tsv, name string) map[string]string {
	t.Helper()
	for _, row := range parseTSV(t, tsv) {
		if row["dataset"] == name || row["path"] == name || row["record"] == name {
			return row
		}
	}
	t.Fatalf("no row %s in:\n%s", name, tsv)
	return nil
}

func TestSurveyShowsOnlyWhatItMeasured(t *testing.T) {
	f := sampleFeed(t)
	report := f.must()
	if strings.Contains(report, "CHECKED") || strings.Contains(report, "VERIFIED") || strings.Contains(report, "verified") || strings.Contains(report, "piece-checked") {
		t.Errorf("columns nobody asked for:\n%s", report)
	}
	wantText(t, "report", report, "demo-000001       8         5     6         4\n", "demo-000004       0         0     0         0\n",
		"feed: total 6, below 3: 2, below 5: 4, unknown: 0\n")
	if row := find(t, f.must("--format", "tsv"), "b.txt"); row["piece_checked"] != "" || row["verified_holders"] != "" || row["full_groups"] != "2" {
		t.Errorf("TSV row of a split file: %v", row)
	}

	// A lookup that fails and one with too many peers are unknown, not zero.
	f.failing = map[string]bool{"demo-000001": true}
	many := ""
	for i := range 65 {
		many += fmt.Sprintf("%dc ", i)
	}
	f.peers("demo-000004", many)
	// The ledger of a volunteer that holds one dataset, whose client is running.
	data := filepath.Join(t.TempDir(), "data")
	running, err := store.Open(data)
	f.check(err)
	defer running.Close()
	f.check(running.SaveState(f.ledger(map[string]int{"demo-000003": 2})))
	before := tree(t, data)
	code, report, stderr := f.survey("--piece-check", "--data-dir", data)
	if code != 0 {
		t.Fatalf("exit code %d; stderr:\n%s", code, stderr)
	}
	if !maps.Equal(before, tree(t, data)) {
		t.Error("the survey changed the data directory")
	}
	wantText(t, "report", report,
		"demo-000001       ?         ?     ?         ?        ?            ?         -\n",
		"demo-000003       4         3     3         3        3            3         2\n",
		"demo-000004      65        65     ?         ?        ?            ?         -\n",
		"feed: total 6, below 3: 1, below 5: 2, unknown: 2\n",
		"verified holders: total 1 (ledger-covered), below 3: 1, below 5: 1, unknown: 5\n",
		"b.txt       2      4         3     3         2        2            2         -\n")
	wantText(t, "stderr", stderr, "demo-000001", "no DHT node answered", "65 peers, and at most 64")

	// A damaged ledger is unknown everywhere. A folder that is not Trumpet's
	// stops the survey.
	f.check(running.Close())
	f.check(os.WriteFile(filepath.Join(data, "state"), []byte("damaged"), 0o600))
	code, report, stderr = f.survey("--data-dir", data)
	if code != 0 || !strings.Contains(report, "verified holders: total 0 (ledger-covered), below 3: 0, below 5: 0, unknown: 6\n") || !strings.Contains(stderr, "verified holders are unknown") {
		t.Errorf("a damaged ledger: exit code %d\n%s\n%s", code, report, stderr)
	}
	if code, stdout, _ := f.survey("--data-dir", t.TempDir()); code != 1 || stdout != "" || len(f.lookups) != 0 {
		t.Errorf("a foreign folder: exit code %d, %d lookups, stdout %q", code, len(f.lookups), stdout)
	}
}

func TestSurveyLimits(t *testing.T) {
	f := newSurveyFeed(t)
	files := make(map[string]int)
	for i := range 12 {
		files[fmt.Sprintf("%02d.txt", i)] = 3500
	}
	f.publish("demo", files)
	for i := range 12 {
		f.peers(fmt.Sprintf("demo-%06d", i+1), "1c 2c 3c")
		// The same peer in every swarm, at two ports.
		for port := range 2 {
			shared := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: f.base, Port: 7000 + port, IP: "46.0.0.1"})
			f.check(shared.Announce(context.Background(), f.infoHash(fmt.Sprintf("demo-%06d", i+1))))
		}
	}
	f.clock, f.delay = follow.RealClock{}, 700*time.Millisecond
	tsv := f.must("--collection", "demo", "--lookups-per-second", "3", "--connections", "4", "--format", "tsv")
	if row := find(t, tsv, "demo-000001"); row["peers"] != "4" || row["full"] != "3" {
		t.Errorf("two ports of one IP are one peer: %v", row)
	}
	if len(f.lookups) < 13 {
		t.Fatalf("%d lookups, want one per dataset and catalog", len(f.lookups))
	}
	for i, lookup := range f.lookups {
		if i >= 3 && lookup.at.Sub(f.lookups[i-3].at) < time.Second {
			t.Errorf("lookups %d to %d are within one second", i-3, i)
		}
	}
	if took := f.lookups[11].at.Sub(f.lookups[0].at); took > 4*time.Second {
		t.Errorf("12 lookups took %s at 3 a second", took)
	}
	if f.mostOpen != 4 {
		t.Errorf("at most %d connections were open, want 4", f.mostOpen)
	}
}

func TestSurveyScope(t *testing.T) {
	f := newSurveyFeed(t)
	f.publish("demo", map[string]int{"a.txt": 3500, "b.txt": 6000})
	f.publish("other", map[string]int{"b.txt": 6000, "x.txt": 100})
	catalogs := 0
	for _, row := range toot39Verify(t, f.work, f.id).Log.State().Datasets {
		f.peers(row.Name, "1c 2c 3c")
		if row.Collection == "catalog" {
			catalogs++
		}
	}

	tsv := f.must("--collection", "other", "--format", "tsv")
	for _, row := range parseTSV(t, tsv) {
		if row["collection"] != "other" && !strings.HasPrefix(row["record"], "feed") {
			t.Errorf("a row outside the filter: %v", row)
		}
	}
	if row := find(t, tsv, "b.txt"); row["full_groups"] != "3" || row["parts"] != "2" {
		t.Errorf("split file: %v", row)
	}
	if want := "scope\tactive listed datasets of these collections only: other\n"; !strings.Contains(tsv, want) {
		t.Errorf("no %q in:\n%s", want, tsv)
	}
	total, _ := strconv.Atoi(find(t, tsv, "feed")["total"])
	if len(f.lookups) != total+catalogs {
		t.Errorf("%d lookups for %d datasets and %d catalogs", len(f.lookups), total, catalogs)
	}
	if code, stdout, stderr := f.survey("--collection", "missing"); code != 1 || stdout != "" || !strings.Contains(stderr, `"missing"`) {
		t.Errorf("a collection the feed lacks: exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	// Without the dataset that holds a part, the file cannot be had.
	f.operate(index.NewRetire, "demo-000002")
	f.operate(index.NewDelete, "demo-000001")
	report := f.must("--collection", "demo")
	if strings.Contains(report, "demo-000001") || strings.Contains(report, "demo-000002") || strings.Contains(report, "RETIRED") {
		t.Errorf("inactive datasets without --all:\n%s", report)
	}
	wantText(t, "report", report, "b.txt       2      0         0     0         0\n", "split files: total 1, below 3: 1, below 5: 1, unknown: 0\n")
	active := find(t, f.must("--format", "tsv"), "feed")
	tsv = f.must("--all", "--format", "tsv")
	if all := find(t, tsv, "feed"); !maps.Equal(active, all) {
		t.Errorf("--all changes the feed summary from %v to %v", active, all)
	}
	for name, status := range map[string]string{"demo-000001": "deleted", "demo-000002": "retired"} {
		if row := find(t, tsv, name); row["record"] != "inactive" || row["status"] != status || row["full"] != "3" {
			t.Errorf("%s: %v", name, row)
		}
	}
	report = f.must("--all")
	retired, deleted := strings.Index(report, "\nRETIRED"), strings.Index(report, "\nDELETED")
	if summary := strings.Index(report, "\nSUMMARY"); summary < 0 || retired < summary || deleted < retired {
		t.Errorf("the inactive datasets do not follow the summary:\n%s", report)
	}

	// With its other part retired too, the file is out of the feed.
	f.operate(index.NewRetire, "demo-000003")
	tsv = f.must("--format", "tsv")
	for _, row := range parseTSV(t, tsv) {
		if row["record"] == "file" && row["collection"] == "demo" {
			t.Errorf("a file with no part in the feed: %v", row)
		}
	}
	if row := find(t, tsv, "feed_files"); row["total"] != "1" || row["below_3"] != "0" {
		t.Errorf("summary of split files: %v", row)
	}
}

func TestSurveySplitFilesWithoutEveryCatalog(t *testing.T) {
	f := newSurveyFeed(t)
	f.publish("demo", map[string]int{"b.txt": 6000, "y.txt": 6000})
	first := toot39Verify(t, f.work, f.id).Log.State().Datasets
	f.publish("demo", map[string]int{"b.txt": 6100})
	for _, row := range toot39Verify(t, f.work, f.id).Log.State().Datasets {
		f.peers(row.Name, "1c 2c 3c")
	}
	// The later version of b.txt wins.
	tsv := f.must("--format", "tsv")
	latest, err := os.ReadFile(filepath.Join(f.base, "source", "demo", "b.txt"))
	f.check(err)
	if row := find(t, tsv, "b.txt"); row["file_sha256"] != fmt.Sprintf("%x", sha256.Sum256(latest)) || row["full_groups"] != "3" {
		t.Errorf("b.txt: %v", row)
	}
	if !strings.Contains(tsv, "meta\tcomplete\tyes\n") {
		t.Errorf("not complete:\n%s", tsv)
	}

	// With the later catalog out of reach, any split file can have a later
	// version that this survey cannot see.
	f.failing = make(map[string]bool)
	for _, row := range toot39Verify(t, f.work, f.id).Log.State().Datasets[len(first):] {
		if row.Collection == "catalog" {
			f.failing[row.Name] = true
		}
	}
	code, tsv, stderr := f.survey("--format", "tsv")
	if code != 0 || !strings.Contains(tsv, "meta\tcomplete\tno\n") || !strings.Contains(stderr, "no readable catalog") {
		t.Errorf("exit code %d\n%s\n%s", code, tsv, stderr)
	}
	for _, name := range []string{"b.txt", "y.txt"} {
		if row := find(t, tsv, name); row["full_groups"] != "" || row["peers"] != "" {
			t.Errorf("%s has numbers: %v", name, row)
		}
	}
	if row := find(t, tsv, "feed_files"); row["total"] != "2" || row["unknown"] != "2" || row["below_3"] != "0" {
		t.Errorf("summary of split files: %v", row)
	}
	wantText(t, "report", f.must(), "not every catalog could be read")
}

func TestSurveyResume(t *testing.T) {
	f := sampleFeed(t)
	path := filepath.Join(t.TempDir(), "checkpoint")
	args := func(more ...string) []string {
		return append([]string{"--piece-check", "--format", "tsv", "--connections", "1"}, more...)
	}
	want := f.must(args()...)

	ctx, cancel := context.WithCancel(context.Background())
	claims := 0
	f.onClaim = func() {
		if claims++; claims == 14 {
			cancel()
		}
	}
	code, stdout, stderr := f.surveyIn(ctx, args("--checkpoint", path)...)
	f.onClaim = nil
	if code != 130 || stdout != "" {
		t.Fatalf("interrupted: exit code %d, stdout %q, stderr:\n%s", code, stdout, stderr)
	}
	saved, err := os.ReadFile(path)
	f.check(err)
	finished := strings.Count(string(saved), "\ndataset\t")
	if finished == 0 || finished == 6 {
		t.Fatalf("%d finished datasets in the checkpoint; the test needs some, but not all:\n%s", finished, saved)
	}
	// A crash while the file was made can cut the column header short.
	before, _, _ := strings.Cut(string(saved), "dataset_id")
	headless := path + "-headless"
	f.check(os.WriteFile(headless, []byte(before), 0o600))
	// A crash can cut the last line short.
	torn := append(slices.Clone(saved), "dataset\t0123"...)
	f.check(os.WriteFile(path, torn, 0o600))

	for _, refused := range [][]string{
		args("--checkpoint", path),
		{"--resume", path},
		args("--resume", path, "--collection", "demo"),
		args("--resume", path, "--all"),
		args("--resume", path+"-missing"),
		args("--resume", headless),
	} {
		if code, stdout, _ := f.survey(refused...); code != 1 || stdout != "" || len(f.lookups) != 0 {
			t.Errorf("%v: exit code %d, %d lookups, stdout %q", refused, code, len(f.lookups), stdout)
		}
	}
	if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, torn) {
		t.Errorf("a refused checkpoint changed: %v", err)
	}

	if got := f.must(args("--resume", path)...); got != want {
		t.Errorf("the resumed report differs:\n%s\nwant:\n%s", got, want)
	}
	// One more lookup can be for the catalog, which a finished row does not keep.
	if len(f.lookups) != 6-finished && len(f.lookups) != 7-finished {
		t.Errorf("%d lookups after %d of 6 datasets", len(f.lookups), finished)
	}
	if got := f.must(args("--resume", path)...); got != want || len(f.lookups) != 1 {
		t.Errorf("a finished checkpoint: %d lookups, report:\n%s", len(f.lookups), got)
	}

	f.publish("demo", map[string]int{"new.txt": 10})
	if code, _, stderr := f.survey(args("--resume", path)...); code != 1 || !strings.Contains(stderr, "index") {
		t.Errorf("a newer index: exit code %d, stderr:\n%s", code, stderr)
	}
}

func TestSurveyRefusals(t *testing.T) {
	f := newSurveyFeed(t) // no DHT record yet
	if code, stdout, _ := f.survey(); code != retrieveExitUnverified || stdout != "" {
		t.Errorf("an unverified feed: exit code %d, stdout %q", code, stdout)
	}
	for _, args := range [][]string{
		{"--format", "json"}, {"--connections", "0"}, {"--lookups-per-second", "-1"}, {"another"},
		{"--checkpoint", "a", "--resume", "b"}, {"--collection", "a/b"},
		{"--checkpoint", ""}, {"--resume", ""}, {"--data-dir", ""},
	} {
		if code, stdout, stderr := f.survey(args...); code != 2 || stdout != "" || stderr == "" {
			t.Errorf("%v: exit code %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}

	private := newFollowHarness(t, "private", testPolicy, false)
	old := openSurveyClient
	defer func() { openSurveyClient = old }()
	openSurveyClient = func(dataDir string) (survey.Client, func(), error) {
		client := private.swarm.NewClient(swarm.FakeClientConfig{DataDir: dataDir, Port: 4202, IP: "10.0.0.2"})
		return &surveyTestClient{FakeClient: client, f: f}, client.Close, nil
	}
	f.lookups = nil
	code, stdout, stderr := toot39Run(t, "survey", private.address, "--accept-class", "private")
	if code != 1 || stdout != "" || !strings.Contains(stderr, `class is "private"`) || len(f.lookups) != 0 {
		t.Errorf("a class this release does not support: exit code %d, %d lookups, stdout %q, stderr:\n%s", code, len(f.lookups), stdout, stderr)
	}
}
