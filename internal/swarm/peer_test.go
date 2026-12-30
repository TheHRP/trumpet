package swarm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

// The asking client never opens the torrent: it gets the metadata and one piece
// from the peer it names.
func TestRealMetadataAndPieceFromOnePeer(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()
	dir := t.TempDir()
	holder, asker := newTestReal(t, dir, nil), newTestReal(t, t.TempDir(), nil)
	// A short last piece, and pieces of more blocks than are asked for at once.
	const pieceLength = 1 << 20
	data := fakeTestBytes(pieceLength+20_000, 24)
	writeFakeFile(t, filepath.Join(dir, "payload"), "data.bin", data)
	// Many names make metadata of more than one 16 KiB part.
	for i := range 400 {
		writeFakeFile(t, filepath.Join(dir, "payload"), "empty-"+string(bytes.Repeat([]byte{'a' + byte(i%26)}, 40))+string(rune('A'+i/26)), nil)
	}
	seeded, err := holder.Seed(ctx, filepath.Join(dir, "payload"), pieceLength)
	if err != nil {
		t.Fatal(err)
	}
	peer := realPeerAddr(t, holder)
	metadata, err := asker.PeerMetadata(ctx, seeded.InfoHash, peer)
	if err != nil {
		t.Fatal(err)
	}
	if len(metadata) <= requestBlockLength {
		t.Fatalf("the metadata has %d bytes; the test needs more than one part", len(metadata))
	}
	if err := VerifyMetadata(metadata, seeded.InfoHash); err != nil {
		t.Fatal(err)
	}
	for index, want := range [][]byte{data[:pieceLength], data[pieceLength:]} {
		piece, err := asker.RequestPiece(ctx, metadata, peer, index)
		if err != nil || !bytes.Equal(piece, want) {
			t.Errorf("piece %d: %d bytes, %v", index, len(piece), err)
		}
	}
	if _, err := asker.RequestPiece(ctx, metadata, peer, 2); !errors.Is(err, ErrInvalidBlock) {
		t.Errorf("a piece out of range: %v", err)
	}
	if _, err := asker.PeerMetadata(ctx, [20]byte{1}, peer); err == nil {
		t.Error("metadata for a torrent the peer does not have")
	}
	if _, open := asker.torrent.Torrent(seeded.InfoHash); open {
		t.Error("asking opened the torrent, so the client could announce it")
	}
}

// A peer can send messages nobody asked for. They end no exchange, and an offset
// that is negative as a 32-bit int must not crash one.
func TestPeerExchangeIgnoresStrayMessages(t *testing.T) {
	exchange := func(messages ...pp.Message) *peerExchange {
		ours, theirs := net.Pipe()
		t.Cleanup(func() { ours.Close(); theirs.Close() })
		go io.Copy(io.Discard, theirs)
		go func() {
			for _, msg := range messages {
				if writePeerMessage(theirs, msg) != nil {
					return
				}
			}
		}()
		return &peerExchange{conn: ours, decoder: &pp.Decoder{R: bufio.NewReader(ours), MaxLength: maxPeerMessageLength}}
	}
	extended := func(id pp.ExtensionNumber, value any, data string) pp.Message {
		return pp.Message{Type: pp.Extended, ExtendedID: id, ExtendedPayload: append(bencode.MustMarshal(value), data...)}
	}
	info, err := exchange(
		extended(pp.HandshakeExtendedID, pp.ExtendedHandshakeMessage{
			M: map[pp.ExtensionName]pp.ExtensionNumber{pp.ExtensionNameMetadata: 3}, MetadataSize: 4,
		}, ""),
		extended(ownMetadataID, pp.ExtendedMetadataRequestMsg{Type: pp.RequestMetadataExtensionMsgType}, ""),
		extended(ownMetadataID, pp.ExtendedMetadataRequestMsg{Type: pp.DataMetadataExtensionMsgType, TotalSize: 4}, "info"),
	).readInfo()
	if string(info) != "info" || err != nil {
		t.Errorf("metadata %q, %v", info, err)
	}
	piece, err := exchange(
		pp.Message{Type: pp.Piece, Index: 5, Begin: 0xffffc000, Piece: []byte("data")},
		pp.Message{Type: pp.Piece, Index: 5, Begin: 0, Piece: []byte("data")},
	).readPiece(5, 4)
	if string(piece) != "data" || err != nil {
		t.Errorf("piece %q, %v", piece, err)
	}
}

// A survey needs the index, so a client that uploads nothing must still download.
func TestReadOnlyClientDownloadsAndServesNothing(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()
	seedDir, dir := t.TempDir(), t.TempDir()
	seeder, other := newTestReal(t, seedDir, nil), newTestReal(t, t.TempDir(), nil)
	reader, err := newRealClient(Config{DataDir: dir, ReadOnly: true, Loopback: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data := fakeTestBytes(3*realTestPieceLength+100, 7)
	writeFakeFile(t, filepath.Join(seedDir, "payload"), "a.bin", data)
	seeded, err := seeder.Seed(ctx, filepath.Join(seedDir, "payload"), realTestPieceLength)
	if err != nil {
		t.Fatal(err)
	}
	if err := fetchReal(t, ctx, reader, seeded.InfoHash, filepath.Join(dir, "got"), nil, seeder); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "got", "a.bin")); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("downloaded %d bytes, %v", len(got), err)
	}
	short, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	if _, err := other.RequestPiece(short, seeded.Metadata, realPeerAddr(t, reader), 0); err == nil {
		t.Error("the read-only client served a piece")
	}
}

func TestReadOnlyClient(t *testing.T) {
	var got torrent.ClientConfig
	client, err := newRealClient(Config{DataDir: t.TempDir(), ReadOnly: true, Loopback: true}, func(cfg *torrent.ClientConfig) { got = *cfg })
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if got.PeriodicallyAnnounceTorrentsToDht || got.Seed || !got.NoUpload || !got.NoDefaultPortForwarding {
		t.Errorf("a read-only client announces %v, seeds %v, uploads %v, maps ports %v", got.PeriodicallyAnnounceTorrentsToDht, got.Seed, !got.NoUpload, !got.NoDefaultPortForwarding)
	}
	if port := client.ListeningPort(); port == 0 || port == DefaultPort {
		t.Errorf("port %d, want any free port but the default", port)
	}
}

func TestWriteFilesAsksOnlyForNeededPieces(t *testing.T) {
	dir := t.TempDir()
	writeFakeFile(t, filepath.Join(dir, "payload"), "a", fakeTestBytes(150, 1))
	writeFakeFile(t, filepath.Join(dir, "payload"), "b", fakeTestBytes(30, 2))
	writeFakeFile(t, filepath.Join(dir, "payload"), "c", nil)
	built, info, err := buildTorrent(filepath.Join(dir, "payload"), 100)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := newTorrentLayout(info)
	if err != nil {
		t.Fatal(err)
	}
	var asked []int
	out := t.TempDir()
	if err := WriteFiles(built.Metadata, out, []string{"b", "c"}, func(index int) ([]byte, error) {
		asked = append(asked, index)
		return readPiece(layout, filepath.Join(dir, "payload"), index)
	}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != 1 {
		t.Errorf("asked for pieces %v, want only 1", asked)
	}
	for name, want := range map[string][]byte{"b": fakeTestBytes(30, 2), "c": {}} {
		if got, err := os.ReadFile(filepath.Join(out, name)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
	}
}
