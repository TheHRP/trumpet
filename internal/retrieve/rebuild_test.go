package retrieve

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// tree returns every path below dir. A file maps to its bytes and a folder to
// "folder".
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if entry.IsDir() {
			found[filepath.ToSlash(rel)] = "folder"
		} else {
			found[filepath.ToSlash(rel)] = "file " + readFile(t, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func wantTree(t *testing.T, got, want map[string]string) {
	t.Helper()
	for path, data := range want {
		if got[path] != data {
			t.Errorf("%s = %.60q, want %.60q", path, got[path], data)
		}
	}
	for path := range got {
		if _, ok := want[path]; !ok {
			t.Errorf("unexpected %s", path)
		}
	}
}

type rebuildRunResult struct {
	RebuildResult
	err    error
	client *feedClient
}

// rebuild runs one rebuild into dest, as the command does.
func (f *feedFixture) rebuild(dest string, change ...func(*RebuildOptions, *feedClient)) rebuildRunResult {
	f.t.Helper()
	work := filepath.Join(dest, ".work")
	client := &feedClient{
		FakeClient: f.swarm.NewClient(swarm.FakeClientConfig{DataDir: work, Port: 4302, IP: "10.0.0.2"}),
		files:      make(map[string][]string),
	}
	defer client.Close()
	opts := RebuildOptions{WorkDir: work}
	for _, apply := range change {
		apply(&opts, client)
	}
	result, err := Rebuild(context.Background(), client, f.address.String(), dest, opts)
	if datasets, _ := os.ReadDir(filepath.Join(work, "datasets")); len(datasets) != 0 {
		f.t.Errorf("%d downloaded datasets were kept on disk", len(datasets))
	}
	f.check(os.RemoveAll(work))
	return rebuildRunResult{RebuildResult: result, err: err, client: client}
}

func (r rebuildRunResult) want(t *testing.T, restored, present int, problems ...string) {
	t.Helper()
	if r.err != nil {
		t.Fatalf("Rebuild: %v", r.err)
	}
	if len(r.Restored) != restored || r.Present != present {
		t.Errorf("restored %q and %d present, want %d and %d", r.Restored, r.Present, restored, present)
	}
	if len(r.Problems) != len(problems) {
		t.Fatalf("Problems = %q, want %d", r.Problems, len(problems))
	}
	for _, want := range problems {
		if !slices.ContainsFunc(r.Problems, func(p string) bool { return strings.Contains(p, want) }) {
			t.Errorf("Problems = %q, want one with %q", r.Problems, want)
		}
	}
}

func offlineFrom(from string) func(*RebuildOptions, *feedClient) {
	return func(o *RebuildOptions, _ *feedClient) { o.From, o.Offline = from, true }
}

// volunteer builds the data directory of a follower that holds the current
// index and every dataset but the ones named.
func (f *feedFixture) volunteer(without ...string) string {
	f.t.Helper()
	dir := f.t.TempDir()
	f.check(os.WriteFile(filepath.Join(dir, "trumpet-data-dir"), []byte("trumpet data directory\nformat 1\n"), 0o644))
	entries, err := os.ReadDir(filepath.Join(f.work, "datasets"))
	f.check(err)
	for _, entry := range entries {
		if !slices.Contains(without, entry.Name()) {
			f.check(os.CopyFS(filepath.Join(dir, entry.Name()), os.DirFS(filepath.Join(f.work, "datasets", entry.Name()))))
		}
	}
	metadata, err := os.ReadFile(filepath.Join(f.work, publish.IndexTorrentFile))
	f.check(err)
	id, err := dataset.TorrentInfoHash(metadata)
	f.check(err)
	versions := filepath.Join(dir, "feeds", f.address.String(), "index")
	f.check(os.CopyFS(filepath.Join(versions, id.String()), os.DirFS(filepath.Join(f.work, publish.IndexDirectory))))
	f.check(os.WriteFile(filepath.Join(versions, "current"), []byte("trumpet-index-pointer 1\n"+id.String()+"\n"), 0o644))
	return dir
}

func TestRebuildEqualsThePublishedTree(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{
		"a.txt": "old", "same.txt": "twin", "e/twin.txt": "twin", "empty": "", "big.bin": bigFile, "grows.bin": "small", "shrinks.bin": bigFile + "x",
	})
	f.publish("demo", map[string]string{"a.txt": "new", "grows.bin": bigFile + "y", "shrinks.bin": "small", "late/one.txt": strings.Repeat("L", 900)})
	f.publish("other", map[string]string{"a.txt": "another"})
	want := tree(t, filepath.Join(f.base, "source"))

	dest := t.TempDir()
	first := f.rebuild(dest)
	first.want(t, 9, 0)
	wantTree(t, tree(t, dest), want)

	// A second run finds everything in place and asks for no data.
	second := f.rebuild(dest)
	second.want(t, 0, 9)
	wantTree(t, tree(t, dest), want)
	for id, files := range second.client.files {
		for _, name := range files {
			if strings.Contains(name, "/") {
				t.Errorf("the second run asked %s for %s", id, name)
			}
		}
	}

	only := t.TempDir()
	f.rebuild(only, func(o *RebuildOptions, _ *feedClient) { o.Collections = []string{"other"} }).want(t, 1, 0)
	wantTree(t, tree(t, only), map[string]string{".": "folder", "other": "folder", "other/a.txt": "file another"})
	for _, name := range []string{"othre", catalog.Collection} {
		if got := f.rebuild(only, func(o *RebuildOptions, _ *feedClient) { o.Collections = []string{name} }); !errors.Is(got.err, ErrNoCollection) {
			t.Errorf("--collection %s: err = %v, want ErrNoCollection", name, got.err)
		}
	}
}

func TestRebuildFromFolders(t *testing.T) {
	f := newFeedFixture(t, "adult")
	old := f.publish("demo", map[string]string{"a.txt": "old", "b.txt": "b"})
	newer := f.publish("demo", map[string]string{"a.txt": "new"})
	big := f.publish("demo", map[string]string{"big.bin": bigFile})
	if len(old) != 1 || len(newer) != 1 || len(big) != 3 {
		t.Fatalf("datasets = %d, %d, %d; want 1, 1, 3", len(old), len(newer), len(big))
	}
	published := tree(t, filepath.Join(f.base, "source"))

	// A folder filled by a stock client: torrent names, no Trumpet files.
	stock := t.TempDir()
	f.check(os.CopyFS(filepath.Join(stock, "trumpet-index-"+f.address.RootStatementID()), os.DirFS(filepath.Join(f.work, publish.IndexDirectory))))
	for _, d := range slices.Concat(old, newer, big) {
		f.check(os.CopyFS(filepath.Join(stock, d.Name), os.DirFS(filepath.Join(f.work, "datasets", d.ID))))
	}
	f.check(os.WriteFile(filepath.Join(stock, old[0].Name, ".DS_Store"), []byte("noise"), 0o644))

	for name, from := range map[string]string{"data directory": f.volunteer(), "work directory": f.work, "stock folder": stock} {
		before := tree(t, from)
		dest := t.TempDir()
		// Offline needs no --accept-class: nothing joins the feed's swarms.
		got := f.rebuild(dest, offlineFrom(from))
		got.want(t, 3, 0)
		if len(got.client.contacted) != 0 {
			t.Errorf("%s: an offline rebuild contacted %v", name, got.client.contacted)
		}
		wantTree(t, tree(t, dest), published)
		wantTree(t, tree(t, from), before)
	}

	// Two datasets are not held. The catalog names their files, so the old
	// a.txt is not passed off as the current one.
	partial := f.volunteer(newer[0].ID, big[1].ID)
	dest := t.TempDir()
	f.rebuild(dest, offlineFrom(partial)).want(t, 1, 0,
		"demo/a.txt: dataset "+newer[0].ID+": it is not in the --from folder",
		"part 2 of 3 is missing: dataset "+big[1].ID)
	stored := func(d publish.DatasetResult) string {
		entries, err := readManifestFile(filepath.Join(f.work, "datasets", d.ID, "manifest"))
		f.check(err)
		return readFile(t, filepath.Join(f.work, "datasets", d.ID, filepath.FromSlash(storedPath(entries[0].Hash))))
	}
	wantTree(t, tree(t, dest), map[string]string{
		".": "folder", "demo": "folder", "demo/b.txt": "file b",
		"demo/big.bin.part0001of0003": "file " + stored(big[0]),
		"demo/big.bin.part0003of0003": "file " + stored(big[2]),
	})

	// With no catalog either, the files of an absent dataset cannot be named.
	var catalogs []string
	for _, row := range f.state().Datasets {
		if row.Collection == catalog.Collection {
			catalogs = append(catalogs, row.DatasetID)
		}
	}
	f.rebuild(t.TempDir(), offlineFrom(f.volunteer(append(catalogs, newer[0].ID)...))).
		want(t, 3, 0, "dataset "+newer[0].Name+" ("+newer[0].ID+") could not be read")

	// The network fills the gaps, behind the class gate, and the parts that
	// were left are used.
	if got := f.rebuild(dest, func(o *RebuildOptions, _ *feedClient) { o.From = partial }); !errors.Is(got.err, ErrClassRefused) {
		t.Fatalf("err = %v, want ErrClassRefused", got.err)
	}
	online := f.rebuild(dest, func(o *RebuildOptions, _ *feedClient) { o.From, o.AcceptClass = partial, "adult" })
	online.want(t, 2, 1)
	wantTree(t, tree(t, dest), published)
	for _, d := range []publish.DatasetResult{old[0], big[0], big[2]} {
		if slices.Contains(online.client.contacted, d.ID) {
			t.Errorf("fetched %s, which the folder holds", d.Name)
		}
	}
}

func (f *feedFixture) state() index.LogState {
	f.t.Helper()
	verified, err := index.VerifyDirectory(f.address, filepath.Join(f.work, publish.IndexDirectory), feedTestNow)
	f.check(err)
	return verified.Log.State()
}

// A damaged or incomplete copy in the folder must not reach the output.
func TestRebuildRefusesADamagedLocalCopy(t *testing.T) {
	f := newFeedFixture(t, "open")
	d := f.publish("demo", map[string]string{"a.txt": "good", "b.txt": "also good"})[0]
	from := f.volunteer()
	f.check(os.Chmod(filepath.Join(from, d.ID, filepath.FromSlash(storedName("good"))), 0o644))
	f.check(os.WriteFile(filepath.Join(from, d.ID, filepath.FromSlash(storedName("good"))), []byte("evil"), 0o644))
	dest := t.TempDir()
	f.rebuild(dest, offlineFrom(from)).want(t, 0, 0, "demo/a.txt: dataset "+d.ID, "demo/b.txt: dataset "+d.ID)
	wantTree(t, tree(t, dest), map[string]string{".": "folder"})
	f.rebuild(dest, func(o *RebuildOptions, _ *feedClient) { o.From = from }).want(t, 2, 0)

	if got := f.rebuild(dest, offlineFrom(t.TempDir())); !errors.Is(got.err, ErrUnverifiedFeed) {
		t.Errorf("a folder with no index: err = %v, want ErrUnverifiedFeed", got.err)
	}
}

func TestRebuildKeepsAWrongFile(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"a.txt": "feed", "b.txt": "b", "big.bin": bigFile})
	dest := t.TempDir()
	f.check(os.MkdirAll(filepath.Join(dest, "demo"), 0o755))
	f.check(os.WriteFile(filepath.Join(dest, "demo", "a.txt"), []byte("mine"), 0o644))
	f.check(os.WriteFile(filepath.Join(dest, "demo", "big.bin"), []byte("mine"), 0o644))
	f.rebuild(dest).want(t, 1, 0, "demo/a.txt: the existing file has different content", "demo/big.bin: the existing file has different content")
	want := tree(t, filepath.Join(f.base, "source"))
	kept := tree(t, dest)
	if kept["demo/a.txt"] != "file mine" || kept["demo/big.bin"] != "file mine" || len(kept) != len(want) {
		t.Errorf("tree = %.200v", kept)
	}
	f.rebuild(dest, func(o *RebuildOptions, _ *feedClient) { o.Overwrite = true }).want(t, 2, 1)
	wantTree(t, tree(t, dest), want)
}

