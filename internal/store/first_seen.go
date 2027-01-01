package store

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
)

// FirstSeenKind distinguishes an index entry from a key statement.
type FirstSeenKind string

const (
	FirstSeenEntry        FirstSeenKind = "entry"
	FirstSeenStatement    FirstSeenKind = "statement"
	FirstSeenKeyStatement               = FirstSeenStatement
)

// FirstSeenKey identifies one hash in the first-seen log.
type FirstSeenKey struct {
	Kind FirstSeenKind
	Hash string
}

// FirstSeenStatus reports the state of the append-only log. Torn means a
// final partial line was ignored. Lost means no record in the file is trusted.
type FirstSeenStatus struct {
	Valid      bool
	Torn       bool
	Lost       bool
	ValidBytes int64
}

func validFirstSeenKind(kind FirstSeenKind) bool {
	return kind == FirstSeenEntry || kind == FirstSeenStatement
}

func validLogHash(hash string) bool {
	if hash == "" {
		return false
	}
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

type firstSeenCacheEntry struct {
	valid            bool
	exists           bool
	size             int64
	modTime          int64
	records          map[FirstSeenKey]time.Time
	statementRecords map[FirstSeenKey]time.Time
	status           FirstSeenStatus
}

func cloneFirstSeen(records map[FirstSeenKey]time.Time) map[FirstSeenKey]time.Time {
	clone := make(map[FirstSeenKey]time.Time, len(records))
	for key, seen := range records {
		clone[key] = seen
	}
	return clone
}

// firstSeenSnapshotLocked returns the process-wide first-seen snapshot.
// Existence, size and modification time are checked so a lost or replaced
// file is read again; every Store write also invalidates the cache. Callers
// that need a direct read use LoadFirstSeen.
func (s *Store) firstSeenSnapshotLocked(now time.Time) (map[FirstSeenKey]time.Time, FirstSeenStatus, error) {
	if _, err := s.ensureDurableLocked(now); err != nil {
		return nil, FirstSeenStatus{}, err
	}
	path, err := resolvePath(s.root, "first-seen")
	if err != nil {
		return nil, FirstSeenStatus{}, err
	}
	exists := false
	var size, modTime int64
	if info, statErr := os.Stat(path); statErr == nil {
		exists = true
		size = info.Size()
		modTime = info.ModTime().UnixNano()
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return nil, FirstSeenStatus{}, statErr
	}
	if cache := &s.firstSeenCache; cache.valid && cache.exists == exists && cache.size == size && cache.modTime == modTime {
		return cache.records, cache.status, nil
	}
	records, status, err := s.loadFirstSeenLocked()
	if err != nil {
		return nil, FirstSeenStatus{}, err
	}
	statements := make(map[FirstSeenKey]time.Time)
	for key, seen := range records {
		if key.Kind == FirstSeenStatement {
			statements[key] = seen
		}
	}
	if status.Lost {
		// Do not cache a transient read failure. The next snapshot call
		// retries, so a readable file can recover without a restart.
		return records, status, nil
	}
	s.firstSeenCache = firstSeenCacheEntry{
		valid:            true,
		exists:           exists,
		size:             size,
		modTime:          modTime,
		records:          records,
		statementRecords: statements,
		status:           status,
	}
	return records, status, nil
}

// LoadFirstSeen reads the durable entry and key-statement first-seen times.
// A torn final line is ignored; any other invalid line invalidates the whole
// log, so no old timer can be trusted. The returned map is private to the
// caller.
func (s *Store) LoadFirstSeen(now time.Time) (map[FirstSeenKey]time.Time, FirstSeenStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, FirstSeenStatus{}, err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return nil, FirstSeenStatus{}, err
	}
	records, status, err := s.loadFirstSeenLocked()
	if err != nil {
		return nil, FirstSeenStatus{}, err
	}
	return cloneFirstSeen(records), status, nil
}

