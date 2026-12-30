package retrieve

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var feedTestNow = time.Unix(1700000000, 0).UTC()

// feedFixture is an archive that publishes with the real publish code under a
// 1,200-byte cap, seeded into a fake swarm.
type feedFixture struct {
	t        *testing.T
	swarm    *swarm.FakeSwarm
	seeder   *swarm.FakeClient
	base     string
	work     string
	feedKey  keys.Key
	operator keys.Key
	address  keys.FeedAddress
	sequence int64
	last     publish.Result
}

func newFeedFixture(t *testing.T, class string) *feedFixture {
	t.Helper()
	key := func(fill byte) keys.Key {
		k, err := keys.NewFromSeed(bytes.Repeat([]byte{fill}, 32))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	base := t.TempDir()
	f := &feedFixture{t: t, base: base, work: filepath.Join(base, "work"), feedKey: key(7), operator: key(6), swarm: swarm.NewFakeSwarm()}
	f.seeder = f.swarm.NewClient(swarm.FakeClientConfig{DataDir: base, Port: 4301, IP: "10.0.0.1"})

	var trustees []ed25519.PublicKey
	for i := range keys.RootTrusteeCount {
		trustees = append(trustees, key(byte(i+1)).PublicKey())
	}
	policy := []byte("Carry openly licensed works only.\x1b[2J\n")
	policyHash := sha256.Sum256(policy)
	root, err := keys.NewRootStatement(trustees, f.operator.PublicKey(), class, policyHash[:])
	f.check(err)
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), f.feedKey.PublicKey())
	f.check(err)
	statement = statement.AddSignature(f.operator)
	f.address, err = keys.NewFeedAddress(root.Bytes(), f.feedKey.PublicKey())
	f.check(err)

	f.check(os.WriteFile(filepath.Join(base, "root.txt"), root.Bytes(), 0o644))
	f.check(os.WriteFile(filepath.Join(base, "policy.txt"), policy, 0o644))
	f.check(os.WriteFile(filepath.Join(base, "statement.txt"), statement.Encode(), 0o644))
	f.check(f.feedKey.Save(filepath.Join(base, "feed.key")))

	ctx := context.Background()
	rootItem, err := feed.SignRootItem(f.address, root, f.feedKey)
	f.check(err)
	f.check(feed.PutRootItem(ctx, f.swarm.DHT, rootItem))
	salt, err := feed.StatementSalt(f.address.RootHash, keys.KindNewFeedKey)
	f.check(err)
	item := feed.Item{Salt: salt, Sequence: 1, Value: feed.EncodeStatementValue(statement.Encode())}
	copy(item.Key[:], f.operator.PublicKey())
	copy(item.Signature[:], f.operator.Sign(swarm.SigningBytes(salt, 1, item.Value)))
	f.check(feed.PutStatementItem(ctx, f.swarm.DHT, item))
	return f
}

func (f *feedFixture) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// publish adds files to a collection, publishes it and seeds the result. It
// returns the ordinary datasets the run added.
func (f *feedFixture) publish(collection string, files map[string]string) []publish.DatasetResult {
	f.t.Helper()
	source := filepath.Join(f.base, "source", collection)
	for path, data := range files {
		target := filepath.Join(source, filepath.FromSlash(path))
		f.check(os.MkdirAll(filepath.Dir(target), 0o755))
		f.check(os.WriteFile(target, []byte(data), 0o644))
	}
	result, err := publish.Run(context.Background(), publish.Options{
		SourceDir: source, Collection: collection, Weight: 1, WorkDir: f.work, Copy: true, SizeCap: 1200,
		FeedKeyPath: filepath.Join(f.base, "feed.key"), RootPath: filepath.Join(f.base, "root.txt"),
		PolicyPath: filepath.Join(f.base, "policy.txt"), KeyStatementPaths: []string{filepath.Join(f.base, "statement.txt")},
		Now: feedTestNow,
	})
	f.check(err)
	f.last = result
	f.seed()
	return slices.DeleteFunc(slices.Clone(result.Datasets), func(d publish.DatasetResult) bool { return d.Collection == catalog.Collection })
}

// catalogs returns the catalog datasets the last publish added.
func (f *feedFixture) catalogs() []publish.DatasetResult {
	return slices.DeleteFunc(slices.Clone(f.last.Datasets), func(d publish.DatasetResult) bool { return d.Collection != catalog.Collection })
}

