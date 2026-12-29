//go:build network

// This test uses a stock command-line BitTorrent client to download a
// dataset from a loopback Trumpet seeder. It is behind the "network" build
// tag because it opens loopback sockets and needs a stock client.
package publish

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestStockClientDownloadsFromLoopbackSeeder(t *testing.T) {
	client, err := exec.LookPath("aria2c")
	if err != nil {
		t.Skip("aria2c is not installed; no stock BitTorrent client to drive")
	}

	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	added := result.Datasets[0]
	metadata, err := os.ReadFile(filepath.Join(work, "torrents", added.ID+".torrent"))
	if err != nil {
		t.Fatal(err)
	}

	seederDir := filepath.Join(base, "seeder")
	copyRecoveryTree(t, filepath.Join(work, "datasets", added.ID), filepath.Join(seederDir, added.Name))
	port := freeLoopbackPortForRecovery(t)
	seeder, err := swarm.NewClient(swarm.Config{DataDir: seederDir, Port: port, Loopback: true})
	if err != nil {
		t.Fatalf("starting seeder: %v", err)
	}
	t.Cleanup(seeder.Close)
	seeded, err := seeder.SeedTorrent(context.Background(), metadata, filepath.Join(seederDir, added.Name))
	if err != nil {
		t.Fatalf("seeding dataset: %v", err)
	}
	if seeded.InfoHash == ([20]byte{}) {
		t.Fatal("seeded dataset has a zero info hash")
	}

	download := filepath.Join(base, "downloaded")
	torrentPath := filepath.Join(base, "dataset.torrent")
	if err := os.WriteFile(torrentPath, metadata, 0o644); err != nil {
		t.Fatal(err)
	}
	stockClientDownload(t, client, torrentPath, port, download)
	compareRecoveryTrees(t,
		filepath.Join(work, "datasets", added.ID),
		filepath.Join(download, added.Name))
}

// TestTOOT38StockClientDownloadsFromOnlineSeeder gives a stock client only the
// dataset ID and lets it fetch from the running online half.
func TestTOOT38StockClientDownloadsFromOnlineSeeder(t *testing.T) {
	client, err := exec.LookPath("aria2c")
	if err != nil {
		t.Skip("aria2c is not installed; no stock BitTorrent client to drive")
	}
	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := makeIdentity(t, base)
	result, err := Run(context.Background(), id.options(source, work))
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	port := freeLoopbackPortForRecovery(t)
	seeder, err := swarm.NewClient(swarm.Config{DataDir: work, Port: port, Loopback: true})
	if err != nil {
		t.Fatalf("starting seeder: %v", err)
	}
	t.Cleanup(seeder.Close)
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      seeder,
		Stdout:      testWriter{t},
		Stderr:      testWriter{t},
	})
	if err != nil {
		t.Fatalf("OpenOnline: %v", err)
	}
	defer online.Close()
	if err := online.Start(context.Background()); err != nil {
		t.Fatalf("start online publish: %v", err)
	}
	added := result.Datasets[0]
	download := filepath.Join(base, "downloaded")
	stockClientDownload(t, client, "magnet:?xt=urn:btih:"+added.ID, port, download)
	compareRecoveryTrees(t,
		filepath.Join(work, "datasets", added.ID),
		filepath.Join(download, added.Name))
}

// stockClientDownload drives aria2c against one loopback peer. download names
// a .torrent file or a magnet link.
func stockClientDownload(t *testing.T, client, download string, peerPort int, destination string) {
	t.Helper()
	tracker := &loopbackTracker{peer: net.JoinHostPort("127.0.0.1", strconv.Itoa(peerPort))}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: tracker}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	args := []string{
		"--dir=" + destination,
		"--listen-port=" + strconv.Itoa(freeLoopbackPortForRecovery(t)),
		"--dht-listen-port=" + strconv.Itoa(freeLoopbackPortForRecovery(t)),
		"--enable-dht=false",
		"--enable-dht6=false",
		"--bt-tracker=http://" + listener.Addr().String() + "/announce",
		"--seed-time=0",
		"--bt-stop-timeout=30",
		"--summary-interval=0",
		"--console-log-level=warn",
		download,
	}
	cmd := exec.CommandContext(ctx, client, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("aria2c: %v\n%s", err, output)
	}
}

type loopbackTracker struct {
	peer string
}

func (t *loopbackTracker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, portText, err := net.SplitHostPort(t.peer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	ip := net.ParseIP(host).To4()
	if ip == nil {
		http.Error(w, "not an IPv4 peer", http.StatusInternalServerError)
		return
	}
	compact := []byte{ip[0], ip[1], ip[2], ip[3], byte(port >> 8), byte(port)}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = fmt.Fprintf(w, "d8:completei1e10:incompletei0e8:intervali1e5:peers6:%se", compact)
}

func freeLoopbackPortForRecovery(t *testing.T) int {
	t.Helper()
	for range 20 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		packet, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		_ = packet.Close()
		return port
	}
	t.Fatal("could not find a free loopback port")
	return 0
}
