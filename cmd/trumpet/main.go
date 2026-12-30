// Command trumpet is the one binary.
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
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	switch args[0] {
	case "drop":
		return runDrop(args[1:], stdout, stderr)
	case "follow":
		return runFollow(args[1:], stdout, stderr)
	case "keys":
		return runKeys(args[1:], stdout, stderr)
	case "publish":
		return runPublish(args[1:], stdout, stderr)
	case "rebuild":
		return runRebuild(args[1:], stdout, stderr)
	case "retrieve":
		return runRetrieve(args[1:], stdout, stderr)
	case "survey":
		return runSurvey(args[1:], stdout, stderr)
	default:
		fmt.Fprint(stderr, usage)
		fmt.Fprintf(stderr, "\ntrumpet: %q is not implemented yet\n", args[0])
		return 2
	}
}