func TestRebuildDatasetStatus(t *testing.T) {
	f := newFeedFixture(t, "open")
	first := f.publish("demo", map[string]string{"a.txt": "old", "gone.txt": "g"})
	second := f.publish("demo", map[string]string{"a.txt": "new"})
	third := f.publish("demo", map[string]string{"c.txt": "c"})
	f.operate(index.NewRetire, second[0].ID)
	f.operate(index.NewDelete, third[0].ID)
	dest := t.TempDir()
	got := f.rebuild(dest)
	got.want(t, 2, 0)
	wantTree(t, tree(t, dest), map[string]string{".": "folder", "demo": "folder", "demo/a.txt": "file old", "demo/gone.txt": "file g"})
	for _, d := range slices.Concat(second, third) {
		if slices.Contains(got.client.contacted, d.ID) {
			t.Errorf("contacted %s", d.Name)
		}
	}
	f.operate(index.NewDelete, first[0].ID)
	f.rebuild(t.TempDir()).want(t, 0, 0)
}

// A frozen feed key does not stop an offline rebuild. What it signed after the
// cutoff does not count.
func TestRebuildUnderAFrozenFeedKey(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"a.txt": "a"})
	indexDir, clean := filepath.Join(f.work, publish.IndexDirectory), filepath.Join(t.TempDir(), "clean")
	verified, err := index.VerifyDirectory(f.address, indexDir, feedTestNow)
	f.check(err)
	f.publish("demo", map[string]string{"junk.txt": "junk"})
	f.check(os.CopyFS(clean, os.DirFS(indexDir)))
	freezeAfter := func(feedAfter string, operator ed25519.PublicKey, operatorAfter string) {
		freeze, err := keys.NewFreezeStatement(verified.Root.StatementID(), 2, verified.KeyStatements[0].StatementID(), f.feedKey.PublicKey(), feedAfter, operator, operatorAfter)
		f.check(err)
		for fill := byte(1); fill <= 3; fill++ {
			trustee, err := keys.NewFromSeed(bytes.Repeat([]byte{fill}, 32))
			f.check(err)
			freeze = freeze.AddSignature(trustee)
		}
		f.check(os.WriteFile(filepath.Join(indexDir, filepath.FromSlash(index.KeyStatementPath(freeze))), freeze.Encode(), 0o644))
	}
	freezeAfter(verified.Log.Head, nil, "")
	dest := t.TempDir()
	f.rebuild(dest, offlineFrom(f.volunteer())).want(t, 1, 0)
	wantTree(t, tree(t, dest), map[string]string{".": "folder", "demo": "folder", "demo/a.txt": "file a"})

	// Without its cutoff a freeze leaves open which entries count: adds by a feed key,
	// and deletes by an operator key, whose files would be missing without a word.
	for name, lacks := range map[string]func(){
		"operator key": func() { freezeAfter(verified.Log.Head, f.operator.PublicKey(), strings.Repeat("a", 51)+"q") },
		"feed key":     func() { freezeAfter(strings.Repeat("a", 51)+"q", nil, "") },
	} {
		lacks()
		if got := f.rebuild(t.TempDir(), offlineFrom(f.volunteer())); !errors.Is(got.err, ErrUnverifiedFeed) || !strings.Contains(got.err.Error(), "after an entry that this index does not have") {
			t.Errorf("%s: Rebuild with a cutoff that the index lacks = %v", name, got.err)
		}
		f.check(os.RemoveAll(indexDir))
		f.check(os.CopyFS(indexDir, os.DirFS(clean)))
	}
}

