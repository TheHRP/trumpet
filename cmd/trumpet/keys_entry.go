package main

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
)

const keysEntryUsage = `usage: trumpet keys entry <kind> [flags]
  retire --dataset <dataset ID> --head <file> --key <operator key file> --out <file> [--previous <entry file>]...
      sign an operator entry that retires a dataset
  delete --dataset <dataset ID> --head <file> --key <operator key file> --out <file> [--previous <entry file>]...
      sign an operator entry that deletes a dataset
  void --entry <entry hash> --head <file> --key <operator key file> --out <file> [--previous <entry file>]...
      sign an operator entry that voids an earlier add, retire or delete
`

func runKeysEntry(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, keysEntryUsage)
		return 2
	}
	switch args[0] {
	case "retire", "delete":
		return runKeysEntryDataset(args[0], args[1:], stdout, stderr)
	case "void":
		return runKeysEntryVoid(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "trumpet keys entry: unknown kind %q (want retire, delete or void)\n", args[0])
		fmt.Fprint(stderr, keysEntryUsage)
		return 2
	}
}

type entrySigner struct {
	head            index.HeadExport
	key             keys.Key
	previous        index.Entry
	hasPrev         bool
	previousEntries map[string]index.Entry
}

func (s *entrySigner) previousHash() string {
	if s.hasPrev {
		return s.previous.Hash()
	}
	return s.head.Head
}

func runKeysEntryDataset(kindText string, args []string, stdout, stderr io.Writer) int {
	command := "trumpet keys entry " + kindText
	flags := newKeysFlagSet(command, keysEntryUsage, stderr)
	datasetID := flags.String("dataset", "", "dataset ID to "+kindText)
	headPath := flags.String("head", "", "head handoff file from publish --export-head")
	keyPath := flags.String("key", "", "operator private key file")
	outPath := flags.String("out", "", "entry file to create")
	var previousPaths repeatedFlag
	flags.Var(&previousPaths, "previous", "previous entry file for a chained batch; may be repeated")
	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, command, 2, "unexpected argument %q", positional[0])
	}
	if *datasetID == "" || *headPath == "" || *keyPath == "" || *outPath == "" {
		return keysOneLineError(stderr, command, 2, "--dataset, --head, --key and --out are required")
	}
	signer, code, ok := loadEntrySigner(*headPath, *keyPath, previousPaths, stderr, command)
	if !ok {
		return code
	}
	dataset, found := signer.head.Dataset(*datasetID)
	if !found {
		return keysOneLineError(stderr, command, 2, "dataset %s is not in the head handoff", *datasetID)
	}

	kind := index.KindRetire
	if kindText == "delete" {
		kind = index.KindDelete
	}
	entry, err := newOperatorEntry(kind, signer.previousHash(), *datasetID, "", signer.key)
	if err != nil {
		return keysOneLineError(stderr, command, 1, "%v", err)
	}

	fmt.Fprintf(stdout, "feed: %s\n", signer.head.Feed)
	fmt.Fprintf(stdout, "head: %s\n", signer.head.Head)
	if signer.previousHash() != signer.head.Head {
		fmt.Fprintf(stdout, "previous: %s\n", signer.previousHash())
	}
	fmt.Fprintf(stdout, "kind: %s\n", kind)
	fmt.Fprintf(stdout, "dataset: %s (%s)\n", dataset.Name, dataset.DatasetID)
	fmt.Fprintf(stdout, "dataset id: %s\n", dataset.DatasetID)
	fmt.Fprintf(stdout, "signer: %s\n", signer.key.PublicKeyText())
	return writeSignedEntry(command, *outPath, entry, stdout, stderr)
}

