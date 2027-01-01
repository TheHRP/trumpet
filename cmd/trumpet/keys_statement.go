package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
)

const keysStatementFeedKeyUsage = `usage: trumpet keys statement feed-key --root <root file> --new <public key> --out <file> [--sequence <n>] [--previous <Statement ID>] [--after <entry hash>]
  create an unsigned new-feed-key statement
`

const keysStatementTrusteeUsage = `usage: trumpet keys statement trustee --root <root file> --replace <old public key> --new <public key> --out <file> [--sequence <n>] [--previous <Statement ID>]
  create an unsigned new-trustee statement
`

const keysStatementOperatorUsage = `usage: trumpet keys statement operator --root <root file> --new <public key> --out <file> [--activation delayed|immediate] [--sequence <n>] [--previous <Statement ID>]
  create an unsigned new-operator-key statement (activation defaults to delayed)
`

const keysStatementFreezeUsage = `usage: trumpet keys statement freeze --root <root file> --out <file> [--feed-key <public key> --feed-after <entry hash>] [--operator <public key> --operator-after <entry hash>] --previous <Statement ID> [--sequence <n>]
  create an unsigned freeze of the feed key, the operator key or both
  each -after is the last good entry by that key (its Entry hash), or the root Statement ID for none
  --previous is the last good statement in key history, and --sequence is one more than its sequence
`

const keysStatementVetoUsage = `usage: trumpet keys statement veto --statement <statement file> --out <file>
  create an unsigned veto of a waiting operator or trustee replacement
`

const keysSignUsage = `usage: trumpet keys sign --key <private key file> --in <statement> --out <statement> [--root <root file>] [--in-place]
  add one signature to a key statement; --in-place with the same --in and --out allows replacing the file
`

const keysShowUsage = `usage: trumpet keys show [--root <root file>] [--statement <earlier statement>]... [--feed-key <public key>] <file>
  print a root statement, key statement or entry in plain words
`

// runKeysStatement creates one unsigned key statement. The root statement
// supplies the feed's root Statement ID, so no statement command needs the
// network, a feed address or a data directory.
func runKeysStatement(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "trumpet keys statement: a kind is required: feed-key, trustee, operator, freeze or veto")
		return 2
	}

	switch args[0] {
	case "feed-key", "new-feed-key":
		return runKeysStatementFeedKey(args[1:], stdout, stderr)
	case "trustee", "new-trustee":
		return runKeysStatementTrustee(args[1:], stdout, stderr)
	case "operator", "new-operator-key":
		return runKeysStatementOperator(args[1:], stdout, stderr)
	case "freeze":
		return runKeysStatementFreeze(args[1:], stdout, stderr)
	case "veto":
		return runKeysStatementVeto(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "trumpet keys statement: unknown kind %q (want feed-key, trustee, operator, freeze or veto)\n", args[0])
		return 2
	}
}

func runKeysStatementFeedKey(args []string, stdout, stderr io.Writer) int {
	flags := newKeysFlagSet("trumpet keys statement feed-key", keysStatementFeedKeyUsage, stderr)
	rootPath := flags.String("root", "", "root statement file")
	newText := flags.String("new", "", "new feed key public key")
	out := flags.String("out", "", "statement file to create")
	sequence := flags.Uint64("sequence", 1, "key history sequence number")
	previousText := flags.String("previous", "", "preceding Statement ID (defaults to the root Statement ID at sequence 1)")
	after := flags.String("after", "", "entry hash anchor (required for sequence 2 and later)")

	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, "trumpet keys statement feed-key", 2, "unexpected argument %q", positional[0])
	}
	if *rootPath == "" || *newText == "" || *out == "" {
		return keysOneLineError(stderr, "trumpet keys statement feed-key", 2, "--root, --new and --out are required")
	}
	root, code, ok := readRootForStatement(*rootPath, stderr, "trumpet keys statement feed-key")
	if !ok {
		return code
	}
	newKey, err := keys.ParsePublicKey(*newText)
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys statement feed-key", 2, "--new: %v", err)
	}
	previous, code, ok := statementPrevious(root, *sequence, *previousText, stderr, "trumpet keys statement feed-key")
	if !ok {
		return code
	}
	if *sequence == 1 && *after != "" {
		return keysOneLineError(stderr, "trumpet keys statement feed-key", 2, "sequence 1 must not have an after anchor")
	}
	if *sequence > 1 && *after == "" {
		return keysOneLineError(stderr, "trumpet keys statement feed-key", 2, "--after is required for sequence 2 and later")
	}

	var statement keys.Statement
	if *after == "" {
		statement, err = keys.NewFeedKeyStatement(root.StatementID(), *sequence, previous, newKey)
	} else {
		statement, err = keys.NewFeedKeyStatement(root.StatementID(), *sequence, previous, newKey, *after)
	}
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys statement feed-key", 2, "%v", err)
	}
	return writeNewStatement("trumpet keys statement feed-key", *out, statement, stdout, stderr)
}

