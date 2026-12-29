package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/retrieve"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const retrieveUsage = `usage: trumpet retrieve [--port <port>] [--list] [--overwrite] [--collection <name>] [--accept-class <class>] <feed address> <path regex> <dest folder>
       trumpet retrieve [--port <port>] [--list] [--overwrite] <dataset ID> <path regex> <dest folder>

Fetch matching files under their original names. With a feed address, search
the whole feed through its catalogs, take the latest version of each path,
join split files, and write <dest folder>/<collection>/<original path>. With
a dataset ID, the 40-character lower-case hexadecimal BitTorrent v1 info
hash, search that dataset only and write <dest folder>/<original path>.

The path regex uses Go's RE2 syntax. It is matched against
<collection>/<original path> for a feed, and against the original path for a
dataset. It is unanchored unless you anchor it with ^ or $, so 'pdf$' matches
every path ending in pdf. For example:

  trumpet retrieve <feed address> 'xyz\.pdf$' ./out

--list prints the matching paths and sizes without downloading the data. For
a feed it also prints each file's collection and dataset ID, or one ID per
part, separated by commas.
--overwrite replaces an existing destination file. Without it, an existing
file stops the retrieve.
--collection searches one collection of the feed.
--accept-class names the feed's class, and is needed when it is not open.
--port chooses the BitTorrent and DHT port; 0 uses the default.

