package publish

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/auditround"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// DefaultLeaveThreshold is the seed-and-leave threshold: the verified
	// holders every dataset needs before the archive can leave.
	DefaultLeaveThreshold = 5
	// WorkStateFile is the work directory's state cache. It holds the
	// verified-holder ledger.
	WorkStateFile = "state"

	// leaveLookInterval is how often the running process looks for a due round.
	leaveLookInterval = time.Minute
	// leaveReportInterval is the time between two full reports. A dataset below
	// the threshold gets a round as often.
	leaveReportInterval = audit.PriorityInterval
	// A failed leaving attempt is repeated after a random wait between these.
	minLeaveRetry = 24 * time.Hour
	maxLeaveRetry = 7 * 24 * time.Hour

	verifiedHolderMeaning = "A verified holder is another network group whose copy this machine audited in the last 7 days. " +
		"The number is not a count of all copies, and it is not enough to leave: " +
		"the running trumpet publish must first check the holders again while it does not serve the datasets."
)

// leaveDataset is one listed dataset that the archive must leave with enough
// verified holders.
type leaveDataset struct {
	id        [20]byte
	text      string
	name, dir string
}

func (d leaveDataset) String() string { return d.text + " " + d.name }

// seedAndLeave audits the other holders of the datasets the archive seeds, and
// runs the final stop-and-check. Only the goroutine that runs Online.Wait uses it.
type seedAndLeave struct {
	threshold int
	listed    []leaveDataset
	client    swarm.FollowerClient
	state     *store.State
	ledger    *audit.Ledger

	// running is set while the one goroutine that runs an audit round is
	// running. That goroutine alone uses runner.
	running      bool
	runner       auditround.Runner
	rounds       chan leaveRound
	ownAddresses func() ([]netip.Addr, error)
	noAddresses  bool

	// attempt is the leaving attempt in progress, or nil. It is not saved: a
	// restart serves everything and needs a new stop-and-check.
	attempt  *leaveAttempt
	reported time.Time
}

// leaveAttempt is one leaving attempt.
type leaveAttempt struct {
	// ledger holds only audits that started after the archive stopped serving
	// their dataset.
	ledger *audit.Ledger
	// stopped holds the datasets that are not served.
	stopped map[string]bool
	// safe is set while the archive has been told that it can go.
	safe bool
}

// leaveRound is the end of one audit round. attempt is the leaving attempt it
// was a post-stop check for, or nil.
type leaveRound struct {
	dataset leaveDataset
	attempt *leaveAttempt
	results []audit.Result
	err     error
}

// tickerClock gives an audit round the timers of a Clock.
type tickerClock struct{ Clock }

func (c tickerClock) After(d time.Duration) <-chan time.Time { return c.NewTicker(d).C() }

// listedDatasets returns the listed datasets. A retired dataset is still seeded,
// but volunteers may let it go, so the archive does not wait for it.
func listedDatasets(state index.LogState, work *WorkDir) ([]leaveDataset, error) {
	var listed []leaveDataset
	for _, dataset := range state.Datasets {
		if dataset.Status != index.StatusListed {
			continue
		}
		id, err := parseDatasetID(dataset.DatasetID)
		if err != nil {
			return nil, err
		}
		listed = append(listed, leaveDataset{
			id: id, text: dataset.DatasetID, name: dataset.Name,
			dir: filepath.Join(work.DatasetsDir(), dataset.DatasetID),
		})
	}
	return listed, nil
}

// loadWorkState reads the work directory's state cache. A file that is missing or
// damaged gives an empty state: every count starts again from zero.
func loadWorkState(work *WorkDir, stderr io.Writer) *store.State {
	state, err := readWorkState(work)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet publish: read the audit records: %v; every count starts again from zero\n", err)
	}
	return state
}

// readWorkState is loadWorkState with the reason why a damaged file could not be
// read. The state is never nil.
func readWorkState(work *WorkDir) (*store.State, error) {
	state := store.NewState()
	path, err := work.Resolve(WorkStateFile)
	if err != nil {
		return state, err
	}
	contents, err := readFileIfRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err == nil {
		err = state.UnmarshalText(contents)
	}
	return state, err
}

// ReadAuditLedger is store.ReadAuditLedger for an archive's work directory.
func ReadAuditLedger(workDir string) (*audit.Ledger, error) {
	work, err := OpenWorkDir(workDir, false)
	if err != nil {
		return nil, err
	}
	state, err := readWorkState(work)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", store.ErrUnreadableLedger, err)
	}
	return state.AuditLedger(), nil
}