// A feed key holder can sign a dataset whose manifest points outside the
// destination. The publish code never writes one, so this builds it by hand.
func TestRebuildRefusesAHostilePathAndContinues(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"a.txt": "fine"})
	dir := filepath.Join(f.base, "hostile")
	stored := storedName("evil")
	f.check(os.MkdirAll(filepath.Join(dir, stored[:2]), 0o755))
	f.check(os.WriteFile(filepath.Join(dir, filepath.FromSlash(stored)), []byte("evil"), 0o644))
	f.check(os.WriteFile(filepath.Join(dir, "manifest"), []byte(stored[3:]+"  ../../escaped.txt\n"), 0o644))
	torrent, err := f.seeder.SeedNamed(context.Background(), dir, "demo-000002", swarm.DefaultPieceLength)
	f.check(err)

	workIndex := filepath.Join(f.work, publish.IndexDirectory)
	verified, err := index.VerifyDirectory(f.address, workIndex, feedTestNow)
	f.check(err)
	entry, err := index.NewAdd(verified.Log.Head, dataset.FormatDatasetID(torrent.InfoHash), "demo-000002", 100, "demo", 1, f.feedKey)
	f.check(err)
	var segments [][]index.Entry
	for _, segment := range verified.Log.Segments {
		segments = append(segments, segment.Entries)
	}
	f.check(index.WriteDirectory(workIndex, verified.Root, verified.KeyStatements, verified.PolicyText, append(segments, []index.Entry{entry})))
	f.seedIndex(func(dir string) []byte {
		order, err := index.DirectoryFileOrder(dir)
		f.check(err)
		torrent, err := swarm.BuildOrderedTorrent(context.Background(), dir, "trumpet-index-"+f.address.RootStatementID(), index.IndexPieceSize, order)
		f.check(err)
		return torrent.Metadata
	})

	outer := t.TempDir()
	dest := filepath.Join(outer, "one", "two")
	f.rebuild(dest).want(t, 1, 0, "unsafe path")
	wantTree(t, tree(t, outer), map[string]string{
		".": "folder", "one": "folder", "one/two": "folder", "one/two/demo": "folder", "one/two/demo/a.txt": "file fine",
	})
}

