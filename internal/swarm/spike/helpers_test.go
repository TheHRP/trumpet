package spike_test

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

const (
	spikePieceLength = 4 << 20
	spikeBlockSize   = 16 << 10
)

type fixtureFile struct {
	name string
	size int
	seed int64
}

// fixtureBytes is deterministic, so two fixtures with the same file name,
// size and seed contain the same bytes.
func fixtureBytes(f fixtureFile) []byte {
	r := rand.New(rand.NewSource(f.seed))
	b := make([]byte, f.size)
	if _, err := r.Read(b); err != nil {
		panic(err)
	}
	return b
}

// makeFixture writes a directory named name under base and builds a v1 torrent
// with 4 MiB pieces from it. The returned metainfo carries the info bytes.
func makeFixture(t *testing.T, base, name string, files []fixtureFile) (root string, info *metainfo.Info, mi *metainfo.MetaInfo) {
	t.Helper()
	root = filepath.Join(base, name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		path := filepath.Join(root, filepath.FromSlash(f.name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, fixtureBytes(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	info = &metainfo.Info{PieceLength: spikePieceLength}
	if err := info.BuildFromFilePath(root); err != nil {
		t.Fatalf("building metainfo from %s: %v", root, err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatalf("marshalling info: %v", err)
	}
	return root, info, &metainfo.MetaInfo{InfoBytes: infoBytes}
}

// newSpikeClient creates a loopback-only client. No DHT, tracker, PEX,
// internet address family or port forwarding is used unless a test asks for
// it with tweak.
func newSpikeClient(t *testing.T, dataDir string, tweak func(*torrent.ClientConfig)) *torrent.Client {
	t.Helper()
	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenHost = torrent.LoopbackListenHost
	cfg.ListenPort = 0
	cfg.NoDHT = true
	cfg.DisableTrackers = true
	cfg.NoDefaultPortForwarding = true
	cfg.DisablePEX = true
	cfg.DisableIPv6 = true
	cfg.DisableUTP = true
	cfg.DataDir = dataDir
	cfg.Seed = true
	cfg.DropMutuallyCompletePeers = false
	if tweak != nil {
		tweak(cfg)
	}
	// Use part-file completion with an in-memory map for the ordinary tests.
	// Item 11 exercises the library's default storage separately.
	if cfg.DefaultStorage == nil {
		cfg.DefaultStorage = storage.NewFileOpts(storage.NewFileClientOpts{ClientBaseDir: dataDir})
	}
	cl, err := torrent.NewClient(cfg)
	if err != nil {
		t.Fatalf("starting client: %v", err)
	}
	t.Cleanup(func() {
		closeSpikeClient(cl)
		if closer, ok := cfg.DefaultStorage.(storage.ClientImplCloser); ok {
			closer.Close()
		}
	})
	return cl
}

func closeSpikeClient(cl *torrent.Client) {
	select {
	case <-cl.Closed():
	default:
		cl.Close()
	}
}

func addMetainfo(t *testing.T, cl *torrent.Client, mi *metainfo.MetaInfo) *torrent.Torrent {
	t.Helper()
	tr, err := cl.AddTorrent(mi)
	if err != nil {
		t.Fatalf("adding torrent: %v", err)
	}
	return tr
}

// seedFixture starts a client that has every byte and returns it with the
// torrent. The caller's t cleanup closes the client.
func seedFixture(t *testing.T, files []fixtureFile) (*torrent.Client, *torrent.Torrent, *metainfo.Info, *metainfo.MetaInfo, string) {
	t.Helper()
	base := t.TempDir()
	root, info, mi := makeFixture(t, base, "payload", files)
	cl := newSpikeClient(t, base, nil)
	tr := addMetainfo(t, cl, mi)
	if err := tr.VerifyDataContext(context.Background()); err != nil {
		t.Fatalf("verifying seed: %v", err)
	}
	waitFor(t, 10*time.Second, "seed complete", func() bool { return tr.Complete().Bool() })
	return cl, tr, info, mi, root
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
}

func waitGotInfo(t *testing.T, tr *torrent.Torrent) {
	t.Helper()
	select {
	case <-tr.GotInfo():
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for torrent metadata from a peer")
	}
}

func verifyFiles(t *testing.T, root string, files []fixtureFile) {
	t.Helper()
	for _, f := range files {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.name)))
		if err != nil {
			t.Fatalf("reading %s: %v", f.name, err)
		}
		if want := fixtureBytes(f); !bytes.Equal(got, want) {
			t.Fatalf("%s does not match the published bytes", f.name)
		}
	}
}

func pieceComplete(tr *torrent.Torrent, piece int) bool {
	st := tr.PieceState(piece)
	return st.Ok && st.Complete
}

func result(item int, format string, args ...any) {
	fmt.Printf("RESULT item %d: %s\n", item, fmt.Sprintf(format, args...))
}
