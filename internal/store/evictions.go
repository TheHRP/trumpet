package store

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	evictionWindow        = 7 * 24 * time.Hour
	evictionWindowSeconds = int64(evictionWindow / time.Second)

	// maxUnixSeconds is the largest Unix second whose time.Time internal
	// offset does not overflow. Beyond it, time.Time comparisons can wrap
	// and make a future instant sort as old.
	maxUnixSeconds = int64(math.MaxInt64 - 62135596800)
)

func validUnixSeconds(seconds int64) bool {
	return seconds >= 0 && seconds <= maxUnixSeconds
}

// unixSeconds returns t's raw Unix seconds when they are in the range where
// durable timestamps and time.Time arithmetic remain usable.
func unixSeconds(t time.Time) (int64, bool) {
	if t.IsZero() {
		return 0, false
	}
	seconds := t.Unix()
	if !validUnixSeconds(seconds) {
		return 0, false
	}
	return seconds, true
}

func evictionBlockActive(now, blockedUntil time.Time) bool {
	if blockedUntil.IsZero() {
		return false
	}
	nowSeconds, ok := unixSeconds(now)
	if !ok {
		return true
	}
	blockedUntilSeconds, ok := unixSeconds(blockedUntil)
	if !ok {
		return true
	}
	return nowSeconds < blockedUntilSeconds
}

// Eviction records bytes removed by ordinary eviction for one feed.
type Eviction struct {
	Time      time.Time
	Feed      string
	DatasetID string
	Bytes     int64
	// Erased marks the entry that says the erase of the dataset's last eviction
	// is complete. Its Bytes are zero.
	Erased bool
}

// EvictionStatus reports the durable ledger's usability and its
// automatic-eviction blocks.
type EvictionStatus struct {
	Valid bool
	Lost  bool
	// BlockedUntil ends the block written after a loss. It holds for every feed.
	BlockedUntil time.Time
	// FeedBlockedUntil ends the blocks that BlockEvictions wrote, by feed address.
	// It is never nil when LoadEvictions gives no error.
	FeedBlockedUntil map[string]time.Time
}

// LoadEvictions reads the durable eviction ledger, applying the seven-day
// automatic-eviction block if the file is missing or damaged.
func (s *Store) LoadEvictions(now time.Time) ([]Eviction, EvictionStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, EvictionStatus{}, err
	}
	if _, ok := unixSeconds(now); !ok {
		return nil, EvictionStatus{}, errors.New("store: current time is outside the supported Unix-second range")
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return nil, EvictionStatus{}, err
	}
	return s.loadEvictionsLocked(now)
}

func (s *Store) loadEvictionsLocked(now time.Time) ([]Eviction, EvictionStatus, error) {
	nowSeconds, ok := unixSeconds(now)
	if !ok {
		return nil, EvictionStatus{}, errors.New("store: current time is outside the supported Unix-second range")
	}

	entries, status, err := s.readEvictionsLocked()
	if err == nil && status.Valid {
		return entries, status, nil
	}

	// Loss is fail-closed: never start with an empty allowance. The block is
	// itself durable, so a restart cannot clear it early.
	blockedUntilSeconds := nowSeconds + int64(evictionLossBlock/time.Second)
	if blockedUntilSeconds > maxUnixSeconds {
		return nil, status, errors.New("store: eviction loss block is outside the supported Unix-second range")
	}
	// The file may be damaged beyond use but still carry a longer
	// block from an earlier loss. Reading it for that one protective
	// value can only delay eviction; never trust its allowances.
	best, feeds := s.bestEffortEvictionBlocksLocked()
	if !best.IsZero() {
		bestSeconds, ok := unixSeconds(best)
		if !ok {
			return nil, status, errors.New("store: eviction block is outside the supported Unix-second range")
		}
		// Every loss changes the block, so that each feed notices it.
		blockedUntilSeconds = max(blockedUntilSeconds, min(bestSeconds+1, maxUnixSeconds))
	}
	if !status.BlockedUntil.IsZero() {
		statusSeconds, ok := unixSeconds(status.BlockedUntil)
		if !ok {
			return nil, status, errors.New("store: eviction block is outside the supported Unix-second range")
		}
		if statusSeconds > blockedUntilSeconds {
			blockedUntilSeconds = statusSeconds
		}
	}
	blockedUntil := time.Unix(blockedUntilSeconds, 0)
	status.Valid = false
	status.Lost = true
	status.BlockedUntil = blockedUntil
	status.FeedBlockedUntil = feeds
	contents := evictionsHeader + "\nblocked-until=" + fmt.Sprintf("%d", blockedUntilSeconds) + "\n"
	for _, feed := range slices.Sorted(maps.Keys(feeds)) {
		contents += fmt.Sprintf("blocked-until=%d\tfeed=%s\n", feeds[feed].Unix(), feed)
	}
	// Atomic: a file cut short after its header would pass for an empty ledger.
	if writeErr := s.replaceFileLocked("evictions", "evictions.tmp", []byte(contents)); writeErr != nil {
		return nil, status, errors.Join(err, writeErr)
	}
	return nil, status, nil
}

