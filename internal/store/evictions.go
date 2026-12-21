package store

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strings"
	"time"
)

const evictionWindow = 7 * 24 * time.Hour

// Eviction records bytes removed by ordinary eviction for one feed.
type Eviction struct {
	Time      time.Time
	Feed      string
	DatasetID string
	Bytes     int64
}

// EvictionStatus reports the durable ledger's usability and any
// automatic-eviction block written after a loss.
type EvictionStatus struct {
	Valid        bool
	Lost         bool
	BlockedUntil time.Time
}

// LoadEvictions reads the durable eviction ledger, applying the seven-day
// automatic-eviction block if the file is missing or damaged.
func (s *Store) LoadEvictions(now time.Time) ([]Eviction, EvictionStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, EvictionStatus{}, err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return nil, EvictionStatus{}, err
	}
	return s.loadEvictionsLocked(now)
}

func (s *Store) loadEvictionsLocked(now time.Time) ([]Eviction, EvictionStatus, error) {
	entries, status, err := s.readEvictionsLocked()
	if err == nil && status.Valid {
		return entries, status, nil
	}

	// Loss is fail-closed: never start with an empty allowance. The block is
	// itself durable, so a restart cannot clear it early.
	blockedUntil := time.Unix(now.Unix(), 0).Add(evictionLossBlock)
	// The file may be damaged beyond use but still carry a longer
	// block from an earlier loss. Reading it for that one protective
	// value can only delay eviction; never trust its allowances.
	if best := s.bestEffortEvictionBlockLocked(); best.After(status.BlockedUntil) {
		status.BlockedUntil = best
	}
	if status.BlockedUntil.After(blockedUntil) {
		blockedUntil = status.BlockedUntil
	}
	status.Valid = false
	status.Lost = true
	status.BlockedUntil = blockedUntil
	if writeErr := s.writeFileDirectLocked("evictions", []byte(evictionsHeader+"\nblocked-until="+fmt.Sprintf("%d", blockedUntil.Unix())+"\n"), false); writeErr != nil {
		return nil, status, errors.Join(err, writeErr)
	}
	return nil, status, nil
}

func (s *Store) bestEffortEvictionBlockLocked() time.Time {
	path, err := resolvePath(s.root, "evictions")
	if err != nil {
		return time.Time{}
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	var latest time.Time
	for _, line := range strings.Split(string(contents), "\n") {
		fields, err := parseFields(line)
		if err != nil {
			continue
		}
		text, ok := fieldValue(fields, "blocked-until")
		if !ok {
			continue
		}
		seconds, err := parseDecimal(text)
		if err != nil || seconds < 0 {
			continue
		}
		blocked := time.Unix(seconds, 0)
		if blocked.After(latest) {
			latest = blocked
		}
	}
	return latest
}

func (s *Store) readEvictionsLocked() ([]Eviction, EvictionStatus, error) {
	path, err := resolvePath(s.root, "evictions")
	if err != nil {
		return nil, EvictionStatus{}, err
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, EvictionStatus{Lost: true}, nil
	}
	if err != nil {
		return nil, EvictionStatus{Lost: true}, err
	}
	if !strings.HasSuffix(string(contents), "\n") {
		// A torn eviction line is treated as loss: it could hide bytes that
		// must count against the weekly allowance.
		return nil, EvictionStatus{Lost: true}, nil
	}
	lines := strings.Split(string(contents), "\n")
	if len(lines) < 2 || lines[0] != evictionsHeader {
		return nil, EvictionStatus{Lost: true}, nil
	}

	var entries []Eviction
	status := EvictionStatus{Valid: true}
	for _, line := range lines[1 : len(lines)-1] {
		if line == "" {
			return nil, EvictionStatus{Lost: true}, nil
		}
		fields, err := parseFields(line)
		if err != nil {
			return nil, EvictionStatus{Lost: true}, nil
		}
		if blockedText, ok := fieldValue(fields, "blocked-until"); ok {
			if _, hasTime := fieldValue(fields, "time"); hasTime {
				return nil, EvictionStatus{Lost: true}, nil
			}
			seconds, err := parseDecimal(blockedText)
			if err != nil || seconds < 0 {
				return nil, EvictionStatus{Lost: true}, nil
			}
			blocked := time.Unix(seconds, 0)
			if blocked.After(status.BlockedUntil) {
				status.BlockedUntil = blocked
			}
			continue
		}

		timeText, ok := fieldValue(fields, "time")
		if !ok {
			return nil, EvictionStatus{Lost: true}, nil
		}
		seconds, err := parseDecimal(timeText)
		if err != nil || seconds < 0 {
			return nil, EvictionStatus{Lost: true}, nil
		}
		feed, ok := fieldValue(fields, "feed")
		if !ok || !validPathComponent(feed) {
			return nil, EvictionStatus{Lost: true}, nil
		}
		datasetID, ok := fieldValue(fields, "dataset")
		if !ok || !ValidDatasetID(datasetID) {
			return nil, EvictionStatus{Lost: true}, nil
		}
		bytesText, ok := fieldValue(fields, "bytes")
		if !ok {
			return nil, EvictionStatus{Lost: true}, nil
		}
		bytes, err := parseDecimal(bytesText)
		if err != nil || bytes < 0 {
			return nil, EvictionStatus{Lost: true}, nil
		}
		entries = append(entries, Eviction{
			Time:      time.Unix(seconds, 0),
			Feed:      feed,
			DatasetID: datasetID,
			Bytes:     bytes,
		})
	}
	return entries, status, nil
}

// RecordEviction appends one ordinary eviction to the durable ledger.
func (s *Store) RecordEviction(feed, datasetID string, bytes int64, now time.Time) error {
	if !validPathComponent(feed) {
		return fmt.Errorf("%w: invalid feed address", ErrInvalidPath)
	}
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}
	if bytes < 0 {
		return errors.New("store: evicted bytes cannot be negative")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return err
	}
	_, _, err := s.loadEvictionsLocked(now)
	if err != nil {
		return err
	}
	line := "time=" + fmt.Sprintf("%d", now.Unix()) + "\tfeed=" + feed + "\tdataset=" + datasetID + "\tbytes=" + fmt.Sprintf("%d", bytes)
	return s.appendLineLocked("evictions", line)
}

