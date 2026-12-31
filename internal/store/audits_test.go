package store

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/dataset"
)

func TestAuditLedgerSurvivesARestart(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	if _, err := s.LoadDurable(now); err != nil {
		t.Fatal(err)
	}
	files := map[string]int64{"manifest": 10}
	held, err := dataset.ParseDatasetID(testDatasetID(files))
	if err != nil {
		t.Fatal(err)
	}
	writeDatasetFiles(t, s, held.String(), files)
	gone := [20]byte{9}

	ledger := audit.NewLedger(nil, nil)
	record := func(id [20]byte, peer string, outcome audit.Outcome) {
		ledger.Record(audit.Result{Outcome: outcome, Peer: peer, DatasetID: id, Time: now})
	}
	round, due := audit.NextRound([]audit.Held{{DatasetID: held}}, ledger, now)
	if !due {
		t.Fatal("no round is due")
	}
	ledger.Start(round, now)
	record(held, "45.33.1.1:6881", audit.Pass)
	record(held, "[2600:1::1]:6881", audit.Pass)
	record(held, "45.33.2.1:6881", audit.Fail)
	record(held, "45.33.3.1:6881", audit.NoAnswer)
	record(gone, "45.33.1.1:6881", audit.Pass)
	ledger.AddOwn(netip.MustParseAddr("45.33.8.1")) // read from the computer at each start
	ledger.LearnOwn(netip.MustParseAddr("45.33.9.1"))
	ledger.LearnOwn(netip.MustParseAddr("2600:9::1"))

	state := NewState()
	if err := state.SetAuditLedger(ledger); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveState(state); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(s.Root(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"audit " + held.String() + "\tpassed=2\tfailed=1\tno-answer=1\tpriority=1800000000\tbackground=0\n",
		"audit-pass " + held.String() + "/45.33.1.0/24\tpeer=45.33.1.1:6881\ttime=1800000000\trenewed=0\n",
		"audit-pass " + held.String() + "/2600:1::/32\tpeer=[2600:1::1]:6881\ttime=1800000000\trenewed=0\n",
		"audit-own 2600:9::/32\naudit-own 45.33.9.0/24\n",
		"audit-clock\ttime=1800000000\n",
	} {
		if !strings.Contains(string(contents), line) {
			t.Errorf("state lacks %q:\n%s", line, contents)
		}
	}

	// A start rescans. The audits of a dataset that is no longer here go.
	state, err = s.Rescan(now)
	if err != nil || state.Report.Status != StateOK {
		t.Fatalf("Rescan: %v, %+v", err, state.Report)
	}
	loaded := state.AuditLedger()
	if count, covered := loaded.VerifiedHolders(held, now); count.Int() != 2 || !covered {
		t.Errorf("after a restart: %d verified holders, covered %v", count.Int(), covered)
	}
	if got, want := loaded.Tallies()[held], ledger.Tallies()[held]; got != want {
		t.Errorf("tally = %+v, want %+v", got, want)
	}
	if count, covered := loaded.VerifiedHolders(gone, now); count.Int() != 0 || covered {
		t.Errorf("a dataset that is gone has %d verified holders, covered %v", count.Int(), covered)
	}

	if got := loaded.Seen(); !got.Equal(now) {
		t.Errorf("the latest clock reading = %v, want %v", got, now)
	}

	// A neighbour of an address that an audit showed to be this client's own does
	// not count after the restart either.
	loaded.Record(audit.Result{Outcome: audit.Pass, Peer: "45.33.9.2:1", DatasetID: held, Time: now})
	if count, _ := loaded.VerifiedHolders(held, now); count.Int() != 2 || len(loaded.Learned()) != 2 {
		t.Errorf("%d verified holders with a neighbour, own groups %v", count.Int(), loaded.Learned())
	}

	// A fail takes the pass out of the file too.
	loaded.Record(audit.Result{Outcome: audit.Fail, Peer: "45.33.1.7:1", DatasetID: held, Time: now})
	if err := state.SetAuditLedger(loaded); err != nil {
		t.Fatal(err)
	}
	if got := state.AuditLedger().Passes(); len(got) != 1 || got[0].Peer != netip.MustParseAddrPort("[2600:1::1]:6881") {
		t.Errorf("passes after a fail = %v", got)
	}

	// A pass without its dataset's tally is not evidence.
	lone, err := parseState([]byte(stateHeader + "\naudit-pass " + held.String() + "/45.33.1.0/24\tpeer=45.33.1.1:1\ttime=1800000000\trenewed=0\naudit-clock\ttime=1800000000\n"))
	if err != nil {
		t.Fatal(err)
	}
	if count, covered := lone.AuditLedger().VerifiedHolders(held, now); count.Int() != 0 || covered {
		t.Errorf("a pass alone gives %d verified holders, covered %v", count.Int(), covered)
	}

	// Without the clock reading, a pass has no known age. The tally stays.
	unclocked, err := parseState([]byte(stateHeader + "\naudit " + held.String() + "\tpassed=1\tfailed=0\tno-answer=0\tpriority=0\tbackground=0\n" +
		"audit-pass " + held.String() + "/45.33.1.0/24\tpeer=45.33.1.1:1\ttime=1800000000\trenewed=0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := unclocked.AuditLedger(); len(got.Passes()) != 0 || len(got.Tallies()) != 1 {
		t.Errorf("without a clock reading: passes %+v, tallies %+v", got.Passes(), got.Tallies())
	}

	// An empty ledger replaces every audit record.
	if err := state.SetAuditLedger(audit.NewLedger(nil, nil)); err != nil {
		t.Fatal(err)
	}
	for _, record := range state.Records() {
		if strings.HasPrefix(record.Type, "audit") {
			t.Errorf("record %s %s is left", record.Type, record.Key)
		}
	}

	// A lost state file gives zero, and says that nothing is known.
	if err := os.Remove(filepath.Join(s.Root(), "state")); err != nil {
		t.Fatal(err)
	}
	if state, err = s.Rescan(now); err != nil {
		t.Fatal(err)
	}
	if count, covered := state.AuditLedger().VerifiedHolders(held, now); count.Int() != 0 || covered {
		t.Errorf("a lost ledger gives %d verified holders, covered %v", count.Int(), covered)
	}
}

func TestBadAuditRecordsAreRefused(t *testing.T) {
	id := strings.Repeat("a", 40)
	good := []string{
		"audit " + id + "\tpassed=0\tfailed=0\tno-answer=0\tpriority=0\tbackground=0\tlater=x",
		"audit-pass " + id + "/45.33.1.0/24\tpeer=45.33.1.1:1\ttime=1\trenewed=0",
		"audit-own 45.33.1.0/24",
		"audit-clock\ttime=1",
		"leave-retry\ttime=1",
		"eviction-retry " + id + "\ttime=1",
		"eviction-credit feed\tstart=1\tbudget=1\tentries=0\tloss=0\tclock=1\tbehind=no",
		"eviction-replacement feed\tdataset=" + id,
		"eviction-replacement other\tdataset=" + id + "\ttries=2\tbytes=1000",
		"eviction-given-up " + id + "\ttime=1",
	}
	if _, err := parseState([]byte(stateHeader + "\n" + strings.Join(good, "\n") + "\n")); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"audit x\tpassed=0\tfailed=0\tno-answer=0\tpriority=0\tbackground=0",
		"audit " + id + "\tpassed=-1\tfailed=0\tno-answer=0\tpriority=0\tbackground=0",
		"audit " + id + "\tpassed=0\tfailed=0\tno-answer=0\tpriority=0",
		"audit-pass " + id + "\tpeer=45.33.1.1:1\ttime=1\trenewed=0",
		"audit-pass " + id + "/45.33.2.0/24\tpeer=45.33.1.1:1\ttime=1\trenewed=0",
		"audit-pass " + id + "/10.0.0.0/24\tpeer=10.0.0.1:1\ttime=1\trenewed=0",
		"audit-pass " + id + "/45.33.1.0/24\tpeer=45.33.1.1\ttime=1\trenewed=0",
		"audit-pass " + id + "/45.33.1.0/24\tpeer=45.33.1.1:1\ttime=0\trenewed=0",
		"audit-pass " + id + "/45.33.1.0/24\tpeer=45.33.1.1:1\ttime=1",
		"audit-pass " + id + "/45.33.1.0/24\tpeer=45.33.1.1:1\ttime=9223371974719179008\trenewed=0",
		"audit-own 45.33.1.1/24",
		"audit-own 45.33.0.0/16",
		"audit-own 10.0.0.0/24",
		"audit-own",
		"audit-clock",
		"audit-clock\ttime=-1",
		"leave-retry",
		"leave-retry\ttime=-1",
		"eviction-retry x\ttime=1",
		"eviction-retry " + id,
		"eviction-credit feed\tstart=1\tbudget=1\tloss=0\tclock=1\tbehind=no",
		"eviction-credit feed\tstart=1\tbudget=1\tentries=0\tclock=1\tbehind=no",
		"eviction-credit feed\tstart=1\tbudget=1\tentries=0\tloss=0\tbehind=no",
		"eviction-credit feed\tstart=1\tbudget=1\tentries=0\tloss=0\tclock=1",
		"eviction-credit feed\tstart=1\tbudget=1\tentries=0\tloss=0\tclock=1\tbehind=maybe",
		"eviction-credit feed\tstart=1\tbudget=-1\tentries=0\tloss=0\tclock=1\tbehind=no",
		"eviction-credit feed\tbudget=1\tentries=0\tloss=0\tclock=1\tbehind=no",
		"eviction-credit feed\tstart=0\tbudget=1\tentries=0\tloss=0\tclock=1\tbehind=no",
		"eviction-replacement feed",
		"eviction-replacement feed\tdataset=x",
		"eviction-replacement feed\tdataset=" + id + "\ttries=-1\tbytes=0",
		"eviction-replacement feed\tdataset=" + id + "\ttries=0\tbytes=x",
		"eviction-given-up x\ttime=1",
		"eviction-given-up " + id,
	} {
		if _, err := parseState([]byte(stateHeader + "\n" + line + "\n")); err == nil {
			t.Errorf("accepted %q", line)
		}
	}
}

func TestLeaveRetryIsKept(t *testing.T) {
	state := NewState()
	if got := state.LeaveRetry(); !got.IsZero() {
		t.Errorf("a new state has retry time %v", got)
	}
	want := time.Unix(1800000000, 0)
	if err := state.SetLeaveRetry(want); err != nil {
		t.Fatal(err)
	}
	contents, err := state.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	read := NewState()
	if err := read.UnmarshalText(contents); err != nil || !read.LeaveRetry().Equal(want) {
		t.Errorf("read back %v, %v, want %v", read.LeaveRetry(), err, want)
	}
}

func TestEvictionRecordsAreKept(t *testing.T) {
	id := strings.Repeat("a", 40)
	at := time.Unix(1800000000, 0)
	credit := EvictionCredit{Start: at, Budget: 1000, Entries: 3}
	state := NewState()
	if _, known := state.EvictionCredit("feed"); known || state.Replacement("feed") != "" || !state.EvictionRetry(id).IsZero() {
		t.Error("a new state has eviction records")
	}
	if err := errors.Join(state.SetEvictionCredit("feed", credit), state.SetReplacement("feed", id), state.SetReplacementTries("feed", 2, 1000),
		state.SetEvictionRetry(id, at), state.SetReplacementGivenUp(id, at)); err != nil {
		t.Fatal(err)
	}
	contents, err := state.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	read := NewState()
	if err := read.UnmarshalText(contents); err != nil {
		t.Fatal(err)
	}
	got, known := read.EvictionCredit("feed")
	if !known || got != credit || read.Replacement("feed") != id || !read.EvictionRetry(id).Equal(at) {
		t.Errorf("read back %+v, %q, %v", got, read.Replacement("feed"), read.EvictionRetry(id))
	}
	if tries, bytes := read.ReplacementTries("feed"); tries != 2 || bytes != 1000 || !read.ReplacementGivenUp(id).Equal(at) {
		t.Errorf("read back %d tries, %d bytes, given up %v", tries, bytes, read.ReplacementGivenUp(id))
	}
	if err := read.SetReplacement("feed", strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	if tries, bytes := read.ReplacementTries("feed"); tries != 0 || bytes != 0 {
		t.Errorf("another replacement starts with %d tries and %d bytes", tries, bytes)
	}
	if err := read.SetReplacement("feed", ""); err != nil || read.Replacement("feed") != "" {
		t.Errorf("the replacement is still recorded: %v", err)
	}
}
