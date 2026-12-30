// Package holderestimate turns this client's own DHT peer lookups into an
// estimate of how many holders a dataset has. ARCHITECTURE.md, "Holder counts,
// rescue, audits and eviction", questions 1 to 3, gives the rules.
//
// The estimate is weak evidence: it rests on addresses anyone can announce and
// on piece sets anyone can claim. It may start or delay a rescue. It must never
// lead to an eviction, so internal/place and internal/audit must not import
// this package, and Estimate gives out no count that the eviction rule takes.
//
// Everything but Count is a pure function of its arguments.
package holderestimate

import (
	"cmp"
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// Slot is the elapsed time that one sample stands for.
	Slot = 24 * time.Hour
	// Window is how many slots in a row an estimate needs.
	Window = 7
	// Floor is the rescue floor: a mean below it is too few holders.
	Floor = 3
	// NearRamp is the largest u that is sampled in every slot.
	NearRamp = 0.10
	// MaxAddresses is the most addresses one sample may connect to.
	MaxAddresses = 64
)

// ErrTooManyAddresses means a lookup returned more than MaxAddresses addresses,
// so the number of holders is unknown.
var ErrTooManyAddresses = errors.New("holderestimate: more addresses than one sample may inspect")

// Peers is what Count needs from a swarm client.
type Peers interface {
	Peers(infoHash [20]byte) ([]swarm.Peer, error)
	ClaimsAll(ctx context.Context, infoHash [20]byte, peer string, pieces int) (bool, error)
}

// Count reduces the addresses of one DHT peer lookup to a number of other
// holders: the distinct IPs with a full-claim peer. A caller that is a holder
// adds itself. size is the size in the dataset's add entry. Each connection
// takes a place in slots, which callers may share.
func Count(ctx context.Context, client Peers, datasetID [20]byte, size int64, addresses []string, slots chan struct{}) (int, error) {
	asked := make(map[netip.AddrPort]bool)
	for _, address := range addresses {
		if parsed, err := netip.ParseAddrPort(address); err == nil && parsed.Port() != 0 {
			asked[netip.AddrPortFrom(parsed.Addr().Unmap(), parsed.Port())] = true
		}
	}
	if len(asked) > MaxAddresses {
		return 0, ErrTooManyAddresses
	}

	connected := make(map[netip.Addr]bool)
	// A torrent that is not open here has no connected peers. After any other
	// error the client could ask no one, which must not look like no holders.
	peers, err := client.Peers(datasetID)
	if err != nil && !errors.Is(err, swarm.ErrTorrentNotFound) {
		return 0, err
	}
	for _, peer := range peers {
		if parsed, err := netip.ParseAddrPort(peer.Address); err == nil && peer.ClaimsAll {
			connected[parsed.Addr().Unmap()] = true
		}
	}

	pieces := int((size + swarm.DefaultPieceLength - 1) / swarm.DefaultPieceLength)
	var (
		mu      sync.Mutex
		wait    sync.WaitGroup
		holders = make(map[netip.Addr]bool)
	)
	for address := range asked {
		if connected[address.Addr()] {
			mu.Lock()
			holders[address.Addr()] = true
			mu.Unlock()
			continue
		}
		wait.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			// A peer that cannot be asked does not count.
			if all, err := client.ClaimsAll(ctx, datasetID, address.String(), pieces); err == nil && all {
				mu.Lock()
				holders[address.Addr()] = true
				mu.Unlock()
			}
		})
	}
	wait.Wait()
	// Peers not asked because the client is stopping are not missing holders.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return len(holders), nil
}

// slotAt returns the slot that now falls in, counted from the first one kept.
// ok is false without samples, or when the clock was set back before them.
func slotAt(samples store.HolderSamples, now time.Time) (slot int, ok bool) {
	if samples.Start.IsZero() || now.Before(samples.Start) {
		return 0, false
	}
	return int(now.Sub(samples.Start) / Slot), true
}

