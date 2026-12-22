//go:build network

// This test uses the public BitTorrent DHT. It is behind the "network" build
// tag so make check never touches the network. Run it with:
//
//	make network-test
package feed

import (
	"context"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestRecordPublicDHTRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	real, err := swarm.New(ctx)
	if err != nil {
		t.Fatalf("starting real DHT: %v", err)
	}
	t.Cleanup(real.Close)

	feedKey, err := keys.Generate()
	if err != nil {
		t.Fatalf("generating feed key: %v", err)
	}
	root := testRoot(t)
	indexInfoHash := testInfoHash(1)

	record, err := SignRecord(root, indexInfoHash, 1, feedKey)
	if err != nil {
		t.Fatalf("SignRecord: %v", err)
	}
	if err := PutRecord(ctx, real, record.Item); err != nil {
		t.Fatalf("PutRecord: %v", err)
	}

	// A follower fetches the record with the public key alone and re-puts
	// the complete item without the private key.
	got, found, err := GetRecord(ctx, real, root, feedKey.PublicKey(), nil)
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if !found {
		t.Fatal("GetRecord found no record on the public DHT")
	}
	if got.IndexInfoHash != indexInfoHash {
		t.Fatalf("index info hash = %x, want %x", got.IndexInfoHash, indexInfoHash)
	}
	if err := PutRecord(ctx, real, got.Item); err != nil {
		t.Fatalf("keyless re-put: %v", err)
	}
}
