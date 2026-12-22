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
	"syscall"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/retrieve"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const retrieveUsage = `usage: trumpet retrieve [--port <port>] [--list] [--overwrite] <dataset ID> <path regex> <dest folder>

Fetch matching files of one dataset under their original names. The dataset
ID is the 40-character lower-case hexadecimal BitTorrent v1 info hash.

The path regex uses Go's RE2 syntax and is matched against each original
path. It is unanchored unless you anchor it with ^ or $, so 'pdf$' matches
every path ending in pdf. For example:

  trumpet retrieve <dataset ID> 'xyz\.pdf$' ./out

--list prints the matching paths and sizes without downloading the data.
--overwrite replaces an existing destination file. Without it, an existing
file stops the retrieve.
--port chooses the BitTorrent and DHT port; 0 uses the default.

The feed-address form is not implemented yet.
`

// retrieveExitNoMatch is distinct from usage errors (2) and other failures
// (1), so a script can tell an empty result from a broken retrieve.
const retrieveExitNoMatch = 3

// openRetrieveClient is replaceable by tests. It returns the client and a
// close function; the caller also removes the temporary work directory.
var openRetrieveClient = func(dataDir string, port int) (retrieve.Client, func(), error) {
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
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 3 {
		flags.Usage()
		return 2
	}

	target, patternText, dest := flags.Arg(0), flags.Arg(1), flags.Arg(2)
	switch keys.ClassifyAddress(target) {
	case keys.AddressKindFeedAddress:
		fmt.Fprintln(stderr, "trumpet retrieve: the feed address form is not implemented yet")
		return 2
	case keys.AddressKindNeither:
		fmt.Fprintln(stderr, "trumpet retrieve: the first argument must be a dataset ID: 40 lower-case hexadecimal characters")
		flags.Usage()
		return 2
	}
	id, err := dataset.ParseDatasetID(target)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet retrieve: invalid dataset ID: %v\n", err)
		return 2
	}
	pattern, err := regexp.Compile(patternText)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet retrieve: invalid path regex: %v\n", err)
		return 2
	}

	fmt.Fprintln(stderr, "note: this machine's IP address is visible to the holders it downloads from")

	if err := os.MkdirAll(dest, 0o755); err != nil {
		fmt.Fprintf(stderr, "trumpet retrieve: create destination: %v\n", err)
		return 1
	}
	work, err := os.MkdirTemp(dest, ".trumpet-retrieve-")
	if err != nil {
		fmt.Fprintf(stderr, "trumpet retrieve: create temporary folder: %v\n", err)
		return 1
	}
	defer func() {
		root, err := os.OpenRoot(dest)
		if err != nil {
			return
		}
		defer root.Close()
		_ = root.RemoveAll(filepath.Base(work))
	}()

	ctx, stop := retrieveSignalContext()
	defer stop()

	client, closeClient, err := openRetrieveClient(work, *port)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet retrieve: start swarm client: %v\n", err)
		return 1
	}
	defer closeClient()

	result, err := retrieve.Retrieve(ctx, client, id, dest, retrieve.Options{
		Pattern:   pattern,
		List:      *list,
		Overwrite: *overwrite,
		WorkDir:   work,
		Stderr:    stderr,
	})
	if err != nil {
		if errors.Is(err, retrieve.ErrNoMatch) {
			fmt.Fprintf(stderr, "trumpet retrieve: no path matches %q\n", patternText)
			return retrieveExitNoMatch
		}
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(stderr, "trumpet retrieve: interrupted")
			return 130
		}
		fmt.Fprintf(stderr, "trumpet retrieve: %v\n", err)
		return 1
	}

	if *list {
		for _, match := range result.Matches {
			fmt.Fprintf(stdout, "%s\t%d\n", match.Path, match.Size)
		}
		return 0
	}
	for _, path := range result.Written {
		fmt.Fprintln(stdout, path)
	}
	fmt.Fprintf(stdout, "wrote %d file(s)\n", len(result.Written))
	return 0
}