func (o *Online) openLeave() error {
	client, ok := o.client.(swarm.FollowerClient)
	if !ok {
		return errors.New("publish: this swarm client cannot audit other holders")
	}
	listed, err := listedDatasets(o.verified.Log.State(), o.work)
	if err != nil {
		return err
	}
	l := &seedAndLeave{
		threshold: cmp.Or(o.options.LeaveThreshold, DefaultLeaveThreshold),
		listed:    listed, client: client,
		state:        loadWorkState(o.work, o.stderr),
		runner:       auditround.Runner{Client: client, Clock: tickerClock{o.clock}},
		rounds:       make(chan leaveRound, 1),
		ownAddresses: o.options.ownAddresses,
	}
	if l.ownAddresses == nil {
		l.ownAddresses = auditround.LocalAddresses
	}
	l.ledger = l.state.AuditLedger()
	o.leave = l
	return nil
}

// leaveStep starts what is due: an audit round, a leaving attempt or its next
// check. It does nothing while a round is running.
func (o *Online) leaveStep(ctx context.Context) {
	l := o.leave
	if l.running || ctx.Err() != nil {
		return
	}
	now := o.clock.Now()
	if !o.updateLedger(now) {
		if l.attempt != nil {
			o.failAttempt(ctx, "this computer's addresses are unknown")
		}
		return
	}
	held := o.sortListed()
	counts := l.ledger.AllVerifiedHolders(now)
	if (l.attempt == nil || !l.attempt.safe) && (l.reported.IsZero() || now.Before(l.reported) || now.Sub(l.reported) >= leaveReportInterval) {
		l.reported = now
		o.printReport(held, counts)
	}
	if l.attempt == nil && l.mayLeave(held, counts, now) {
		l.attempt = &leaveAttempt{ledger: l.ledger.Fresh(), stopped: make(map[string]bool)}
		fmt.Fprintf(o.stdout, "leaving attempt: checking %d datasets again, each while this archive does not serve it; keep trumpet publish running\n", len(held.seeded))
	}
	if l.attempt != nil {
		o.checkNext(ctx, held, now)
		return
	}
	round, dataset, due := l.nextRound(held.seeded, now)
	if !due {
		return
	}
	l.ledger.Start(round, now)
	o.saveLedger()
	o.startRound(ctx, round, dataset, nil)
}

// updateLedger tells the ledger the time and this computer's own addresses. It
// reports false when they are unknown: a peer in one of those network groups
// could then count as another holder.
func (o *Online) updateLedger(now time.Time) bool {
	l := o.leave
	changed := l.ledger.See(now)
	own, err := l.ownAddresses()
	for _, address := range own {
		changed = l.ledger.AddOwn(address) || changed
		if l.attempt != nil {
			l.attempt.ledger.AddOwn(address)
		}
	}
	if changed {
		o.saveLedger()
	}
	if err != nil && !l.noAddresses {
		fmt.Fprintf(o.stderr, "trumpet publish: no audits while this computer's addresses are unknown: %v\n", err)
	}
	l.noAddresses = err != nil
	return err == nil
}

func (o *Online) saveLedger() {
	l := o.leave
	err := l.state.SetAuditLedger(l.ledger)
	if err == nil {
		var contents []byte
		if contents, err = l.state.MarshalText(); err == nil {
			err = committedWriteError(o.stderr, atomicWriteFile(o.work, WorkStateFile, contents, 0o644))
		}
	}
	if err != nil {
		fmt.Fprintf(o.stderr, "trumpet publish: save the audit records: %v\n", err)
	}
}

// heldDatasets says what the archive does with each listed dataset.
type heldDatasets struct {
	seeded []leaveDataset
	// missing are not in the work directory, so the archive cannot be the one
	// that keeps them. failed are there but are not seeded.
	missing, failed []leaveDataset
}

func (o *Online) sortListed() (held heldDatasets) {
	for _, dataset := range o.leave.listed {
		if o.seededIDs[dataset.text] {
			held.seeded = append(held.seeded, dataset)
		} else if _, err := os.Lstat(dataset.dir); errors.Is(err, fs.ErrNotExist) {
			held.missing = append(held.missing, dataset)
		} else {
			held.failed = append(held.failed, dataset)
		}
	}
	return held
}

