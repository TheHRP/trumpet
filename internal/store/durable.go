package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	clientIDHeader   = "trumpet-client-id 1"
	firstSeenHeader  = "trumpet-first-seen 1"
	dropsHeader      = "trumpet-drops 1"
	dropsBlockHeader = "trumpet-drops-blocked 1"
	evictionsHeader  = "trumpet-evictions 1"

	clientIDWarningPeriod = 30 * 24 * time.Hour
	evictionLossBlock     = 7 * 24 * time.Hour
)

// ClientID is the raw 32-byte random client identity used by placement.
type ClientID [32]byte

func (id ClientID) String() string {
	return hex.EncodeToString(id[:])
}

// Bytes returns a copy of the raw ID.
func (id ClientID) Bytes() []byte {
	return append([]byte(nil), id[:]...)
}

// ClientIdentity is the durable client-id record plus what happened while
// loading it.
type ClientIdentity struct {
	ID        ClientID
	CreatedAt time.Time
	// Created is true only on the first-ever creation of this client ID.
	Created bool
	// Replaced is true when a missing, damaged or unknown-version file was
	// replaced during this load. Later starts learn the same safety window
	// from CreatedAt.
	Replaced bool
}

// EvictionBlockedUntil returns the end of the 30-day safety window for a
// newly created or replaced client ID.
func (id ClientIdentity) EvictionBlockedUntil() time.Time {
	if id.CreatedAt.IsZero() {
		return time.Time{}
	}
	createdSeconds, ok := unixSeconds(id.CreatedAt)
	if !ok {
		// An unusable creation time must not open the eviction window.
		return time.Unix(maxUnixSeconds, 0)
	}
	blockedUntilSeconds := createdSeconds + int64(clientIDWarningPeriod/time.Second)
	if blockedUntilSeconds > maxUnixSeconds {
		// The 30-day window cannot be represented safely beyond this point.
		// Keep the block at the latest usable instant instead of letting
		// time.Time arithmetic wrap.
		blockedUntilSeconds = maxUnixSeconds
	}
	return time.Unix(blockedUntilSeconds, 0)
}

// AutomaticEvictionBlocked reports the TOOT-40 safety window for a new
// client ID. Placement treats the new ID as unproven until 30 days have
// passed on the injected clock.
func (id ClientIdentity) AutomaticEvictionBlocked(now time.Time) bool {
	if id.CreatedAt.IsZero() {
		return false
	}
	nowSeconds, ok := unixSeconds(now)
	if !ok {
		return true
	}
	createdSeconds, ok := unixSeconds(id.CreatedAt)
	if !ok {
		return true
	}
	blockedUntilSeconds := createdSeconds + int64(clientIDWarningPeriod/time.Second)
	if blockedUntilSeconds > maxUnixSeconds {
		// No usable clock reading can be past the end of this window.
		return true
	}
	return nowSeconds < blockedUntilSeconds
}

// Warning reports the 30-day warning required after a client-id loss. The
// file cannot distinguish a replacement from a first creation after a
// restart, so it warns for the whole safety window.
func (id ClientIdentity) Warning(now time.Time) (string, bool) {
	until := id.EvictionBlockedUntil()
	if until.IsZero() || !id.AutomaticEvictionBlocked(now) {
		return "", false
	}
	if id.Replaced {
		return fmt.Sprintf("client-id was lost or damaged: a new client ID was created; automatic eviction is disabled until %s", until.UTC().Format(time.RFC3339)), true
	}
	// The file does not record whether this identity replaced an older
	// one. Warning for the whole safety window therefore covers every
	// start after a loss, as TOOT-40 requires.
	return fmt.Sprintf("client ID is less than 30 days old; automatic eviction is disabled until %s", until.UTC().Format(time.RFC3339)), true
}

// DurableStatus is the startup view of every fact that a rescan cannot
// recover. Warnings are meant to be shown to the volunteer.
type DurableStatus struct {
	ClientID              ClientIdentity
	FirstSeenValid        bool
	FirstSeenTorn         bool
	Drops                 map[string]struct{}
	DropsBlocked          bool
	DropsLost             bool
	EvictionsValid        bool
	EvictionsBlockedUntil time.Time
	Warnings              []string
}

type durableInit struct {
	createdClient bool
}

// ensureDurableLocked initialises all durable files on a genuinely new data
// directory. Once any sign of earlier use exists, a missing file is left for
// that file's loss rule instead of being silently recreated as empty.
func (s *Store) ensureDurableLocked(now time.Time) (durableInit, error) {
	if s.durableReady {
		return durableInit{}, nil
	}
	fresh, err := s.durableFreshLocked()
	if err != nil {
		return durableInit{}, err
	}
	if !fresh {
		s.durableReady = true
		return durableInit{}, nil
	}

	if _, err := s.createClientIDLocked(now); err != nil {
		return durableInit{}, err
	}
	if err := s.createHeaderFileLocked("first-seen", firstSeenHeader); err != nil {
		return durableInit{}, err
	}
	if err := s.createHeaderFileLocked("drops", dropsHeader); err != nil {
		return durableInit{}, err
	}
	if err := s.createHeaderFileLocked("evictions", evictionsHeader); err != nil {
		return durableInit{}, err
	}
	s.durableReady = true
	return durableInit{createdClient: true}, nil
}

