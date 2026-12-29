package swarm

import (
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

func TestCheckV1MetadataWantsAHashForEveryPiece(t *testing.T) {
	for _, test := range []struct {
		name   string
		pieces int
		length int64
		size   int64
		ok     bool
	}{
		{"every piece", 40, 10, 15, true},
		{"no piece list", 0, 10, 15, false},
		{"a piece without a hash", 20, 10, 15, false},
		{"a cut hash", 39, 10, 15, false},
		{"more pieces than 32 bits count", 100, 1, 1<<32 + 5, false},
		{"a negative file length", 20, 10, -2, false},
		{"no piece length", 40, 0, 15, false},
	} {
		info, err := bencode.Marshal(metainfo.Info{
			Name: "data-000001", PieceLength: test.length, Pieces: make([]byte, test.pieces),
			Files: []metainfo.FileInfo{{Path: []string{"a"}, Length: test.size}},
		})
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := bencode.Marshal(metainfo.MetaInfo{InfoBytes: info})
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckV1Metadata(metadata); (err == nil) != test.ok {
			t.Errorf("%s: %v", test.name, err)
		}
	}
}