func runKeysEntryVoid(args []string, stdout, stderr io.Writer) int {
	command := "trumpet keys entry void"
	flags := newKeysFlagSet(command, keysEntryUsage, stderr)
	target := flags.String("entry", "", "entry hash to void")
	headPath := flags.String("head", "", "head handoff file from publish --export-head")
	keyPath := flags.String("key", "", "operator private key file")
	outPath := flags.String("out", "", "entry file to create")
	var previousPaths repeatedFlag
	flags.Var(&previousPaths, "previous", "previous entry file for a chained batch; may be repeated")
	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, command, 2, "unexpected argument %q", positional[0])
	}
	if *target == "" || *headPath == "" || *keyPath == "" || *outPath == "" {
		return keysOneLineError(stderr, command, 2, "--entry, --head, --key and --out are required")
	}
	signer, code, ok := loadEntrySigner(*headPath, *keyPath, previousPaths, stderr, command)
	if !ok {
		return code
	}
	targetRow, found := signer.head.Entry(*target)
	if !found {
		if previous, ok := signer.previousEntries[*target]; ok {
			targetRow = headEntryFromIndexEntry(previous)
			found = true
		}
	}
	if !found {
		return keysOneLineError(stderr, command, 2, "entry %s is not in the head handoff or a --previous entry", *target)
	}
	switch targetRow.Kind {
	case index.KindAdd, index.KindRetire, index.KindDelete:
	case index.KindVoid:
		// A void of a void is well-formed and has no effect; the log
		// state fold is the one place that decides that.
	default:
		// An unknown kind can also be named. It is carried and has no
		// effect.
	}

	entry, err := newOperatorEntry(index.KindVoid, signer.previousHash(), "", *target, signer.key)
	if err != nil {
		return keysOneLineError(stderr, command, 1, "%v", err)
	}

	fmt.Fprintf(stdout, "feed: %s\n", signer.head.Feed)
	fmt.Fprintf(stdout, "head: %s\n", signer.head.Head)
	if signer.previousHash() != signer.head.Head {
		fmt.Fprintf(stdout, "previous: %s\n", signer.previousHash())
	}
	fmt.Fprintf(stdout, "kind: void\n")
	fmt.Fprintf(stdout, "entry: %s\n", targetRow.Hash)
	targetKind := targetRow.RawKind
	if targetKind == "" {
		targetKind = string(targetRow.Kind)
	}
	fmt.Fprintf(stdout, "voids: %s entry %s\n", targetKind, targetRow.Hash)
	if targetRow.DatasetID != "" {
		fmt.Fprintf(stdout, "dataset id: %s\n", targetRow.DatasetID)
		if dataset, ok := signer.head.Dataset(targetRow.DatasetID); ok {
			fmt.Fprintf(stdout, "dataset: %s (%s)\n", dataset.Name, dataset.DatasetID)
		}
	}
	fmt.Fprintf(stdout, "signer: %s\n", signer.key.PublicKeyText())
	return writeSignedEntry(command, *outPath, entry, stdout, stderr)
}

func loadEntrySigner(headPath, keyPath string, previousPaths []string, stderr io.Writer, command string) (entrySigner, int, bool) {
	data, err := os.ReadFile(headPath)
	if err != nil {
		return entrySigner{}, keysOneLineError(stderr, command, 1, "read head handoff %q: %v", headPath, err), false
	}
	head, err := index.ParseHeadExport(data)
	if err != nil {
		return entrySigner{}, keysOneLineError(stderr, command, 1, "head handoff %q: %v", headPath, err), false
	}
	key, err := keys.Load(keyPath)
	if err != nil {
		return entrySigner{}, keysOneLineError(stderr, command, 1, "read private key: %v", err), false
	}
	if key.PublicKeyText() != head.Operator {
		return entrySigner{}, keysOneLineError(stderr, command, 2, "key %s is not the operator key named in the head handoff (%s)", key.PublicKeyText(), head.Operator), false
	}
	signer := entrySigner{
		head:            head,
		key:             key,
		previousEntries: make(map[string]index.Entry, len(previousPaths)),
	}
	for _, previousPath := range previousPaths {
		previousData, err := os.ReadFile(previousPath)
		if err != nil {
			return entrySigner{}, keysOneLineError(stderr, command, 1, "read previous entry %q: %v", previousPath, err), false
		}
		previous, err := index.ParseEntry(previousData)
		if err != nil {
			return entrySigner{}, keysOneLineError(stderr, command, 1, "previous entry %q: %v", previousPath, err), false
		}
		if encoded := previous.Encode(); len(encoded) == 0 || !bytes.Equal(encoded, previousData) || len(previous.Signatures) == 0 {
			return entrySigner{}, keysOneLineError(stderr, command, 1, "previous entry %q is not one complete signed entry", previousPath), false
		}
		signers := previous.Signers()
		hasOperator := false
		for _, candidate := range signers {
			if bytes.Equal(candidate, key.PublicKey()) {
				hasOperator = true
			}
		}
		if previous.Kind == index.KindDelete {
			// An emergency-erase delete also carries trustee
			// signatures. The offline command cannot check the trustee
			// set from the handoff; append does that against the key
			// history.
			if !hasOperator {
				return entrySigner{}, keysOneLineError(stderr, command, 2, "previous entry %q is not signed by this operator key", previousPath), false
			}
		} else if len(signers) != 1 || !hasOperator {
			return entrySigner{}, keysOneLineError(stderr, command, 2, "previous entry %q is not signed by this operator key", previousPath), false
		}
		hash := previous.Hash()
		if hash == "" {
			return entrySigner{}, keysOneLineError(stderr, command, 1, "previous entry %q has no entry hash", previousPath), false
		}
		signer.previousEntries[hash] = previous
		signer.previous = previous
		signer.hasPrev = true
	}
	return signer, 0, true
}

