package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/retrieve"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestRetrieveUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"retrieve"}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	for _, want := range []string{"usage: trumpet retrieve", "unanchored", `xyz\.pdf$`} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("usage lacks %q:\n%s", want, stderr.String())
		}
	}
}

func TestRetrieveRejectsBadRegex(t *testing.T) {
	var stdout, stderr bytes.Buffer
	id := strings.Repeat("0", dataset.DatasetIDLength)
	if code := run([]string{"retrieve", id, "[", t.TempDir()}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "invalid path regex") {
		t.Fatalf("stderr lacks regex error:\n%s", stderr.String())
	}
}

func TestRetrieveRejectsWrongFirstArgument(t *testing.T) {
	id := strings.Repeat("0", dataset.DatasetIDLength)
	for _, args := range [][]string{
		{"retrieve", "trumpet1-short", ".*", t.TempDir()},
		{"retrieve", strings.ToUpper(id[:39] + "a"), ".*", t.TempDir()},
		{"retrieve", "--collection", "demo", id, ".*", t.TempDir()},
		{"retrieve", "--accept-class", "open", id, ".*", t.TempDir()},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit code = %d, want 2; stderr:\n%s", args, code, stderr.String())
		}
	}
}

// useFakeSwarm makes the retrieve command a client of fake.
func useFakeSwarm(t *testing.T, fake *swarm.FakeSwarm) {
	t.Helper()
	old := openRetrieveClient
	t.Cleanup(func() { openRetrieveClient = old })
	openRetrieveClient = func(dataDir string, port int) (swarm.FollowerClient, func(), error) {
		client := fake.NewClient(swarm.FakeClientConfig{DataDir: dataDir, Port: 4202, IP: "10.0.0.2"})
		return client, func() { client.Close() }, nil
	}
}

func TestRetrieveFromFeed(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	work := filepath.Join(base, "work")
	id := toot39IdentityFor(t, base)
	toot39WriteFile(t, filepath.Join(base, "source", "docs", "xyz.pdf"), []byte("the pdf"), 0o644)
	toot39WriteFile(t, filepath.Join(base, "source", "a.txt"), []byte("a"), 0o644)
	toot39Publish(t, filepath.Join(base, "source"), work, id)

	fake := swarm.NewFakeSwarm()
	useFakeSwarm(t, fake)
	seeder := fake.NewClient(swarm.FakeClientConfig{DataDir: base, Port: 4201, IP: "10.0.0.1"})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	seed := func(torrentPath, dir string) [20]byte {
		t.Helper()
		metadata, err := os.ReadFile(torrentPath)
		must(err)
		torrent, err := seeder.SeedTorrent(ctx, metadata, dir)
		must(err)
		return torrent.InfoHash
	}
	address := id.address.String()
	dest := filepath.Join(t.TempDir(), "out")
	retrieveInto := func(args ...string) (int, string, string) {
		t.Helper()
		code, stdout, stderr := toot39Run(t, append([]string{"retrieve"}, args...)...)
		if left, _ := filepath.Glob(filepath.Join(dest, ".trumpet-retrieve-*")); len(left) != 0 {
			t.Errorf("temporary data left behind: %v", left)
		}
		return code, stdout, stderr
	}

	if code, _, stderr := retrieveInto(address, `xyz\.pdf$`, dest); code != retrieveExitUnverified {
		t.Fatalf("feed not in the DHT: exit code = %d, want %d; stderr:\n%s", code, retrieveExitUnverified, stderr)
	}

	var data [20]byte
	for _, row := range toot39Verify(t, work, id).Log.State().Datasets {
		infoHash := seed(filepath.Join(work, "torrents", row.DatasetID+".torrent"), filepath.Join(work, "datasets", row.DatasetID))
		if row.Collection == "demo" {
			data = infoHash
		}
	}
	indexHash := seed(filepath.Join(work, publish.IndexTorrentFile), filepath.Join(work, publish.IndexDirectory))
	rootItem, err := feed.SignRootItem(id.address, id.root, id.feed)
	must(err)
	must(feed.PutRootItem(ctx, fake.DHT, rootItem))
	statement, err := os.ReadFile(id.stmtPath)
	must(err)
	salt, err := feed.StatementSalt(id.address.RootHash, keys.KindNewFeedKey)
	must(err)
	item := feed.Item{Salt: salt, Sequence: 1, Value: feed.EncodeStatementValue(statement)}
	copy(item.Key[:], id.operator.PublicKey())
	copy(item.Signature[:], id.operator.Sign(swarm.SigningBytes(salt, 1, item.Value)))
	must(feed.PutStatementItem(ctx, fake.DHT, item))
	record, err := feed.SignRecord(id.address.RootHash, indexHash, 1, id.feed)
	must(err)
	must(feed.PutRecord(ctx, fake.DHT, record.Item))

	code, stdout, stderr := retrieveInto("--list", address, `xyz\.pdf$`, dest)
	if want := "docs/xyz.pdf\t7\tdemo\t" + dataset.FormatDatasetID(data) + "\n"; code != 0 || stdout != want {
		t.Fatalf("--list: exit code = %d, stdout = %q, want %q; stderr:\n%s", code, stdout, want, stderr)
	}
	code, stdout, stderr = retrieveInto(address, `xyz\.pdf$`, dest)
	if code != 0 || stdout != "demo/docs/xyz.pdf\nwrote 1 file(s)\n" {
		t.Fatalf("exit code = %d, stdout = %q; stderr:\n%s", code, stdout, stderr)
	}
	got, err := os.ReadFile(filepath.Join(dest, "demo", "docs", "xyz.pdf"))
	must(err)
	if string(got) != "the pdf" {
		t.Fatalf("output = %q", got)
	}
	if code, _, _ := retrieveInto(address, `nothing`, dest); code != retrieveExitNoMatch {
		t.Errorf("no match: exit code = %d, want %d", code, retrieveExitNoMatch)
	}
	must(seeder.StopSeeding(data))
	if code, _, stderr := retrieveInto(address, `a\.txt$`, dest); code != retrieveExitPartial || !strings.Contains(stderr, "demo/a.txt") {
		t.Errorf("no holder: exit code = %d, want %d; stderr:\n%s", code, retrieveExitPartial, stderr)
	}
}

