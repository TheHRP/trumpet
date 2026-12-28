package audit_test

import (
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/place"
)

// TOOT-114 models one open-feed dataset held by several clients. It is a
// discrete-event model, not a simulation of the network. Every client is in
// its own public network group, so another serving client is one possible
// verified holder. Audits answer only for a client that is serving.
//
// The current-rule model deliberately keeps a passing audit in the ledger
// after the audited client stops serving: that is the rule in ARCHITECTURE.md,
// where a pass remains fresh for seven days. The proposed-rule model adds the
// missing final step: stop serving first, then count only audits made after
// that stop.
const modelDay = 24 * time.Hour

type fleetScenario struct {
	name       string
	budget     int64
	victimSize int64
	epoch      time.Time
	auditedAt  time.Time
	now        time.Time
}

func modelScenarios() []fleetScenario {
	base := time.Unix(1_800_000_000, 0)
	return []fleetScenario{
		{
			name:       "ordinary 10 GB batch at a 200 GB budget",
			budget:     200_000_000_000,
			victimSize: 10_000_000_000,
			epoch:      base,
			auditedAt:  base.Add(1 * modelDay),
			now:        base.Add(7 * modelDay), // credit = 10 GB, audit age = 6 days
		},
		{
			name:       "large 10 GB batch at a 100 GB budget",
			budget:     100_000_000_000,
			victimSize: 10_000_000_000,
			epoch:      base,
			auditedAt:  base.Add(8 * modelDay),
			now:        base.Add(14 * modelDay), // credit = 10 GB, audit age = 6 days
		},
	}
}

type modelClient struct {
	holds               bool
	serving             bool
	replacementVerified bool
	audits              map[int]time.Time // successful audit of another client
	evictions           []place.EvictionRecord
}

type openFeedModel struct {
	scenario fleetScenario
	clients  []modelClient
}

func newOpenFeedModel(n int, scenario fleetScenario) *openFeedModel {
	m := &openFeedModel{
		scenario: scenario,
		clients:  make([]modelClient, n),
	}
	for i := range m.clients {
		m.clients[i].holds = true
		m.clients[i].serving = true
		m.clients[i].audits = make(map[int]time.Time)
		// The priority audit schedule aims for six groups. With only five
		// other holders it audits all five; with more it has six fresh ones.
		for k := 1; k <= 6 && k < n; k++ {
			m.clients[i].audits[(i+k)%n] = scenario.auditedAt
		}
	}
	return m
}

func (m *openFeedModel) freshAudits(i int) int {
	n := 0
	for peer, at := range m.clients[i].audits {
		if peer == i {
			continue
		}
		age := m.scenario.now.Sub(at)
		if age >= 0 && age < 7*modelDay {
			n++
		}
	}
	return n
}

func (m *openFeedModel) holders() int {
	n := 0
	for _, c := range m.clients {
		if c.holds {
			n++
		}
	}
	return n
}

func (m *openFeedModel) servingHolders() int {
	n := 0
	for _, c := range m.clients {
		if c.holds && c.serving {
			n++
		}
	}
	return n
}

func (m *openFeedModel) decision(i int) place.EvictionDecision {
	c := &m.clients[i]
	params := place.DefaultEvictionParams()
	credit, creditOK := place.EvictionCreditFrom(c.evictions, 0, m.scenario.epoch, m.scenario.budget, m.scenario.now, params)
	var id place.DatasetID
	id[0] = 0xD
	return place.MayEvict(place.EvictionInput{
		Candidate: place.EvictionCandidate{
			ID:    id,
			Size:  m.scenario.victimSize,
			Score: 1,
		},
		SpaceNeeded:         true,
		CandidateIsWorst:    true,
		ReplacementVerified: c.replacementVerified,
		VerifiedHolders:     audit.NewVerifiedHolderCountForTest(m.freshAudits(i)),
		Evictions:           c.evictions,
		Credit:              credit,
		HasCredit:           creditOK,
		Budget:              m.scenario.budget,
		Now:                 m.scenario.now,
		Params:              params,
	})
}

func (m *openFeedModel) evictCurrent(i int) {
	m.clients[i].holds = false
	m.clients[i].serving = false
	m.clients[i].evictions = append(m.clients[i].evictions, place.EvictionRecord{
		Time:  m.scenario.now,
		Bytes: m.scenario.victimSize,
	})
}

