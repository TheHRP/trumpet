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
	requireStockRecoveryTools(t)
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

	tracker := &loopbackTracker{peer: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: tracker}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	download := filepath.Join(base, "downloaded")
	torrentPath := filepath.Join(base, "dataset.torrent")
	if err := os.WriteFile(torrentPath, metadata, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	args := []string{
		"--dir=" + download,
		"--listen-port=" + strconv.Itoa(freeLoopbackPortForRecovery(t)),
		"--dht-listen-port=" + strconv.Itoa(freeLoopbackPortForRecovery(t)),
		"--enable-dht=false",
		"--enable-dht6=false",
		"--bt-tracker=http://" + listener.Addr().String() + "/announce",
		"--seed-time=0",
		"--bt-stop-timeout=30",
		"--summary-interval=0",
		"--console-log-level=warn",
		torrentPath,
	}
	cmd := exec.CommandContext(ctx, client, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("aria2c: %v\n%s", err, output)
	}
	compareRecoveryTrees(t,
		filepath.Join(work, "datasets", added.ID),
		filepath.Join(download, added.Name))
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
