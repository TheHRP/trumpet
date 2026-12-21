// Command trumpet is the one binary. No command is implemented yet.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/TheHRP/trumpet/internal/swarm/spike"
)

const usage = `usage: trumpet <command> [flags]

commands: follow, drop, publish, retrieve, survey, rebuild, keys
`

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run returns the process exit code.
func run(args []string, stderr io.Writer) int {
	// TOOT-15: keep anacrolix/dht linked into the binary so make cross proves
	// that the dependency builds and links for every target. Removed when
	// internal/swarm gets its real interface.
	if !spike.Linked() {
		fmt.Fprintln(stderr, "trumpet: DHT library failed to link")
		return 1
	}
	fmt.Fprint(stderr, usage)
	if len(args) > 0 {
		fmt.Fprintf(stderr, "\ntrumpet: %q is not implemented yet\n", args[0])
	}
	return 2
}
