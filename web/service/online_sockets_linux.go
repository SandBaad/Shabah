package service

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"

	"github.com/alireza0/x-ui/logger"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// readSockets looks at the TCP connections to the ports, by remote address.
// ok is false where the kernel does not tell.
func readSockets(ports map[uint16]bool) (view map[string]peerSockets, ok bool) {
	view = map[string]peerSockets{}
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		l, err := netlink.SocketDiagTCPInfo(family)
		if err != nil {
			continue
		}
		ok = true
		for _, s := range l {
			if s.InetDiagMsg == nil || s.TCPInfo == nil || !ports[s.InetDiagMsg.ID.SourcePort] {
				continue
			}
			ip := s.InetDiagMsg.ID.Destination
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			}
			p := view[ip.String()]
			switch s.TCPInfo.State {
			case 1: // established
				p.open = true
				p.busy = p.busy || min(s.TCPInfo.Last_data_sent, s.TCPInfo.Last_data_recv) <= 4000
			case 4, 11: // we ended it, and the other side has not even confirmed that
				p.lost = true
			case 10: // listening
				continue
			}
			view[ip.String()] = p
		}
	}
	return view, ok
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

// tcpLooks lists the connections to the ports, with how each is doing. Packets
// are counted the way a filter in the middle would: both directions, with the
// handshake and bare acknowledgements, without those that got lost.
func tcpLooks(ports map[uint16]bool) ([]connLook, error) {
	var out []connLook
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		l, err := netlink.SocketDiagTCPInfo(family)
		if err != nil {
			return nil, err
		}
		for _, s := range l {
			// 1: established, 4: we have ended it and the other side has not said so yet
			if s.InetDiagMsg == nil || s.TCPInfo == nil || s.TCPInfo.State != 1 && s.TCPInfo.State != 4 || !ports[s.InetDiagMsg.ID.SourcePort] {
				continue
			}
			from, ok := netip.AddrFromSlice(s.InetDiagMsg.ID.Destination)
			if from = from.Unmap(); !ok || from.IsLoopback() {
				continue
			}
			i, id := s.TCPInfo, s.InetDiagMsg.ID
			out = append(out, connLook{id: uint64(id.Cookie[1])<<32 | uint64(id.Cookie[0]), from: from, alive: i.State == 1, backoff: i.Backoff, unacked: i.Unacked + min(i.Notsent_bytes, 1), // a stuck one may hold it all back
				received: i.Bytes_received, acked: i.Bytes_acked, packets: int(i.Segs_in + i.Delivered + i.Segs_out - min(i.Segs_out, i.Data_segs_out))})
		}
	}
	return out, nil
}

// tcpEnds passes on every TCP connection the kernel closes, with its last
// numbers, until ctx ends. It reports false where the kernel does not tell.
func tcpEnds(ctx context.Context, out chan<- connEnd) bool {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return false
	}
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 1<<20)
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 2})
	if unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1<<0 | 1<<2}) != nil { // closed: IPv4, IPv6
		unix.Close(fd)
		return false
	}
	go func() {
		defer unix.Close(fd)
		buf := make([]byte, 64<<10)
		for ctx.Err() == nil {
			n, _, err := unix.Recvfrom(fd, buf, 0)
			if err == unix.EAGAIN || err == unix.EINTR || err == unix.ENOBUFS { // nothing for now, or too much
				continue
			}
			if err != nil {
				logger.Debug("reach, ends of connections: ", err)
				return
			}
			for b := buf[:n]; len(b) >= unix.NLMSG_HDRLEN; {
				size := int(binary.NativeEndian.Uint32(b))
				if size < unix.NLMSG_HDRLEN || size > len(b) {
					break
				}
				if e, ok := readEnd(b[unix.NLMSG_HDRLEN:size]); ok {
					select {
					case out <- e:
					default:
					}
				}
				b = b[min(len(b), (size+3)&^3):]
			}
		}
	}()
	return true
}

// readEnd reads struct inet_diag_msg and the struct tcp_info behind it.
func readEnd(b []byte) (e connEnd, ok bool) {
	const msg, info = 72, 2 // INET_DIAG_INFO
	if len(b) < msg {
		return e, false
	}
	e.port = binary.BigEndian.Uint16(b[4:])
	dst := b[24:40]
	if b[0] == unix.AF_INET {
		dst = dst[:4]
	}
	from, _ := netip.AddrFromSlice(dst)
	e.from = from.Unmap()
	e.id = uint64(binary.NativeEndian.Uint32(b[48:]))<<32 | uint64(binary.NativeEndian.Uint32(b[44:]))
	if e.from.IsLoopback() {
		return e, false
	}
	for a := b[msg:]; len(a) >= 4; {
		size, kind := int(binary.NativeEndian.Uint16(a)), binary.NativeEndian.Uint16(a[2:])
		if size < 4 || size > len(a) {
			break
		}
		if t := a[4:size]; kind == info && len(t) >= 216 {
			u32 := func(at int) uint32 { return binary.NativeEndian.Uint32(t[at:]) }
			u64 := func(at int) uint64 { return binary.NativeEndian.Uint64(t[at:]) }
			e.acked, e.received = u64(120), u64(128)
			sent, again := u64(200), u64(208)
			e.packets = int(u32(140) + u32(192) + u32(136) - min(u32(136), u32(156)))
			e.whole = sent-min(sent, again) <= e.acked+1
			return e, true
		}
		a = a[min(len(a), (size+3)&^3):]
	}
	return e, false
}
