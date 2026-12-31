package main

import (
	"bytes"
	"crypto/tls"
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"golang.org/x/net/bpf"
	"io"
	"net"
	"net/netip"
	"testing"
)

func client(t *testing.T) []byte {
	a, b := net.Pipe()
	defer b.Close()
	defer a.Close()
	go tls.Client(a, &tls.Config{ServerName: "canary.invalid"}).Handshake()
	buf := make([]byte, 5)
	if _, e := io.ReadFull(b, buf); e != nil {
		t.Fatal(e)
	}
	data := make([]byte, be.Uint16(buf[3:]))
	if _, e := io.ReadFull(b, data); e != nil {
		t.Fatal(e)
	}
	return append(buf, data...)
}
func TestTLS(t *testing.T) {
	b := client(t)
	if hello(b) != "complete" || hello(b[:60]) != "partial" {
		t.Fatal("framing")
	}
	x := bytes.Clone(b[:40])
	be.PutUint16(x[3:], 35)
	x = append(x, b[:5]...)
	be.PutUint16(x[43:], uint16(len(b)-40))
	x = append(x, b[40:]...)
	if hello(x) != "complete" {
		t.Fatal("split records")
	}
	for i := range b {
		hello(b[:i])
	}
}
func TestScopeAndFlow(t *testing.T) {
	for _, ep := range []string{"127.0.0.1:4141", "[::1]:4141"} {
		a := netip.MustParseAddrPort(ep)
		vm, e := bpf.NewVM(filter([]netip.AddrPort{a}))
		if e != nil {
			t.Fatal(e)
		}
		var got *wire.Flow
		s := sensor{local: map[netip.AddrPort]bool{a: true}, flows: map[key]*track{}, mtu: 4000, emit: func(f *wire.Flow) { got = f }}
		send := func(in bool, flags byte, seq int, data []byte, port uint16) {
			off := 40
			if a.Addr().Is4() {
				off = 20
			}
			p := make([]byte, off+20+len(data))
			if off == 20 {
				p[0] = 69
				p[9] = 6
				be.PutUint16(p[2:], uint16(len(p)))
			} else {
				p[0] = 96
				p[6] = 6
				be.PutUint16(p[4:], uint16(len(p)-40))
			}
			copy(p[off-len(a.Addr().AsSlice()):], a.Addr().AsSlice())
			copy(p[off-2*len(a.Addr().AsSlice()):], a.Addr().AsSlice())
			tcp := p[off:]
			be.PutUint16(tcp, 9090)
			be.PutUint16(tcp[2:], port)
			if !in {
				be.PutUint16(tcp, port)
				be.PutUint16(tcp[2:], 9090)
			}
			be.PutUint32(tcp[4:], uint32(seq))
			tcp[12] = 80
			tcp[13] = flags
			copy(tcp[20:], data)
			n, e := vm.Run(p)
			if e != nil || (n > 0) != (port == 4141) {
				t.Fatal(n, e)
			}
			if n > 0 {
				s.packet(p, 100)
			}
		}
		b := client(t)
		send(true, 2, 9, nil, 1234)
		send(true, 2, 9, nil, 4141)
		send(true, 2, 9, nil, 4141)
		send(false, 18, 1, nil, 4141)
		send(true, 16, 50, b[40:], 4141)
		send(true, 16, 50, b[40:], 4141)
		send(true, 16, 10, b[:40], 4141)
		send(false, 20, 2, []byte{1}, 4141)
		s.expire(500)
		if got == nil || got.Hello != "complete" || got.Repeated != 2 || !got.Reset || !got.Established || got.ReplyAt != 100 {
			t.Fatal(got)
		}
		s.packet([]byte{1}, 1)
		p := make([]byte, 40)
		p[0] = 69
		p[9] = 6
		p[6] = 32
		s.packet(p, 1)
		if s.stats.Truncated != 1 || s.stats.Fragments != 1 {
			t.Fatal(s.stats)
		}
	}
}