// LoadFirstSeenSnapshot returns the store-wide shared first-seen snapshot.
// The caller must not mutate it. It lets one process with several followers
// keep one full copy of the log; a follower can retain only the key-statement
// subset it needs.
func (s *Store) LoadFirstSeenSnapshot(now time.Time) (map[FirstSeenKey]time.Time, FirstSeenStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, FirstSeenStatus{}, err
	}
	records, status, err := s.firstSeenSnapshotLocked(now)
	if err != nil {
		return nil, FirstSeenStatus{}, err
	}
	if status.Lost {
		return map[FirstSeenKey]time.Time{}, status, nil
	}
	return records, status, nil
}

func (s *Store) loadFirstSeenLocked() (map[FirstSeenKey]time.Time, FirstSeenStatus, error) {
	records := make(map[FirstSeenKey]time.Time)
	path, err := resolvePath(s.root, "first-seen")
	if err != nil {
		return records, FirstSeenStatus{}, err
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return records, FirstSeenStatus{Lost: true}, nil
	}
	if err != nil {
		// An unreadable log is lost too. It is not partially trusted; the
		// next record starts a fresh log with the injected clock.
		return records, FirstSeenStatus{Lost: true}, nil
	}

	status := FirstSeenStatus{Valid: true}
	if !strings.HasSuffix(string(contents), "\n") {
		// A torn final line is the only damage this append-only file can
		// tolerate. A file with no terminated header line is not usable.
		if !strings.Contains(string(contents), "\n") {
			return records, FirstSeenStatus{Lost: true}, nil
		}
		status.Torn = true
	}
	lines := strings.Split(string(contents), "\n")
	if lines[0] != firstSeenHeader {
		return records, FirstSeenStatus{Lost: true}, nil
	}
	terminated := strings.HasSuffix(string(contents), "\n")
	validBytes := int64(len(contents))
	if !terminated {
		validBytes = int64(strings.LastIndex(string(contents), "\n") + 1)
	}
	status.ValidBytes = validBytes

	limit := len(lines) - 1
	for index := 1; index < limit; index++ {
		line := lines[index]
		if line == "" {
			return map[FirstSeenKey]time.Time{}, FirstSeenStatus{Lost: true}, nil
		}
		fields, err := parseFields(line)
		if err != nil {
			return map[FirstSeenKey]time.Time{}, FirstSeenStatus{Lost: true}, nil
		}
		seenText, ok := fieldValue(fields, "seen")
		if !ok {
			return map[FirstSeenKey]time.Time{}, FirstSeenStatus{Lost: true}, nil
		}
		seen, err := parseDecimal(seenText)
		if err != nil || !validUnixSeconds(seen) {
			return map[FirstSeenKey]time.Time{}, FirstSeenStatus{Lost: true}, nil
		}
		entryHash, hasEntry := fieldValue(fields, "entry")
		statementHash, hasStatement := fieldValue(fields, "statement")
		if hasEntry == hasStatement {
			return map[FirstSeenKey]time.Time{}, FirstSeenStatus{Lost: true}, nil
		}
		key := FirstSeenKey{Kind: FirstSeenEntry, Hash: entryHash}
		if hasStatement {
			key = FirstSeenKey{Kind: FirstSeenStatement, Hash: statementHash}
		}
		if !validLogHash(key.Hash) {
			return map[FirstSeenKey]time.Time{}, FirstSeenStatus{Lost: true}, nil
		}
		if _, exists := records[key]; !exists {
			// The log is write-once. If a damaged or externally edited
			// file repeats a key, the first valid record wins.
			records[key] = time.Unix(seen, 0)
		}
	}
	return records, status, nil
}

// LoadFirstSeenStatementsSnapshot returns only the key-statement times from
// the shared snapshot. The caller must not mutate the returned map.
func (s *Store) LoadFirstSeenStatementsSnapshot(now time.Time) (map[FirstSeenKey]time.Time, FirstSeenStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, FirstSeenStatus{}, err
	}
	_, status, err := s.firstSeenSnapshotLocked(now)
	if err != nil {
		return nil, FirstSeenStatus{}, err
	}
	if status.Lost {
		return map[FirstSeenKey]time.Time{}, status, nil
	}
	return s.firstSeenCache.statementRecords, status, nil
}

