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
	"strings"
	"syscall"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const publishUsage = `usage: trumpet publish <dir> [--collection <name>] [--weight <n>]
                      [--work-dir <path>] [--feed-key <file>]
                      [--policy <file>] [--root <file>] [--key-statement <file>]...
                      [--copy] [--no-seed] [--port <n>]
  pack new files, append signed add entries, and write the new index
  version in the archive's working directory

       trumpet publish --fork <old index directory> --root <file>
                      --policy <file> --key-statement <file>...
                      --feed-key <file> [--work-dir <path>] [--no-seed]
                      [--port <n>]
  start a fork: a new feed that adopts the old feed's log up to the cutoff
  in the root statement, and list the later orders it leaves out

       trumpet publish --export-head <file> [--work-dir <path>]
  write the current head and its targets for offline operator signing

       trumpet publish --append <entry file>... [--work-dir <path>]
                      [--feed-key <file>] [--no-seed] [--port <n>]
  verify and append offline-signed retire, delete and void entries

       trumpet publish --seed-only --feed-key <file> [--work-dir <path>]
                      [--port <n>]
  seed the existing index and datasets, re-put the feed's DHT items, and
  report when every dataset has enough verified holders to stop seeding

       trumpet publish --seed-only --status [--work-dir <path>]
  print the verified holders of each dataset once, also while another
  process is seeding

       trumpet publish --repair-root-item [--work-dir <path>] --feed-key <file>
  restore root.item with the address hint's feed key

       trumpet publish --put-item <item file>... [--work-dir <path>]
  put ready-made key-statement items into the DHT from any machine, with no
  private key; with --work-dir, that archive also keeps and re-puts them
`

// openDHT starts the DHT client of --put-item. Tests replace it.
var openDHT = func(ctx context.Context) (swarm.DHT, func(), error) {
	client, err := swarm.New(ctx)
	if err != nil {
		return nil, nil, err
	}
	return client, client.Close, nil
}

// openPublishClient and publishClock are replaceable by tests. A nil clock is the
// system clock.
var (
	openPublishClient = func(dataDir string, port int) (swarm.Client, error) {
		return swarm.NewClient(swarm.Config{DataDir: dataDir, Port: port})
	}
	publishClock publish.Clock
)

// publishSignalContext returns a context cancelled by the first interrupt
// and restores the default signal action so a second interrupt terminates
// the process. Offline-only runs use context.Background() instead, keeping
// the default action for the first interrupt.
func publishSignalContext() (context.Context, func()) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}