func headEntryFromIndexEntry(entry index.Entry) index.HeadEntry {
	row := index.HeadEntry{
		Hash:      entry.Hash(),
		Kind:      entry.Kind,
		RawKind:   entry.RawKind,
		DatasetID: entry.DatasetID,
	}
	if row.RawKind == "" {
		row.RawKind = string(entry.Kind)
		if row.RawKind == "" {
			row.RawKind = "-"
		}
	}
	switch entry.Kind {
	case index.KindAdd, index.KindRetire, index.KindDelete:
		row.Target = entry.DatasetID
	case index.KindVoid:
		row.Target = entry.Target
		if row.Target == "" {
			row.Target = entry.TargetHash
		}
	default:
		row.Target = "-"
	}
	if row.Target == "" {
		row.Target = "-"
	}
	return row
}

func newOperatorEntry(kind index.Kind, previous, datasetID, target string, key keys.Key) (index.Entry, error) {
	switch kind {
	case index.KindRetire:
		return index.NewRetire(previous, datasetID, key)
	case index.KindDelete:
		return index.NewDelete(previous, datasetID, key)
	case index.KindVoid:
		return index.NewVoid(previous, target, key)
	default:
		return index.Entry{}, fmt.Errorf("unsupported operator entry kind %q", kind)
	}
}

func writeSignedEntry(command, path string, entry index.Entry, stdout, stderr io.Writer) int {
	data := entry.Encode()
	if len(data) == 0 {
		return keysOneLineError(stderr, command, 1, "entry cannot be encoded")
	}
	if err := writeNewRootFile(path, data); err != nil {
		return keysOneLineError(stderr, command, 1, "write %q: %v", path, err)
	}
	fmt.Fprintf(stdout, "entry hash: %s\n", entry.Hash())
	fmt.Fprintf(stdout, "wrote %s\n", path)
	return 0
}

// showIndexEntry displays an entry file in plain words. It does not decide
// whether the signer was authorized for the kind; append does that against
// the verified key history.
func showIndexEntry(entry index.Entry, stdout io.Writer) int {
	rawKind := entry.RawKind
	if rawKind == "" {
		rawKind = string(entry.Kind)
	}
	fmt.Fprintf(stdout, "kind: %s\n", rawKind)
	fmt.Fprintf(stdout, "entry hash: %s\n", entry.Hash())
	fmt.Fprintf(stdout, "previous: %s\n", entry.Previous)
	switch entry.Kind {
	case index.KindAdd:
		fmt.Fprintf(stdout, "dataset: %s\n", entry.Name)
		fmt.Fprintf(stdout, "dataset id: %s\n", entry.DatasetID)
		fmt.Fprintf(stdout, "size: %d\n", entry.Size)
		fmt.Fprintf(stdout, "collection: %s\n", entry.Collection)
		fmt.Fprintf(stdout, "weight: %d\n", entry.Weight)
	case index.KindRetire, index.KindDelete:
		fmt.Fprintf(stdout, "dataset id: %s\n", entry.DatasetID)
	case index.KindVoid:
		target := entry.Target
		if target == "" {
			target = entry.TargetHash
		}
		fmt.Fprintf(stdout, "entry: %s\n", target)
	}
	for _, field := range entry.ExtraFields {
		fmt.Fprintf(stdout, "%s: %s\n", field.Name, field.Value)
	}
	if len(entry.Signatures) == 0 {
		fmt.Fprintln(stdout, "signatures: none")
	} else {
		for _, signature := range entry.Signatures {
			status := "INVALID"
			if signature.Verifies() {
				status = "valid"
			}
			if signature.SignerText != "" {
				fmt.Fprintf(stdout, "signature %s: %s\n", signature.SignerText, status)
			} else {
				fmt.Fprintf(stdout, "signature: %s\n", status)
			}
		}
	}
	if err := entry.Validate(); err != nil {
		fmt.Fprintf(stdout, "valid: no (%v)\n", err)
	} else {
		signers := len(entry.Signers())
		valid := false
		switch entry.Kind {
		case index.KindAdd, index.KindRetire, index.KindVoid:
			valid = signers == 1
		case index.KindDelete:
			valid = signers == 1
		}
		switch {
		case entry.Kind == index.KindDelete && signers > 1:
			// This file does not say who the operator and trustees are.
			fmt.Fprintf(stdout, "valid: co-signed by %d keys; it counts if they are the operator and a majority of the feed's trustees, which publish --append checks\n", signers)
		case valid:
			fmt.Fprintln(stdout, "valid: yes")
		case signers == 0:
			fmt.Fprintln(stdout, "valid: no (no valid signature)")
		default:
			fmt.Fprintf(stdout, "valid: no (%d valid signers do not fit %s)\n", signers, entry.Kind)
		}
	}
	return 0
}
