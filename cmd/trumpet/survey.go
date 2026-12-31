package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/survey"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const surveyUsage = `usage: trumpet survey <feed address> [--format text|tsv] [--collection <name>]...
                      [--piece-check] [--data-dir <dir>] [--accept-class <class>]
                      [--all] [--lookups-per-second <n>] [--connections <n>]
                      [--checkpoint <path> | --resume <path>]

Report the availability of every dataset and split file of a feed, from one
crawl of its swarms. The report goes to stdout, and progress and warnings go to
stderr. A survey stores no dataset, announces nothing and uploads nothing. This
machine's IP address is visible to the peers it asks.

Each column is a different level of evidence, and none is a number of copies:
  PEERS     IP addresses the DHT returned
  FULL      peers that claimed every piece; a claim by the peer, not proof
  CHECKED   FULL peers that served one correct piece (--piece-check)
  VERIFIED  network groups that passed an audit by this machine in the last
            7 days, from the ledger in --data-dir
The _GRP columns count network groups, IPv4 /24 or IPv6 /32, instead of
addresses. A split file has the smallest number of the datasets with its parts.
A "?" is unknown and a "-" is not measured; neither is zero.

--format tsv writes tab-separated lines for programs.
--collection surveys only this collection; it may be repeated.
--piece-check downloads one piece, about 4 MiB, from every FULL peer of every
dataset. For a large feed that is a lot of data.
--data-dir reads the audit ledger of this data directory, or of an archive's
work directory. Nothing in it is changed.
--accept-class names the feed's class, and is needed when it is not open.
--all also surveys retired and deleted datasets, apart from the summaries.
--lookups-per-second (default 2) and --connections (default 32) limit the crawl.
--checkpoint records each finished dataset in a new file. --resume continues
such a file after an interruption; give the other flags again as they were.

Exit codes: 0 the crawl finished, whatever the numbers are, 1 it could not run
or finish, 2 wrong usage, 5 the feed could not be verified, 130 interrupted.
`

// openSurveyClient is replaceable by tests.
var openSurveyClient = func(dataDir string) (survey.Client, func(), error) {
	client, err := swarm.NewClient(swarm.Config{DataDir: dataDir, ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	return client, client.Close, nil
}

// surveyClock is replaceable by tests.
var surveyClock follow.Clock = follow.RealClock{}

func runSurvey(args []string, stdout, stderr io.Writer) int {
	const command = "trumpet survey"
	fail := func(code int, format string, args ...any) int {
		return keysOneLineError(stderr, command, code, format, args...)
	}
	opts := survey.Options{Clock: surveyClock, Stderr: stderr}
	var collections repeatedFlag
	flags := newKeysFlagSet(command, surveyUsage, stderr)
	format := flags.String("format", "text", "text or tsv")
	flags.Var(&collections, "collection", "survey only this collection; may be repeated")
	flags.BoolVar(&opts.PieceCheck, "piece-check", false, "download one piece from every full-claim peer")
	flags.StringVar(&opts.LedgerDir, "data-dir", "", "directory to read verified holders from")
	acceptClass := flags.String("accept-class", "", "feed class to accept besides open")
	flags.BoolVar(&opts.All, "all", false, "also survey retired and deleted datasets")
	flags.IntVar(&opts.LookupsPerSecond, "lookups-per-second", survey.DefaultLookupsPerSecond, "DHT lookups per second")
	flags.IntVar(&opts.Connections, "connections", survey.DefaultConnections, "peer connections at once")
	flags.StringVar(&opts.Checkpoint, "checkpoint", "", "new file to record finished datasets in")
	flags.StringVar(&opts.Resume, "resume", "", "checkpoint to continue")
	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 1 {
		flags.Usage()
		return fail(2, "one feed address is required")
	}
	if _, err := keys.ParseFeedAddress(positional[0]); err != nil {
		return fail(2, "the feed address is invalid; check for a typing error: %v", err)
	}
	if *format != "text" && *format != "tsv" {
		return fail(2, "--format is text or tsv, not %q", *format)
	}
	if opts.LookupsPerSecond < 1 || opts.Connections < 1 {
		return fail(2, "--lookups-per-second and --connections must be at least 1")
	}
	// An empty path is a mistake, such as an unset shell variable. It must not
	// quietly start another survey than the one asked for.
	empty := ""
	flags.Visit(func(f *flag.Flag) {
		if slices.Contains([]string{"checkpoint", "resume", "data-dir"}, f.Name) && f.Value.String() == "" {
			empty = f.Name
		}
	})
	if empty != "" {
		return fail(2, "--%s needs a path", empty)
	}
	if opts.Checkpoint != "" && opts.Resume != "" {
		return fail(2, "give --checkpoint or --resume, not both")
	}
	for _, name := range collections {
		if name == catalog.Collection {
			continue
		}
		if err := catalog.ValidateCollection(name); err != nil {
			return fail(2, "--collection %q: %v", name, err)
		}
	}
	opts.Collections = collections

	work, removeWork, err := temporaryFolder(os.TempDir(), "trumpet-survey-")
	if err != nil {
		return fail(1, "%v", err)
	}
	defer removeWork()
	opts.WorkDir = work
	ctx, stop := retrieveSignalContext()
	defer stop()
	client, closeClient, err := openSurveyClient(work)
	if err != nil {
		return fail(1, "start the swarm client: %v", err)
	}
	defer closeClient()

	fmt.Fprintln(stderr, "note: this machine's IP address is visible to the peers it asks")
	var report *survey.Report
	feed, err := survey.OpenFeed(ctx, client, positional[0], opts)
	switch {
	case err == nil:
		printFeed(stderr, positional[0], feed.Verification.Class, feed.Verification.Policy)
		if err := checkClass(feed.Root.Class, *acceptClass); err != nil {
			return fail(1, "%v", err)
		}
		report, err = survey.Crawl(ctx, client, feed, opts)
	case ctx.Err() == nil && feed.Root.Class != "":
		// A class this release does not implement can have an index it cannot
		// read. Name the class then.
		if err := checkClass(feed.Root.Class, feed.Root.Class); err != nil {
			return fail(1, "%v", err)
		}
	}
	switch {
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		return fail(130, "interrupted")
	case errors.Is(err, survey.ErrUnverifiedFeed):
		return fail(retrieveExitUnverified, "%s", printable(err.Error()))
	case err != nil:
		return fail(1, "%s", printable(err.Error()))
	}

	var out bytes.Buffer
	if *format == "tsv" {
		err = report.WriteTSV(&out)
	} else {
		fmt.Fprint(stderr, report.Legend())
		err = report.WriteText(&out)
	}
	if err == nil {
		_, err = stdout.Write(out.Bytes())
	}
	if err != nil {
		return fail(1, "write the report: %v", err)
	}
	return 0
}