func runKeysStatementTrustee(args []string, stdout, stderr io.Writer) int {
	flags := newKeysFlagSet("trumpet keys statement trustee", keysStatementTrusteeUsage, stderr)
	rootPath := flags.String("root", "", "root statement file")
	replaceText := flags.String("replace", "", "trustee public key being replaced")
	newText := flags.String("new", "", "new trustee public key")
	out := flags.String("out", "", "statement file to create")
	sequence := flags.Uint64("sequence", 1, "key history sequence number")
	previousText := flags.String("previous", "", "preceding Statement ID (defaults to the root Statement ID at sequence 1)")

	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, "trumpet keys statement trustee", 2, "unexpected argument %q", positional[0])
	}
	if *rootPath == "" || *replaceText == "" || *newText == "" || *out == "" {
		return keysOneLineError(stderr, "trumpet keys statement trustee", 2, "--root, --replace, --new and --out are required")
	}
	root, code, ok := readRootForStatement(*rootPath, stderr, "trumpet keys statement trustee")
	if !ok {
		return code
	}
	replace, err := keys.ParsePublicKey(*replaceText)
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys statement trustee", 2, "--replace: %v", err)
	}
	newKey, err := keys.ParsePublicKey(*newText)
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys statement trustee", 2, "--new: %v", err)
	}
	previous, code, ok := statementPrevious(root, *sequence, *previousText, stderr, "trumpet keys statement trustee")
	if !ok {
		return code
	}

	statement, err := keys.NewTrusteeStatement(root.StatementID(), *sequence, previous, newKey, replace)
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys statement trustee", 2, "%v", err)
	}
	return writeNewStatement("trumpet keys statement trustee", *out, statement, stdout, stderr)
}

func runKeysStatementOperator(args []string, stdout, stderr io.Writer) int {
	flags := newKeysFlagSet("trumpet keys statement operator", keysStatementOperatorUsage, stderr)
	rootPath := flags.String("root", "", "root statement file")
	newText := flags.String("new", "", "new operator public key")
	out := flags.String("out", "", "statement file to create")
	activationText := flags.String("activation", string(keys.ActivationDelayed), "activation: delayed or immediate")
	sequence := flags.Uint64("sequence", 1, "key history sequence number")
	previousText := flags.String("previous", "", "preceding Statement ID (defaults to the root Statement ID at sequence 1)")

	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, "trumpet keys statement operator", 2, "unexpected argument %q", positional[0])
	}
	if *rootPath == "" || *newText == "" || *out == "" {
		return keysOneLineError(stderr, "trumpet keys statement operator", 2, "--root, --new and --out are required")
	}
	root, code, ok := readRootForStatement(*rootPath, stderr, "trumpet keys statement operator")
	if !ok {
		return code
	}
	newKey, err := keys.ParsePublicKey(*newText)
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys statement operator", 2, "--new: %v", err)
	}
	activation := keys.Activation(*activationText)
	if activation != keys.ActivationDelayed && activation != keys.ActivationImmediate {
		return keysOneLineError(stderr, "trumpet keys statement operator", 2, "--activation must be delayed or immediate, got %q", *activationText)
	}
	previous, code, ok := statementPrevious(root, *sequence, *previousText, stderr, "trumpet keys statement operator")
	if !ok {
		return code
	}

	statement, err := keys.NewOperatorKeyStatement(root.StatementID(), *sequence, previous, newKey, activation)
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys statement operator", 2, "%v", err)
	}
	return writeNewStatement("trumpet keys statement operator", *out, statement, stdout, stderr)
}

