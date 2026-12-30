package service

import (
	"os"
	"path/filepath"

	"github.com/shirou/gopsutil/v4/net"
)

// virtualNetDir lists the interfaces that exist only inside the system: the
// loopback, tunnels, bridges and the ones made for containers.
const virtualNetDir = "/sys/devices/virtual/net"

// serverTraffic is what went through the real network cards since boot.
//
// Adding up every interface counts too much: programs talking to each other on
// the loopback never leave the server, and what goes through a private tunnel is
// already counted once on the card that carries it.
func serverTraffic() (sent, recv uint64, err error) {
	sent, recv, _, err = serverTrafficRough()
	return sent, recv, err
}

// serverTrafficRough also says when there was no real card to go by.
func serverTrafficRough() (sent, recv uint64, rough bool, err error) {
	stats, err := net.IOCounters(true)
	if err != nil {
		return 0, 0, false, err
	}
	rough = true
	sent, recv = sumTraffic(stats, func(name string) bool {
		_, err := os.Stat(filepath.Join(virtualNetDir, name))
		rough = rough && err == nil
		return err == nil
	})
	return sent, recv, rough, nil
}

// sumTraffic adds up the interfaces that are not virtual. Some rented servers
// (LXC, OpenVZ) have no real card at all: there everything but the loopback counts.
func sumTraffic(stats []net.IOCountersStat, virtual func(name string) bool) (sent, recv uint64) {
	var allSent, allRecv uint64
	real := false
	for _, s := range stats {
		if s.Name == "lo" {
			continue
		}
		allSent += s.BytesSent
		allRecv += s.BytesRecv
		if virtual(s.Name) {
			continue
		}
		real = true
		sent += s.BytesSent
		recv += s.BytesRecv
	}
	if !real {
		return allSent, allRecv
	}
	return sent, recv
}