func (s *Store) durableFreshLocked() (bool, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case MarkerName, LockName:
			continue
		}
		return false, nil
	}
	return true, nil
}

func (s *Store) createHeaderFileLocked(relative, header string) error {
	return s.writeNewFileLocked(relative, []byte(header+"\n"))
}

// LoadDurable reads every durable fact and applies its approved loss rule.
// It never reads the system clock; now is the injected clock reading.
func (s *Store) LoadDurable(now time.Time) (DurableStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return DurableStatus{}, err
	}
	init, err := s.ensureDurableLocked(now)
	if err != nil {
		return DurableStatus{}, err
	}

	var status DurableStatus
	identity, err := s.loadClientIdentityLocked(now, init.createdClient)
	if err != nil {
		return status, err
	}
	status.ClientID = identity

	firstSeen, firstSeenStatus, firstSeenErr := s.loadFirstSeenLocked()
	status.FirstSeenValid = firstSeenStatus.Valid
	status.FirstSeenTorn = firstSeenStatus.Torn
	_ = firstSeen

	drops, dropsStatus, dropsErr := s.loadDropsLocked(now)
	status.Drops = drops
	status.DropsBlocked = dropsStatus.Blocked
	status.DropsLost = dropsStatus.Lost

	evictions, evictionsStatus, evictionsErr := s.loadEvictionsLocked(now)
	status.EvictionsValid = evictionsStatus.Valid
	status.EvictionsBlockedUntil = evictionsStatus.BlockedUntil
	_ = evictions

	if warning, ok := identity.Warning(now); ok {
		status.Warnings = append(status.Warnings, warning)
	}
	if !firstSeenStatus.Valid {
		status.Warnings = append(status.Warnings, "first-seen log is missing or damaged; every missing timer restarts when its entry or key statement is next processed")
	}
	if dropsStatus.Blocked {
		if dropsStatus.Lost {
			status.Warnings = append(status.Warnings, "local drop list is missing or damaged; downloads are blocked until drops.blocked is removed after drops is restored or deliberately recreated")
		} else {
			status.Warnings = append(status.Warnings, "downloads are blocked by drops.blocked; remove it only after checking the local drop list")
		}
	}
	if evictionsStatus.Lost {
		status.Warnings = append(status.Warnings, fmt.Sprintf("eviction ledger is missing or damaged; automatic eviction is disabled until %s", evictionsStatus.BlockedUntil.UTC().Format(time.RFC3339)))
	} else if evictionBlockActive(now, evictionsStatus.BlockedUntil) {
		status.Warnings = append(status.Warnings, fmt.Sprintf("automatic eviction is disabled until %s", evictionsStatus.BlockedUntil.UTC().Format(time.RFC3339)))
	}

	return status, errors.Join(firstSeenErr, dropsErr, evictionsErr)
}

// LoadAll is an alias for LoadDurable.
func (s *Store) LoadAll(now time.Time) (DurableStatus, error) {
	return s.LoadDurable(now)
}

// LoadClientID reads the durable client ID, creating it once on a new data
// directory and replacing a lost or damaged one with the required 30-day
// safety window.
func (s *Store) LoadClientID(now time.Time) (ClientIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return ClientIdentity{}, err
	}
	init, err := s.ensureDurableLocked(now)
	if err != nil {
		return ClientIdentity{}, err
	}
	return s.loadClientIdentityLocked(now, init.createdClient)
}

func (s *Store) loadClientIdentityLocked(now time.Time, created bool) (ClientIdentity, error) {
	identity, valid, exists, err := s.readClientIDLocked()
	if err != nil {
		return ClientIdentity{}, err
	}
	if valid {
		identity.Created = created
		return identity, nil
	}
	if exists {
		replacement, err := s.replaceClientIDLocked(now)
		if err != nil {
			return ClientIdentity{}, err
		}
		replacement.Created = false
		replacement.Replaced = true
		return replacement, nil
	}
	fresh, err := s.createClientIDLocked(now)
	if err != nil {
		return ClientIdentity{}, err
	}
	fresh.Created = false
	fresh.Replaced = true
	return fresh, nil
}

func (s *Store) readClientIDLocked() (ClientIdentity, bool, bool, error) {
	path, err := resolvePath(s.root, "client-id")
	if err != nil {
		return ClientIdentity{}, false, false, err
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ClientIdentity{}, false, false, nil
	}
	if err != nil {
		// An unreadable client-id is lost too. The caller applies the loss
		// rule and attempts a replacement; if the replacement cannot be
		// written, the error comes from that write.
		return ClientIdentity{}, false, true, nil
	}
	identity, err := parseClientID(contents)
	if err != nil {
		return ClientIdentity{}, false, true, nil
	}
	return identity, true, true, nil
}

