package store

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/dataset"
)

// AuditLedger returns the verified-holder ledger kept in the root state cache.
// A lost cache gives an empty ledger: every count starts from zero again, which
// can only delay an eviction.
func (s *State) AuditLedger() *audit.Ledger {
	var passes []audit.PassRecord
	tallies := make(map[[20]byte]audit.Tally)
	var own []netip.Prefix
	var seen time.Time
	for _, record := range s.Records() {
		switch record.Type {
		case "audit":
			if id, tally, err := parseAuditTally(record); err == nil {
				tallies[id] = tally
			}
		case "audit-pass":
			if pass, err := parseAuditPass(record); err == nil {
				passes = append(passes, pass)
			}
		case "audit-own":
			if group, err := parseAuditOwn(record); err == nil {
				own = append(own, group)
			}
		case "audit-clock":
			seen, _ = auditTime(record, "time")
		}
	}
	if seen.IsZero() {
		passes = nil // Their age is unknown if the clock was set back.
	}
	ledger := audit.NewLedger(passes, tallies)
	ledger.See(seen)
	for _, group := range own {
		ledger.LearnOwn(group.Addr())
	}
	return ledger
}

// ReadAuditLedger reads the verified-holder ledger of an existing data directory.
// It takes no lock and writes nothing, so it works while a client runs there; the
// state cache is replaced atomically. A missing cache is an empty ledger, which
// covers no dataset. A damaged or unreadable one is an error.
func ReadAuditLedger(path string) (*audit.Ledger, error) {
	s, err := open(path, false, false)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	state, err := s.LoadState()
	if err != nil {
		return nil, err
	}
	if state.Report.Err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadableLedger, state.Report.Err)
	}
	return state.AuditLedger(), nil
}

// ErrUnreadableLedger means a directory is Trumpet's but its audit records are
// damaged or cannot be read, so its verified holders are unknown.
var ErrUnreadableLedger = errors.New("the audit ledger cannot be read")

// SetAuditLedger replaces the audit records with the ledger's. The caller saves
// the state.
func (s *State) SetAuditLedger(ledger *audit.Ledger) error {
	kept := make(map[string]bool)
	for _, pass := range ledger.Passes() {
		group, ok := audit.Group(pass.Peer.Addr())
		if !ok {
			return fmt.Errorf("store: audit pass from %s, which is not public", pass.Peer)
		}
		key := dataset.FormatDatasetID(pass.DatasetID) + "/" + group.String()
		kept[key] = true
		if err := s.putKnown("audit-pass", key, []StateField{
			{Name: "peer", Value: pass.Peer.String()},
			{Name: "time", Value: formatUnix(pass.Time)},
			{Name: "renewed", Value: formatUnix(pass.Renewed)},
		}); err != nil {
			return err
		}
	}
	for id, tally := range ledger.Tallies() {
		key := dataset.FormatDatasetID(id)
		kept[key] = true
		if err := s.putKnown("audit", key, []StateField{
			{Name: "passed", Value: strconv.FormatUint(tally.Passed, 10)},
			{Name: "failed", Value: strconv.FormatUint(tally.Failed, 10)},
			{Name: "no-answer", Value: strconv.FormatUint(tally.NoAnswer, 10)},
			{Name: "priority", Value: formatUnix(tally.Priority)},
			{Name: "background", Value: formatUnix(tally.Background)},
		}); err != nil {
			return err
		}
	}
	for _, group := range ledger.Learned() {
		kept[group.String()] = true
		if err := s.putKnown("audit-own", group.String(), nil); err != nil {
			return err
		}
	}
	if seen := ledger.Seen(); !seen.IsZero() {
		kept[""] = true
		if err := s.putKnown("audit-clock", "", []StateField{{Name: "time", Value: formatUnix(seen)}}); err != nil {
			return err
		}
	}
	for _, record := range s.Records() {
		if slices.Contains([]string{"audit", "audit-pass", "audit-own", "audit-clock"}, record.Type) && !kept[record.Key] {
			s.RemoveRecord(record.Type, record.Key)
		}
	}
	return nil
}

// removeAuditsExcept removes the audit records of every dataset not in held.
func (s *State) removeAuditsExcept(held map[string]bool) {
	for _, record := range s.Records() {
		id, _, _ := strings.Cut(record.Key, "/")
		if (record.Type == "audit" || record.Type == "audit-pass") && !held[id] {
			s.RemoveRecord(record.Type, record.Key)
		}
	}
}

func parseAuditTally(record StateRecord) (id [20]byte, tally audit.Tally, err error) {
	if id, err = dataset.ParseDatasetID(record.Key); err != nil {
		return id, tally, err
	}
	for name, count := range map[string]*uint64{"passed": &tally.Passed, "failed": &tally.Failed, "no-answer": &tally.NoAnswer} {
		text, _ := fieldValue(record.Fields, name)
		if *count, err = strconvParseUint(text); err != nil {
			return id, tally, fmt.Errorf("invalid audit count %s=%q", name, text)
		}
	}
	for name, at := range map[string]*time.Time{"priority": &tally.Priority, "background": &tally.Background} {
		if *at, err = auditTime(record, name); err != nil {
			return id, tally, err
		}
	}
	return id, tally, nil
}

func parseAuditPass(record StateRecord) (pass audit.PassRecord, err error) {
	idText, groupText, _ := strings.Cut(record.Key, "/")
	if pass.DatasetID, err = dataset.ParseDatasetID(idText); err != nil {
		return pass, err
	}
	peerText, _ := fieldValue(record.Fields, "peer")
	if pass.Peer, err = netip.ParseAddrPort(peerText); err != nil {
		return pass, fmt.Errorf("invalid audit peer %q", peerText)
	}
	if group, ok := audit.Group(pass.Peer.Addr()); !ok || group.String() != groupText {
		return pass, fmt.Errorf("audit peer %q is not in the public network group %q", peerText, groupText)
	}
	if pass.Time, err = auditTime(record, "time"); err != nil {
		return pass, err
	}
	if pass.Time.IsZero() {
		return pass, errors.New("audit pass has no time")
	}
	pass.Renewed, err = auditTime(record, "renewed")
	return pass, err
}

func parseAuditOwn(record StateRecord) (netip.Prefix, error) {
	own, err := netip.ParsePrefix(record.Key)
	if err != nil {
		return own, err
	}
	if group, ok := audit.Group(own.Addr()); !ok || group != own {
		return own, fmt.Errorf("%q is not a public network group", record.Key)
	}
	return own, nil
}

// auditTime reads a time field. Zero is the zero time: never.
func auditTime(record StateRecord, name string) (time.Time, error) {
	text, _ := fieldValue(record.Fields, name)
	seconds, err := parseDecimal(text)
	switch {
	case err != nil || seconds > maxUnixSeconds:
		return time.Time{}, fmt.Errorf("invalid audit time %s=%q", name, text)
	case seconds == 0:
		return time.Time{}, nil
	}
	return timeFromUnix(seconds), nil
}