// operate appends one operator entry and seeds the new index.
func (f *feedFixture) operate(newEntry func(previous, target string, signWith ...keys.Key) (index.Entry, error), target string) {
	f.t.Helper()
	verified, err := index.VerifyDirectory(f.address, filepath.Join(f.work, publish.IndexDirectory), feedTestNow)
	f.check(err)
	entry, err := newEntry(verified.Log.Head, target, f.operator)
	f.check(err)
	path := filepath.Join(f.t.TempDir(), "entry")
	f.check(os.WriteFile(path, entry.Bytes(), 0o644))
	_, err = publish.Append(publish.AppendOptions{WorkDir: f.work, EntryPaths: []string{path}, NoSeed: true, Now: feedTestNow})
	f.check(err)
	f.seed()
}

// seed seeds every published dataset and the current index, and puts the
// DHT record.
func (f *feedFixture) seed() {
	f.t.Helper()
	ctx := context.Background()
	entries, err := os.ReadDir(filepath.Join(f.work, "datasets"))
	f.check(err)
	for _, entry := range entries {
		metadata, err := os.ReadFile(filepath.Join(f.work, "torrents", entry.Name()+".torrent"))
		f.check(err)
		_, err = f.seeder.SeedTorrent(ctx, metadata, filepath.Join(f.work, "datasets", entry.Name()))
		f.check(err)
	}
	metadata, err := os.ReadFile(filepath.Join(f.work, publish.IndexTorrentFile))
	f.check(err)
	f.seedIndex(func(string) []byte { return metadata })
}

// seedIndex seeds a copy of the current index directory. change may alter the
// copy and returns the torrent metadata to seed it with.
func (f *feedFixture) seedIndex(change func(dir string) []byte) {
	f.t.Helper()
	f.sequence++
	dir := filepath.Join(f.base, fmt.Sprintf("index-%d", f.sequence))
	f.check(os.CopyFS(dir, os.DirFS(filepath.Join(f.work, publish.IndexDirectory))))
	torrent, err := f.seeder.SeedTorrent(context.Background(), change(dir), dir)
	f.check(err)
	record, err := feed.SignRecord(f.address.RootHash, torrent.InfoHash, f.sequence, f.feedKey)
	f.check(err)
	f.check(feed.PutRecord(context.Background(), f.swarm.DHT, record.Item))
}

func (f *feedFixture) stop(id string) {
	f.t.Helper()
	parsed, err := dataset.ParseDatasetID(id)
	f.check(err)
	f.check(f.seeder.StopSeeding(parsed.InfoHash()))
}

// feedClient records every dataset a retrieve contacts and every file it asks
// for. A Fetch of the hang dataset waits for its context.
type feedClient struct {
	*swarm.FakeClient
	contacted []string
	files     map[string][]string
	hang      string
}

func (c *feedClient) FetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	c.contacted = append(c.contacted, dataset.FormatDatasetID(infoHash))
	return c.FakeClient.FetchMetadata(ctx, infoHash)
}

func (c *feedClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	id := dataset.FormatDatasetID(infoHash)
	c.contacted = append(c.contacted, id)
	c.files[id] = append(c.files[id], files...)
	if id == c.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return c.FakeClient.Fetch(ctx, infoHash, dir, files, progress)
}

type feedRunResult struct {
	FeedResult
	err    error
	dest   string
	stderr string
	client *feedClient
}

func (f *feedFixture) retrieve(pattern string, change ...func(*FeedOptions, *feedClient)) feedRunResult {
	f.t.Helper()
	dest := f.t.TempDir()
	work := filepath.Join(dest, ".work")
	client := &feedClient{
		FakeClient: f.swarm.NewClient(swarm.FakeClientConfig{DataDir: work, Port: 4302, IP: "10.0.0.2"}),
		files:      make(map[string][]string),
	}
	defer client.Close()
	var stderr bytes.Buffer
	opts := FeedOptions{Options: Options{Pattern: regexp.MustCompile(pattern), WorkDir: work, Stderr: &stderr}}
	for _, apply := range change {
		apply(&opts, client)
	}
	result, err := RetrieveFeed(context.Background(), client, f.address.String(), dest, opts)
	f.check(os.RemoveAll(work))
	return feedRunResult{FeedResult: result, err: err, dest: dest, stderr: stderr.String(), client: client}
}

