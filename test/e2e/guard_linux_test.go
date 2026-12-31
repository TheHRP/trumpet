//go:build e2e

package e2e

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const guardName = "a network namespace whose only interface is lo; the kernel counts every send to another address as OutNoRoutes"

// isolate runs this test binary again in a network namespace of its own, where
// loopback is the only interface. It returns the exit code of that run.
func isolate() (int, error) {
	command := exec.Command(os.Args[0], os.Args[1:]...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	command.Env = append(os.Environ(), isolatedEnv+"=1")
	command.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	if err := command.Run(); command.ProcessState == nil {
		return 1, fmt.Errorf("start a network namespace: %w (on Ubuntu 24.04, run: sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0)", err)
	}
	return command.ProcessState.ExitCode(), nil
}

// openGuard brings loopback up, and proves that the guard sees a connection to
// another address before anything relies on it.
func openGuard() error {
	if output, err := exec.Command("ip", "link", "set", "lo", "up").CombinedOutput(); err != nil {
		return fmt.Errorf("bring loopback up: %w: %s", err, output)
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, found := range interfaces {
		// The kernel may add tunnel devices. They are down and have no address.
		if addresses, _ := found.Addrs(); found.Name != "lo" && (found.Flags&net.FlagUp != 0 || len(addresses) > 0) {
			return fmt.Errorf("the namespace has another interface in use: %s", found.Name)
		}
	}
	for _, network := range []string{"tcp4", "udp4", "tcp6"} {
		address := "192.0.2.1:9" // reserved for documentation
		if network == "tcp6" {
			address = "[2001:db8::1]:9"
		}
		before, err := escapes()
		if err != nil {
			return err
		}
		if conn, err := net.Dial(network, address); err == nil {
			conn.Close()
			return fmt.Errorf("%s reached %s from inside the namespace", network, address)
		} else if network == "tcp6" && !strings.Contains(err.Error(), "unreachable") {
			continue // no IPv6 here at all
		}
		if after, err := escapes(); err != nil || after <= before {
			return fmt.Errorf("the kernel did not count a %s connection to %s (%v)", network, address, err)
		}
	}
	return nil
}

// escapes returns how many times a process of this namespace tried to reach an
// address that is not on loopback.
func escapes() (total uint64, err error) {
	contents, err := os.ReadFile("/proc/net/snmp")
	if err != nil {
		return 0, err
	}
	lines := strings.Split(string(contents), "\n")
	found := false
	for i := 0; i+1 < len(lines); i++ {
		names, values := strings.Fields(lines[i]), strings.Fields(lines[i+1])
		if len(names) == 0 || names[0] != "Ip:" || len(names) != len(values) {
			continue
		}
		for j, name := range names {
			if name == "OutNoRoutes" {
				var count uint64
				if _, err := fmt.Sscan(values[j], &count); err != nil {
					return 0, err
				}
				total, found = total+count, true
			}
		}
		break
	}
	if !found {
		return 0, fmt.Errorf("/proc/net/snmp has no OutNoRoutes")
	}
	contents, err = os.ReadFile("/proc/net/snmp6")
	if os.IsNotExist(err) {
		return total, nil
	}
	for line := range strings.Lines(string(contents)) {
		var count uint64
		if n, _ := fmt.Sscanf(line, "Ip6OutNoRoutes %d", &count); n == 1 {
			total += count
		}
	}
	return total, err
}

// confined adds nothing: the namespace holds every process.
func confined(name string, args []string) (string, []string) { return name, args }
