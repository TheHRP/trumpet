// Command trumpet is the one binary. No command is implemented yet.
package main

import (
	"fmt"
	"io"
	"os"
)

const usage = `usage: trumpet <command> [flags]

commands: follow, drop, publish, retrieve, survey, rebuild, keys
`

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run returns the process exit code.
func run(args []string, stderr io.Writer) int {
	fmt.Fprint(stderr, usage)
	if len(args) > 0 {
		fmt.Fprintf(stderr, "\ntrumpet: %q is not implemented yet\n", args[0])
	}
	return 2
}