// bestEffortEvictionBlocksLocked returns the longest block of every feed, and that
// of each single feed, from a damaged ledger. A block line that was cut short may
// have lost its feed, so it counts for every feed.
func (s *Store) bestEffortEvictionBlocksLocked() (all time.Time, feeds map[string]time.Time) {
	feeds = make(map[string]time.Time)
	path, err := resolvePath(s.root, "evictions")
	if err != nil {
		return all, feeds
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return all, feeds
	}
	lines := strings.Split(string(contents), "\n")
	for i, line := range lines {
		fields, err := parseFields(line)
		if err != nil {
			continue
		}
		text, ok := fieldValue(fields, "blocked-until")
		if !ok {
			continue
		}
		seconds, err := parseDecimal(text)
		if err != nil || !validUnixSeconds(seconds) {
			continue
		}
		until := time.Unix(seconds, 0)
		feed, one := fieldValue(fields, "feed")
		if one && validPathComponent(feed) && i < len(lines)-1 {
			if until.After(feeds[feed]) {
				feeds[feed] = until
			}
		} else if until.After(all) {
			all = until
		}
	}
	return all, feeds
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
	open := make(map[string]bool) // evicted, and the erase is not complete
	status := EvictionStatus{Valid: true, FeedBlockedUntil: make(map[string]time.Time)}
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
			if err != nil || !validUnixSeconds(seconds) {
				return nil, EvictionStatus{Lost: true}, nil
			}
			until := time.Unix(seconds, 0)
			feed, one := fieldValue(fields, "feed")
			switch {
			case one && !validPathComponent(feed):
				return nil, EvictionStatus{Lost: true}, nil
			case one && until.After(status.FeedBlockedUntil[feed]):
				status.FeedBlockedUntil[feed] = until
			case !one && until.After(status.BlockedUntil):
				status.BlockedUntil = until
			}
			continue
		}

		timeText, ok := fieldValue(fields, "time")
		if !ok {
			return nil, EvictionStatus{Lost: true}, nil
		}
		seconds, err := parseDecimal(timeText)
		if err != nil || !validUnixSeconds(seconds) {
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
		// A damaged erase-complete line must not pass for an eviction: its dataset
		// may have been downloaded again, and that copy would be erased.
		_, marked := fieldValue(fields, evictionErased.Name)
		erased := slices.Contains(fields, evictionErased)
		if marked != erased || erased != (bytes == 0) || erased && !open[datasetID] {
			return nil, EvictionStatus{Lost: true}, nil
		}
		open[datasetID] = !erased
		entries = append(entries, Eviction{
			Time:      time.Unix(seconds, 0),
			Feed:      feed,
			DatasetID: datasetID,
			Bytes:     bytes,
			Erased:    erased,
		})
	}
	return entries, status, nil
}

// evictionErased marks the entry that ends an eviction.
var evictionErased = StateField{Name: "erased", Value: "yes"}

// RecordEviction appends one ordinary eviction to the durable ledger. From then
// on it is committed: UnfinishedEvictions names it until FinishEviction. It refuses
// while a block is active, also one that it writes because the ledger is lost.
func (s *Store) RecordEviction(feed, datasetID string, bytes int64, now time.Time) error {
	return s.appendEviction(feed, datasetID, bytes, now, "")
}

// FinishEviction records that the files of a committed eviction are gone. It
// counts no bytes. Without it, a restart could not tell an erase that a crash cut
// short from a copy that was downloaded again later. When the ledger was lost since,
// it no longer names the eviction, and there is nothing to record.
func (s *Store) FinishEviction(eviction Eviction, now time.Time) error {
	return s.appendEviction(eviction.Feed, eviction.DatasetID, 0, now, "\t"+evictionErased.Name+"="+evictionErased.Value)
}

// UnfinishedEvictions returns the evictions, of any feed, that are in the ledger
// but whose erase is not known to be complete.
func (s *Store) UnfinishedEvictions(now time.Time) ([]Eviction, error) {
	entries, _, err := s.LoadEvictions(now)
	if err != nil {
		return nil, err
	}
	return unfinishedEvictions(entries), nil
}