// cancelClient ends the rebuild when it is asked for a stored file of the
// trigger dataset.
type cancelClient struct {
	*feedClient
	trigger string
	cancel  context.CancelFunc
}

func (c cancelClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	if dataset.FormatDatasetID(infoHash) == c.trigger && strings.Contains(files[0], "/") {
		c.cancel()
	}
	return c.feedClient.Fetch(ctx, infoHash, dir, files, progress)
}

func TestRebuildResumesAnInterruptedRun(t *testing.T) {
	f := newFeedFixture(t, "open")
	small := f.publish("demo", map[string]string{"a.txt": "a"})
	parts := f.publish("demo", map[string]string{"big.bin": bigFile})
	dest := t.TempDir()
	work := filepath.Join(dest, ".work")
	ctx, cancel := context.WithCancel(context.Background())
	client := cancelClient{
		feedClient: &feedClient{FakeClient: f.swarm.NewClient(swarm.FakeClientConfig{DataDir: work, Port: 4303, IP: "10.0.0.3"}), files: make(map[string][]string)},
		trigger:    parts[2].ID, cancel: cancel,
	}
	result, err := Rebuild(ctx, client, f.address.String(), dest, RebuildOptions{WorkDir: work})
	client.Close()
	f.check(os.RemoveAll(work))
	if !errors.Is(err, context.Canceled) || !slices.Equal(result.Restored, []string{"demo/a.txt"}) {
		t.Fatalf("restored %v, err = %v; want a.txt and context.Canceled", result.Restored, err)
	}

	got := f.rebuild(dest)
	got.want(t, 1, 1)
	wantTree(t, tree(t, dest), tree(t, filepath.Join(f.base, "source")))
	for _, d := range []publish.DatasetResult{small[0], parts[0], parts[1]} {
		if files := got.client.files[d.ID]; slices.ContainsFunc(files, func(name string) bool { return strings.Contains(name, "/") }) {
			t.Errorf("fetched %s again: %v", d.Name, files)
		}
	}
}