// mayLeave is the precheck of a leaving attempt. The ordinary count only decides
// whether to try.
func (l *seedAndLeave) mayLeave(held heldDatasets, counts map[[20]byte]audit.VerifiedHolderCount, now time.Time) bool {
	// A wait longer than the longest comes from a clock that was set back.
	wait := l.state.LeaveRetry().Sub(now)
	return len(held.seeded) > 0 && len(held.failed) == 0 && (wait <= 0 || wait > maxLeaveRetry) &&
		!slices.ContainsFunc(held.seeded, func(d leaveDataset) bool { return counts[d.id].Int() < l.threshold })
}

// countsWithoutOld counts only the passes that need no renewal yet.
func countsWithoutOld(ledger *audit.Ledger, now time.Time) map[[20]byte]audit.VerifiedHolderCount {
	return ledger.Clone().AllVerifiedHolders(now.Add(audit.Validity - audit.RefreshAge))
}

// nextRound returns the ordinary round to run now. A dataset that is below the
// threshold, or soon will be, comes first, the longest waiting one of them.
// The others get the low rate of the ordinary schedule.
func (l *seedAndLeave) nextRound(seeded []leaveDataset, now time.Time) (audit.Round, leaveDataset, bool) {
	counts, tallies := countsWithoutOld(l.ledger, now), l.ledger.Tallies()
	byID := make(map[[20]byte]leaveDataset, len(seeded))
	var below, others []audit.Held
	var oldest time.Time
	for _, dataset := range seeded {
		byID[dataset.id] = dataset
		if counts[dataset.id].Int() >= l.threshold {
			others = append(others, audit.Held{DatasetID: dataset.id})
			continue
		}
		last := tallies[dataset.id].Priority
		if last.After(now) {
			last = time.Time{} // the clock was set back
		}
		if below == nil || last.Before(oldest) {
			below, oldest = []audit.Held{{DatasetID: dataset.id}}, last
		}
	}
	round, due := audit.NextRound(below, l.ledger, now)
	if !due {
		round, due = audit.NextRound(others, l.ledger, now)
	}
	return round, byID[round.DatasetID], due
}

// startRound runs a round beside the re-puts. It ends on rounds.
func (o *Online) startRound(ctx context.Context, round audit.Round, dataset leaveDataset, attempt *leaveAttempt) {
	l := o.leave
	l.running = true
	go func() {
		result := leaveRound{dataset: dataset, attempt: attempt}
		var local *auditround.Copy
		if local, result.err = auditround.OpenCopy(l.client, dataset.id, dataset.dir); result.err == nil {
			defer local.Close()
			result.err = l.runner.Run(ctx, &round, local, func(r audit.Result) { result.results = append(result.results, r) })
		}
		l.rounds <- result
	}()
}

// finishRound takes the results of a round.
func (o *Online) finishRound(ctx context.Context, round leaveRound) {
	l := o.leave
	l.running = false
	before := l.ledger.AllVerifiedHolders(o.clock.Now())[round.dataset.id]
	recordAudits(l.ledger, round.results)
	o.saveLedger()
	if errors.Is(round.err, swarm.ErrPieceMismatch) {
		// Its files are verified again at the next pass over the datasets.
		o.notSeeded(round.dataset)
	}
	if ctx.Err() != nil {
		return
	}
	if round.err != nil {
		fmt.Fprintf(o.stderr, "trumpet publish: dataset %s was not audited: %v\n", round.dataset.text, round.err)
	}
	now := o.clock.Now()
	if a := l.attempt; a != nil && a == round.attempt {
		// Only this round counts, also when it renews an earlier check.
		a.ledger.Forget(round.dataset.id)
		recordAudits(a.ledger, round.results)
		if count := a.ledger.AllVerifiedHolders(now)[round.dataset.id].Int(); count < l.threshold {
			o.failAttempt(ctx, fmt.Sprintf("dataset %s had %d of %d verified holders while this archive did not serve it", round.dataset, count, l.threshold))
		}
	} else if counts := l.ledger.AllVerifiedHolders(now); round.attempt == nil && counts[round.dataset.id] != before {
		printCount(o.stdout, round.dataset, counts, l.threshold)
		printSummary(o.stdout, o.sortListed().seeded, counts, l.threshold)
	}
	o.leaveStep(ctx)
}

func recordAudits(ledger *audit.Ledger, results []audit.Result) {
	for _, result := range results {
		if errors.Is(result.Err, swarm.ErrOwnAddress) {
			if peer, err := netip.ParseAddrPort(result.Peer); err == nil {
				ledger.LearnOwn(peer.Addr())
			}
			continue
		}
		ledger.Record(result)
	}
}

