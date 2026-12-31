package main

import (
	"net/netip"
	"testing"

	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"golang.org/x/net/bpf"
)

// Eight listeners fit into the filter, others stay outside, and what the server
// answers is handed over without its content.
func TestSeveralListeners(t *testing.T) {
	var l []netip.AddrPort
	for i := range most / 2 {
		l = append(l, netip.AddrPortFrom(netip.MustParseAddr("192.0.2.9"), uint16(443+i)), netip.AddrPortFrom(netip.MustParseAddr("2001:db8::9"), uint16(443+i)))
	}
	vm, err := bpf.NewVM(filter(l))
	if err != nil {
		t.Fatal(err)
	}
	frame := func(local netip.AddrPort, in bool, size int) []byte {
		a := local.Addr()
		head, at := 20, 12
		if a.Is6() {
			head, at = 40, 8
		}
		p := make([]byte, head+20+size)
		if a.Is4() {
			p[0], p[9] = 0x45, 6
			be.PutUint16(p[2:], uint16(len(p)))
		} else {
			p[0], p[6] = 0x60, 6
			be.PutUint16(p[4:], uint16(20+size))
		}
		n := a.BitLen() / 8
		port := head
		if in {
			at, port = at+n, port+2
		}
		copy(p[at:], a.AsSlice())
		be.PutUint16(p[port:], local.Port())
		p[head+12] = 80
		return p
	}
	for _, a := range l {
		if n, _ := vm.Run(frame(a, true, 20000)); n != snapIn {
			t.Errorf("%s in: %d", a, n)
		}
		if n, _ := vm.Run(frame(a, false, 20000)); n != snapOut {
			t.Errorf("%s out: %d", a, n)
		}
		other := netip.AddrPortFrom(a.Addr(), 9999)
		if n, _ := vm.Run(frame(other, true, 10)); n != 0 {
			t.Errorf("%s: %d", other, n)
		}
	}
}

// A normal network card merges a ClientHello of two packets into one, and a
// download into bursts far bigger than what is copied.
func TestMergedBurstsAreCounted(t *testing.T) {
	a, z := netip.MustParseAddrPort("192.0.2.1:32100"), netip.MustParseAddrPort("192.0.2.2:443")
	var got *wire.Flow
	s := sensor{local: map[netip.AddrPort]bool{z: true}, mtu: 1500, flows: map[key]*track{}, emit: func(f *wire.Flow) { got = f }}
	send := func(in bool, ms int64, flags byte, seq uint32, data []byte, claimed, cut int) {
		src, dst := a, z
		if !in {
			src, dst = z, a
		}
		p := make([]byte, 40+len(data))
		p[0], p[9], p[32], p[33] = 69, 6, 80, flags
		be.PutUint16(p[2:], uint16(max(claimed, len(p))))
		copy(p[12:16], src.Addr().AsSlice())
		copy(p[16:20], dst.Addr().AsSlice())
		be.PutUint16(p[20:], src.Port())
		be.PutUint16(p[22:], dst.Port())
		be.PutUint32(p[24:], seq)
		copy(p[40:], data)
		if cut > 0 {
			p = p[:cut]
		}
		s.packet(p, ms)
	}
	data := client(t)
	send(true, 100, 2, 99, nil, 0, 0)
	send(false, 110, 18, 40, nil, 0, 0)
	send(true, 120, 24, 100, data, 0, 0)
	send(false, 150, 24, 41, make([]byte, 80), 60000, 120)
	send(true, 160, 17, uint32(100+len(data)), nil, 0, 0)
	send(false, 170, 17, 60001, nil, 0, 0)
	s.expire(600)
	if got == nil || got.Hello != "complete" || got.ReplyAt != 150 || !got.Fin || got.Incomplete || got.Bytes[1] < 60000 || s.stats.Truncated != 0 {
		t.Fatalf("%+v %+v", got, s.stats)
	}
}