func runKeysStatementFreeze(args []string, stdout, stderr io.Writer) int {
	const command = "trumpet keys statement freeze"
	flags := newKeysFlagSet(command, keysStatementFreezeUsage, stderr)
	rootPath := flags.String("root", "", "root statement file")
	feedKeyText := flags.String("feed-key", "", "feed public key to freeze")
	feedAfter := flags.String("feed-after", "", "last entry of the feed key that still counts")
	operatorText := flags.String("operator", "", "operator public key to freeze")
	operatorAfter := flags.String("operator-after", "", "last entry of the operator key that still counts")
	out := flags.String("out", "", "statement file to create")
	sequence := flags.Uint64("sequence", 1, "one more than the sequence of the last good statement")
	previousText := flags.String("previous", "", "last good statement's ID (required)")

	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, command, 2, "unexpected argument %q", positional[0])
	}
	if *rootPath == "" || *out == "" {
		return keysOneLineError(stderr, command, 2, "--root and --out are required")
	}
	empty := ""
	flags.Visit(func(f *flag.Flag) {
		if f.Value.String() == "" {
			empty = f.Name
		}
	})
	if empty != "" {
		// An unset variable in a script must not leave a key out of the freeze.
		return keysOneLineError(stderr, command, 2, "--%s is empty", empty)
	}
	if *previousText == "" {
		// A freeze cuts what comes after previous, so nothing may choose it but
		// the trustee.
		return keysOneLineError(stderr, command, 2, "--previous is required: name the last good statement in key history")
	}
	if *feedKeyText == "" && *operatorText == "" {
		return keysOneLineError(stderr, command, 2, "--feed-key, --operator or both are required")
	}
	if (*feedKeyText == "") != (*feedAfter == "") || (*operatorText == "") != (*operatorAfter == "") {
		return keysOneLineError(stderr, command, 2, "--feed-key needs --feed-after, and --operator needs --operator-after")
	}
	root, code, ok := readRootForStatement(*rootPath, stderr, command)
	if !ok {
		return code
	}
	var feedKey, operator ed25519.PublicKey
	var err error
	if *feedKeyText != "" {
		if feedKey, err = keys.ParsePublicKey(*feedKeyText); err != nil {
			return keysOneLineError(stderr, command, 2, "--feed-key: %v", err)
		}
	}
	if *operatorText != "" {
		if operator, err = keys.ParsePublicKey(*operatorText); err != nil {
			return keysOneLineError(stderr, command, 2, "--operator: %v", err)
		}
	}
	previous, code, ok := statementPrevious(root, *sequence, *previousText, stderr, command)
	if !ok {
		return code
	}
	if feedKey != nil && previous == root.StatementID() {
		return keysOneLineError(stderr, command, 2, "the root statement names no feed key, so --previous must name the new-feed-key statement of the frozen key or a later one")
	}
	statement, err := keys.NewFreezeStatement(root.StatementID(), *sequence, previous, feedKey, *feedAfter, operator, *operatorAfter)
	if err != nil {
		return keysOneLineError(stderr, command, 2, "%v", err)
	}
	return writeNewStatement(command, *out, statement, stdout, stderr)
}

func runKeysStatementVeto(args []string, stdout, stderr io.Writer) int {
	const command = "trumpet keys statement veto"
	flags := newKeysFlagSet(command, keysStatementVetoUsage, stderr)
	vetoedPath := flags.String("statement", "", "statement file to veto")
	out := flags.String("out", "", "statement file to create")
	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, command, 2, "unexpected argument %q", positional[0])
	}
	if *vetoedPath == "" || *out == "" {
		return keysOneLineError(stderr, command, 2, "--statement and --out are required")
	}
	vetoed, code, ok := readStatementFile(*vetoedPath, stderr, command)
	if !ok {
		return code
	}
	if vetoed.Kind != keys.KindNewOperatorKey && vetoed.Kind != keys.KindNewTrustee {
		return keysOneLineError(stderr, command, 2, "%s cannot be vetoed; only an operator or trustee replacement can", vetoed.Kind.Name())
	}
	if vetoed.Activation == keys.ActivationImmediate {
		return keysOneLineError(stderr, command, 2, "a replacement with activation immediate cannot be vetoed")
	}
	statement, err := keys.NewVetoStatement(vetoed)
	if err != nil {
		return keysOneLineError(stderr, command, 2, "%v", err)
	}
	return writeNewStatement(command, *out, statement, stdout, stderr)
}