// AddEviction is an alias for RecordEviction.
func (s *Store) AddEviction(feed, datasetID string, bytes int64, now time.Time) error {
	return s.RecordEviction(feed, datasetID, bytes, now)
}

// EvictedBytesLast7Days sums this feed's ordinary evictions in the approved
// rolling window (now-7d, now]. A record stamped in the future is treated as
// now, so moving the clock backwards cannot remove it from the window.
func (s *Store) EvictedBytesLast7Days(feed string, now time.Time) (int64, error) {
	if !validPathComponent(feed) {
		return 0, fmt.Errorf("%w: invalid feed address", ErrInvalidPath)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return 0, err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return 0, err
	}
	entries, _, err := s.loadEvictionsLocked(now)
	if err != nil {
		return 0, err
	}
	return sumEvictions(entries, feed, now)
}

func sumEvictions(entries []Eviction, feed string, now time.Time) (int64, error) {
	nowSeconds := now.Unix()
	windowStart := nowSeconds - int64(evictionWindow/time.Second)
	var total int64
	for _, entry := range entries {
		if entry.Feed != feed {
			continue
		}
		seconds := entry.Time.Unix()
		if entry.Time.After(now) {
			seconds = nowSeconds
		}
		if seconds <= windowStart || seconds > nowSeconds {
			continue
		}
		if math.MaxInt64-total < entry.Bytes {
			return 0, errors.New("store: eviction total overflows int64")
		}
		total += entry.Bytes
	}
	return total, nil
}

// BytesEvictedInLast7Days is an alias for EvictedBytesLast7Days.
func (s *Store) BytesEvictedInLast7Days(feed string, now time.Time) (int64, error) {
	return s.EvictedBytesLast7Days(feed, now)
}

// EvictedBytes is an alias for EvictedBytesLast7Days.
func (s *Store) EvictedBytes(feed string, now time.Time) (int64, error) {
	return s.EvictedBytesLast7Days(feed, now)
}

// EvictionBlocked reports the ledger's durable automatic-eviction block.
// At the exact blocked-until instant the block has expired.
func (s *Store) EvictionBlocked(now time.Time) (bool, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return true, time.Time{}, err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return true, time.Time{}, err
	}
	_, status, err := s.loadEvictionsLocked(now)
	if err != nil {
		return true, status.BlockedUntil, err
	}
	return !status.BlockedUntil.IsZero() && now.Before(status.BlockedUntil), status.BlockedUntil, nil
}

// EvictionRecord is an alias for Eviction.
type EvictionRecord = Eviction

// EvictedBytesInLast7Days is an alias for EvictedBytesLast7Days.
func (s *Store) EvictedBytesInLast7Days(feed string, now time.Time) (int64, error) {
	return s.EvictedBytesLast7Days(feed, now)
}