func runPublish(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("trumpet publish", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, publishUsage)
		flags.PrintDefaults()
	}

	collection := flags.String("collection", "", "collection name (default: base name of <dir>)")
	weight := flags.Int64("weight", 1, "weight for every add entry in this run (1..1000000)")
	workDir := flags.String("work-dir", "./trumpet-work", "archive working directory")
	feedKey := flags.String("feed-key", "", "feed private key file (required)")
	policy := flags.String("policy", "", "content policy text file (required on the first publish)")
	root := flags.String("root", "", "root statement file (required on the first publish)")
	var keyStatements repeatedFlag
	flags.Var(&keyStatements, "key-statement", "pre-signed key statement file; may be repeated")
	appendMode := flags.Bool("append", false, "append offline-signed entry files")
	fork := flags.String("fork", "", "start a fork from this verified index directory of the old feed")
	exportHead := flags.String("export-head", "", "write the head and targets for offline signing to this file")
	copyMode := flags.Bool("copy", false, "copy bytes instead of hard-linking the originals")
	noSeed := flags.Bool("no-seed", false, "stop after writing the index; do not seed or open the network")
	seedOnly := flags.Bool("seed-only", false, "seed the existing index and datasets and re-put the DHT items; do not pack")
	status := flags.Bool("status", false, "with --seed-only: print the verified holders of each dataset once and exit")
	repairRootItem := flags.Bool("repair-root-item", false, "restore root.item with the address hint's feed key")
	putItem := flags.Bool("put-item", false, "put ready-made key-statement item files into the DHT")
	port := flags.Int("port", 0, "BitTorrent and DHT port for the online half (default 42069)")
	positional, rest := reorderPublishArgs(args)
	if err := flags.Parse(append(rest, positional...)); err != nil {
		return 2
	}

	if *port < 0 || *port > 65535 {
		fmt.Fprintf(stderr, "trumpet publish: invalid port %d\n", *port)
		return 2
	}
	if *status && !*seedOnly {
		fmt.Fprintln(stderr, "trumpet publish: --status needs --seed-only")
		flags.Usage()
		return 2
	}
	if *seedOnly && *noSeed {
		fmt.Fprintln(stderr, "trumpet publish: --seed-only and --no-seed cannot be used together")
		flags.Usage()
		return 2
	}
	if *seedOnly && *appendMode {
		fmt.Fprintln(stderr, "trumpet publish: --seed-only and --append cannot be used together")
		flags.Usage()
		return 2
	}
	if *seedOnly && *exportHead != "" {
		fmt.Fprintln(stderr, "trumpet publish: --seed-only and --export-head cannot be used together")
		flags.Usage()
		return 2
	}
	if *exportHead != "" && *appendMode {
		fmt.Fprintln(stderr, "trumpet publish: --export-head and --append cannot be used together")
		flags.Usage()
		return 2
	}
	if *putItem {
		invalid, keep := "", ""
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "put-item":
			case "work-dir":
				keep = *workDir
			default:
				invalid = f.Name
			}
		})
		if invalid != "" {
			fmt.Fprintf(stderr, "trumpet publish: --%s cannot be used with --put-item\n", invalid)
			flags.Usage()
			return 2
		}
		if *workDir == "" {
			fmt.Fprintln(stderr, "trumpet publish: --work-dir is empty")
			return 2
		}
		if flags.NArg() == 0 {
			fmt.Fprintln(stderr, "trumpet publish: --put-item requires at least one item file")
			flags.Usage()
			return 2
		}
		ctx, stop := publishSignalContext()
		defer stop()
		if err := publish.PutItems(ctx, publish.PutItemsOptions{
			Paths:   flags.Args(),
			WorkDir: keep,
			Open:    openDHT,
			Stdout:  stdout,
		}); err != nil {
			if cleanStop(ctx, err) {
				return 0
			}
			fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
			return 1
		}
		return 0
	}
	if *repairRootItem {
		invalid := ""
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "work-dir", "feed-key", "repair-root-item":
			default:
				invalid = f.Name
			}
		})
		if invalid != "" {
			fmt.Fprintf(stderr, "trumpet publish: --%s cannot be used with --repair-root-item\n", invalid)
			flags.Usage()
			return 2
		}
		if flags.NArg() != 0 {
			fmt.Fprintf(stderr, "trumpet publish: --repair-root-item takes no collection directory, got %q\n", flags.Arg(0))
			flags.Usage()
			return 2
		}
		if *feedKey == "" {
			fmt.Fprintln(stderr, "trumpet publish: --feed-key is required for --repair-root-item")
			flags.Usage()
			return 2
		}
		if err := publish.RepairRootItem(publish.RepairRootItemOptions{
			WorkDir:     *workDir,
			FeedKeyPath: *feedKey,
			Stderr:      stderr,
		}); err != nil {
			fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "root item restored")
		return 0
	}
	if *seedOnly {
		invalid := ""
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "work-dir", "feed-key", "port", "seed-only", "status":
			default:
				invalid = f.Name
			}
		})
		if invalid != "" {
			fmt.Fprintf(stderr, "trumpet publish: --%s cannot be used with --seed-only\n", invalid)
			flags.Usage()
			return 2
		}
		if flags.NArg() != 0 {
			fmt.Fprintf(stderr, "trumpet publish: --seed-only takes no collection directory, got %q\n", flags.Arg(0))
			flags.Usage()
			return 2
		}
		if *status {
			if err := publish.PrintLeaveStatus(*workDir, followClock.Now, stdout, stderr); err != nil {
				fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
				return 1
			}
			return 0
		}
		if *feedKey == "" {
			fmt.Fprintln(stderr, "trumpet publish: --feed-key is required for --seed-only")
			flags.Usage()
			return 2
		}
		ctx, stop := publishSignalContext()
		defer stop()
		return runOnlineCommand(ctx, stdout, stderr, publish.OnlineOptions{
			WorkDir:     *workDir,
			FeedKeyPath: *feedKey,
			Port:        *port,
			Stdout:      stdout,
			Stderr:      stderr,
		})
	}
	if *fork != "" {
		return runPublishFork(flags, publish.ForkOptions{
			OldIndexDir:       *fork,
			WorkDir:           *workDir,
			FeedKeyPath:       *feedKey,
			RootPath:          *root,
			PolicyPath:        *policy,
			KeyStatementPaths: keyStatements,
			Stderr:            stderr,
		}, *noSeed, *port, stdout, stderr)
	}
	if *exportHead != "" {
		if flags.NArg() != 0 {
			fmt.Fprintf(stderr, "trumpet publish: unexpected argument %q\n", flags.Arg(0))
			flags.Usage()
			return 2
		}
		result, err := publish.ExportHead(publish.ExportHeadOptions{
			WorkDir: *workDir,
			OutPath: *exportHead,
		})
		if err != nil {
			fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "feed: %s\n", result.Head.Feed)
		fmt.Fprintf(stdout, "head: %s\n", result.Head.Head)
		fmt.Fprintf(stdout, "entries: %d\n", result.Head.Entries)
		fmt.Fprintf(stdout, "next segment: %d\n", result.Head.NextSegment)
		fmt.Fprintf(stdout, "operator key: %s\n", result.Head.Operator)
		fmt.Fprintf(stdout, "wrote %s\n", result.Path)
		return 0
	}
	if *appendMode {
		entryPaths := flags.Args()
		if len(entryPaths) == 0 {
			fmt.Fprintln(stderr, "trumpet publish: --append requires at least one entry file")
			flags.Usage()
			return 2
		}
		ctx := context.Background()
		if !*noSeed {
			var stop func()
			ctx, stop = publishSignalContext()
			defer stop()
		}
		served := false
		reportedErr := false
		options := publish.AppendOptions{
			WorkDir:     *workDir,
			EntryPaths:  entryPaths,
			NoSeed:      *noSeed,
			FeedKeyPath: *feedKey,
			Clock:       publishClock,
			Stdout:      stdout,
			Stderr:      stderr,
		}
		if !*noSeed {
			options.ClientFactory = func() (swarm.Client, error) {
				return openPublishClient(*workDir, *port)
			}
			options.SeedIndex = func(ctx context.Context, client swarm.Client, metadata []byte, infoHash [20]byte) error {
				return publish.SeedIndex(ctx, client, *workDir, metadata, infoHash)
			}
			options.AfterOnline = func(ctx context.Context, client swarm.Client, result publish.AppendResult) error {
				served = true
				printAppendResult(stdout, result)
				if result.OnlineError != nil && !errors.Is(result.OnlineError, context.Canceled) {
					reportedErr = true
					fmt.Fprintf(stderr, "trumpet publish: %v\n", result.OnlineError)
				}
				seeded := make(map[string]string, len(result.SeedResumes))
				for _, resume := range result.SeedResumes {
					if resume.SeedingResumed {
						seeded[resume.DatasetID] = resume.Fingerprint
					}
				}
				if err := serveOnline(ctx, publish.OnlineOptions{
					WorkDir:        *workDir,
					FeedKeyPath:    *feedKey,
					Port:           *port,
					Client:         client,
					AlreadyLocked:  true,
					SkipSeed:       !result.SeedErrors,
					SeededDatasets: seeded,
					Stdout:         stdout,
					Stderr:         stderr,
				}); err != nil {
					fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
					reportedErr = true
					return err
				}
				return nil
			}
		}
		result, err := publish.Append(ctx, options)
		if !served {
			printAppendResult(stdout, result)
		}
		if err != nil {
			if !reportedErr && cleanStop(ctx, err) {
				return 0
			}
			if !reportedErr {
				fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
			}
			return 1
		}
		if result.OnlinePending {
			fmt.Fprintln(stderr, "trumpet publish: the online half did not run; use --no-seed for the offline half")
			return 1
		}
		return 0
	}

	if flags.NArg() != 1 {
		if flags.NArg() == 0 {
			fmt.Fprintln(stderr, "trumpet publish: a collection directory is required")
		} else {
			fmt.Fprintf(stderr, "trumpet publish: unexpected argument %q\n", flags.Arg(1))
		}
		flags.Usage()
		return 2
	}
	if *feedKey == "" {
		fmt.Fprintln(stderr, "trumpet publish: --feed-key is required")
		flags.Usage()
		return 2
	}
	collectionName := *collection
	if collectionName == "" {
		absolute, err := filepath.Abs(flags.Arg(0))
		if err != nil {
			fmt.Fprintf(stderr, "trumpet publish: resolve collection directory: %v\n", err)
			return 1
		}
		collectionName = filepath.Base(absolute)
	}

	ctx := context.Background()
	if !*noSeed {
		var stop func()
		ctx, stop = publishSignalContext()
		defer stop()
	}
	result, err := publish.Run(ctx, publish.Options{
		SourceDir:         flags.Arg(0),
		Collection:        collectionName,
		Weight:            *weight,
		WorkDir:           *workDir,
		FeedKeyPath:       *feedKey,
		RootPath:          *root,
		PolicyPath:        *policy,
		KeyStatementPaths: append([]string(nil), keyStatements...),
		Copy:              *copyMode,
		NoSeed:            *noSeed,
		SizeCap:           dataset.DefaultSizeCap / sizeDivisor,
		Stdout:            stdout,
		Stderr:            stderr,
	})
	if err != nil {
		fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
		return 1
	}

	if result.NothingNew {
		fmt.Fprintln(stdout, "nothing new to publish")
	} else {
		for _, added := range result.Datasets {
			fmt.Fprintf(stdout, "dataset %s %s %d bytes\n", added.ID, added.Name, added.Size)
		}
	}
	fmt.Fprintf(stdout, "files skipped: %d\n", len(result.Skipped)+len(result.Warnings))
	fmt.Fprintf(stdout, "files split: %d\n", len(result.SplitFiles))
	if result.IndexInfoText != "" {
		fmt.Fprintf(stdout, "index info hash: %s\n", result.IndexInfoText)
	}
	fmt.Fprintf(stdout, "next record sequence: %d\n", result.NextRecordSeq)

	if *noSeed {
		return 0
	}
	return runOnlineCommand(ctx, stdout, stderr, publish.OnlineOptions{
		WorkDir:     *workDir,
		FeedKeyPath: *feedKey,
		Port:        *port,
		Stdout:      stdout,
		Stderr:      stderr,
	})
}