func runKeysSign(args []string, stdout, stderr io.Writer) int {
	flags := newKeysFlagSet("trumpet keys sign", keysSignUsage, stderr)
	keyPath := flags.String("key", "", "private key file")
	inPath := flags.String("in", "", "statement file to sign")
	outPath := flags.String("out", "", "statement file to write")
	rootPath := flags.String("root", "", "root statement file the statement must belong to")
	inPlace := flags.Bool("in-place", false, "allow replacing the input file when --in and --out name the same file")

	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 0 {
		return keysOneLineError(stderr, "trumpet keys sign", 2, "unexpected argument %q", positional[0])
	}
	if *keyPath == "" || *inPath == "" || *outPath == "" {
		return keysOneLineError(stderr, "trumpet keys sign", 2, "--key, --in and --out are required")
	}

	key, err := keys.Load(*keyPath)
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys sign", 1, "read private key: %v", err)
	}
	statement, code, ok := readStatementFile(*inPath, stderr, "trumpet keys sign")
	if !ok {
		return code
	}
	if *rootPath != "" {
		root, code, ok := readRootForStatement(*rootPath, stderr, "trumpet keys sign")
		if !ok {
			return code
		}
		if statement.Feed != root.StatementID() {
			return keysOneLineError(stderr, "trumpet keys sign", 2, "statement feed %s does not match root Statement ID %s", statement.Feed, root.StatementID())
		}
	}

	signed, err := statement.AddSignatureChecked(key)
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys sign", 1, "%v", err)
	}

	// Always show what is being signed before the write is attempted. Only
	// the public key is printed; the private key never leaves keys.Load.
	fmt.Fprintf(stdout, "signing %s (%s)\n", signed.Kind.Name(), signed.Kind)
	printStatementFields(stdout, signed, "")
	fmt.Fprintf(stdout, "signer: %s\n", key.PublicKeyText())
	printStatementSignatures(stdout, signed)

	sameFile := sameFilePath(*inPath, *outPath)
	if sameFile {
		if !*inPlace {
			return keysOneLineError(stderr, "trumpet keys sign", 1, "--in and --out are the same file; --in-place is required to replace it")
		}
	} else {
		if *inPlace {
			return keysOneLineError(stderr, "trumpet keys sign", 1, "--in-place requires --in and --out to name the same file")
		}
		if _, err := os.Stat(*outPath); err == nil {
			return keysOneLineError(stderr, "trumpet keys sign", 1, "output file %q already exists", *outPath)
		} else if !os.IsNotExist(err) {
			return keysOneLineError(stderr, "trumpet keys sign", 1, "check output file %q: %v", *outPath, err)
		}
	}

	data := signed.Encode()
	if data == nil {
		return keysOneLineError(stderr, "trumpet keys sign", 1, "statement cannot be encoded")
	}
	if err := writeSignedStatement(*outPath, data, sameFile); err != nil {
		return keysOneLineError(stderr, "trumpet keys sign", 1, "write %q: %v", *outPath, err)
	}
	fmt.Fprintf(stdout, "wrote %s\n", *outPath)
	return 0
}