// wantFiles checks the exact set of files below the destination.
func (r feedRunResult) wantFiles(t *testing.T, want map[string]string) {
	t.Helper()
	if r.err != nil {
		t.Fatalf("RetrieveFeed: %v", r.err)
	}
	got := make(map[string]string)
	err := filepath.WalkDir(r.dest, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(r.dest, path)
		got[filepath.ToSlash(rel)] = readFile(t, path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range want {
		if got[path] != data {
			t.Errorf("%s = %.40q (%d bytes), want %.40q (%d bytes)", path, got[path], len(got[path]), data, len(data))
		}
		delete(got, path)
	}
	for path := range got {
		t.Errorf("unexpected output %s", path)
	}
	if len(r.Written) != len(want) {
		t.Errorf("Written = %v, want %d paths", r.Written, len(want))
	}
}

func (r feedRunResult) wantProblem(t *testing.T, parts ...string) {
	t.Helper()
	if len(r.Problems) != 1 {
		t.Fatalf("Problems = %q, want one", r.Problems)
	}
	for _, part := range parts {
		if !strings.Contains(r.Problems[0], part) {
			t.Errorf("problem %q lacks %q", r.Problems[0], part)
		}
	}
}

func storedName(data string) string {
	sum := sha256.Sum256([]byte(data))
	return storedPath(hex.EncodeToString(sum[:]))
}

// bigFile needs three parts under the 1,200-byte cap.
var bigFile = strings.Repeat("abcdefghi\n", 300)

func TestFeedRetrievesOneFileAndAsksForNothingElse(t *testing.T) {
	f := newFeedFixture(t, "open")
	small := f.publish("demo", map[string]string{"docs/xyz.pdf": "the pdf", "docs/xyz.txt": "the text"})
	other := f.publish("demo", map[string]string{"late.txt": strings.Repeat("L", 900)})

	got := f.retrieve(`xyz\.pdf$`)
	got.wantFiles(t, map[string]string{"demo/docs/xyz.pdf": "the pdf"})
	if len(got.Problems) != 0 {
		t.Errorf("Problems = %q", got.Problems)
	}
	if len(small) != 1 || len(other) != 1 {
		t.Fatalf("datasets = %v, %v; want one each", small, other)
	}
	if want := []string{"manifest", storedName("the pdf")}; !slices.Equal(got.client.files[small[0].ID], want) {
		t.Errorf("asked %s for %v, want %v", small[0].ID, got.client.files[small[0].ID], want)
	}
	if slices.Contains(got.client.contacted, other[0].ID) {
		t.Error("contacted a dataset that holds no match")
	}
	if !strings.Contains(got.stderr, "feed class: open") || !strings.Contains(got.stderr, "openly licensed") || strings.Contains(got.stderr, "\x1b") {
		t.Errorf("class and policy display = %q", got.stderr)
	}
}

func TestFeedLaterVersionWins(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"a.txt": "old", "grows.bin": "small", "shrinks.bin": bigFile})
	f.publish("demo", map[string]string{"a.txt": "new", "grows.bin": bigFile, "shrinks.bin": "small"})
	f.retrieve(`.`).wantFiles(t, map[string]string{"demo/a.txt": "new", "demo/grows.bin": bigFile, "demo/shrinks.bin": "small"})
}

func TestFeedJoinsPartsFromThreeDatasets(t *testing.T) {
	f := newFeedFixture(t, "open")
	parts := f.publish("demo", map[string]string{"big.bin": bigFile})
	if len(parts) != 3 {
		t.Fatalf("got %d part datasets, want 3", len(parts))
	}
	f.retrieve(`big\.bin$`).wantFiles(t, map[string]string{"demo/big.bin": bigFile})

	list := f.retrieve(`big\.bin$`, func(o *FeedOptions, _ *feedClient) { o.List = true })
	list.wantFiles(t, nil)
	if len(list.Matches) != 1 || list.Matches[0].Size != int64(len(bigFile)) || list.Matches[0].Collection != "demo" ||
		!slices.Equal(list.Matches[0].Datasets, []string{parts[0].ID, parts[1].ID, parts[2].ID}) {
		t.Errorf("Matches = %+v", list.Matches)
	}
	for _, part := range parts {
		if files := list.client.files[part.ID]; len(files) != 0 {
			t.Errorf("--list asked %s for %v", part.ID, files)
		}
	}
}