// runPublishFork starts a fork's work directory, says what it leaves out, and
// then goes online like a first publish.
func runPublishFork(flags *flag.FlagSet, options publish.ForkOptions, noSeed bool, port int, stdout, stderr io.Writer) int {
	invalid := ""
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "fork", "work-dir", "feed-key", "root", "policy", "key-statement", "no-seed", "port":
		default:
			invalid = f.Name
		}
	})
	if invalid != "" {
		fmt.Fprintf(stderr, "trumpet publish: --%s cannot be used with --fork\n", invalid)
		flags.Usage()
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "trumpet publish: --fork takes no collection directory, got %q; publish it afterwards\n", flags.Arg(0))
		flags.Usage()
		return 2
	}
	ctx := context.Background()
	if !noSeed {
		var stop func()
		ctx, stop = publishSignalContext()
		defer stop()
	}
	result, err := publish.Fork(ctx, options)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "fork of %s at entry %d\n", result.OldFeed, result.Adopted)
	fmt.Fprintf(stdout, "feed address: %s\n", result.Address)
	printForkLeftOut(stdout, result.Left, result.State)
	fmt.Fprintf(stdout, "index info hash: %s\n", result.IndexInfoText)
	fmt.Fprintf(stdout, "next record sequence: %d\n", result.NextRecordSeq)
	if noSeed {
		return 0
	}
	return runOnlineCommand(ctx, stdout, stderr, publish.OnlineOptions{
		WorkDir:     options.WorkDir,
		FeedKeyPath: options.FeedKeyPath,
		Port:        port,
		Stdout:      stdout,
		Stderr:      stderr,
	})
}