func runKeysShow(args []string, stdout, stderr io.Writer) int {
	flags := newKeysFlagSet("trumpet keys show", keysShowUsage, stderr)
	rootPath := flags.String("root", "", "root statement file for the keys in force")
	feedKeyText := flags.String("feed-key", "", "feed key hint for printing the feed address")
	var earlierPaths repeatedFlag
	flags.Var(&earlierPaths, "statement", "earlier key statement file; may be repeated")
	flags.Var(&earlierPaths, "earlier", "alias for --statement")
	flags.Var(&earlierPaths, "prior", "alias for --statement")

	positional, code, ok := parseKeysFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(positional) != 1 {
		if len(positional) == 0 {
			return keysOneLineError(stderr, "trumpet keys show", 2, "a root statement or key statement file is required")
		}
		return keysOneLineError(stderr, "trumpet keys show", 2, "unexpected argument %q", positional[1])
	}
	if len(earlierPaths) > 0 && *rootPath == "" {
		return keysOneLineError(stderr, "trumpet keys show", 2, "--root is required when earlier statements are given")
	}

	data, err := os.ReadFile(positional[0])
	if err != nil {
		return keysOneLineError(stderr, "trumpet keys show", 1, "read %q: %v", positional[0], err)
	}

	var root *keys.RootStatement
	if *rootPath != "" {
		loaded, code, ok := readRootForStatement(*rootPath, stderr, "trumpet keys show")
		if !ok {
			return code
		}
		root = &loaded
	}
	var feedKey ed25519.PublicKey
	if *feedKeyText != "" {
		feedKey, err = keys.ParsePublicKey(*feedKeyText)
		if err != nil {
			return keysOneLineError(stderr, "trumpet keys show", 2, "--feed-key: %v", err)
		}
	}
	firstLine := string(data)
	if newline := strings.IndexByte(firstLine, '\n'); newline >= 0 {
		firstLine = firstLine[:newline]
	}
	if feedKey != nil && root == nil {
		// A root statement carries the root hash in its own bytes. A key
		// statement needs the root file to reconstruct an address. An
		// entry file needs neither.
		if !strings.HasPrefix(firstLine, "trumpet-root ") && !strings.HasPrefix(firstLine, "trumpet-entry ") {
			return keysOneLineError(stderr, "trumpet keys show", 2, "--feed-key requires --root for a key statement")
		}
	}
	switch {
	case strings.HasPrefix(firstLine, "trumpet-root "):
		parsed, err := keys.ParseRootStatement(data)
		if err != nil {
			return keysOneLineError(stderr, "trumpet keys show", 1, "%v", err)
		}
		if len(earlierPaths) > 0 {
			return keysOneLineError(stderr, "trumpet keys show", 2, "earlier statements apply to a key statement, not a root statement")
		}
		address := ""
		if feedKey != nil {
			address = feedAddressForRoot(parsed, feedKey)
		}
		printRootStatement(stdout, parsed, address)
		return 0

	case strings.HasPrefix(firstLine, "trumpet-statement "):
		statement, err := keys.ParseStatement(data)
		if err != nil {
			return keysOneLineError(stderr, "trumpet keys show", 1, "%v", err)
		}
		return showKeyStatement(statement, root, earlierPaths, feedKey, stdout, stderr)

	case strings.HasPrefix(firstLine, "trumpet-entry "):
		entry, err := index.ParseEntry(data)
		if err != nil {
			return keysOneLineError(stderr, "trumpet keys show", 1, "%v", err)
		}
		return showIndexEntry(entry, stdout)

	default:
		return keysOneLineError(stderr, "trumpet keys show", 1, "%q is neither a root statement nor a key statement nor an entry", positional[0])
	}
}

func showKeyStatement(statement keys.Statement, root *keys.RootStatement, earlierPaths []string, feedKey ed25519.PublicKey, stdout, stderr io.Writer) int {
	address := ""
	if root != nil {
		keySet := keySetInForce{
			operator: root.OperatorKey,
			trustees: append([]ed25519.PublicKey(nil), root.TrusteeKeys...),
		}
		var err error
		if len(earlierPaths) > 0 {
			keySet, err = resolveKeySetInForce(*root, statement.Sequence, earlierPaths)
			if err != nil {
				return keysOneLineError(stderr, "trumpet keys show", 1, "%v", err)
			}
		}
		if feedKey == nil {
			feedKey = keySet.feedKey
		}
		if feedKey != nil {
			address = feedAddressForRoot(*root, feedKey)
		}
		printStatementFields(stdout, statement, address)
		printStatementSignatures(stdout, statement)
		printThreshold(stdout, statement, *root, keySet)
		return 0
	}

	printStatementFields(stdout, statement, "")
	printStatementSignatures(stdout, statement)
	return 0
}

// keySetInForce is the small part of key history that offline inspection
// needs: the keys that can authorize the statement being shown. It is not the
// client's key set resolver and applies no clocks or timers.
type keySetInForce struct {
	operator        ed25519.PublicKey
	trustees        []ed25519.PublicKey
	feedKey         ed25519.PublicKey
	operatorPending bool
}