// checkNext goes on with the leaving attempt: it stops serving the next dataset
// and audits its other holders again, or tells the archive that it can go. A
// dataset whose passes get old is checked again, still stopped.
//
// ponytail: one dataset at a time. An attempt that needs more than six days for
// one pass over the datasets only renews and never ends; run rounds side by side
// if an archive gets that large.
func (o *Online) checkNext(ctx context.Context, held heldDatasets, now time.Time) {
	l, a := o.leave, o.leave.attempt
	if len(held.failed) > 0 {
		o.failAttempt(ctx, fmt.Sprintf("dataset %s is in the work directory but is not seeded", held.failed[0]))
		return
	}
	if len(held.seeded) == 0 {
		o.failAttempt(ctx, "no listed dataset is seeded")
		return
	}
	counts, lasting := a.ledger.AllVerifiedHolders(now), countsWithoutOld(a.ledger, now)
	var next *leaveDataset
	for i, dataset := range held.seeded {
		if a.safe && counts[dataset.id].Int() < l.threshold {
			a.safe = false
			fmt.Fprintln(o.stdout, "the last check is out of date: keep trumpet publish running while it checks again")
		}
		if lasting[dataset.id].Int() < l.threshold && (next == nil || a.stopped[dataset.text] && !a.stopped[next.text]) {
			next = &held.seeded[i]
		}
	}
	if next == nil {
		if !a.safe {
			a.safe = true
			fmt.Fprintf(o.stdout, "every dataset has %d verified holders from the post-stop check; the archive can stop seeding\n", l.threshold)
			printMissing(o.stdout, held.missing)
		}
		return
	}
	a.stopped[next.text] = true
	if err := l.client.StopSeeding(next.id); err != nil {
		o.failAttempt(ctx, fmt.Sprintf("stop serving dataset %s: %v", next, err))
		return
	}
	// A new ledger, so that the round asks for everything again.
	round, due := audit.NextRound([]audit.Held{{DatasetID: next.id}}, a.ledger.Fresh(), now)
	if !due {
		return // the clock is not set
	}
	// The holders known from earlier audits are asked first. They only nominate:
	// the check counts their new answers.
	known := slices.DeleteFunc(l.ledger.Passes(), func(pass audit.PassRecord) bool { return pass.DatasetID != next.id })
	slices.SortStableFunc(known, func(a, b audit.PassRecord) int { return b.Time.Compare(a.Time) })
	for _, pass := range known {
		round.Refresh = append(round.Refresh, pass.Peer)
	}
	o.startRound(ctx, round, *next, a)
}

// failAttempt ends the leaving attempt, serves every dataset again and sets the
// time of the next one.
func (o *Online) failAttempt(ctx context.Context, reason string) {
	l, a := o.leave, o.leave.attempt
	l.attempt = nil
	for _, dataset := range l.listed {
		if !a.stopped[dataset.text] {
			continue
		}
		if err := o.serveAgain(ctx, dataset); err != nil && ctx.Err() == nil {
			fmt.Fprintf(o.stderr, "trumpet publish: serve dataset %s again: %v; will verify it and retry\n", dataset.text, err)
			o.notSeeded(dataset)
		}
	}
	retry := o.clock.Now().Add(minLeaveRetry + rand.N(maxLeaveRetry-minLeaveRetry))
	if err := l.state.SetLeaveRetry(retry); err != nil {
		fmt.Fprintf(o.stderr, "trumpet publish: record the next leaving attempt: %v\n", err)
	}
	o.saveLedger()
	fmt.Fprintf(o.stdout, "leaving attempt failed: %s; every dataset is served again, so keep trumpet publish running; next attempt after %s\n",
		reason, retry.UTC().Format("2006-01-02 15:04 UTC"))
}

// serveAgain seeds a stopped dataset without reading every piece, as long as its
// files are the ones that were verified.
func (o *Online) serveAgain(ctx context.Context, dataset leaveDataset) error {
	if !o.unchanged(dataset) {
		return errors.New("its files have changed")
	}
	torrent, found, err := o.leave.client.Metadata(dataset.id)
	if err != nil {
		return err
	}
	if !found {
		return swarm.ErrTorrentNotFound
	}
	_, err = o.leave.client.ResumeSeeding(ctx, torrent.Metadata, dataset.dir)
	return err
}

func (o *Online) unchanged(dataset leaveDataset) bool {
	fingerprint, err := datasetFingerprint(dataset.dir)
	return err == nil && o.seededIDs[dataset.text] && fingerprint == o.seededFingerprints[dataset.text]
}

