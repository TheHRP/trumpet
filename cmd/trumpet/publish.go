package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/TheHRP/trumpet/internal/publish"
)

const publishUsage = `usage: trumpet publish <dir> [--collection <name>] [--weight <n>]
                      [--work-dir <path>] [--feed-key <file>]
                      [--policy <file>] [--root <file>] [--key-statement <file>]...
                      [--copy] [--no-seed]
  pack new files, append signed add entries, and write the new index
  version in the archive's working directory
`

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
	copyMode := flags.Bool("copy", false, "copy bytes instead of hard-linking the originals")
	noSeed := flags.Bool("no-seed", false, "stop after writing the index; do not seed or open the network")
	positional, rest := reorderPublishArgs(args)
	if err := flags.Parse(append(rest, positional...)); err != nil {
		return 2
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

	result, err := publish.Run(context.Background(), publish.Options{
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

	if !*noSeed {
		fmt.Fprintln(stderr, "trumpet publish: seeding is not implemented yet; use --no-seed for the offline half")
		return 1
	}
	return 0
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
	case "copy", "no-seed", "h", "help":
		return false
	}
	return true
}
