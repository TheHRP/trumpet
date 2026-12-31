package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/holderestimate"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const followUsage = `usage: trumpet follow <feed address> --space <size> [--only <collection>]... [--skip <collection>]... [--accept-class <class>] [--accept-fork-history] [--data-dir <path>] [--port <port>]

Follow a feed: verify it, show its class and content policy, then keep its
index current and store and seed a share of its datasets until interrupted.
Every stored piece is checked again about every 30 days, and damage is repaired.
A dataset the feed's operator deletes is no longer seeded. It is erased at the
first complete feed check at least 30 days after this client first saw the
delete. When the budget is full, it takes a better-scoring new dataset by evicting
its worst one, after a final check that five others hold that.

To follow several feeds, give the command again for each, with the same data
directory. The "trumpet follow" that already runs there takes the feed over, and
the new command shows the feed's class and content policy, then ends. For a feed that is
followed already, it replaces the budget and the collections. After a restart,
give every command again.

--space is the budget for this feed: a whole number and a decimal unit, G or T,
such as 200G. 1G is 1,000,000,000 bytes. The smallest budget is 10G.
--only follows the named collection and no other; it may be repeated.
--skip declines the named collection; it may be repeated, and it wins over --only.
--accept-class accepts a feed class other than open, by its exact name. It does
not get past a class this release does not support.
--accept-fork-history follows a fork although its history differs from what this
client saw of the old feed, or cannot be compared with it. Give it at each start.
--data-dir is the data directory; the default is trumpet-data in your home folder.
--port chooses the BitTorrent and DHT port; the default is 42069. A client that
already runs keeps its port.