func TestOpenFeedCurrentRulesCanLoseEveryCopy(t *testing.T) {
	for _, scenario := range modelScenarios() {
		for _, holders := range []int{6, 7, 12, 30} {
			for _, order := range []string{"simultaneous", "sequential within the audit window"} {
				t.Run(scenario.name+"/"+order, func(t *testing.T) {
					m := newOpenFeedModel(holders, scenario)

					// Replacement-first is a real gate: the same clients cannot
					// evict while their replacements are still unverified.
					for i := range m.clients {
						got := m.decision(i)
						if got.Reason != place.ReasonReplacementNotVerified {
							t.Fatalf("client %d before replacement: reason = %q, want %q",
								i, got.Reason, place.ReasonReplacementNotVerified)
						}
					}

					// A new batch now makes the old dataset unwanted. Every client
					// downloads and verifies its own replacement, then uses its
					// own fresh-looking ledger and allowance.
					for i := range m.clients {
						m.clients[i].replacementVerified = true
					}

					switch order {
					case "simultaneous":
						allow := make([]bool, len(m.clients))
						for i := range m.clients {
							got := m.decision(i)
							if !got.Allow {
								t.Fatalf("client %d with replacement: %+v, want allow", i, got)
							}
							allow[i] = true
						}
						for i := range m.clients {
							if allow[i] {
								m.evictCurrent(i)
							}
						}
					case "sequential within the audit window":
						for i := range m.clients {
							// The ledger still counts peers that evicted earlier:
							// the current rule has no post-stop check.
							got := m.decision(i)
							if !got.Allow {
								t.Fatalf("client %d after earlier evictions: %+v, want allow", i, got)
							}
							m.evictCurrent(i)
						}
					}

					if got := m.holders(); got != 0 {
						t.Fatalf("holders left = %d, want 0", got)
					}
					t.Logf("TOOT-114 current rules: holders=%d, order=%s, copies left=%d",
						holders, order, m.holders())
				})
			}
		}
	}
}

func TestOpenFeedCurrentRuleBoundaries(t *testing.T) {
	scenario := modelScenarios()[0]

	t.Run("audit expires at exactly seven days", func(t *testing.T) {
		m := newOpenFeedModel(6, scenario)
		m.scenario.now = scenario.auditedAt.Add(7 * modelDay)
		for i := range m.clients {
			m.clients[i].replacementVerified = true
		}
		got := m.decision(0)
		if got.Reason != place.ReasonTooFewVerifiedHolders {
			t.Fatalf("decision at seven-day boundary = %+v, want too few verified holders", got)
		}
	})

	t.Run("allowance is per client, not per dataset", func(t *testing.T) {
		m := newOpenFeedModel(6, scenario)
		for i := range m.clients {
			m.clients[i].replacementVerified = true
		}
		m.clients[0].evictions = []place.EvictionRecord{{
			Time:  scenario.now.Add(-time.Hour),
			Bytes: scenario.victimSize,
		}}
		if got := m.decision(0); got.Reason != place.ReasonWeeklyLimitReached {
			t.Fatalf("client with a full weekly allowance = %+v, want weekly limit", got)
		}
		for i := 1; i < len(m.clients); i++ {
			if got := m.decision(i); !got.Allow {
				t.Fatalf("other client %d = %+v, want allow; one client's allowance must not block another", i, got)
			}
		}
	})
}

// stopAndRecheckModel is the proposed rule. It deliberately assumes every
// serving peer answers every post-stop audit, which makes eviction as easy as
// the rule permits. If even this model cannot get below five copies, extra
// audit failures cannot make the result worse.
type stopAndRecheckModel struct {
	holds   []bool
	serving []bool
}

func newStopAndRecheckModel(n int) *stopAndRecheckModel {
	m := &stopAndRecheckModel{
		holds:   make([]bool, n),
		serving: make([]bool, n),
	}
	for i := range m.holds {
		m.holds[i] = true
		m.serving[i] = true
	}
	return m
}

func (m *stopAndRecheckModel) holders() int {
	n := 0
	for _, held := range m.holds {
		if held {
			n++
		}
	}
	return n
}

// stopAndCheck models one client's final check. It stops serving before the
// audit, so other clients cannot count it while it is stopped. A passing
// client erases; a failing one resumes serving.
func (m *stopAndRecheckModel) stopAndCheck(i int) bool {
	if !m.holds[i] || !m.serving[i] {
		return false
	}
	m.serving[i] = false
	servingOthers := 0
	for j := range m.holds {
		if j != i && m.holds[j] && m.serving[j] {
			servingOthers++
		}
	}
	if servingOthers >= 5 {
		m.holds[i] = false
		return true
	}
	m.serving[i] = true
	return false
}

