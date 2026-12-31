package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

const keysUsage = `usage: trumpet keys <command> [flags]

commands:
  new --out <file>
      create a private key file and print its public key
  root --trustee <pub> --trustee <pub> --trustee <pub> --trustee <pub> --trustee <pub> --operator <pub> --feed-key <pub> --class <class> --policy <file> --out <file>
      create a root statement and print its feed address
  statement feed-key --root <root file> --new <pub> --out <file> [--sequence <n>] [--previous <Statement ID>] [--after <entry hash>]
      create an unsigned new-feed-key statement
  statement trustee --root <root file> --replace <old pub> --new <pub> --out <file> [--sequence <n>] [--previous <Statement ID>]
      create an unsigned new-trustee statement
  statement operator --root <root file> --new <pub> --out <file> [--activation delayed|immediate] [--sequence <n>] [--previous <Statement ID>]
      create an unsigned new-operator-key statement
  statement freeze --root <root file> --out <file> [--feed-key <pub> --feed-after <entry hash>] [--operator <pub> --operator-after <entry hash>] [--sequence <n>] [--previous <Statement ID>]
      create an unsigned freeze of the feed key, the operator key or both
  statement veto --statement <statement file> --out <file>
      create an unsigned veto of a waiting operator or trustee replacement
  sign --key <private key file> --in <statement> --out <statement> [--root <root file>] [--in-place]
      add one signature to a key statement
  item --key <private key file> --in <signed statement> --out <item file>
      write the ready-to-put DHT item (.dht-item) for one signer of a key statement
  entry retire|delete --dataset <dataset ID> --head <file> --key <operator key file> --out <file> [--previous <entry file>]...
      sign an operator retire or delete entry offline
  entry void --entry <entry hash> --head <file> --key <operator key file> --out <file> [--previous <entry file>]...
      sign an operator void entry offline
  show [--root <root file>] [--statement <earlier statement>]... [--feed-key <pub>] <file>
      print a root statement, key statement or entry in plain words
`

type repeatedFlag []string

func (f *repeatedFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *repeatedFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}

func runKeys(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, keysUsage)
		return 2
	}

	switch args[0] {
	case "new":
		return runKeysNew(args[1:], stdout, stderr)
	case "root":
		return runKeysRoot(args[1:], stdout, stderr)
	case "statement":
		return runKeysStatement(args[1:], stdout, stderr)
	case "sign":
		return runKeysSign(args[1:], stdout, stderr)
	case "item":
		return runKeysItem(args[1:], time.Now(), stdout, stderr)
	case "entry":
		return runKeysEntry(args[1:], stdout, stderr)
	case "show":
		return runKeysShow(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "trumpet keys: unknown command %q\n\n", args[0])
		fmt.Fprint(stderr, keysUsage)
		return 2
	}
}

func runKeysNew(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("trumpet keys new", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: trumpet keys new --out <file>")
		flags.PrintDefaults()
	}

	out := flags.String("out", "", "private key file to create")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *out == "" {
		fmt.Fprintln(stderr, "trumpet keys new: --out is required")
		flags.Usage()
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "trumpet keys new: unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
		return 2
	}

	key, err := keys.Generate()
	if err != nil {
		fmt.Fprintf(stderr, "trumpet keys new: %v\n", err)
		return 1
	}
	if err := key.Save(*out); err != nil {
		fmt.Fprintf(stderr, "trumpet keys new: write %q: %v\n", *out, err)
		return 1
	}
	if !keys.FileModesSupported() {
		fmt.Fprintln(stderr, "trumpet keys new: warning: this operating system cannot enforce an owner-only file mode")
	}

	fmt.Fprintln(stdout, key.PublicKeyText())
	return 0
}

func runKeysRoot(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("trumpet keys root", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: trumpet keys root --trustee <pub> --trustee <pub> --trustee <pub> --trustee <pub> --trustee <pub> --operator <pub> --feed-key <pub> --class <class> --policy <file> --out <file>")
		flags.PrintDefaults()
	}

	var trusteeTexts repeatedFlag
	flags.Var(&trusteeTexts, "trustee", "trustee public key; give this flag exactly five times")
	operatorText := flags.String("operator", "", "operator public key")
	feedKeyText := flags.String("feed-key", "", "feed key public key for the address's feed key hint")
	class := flags.String("class", "", "feed class")
	policyPath := flags.String("policy", "", "content policy file whose exact bytes are hashed")
	out := flags.String("out", "", "root statement file to create")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if len(trusteeTexts) != keys.RootTrusteeCount {
		fmt.Fprintf(stderr, "trumpet keys root: --trustee must be given exactly five times, got %d\n", len(trusteeTexts))
		flags.Usage()
		return 2
	}
	required := []struct {
		name  string
		value string
	}{
		{"--operator", *operatorText},
		{"--feed-key", *feedKeyText},
		{"--class", *class},
		{"--policy", *policyPath},
		{"--out", *out},
	}
	for _, field := range required {
		if field.value == "" {
			fmt.Fprintf(stderr, "trumpet keys root: %s is required\n", field.name)
			flags.Usage()
			return 2
		}
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "trumpet keys root: unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
		return 2
	}

	trusteeKeys := make([]ed25519.PublicKey, keys.RootTrusteeCount)
	for i, text := range trusteeTexts {
		trustee, err := keys.ParsePublicKey(text)
		if err != nil {
			fmt.Fprintf(stderr, "trumpet keys root: --trustee %d: %v\n", i+1, err)
			return 2
		}
		trusteeKeys[i] = trustee
	}
	operatorKey, err := keys.ParsePublicKey(*operatorText)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet keys root: --operator: %v\n", err)
		return 2
	}
	feedKey, err := keys.ParsePublicKey(*feedKeyText)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet keys root: --feed-key: %v\n", err)
		return 2
	}

	policyBytes, err := os.ReadFile(*policyPath)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet keys root: read policy %q: %v\n", *policyPath, err)
		return 1
	}
	policyHash := sha256.Sum256(policyBytes)
	root, err := keys.NewRootStatement(trusteeKeys, operatorKey, *class, policyHash[:])
	if err != nil {
		fmt.Fprintf(stderr, "trumpet keys root: %v\n", err)
		return 2
	}
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey)
	if err != nil {
		fmt.Fprintf(stderr, "trumpet keys root: %v\n", err)
		return 2
	}
	if err := writeNewRootFile(*out, root.Bytes()); err != nil {
		fmt.Fprintf(stderr, "trumpet keys root: write %q: %v\n", *out, err)
		return 1
	}

	fmt.Fprintln(stdout, address.String())
	fmt.Fprintf(stdout, "class: %s\n", root.Class)
	fmt.Fprintf(stdout, "policy: %s\n", root.PolicyHashText())
	return 0
}

func writeNewRootFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	// The archive chose this output path, so a failed write must not lead the
	// client to delete it or any other path outside the data directory. The
	// file is already exclusive and new; leave it for the archive to inspect.
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
