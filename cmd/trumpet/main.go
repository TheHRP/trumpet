// Command trumpet is the one binary. No command is implemented yet.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/TheHRP/trumpet/internal/swarm"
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
	// TOOT-17 and TOOT-16: keep anacrolix/dht and anacrolix/torrent linked into
	// the binary so make cross proves that both dependencies build and link
	// for every target. The BitTorrent anchor is removed when internal/swarm
	// grows its torrent interface.
	if !swarm.Linked() || !spike.Linked() {
		fmt.Fprintln(stderr, "trumpet: swarm libraries failed to link")
		return 1
	}
	fmt.Fprint(stderr, usage)
	if len(args) > 0 {
		fmt.Fprintf(stderr, "\ntrumpet: %q is not implemented yet\n", args[0])
	}
	return 2
}