func (m *stopAndRecheckModel) stopTogether(indices []int) {
	for _, i := range indices {
		if m.holds[i] {
			m.serving[i] = false
		}
	}
	// Every audit in this round sees the same serving set. Decide all of
	// them before anyone resumes, otherwise this would accidentally model
	// a sequence of separate attempts.
	passes := make(map[int]bool, len(indices))
	for _, i := range indices {
		if !m.holds[i] {
			continue
		}
		servingOthers := 0
		for j := range m.holds {
			if j != i && m.holds[j] && m.serving[j] {
				servingOthers++
			}
		}
		passes[i] = servingOthers >= 5
	}
	for _, i := range indices {
		if !m.holds[i] {
			continue
		}
		if passes[i] {
			m.holds[i] = false
		} else {
			m.serving[i] = true
		}
	}
}

func TestOpenFeedStopAndRecheckLeavesFiveCopies(t *testing.T) {
	for _, holders := range []int{6, 7, 12, 30} {
		t.Run("sequential", func(t *testing.T) {
			m := newStopAndRecheckModel(holders)
			for i := range m.holds {
				m.stopAndCheck(i)
			}
			if got := m.holders(); got != 5 {
				t.Fatalf("holders left = %d, want 5", got)
			}
			t.Logf("TOOT-114 stop-and-recheck: holders=%d, sequential attempts, copies left=%d", holders, m.holders())
		})

		t.Run("largest group that can pass together", func(t *testing.T) {
			m := newStopAndRecheckModel(holders)
			// Five clients stay serving; every other client stops and audits
			// those five, so the whole stopped group passes and erases.
			stop := make([]int, holders-5)
			for i := range stop {
				stop[i] = i
			}
			m.stopTogether(stop)
			if got := m.holders(); got != 5 {
				t.Fatalf("holders left = %d, want 5", got)
			}
			t.Logf("TOOT-114 stop-and-recheck: holders=%d, simultaneous stoppers=%d, copies left=%d",
				holders, len(stop), m.holders())
		})

		t.Run("all stop together", func(t *testing.T) {
			m := newStopAndRecheckModel(holders)
			stop := make([]int, holders)
			for i := range stop {
				stop[i] = i
			}
			m.stopTogether(stop)
			if got := m.holders(); got != holders {
				t.Fatalf("holders left = %d, want all %d to resume", got, holders)
			}
		})
	}
}

// Seed-and-leave uses the archive's own ledger. The archive is client 0;
// clients 1..5 are volunteers.
func newSeedLeaveModel(scenario fleetScenario) *openFeedModel {
	m := newOpenFeedModel(6, scenario)
	// The archive audits all five volunteers for its report.
	for i := 1; i < 6; i++ {
		m.clients[0].audits[i] = scenario.auditedAt
	}
	// Each volunteer also has a fresh audit of the archive and the other
	// four volunteers: five other holders in total.
	for i := 1; i < 6; i++ {
		m.clients[i].audits[0] = scenario.auditedAt
		for j := 1; j < 6; j++ {
			if i != j {
				m.clients[i].audits[j] = scenario.auditedAt
			}
		}
		m.clients[i].replacementVerified = true
	}
	return m
}

func (m *openFeedModel) archiveSeesFive() bool {
	return m.freshAudits(0) >= 5
}

func (m *openFeedModel) archiveLeaves() {
	m.clients[0].holds = false
	m.clients[0].serving = false
}

func TestSeedAndLeaveCurrentRulesCanLoseEveryCopy(t *testing.T) {
	scenario := modelScenarios()[0]

	t.Run("archive leaves first", func(t *testing.T) {
		m := newSeedLeaveModel(scenario)
		if !m.archiveSeesFive() {
			t.Fatal("archive does not see its five volunteers")
		}
		m.archiveLeaves()
		for i := 1; i < 6; i++ {
			// Each volunteer still counts the now-offline archive and four
			// other volunteers; all five audits can be six days old.
			if got := m.decision(i); !got.Allow {
				t.Fatalf("volunteer %d after archive leaves: %+v, want allow", i, got)
			}
			m.evictCurrent(i)
		}
		if got := m.servingHolders(); got != 0 {
			t.Fatalf("serving copies left = %d, want 0", got)
		}
		t.Logf("TOOT-114 seed-and-leave current rules: archive leaves first, serving copies left=%d", m.servingHolders())
	})

	t.Run("volunteers evict before the report", func(t *testing.T) {
		m := newSeedLeaveModel(scenario)
		for i := 1; i < 6; i++ {
			if got := m.decision(i); !got.Allow {
				t.Fatalf("volunteer %d: %+v, want allow", i, got)
			}
			m.evictCurrent(i)
		}
		if got := m.servingHolders(); got != 1 {
			t.Fatalf("serving copies before archive leaves = %d, want 1", got)
		}
		// The archive's own six-day-old audits still show five verified
		// holders, so the current report says it is safe to leave.
		if !m.archiveSeesFive() {
			t.Fatal("stale archive ledger no longer shows five")
		}
		m.archiveLeaves()
		if got := m.servingHolders(); got != 0 {
			t.Fatalf("serving copies left = %d, want 0", got)
		}
		t.Logf("TOOT-114 seed-and-leave current rules: stale report after volunteer evictions, serving copies left=%d", m.servingHolders())
	})
}

