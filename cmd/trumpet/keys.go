package main

import (
	"flag"
	"fmt"
	"io"

	"github.com/TheHRP/trumpet/internal/keys"
)

const keysUsage = `usage: trumpet keys <command> [flags]

commands:
  new --out <file>   create a private key file and print its public key
`

func runKeys(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, keysUsage)
		return 2
	}

	switch args[0] {
	case "new":
		return runKeysNew(args[1:], stdout, stderr)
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