func unfinishedEvictions(entries []Eviction) (unfinished []Eviction) {
	for _, entry := range entries {
		unfinished = slices.DeleteFunc(unfinished, func(e Eviction) bool { return e.DatasetID == entry.DatasetID })
		if !entry.Erased {
			unfinished = append(unfinished, entry)
		}
	}
	return unfinished
}

// BlockEvictions disables automatic eviction for one feed until at least the given
// time. An earlier block that lasts longer stays in force. The line names the feed,
// so that it is not taken for a block after a loss, which ends every feed's credit.
func (s *Store) BlockEvictions(feed string, until, now time.Time) error {
	if !validPathComponent(feed) {
		return fmt.Errorf("%w: invalid feed address", ErrInvalidPath)
	}
	seconds, ok := unixSeconds(until)
	if !ok {
		return errors.New("store: eviction block is outside the supported Unix-second range")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return err
	}
	if _, _, err := s.loadEvictionsLocked(now); err != nil {
		return err
	}
	return s.appendLineLocked("evictions", fmt.Sprintf("blocked-until=%d\tfeed=%s", seconds, feed))
}

func (s *Store) appendEviction(feed, datasetID string, bytes int64, now time.Time, extra string) error {
	if !validPathComponent(feed) {
		return fmt.Errorf("%w: invalid feed address", ErrInvalidPath)
	}
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}
	if bytes < 0 || bytes == 0 && extra == "" {
		return errors.New("store: evicted bytes must be positive")
	}
	nowSeconds, ok := unixSeconds(now)
	if !ok {
		return errors.New("store: eviction time is outside the supported Unix-second range")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return err
	}
	entries, status, err := s.loadEvictionsLocked(now)
	if err != nil {
		return err
	}
	if extra != "" && !slices.ContainsFunc(unfinishedEvictions(entries), func(e Eviction) bool { return e.DatasetID == datasetID }) {
		return nil
	}
	if extra == "" && (evictionBlockActive(now, status.BlockedUntil) || evictionBlockActive(now, status.FeedBlockedUntil[feed])) {
		return errors.New("store: automatic eviction is blocked")
	}
	line := "time=" + fmt.Sprintf("%d", nowSeconds) + "\tfeed=" + feed + "\tdataset=" + datasetID + "\tbytes=" + fmt.Sprintf("%d", bytes) + extra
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
	if _, ok := unixSeconds(now); !ok {
		return 0, errors.New("store: current time is outside the supported Unix-second range")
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
	nowSeconds, ok := unixSeconds(now)
	if !ok {
		return 0, errors.New("store: current time is outside the supported Unix-second range")
	}
	windowStart := nowSeconds - evictionWindowSeconds
	var total int64
	for _, entry := range entries {
		seconds, ok := unixSeconds(entry.Time)
		if !ok {
			return 0, errors.New("store: eviction entry time is outside the supported Unix-second range")
		}
		if entry.Feed != feed {
			continue
		}
		// Compare the raw Unix seconds. A time.Time built from an
		// out-of-range durable timestamp can sort as old; an entry in the
		// future counts at now, so a clock rollback cannot hide its bytes.
		if seconds > nowSeconds {
			seconds = nowSeconds
		}
		if seconds <= windowStart {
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

// EvictionBlocked reports the ledger's durable automatic-eviction block after a
// loss. The blocks of single feeds are in EvictionStatus.
// At the exact blocked-until instant the block has expired.
func (s *Store) EvictionBlocked(now time.Time) (bool, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return true, time.Time{}, err
	}
	nowSeconds, ok := unixSeconds(now)
	if !ok {
		return true, time.Time{}, errors.New("store: current time is outside the supported Unix-second range")
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return true, time.Time{}, err
	}
	_, status, err := s.loadEvictionsLocked(now)
	if err != nil {
		return true, status.BlockedUntil, err
	}
	if status.BlockedUntil.IsZero() {
		return false, status.BlockedUntil, nil
	}
	blockedUntilSeconds, ok := unixSeconds(status.BlockedUntil)
	if !ok {
		return true, status.BlockedUntil, errors.New("store: eviction block is outside the supported Unix-second range")
	}
	return nowSeconds < blockedUntilSeconds, status.BlockedUntil, nil
}

// EvictionRecord is an alias for Eviction.
type EvictionRecord = Eviction

// EvictedBytesInLast7Days is an alias for EvictedBytesLast7Days.
func (s *Store) EvictedBytesInLast7Days(feed string, now time.Time) (int64, error) {
	return s.EvictedBytesLast7Days(feed, now)
}