func resolveKeySetInForce(root keys.RootStatement, targetSequence uint64, paths []string) (keySetInForce, error) {
	keySet := keySetInForce{
		operator: append(ed25519.PublicKey(nil), root.OperatorKey...),
		trustees: append([]ed25519.PublicKey(nil), root.TrusteeKeys...),
	}
	statements := make([]keys.Statement, 0, len(paths))
	for _, path := range paths {
		statement, err := readStatementForShow(path)
		if err != nil {
			return keySet, err
		}
		if statement.Kind.Side() {
			// It takes no place in key history and names no new key.
			continue
		}
		if statement.Sequence >= targetSequence {
			return keySet, fmt.Errorf("earlier statement %q has sequence %d, which is not earlier than %d", path, statement.Sequence, targetSequence)
		}
		statements = append(statements, statement)
	}
	sort.SliceStable(statements, func(i, j int) bool {
		return statements[i].Sequence < statements[j].Sequence
	})

	rootID := root.StatementID()
	previousID := rootID
	expectedSequence := uint64(1)
	for _, statement := range statements {
		if statement.Feed != rootID {
			return keySet, fmt.Errorf("earlier statement sequence %d is for feed %s, not %s", statement.Sequence, statement.Feed, rootID)
		}
		if statement.Sequence != expectedSequence {
			return keySet, fmt.Errorf("earlier statements are not gapless: got sequence %d, want %d", statement.Sequence, expectedSequence)
		}
		if statement.Previous != previousID {
			return keySet, fmt.Errorf("earlier statement sequence %d has previous %s, want %s", statement.Sequence, statement.Previous, previousID)
		}
		authorization, err := statement.Authorize(keySet.operator, keySet.trustees)
		if err != nil {
			return keySet, fmt.Errorf("earlier statement sequence %d is not authorised: %v", statement.Sequence, err)
		}

		switch statement.Kind {
		case keys.KindNewFeedKey:
			keySet.feedKey = append(ed25519.PublicKey(nil), statement.FeedKey...)
		case keys.KindNewTrustee:
			index := trusteeIndex(keySet.trustees, statement.Replaces)
			if index < 0 {
				return keySet, fmt.Errorf("earlier statement sequence %d replaces a key that is not a current trustee", statement.Sequence)
			}
			for i, trustee := range keySet.trustees {
				if i != index && string(trustee) == string(statement.Trustee) {
					return keySet, fmt.Errorf("earlier statement sequence %d names a trustee key that is already in the set", statement.Sequence)
				}
			}
			keySet.trustees[index] = append(ed25519.PublicKey(nil), statement.Trustee...)
		case keys.KindNewOperatorKey:
			if authorization.Threshold == keys.TrusteeThresholdImmediate {
				keySet.operator = append(ed25519.PublicKey(nil), statement.Operator...)
				keySet.operatorPending = false
			} else {
				// A delayed succession needs a first-seen time and 30 days.
				// Offline show has neither, so it must not treat the new
				// operator as already in force.
				keySet.operatorPending = true
			}
		}
		previousID = statement.StatementID()
		expectedSequence++
	}
	return keySet, nil
}

func trusteeIndex(trustees []ed25519.PublicKey, wanted ed25519.PublicKey) int {
	for i, trustee := range trustees {
		if string(trustee) == string(wanted) {
			return i
		}
	}
	return -1
}

func printThreshold(w io.Writer, statement keys.Statement, root keys.RootStatement, keySet keySetInForce) {
	if statement.Feed != root.StatementID() {
		fmt.Fprintln(w, "threshold: not met (statement is for another feed)")
		return
	}
	authorization, err := statement.Authorize(keySet.operator, keySet.trustees)
	if err != nil {
		reason := authorization.Reason
		if reason == "" {
			reason = err.Error()
		}
		fmt.Fprintf(w, "threshold: not met (%s)\n", reason)
		return
	}

	detail := ""
	switch statement.Kind {
	case keys.KindNewFeedKey, keys.KindVeto:
		detail = "operator key"
	case keys.KindFreeze:
		detail = fmt.Sprintf("%d trustee signatures, need %d", authorization.TrusteeSignatures, authorization.RequiredTrustees)
	case keys.KindNewTrustee:
		detail = fmt.Sprintf("%d trustee signatures, need %d", authorization.TrusteeSignatures, authorization.RequiredTrustees)
	case keys.KindNewOperatorKey:
		detail = authorization.Threshold
		if len(keySet.trustees) != keys.RootTrusteeCount {
			detail = fmt.Sprintf("%d trustee signatures, need %d", authorization.TrusteeSignatures, authorization.RequiredTrustees)
		}
	}
	if detail == "" {
		fmt.Fprintln(w, "threshold: met")
	} else {
		fmt.Fprintf(w, "threshold: met (%s)\n", detail)
	}
	if keySet.operatorPending {
		fmt.Fprintln(w, "note: an earlier delayed operator succession is not applied offline; its 30-day timer needs a first-seen time")
	}
}