To move from a feed to its fork, stop follow and start it with the fork's address
and the same data directory. Datasets on disk that the fork lists are kept, checked
and seeded, and not downloaded again. The others stay on disk, unseeded.
`

// followFirstRetry is the first wait when the feed is not found in the DHT. It
// doubles up to the feed check interval.
const followFirstRetry = time.Minute

// implementedClasses lists the feed classes this release implements. No flag,
// file or environment variable adds to it.
var implementedClasses = []string{"open"}

// openFollowClient and followClock are replaceable by tests.
var (
	openFollowClient = func(dataDir string, port int) (swarm.Client, error) {
		return swarm.NewClient(swarm.Config{DataDir: dataDir, Port: port})
	}
	followClock follow.Clock = follow.RealClock{}
)

// sizeDivisor makes the budget units, the smallest budget and the dataset size
// cap smaller. Only the end-to-end test changes it, in its own build: see e2e.go.
var sizeDivisor int64 = 1

type followConfig struct {
	address     string
	budget      int64
	only        []string
	skip        []string
	acceptClass string
	// acceptForkHistory follows a fork whose check refuses it.
	acceptForkHistory bool
	dataDir           string
	port              int
}

func runFollow(args []string, stdout, stderr io.Writer) int {
	const command = "trumpet follow"
	cfg, code, ok := parseFollowArgs(command, args, stderr)
	if !ok {
		return code
	}
	fail := func(format string, args ...any) int {
		// Errors can quote names from a feed's index.
		return keysOneLineError(stderr, command, 1, "%s", printable(fmt.Sprintf(format, args...)))
	}

	ctx, stop := retrieveSignalContext()
	defer stop()
	// After the first interrupt, a second one ends the process at once.
	context.AfterFunc(ctx, stop)

	data, err := store.Open(cfg.dataDir)
	if errors.Is(err, store.ErrAlreadyInUse) {
		if data, code = handOffFollow(ctx, cfg, stdout, stderr); data == nil {
			return code
		}
		err = nil // that client has stopped, so this process takes over
	}
	if err != nil {
		return fail("%v", err)
	}
	defer data.Close()
	fmt.Fprintf(stdout, "data directory: %s\n", data.Root())
	durable, err := data.LoadDurable(followClock.Now())
	if err != nil {
		return fail("read the data directory: %v", err)
	}
	for _, warning := range durable.Warnings {
		fmt.Fprintf(stderr, "%s: warning: %s\n", command, warning)
	}

	client, err := openFollowClient(data.Root(), cfg.port)
	if err != nil {
		return fail("start the swarm client: %v", err)
	}
	defer client.Close()
	followerClient, ok := client.(swarm.FollowerClient)
	if !ok {
		return fail("the swarm client cannot follow a feed")
	}

	session := &followSession{
		data: data, client: client, clientID: place.ClientID(durable.ClientID.ID), stdout: stdout, stderr: stderr,
		feeds: make(map[string]*followedFeed), ended: make(chan error, 1),
		// Started before the feed is found: that can take long, and a local drop
		// must not wait.
		disk: follow.NewDisk(follow.DiskOptions{
			Client: followerClient, Store: data, Clock: followClock,
			OnEvent: func(event follow.Event) { printFollowEvent(event, stdout, stderr) },
		}),
	}
	work, cancel := context.WithCancel(ctx)
	defer session.disk.Start(work)()
	defer session.running.Wait()
	defer cancel()

	first, err := session.add(cfg)
	if err != nil {
		return fail("%v", err)
	}
	session.running.Go(func() { session.takeRequests(work) })
	err = session.begin(ctx, first, nil)
	if err == nil {
		err = saveFollowChoices(data, cfg, stderr)
	}
	switch {
	case ctx.Err() != nil:
	case err == nil:
		fmt.Fprintf(stdout, "following the feed with a budget of %d bytes; interrupt to stop\n", cfg.budget)
		session.run(work, first)
	case session.remove(first, err):
		fmt.Fprintf(stderr, "%s: %s; the other feeds are still followed\n", command, printable(err.Error()))
	}

	select {
	case <-ctx.Done():
	case err := <-session.ended:
		if ctx.Err() == nil {
			return fail("%v", err)
		}
	}
	if !session.followed.Load() {
		fmt.Fprintf(stderr, "%s: interrupted\n", command)
		return 130
	}
	fmt.Fprintln(stdout, "stopped")
	return 0
}

// parseFollowArgs checks every argument without touching the disk or network.
func parseFollowArgs(command string, args []string, stderr io.Writer) (followConfig, int, bool) {
	refuse := func(format string, args ...any) (followConfig, int, bool) {
		return followConfig{}, keysOneLineError(stderr, command, 2, format, args...), false
	}
	var only, skip repeatedFlag
	flags := newKeysFlagSet(command, followUsage, stderr)
	space := flags.String("space", "", "budget for this feed")
	flags.Var(&only, "only", "collection to follow; may be repeated")
	flags.Var(&skip, "skip", "collection to decline; may be repeated")
	acceptClass := flags.String("accept-class", "", "feed class to accept besides open")
	acceptForkHistory := flags.Bool("accept-fork-history", false, "follow a fork whose history differs from the held log")
	dataDir := flags.String("data-dir", defaultDataDir(), "data directory")
	port := flags.Int("port", swarm.DefaultPort, "BitTorrent and DHT port")
	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return followConfig{}, code, false
	}

	if len(positional) == 0 {
		flags.Usage()
		return refuse("a feed address is required")
	}
	if len(positional) > 1 {
		return refuse("unexpected argument %q", positional[1])
	}
	address, err := keys.ParseFeedAddress(positional[0])
	if err != nil {
		return refuse("the feed address is invalid; check for a typing error: %v", err)
	}
	budget, err := parseSpace(*space)
	if err != nil {
		return refuse("%v; the smallest budget is 10G (%d bytes)", err, place.MinimumBudget)
	}
	if err := checkFilters(only, skip); err != nil {
		return refuse("%v", err)
	}
	if *dataDir == "" {
		return refuse("no data directory: give one with --data-dir")
	}
	if *port < 1 || *port > math.MaxUint16 {
		return refuse("--port %d is not between 1 and 65535", *port)
	}
	return followConfig{
		address:           address.String(),
		budget:            budget,
		only:              only,
		skip:              skip,
		acceptClass:       *acceptClass,
		acceptForkHistory: *acceptForkHistory,
		dataDir:           *dataDir,
		port:              *port,
	}, 0, true
}

func checkFilters(only, skip []string) error {
	for _, name := range slices.Concat(only, skip) {
		// The reserved name is a valid filter: catalogs are ordinary candidates.
		if name == catalog.Collection {
			continue
		}
		if err := catalog.ValidateCollection(name); err != nil {
			return fmt.Errorf("--only or --skip %q: %w", name, err)
		}
	}
	return nil
}

// defaultDataDir returns "" when there is no home folder.
func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "trumpet-data")
}

// parseSpace reads a budget: a whole number and a decimal unit.
func parseSpace(text string) (int64, error) {
	if text == "" {
		return 0, errors.New("--space is required")
	}
	digits := strings.TrimRight(text, "GTB")
	var unit int64
	switch text[len(digits):] {
	case "G", "GB":
		unit = 1_000_000_000
	case "T", "TB":
		unit = 1_000_000_000_000
	}
	unit /= sizeDivisor
	count, err := strconv.ParseUint(digits, 10, 63)
	if err != nil || unit == 0 {
		return 0, fmt.Errorf("--space %q is not a whole number with the unit G or T, such as 200G", text)
	}
	if int64(count) > math.MaxInt64/unit {
		return 0, fmt.Errorf("--space %q is too large", text)
	}
	budget := int64(count) * unit
	if budget < place.MinimumBudget/sizeDivisor {
		return 0, fmt.Errorf("--space %q is too small", text)
	}
	return budget, nil
}

// startFeed returns the held index, or checks the feed until there is one. Only
// a DHT that cannot be reached or lacks part of the feed is waited for; any
// other failure is returned. A class this release does not implement is named
// even when no index verifies, because such a class can have an index layout
// this release refuses. onWait, when not nil, gets the cause of each wait.
func startFeed(ctx context.Context, follower *follow.Follower, data *store.Store, stderr io.Writer, onWait func(error)) (index.DirectoryVerification, error) {
	// The address fixes the class and the policy, so an index held from an
	// earlier run is enough to show them. The feed loop looks for a newer one.
	if held, ok := follower.LoadHeld(ctx); ok {
		return held, nil
	}
	for wait := followFirstRetry; ; wait = min(2*wait, follow.DefaultCheckInterval) {
		result, err := follower.CheckOnce(ctx)
		if ctx.Err() != nil {
			return index.DirectoryVerification{}, ctx.Err()
		}
		// As in the feed loop, a data directory that has gone is final.
		if err := data.CheckPresent(); err != nil {
			return index.DirectoryVerification{}, err
		}
		if held, ok := follower.CurrentIndex(); ok {
			if err != nil {
				fmt.Fprintf(stderr, "trumpet follow: the first check did not finish; using the index already held: %s\n", printable(err.Error()))
			}
			return held, nil
		}
		if class := result.Root.Class; class != "" && !slices.Contains(implementedClasses, class) {
			return index.DirectoryVerification{}, checkClass(class, "")
		}
		if err == nil {
			err = follow.ErrNoVerifiedIndex
		}
		cause := waitCause(err)
		if cause == nil {
			return index.DirectoryVerification{}, fmt.Errorf("the feed could not be verified, so it is not followed: %w", err)
		}
		fmt.Fprintf(stderr, "trumpet follow: waiting for the feed; next try in %s: %v\n", wait, cause)
		if onWait != nil {
			onWait(cause)
		}
		select {
		case <-ctx.Done():
			return index.DirectoryVerification{}, ctx.Err()
		case <-followClock.After(wait):
		}
	}
}

// waitCause returns the reason a failed check is worth waiting for: the DHT
// could not be reached, or does not hold the feed's root item, key statements
// or a usable record yet. An archive puts them in that order. It returns nil when err
// holds any other failure, so a local problem is never hidden behind a wait.
func waitCause(err error) error {
	parts := []error{err}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts = joined.Unwrap()
		if parts[0] == feed.ErrDHTUnavailable {
			// One lookup failure followed by its transport error.
			return feed.ErrDHTUnavailable
		}
	}
	var cause error
	for _, part := range parts {
		if _, ok := part.(interface{ Unwrap() []error }); ok {
			reason := waitCause(part)
			if reason == nil {
				return nil
			}
			cause = reason
			continue
		}
		switch {
		case errors.Is(part, feed.ErrFeedNotFound):
			cause = feed.ErrFeedNotFound
		case errors.Is(part, feed.ErrDHTUnavailable):
			cause = feed.ErrDHTUnavailable
		case errors.Is(part, follow.ErrNoRecord):
			cause = follow.ErrNoRecord
		case errors.Is(part, feed.ErrFeedKeyFrozen):
			cause = feed.ErrFeedKeyFrozen
		case errors.Is(part, feed.ErrNoFeedKeyNamed):
			// A check adds this whenever it has no key history, so it says
			// nothing beside a failed lookup.
			if cause == nil {
				cause = feed.ErrNoFeedKeyNamed
			}
		default:
			return nil
		}
	}
	return cause
}

// printFeed shows the feed address, class and content policy. The index
// verification has already checked the policy against the root statement.
func printFeed(stdout io.Writer, address, class string, contentPolicy []byte) {
	fmt.Fprintf(stdout, "feed: %s\nclass: %s\n", address, class)
	policy := string(contentPolicy)
	shown := printable(policy)
	note := ""
	if shown != policy {
		note = `, with control characters shown as \uNNNN`
	}
	fmt.Fprintf(stdout, "content policy (%d bytes%s):\n%s", len(policy), note, shown)
	if !strings.HasSuffix(shown, "\n") {
		fmt.Fprintln(stdout)
	}
	fmt.Fprintln(stdout, "end of content policy")
}

// checkClass is the class gate. acceptClass never gets past a class that is
// not in implementedClasses.
func checkClass(class, acceptClass string) error {
	switch {
	case !slices.Contains(implementedClasses, class):
		return fmt.Errorf("this feed's class is %q, which this release does not support", class)
	case class != "open" && acceptClass != class:
		return fmt.Errorf("this feed's class is %q, not \"open\"; to accept it, add --accept-class %s", class, class)
	}
	return nil
}

// saveFollowChoices records the feed's budget and collection filters in its
// state cache. They are a record only: the next run takes them from its own
// arguments.
func saveFollowChoices(data *store.Store, cfg followConfig, stderr io.Writer) error {
	state, err := data.LoadFeedState(cfg.address)
	if err != nil {
		return fmt.Errorf("read the feed's state file: %w", err)
	}
	if status := state.Report.Status; status == store.StateCorrupt || status == store.StateUnreadable {
		fmt.Fprintf(stderr, "trumpet follow: warning: the feed's state file was %s and is replaced: %v\n", status, state.Report.Err)
	}
	err = state.SetFollowChoices(cfg.budget, cfg.only, cfg.skip)
	if err == nil {
		err = data.SaveFeedState(cfg.address, state)
	}
	if err != nil {
		return fmt.Errorf("record the budget and collection choices: %w", err)
	}
	return nil
}

func printFollowEvent(event follow.Event, stdout, stderr io.Writer) {
	reason := printable(event.Reason)
	switch event.Kind {
	case follow.EventIndexAdopted:
		fmt.Fprintf(stdout, "index adopted: %x, sequence %d\n", event.InfoHash, event.Sequence)
	case follow.EventIndexRepaired:
		fmt.Fprintf(stdout, "index repaired: %x: %s\n", event.InfoHash, reason)
	case follow.EventCandidateRejected:
		fmt.Fprintf(stderr, "trumpet follow: index rejected: %x: %s\n", event.InfoHash, reason)
	case follow.EventFreezeApplied:
		printFreeze(event.Freeze, stdout)
	case follow.EventDatasetStarted:
		fmt.Fprintf(stdout, "dataset started: %s (%s, %d bytes)\n", event.DatasetID, printable(event.Name), event.Bytes)
	case follow.EventDatasetCompleted:
		fmt.Fprintf(stdout, "dataset completed: %s (%s, %d bytes)\n", event.DatasetID, printable(event.Name), event.Bytes)
	case follow.EventDatasetStalled:
		fmt.Fprintf(stdout, "dataset stalled: %s; trying again after the next check: %s\n", event.DatasetID, reason)
	case follow.EventDatasetChecked:
		fmt.Fprintf(stdout, "dataset checked: %s (%s, %d bytes): every piece is good\n", event.DatasetID, printable(event.Name), event.Bytes)
	case follow.EventDatasetDamaged:
		fmt.Fprintf(stderr, "trumpet follow: warning: dataset damaged: %s (%s, %d bytes): %s\n", event.DatasetID, printable(event.Name), event.Bytes, reason)
	case follow.EventDatasetRepaired:
		fmt.Fprintf(stdout, "dataset repaired: %s (%s, %d bytes)\n", event.DatasetID, printable(event.Name), event.Bytes)
	case follow.EventIndexChecked:
		fmt.Fprintf(stdout, "index checked: %x: every piece is good\n", event.InfoHash)
	case follow.EventDatasetQuarantined:
		fmt.Fprintf(stdout, "dataset stopped: %s (%s): %s; seeding stopped; it stays on disk and is erased at the first complete feed check after %s\n",
			event.DatasetID, printable(event.Name), reason, event.Until.UTC().Format("2006-01-02 15:04 UTC"))
	case follow.EventDatasetRestored:
		fmt.Fprintf(stdout, "dataset restored: %s (%s): its delete or void no longer applies; checking its files, then seeding resumes\n", event.DatasetID, printable(event.Name))
	case follow.EventDatasetErased:
		if event.Reason == "" {
			fmt.Fprintf(stdout, "dataset dropped: %s; %d bytes freed\n", event.DatasetID, event.Bytes)
		} else {
			fmt.Fprintf(stdout, "dataset erased: %s (%s): %s; %d bytes freed\n", event.DatasetID, printable(event.Name), reason, event.Bytes)
		}
	case follow.EventRescueJoined:
		fmt.Fprintf(stdout, "rescue: dataset %s seen with %.2g holders; joining\n", event.DatasetID, event.Holders)
	case follow.EventEviction:
		fmt.Fprintf(stdout, "eviction: %s\n", reason)
	case follow.EventEvictionWaits:
		fmt.Fprintf(stdout, "eviction waits: %s\n", reason)
	case follow.EventHoldSummary:
		// Written at once: the feed loop reports events at the same time.
		line := fmt.Sprintf("datasets held: %d; using %d of %d bytes; datasets waiting for space: %d; with a holder estimate: %d, below %d holders: %d; rescues not this client's turn yet: %d, without room: %d",
			event.Hold.Held, event.Hold.Used, event.Hold.Budget, event.Hold.Waiting,
			event.Hold.Estimated, holderestimate.Floor, event.Hold.BelowFloor,
			event.Hold.RescuesLater, event.Hold.RescuesNoRoom)
		if event.Hold.WorstHeld != "" {
			count := "unknown"
			if event.Hold.Audited {
				count = strconv.Itoa(event.Hold.VerifiedHolders)
			}
			line += fmt.Sprintf("; verified holders of the worst-scoring dataset held, %s: %s", event.Hold.WorstHeld, count)
		}
		fmt.Fprintln(stdout, line)
	case follow.EventHoldProblem:
		if event.DatasetID != "" {
			reason = "dataset " + event.DatasetID + ": " + reason
		}
		fmt.Fprintf(stderr, "trumpet follow: warning: %s\n", reason)
	default:
		fmt.Fprintf(stderr, "trumpet follow: %s; trying again at the next check: %s\n", event.Kind, reason)
	}
}

// printFreeze prints what a freeze changed in one write, because the hold step
// prints at the same time.
func printFreeze(report follow.FreezeReport, stdout io.Writer) {
	var b strings.Builder
	for _, freeze := range report.Keys {
		role := "feed key"
		if freeze.Operator {
			role = "operator key"
		}
		fmt.Fprintf(&b, "FREEZE: the trustees froze %s %s: nothing it signed after entry %s counts (statement %s)\n",
			role, keys.EncodePublicKey(freeze.Key), freeze.After, freeze.StatementID)
	}
	if report.CutoffMissing {
		fmt.Fprintln(&b, "FREEZE: the index held here does not have that entry, so entries that this client had before the freeze keep their effect for now, newer ones wait, and no quarantine that rests on the key ends")
	}
	fmt.Fprintf(&b, "FREEZE: entries now ignored: %d; datasets with another status: %d; a freeze erases nothing\n", report.Ignored, len(report.Changed))
	status := func(status index.DatasetStatus) string {
		if status == "" {
			return "not listed"
		}
		return string(status)
	}
	for _, change := range report.Changed[:min(len(report.Changed), maxForkEntries)] {
		fmt.Fprintf(&b, "FREEZE: dataset %s (%s): %s, was %s\n", change.DatasetID, printable(change.Name), status(change.After), status(change.Before))
	}
	if more := len(report.Changed) - maxForkEntries; more > 0 {
		fmt.Fprintf(&b, "FREEZE: and %d more\n", more)
	}
	fmt.Fprint(stdout, b.String())
}

// printable escapes characters that could move the cursor, recolour or reorder
// a terminal's text, so a feed cannot hide part of its policy. Line breaks and
// tabs stay, and text without such characters is returned unchanged.
func printable(text string) string {
	var b strings.Builder
	for i, r := range text {
		lineBreak := r == '\n' || strings.HasPrefix(text[i:], "\r\n")
		if !lineBreak && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
