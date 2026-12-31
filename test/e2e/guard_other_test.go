//go:build e2e && !linux

package e2e

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// ponytail: outside Linux the guard only blocks. The test cannot see a blocked
// attempt; CI runs on Linux, where it can.
const guardName = "sandbox-exec, which refuses every address but localhost; a refused attempt is not counted here, only on Linux"

const sandboxProfile = `(version 1)
(allow default)
(deny network*)
(allow network-bind network-inbound (local ip "localhost:*"))
(allow network-outbound (remote ip "localhost:*"))`

func isolate() (int, error) { panic("not used outside Linux") }

// openGuard proves that the sandbox refuses an address outside this computer.
func openGuard() error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("there is no guard against public network use on %s; run this test on Linux or macOS", runtime.GOOS)
	}
	for _, protocol := range []string{"-vz", "-vuz"} {
		// The address is reserved for documentation, so nobody is there.
		name, args := confined("/usr/bin/nc", []string{protocol, "-w", "2", "192.0.2.1", "9"})
		output, err := exec.Command(name, args...).CombinedOutput()
		if err == nil || !strings.Contains(string(output), "Operation not permitted") {
			return fmt.Errorf("the sandbox did not refuse nc %s 192.0.2.1 9: %v: %s", protocol, err, output)
		}
	}
	return nil
}

func escapes() (uint64, error) { return 0, nil }

func confined(name string, args []string) (string, []string) {
	return "/usr/bin/sandbox-exec", append([]string{"-p", sandboxProfile, name}, args...)
}