func printRootStatement(w io.Writer, root keys.RootStatement, address string) {
	fmt.Fprintln(w, "kind: root statement")
	fmt.Fprintf(w, "statement id: %s\n", root.StatementID())
	if address != "" {
		fmt.Fprintf(w, "feed address: %s\n", address)
	} else {
		fmt.Fprintf(w, "feed address: not derivable without a feed key hint (root Statement ID %s)\n", root.StatementID())
	}
	for i, trustee := range root.TrusteeKeys {
		fmt.Fprintf(w, "trustee %d: %s\n", i+1, keys.EncodePublicKey(trustee))
	}
	fmt.Fprintf(w, "operator key: %s\n", keys.EncodePublicKey(root.OperatorKey))
	fmt.Fprintf(w, "class: %s\n", root.Class)
	fmt.Fprintf(w, "content policy: %s\n", root.PolicyHashText())
	if root.IsFork() {
		fmt.Fprintf(w, "fork of %s at entry %s\n", root.Adoption.Feed, root.Adoption.Cutoff)
	}
	fmt.Fprintln(w, "signatures: none (a root statement is unsigned)")
}

func printStatementFields(w io.Writer, statement keys.Statement, address string) {
	fmt.Fprintf(w, "kind: %s (%s)\n", statement.Kind, statement.Kind.Name())
	fmt.Fprintf(w, "statement id: %s\n", statement.StatementID())
	fmt.Fprintf(w, "feed: %s\n", statement.Feed)
	if address != "" {
		fmt.Fprintf(w, "feed address: %s\n", address)
	} else {
		fmt.Fprintf(w, "feed address: not derivable from this file alone (root Statement ID %s)\n", statement.Feed)
	}
	fmt.Fprintf(w, "sequence: %d\n", statement.Sequence)
	fmt.Fprintf(w, "previous: %s\n", statement.Previous)
	switch statement.Kind {
	case keys.KindNewFeedKey:
		fmt.Fprintf(w, "feed key: %s\n", keys.EncodePublicKey(statement.FeedKey))
		if statement.After != "" {
			fmt.Fprintf(w, "after: %s\n", statement.After)
		}
	case keys.KindNewTrustee:
		fmt.Fprintf(w, "trustee: %s\n", keys.EncodePublicKey(statement.Trustee))
		fmt.Fprintf(w, "replaces: %s\n", keys.EncodePublicKey(statement.Replaces))
	case keys.KindNewOperatorKey:
		fmt.Fprintf(w, "operator key: %s\n", keys.EncodePublicKey(statement.Operator))
		fmt.Fprintf(w, "activation: %s\n", statement.Activation)
	case keys.KindFreeze:
		if statement.FeedKey != nil {
			fmt.Fprintf(w, "feed key: %s\n", keys.EncodePublicKey(statement.FeedKey))
			fmt.Fprintf(w, "feed after: %s\n", statement.FeedAfter)
		}
		if statement.Operator != nil {
			fmt.Fprintf(w, "operator key: %s\n", keys.EncodePublicKey(statement.Operator))
			fmt.Fprintf(w, "operator after: %s\n", statement.OperatorAfter)
		}
		fmt.Fprintln(w, "meaning: this freeze counts once more than half of the trustees have signed it, and only if the root statement and the key statements up to the previous one named here name every key in it; otherwise it does nothing. Every client that sees it then ignores at once all entries that the named key signed after the entry given with it. Nothing can undo or veto it, and it erases nothing.")
		if statement.FeedKey != nil {
			fmt.Fprintln(w, "meaning: once it counts, clients also refuse every new index under this feed key, until an operator key that is not frozen names another one.")
		}
		if statement.Operator != nil {
			fmt.Fprintln(w, "meaning: once it counts, deletes that this operator key signed after that entry are undone, and a new-feed-key statement that it signed for a place after the previous statement named here has no effect.")
		}
	}
	for _, field := range statement.ExtraFields {
		fmt.Fprintf(w, "%s: %s\n", field.Name, field.Value)
	}
}

func printStatementSignatures(w io.Writer, statement keys.Statement) {
	if len(statement.Signatures) == 0 {
		fmt.Fprintln(w, "signatures: none")
		return
	}
	body := statement.SignedBytes()
	for _, signature := range statement.Signatures {
		valid := signature.Err == nil &&
			len(signature.Signer) == keys.PublicKeySize &&
			len(signature.Bytes) == keys.SignatureSize &&
			keys.Verify(signature.Signer, body, signature.Bytes)
		status := "INVALID"
		if valid {
			status = "valid"
		}
		if len(signature.Signer) == keys.PublicKeySize {
			fmt.Fprintf(w, "signature %s: %s\n", keys.EncodePublicKey(signature.Signer), status)
		} else {
			fmt.Fprintf(w, "signature: %s\n", status)
		}
	}
}

