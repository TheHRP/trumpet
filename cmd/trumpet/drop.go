package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/TheHRP/trumpet/internal/store"
)

const dropUsage = `usage: trumpet drop <dataset ID> [--data-dir <path>]

Local drop: erase one dataset from your own disk at once, and never fetch it
again. It needs no one's permission and no network. There is no question
first, and no command that takes a drop back.

The dataset ID is the 40-character lower-case hexadecimal BitTorrent v1 info
hash that "trumpet follow" prints. Catalogs can be dropped like any other
dataset. A feed's index cannot. A dataset you do not hold can be dropped too,
so that it is never fetched.

"trumpet follow" may be running on the same data directory. It then stops
seeding the dataset and erases it, usually within 2 seconds, and drop waits up
to 30 seconds for it to say so.

Erased means that the files are gone from the data directory. Backups, disk
snapshots, recovery tools and files you restored elsewhere are not covered,
and other people's copies are not affected.

--data-dir is the data directory; the default is trumpet-data in your home folder.

Exit codes: 0 the drop is recorded and no copy is left in the data directory,
1 another failure, 2 wrong usage, 130 interrupted.
`

const (
	dropWait         = 30 * time.Second
	dropPollInterval = 100 * time.Millisecond
)

// errDropNotConfirmed means the drop is recorded, but the running client did
// not say in time that it erased the dataset.
var errDropNotConfirmed = errors.New("the running client did not confirm the erase")

func runDrop(args []string, stdout, stderr io.Writer) int {
	const command = "trumpet drop"
	flags := newKeysFlagSet(command, dropUsage, stderr)
	dataDir := flags.String("data-dir", defaultDataDir(), "data directory")
	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 1 {
		flags.Usage()
		return keysOneLineError(stderr, command, 2, "give exactly one dataset ID")
	}
	id := positional[0]
	if !store.ValidDatasetID(id) {
		flags.Usage()
		return keysOneLineError(stderr, command, 2, "%q is not a dataset ID: 40 lower-case hexadecimal characters", id)
	}
	if *dataDir == "" {
		return keysOneLineError(stderr, command, 2, "no data directory: give one with --data-dir")
	}

	ctx, stop := retrieveSignalContext()
	defer stop()
	// After the first interrupt, a second one ends the process at once, also in
	// the middle of an erase. The drop is recorded by then.
	context.AfterFunc(ctx, stop)
	answer, recorded, err := dropDataset(ctx, *dataDir, id, stderr)
	if err == nil && answer.Problem != "" {
		err = errors.New(answer.Problem)
	}
	if err != nil {
		if recorded {
			fmt.Fprintf(stderr, "%s: the drop of %s is recorded, so it will not be fetched again, but it may still be on this disk (%d bytes freed). A running \"trumpet follow\" keeps trying to erase it, and so does the next start or the same drop again.\n", command, id, answer.Freed)
		}
		if ctx.Err() != nil {
			return keysOneLineError(stderr, command, 130, "interrupted")
		}
		return keysOneLineError(stderr, command, 1, "%v", err)
	}
	if answer.Found {
		fmt.Fprintf(stdout, "Erased your copy of %s from Trumpet's folder; %d bytes freed.\n", id, answer.Freed)
	} else {
		fmt.Fprintf(stdout, "%s was not held; nothing was erased.\n", id)
	}
	fmt.Fprintln(stdout, "Trumpet will not fetch it again. Other people's copies are not affected.")
	return 0
}

// dropDataset records a drop and erases the dataset, or has the client running
// on the data directory erase it. recorded reports whether the drop is durable,
// whatever err says.
func dropDataset(ctx context.Context, dataDir, id string, stderr io.Writer) (answer store.DropAnswer, recorded bool, err error) {
	var handoff *store.DropHandoff
	var timeout <-chan time.Time
	for {
		// The lock is tried again while waiting: the other process may stop
		// before it sees the request, or may have been a drop itself.
		data, err := store.OpenExisting(dataDir)
		if err == nil {
			defer data.Close()
			if err := ctx.Err(); err != nil {
				return answer, recorded, err
			}
			answer, done, err := dropLocked(data, id, stderr)
			return answer, recorded || done, err
		}
		if !errors.Is(err, store.ErrAlreadyInUse) {
			return answer, recorded, err
		}
		if handoff == nil {
			if handoff, err = store.RequestDrop(dataDir, id); err != nil {
				return answer, false, err
			}
			defer handoff.Close()
			recorded = true
			timeout = followClock.After(dropWait)
		}
		if answer, ok, err := handoff.Answer(); ok || err != nil {
			return answer, true, err
		}
		select {
		case <-ctx.Done():
			return answer, true, ctx.Err()
		case <-timeout:
			// The answer may have come during the last wait.
			if answer, ok, err := handoff.Answer(); ok || err != nil {
				return answer, true, err
			}
			return answer, true, fmt.Errorf("%w in %s", errDropNotConfirmed, dropWait)
		case <-followClock.After(dropPollInterval):
		}
	}
}

// dropLocked is a drop with no client running.
func dropLocked(data *store.Store, id string, stderr io.Writer) (answer store.DropAnswer, recorded bool, err error) {
	now := followClock.Now()
	if err := data.RecordDrop(id, now); err != nil {
		return answer, false, err
	}
	if blocked, err := data.DropsBlocked(now); err != nil || blocked {
		fmt.Fprintln(stderr, "trumpet drop: warning: the local drop list was lost at some time, so \"trumpet follow\" fetches nothing new until you check the file drops and remove drops.blocked")
	}
	answer.Freed, answer.Found, err = data.EraseDataset(id)
	return answer, true, err
}
