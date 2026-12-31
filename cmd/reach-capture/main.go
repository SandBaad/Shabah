// Linux cooked packet socket. Attach the filter before enabling reception.
package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"
)

const (
	snapIn  = 8192 + 120 // a whole ClientHello and the headers
	snapOut = 120        // headers only: what the server answers is never read
	most    = 8          // listeners
)

func filter(locals []netip.AddrPort) []bpf.Instruction {
	var code []bpf.Instruction
	for _, local := range locals {
		ip := local.Addr().AsSlice()
		for _, in := range []bool{true, false} {
			start := len(code)
			eq := func(offset, size int, value uint32) {
				code = append(code, bpf.LoadAbsolute{Off: uint32(offset), Size: size}, bpf.JumpIf{Cond: bpf.JumpEqual, Val: value})
			}
			addr, port := 12, 0
			if len(ip) == 4 {
				eq(0, 1, 0x45)
				eq(9, 1, 6)
				port = 20
				code = append(code, bpf.LoadAbsolute{Off: 6, Size: 2}, bpf.ALUOpConstant{Op: bpf.ALUOpAnd, Val: 0x1fff}, bpf.JumpIf{Cond: bpf.JumpEqual, Val: 0})
			} else {
				code = append(code, bpf.LoadAbsolute{Off: 0, Size: 1}, bpf.ALUOpConstant{Op: bpf.ALUOpAnd, Val: 240}, bpf.JumpIf{Cond: bpf.JumpEqual, Val: 96})
				eq(6, 1, 6)
				addr = 8
				port = 40
			}
			snap := uint32(snapOut)
			if in {
				addr += len(ip)
				port += 2
				snap = snapIn
			}
			for j := 0; j < len(ip); j += 4 {
				eq(addr+j, 4, be.Uint32(ip[j:]))
			}
			eq(port, 2, uint32(local.Port()))
			code = append(code, bpf.RetConstant{Val: snap})
			for i := start; i < len(code); i++ {
				if x, ok := code[i].(bpf.JumpIf); ok {
					x.SkipFalse = uint8(len(code) - 1 - i)
					code[i] = x
				}
			}
		}
	}
	return append(code, bpf.RetConstant{})
}

func check(ok bool) {
	if !ok {
		fmt.Fprintln(os.Stderr, "capture unavailable: check explicit scope, local socket and CAP_NET_RAW")
		os.Exit(2)
	}
}
func main() {
	dev := flag.String("interface", "", "authorized interface")
	listen := flag.String("listener", "", "local IP:port, up to eight with commas between")
	proto := flag.String("protocol", "", "tcp")
	socket := flag.String("socket", "", "private collector socket")
	omit := flag.String("exclude", "", "comma separated self-check peer endpoints")
	pipe := flag.Bool("pipe", false, "send summaries to the supervising panel through its private pipe")
	enabled := flag.Bool("capture", false, "authorize passive capture")
	flag.Parse()
	locals := map[netip.AddrPort]bool{}
	var order []netip.AddrPort
	for _, v := range strings.Split(*listen, ",") {
		a, e := netip.ParseAddrPort(v)
		check(e == nil && a.Port() > 0 && !a.Addr().IsUnspecified() && a.Addr().Zone() == "" && !a.Addr().Is4In6() && !locals[a])
		locals[a] = true
		order = append(order, a)
	}
	check(*enabled && *proto == "tcp" && len(order) <= most && (*pipe && *socket == "" || !*pipe && strings.HasPrefix(*socket, "/")))
	if *pipe {
		st, err := os.Stdout.Stat()
		check(err == nil && st.Mode()&os.ModeNamedPipe != 0 && os.Geteuid() != 0)
	}
	iface, e := net.InterfaceByName(*dev)
	check(e == nil)
	addrs, e := iface.Addrs()
	check(e == nil)
	here := map[netip.Addr]bool{}
	for _, a := range addrs {
		p, _ := netip.ParsePrefix(a.String())
		here[p.Addr()] = true
	}
	for _, a := range order {
		check(here[a.Addr()])
	}
	s := sensor{local: locals, exclude: map[netip.AddrPort]bool{}, flows: map[key]*track{}, mtu: iface.MTU}
	if iface.Flags&net.FlagLoopback == 0 {
		s.own = map[netip.Addr]bool{}
		all, err := net.InterfaceAddrs()
		check(err == nil)
		for _, ip := range all {
			p, err := netip.ParsePrefix(ip.String())
			if err == nil {
				s.own[p.Addr().Unmap()] = true
			}
		}
	}
	if *omit != "" {
		for _, v := range strings.Split(*omit, ",") {
			a, e := netip.ParseAddrPort(v)
			check(e == nil)
			s.exclude[a] = true
		}
	}
	fd, e := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	check(e == nil)
	defer unix.Close(fd)
	raw, e := bpf.Assemble(filter(order))
	check(e == nil)
	ins := make([]unix.SockFilter, len(raw))
	for i, x := range raw {
		ins[i] = unix.SockFilter{Code: x.Op, Jt: x.Jt, Jf: x.Jf, K: x.K}
	}
	check(unix.SetsockoptSockFprog(fd, unix.SOL_SOCKET, unix.SO_ATTACH_FILTER, &unix.SockFprog{Len: uint16(len(ins)), Filter: &ins[0]}) == nil)
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 4<<20)
	check(unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Usec: 200000}) == nil)
	check(unix.Bind(fd, &unix.SockaddrLinklayer{Ifindex: iface.Index, Protocol: binary.NativeEndian.Uint16([]byte{0, 3})}) == nil)
	out := -1
	if !*pipe {
		out, e = unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK, 0)
		check(e == nil)
		defer unix.Close(out)
	}
	boot := time.Now().UnixNano()
	send := func(m wire.Message) {
		m.Boot = boot
		b, _ := json.Marshal(m)
		if *pipe {
			_, err := os.Stdout.Write(append(b, '\n'))
			check(err == nil)
			return
		}
		if unix.Sendto(out, b, unix.MSG_DONTWAIT, &unix.SockaddrUnix{Name: *socket}) != nil {
			s.stats.Drops++
		}
	}
	s.emit = func(f *wire.Flow) { send(wire.Message{Flow: f}) }
	buf := make([]byte, 16384)
	var last int64
	for {
		now := time.Now().UnixMilli()
		if now-last >= 1000 {
			s.expire(now)
			st, e := unix.GetsockoptTpacketStats(fd, unix.SOL_PACKET, unix.PACKET_STATISTICS)
			check(e == nil)
			s.stats.Loss += int64(st.Drops)
			send(wire.Message{Health: &s.stats})
			last = now
		}
		n, from, e := unix.Recvfrom(fd, buf, 0)
		if e == unix.EAGAIN || e == unix.EINTR {
			continue
		}
		check(e == nil)
		if iface.Flags&net.FlagLoopback == 0 || from.(*unix.SockaddrLinklayer).Pkttype != unix.PACKET_OUTGOING {
			s.packet(buf[:n], time.Now().UnixMilli())
		}
		clear(buf[:n])
	}
}