func newKeysFlagSet(name, usage string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {
		fmt.Fprint(stderr, usage)
	}
	return flags
}

// parseKeysFlags parses flags before and after a positional argument. The
// standard flag package stops at the first positional argument; accepting
// both orders keeps `trumpet keys show <file> --root <root>` and
// `trumpet keys show --root <root> <file>` equivalent.
func parseKeysFlags(flags *flag.FlagSet, args []string, stderr io.Writer) ([]string, int, bool) {
	var positional []string
	for {
		usage := flags.Usage
		flags.Usage = func() {}
		err := flags.Parse(args)
		flags.Usage = usage
		if err != nil {
			if errors.Is(err, flag.ErrHelp) {
				if usage != nil {
					usage()
				}
				return nil, 0, false
			}
			fmt.Fprintf(stderr, "%s: %v\n", flags.Name(), err)
			return nil, 2, false
		}
		rest := flags.Args()
		if len(rest) == 0 {
			return positional, 0, true
		}
		positional = append(positional, rest[0])
		args = rest[1:]
		if len(args) == 0 {
			return positional, 0, true
		}
	}
}

func readRootForStatement(path string, stderr io.Writer, command string) (keys.RootStatement, int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return keys.RootStatement{}, keysOneLineError(stderr, command, 1, "read root %q: %v", path, err), false
	}
	root, err := keys.ParseRootStatement(data)
	if err != nil {
		return keys.RootStatement{}, keysOneLineError(stderr, command, 1, "root %q: %v", path, err), false
	}
	return root, 0, true
}

func readStatementFile(path string, stderr io.Writer, command string) (keys.Statement, int, bool) {
	statement, err := readStatementForShow(path)
	if err != nil {
		return keys.Statement{}, keysOneLineError(stderr, command, 1, "%v", err), false
	}
	return statement, 0, true
}

func readStatementForShow(path string) (keys.Statement, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return keys.Statement{}, fmt.Errorf("read statement %q: %w", path, err)
	}
	statement, err := keys.ParseStatement(data)
	if err != nil {
		return keys.Statement{}, fmt.Errorf("statement %q: %w", path, err)
	}
	return statement, nil
}

func statementPrevious(root keys.RootStatement, sequence uint64, previous string, stderr io.Writer, command string) (string, int, bool) {
	rootID := root.StatementID()
	if sequence == 0 {
		return "", keysOneLineError(stderr, command, 2, "--sequence must be at least 1"), false
	}
	if previous == "" {
		if sequence != 1 {
			return "", keysOneLineError(stderr, command, 2, "--previous is required for sequence %d", sequence), false
		}
		return rootID, 0, true
	}
	if sequence == 1 && previous != rootID {
		return "", keysOneLineError(stderr, command, 2, "sequence 1 must name the root Statement ID %s as previous", rootID), false
	}
	return previous, 0, true
}

func writeNewStatement(command, path string, statement keys.Statement, stdout, stderr io.Writer) int {
	data := statement.Encode()
	if data == nil {
		return keysOneLineError(stderr, command, 1, "statement cannot be encoded")
	}
	if err := writeNewRootFile(path, data); err != nil {
		return keysOneLineError(stderr, command, 1, "write %q: %v", path, err)
	}
	printStatementFields(stdout, statement, "")
	fmt.Fprintln(stdout, "signatures: none")
	fmt.Fprintf(stdout, "wrote %s\n", path)
	return 0
}

func writeSignedStatement(path string, data []byte, inPlace bool) error {
	if !inPlace {
		return writeNewRootFile(path, data)
	}
	return os.WriteFile(path, data, 0o600)
}

func sameFilePath(first, second string) bool {
	if filepath.Clean(first) == filepath.Clean(second) {
		return true
	}
	firstInfo, err := os.Stat(first)
	if err != nil {
		return false
	}
	secondInfo, err := os.Stat(second)
	if err != nil {
		return false
	}
	return os.SameFile(firstInfo, secondInfo)
}

func feedAddressForRoot(root keys.RootStatement, feedKey ed25519.PublicKey) string {
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey)
	if err != nil {
		return ""
	}
	text, err := address.Text()
	if err != nil {
		return ""
	}
	return text
}

func keysOneLineError(stderr io.Writer, command string, code int, format string, args ...any) int {
	fmt.Fprintf(stderr, command+": "+format+"\n", args...)
	return code
}