// A join appends to the first part's file in place. Whatever point it was
// killed at, the next run finishes it without the parts already appended.
func TestRebuildFinishesAKilledJoin(t *testing.T) {
	f := newFeedFixture(t, "open")
	datasets := f.publish("demo", map[string]string{"big.bin": bigFile})
	var parts []string
	for _, d := range datasets {
		entries, err := readManifestFile(filepath.Join(f.work, "datasets", d.ID, "manifest"))
		f.check(err)
		parts = append(parts, readFile(t, filepath.Join(f.work, "datasets", d.ID, filepath.FromSlash(storedPath(entries[0].Hash)))))
	}
	const name = "big.bin.part000"
	for what, files := range map[string]map[string]string{
		"while appending part 2":       {"1": parts[0] + parts[1][:7], "2": parts[1], "3": parts[2]},
		"before removing part 2":       {"1": parts[0] + parts[1], "2": parts[1], "3": parts[2]},
		"after removing part 2":        {"1": parts[0] + parts[1], "3": parts[2]},
		"before the rename":            {"1": bigFile},
		"with bytes after the last":    {"1": bigFile + "junk"},
		"part 3 lost after the append": {"1": parts[0] + parts[1]},
	} {
		dest := t.TempDir()
		f.check(os.MkdirAll(filepath.Join(dest, "demo"), 0o755))
		for number, data := range files {
			f.check(os.WriteFile(filepath.Join(dest, "demo", name+number+"of0003"), []byte(data), 0o644))
		}
		got := f.rebuild(dest)
		got.want(t, 1, 0)
		wantTree(t, tree(t, dest), tree(t, filepath.Join(f.base, "source")))
		fetched := 0
		for _, files := range got.client.files {
			fetched += len(slices.DeleteFunc(slices.Clone(files), func(name string) bool { return !strings.Contains(name, "/") }))
		}
		if want := strings.Count(what, "lost"); fetched != want {
			t.Errorf("%s: fetched %d parts, want %d", what, fetched, want)
		}
	}
}