// A feed chooses its paths, so they must not reach the terminal as they are.
func TestRetrieveHidesControlCharacters(t *testing.T) {
	const bad = "a\x1b[2J\nwrote 9 file(s)\u202e.txt"
	result := retrieve.FeedResult{
		Matches:  []retrieve.FeedMatch{{Collection: "demo", Path: bad}},
		Written:  []string{"demo/" + bad},
		Problems: []string{"demo/" + bad + ": no holder"},
	}
	var stdout, stderr bytes.Buffer
	reportFeedRetrieve(result, fmt.Errorf("%w: %s", retrieve.ErrOutputExists, bad), true, "x", &stdout, &stderr)
	for _, output := range []string{stdout.String(), stderr.String()} {
		if strings.ContainsAny(output, "\x1b\u202e") || strings.Count(output, "\n") != 2 || !strings.Contains(output, "a?[2J?wrote 9 file(s)?.txt") {
			t.Errorf("output = %q", output)
		}
	}
}

// A dataset chooses its paths too, and the dataset ID form prints them.
func TestRetrieveDatasetHidesControlCharacters(t *testing.T) {
	const bad = "a\x1b[2J\nwrote 9 file(s)\u202e.txt"
	const shown = "a?[2J?wrote 9 file(s)?.txt"
	content := []byte("data")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	part, err := dataset.PartPath(bad, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	var manifest, wholes bytes.Buffer
	if err := dataset.WriteManifest(&manifest, []dataset.Entry{{Hash: hash, Path: part}}); err != nil {
		t.Fatal(err)
	}
	if err := dataset.WriteWholes(&wholes, []dataset.Entry{{Hash: hash, Path: bad}}); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	dir := filepath.Join(base, "dataset")
	toot39WriteFile(t, filepath.Join(dir, hash[:2], hash), content, 0o644)
	toot39WriteFile(t, filepath.Join(dir, "manifest"), manifest.Bytes(), 0o644)
	toot39WriteFile(t, filepath.Join(dir, "wholes"), wholes.Bytes(), 0o644)

	fake := swarm.NewFakeSwarm()
	useFakeSwarm(t, fake)
	seeder := fake.NewClient(swarm.FakeClientConfig{DataDir: base, Port: 4201, IP: "10.0.0.1"})
	torrent, err := seeder.SeedNamed(context.Background(), dir, "collection-000001", swarm.DefaultPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	id := dataset.FormatDatasetID(torrent.InfoHash)
	dest := t.TempDir()

	code, stdout, stderr := toot39Run(t, "retrieve", "--list", id, ".*", dest)
	if want := shown + ".part0001of0002\t4\n"; code != 0 || stdout != want {
		t.Errorf("--list: exit code = %d, stdout = %q, want %q; stderr:\n%s", code, stdout, want, stderr)
	}
	code, stdout, stderr = toot39Run(t, "retrieve", id, ".*", dest)
	if want := shown + ".part0001of0002\nwrote 1 file(s)\n"; code != 0 || stdout != want {
		t.Errorf("exit code = %d, stdout = %q, want %q", code, stdout, want)
	}
	if !strings.Contains(stderr, "\n"+shown+": some parts are in other datasets") {
		t.Errorf("stderr = %q", stderr)
	}
	if _, err := os.Stat(filepath.Join(dest, part)); err != nil {
		t.Errorf("the file does not keep its original name: %v", err)
	}
}

type blockingRetrieveClient struct {
	*swarm.FakeClient
	started chan struct{}
	once    sync.Once
}

func (c *blockingRetrieveClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	c.once.Do(func() { close(c.started) })
	<-ctx.Done()
	return ctx.Err()
}

func TestRetrieveInterruptRemovesTemporaryFolder(t *testing.T) {
	fake := swarm.NewFakeSwarm()
	seederDir := t.TempDir()
	seeder := fake.NewClient(swarm.FakeClientConfig{DataDir: seederDir, Port: 4201, IP: "10.0.0.1"})
	datasetDir := filepath.Join(seederDir, "dataset")
	if err := os.MkdirAll(datasetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("data")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	stored := filepath.Join(datasetDir, hash[:2], hash)
	if err := os.MkdirAll(filepath.Dir(stored), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, content, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.Create(filepath.Join(datasetDir, "manifest"))
	if err != nil {
		t.Fatal(err)
	}
	if err := dataset.WriteManifest(manifest, []dataset.Entry{{Hash: hash, Path: "a.txt"}}); err != nil {
		t.Fatal(err)
	}
	if err := manifest.Close(); err != nil {
		t.Fatal(err)
	}
	torrent, err := seeder.SeedNamed(context.Background(), datasetDir, "collection-000001", swarm.DefaultPieceLength)
	if err != nil {
		t.Fatalf("SeedNamed: %v", err)
	}
	id := dataset.FormatDatasetID(torrent.InfoHash)

	dest := t.TempDir()
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	oldOpen := openRetrieveClient
	oldContext := retrieveSignalContext
	defer func() {
		openRetrieveClient = oldOpen
		retrieveSignalContext = oldContext
	}()
	retrieveSignalContext = func() (context.Context, context.CancelFunc) {
		return ctx, func() {}
	}
	openRetrieveClient = func(dataDir string, port int) (swarm.FollowerClient, func(), error) {
		client := fake.NewClient(swarm.FakeClientConfig{DataDir: dataDir, Port: 4202, IP: "10.0.0.2"})
		return &blockingRetrieveClient{FakeClient: client, started: started}, func() { client.Close() }, nil
	}

	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"retrieve", id, ".*", dest}, &stdout, &stderr)
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("retrieve did not start its fetch")
	}
	cancel()
	select {
	case code := <-done:
		if code != 130 {
			t.Fatalf("exit code = %d, want 130; stderr:\n%s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("retrieve did not stop after the interrupt")
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".trumpet-retrieve-") {
			t.Fatalf("temporary folder %s survived the interrupt", entry.Name())
		}
	}
}