// archiveStopAndCheck is the seed-and-leave form of the proposed rule. The
// archive stops serving first, then counts only volunteers that answer a
// new audit. On failure it resumes seeding.
func archiveStopAndCheck(m *stopAndRecheckModel) bool {
	m.serving[0] = false
	servingVolunteers := 0
	for i := 1; i < len(m.holds); i++ {
		if m.holds[i] && m.serving[i] {
			servingVolunteers++
		}
	}
	if servingVolunteers >= 5 {
		m.holds[0] = false
		return true
	}
	m.serving[0] = true
	return false
}

func TestSeedAndLeaveStopAndRecheckLeavesFiveCopies(t *testing.T) {
	t.Run("archive leaves first", func(t *testing.T) {
		m := newStopAndRecheckModel(6)
		if !archiveStopAndCheck(m) {
			t.Fatal("archive could not leave with five serving volunteers")
		}
		for i := 1; i < 6; i++ {
			m.stopAndCheck(i)
		}
		if got := m.holders(); got != 5 {
			t.Fatalf("copies left = %d, want 5", got)
		}
	})

	t.Run("one volunteer evicts before the archive checks", func(t *testing.T) {
		m := newStopAndRecheckModel(6)
		if !m.stopAndCheck(1) {
			t.Fatal("first volunteer should see the archive and four others")
		}
		for i := 2; i < 6; i++ {
			m.stopAndCheck(i)
		}
		if m.holders() != 5 {
			t.Fatalf("copies before archive check = %d, want 5", m.holders())
		}
		if archiveStopAndCheck(m) {
			t.Fatal("archive left with only four serving volunteers")
		}
		if got := m.holders(); got != 5 {
			t.Fatalf("copies left = %d, want 5", got)
		}
		if !m.serving[0] {
			t.Fatal("archive did not resume seeding after its failed check")
		}
	})

	t.Run("archive and volunteers stop together", func(t *testing.T) {
		m := newStopAndRecheckModel(6)
		stop := []int{0, 1, 2, 3, 4, 5}
		m.stopTogether(stop)
		if got := m.holders(); got != 6 {
			t.Fatalf("copies left = %d, want all 6 to resume", got)
		}
	})
}

func TestSeedAndLeaveNeedsBothRuleChanges(t *testing.T) {
	scenario := modelScenarios()[0]

	t.Run("fixed report but old volunteer eviction", func(t *testing.T) {
		m := newSeedLeaveModel(scenario)
		fixed := newStopAndRecheckModel(6)
		if !archiveStopAndCheck(fixed) {
			t.Fatal("archive could not leave after its post-stop check")
		}
		m.archiveLeaves()
		for i := 1; i < 6; i++ {
			if got := m.decision(i); !got.Allow {
				t.Fatalf("volunteer %d with old rule: %+v, want allow", i, got)
			}
			m.evictCurrent(i)
		}
		if got := m.servingHolders(); got != 0 {
			t.Fatalf("serving copies left = %d, want 0", got)
		}
	})

	t.Run("fixed eviction but old archive report", func(t *testing.T) {
		fixed := newStopAndRecheckModel(6)
		// One volunteer may evict while the archive is still serving:
		// it sees the archive and four other volunteers.
		if !fixed.stopAndCheck(1) {
			t.Fatal("first volunteer should pass its post-stop check")
		}
		for i := 2; i < 6; i++ {
			fixed.stopAndCheck(i)
		}
		if fixed.holders() != 5 {
			t.Fatalf("copies before report = %d, want 5", fixed.holders())
		}

		// The archive still has fresh pre-eviction audits of all five
		// volunteers, so its old report says it may leave even though only
		// four of them remain.
		m := newSeedLeaveModel(scenario)
		m.clients[1].holds = false
		m.clients[1].serving = false
		if !m.archiveSeesFive() {
			t.Fatal("stale archive ledger no longer shows five")
		}
		m.archiveLeaves()
		if got := m.servingHolders(); got != 4 {
			t.Fatalf("serving copies left = %d, want 4", got)
		}
		t.Logf("TOOT-114 mixed rules: fixed eviction, old seed report, serving copies left=%d", m.servingHolders())
	})
}
