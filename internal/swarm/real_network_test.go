//go:build network

// The test in this file uses the public BitTorrent DHT. It is behind the
// "network" build tag so make check never touches the network. Run it with:
//
//	make network-test
package swarm

import (
	"context"
	"testing"
	"time"
)

func TestRealRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	real, err := New(ctx)
	if err != nil {
		t.Fatalf("starting real DHT: %v", err)
	}
	t.Cleanup(real.Close)

	testRoundTrip(t, real)
}
