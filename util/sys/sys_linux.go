//go:build linux
// +build linux

package sys

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
)

var SIGUSR1 = syscall.SIGUSR1

// countSockets counts the lines of one of the kernel's lists that say yes. The
// lists also hold what waits for connections, what was closed a minute ago and
// what only talks within this machine; none of that is an open connection.
func countSockets(name string, yes func(localPort, remotePort uint16, state string) bool) (int, error) {
	file, err := os.Open(HostProc("net", name))
	if err != nil {
		return 0, err
	}
	defer file.Close()
	n := 0
	lines := bufio.NewScanner(file)
	lines.Scan() // the headings
	for lines.Scan() {
		f := strings.Fields(lines.Text())
		if len(f) < 4 {
			continue
		}
		from, a, ok1 := strings.Cut(f[1], ":")
		to, b, ok2 := strings.Cut(f[2], ":")
		if !ok1 || !ok2 || isLoopback(from) || isLoopback(to) {
			continue
		}
		p, err1 := strconv.ParseUint(a, 16, 16)
		q, err2 := strconv.ParseUint(b, 16, 16)
		if err1 == nil && err2 == nil && yes(uint16(p), uint16(q), f[3]) {
			n++
		}
	}
	return n, lines.Err()
}

// isLoopback reads an address as the kernel writes it: groups of four bytes,
// the last byte of each first.
func isLoopback(hex string) bool {
	switch len(hex) {
	case 8:
		return strings.HasSuffix(hex, "7F")
	case 32:
		return hex == "00000000000000000000000001000000" || strings.HasPrefix(hex, "0000000000000000FFFF0000") && strings.HasSuffix(hex, "7F")
	}
	return false
}

// both adds the counts of IPv4 and IPv6; a machine may have no IPv6.
func both(name string, yes func(localPort, remotePort uint16, state string) bool) (int, error) {
	n, err := countSockets(name, yes)
	if err != nil {
		return n, err
	}
	m, _ := countSockets(name+"6", yes)
	return n + m, nil
}

// GetTCPCount counts the open TCP connections with other machines.
func GetTCPCount() (int, error) {
	return both("tcp", func(_, _ uint16, state string) bool { return state == "01" })
}

// GetUDPCount counts the UDP exchanges with other machines. UDP knows no open
// or closed: a socket counts if it is tied to somebody or was opened to ask.
func GetUDPCount() (int, error) {
	return both("udp", func(local, remote uint16, _ string) bool { return remote != 0 || local >= 32768 })
}
