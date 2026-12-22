package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/keys"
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

func testFeedAddress(t *testing.T) string {
	t.Helper()
	trustees := make([]ed25519.PublicKey, keys.RootTrusteeCount)
	for i := range trustees {
		trustees[i] = ed25519.PublicKey(bytes.Repeat([]byte{byte(i + 1)}, ed25519.PublicKeySize))
	}
	operator := ed25519.PublicKey(bytes.Repeat([]byte{9}, ed25519.PublicKeySize))
	feedKey := ed25519.PublicKey(bytes.Repeat([]byte{10}, ed25519.PublicKeySize))
	policy := sha256.Sum256([]byte("policy"))
	root, err := keys.NewRootStatement(trustees, operator, "open", policy[:])
	if err != nil {
		t.Fatalf("NewRootStatement: %v", err)
	}
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey)
	if err != nil {
		t.Fatalf("NewFeedAddress: %v", err)
	}
	text, err := address.Text()
	if err != nil {
		t.Fatalf("address text: %v", err)
	}
	return text
}

func TestRetrieveFeedAddressIsNotImplementedYet(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"retrieve", testFeedAddress(t), ".*", t.TempDir()}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "not implemented yet") {
		t.Fatalf("stderr lacks not-implemented message:\n%s", stderr.String())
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
	openRetrieveClient = func(dataDir string, port int) (retrieve.Client, func(), error) {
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