// printForkLeftOut lists the old feed's orders after the cutoff, so that the
// fork's operator can sign the wanted ones again.
func printForkLeftOut(stdout io.Writer, left []index.LogEntry, state index.LogState) {
	fmt.Fprintf(stdout, "old entries after the cutoff, not adopted: %d\n", len(left))
	names := datasetNames(state)
	orders := 0
	for _, entry := range left {
		switch entry.Entry.Kind {
		case index.KindRetire, index.KindDelete, index.KindVoid:
		default:
			continue
		}
		if orders == 0 {
			fmt.Fprintln(stdout, "orders among them; sign the ones still wanted again with the fork's operator key:")
		}
		orders++
		printLogEntry(stdout, entry, names)
	}
	if orders == 0 {
		fmt.Fprintln(stdout, "no retire, delete or void is among them")
	}
}

func datasetNames(state index.LogState) map[string]string {
	names := make(map[string]string, len(state.Datasets))
	for _, dataset := range state.Datasets {
		names[dataset.DatasetID] = dataset.Name
	}
	return names
}

// printLogEntry prints one entry of an old feed's log on one line: position,
// hash, kind, what it names, who signed it, and whether it counted there.
func printLogEntry(stdout io.Writer, entry index.LogEntry, names map[string]string) {
	fmt.Fprintln(stdout, logEntryText(entry, names))
}

func logEntryText(entry index.LogEntry, names map[string]string) string {
	target := headEntryFromIndexEntry(entry.Entry).Target
	if name, ok := names[entry.Entry.DatasetID]; ok {
		target += " (" + name + ")"
	}
	var signers []string
	for _, signer := range entry.Entry.Signers() {
		signers = append(signers, keys.EncodePublicKey(signer))
	}
	if len(signers) == 0 {
		signers = []string{"nobody"}
	}
	kind := entry.Entry.RawKind
	if kind == "" {
		kind = string(entry.Entry.Kind)
	}
	text := fmt.Sprintf("%d %s %s %s signed by %s", entry.Position, entry.Hash, kind, target, strings.Join(signers, ", "))
	if entry.Ignored {
		text += "; ignored there: " + entry.Reason
	}
	return text
}

