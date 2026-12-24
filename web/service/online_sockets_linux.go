package service

import (
	"errors"
	"net"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// busyAddresses returns the remote addresses that exchanged data with one of
// the ports during the last four seconds.
func busyAddresses(ports map[uint16]bool) map[string]bool {
	out := map[string]bool{}
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		l, err := netlink.SocketDiagTCPInfo(family)
		if err != nil {
			continue
		}
		for _, s := range l {
			if s.InetDiagMsg == nil || s.TCPInfo == nil || s.TCPInfo.State != 1 || !ports[s.InetDiagMsg.ID.SourcePort] {
				continue // 1: established
			}
			if min(s.TCPInfo.Last_data_sent, s.TCPInfo.Last_data_recv) > 4000 {
				continue
			}
			ip := s.InetDiagMsg.ID.Destination
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			}
			out[ip.String()] = true
		}
	}
	return out
}

// closeConnections ends the connections from these addresses to the ports and
// marks the addresses it found any of.
func closeConnections(from map[string]bool, ports map[uint16]bool) error {
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		l, err := netlink.SocketDiagTCPInfo(family)
		if err != nil {
			return err
		}
		for _, s := range l {
			if s.InetDiagMsg == nil || s.TCPInfo == nil || s.TCPInfo.State != 1 || !ports[s.InetDiagMsg.ID.SourcePort] {
				continue
			}
			id := s.InetDiagMsg.ID
			ip := id.Destination
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			}
			if _, ok := from[ip.String()]; !ok {
				continue
			}
			err := netlink.SocketDestroy(&net.TCPAddr{IP: id.Source, Port: int(id.SourcePort)}, &net.TCPAddr{IP: ip, Port: int(id.DestinationPort)})
			if err != nil && !errors.Is(err, unix.ENOENT) { // gone meanwhile is fine too
				return err
			}
			from[ip.String()] = true
		}
	}
	return nil
}