func TestFeedMissingPartWritesNothingForThatFile(t *testing.T) {
	// In the bubble the clock moves only while every goroutine is blocked, so
	// the timeout ends the hung dataset and never one on a busy machine.
	synctest.Test(t, func(t *testing.T) {
		f := newFeedFixture(t, "open")
		f.publish("demo", map[string]string{"a.txt": "fine"})
		parts := f.publish("demo", map[string]string{"big.bin": bigFile})
		want := map[string]string{"demo/a.txt": "fine"}

		hung := f.retrieve(`.`, func(o *FeedOptions, c *feedClient) {
			o.StallTimeout = 50 * time.Millisecond
			c.hang = parts[1].ID
		})
		hung.wantFiles(t, want)
		hung.wantProblem(t, "demo/big.bin", "part 2 of 3", parts[1].ID, ErrStalled.Error())

		f.stop(parts[1].ID)
		stopped := f.retrieve(`.`)
		stopped.wantFiles(t, want)
		stopped.wantProblem(t, "demo/big.bin", "part 2 of 3", parts[1].ID)
		if files := stopped.client.files[parts[0].ID]; !slices.Equal(files, []string{"manifest", "wholes"}) {
			t.Errorf("downloaded data for a file that could not be completed: %v", files)
		}

		f.operate(index.NewDelete, parts[1].ID)
		deleted := f.retrieve(`.`)
		deleted.wantFiles(t, want)
		deleted.wantProblem(t, "demo/big.bin", "part 2 of 3 is missing")
	})
}

func TestFeedCollections(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"same.txt": "one"})
	f.publish("other", map[string]string{"same.txt": "two"})
	f.retrieve(`same\.txt$`).wantFiles(t, map[string]string{"demo/same.txt": "one", "other/same.txt": "two"})
	f.retrieve(`same\.txt$`, func(o *FeedOptions, _ *feedClient) { o.Collection = "other" }).
		wantFiles(t, map[string]string{"other/same.txt": "two"})
	f.retrieve(`^demo/same`).wantFiles(t, map[string]string{"demo/same.txt": "one"})
}

func TestFeedClassGate(t *testing.T) {
	f := newFeedFixture(t, "adult")
	published := f.publish("demo", map[string]string{"a.txt": "x"})
	for _, accept := range []string{"", "open", "Adult"} {
		got := f.retrieve(`a`, func(o *FeedOptions, _ *feedClient) { o.AcceptClass = accept })
		if !errors.Is(got.err, ErrClassRefused) {
			t.Fatalf("--accept-class %q: err = %v, want ErrClassRefused", accept, got.err)
		}
		for _, d := range append(published, f.catalogs()...) {
			if slices.Contains(got.client.contacted, d.ID) {
				t.Errorf("contacted dataset %s before the class was accepted", d.Name)
			}
		}
	}
	f.retrieve(`a`, func(o *FeedOptions, _ *feedClient) { o.AcceptClass = "adult" }).
		wantFiles(t, map[string]string{"demo/a.txt": "x"})
}

func TestFeedUnverifiedIndexStopsBeforeAnyDataset(t *testing.T) {
	f := newFeedFixture(t, "open")
	published := f.publish("demo", map[string]string{"a.txt": "x"})
	f.seedIndex(func(dir string) []byte {
		order, err := index.DirectoryFileOrder(dir)
		f.check(err)
		segment := filepath.Join(dir, filepath.FromSlash(order[slices.IndexFunc(order, func(p string) bool {
			return strings.HasPrefix(p, index.IndexSegmentsDirectory+"/")
		})]))
		data := readFile(t, segment)
		f.check(os.Chmod(segment, 0o644))
		f.check(os.WriteFile(segment, []byte(strings.Replace(data, "demo-000001", "demo-000009", 1)), 0o644))
		torrent, err := swarm.BuildOrderedTorrent(context.Background(), dir, "trumpet-index-"+f.address.RootStatementID(), index.IndexPieceSize, order)
		f.check(err)
		return torrent.Metadata
	})
	got := f.retrieve(`a`)
	if !errors.Is(got.err, ErrUnverifiedFeed) {
		t.Fatalf("err = %v, want ErrUnverifiedFeed", got.err)
	}
	for _, d := range append(published, f.catalogs()...) {
		if slices.Contains(got.client.contacted, d.ID) {
			t.Errorf("contacted dataset %s from an unverified index", d.Name)
		}
	}
}

