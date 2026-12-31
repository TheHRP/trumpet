package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	keysItemUsage = `usage: trumpet keys item --key <private key file> --in <signed statement> --out <item file>
  write the ready-to-put DHT item for one signer of a key statement
  the name must end in .dht-item; keep every item in one folder, because the
  next transport sequence is chosen from the items beside --out
`
	itemSuffix = ".dht-item"
)

// runKeysItem writes one signer's key-statement item. It only writes a file:
// `trumpet publish` puts it in the DHT.
func runKeysItem(args []string, now time.Time, stdout, stderr io.Writer) int {
	const command = "trumpet keys item"
	flags := newKeysFlagSet(command, keysItemUsage, stderr)
	keyPath := flags.String("key", "", "private key file of one signer of the statement")
	inPath := flags.String("in", "", "signed statement file")
	outPath := flags.String("out", "", "item file to create")
	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, command, 2, "unexpected argument %q", positional[0])
	}
	if *keyPath == "" || *inPath == "" || *outPath == "" {
		return keysOneLineError(stderr, command, 2, "--key, --in and --out are required")
	}
	// publish ignores any other name, so the feed would stay unreachable
	// without an error.
	if filepath.Ext(*outPath) != itemSuffix {
		return keysOneLineError(stderr, command, 2, "--out must end in %s", itemSuffix)
	}

	key, err := keys.Load(*keyPath)
	if err != nil {
		return keysOneLineError(stderr, command, 1, "read private key: %v", err)
	}
	statement, code, ok := readStatementFile(*inPath, stderr, command)
	if !ok {
		return code
	}
	// The first signature only yields the target to look up; the item is
	// signed again below with its real sequence.
	item, err := feed.SignStatementItem(statement, key, 1)
	if err != nil {
		return keysOneLineError(stderr, command, 1, "%v", err)
	}
	folder := filepath.Dir(*outPath)
	previous, err := previousItemSequence(folder, item, statement)
	if err != nil {
		return keysOneLineError(stderr, command, 1, "%v", err)
	}
	sequence, err := feed.NextStatementSequence(previous, now.Unix())
	if err != nil {
		return keysOneLineError(stderr, command, 1, "%v", err)
	}
	item, err = feed.SignStatementItem(statement, key, sequence)
	if err != nil {
		return keysOneLineError(stderr, command, 1, "%v", err)
	}
	data, err := feed.MarshalItem(item)
	if err != nil {
		return keysOneLineError(stderr, command, 1, "%v", err)
	}

	fmt.Fprintf(stdout, "signing a DHT item for %s (%s)\n", statement.Kind.Name(), statement.Kind)
	printStatementFields(stdout, statement, "")
	printStatementSignatures(stdout, statement)
	fmt.Fprintf(stdout, "item signer: %s\n", key.PublicKeyText())
	if previous == 0 {
		fmt.Fprintf(stdout, "previous transport sequence: none found in %s\n", folder)
	} else {
		fmt.Fprintf(stdout, "previous transport sequence: %d\n", previous)
	}
	fmt.Fprintf(stdout, "transport sequence: %d\n", sequence)
	fmt.Fprintf(stdout, "standard name: %s-%s-%d%s\n", statement.StatementID(), key.PublicKeyText(), sequence, itemSuffix)

	if err := writeNewRootFile(*outPath, data); err != nil {
		return keysOneLineError(stderr, command, 1, "write %q: %v", *outPath, err)
	}
	fmt.Fprintf(stdout, "wrote %s\n", *outPath)
	fmt.Fprintln(stdout, "next: put it in the DHT from any machine with trumpet publish --put-item, or copy it into the dht-items folder of the archive's work directory; trumpet publish puts it from there")
	return 0
}

// previousItemSequence returns the greatest transport sequence among the item
// files in folder that have next's key and salt, or 0. An unreadable item file
// is an error, because it could hold the greatest sequence. So is an item that
// already carries a later statement, or another one at the same key-history
// sequence: a higher transport sequence must not put statement over it. Freezes
// and vetoes take no place in key history, so two at one sequence are no fork. A
// veto still must not go over a later one, which also cancels what it cancels; a
// freeze can.
func previousItemSequence(folder string, next feed.Item, statement keys.Statement) (int64, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return 0, err
	}
	var previous int64
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != itemSuffix {
			continue
		}
		path := filepath.Join(folder, entry.Name())
		held, err := feed.LoadItem(path)
		if err != nil {
			return 0, fmt.Errorf("read earlier item %q: %w", path, err)
		}
		if held.Key != next.Key || !bytes.Equal(held.Salt, next.Salt) {
			continue
		}
		file, err := feed.ParseStatementValue(held.Value)
		if err != nil {
			return 0, fmt.Errorf("earlier item %q: %w", path, err)
		}
		earlier, err := keys.ParseStatement(file)
		if err != nil {
			return 0, fmt.Errorf("earlier item %q: %w", path, err)
		}
		previous = max(previous, held.Sequence)
		if statement.Kind == keys.KindFreeze {
			continue
		}
		if earlier.Sequence > statement.Sequence {
			return 0, fmt.Errorf("earlier item %q carries statement sequence %d, which is later than %d", path, earlier.Sequence, statement.Sequence)
		}
		if statement.Kind != keys.KindVeto && earlier.Sequence == statement.Sequence && earlier.StatementID() != statement.StatementID() {
			return 0, fmt.Errorf("earlier item %q carries a different statement with sequence %d; that is a fork", path, statement.Sequence)
		}
	}
	return previous, nil
}
