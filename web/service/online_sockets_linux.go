package service

import (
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