// notSeeded stops a dataset until the next pass over the datasets verifies it.
func (o *Online) notSeeded(dataset leaveDataset) {
	if err := o.leave.client.StopSeeding(dataset.id); err != nil && !errors.Is(err, swarm.ErrTorrentNotFound) {
		fmt.Fprintf(o.stderr, "trumpet publish: stop seeding dataset %s: %v\n", dataset.text, err)
	}
	o.seededIDs[dataset.text] = false
	delete(o.seededFingerprints, dataset.text)
}

// stopped reports whether the leaving attempt has stopped a dataset. A pass over
// the datasets must not serve it again.
func (o *Online) stopped(datasetID string) bool {
	return o.leave != nil && o.leave.attempt != nil && o.leave.attempt.stopped[datasetID]
}

// checkStopped ends the leaving attempt when the files of a stopped dataset have
// changed, so that the pass over the datasets that follows can verify them.
func (o *Online) checkStopped(ctx context.Context) {
	for _, dataset := range o.leave.listed {
		if o.stopped(dataset.text) && !o.unchanged(dataset) {
			o.failAttempt(ctx, fmt.Sprintf("the files of dataset %s have changed", dataset))
			return
		}
	}
}

func (o *Online) printReport(held heldDatasets, counts map[[20]byte]audit.VerifiedHolderCount) {
	l := o.leave
	for _, dataset := range held.seeded {
		if counts[dataset.id].Int() < l.threshold {
			printCount(o.stdout, dataset, counts, l.threshold)
		}
	}
	printSummary(o.stdout, held.seeded, counts, l.threshold)
	if a := l.attempt; a != nil {
		passed := 0
		for _, count := range a.ledger.AllVerifiedHolders(o.clock.Now()) {
			if count.Int() >= l.threshold {
				passed++
			}
		}
		fmt.Fprintf(o.stdout, "leaving attempt: %d of %d datasets have passed the post-stop check so far\n", passed, len(held.seeded))
	}
	printMissing(o.stdout, held.missing)
	if len(held.failed) > 0 {
		fmt.Fprintf(o.stdout, "%d listed datasets are in the work directory but are not seeded; there is no leaving attempt until they are\n", len(held.failed))
	}
	fmt.Fprintln(o.stdout, verifiedHolderMeaning)
}

func printCount(w io.Writer, dataset leaveDataset, counts map[[20]byte]audit.VerifiedHolderCount, threshold int) {
	count, covered := counts[dataset.id]
	note := ""
	if !covered {
		note = " (not audited yet)"
	}
	fmt.Fprintf(w, "dataset %s: %d of %d verified holders%s\n", dataset, count.Int(), threshold, note)
}

func printSummary(w io.Writer, datasets []leaveDataset, counts map[[20]byte]audit.VerifiedHolderCount, threshold int) {
	enough := 0
	for _, dataset := range datasets {
		if counts[dataset.id].Int() >= threshold {
			enough++
		}
	}
	fmt.Fprintf(w, "%d of %d datasets have %d verified holders\n", enough, len(datasets), threshold)
}

func printMissing(w io.Writer, missing []leaveDataset) {
	if len(missing) > 0 {
		fmt.Fprintf(w, "%d listed datasets are not in the work directory, so this archive neither seeds nor checks them\n", len(missing))
	}
}

// PrintLeaveStatus prints the ordinary verified-holder count of every listed
// dataset in the work directory. It takes no lock, writes nothing and opens no
// network connection, so it works while another process is seeding.
func PrintLeaveStatus(workDir string, now func() time.Time, stdout, stderr io.Writer) error {
	work, err := OpenWorkDir(workDir, false)
	if err != nil {
		return err
	}
	_, _, verified, err := readVerifiedIndex(context.Background(), work, now)
	if err != nil {
		return err
	}
	listed, err := listedDatasets(verified.Log.State(), work)
	if err != nil {
		return err
	}
	ledger := loadWorkState(work, stderr).AuditLedger()
	own, err := auditround.LocalAddresses()
	if err != nil {
		return fmt.Errorf("publish: this computer's addresses are unknown, so nothing can be counted: %w", err)
	}
	for _, address := range own {
		ledger.AddOwn(address)
	}
	counts := ledger.AllVerifiedHolders(now())
	var here, missing []leaveDataset
	for _, dataset := range listed {
		if _, err := os.Lstat(dataset.dir); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, dataset)
			continue
		}
		here = append(here, dataset)
		printCount(stdout, dataset, counts, DefaultLeaveThreshold)
	}
	printSummary(stdout, here, counts, DefaultLeaveThreshold)
	printMissing(stdout, missing)
	fmt.Fprintln(stdout, verifiedHolderMeaning)
	return nil
}