func parseClientID(contents []byte) (ClientIdentity, error) {
	lines := strings.Split(string(contents), "\n")
	if len(lines) < 3 || lines[0] != clientIDHeader {
		return ClientIdentity{}, errors.New("bad client-id header")
	}
	idText := lines[1]
	if len(idText) > 3 && idText[:3] == "id=" {
		idText = idText[3:]
	}
	if len(idText) != 64 {
		return ClientIdentity{}, errors.New("bad client-id length")
	}
	decoded, err := hex.DecodeString(idText)
	if err != nil {
		return ClientIdentity{}, err
	}
	var id ClientID
	copy(id[:], decoded)

	var created int64 = -1
	for _, line := range lines[2:] {
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.ContainsAny(value, " \t\r\n") {
			return ClientIdentity{}, fmt.Errorf("bad client-id line %q", line)
		}
		switch name {
		case "created":
			if created >= 0 {
				return ClientIdentity{}, errors.New("duplicate created field")
			}
			seconds, err := parseDecimal(value)
			if err != nil || !validUnixSeconds(seconds) {
				return ClientIdentity{}, errors.New("bad creation time")
			}
			created = seconds
		default:
			// Version-1 readers ignore fields they do not know.
		}
	}
	if created < 0 {
		return ClientIdentity{}, errors.New("client-id lacks created")
	}
	return ClientIdentity{ID: id, CreatedAt: time.Unix(created, 0)}, nil
}

func (s *Store) createClientIDLocked(now time.Time) (ClientIdentity, error) {
	var id ClientID
	if _, err := rand.Read(id[:]); err != nil {
		return ClientIdentity{}, fmt.Errorf("store: secure random client ID: %w", err)
	}
	nowSeconds, ok := unixSeconds(now)
	if !ok {
		return ClientIdentity{}, errors.New("store: client-id creation time is outside the supported Unix-second range")
	}
	createdAt := time.Unix(nowSeconds, 0)
	contents := []byte(clientIDHeader + "\n" + id.String() + "\ncreated=" + fmt.Sprintf("%d", createdAt.Unix()) + "\n")
	if err := s.writeNewFileLocked("client-id", contents); err != nil {
		// An existing file may have appeared between the read and the
		// create. Never replace a valid ID by racing it.
		if !errors.Is(err, fs.ErrExist) {
			return ClientIdentity{}, err
		}
		identity, valid, _, readErr := s.readClientIDLocked()
		if readErr != nil {
			return ClientIdentity{}, readErr
		}
		if !valid {
			return ClientIdentity{}, errors.New("store: client-id appeared but is not valid")
		}
		return identity, nil
	}
	return ClientIdentity{ID: id, CreatedAt: createdAt, Created: true}, nil
}

// replaceClientIDLocked replaces a lost or damaged client-id. The replacement
// is not append-only; the old bytes were not usable. A crash during this
// write is treated as another loss on the next start, which is safe.
func (s *Store) replaceClientIDLocked(now time.Time) (ClientIdentity, error) {
	var id ClientID
	if _, err := rand.Read(id[:]); err != nil {
		return ClientIdentity{}, err
	}
	nowSeconds, ok := unixSeconds(now)
	if !ok {
		return ClientIdentity{}, errors.New("store: client-id creation time is outside the supported Unix-second range")
	}
	createdAt := time.Unix(nowSeconds, 0)
	contents := []byte(clientIDHeader + "\n" + id.String() + "\ncreated=" + fmt.Sprintf("%d", createdAt.Unix()) + "\n")
	if err := s.writeFileDirectLocked("client-id", contents, false); err != nil {
		return ClientIdentity{}, err
	}
	return ClientIdentity{ID: id, CreatedAt: createdAt}, nil
}

func (s *Store) writeFileDirectLocked(relative string, data []byte, exclusive bool) error {
	path, err := s.safeWritePathLocked(relative)
	if err != nil {
		return err
	}
	flags := os.O_WRONLY | os.O_CREATE
	if exclusive {
		flags |= os.O_EXCL
	} else {
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

// ClampFirstSeen applies the clock-backwards rule: a first-seen time in the
// future relative to now counts as now. Setting the clock back therefore
// cannot shorten a wait; only moving it forward can make time pass.
func ClampFirstSeen(seen, now time.Time) time.Time {
	if seen.After(now) {
		return now
	}
	return seen
}

// ElapsedSince returns now-seen after applying ClampFirstSeen. It never
// returns a negative duration.
func ElapsedSince(seen, now time.Time) time.Duration {
	seen = ClampFirstSeen(seen, now)
	if !now.After(seen) {
		return 0
	}
	return now.Sub(seen)
}
