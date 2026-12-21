package spike_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	pp "github.com/anacrolix/torrent/peer_protocol"
)

func writePeerMessage(conn net.Conn, msg pp.Message) error {
	b, err := msg.MarshalBinary()
	if err != nil {
		return err
	}
	_, err = conn.Write(b)
	return err
}

func TestItem04RequestOneBlockFromOneChosenPeer(t *testing.T) {
	files := []fixtureFile{{name: "a.bin", size: 8 << 20, seed: 41}}
	seeder, _, _, mi, _ := seedFixture(t, files)
	ih := mi.HashInfoBytes()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	conn, err := net.DialTimeout("tcp", seeder.ListenAddrs()[0].String(), 5*time.Second)
	if err != nil {
		t.Fatalf("dialing seed: %v", err)
	}
	defer conn.Close()

	peerID := [20]byte{}
	copy(peerID[:], "-TR0000-spike-block04")
	res, err := pp.Handshake(ctx, conn, &ih, peerID, pp.NewPeerExtensionBytes(pp.ExtensionBitFast))
	if err != nil {
		t.Fatalf("peer handshake: %v", err)
	}
	if res.Hash != ih {
		t.Fatalf("handshake info hash = %x, want %x", res.Hash, ih)
	}

	dec := pp.Decoder{R: bufio.NewReader(conn), MaxLength: 4 << 20}
	if err := writePeerMessage(conn, pp.Message{Type: pp.Interested}); err != nil {
		t.Fatalf("sending interested: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	unchoked := false
	for !unchoked {
		msg := new(pp.Message)
		if err := dec.Decode(msg); err != nil {
			t.Fatalf("waiting for unchoke: %v", err)
		}
		switch msg.Type {
		case pp.Unchoke:
			unchoked = true
		case pp.Choke:
			t.Fatal("seed choked the raw peer")
		}
	}

	piece := uint32(1)
	begin := uint32(spikeBlockSize)
	length := uint32(spikeBlockSize)
	beforeStats := seeder.ConnStats()
	before := beforeStats.BytesWrittenData.Int64()
	if err := writePeerMessage(conn, pp.Message{
		Type:   pp.Request,
		Index:  pp.Integer(piece),
		Begin:  pp.Integer(begin),
		Length: pp.Integer(length),
	}); err != nil {
		t.Fatalf("sending block request: %v", err)
	}

	var got []byte
	pieceMessages := 0
	for got == nil {
		msg := new(pp.Message)
		if err := dec.Decode(msg); err != nil {
			t.Fatalf("waiting for requested block: %v", err)
		}
		if msg.Type != pp.Piece {
			continue
		}
		pieceMessages++
		if uint32(msg.Index) != piece || uint32(msg.Begin) != begin {
			t.Fatalf("unexpected piece message index=%d begin=%d", msg.Index, msg.Begin)
		}
		got = append([]byte(nil), msg.Piece...)
	}
	afterStats := seeder.ConnStats()
	after := afterStats.BytesWrittenData.Int64()

	start := int(piece)*spikePieceLength + int(begin)
	want := fixtureBytes(files[0])[start : start+int(length)]
	if !bytes.Equal(got, want) {
		t.Fatal("returned block differs from the published bytes")
	}
	if len(got) != spikeBlockSize {
		t.Fatalf("block length = %d, want %d", len(got), spikeBlockSize)
	}
	if delta := after - before; delta != spikeBlockSize {
		t.Fatalf("seed wrote %d data bytes for the request, want %d", delta, spikeBlockSize)
	}

	// The seed must not push any other block of the piece on this connection.
	conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	for {
		msg := new(pp.Message)
		err := dec.Decode(msg)
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			t.Fatalf("reading after requested block: %v", err)
		}
		if msg.Type == pp.Piece {
			t.Fatalf("seed sent an unrequested extra block: index=%d begin=%d len=%d", msg.Index, msg.Begin, len(msg.Piece))
		}
	}
	if pieceMessages != 1 {
		t.Fatalf("received %d piece messages, want exactly 1", pieceMessages)
	}
	result(4, "public peer_protocol API (handshake + Request/Decoder) fetched exactly one 16 KiB block from the chosen seed; seed wrote %d data bytes; no other block arrived",
		after-before)
}
