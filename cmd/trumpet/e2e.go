//go:build e2e

// This file is in no release. `make e2e` builds the binary with the e2e tag to
// run a whole swarm on one computer in minutes. A release has none of these
// settings, because a faster clock is a faster way to erase data.

package main

import (
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"time"

	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/survey"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// Every process of one run gets the same values.
const (
	e2eBootstrap = "TRUMPET_E2E_BOOTSTRAP" // the private DHT node, 127.0.0.1:port
	e2eEpoch     = "TRUMPET_E2E_EPOCH"     // Unix nanoseconds: when the clock was right
	e2eDay       = "TRUMPET_E2E_DAY"       // how long one day takes, such as 4s
)

// Sizes are a thousandth of the design's: 1G is 1,000,000 bytes, and a dataset
// is at most 10,000,000 bytes.
const e2eSizeDivisor = 1000

const (
	// e2eTick is the shortest a timer of a minute or more becomes. Such a timer is
	// a round of work or the time limit of a DHT lookup.
	e2eTick = time.Second
	// e2eStall is the time limit of a download that gets no data.
	e2eStall = 10 * time.Second
)

func init() {
	bootstrap, err := netip.ParseAddrPort(os.Getenv(e2eBootstrap))
	if err != nil || !bootstrap.Addr().IsLoopback() {
		e2eRefuse(e2eBootstrap)
	}
	epoch, err := strconv.ParseInt(os.Getenv(e2eEpoch), 10, 64)
	if err != nil {
		e2eRefuse(e2eEpoch)
	}
	day, err := time.ParseDuration(os.Getenv(e2eDay))
	if err != nil || day <= 0 {
		e2eRefuse(e2eDay)
	}
	clock := e2eClock{epoch: time.Unix(0, epoch), speed: int64(24 * time.Hour / day)}
	followClock, surveyClock, publishClock = clock, clock, clock
	sizeDivisor = e2eSizeDivisor

	open := func(config swarm.Config) (swarm.E2EClient, error) { return swarm.NewE2EClient(config, bootstrap) }
	openFollowClient = func(dataDir string, port int) (swarm.Client, error) {
		return open(swarm.Config{DataDir: dataDir, Port: port})
	}
	openPublishClient = openFollowClient
	openRetrieveClient = func(dataDir string, port int) (swarm.FollowerClient, func(), error) {
		client, err := open(swarm.Config{DataDir: dataDir, Port: port})
		return client, func() { client.Close() }, err
	}
	openSurveyClient = func(dataDir string) (survey.Client, func(), error) {
		client, err := open(swarm.Config{DataDir: dataDir, ReadOnly: true})
		return client, func() { client.Close() }, err
	}
}

// e2eRefuse ends a binary that was built for the test but not started by it, so
// that it cannot erase real data early.
func e2eRefuse(name string) {
	fmt.Fprintf(os.Stderr, "trumpet: this binary is built for make e2e only, and %s is not set right\n", name)
	os.Exit(2)
}

// e2eClock runs speed times as fast as the real clock since epoch.
type e2eClock struct {
	epoch time.Time
	speed int64
}

func (c e2eClock) Now() time.Time {
	return c.epoch.Add(time.Since(c.epoch) * time.Duration(c.speed)).UTC()
}

func (c e2eClock) After(d time.Duration) <-chan time.Time { return time.After(c.wait(d)) }

func (c e2eClock) wait(d time.Duration) time.Duration {
	// `trumpet drop`, and a feed that is handed over, wait for another process, which
	// is not faster than usual.
	if len(os.Args) > 1 && os.Args[1] == "drop" || d == followAnswerWait {
		return d
	}
	if d == follow.DatasetStallTimeout {
		return e2eStall
	}
	return max(d/time.Duration(c.speed), min(d, e2eTick))
}

func (c e2eClock) NewTicker(d time.Duration) publish.Ticker {
	return e2eTicker{time.NewTicker(c.wait(d))}
}

type e2eTicker struct{ *time.Ticker }

func (t e2eTicker) C() <-chan time.Time { return t.Ticker.C }