Exit codes: 0 every match was retrieved and verified, 1 another failure,
2 wrong usage, 3 no match, 4 only part of the result could be retrieved or
searched, 5 the feed could not be verified, 130 interrupted.
`

// These are distinct from usage errors (2) and other failures (1), so a
// script can tell an empty or partial result from a broken retrieve.
const (
	retrieveExitNoMatch    = 3
	retrieveExitPartial    = 4
	retrieveExitUnverified = 5
)

// openRetrieveClient is replaceable by tests. It returns the client and a
// close function; the caller also removes the temporary work directory.
var openRetrieveClient = func(dataDir string, port int) (swarm.FollowerClient, func(), error) {
	client, err := swarm.NewClient(swarm.Config{DataDir: dataDir, Port: port})
	if err != nil {
		return nil, nil, err
	}
	return client, func() { client.Close() }, nil
}

// retrieveSignalContext gives retrieve a cancellable context so an interrupt
// runs the same deferred cleanup as a normal return.
var retrieveSignalContext = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func runRetrieve(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("trumpet retrieve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, retrieveUsage) }
	port := flags.Int("port", 0, "BitTorrent and DHT port (0 uses the default)")
	list := flags.Bool("list", false, "print matching paths and sizes without downloading data")
	overwrite := flags.Bool("overwrite", false, "replace existing destination files")
	collection := flags.String("collection", "", "search only this collection of the feed")
	acceptClass := flags.String("accept-class", "", "accept a feed of this class when it is not open")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 3 {
		flags.Usage()
		return 2
	}

	target, patternText, dest := flags.Arg(0), flags.Arg(1), flags.Arg(2)
	kind := keys.ClassifyAddress(target)
	var id dataset.DatasetID
	switch kind {
	case keys.AddressKindFeedAddress:
	case keys.AddressKindNeither:
		fmt.Fprintln(stderr, "trumpet retrieve: the first argument must be a feed address or a dataset ID (40 lower-case hexadecimal characters)")
		flags.Usage()
		return 2
	default:
		if *collection != "" || *acceptClass != "" {
			fmt.Fprintln(stderr, "trumpet retrieve: --collection and --accept-class need a feed address")
			return 2
		}
		var err error
		id, err = dataset.ParseDatasetID(target)
		if err != nil {
			fmt.Fprintf(stderr, "trumpet retrieve: invalid dataset ID: %v\n", err)
			return 2
		}
	}
	pattern, err := regexp.Compile(patternText)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet retrieve: invalid path regex: %v\n", err)
		return 2
	}

	fmt.Fprintln(stderr, "note: this machine's IP address is visible to the holders it downloads from")

	work, removeWork, err := temporaryFolder(dest, ".trumpet-retrieve-")
	if err != nil {
		fmt.Fprintf(stderr, "trumpet retrieve: %v\n", err)
		return 1
	}
	defer removeWork()

	ctx, stop := retrieveSignalContext()
	defer stop()

	client, closeClient, err := openRetrieveClient(work, *port)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet retrieve: start swarm client: %v\n", err)
		return 1
	}
	defer closeClient()

	options := retrieve.Options{
		Pattern:   pattern,
		List:      *list,
		Overwrite: *overwrite,
		WorkDir:   work,
		Stderr:    stderr,
	}
	if kind == keys.AddressKindFeedAddress {
		result, err := retrieve.RetrieveFeed(ctx, client, target, dest, retrieve.FeedOptions{
			Options:     options,
			Collection:  *collection,
			AcceptClass: *acceptClass,
		})
		return reportFeedRetrieve(result, err, *list, patternText, stdout, stderr)
	}
	result, err := retrieve.Retrieve(ctx, client, id, dest, options)
	if err != nil {
		return retrieveFailure(err, patternText, stderr)
	}

	if *list {
		for _, match := range result.Matches {
			fmt.Fprintf(stdout, "%s\t%d\n", oneLine(match.Path), match.Size)
		}
		return 0
	}
	for _, original := range result.NeedsFeed {
		fmt.Fprintf(stderr, "%s: some parts are in other datasets; the full file needs the feed form\n", oneLine(original))
	}
	for _, path := range result.Written {
		fmt.Fprintln(stdout, oneLine(path))
	}
	fmt.Fprintf(stdout, "wrote %d file(s)\n", len(result.Written))
	return 0
}

// temporaryFolder creates the destination when it is missing and a temporary
// folder inside it. The caller runs remove when it is done.
func temporaryFolder(dest, prefix string) (work string, remove func(), err error) {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", nil, fmt.Errorf("create destination: %w", err)
	}
	work, err = os.MkdirTemp(dest, prefix)
	if err != nil {
		return "", nil, fmt.Errorf("create temporary folder: %w", err)
	}
	return work, func() {
		root, err := os.OpenRoot(dest)
		if err != nil {
			return
		}
		defer root.Close()
		_ = root.RemoveAll(filepath.Base(work))
	}, nil
}

// reportFeedRetrieve prints what a retrieve from a feed did, including when it
// stopped early, and returns the exit code.
func reportFeedRetrieve(result retrieve.FeedResult, err error, list bool, pattern string, stdout, stderr io.Writer) int {
	if list {
		for _, match := range result.Matches {
			size := "unknown"
			if match.Size >= 0 {
				size = fmt.Sprint(match.Size)
			}
			fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", oneLine(match.Path), size, oneLine(match.Collection), strings.Join(match.Datasets, ","))
		}
	}
	for _, path := range result.Written {
		fmt.Fprintln(stdout, oneLine(path))
	}
	for _, problem := range result.Problems {
		fmt.Fprintf(stderr, "trumpet retrieve: %s\n", oneLine(problem))
	}
	if err != nil {
		return retrieveFailure(err, pattern, stderr)
	}
	if !list {
		fmt.Fprintf(stdout, "wrote %d file(s)\n", len(result.Written))
	}
	if len(result.Problems) != 0 {
		return retrieveExitPartial
	}
	return 0
}

// oneLine shows control characters as '?', so a path from a feed or a
// dataset cannot drive the terminal or forge a line of output.
func oneLine(text string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, text)
}

// retrieveFailure prints why a retrieve stopped and returns the exit code.
func retrieveFailure(err error, pattern string, stderr io.Writer) int {
	switch {
	case errors.Is(err, retrieve.ErrNoMatch):
		fmt.Fprintf(stderr, "trumpet retrieve: no path matches %q\n", pattern)
		return retrieveExitNoMatch
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(stderr, "trumpet retrieve: interrupted")
		return 130
	}
	fmt.Fprintf(stderr, "trumpet retrieve: %s\n", oneLine(strings.ReplaceAll(err.Error(), "\n", "; ")))
	if errors.Is(err, retrieve.ErrUnverifiedFeed) {
		return retrieveExitUnverified
	}
	return 1
}