// A dataset that stops sending is reported and does not block the rest.
func TestRebuildReportsAStalledDataset(t *testing.T) {
	// In the bubble the clock moves only while every goroutine is blocked, so
	// the timeout ends the hung dataset and never one on a busy machine.
	synctest.Test(t, func(t *testing.T) {
		f := newFeedFixture(t, "open")
		f.publish("demo", map[string]string{"a.txt": "a"})
		stalled := f.publish("demo", map[string]string{"b.txt": "b"})[0]
		f.rebuild(t.TempDir(), func(o *RebuildOptions, c *feedClient) {
			o.StallTimeout = 50 * time.Millisecond
			c.hang = stalled.ID
		}).want(t, 1, 0, "demo/b.txt: dataset "+stalled.ID)
	})
}

// On a filesystem that ignores case, --overwrite must not replace one file of
// the feed with another.
func TestRebuildNamesTheFilesystemMerges(t *testing.T) {
	probe := t.TempDir()
	if err := os.WriteFile(filepath.Join(probe, "a"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(probe, "A")); err != nil {
		t.Skip("this filesystem keeps the two names apart")
	}
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"a.txt": "one"})
	f.check(os.Remove(filepath.Join(f.base, "source", "demo", "a.txt")))
	f.publish("demo", map[string]string{"A.txt": "two"})
	dest := t.TempDir()
	for range 2 {
		got := f.rebuild(dest, func(o *RebuildOptions, _ *feedClient) { o.Overwrite = true })
		if len(got.Problems) != 1 || !strings.Contains(got.Problems[0], "the same name as another file") {
			t.Fatalf("err = %v, problems = %q", got.err, got.Problems)
		}
	}
}

func TestRebuildSourceOverlap(t *testing.T) {
	from := filepath.Join(t.TempDir(), "from")
	if err := os.MkdirAll(filepath.Join(from, "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	beside := filepath.Join(filepath.Dir(from), "out")
	refused := []string{from, filepath.Join(from, "new", "out"), filepath.Dir(from)}
	link := filepath.Join(filepath.Dir(from), "link")
	if err := os.Symlink(filepath.Join(from, "deep"), link); err == nil {
		refused = append(refused, filepath.Join(link, "out"))
	}
	for _, dest := range refused {
		if err := CheckSourceFolder(from, dest); !errors.Is(err, ErrSourceOverlap) {
			t.Errorf("CheckSourceFolder(%s) = %v, want ErrSourceOverlap", dest, err)
		}
	}
	if err := CheckSourceFolder(from, beside); err != nil {
		t.Errorf("a folder beside it: %v", err)
	}
	if err := CheckSourceFolder(filepath.Join(from, "missing"), beside); err == nil {
		t.Error("a missing source folder was accepted")
	}
}

func TestRebuildProgressHidesControlCharacters(t *testing.T) {
	f := newFeedFixture(t, "open")
	f.publish("demo", map[string]string{"a.txt": "a"})
	var stderr bytes.Buffer
	f.rebuild(t.TempDir(), func(o *RebuildOptions, _ *feedClient) { o.Stderr = &stderr }).want(t, 1, 0)
	if !strings.Contains(stderr.String(), "feed class: open") || strings.Contains(stderr.String(), "\x1b") {
		t.Errorf("stderr = %q", stderr.String())
	}
}