// RecordFirstSeenBatch records first-seen times for many entries or key
// statements with one read and validation of the log and one atomic write.
// Existing records keep their original time, and a duplicate key in keys is
// written once. The returned map contains every record in the resulting log.
func (s *Store) RecordFirstSeenBatch(keys []FirstSeenKey, now time.Time) (map[FirstSeenKey]time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return nil, err
	}
	s.firstSeenCache.valid = false
	records, status, err := s.loadFirstSeenLocked()
	if err != nil {
		return nil, err
	}
	seen := time.Unix(now.Unix(), 0)
	pending := make(map[FirstSeenKey]bool)
	var lines []string
	for _, key := range keys {
		if !validFirstSeenKind(key.Kind) {
			return nil, fmt.Errorf("store: unknown first-seen kind %q", key.Kind)
		}
		if !validLogHash(key.Hash) {
			return nil, errors.New("store: invalid first-seen hash")
		}
		if _, exists := records[key]; exists {
			continue
		}
		if pending[key] {
			continue
		}
		pending[key] = true
		records[key] = seen
		lines = append(lines, "seen="+fmt.Sprintf("%d", seen.Unix())+"\t"+string(key.Kind)+"="+key.Hash)
	}
	if len(lines) == 0 {
		return records, nil
	}
	if status.Lost {
		contents := firstSeenHeader + "\n" + strings.Join(lines, "\n") + "\n"
		if err := s.replaceFileLocked("first-seen", "first-seen.tmp", []byte(contents)); err != nil {
			return nil, err
		}
		return records, nil
	}
	path, err := resolvePath(s.root, "first-seen")
	if err != nil {
		return nil, err
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if status.Torn {
		if status.ValidBytes < 0 || status.ValidBytes > int64(len(existing)) {
			return nil, errors.New("store: invalid first-seen truncation point")
		}
		existing = existing[:status.ValidBytes]
	}
	contents := append(existing, []byte(strings.Join(lines, "\n")+"\n")...)
	if err := s.replaceFileLocked("first-seen", "first-seen.tmp", contents); err != nil {
		return nil, err
	}
	return records, nil
}

// ForgetFirstSeen takes back records that were written for a feed that is not
// followed after all, and those of orders that a freeze ignores. Never use it for
// anything else: a lost time cannot be found again.
func (s *Store) ForgetFirstSeen(keys []FirstSeenKey, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return err
	}
	path, err := resolvePath(s.root, "first-seen")
	if err != nil {
		return err
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || len(keys) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	forget := make(map[string]bool)
	for _, key := range keys {
		forget[string(key.Kind)+"="+key.Hash] = true
	}
	var kept []byte
	for line := range bytes.Lines(contents) {
		if !slices.ContainsFunc(strings.Split(strings.TrimSuffix(string(line), "\n"), "\t"), func(field string) bool { return forget[field] }) {
			kept = append(kept, line...)
		}
	}
	s.firstSeenCache.valid = false
	return s.replaceFileLocked("first-seen", "first-seen.tmp", kept)
}

// RecordFirstSeen records the injected clock's time the first time hash is
// seen. Recording the same entry or key statement again never changes it.
func (s *Store) RecordFirstSeen(kind FirstSeenKind, hash string, now time.Time) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return time.Time{}, err
	}
	if !validFirstSeenKind(kind) {
		return time.Time{}, fmt.Errorf("store: unknown first-seen kind %q", kind)
	}
	if !validLogHash(hash) {
		return time.Time{}, errors.New("store: invalid first-seen hash")
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return time.Time{}, err
	}
	s.firstSeenCache.valid = false
	records, status, err := s.loadFirstSeenLocked()
	if err != nil {
		return time.Time{}, err
	}
	key := FirstSeenKey{Kind: kind, Hash: hash}
	if seen, ok := records[key]; ok {
		return seen, nil
	}
	seen := time.Unix(now.Unix(), 0)
	line := "seen=" + fmt.Sprintf("%d", seen.Unix()) + "\t" + string(kind) + "=" + hash
	if status.Lost {
		contents := firstSeenHeader + "\n" + line + "\n"
		if err := s.writeFileDirectLocked("first-seen", []byte(contents), false); err != nil {
			return time.Time{}, err
		}
		return seen, nil
	}
	if status.Torn {
		if err := s.truncateFileLocked("first-seen", status.ValidBytes); err != nil {
			return time.Time{}, err
		}
	}
	if err := s.appendLineLocked("first-seen", line); err != nil {
		return time.Time{}, err
	}
	return seen, nil
}

