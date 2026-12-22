package swarm

import (
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// TestInfoHashChangesWithFileOrder isolates the order of the info
// dictionary's file list from file names and bytes. The dataset builder
// always chooses byte order; this proves that the choice is part of the
// dataset ID rather than a cosmetic detail.
func TestInfoHashChangesWithFileOrder(t *testing.T) {
	info := &metainfo.Info{
		PieceLength: DefaultPieceLength,
		Name:        "demo-000001",
		Files: []metainfo.FileInfo{
			{Length: 1, Path: []string{"a"}},
			{Length: 1, Path: []string{"b"}},
		},
	}
	hash := func(info *metainfo.Info) [20]byte {
		t.Helper()
		infoBytes, err := bencode.Marshal(info)
		if err != nil {
			t.Fatalf("marshal info: %v", err)
		}
		mi := metainfo.MetaInfo{InfoBytes: infoBytes}
		ih := mi.HashInfoBytes()
		var out [20]byte
		copy(out[:], ih[:])
		return out
	}
	before := hash(info)
	info.Files[0], info.Files[1] = info.Files[1], info.Files[0]
	after := hash(info)
	if before == after {
		t.Fatal("changing only the file order did not change the info hash")
	}
}
