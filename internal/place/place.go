// Package place computes dataset scores and the pure fill plan for a client.
//
// The score is weighted rendezvous hashing: a client's random 32-byte client
// ID picks a repeatable private point for every dataset, so copies spread
// without a coordinator. The lowest score is best. Fill selects the wanted
// set from those scores and the client's budget and reserve. The package is
// pure: it has no state, clock, randomness or I/O, and the client ID is
// always a parameter, so calls are safe from several goroutines.
//
// Rescue timing and eviction belong to later tickets. Fill reports held but
// unwanted datasets and datasets waiting for eviction; it never erases,
// downloads, stops seeding or decides an eviction.
package place

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"sort"
)

// ClientID is the client's raw 32-byte ID, as stored in its data directory.
// It is not a hexadecimal or base32 rendering.
type ClientID [32]byte

// DatasetID is a dataset's raw 20-byte BitTorrent v1 info hash, not its
// 40-character hexadecimal text.
type DatasetID [20]byte

// Dataset is the scoring input for one dataset: its ID and the weight on its
// add entry.
type Dataset struct {
	ID     DatasetID
	Weight float64
}

// ErrWeight marks a weight outside the approved range. The settled arithmetic
// requires a positive, finite weight. TOOT-25 has not approved the add-entry
// encoding or a narrower range; when it does, this is the validation point to
// tighten.
var ErrWeight = errors.New("place: weight must be positive and finite")

const (
	// uShift keeps the top 53 bits of the first eight hash bytes.
	uShift = 11
	// uScale is 2^53. k is in [1, 2^53], so u = k/2^53 is in (0, 1].
	uScale = 1 << 53
)

// digest returns SHA-256(client ID || dataset ID): 32 + 20 = 52 input bytes,
// with no separator or length prefix.
func digest(clientID ClientID, datasetID DatasetID) [sha256.Size]byte {
	var buf [len(clientID) + len(datasetID)]byte
	copy(buf[:len(clientID)], clientID[:])
	copy(buf[len(clientID):], datasetID[:])
	return sha256.Sum256(buf[:])
}

// uFromHash derives u from a raw SHA-256 digest. x is the first eight bytes
// as an unsigned big-endian integer; the other hash bytes are unused.
func uFromHash(sum [sha256.Size]byte) float64 {
	x := binary.BigEndian.Uint64(sum[:8])
	return uFromPrefix(x)
}

// uFromPrefix derives u from the first eight hash bytes. Adding one makes u
// strictly positive: an all-zero prefix gives 2^-53 and an all-ones prefix
// gives 1.
func uFromPrefix(x uint64) float64 {
	k := (x >> uShift) + 1
	return float64(k) / uScale
}

// kFromHash returns the integer k in [1, 2^53] with u = k/2^53. The rescue
// test uses it to compare u with day/100 exactly, without a rounded division.
func kFromHash(sum [sha256.Size]byte) uint64 {
	x := binary.BigEndian.Uint64(sum[:8])
	return (x >> uShift) + 1
}

// U returns the client's u for a dataset. It is the exact rational
// k/2^53 in (0, 1], represented exactly in binary64.
func U(clientID ClientID, datasetID DatasetID) float64 {
	return uFromHash(digest(clientID, datasetID))
}

// Score returns -ln(u)/weight for a dataset. The lowest score is best.
// A weight outside the approved range returns ErrWeight.
func Score(clientID ClientID, datasetID DatasetID, weight float64) (float64, error) {
	if err := checkWeight(weight); err != nil {
		return 0, err
	}
	return -math.Log(U(clientID, datasetID)) / weight, nil
}

func checkWeight(weight float64) error {
	if weight <= 0 || math.IsNaN(weight) || math.IsInf(weight, 0) {
		return ErrWeight
	}
	return nil
}

// Compare orders two datasets for a client: the lower score first, and equal
// scores by the lower raw dataset ID, with no epsilon. It returns -1 when a
// sorts first, +1 when b sorts first, and 0 when the scores and IDs are equal.
// Every caller sorts the same way by using this function or Sort.
func Compare(clientID ClientID, a, b Dataset) (int, error) {
	aScore, err := Score(clientID, a.ID, a.Weight)
	if err != nil {
		return 0, err
	}
	bScore, err := Score(clientID, b.ID, b.Weight)
	if err != nil {
		return 0, err
	}
	return compareScored(a.ID, aScore, b.ID, bScore), nil
}

// compareScored is the one ordering rule, shared by Compare and Sort.
func compareScored(aID DatasetID, aScore float64, bID DatasetID, bScore float64) int {
	switch {
	case aScore < bScore:
		return -1
	case aScore > bScore:
		return 1
	default:
		return bytes.Compare(aID[:], bID[:])
	}
}

type scoredDataset struct {
	id     DatasetID
	weight float64
	score  float64
}

// Sort orders datasets in place for a client, best score first, with the same
// tie-break as Compare. It validates every weight before changing the slice,
// so an error leaves the input untouched.
func Sort(clientID ClientID, datasets []Dataset) error {
	scored := make([]scoredDataset, len(datasets))
	for i, d := range datasets {
		score, err := Score(clientID, d.ID, d.Weight)
		if err != nil {
			return err
		}
		scored[i] = scoredDataset{id: d.ID, weight: d.Weight, score: score}
	}
	sortScored(scored)
	for i, s := range scored {
		datasets[i] = Dataset{ID: s.id, Weight: s.weight}
	}
	return nil
}

func sortScored(datasets []scoredDataset) {
	sort.Slice(datasets, func(i, j int) bool {
		return compareScored(datasets[i].id, datasets[i].score, datasets[j].id, datasets[j].score) < 0
	})
}

// RescueJoin reports whether this client joins the rescue of a dataset on a
// whole-number day n. Day 0 or less never joins; day 100 or more always joins.
// Between them the test is u <= n/100, using u and not the weighted score.
func RescueJoin(clientID ClientID, datasetID DatasetID, day int) bool {
	if day <= 0 {
		return false
	}
	if day >= 100 {
		return true
	}
	return rescueJoinK(kFromHash(digest(clientID, datasetID)), day)
}

// rescueJoinK compares u = k/2^53 with day/100 exactly:
//
//	k/2^53 <= day/100  <=>  100*k <= day*2^53.
//
// Both sides fit uint64 for k in [1, 2^53] and day in [1, 99]. The boundary
// is inclusive, so k = 2^51 (u = 0.25) joins on day 25 and u = 1 joins on
// day 100.
func rescueJoinK(k uint64, day int) bool {
	if day <= 0 {
		return false
	}
	if day >= 100 {
		return true
	}
	return 100*k <= uint64(day)<<53
}
