package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/retrieve"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const rebuildUsage = `usage: trumpet rebuild [--from <folder> [--offline]] [--collection <name>]... [--overwrite] [--accept-class <class>] [--port <port>] <feed address> <dir>

Restore every file of a feed to <dir>/<collection>/<original path>. Within a
collection the latest version of each path wins, split files are joined, and
every file is checked against its SHA-256. Retired, deleted and voided
datasets are not restored. Empty folders, links, permissions and times are not
part of a feed.

Run the same command again to finish an interrupted rebuild: files already
present with the right content are skipped. A file with other content is
reported and kept.

Free space needed in <dir>: the size of the restored files plus about one
dataset, which is at most 10 GB.

--from uses datasets already in this folder: a Trumpet data directory, an
archive's work directory, or a folder of datasets fetched with a stock
BitTorrent client, each named by its dataset ID or torrent name. The folder is
only read. Datasets missing from it are fetched from the swarm.
--offline opens no network connection. The --from folder must then also hold
the feed's index, and datasets missing from it are listed.
--collection restores only this collection; it may be repeated.
--overwrite replaces an existing file that has other content.
--accept-class names the feed's class, and is needed when it is not open and
the network is used.
--port chooses the BitTorrent and DHT port; 0 uses the default.

Exit codes: 0 every file is in place and verified, 1 another failure, 2 wrong
usage, 4 some files are missing or were kept with other content, 5 the feed
could not be verified, 130 interrupted.
`

func runRebuild(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("trumpet rebuild", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, rebuildUsage) }
	from := flags.String("from", "", "use datasets already in this folder")
	offline := flags.Bool("offline", false, "open no network connection")
	var collections repeatedFlag
	flags.Var(&collections, "collection", "restore only this collection; may be repeated")
	overwrite := flags.Bool("overwrite", false, "replace existing files that have other content")
	acceptClass := flags.String("accept-class", "", "accept a feed of this class when it is not open")
	port := flags.Int("port", 0, "BitTorrent and DHT port (0 uses the default)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 2 {
		flags.Usage()
		return 2
	}
	address, dest := flags.Arg(0), flags.Arg(1)
	if _, err := keys.ParseFeedAddress(address); err != nil {
		fmt.Fprintf(stderr, "trumpet rebuild: invalid feed address: %v\n", err)
		return 2
	}
	if *offline && *from == "" {
		fmt.Fprintln(stderr, "trumpet rebuild: --offline needs --from <folder>")
		return 2
	}
	if *from != "" {
		// Before the destination is created, which could be inside the folder.
		if err := retrieve.CheckSourceFolder(*from, dest); err != nil {
			fmt.Fprintf(stderr, "trumpet rebuild: %v\n", err)
			return 2
		}
	}

	work, removeWork, err := temporaryFolder(dest, ".trumpet-rebuild-")
	if err != nil {
		fmt.Fprintf(stderr, "trumpet rebuild: %v\n", err)
		return 1
	}
	defer removeWork()

	ctx, stop := retrieveSignalContext()
	defer stop()

	var client swarm.FollowerClient
	if !*offline {
		fmt.Fprintln(stderr, "note: this machine's IP address is visible to the holders it downloads from")
		opened, closeClient, err := openRetrieveClient(work, *port)
		if err != nil {
			fmt.Fprintf(stderr, "trumpet rebuild: start swarm client: %v\n", err)
			return 1
		}
		defer closeClient()
		client = opened
	}
	result, err := retrieve.Rebuild(ctx, client, address, dest, retrieve.RebuildOptions{
		From:        *from,
		Offline:     *offline,
		Collections: collections,
		AcceptClass: *acceptClass,
		Overwrite:   *overwrite,
		WorkDir:     work,
		Stderr:      stderr,
	})
	return reportRebuild(result, err, stdout, stderr)
}

// reportRebuild prints what a rebuild did, including when it stopped early,
// and returns the exit code.
func reportRebuild(result retrieve.RebuildResult, err error, stdout, stderr io.Writer) int {
	for _, path := range result.Restored {
		fmt.Fprintln(stdout, oneLine(path))
	}
	for _, problem := range result.Problems {
		fmt.Fprintf(stderr, "trumpet rebuild: %s\n", oneLine(problem))
	}
	fmt.Fprintf(stdout, "restored %d file(s), %d already present, %d problem(s)\n", len(result.Restored), result.Present, len(result.Problems))
	switch {
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(stderr, "trumpet rebuild: interrupted; run the same command again to continue")
		return 130
	case err != nil:
		fmt.Fprintf(stderr, "trumpet rebuild: %s\n", oneLine(strings.ReplaceAll(err.Error(), "\n", "; ")))
		if errors.Is(err, retrieve.ErrUnverifiedFeed) {
			return retrieveExitUnverified
		}
		return 1
	case len(result.Problems) != 0:
		return retrieveExitPartial
	}
	return 0
}