// Record adds the count of a lookup that started at the given time. A sample in
// the slot after the last one extends the sequence. After a missed slot it
// starts a new one. Slots no estimate can use again are dropped.
func Record(samples store.HolderSamples, at time.Time, count int) store.HolderSamples {
	slot, ok := slotAt(samples, at)
	if ok && slot < len(samples.Counts) {
		return samples // the slot already has its sample
	}
	if !ok || len(samples.Counts) == 0 || slot > len(samples.Counts) {
		return store.HolderSamples{DatasetID: samples.DatasetID, Start: at.Truncate(time.Second), Counts: []int{count}}
	}
	samples.Counts = append(slices.Clone(samples.Counts), count)
	// The window before the slot in progress, and that slot.
	if extra := len(samples.Counts) - (Window + 1); extra > 0 {
		samples.Counts = samples.Counts[extra:]
		samples.Start = samples.Start.Add(time.Duration(extra) * Slot)
	}
	return samples
}

// Miss records a lookup that started at the given time and gave no count. It
// ends the sequence. What is left is the missed slot, so that the lookup is not
// retried in it.
func Miss(samples store.HolderSamples, at time.Time) store.HolderSamples {
	start := at.Truncate(time.Second)
	if slot, ok := slotAt(samples, at); ok {
		start = samples.Start.Add(time.Duration(slot) * Slot)
	}
	return store.HolderSamples{DatasetID: samples.DatasetID, Start: start}
}

// Estimate is the holder estimate of one dataset over seven slots. The zero
// value means not enough observations.
type Estimate struct {
	sum   int
	known bool
	ended time.Time
}

// Of returns the estimate at the given time: the mean of the last seven slots
// that have ended. If any of them has no sample there is no estimate.
func Of(samples store.HolderSamples, now time.Time) Estimate {
	slot, ok := slotAt(samples, now)
	if !ok || slot < Window || slot > len(samples.Counts) {
		return Estimate{}
	}
	return Estimate{
		sum: sum(samples.Counts[slot-Window : slot]), known: true,
		ended: samples.Start.Add(time.Duration(slot) * Slot),
	}
}

// Known reports whether there are enough observations.
func (e Estimate) Known() bool { return e.known }

// Mean returns the average number of holders, or 0 when it is not known.
func (e Estimate) Mean() float64 { return float64(e.sum) / Window }

// Ended returns when the last of the seven slots ended, or zero when the
// estimate is not known.
func (e Estimate) Ended() time.Time { return e.ended }

// BelowFloor reports whether the dataset is known to have too few holders.
func (e Estimate) BelowFloor() bool { return e.known && e.sum < Floor*Window }

func sum(counts []int) (total int) {
	for _, count := range counts {
		total += count
	}
	return total
}

// Dataset is one candidate in a sampling plan.
type Dataset struct {
	ID string
	// U is this client's u for the dataset.
	U       float64
	Samples store.HolderSamples
}

// Plan returns the datasets to sample now, in order. Those in a daily sequence
// come first, because a missed slot costs them the sequence, and then the
// weekly ones; each group is in order of u. At most a seventh of the far
// datasets, rounded up, get a weekly sample in any 24 hours, so the first
// lookups of a large feed spread over a week.
func Plan(datasets []Dataset, now time.Time) []Dataset {
	var daily, weekly []Dataset
	far, spent := 0, 0
	for _, dataset := range datasets {
		samples := dataset.Samples
		slot, sampled := slotAt(samples, now)
		next := max(len(samples.Counts), 1)
		if dataset.U <= NearRamp {
			if !sampled || slot >= next {
				daily = append(daily, dataset)
			}
			continue
		}
		far++
		if sampled && slot == 0 {
			spent++
		}
		switch {
		case sampled && slot == next && staysDaily(samples.Counts):
			daily = append(daily, dataset)
		case !sampled || slot >= next-1+Window:
			weekly = append(weekly, dataset)
		}
	}
	byU := func(a, b Dataset) int { return cmp.Or(cmp.Compare(a.U, b.U), cmp.Compare(a.ID, b.ID)) }
	slices.SortFunc(daily, byU)
	slices.SortFunc(weekly, byU)
	allowed := max((far+Window-1)/Window-spent, 0)
	return append(daily, weekly[:min(allowed, len(weekly))]...)
}

// staysDaily reports whether a far dataset is sampled in the next slot too. A
// low sample asks for the six slots after it, and a low window means a rescue
// that must be watched until it ends.
func staysDaily(counts []int) bool {
	last := func(n int) []int { return counts[max(len(counts)-n, 0):] }
	return slices.ContainsFunc(last(Window-1), func(count int) bool { return count < Floor }) ||
		len(counts) >= Window && sum(last(Window)) < Floor*Window
}
