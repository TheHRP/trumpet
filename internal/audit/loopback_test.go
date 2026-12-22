package audit

import (
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/swarm"
)

// fileLocal is the auditor's local copy for the loopback test. It reads from
// the dataset directory that was seeded; the audit only reads it.
type fileLocal struct {
	path        string
	data        []byte
	pieceLength int64
}

func (l *fileLocal) Complete() bool { return true }

func (l *fileLocal) ReadBlock(piece, begin, length int) ([]byte, error) {
	file, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	block := make([]byte, length)
	n, err := file.ReadAt(block, int64(piece)*l.pieceLength+int64(begin))
	if err != nil && err != io.EOF {
		return nil, err
	}
	if n != length {
		return nil, io.ErrUnexpectedEOF
	}
	return block, nil
}

func (l *fileLocal) CheckBlock(piece, begin, length int) error {
	block, err := l.ReadBlock(piece, begin, length)
	if err != nil {
		return err
	}
	start := int64(piece)*l.pieceLength + int64(begin)
	if start < 0 || start+int64(length) > int64(len(l.data)) {
		return io.ErrUnexpectedEOF
	}
	for i := range block {
		if block[i] != l.data[start+int64(i)] {
			return fmt.Errorf("local piece %d no longer matches the verified copy", piece)
		}
	}
	return nil
}

func TestLoopbackRealAuditEndToEnd(t *testing.T) {
	ctx := t.Context()
	dirA := t.TempDir()
	dirB := t.TempDir()
	portA := freeLoopbackPort(t)
	portB := freeLoopbackPort(t)
	a, err := swarm.NewClient(swarm.Config{DataDir: dirA, Port: portA, Loopback: true})
	if err != nil {
		t.Fatalf("starting peer client: %v", err)
	}
	t.Cleanup(a.Close)
	b, err := swarm.NewClient(swarm.Config{DataDir: dirB, Port: portB, Loopback: true})
	if err != nil {
		t.Fatalf("starting auditor client: %v", err)
	}
	t.Cleanup(b.Close)

	const pieceLength = int64(64 << 10)
	data := testBytes(int(pieceLength)+321, 12)
	writeTestFile(t, filepath.Join(dirA, "payload", "data.bin"), data)
	writeTestFile(t, filepath.Join(dirB, "payload", "data.bin"), data)

	seededA, err := a.Seed(ctx, filepath.Join(dirA, "payload"), pieceLength)
	if err != nil {
		t.Fatalf("seeding peer: %v", err)
	}
	seededB, err := b.Seed(ctx, filepath.Join(dirB, "payload"), pieceLength)
	if err != nil {
		t.Fatalf("seeding auditor: %v", err)
	}
	if seededA.InfoHash != seededB.InfoHash {
		t.Fatalf("identical dataset directories produced different info hashes: %x != %x", seededA.InfoHash, seededB.InfoHash)
	}

	before := snapshotFiles(t, dirB)
	now := time.Unix(1_700_000_123, 0)
	auditor := New(b, rand.New(rand.NewSource(99)), fixedClock(now))
	peer := net.JoinHostPort("127.0.0.1", strconv.Itoa(portA))
	result, err := auditor.Audit(ctx, Request{
		Peer:        peer,
		DatasetID:   seededA.InfoHash,
		Size:        int64(len(data)),
		PieceLength: pieceLength,
		Local: &fileLocal{
			path:        filepath.Join(dirB, "payload", "data.bin"),
			data:        data,
			pieceLength: pieceLength,
		},
	})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if result.Outcome != Pass {
		t.Fatalf("outcome = %v (%v), want pass", result.Outcome, result.Err)
	}
	if result.Peer != peer || result.DatasetID != seededA.InfoHash {
		t.Fatalf("result names the wrong peer or dataset: %+v", result)
	}
	if !result.Time.Equal(now) {
		t.Fatalf("time = %v, want injected clock %v", result.Time, now)
	}
	after := snapshotFiles(t, dirB)
	if len(after) != len(before) {
		t.Fatalf("audit changed the local dataset files: before %d files, after %d", len(before), len(after))
	}
	for path, hash := range before {
		if after[path] != hash {
			t.Fatalf("audit changed local dataset file %s", path)
		}
	}
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	for range 20 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		listener.Close()
		packet, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		packet.Close()
		return port
	}
	t.Fatal("could not find a free TCP/UDP port")
	return 0
}

func snapshotFiles(t *testing.T, root string) map[string][sha256.Size]byte {
	t.Helper()
	files := make(map[string][sha256.Size]byte)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[rel] = sha256.Sum256(contents)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotting %s: %v", root, err)
	}
	return files
}