func TestFeedDatasetStatus(t *testing.T) {
	f := newFeedFixture(t, "open")
	first := f.publish("demo", map[string]string{"a.txt": "old"})
	second := f.publish("demo", map[string]string{"a.txt": "new", "b.txt": "b"})

	f.operate(index.NewRetire, second[0].ID)
	f.retrieve(`.`).wantFiles(t, map[string]string{"demo/a.txt": "new", "demo/b.txt": "b"})

	f.operate(index.NewDelete, second[0].ID)
	deleted := f.retrieve(`.`)
	deleted.wantFiles(t, map[string]string{"demo/a.txt": "old"})
	if slices.Contains(deleted.client.contacted, second[0].ID) {
		t.Error("contacted a deleted dataset")
	}

	f.operate(index.NewDelete, first[0].ID)
	if got := f.retrieve(`.`); !errors.Is(got.err, ErrNoMatch) || len(got.Matches) != 0 {
		t.Fatalf("every dataset deleted: matches = %v, err = %v; want ErrNoMatch", got.Matches, got.err)
	}
}

func TestFeedReadsManifestsWhenNoCatalogCoversADataset(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"a.txt": "old", "big.bin": bigFile})
	second := f.publish("demo", map[string]string{"a.txt": "new"})
	want := map[string]string{"demo/a.txt": "new"}
	for _, d := range f.catalogs() {
		f.stop(d.ID)
	}
	unavailable := f.retrieve(`a\.txt$`)
	unavailable.wantFiles(t, want)
	if len(unavailable.Problems) != 0 || !strings.Contains(unavailable.stderr, "cannot be used") {
		t.Errorf("problems = %q, stderr = %q", unavailable.Problems, unavailable.stderr)
	}

	for _, d := range f.catalogs() {
		f.operate(index.NewDelete, d.ID)
	}
	f.retrieve(`a\.txt$`).wantFiles(t, want)

	// With neither a catalog nor a holder, the newer version is unknown. The
	// result must say so rather than pass the old version off as complete.
	f.stop(second[0].ID)
	incomplete := f.retrieve(`a\.txt$`)
	incomplete.wantFiles(t, map[string]string{"demo/a.txt": "old"})
	incomplete.wantProblem(t, second[0].ID, "could not be searched")
	if none := f.retrieve(`nothing`); none.err != nil || len(none.Problems) != 1 {
		t.Errorf("incomplete search with no match: err = %v, problems = %q", none.err, none.Problems)
	}
}

// A catalog is only a hint. A line that the dataset's own manifest does not
// have is refused, whatever the catalog says.
func TestFeedRefusesACatalogLineTheDatasetDoesNotHave(t *testing.T) {
	content := []byte("data")
	_, client, id, dest, work := newTestRetrieve(t, testDataset{
		manifest: []dataset.Entry{entryFor("real.txt", content)},
		contents: map[string][]byte{"real.txt": content},
	})
	run := &feedRun{client: client, work: work, datasets: make(map[string]*feedDataset)}
	plans, err := run.plan(context.Background(), []catalog.SearchResult{{
		Collection: "demo", Path: "fake.txt", FullPath: "demo/fake.txt", DatasetID: id.String(),
		Hash: entryFor("", content).Hash, WholeHash: entryFor("", content).Hash,
	}})
	if err != nil || len(plans) != 0 || len(run.result.Problems) != 1 || !strings.Contains(run.result.Problems[0], "does not have the line") {
		t.Fatalf("plans = %v, problems = %q, err = %v", plans, run.result.Problems, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "demo")); !os.IsNotExist(err) {
		t.Errorf("output exists: %v", err)
	}
}

func TestFeedKeepsExistingFiles(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"a.txt": "feed"})
	dest := t.TempDir()
	f.check(os.MkdirAll(filepath.Join(dest, "demo"), 0o755))
	f.check(os.WriteFile(filepath.Join(dest, "demo", "a.txt"), []byte("mine"), 0o644))
	for _, overwrite := range []bool{false, true} {
		work := filepath.Join(dest, ".work")
		client := f.swarm.NewClient(swarm.FakeClientConfig{DataDir: work, Port: 4303, IP: "10.0.0.3"})
		_, err := RetrieveFeed(context.Background(), client, f.address.String(), dest, FeedOptions{
			Options: Options{Pattern: regexp.MustCompile("a"), WorkDir: work, Overwrite: overwrite},
		})
		client.Close()
		f.check(os.RemoveAll(work))
		want := "mine"
		if overwrite {
			want = "feed"
		} else if !errors.Is(err, ErrOutputExists) {
			t.Errorf("err = %v, want ErrOutputExists", err)
		}
		if got := readFile(t, filepath.Join(dest, "demo", "a.txt")); got != want {
			t.Errorf("overwrite=%v: a.txt = %q, want %q", overwrite, got, want)
		}
	}
}