// runOnlineCommand runs the long-lived online half and turns a fatal setup
// error into a non-zero exit. A clean interrupt returns 0.
func runOnlineCommand(ctx context.Context, stdout, stderr io.Writer, options publish.OnlineOptions) int {
	if err := serveOnline(ctx, options); err != nil {
		fmt.Fprintf(stderr, "trumpet publish: %v\n", err)
		return 1
	}
	return 0
}

// cleanStop reports whether err is only the interrupt of this command's own
// context. A cancellation from anywhere else is a failure.
func cleanStop(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, context.Canceled)
}

// serveOnline runs the online half. Only a cancelled context is a clean stop:
// a real failure is returned even when an interrupt arrived meanwhile.
func serveOnline(ctx context.Context, options publish.OnlineOptions) error {
	if options.Clock == nil {
		options.Clock = publishClock
	}
	if options.ClientFactory == nil {
		options.ClientFactory = func() (swarm.Client, error) {
			return openPublishClient(options.WorkDir, options.Port)
		}
	}
	online, err := publish.OpenOnlineContext(ctx, options)
	if cleanStop(ctx, err) {
		return nil
	}
	if err != nil {
		return err
	}
	return online.Run(ctx)
}

func printAppendResult(stdout io.Writer, result publish.AppendResult) {
	if len(result.Entries) == 0 && result.IndexInfoText == "" {
		return
	}
	for _, entry := range result.Entries {
		switch entry.Kind {
		case index.KindRetire, index.KindDelete:
			fmt.Fprintf(stdout, "appended %s: dataset %s (%s)\n", entry.Kind, entry.DatasetName, entry.DatasetID)
		case index.KindVoid:
			fmt.Fprintf(stdout, "appended void: %s entry %s\n", entry.TargetKind, entry.Target)
		default:
			fmt.Fprintf(stdout, "appended %s\n", entry.Kind)
		}
	}
	for _, stop := range result.SeedStops {
		if stop.SeedingStopped {
			fmt.Fprintf(stdout, "dataset %s: the archive's seeding stopped\n", stop.DatasetID)
		}
	}
	for _, resume := range result.SeedResumes {
		if resume.SeedingResumed {
			fmt.Fprintf(stdout, "dataset %s: the archive's seeding resumed\n", resume.DatasetID)
		}
	}
	printedRetention := make(map[string]bool, len(result.SeedStops)+len(result.Deleted))
	for _, stop := range result.SeedStops {
		fmt.Fprintf(stdout, "dataset %s: files in %s were not erased\n", stop.DatasetID, stop.Directory)
		printedRetention[stop.DatasetID] = true
	}
	for _, deleted := range result.Deleted {
		if printedRetention[deleted.DatasetID] {
			continue
		}
		fmt.Fprintf(stdout, "dataset %s: files in %s were not erased\n", deleted.DatasetID, deleted.Directory)
		printedRetention[deleted.DatasetID] = true
	}
	if result.IndexInfoText != "" {
		fmt.Fprintf(stdout, "index info hash: %s\n", result.IndexInfoText)
	}
	if result.RecordPut {
		fmt.Fprintf(stdout, "record sequence: %d\n", result.RecordSequence)
	}
	fmt.Fprintf(stdout, "next record sequence: %d\n", result.NextRecordSeq)
}

// reorderPublishArgs moves the collection directory to the end so the
// standard flag package sees every flag. Go's flag package stops at the first
// positional argument, while the approved command line puts <dir> first.
func reorderPublishArgs(args []string) (positional, flagsOut []string) {
	separator := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			separator = true
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		flagsOut = append(flagsOut, arg)
		if !publishFlagTakesValue(arg) || strings.Contains(arg, "=") {
			continue
		}
		if i+1 < len(args) {
			i++
			flagsOut = append(flagsOut, args[i])
		}
	}
	if separator {
		flagsOut = append(flagsOut, "--")
	}
	return positional, flagsOut
}

func publishFlagTakesValue(arg string) bool {
	name := strings.TrimLeft(arg, "-")
	if equals := strings.IndexByte(name, '='); equals >= 0 {
		name = name[:equals]
	}
	switch name {
	case "copy", "no-seed", "seed-only", "status", "repair-root-item", "put-item", "append", "h", "help":
		return false
	}
	return true
}