// RecordFirstSeenKey is the FirstSeenKey form of RecordFirstSeen.
func (s *Store) RecordFirstSeenKey(key FirstSeenKey, now time.Time) (time.Time, error) {
	return s.RecordFirstSeen(key.Kind, key.Hash, now)
}

func (s *Store) RecordEntryFirstSeen(hash string, now time.Time) (time.Time, error) {
	return s.RecordFirstSeen(FirstSeenEntry, hash, now)
}

func (s *Store) RecordKeyStatementFirstSeen(hash string, now time.Time) (time.Time, error) {
	return s.RecordFirstSeen(FirstSeenStatement, hash, now)
}

// FirstSeen returns the raw stored time, or the time clamped to now when an
// injected clock reading is supplied. The bool is false when the hash has no
// record. Use ObserveFirstSeen to record a missing time.
func (s *Store) FirstSeen(kind FirstSeenKind, hash string, now ...time.Time) (time.Time, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return time.Time{}, false, err
	}
	records, _, err := s.loadFirstSeenLocked()
	if err != nil {
		return time.Time{}, false, err
	}
	seen, ok := records[FirstSeenKey{Kind: kind, Hash: hash}]
	if !ok {
		return time.Time{}, false, nil
	}
	if len(now) != 0 {
		seen = ClampFirstSeen(seen, now[0])
	}
	return seen, true, nil
}

// FirstSeenAt returns the timer-effective first-seen time at now. A future
// record is clamped to now, so turning the clock back cannot shorten a wait.
func (s *Store) FirstSeenAt(kind FirstSeenKind, hash string, now time.Time) (time.Time, bool, error) {
	return s.FirstSeen(kind, hash, now)
}

// ObserveFirstSeen returns the timer-effective time for an item being
// processed. If it has no record, now is appended and becomes its first-seen
// time. The bool reports whether a record already existed.
func (s *Store) ObserveFirstSeen(kind FirstSeenKind, hash string, now time.Time) (time.Time, bool, error) {
	if seen, ok, err := s.FirstSeen(kind, hash); err != nil {
		return time.Time{}, false, err
	} else if ok {
		return ClampFirstSeen(seen, now), true, nil
	}
	seen, err := s.RecordFirstSeen(kind, hash, now)
	if err != nil {
		return time.Time{}, false, err
	}
	return ClampFirstSeen(seen, now), false, nil
}

// RestoreFirstSeen records now for every supplied key that has no durable
// time. Startup passes pending timers here after a first-seen loss; an
// existing record is never changed.
func (s *Store) RestoreFirstSeen(keys []FirstSeenKey, now time.Time) error {
	_, err := s.RecordFirstSeenBatch(keys, now)
	return err
}

// FirstSeenTime is an alias for FirstSeenAt.
func (s *Store) FirstSeenTime(kind FirstSeenKind, hash string, now time.Time) (time.Time, bool, error) {
	return s.FirstSeenAt(kind, hash, now)
}

// RecordFirstSeenEntry is an alias for RecordEntryFirstSeen.
func (s *Store) RecordFirstSeenEntry(hash string, now time.Time) (time.Time, error) {
	return s.RecordEntryFirstSeen(hash, now)
}

// RecordFirstSeenStatement is an alias for RecordKeyStatementFirstSeen.
func (s *Store) RecordFirstSeenStatement(hash string, now time.Time) (time.Time, error) {
	return s.RecordKeyStatementFirstSeen(hash, now)
}

// EnsureFirstSeen is an alias for ObserveFirstSeen.
func (s *Store) EnsureFirstSeen(kind FirstSeenKind, hash string, now time.Time) (time.Time, bool, error) {
	return s.ObserveFirstSeen(kind, hash, now)
}
