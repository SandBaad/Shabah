package main

import (
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"net/netip"
	"testing"
)

// Feed synthetic frames directly into the parser. No capture sockets.
func TestExpiryProvenance(t *testing.T) {
	for _, name := range []string{"duration", "idle", "unanswered", "reused", "half-close", "coalesced", "reset"} {
		t.Run(name, func(t *testing.T) {
			var emitted []wire.Flow
			a := netip.MustParseAddrPort("192.0.2.1:32100")
			z := netip.MustParseAddrPort("192.0.2.2:443")
			s := sensor{local: map[netip.AddrPort]bool{z: true}, mtu: 4000, flows: map[key]*track{}, emit: func(f *wire.Flow) { emitted = append(emitted, *f) }}
			send := func(in bool, ms int64, flags byte, seq uint32, data []byte) {
				src, dst := a, z
				if !in {
					src, dst = dst, src
				}
				frame := make([]byte, 40+len(data))
				frame[0] = 69
				frame[9] = 6
				be.PutUint16(frame[2:], uint16(len(frame)))
				copy(frame[12:16], src.Addr().AsSlice())
				copy(frame[16:20], dst.Addr().AsSlice())
				be.PutUint16(frame[20:], src.Port())
				be.PutUint16(frame[22:], dst.Port())
				be.PutUint32(frame[24:], seq)
				frame[32] = 80
				frame[33] = flags
				copy(frame[40:], data)
				s.packet(frame, ms)
			}
			send(true, 100, 2, 99, nil)
			send(false, 110, 18, 40, nil)
			data := client(t)
			send(true, 120, 16, 100, data)
			if name != "unanswered" {
				send(false, 180, 16, 41, []byte{1})
			}
			switch name {
			case "duration":
				send(false, 29400, 16, 42, []byte{2})
			case "idle":
				s.expire(10180)
			case "reused":
				send(true, 190, 2, 500, nil)
			case "half-close":
				send(false, 190, 17, 42, nil)
			case "coalesced":
				s.mtu = 40
				send(false, 190, 16, 42, []byte{2})
			case "reset":
				send(false, 190, 20, 42, nil)
			}
			s.expire(30100)
			if len(emitted) == 0 {
				t.Fatal("no record")
			}
			f := emitted[0]
			expected := name == "duration" || name == "idle" || name == "coalesced"
			if f.OpenAtExpiry != expected || expected && (!f.Incomplete || f.ReplyAt != 180 || f.HelloAt != 120 || f.Fin || f.Reset) {
				t.Fatal(name, f)
			}
		})
	}
}
