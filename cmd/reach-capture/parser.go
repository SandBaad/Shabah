package main

import (
	"encoding/binary"
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"net/netip"
)

var be = binary.BigEndian

const limit = 8192

// A contiguous prefix plus a presence bitmap. Never infer gaps from TCP length.
type prefix struct {
	buf [limit]byte
	set [limit / 8]byte
	n   int
}

func (p *prefix) add(offset int, b []byte) (repeat, invalid bool) {
	if offset < 0 || offset+len(b) > limit {
		invalid = true
	}
	for i, v := range b {
		j := i + offset
		if j < 0 || j >= limit {
			continue
		}
		bit := byte(1 << (j % 8))
		if p.set[j/8]&bit != 0 {
			repeat = true
			if p.buf[j] != v {
				invalid = true
			}
			continue
		}
		p.set[j/8] |= bit
		p.buf[j] = v
	}
	for p.n < limit && p.set[p.n/8]&(1<<(p.n%8)) != 0 {
		p.n++
	}
	return
}

// Validate ClientHello framing and vector lengths, without interpreting identifiers.
func hello(b []byte) string {
	var scratch [limit]byte
	h := scratch[:0]
	for records := 0; records < 16; records++ {
		if len(b) < 5 {
			return "partial"
		}
		n := int(be.Uint16(b[3:]))
		if b[0] != 22 || b[1] != 3 || n == 0 || n > limit {
			return "unknown"
		}
		if len(b) < 5+n {
			return "partial"
		}
		h = append(h, b[5:5+n]...)
		b = b[5+n:]
		if len(h) < 4 {
			continue
		}
		size := int(be.Uint32(h) & 0xffffff)
		if h[0] != 1 || size < 41 || size > limit-4 {
			return "unknown"
		}
		if len(h) < size+4 {
			continue
		}
		x := h[4 : 4+size]
		if x[0] != 3 || x[34] > 32 {
			return "unknown"
		}
		x = x[35:]
		sid := int(h[38])
		if len(x) < sid+2 {
			return "unknown"
		}
		x = x[sid:]
		c := int(be.Uint16(x))
		if c < 2 || c%2 != 0 || len(x) < 3+c {
			return "unknown"
		}
		x = x[2+c:]
		m := int(x[0])
		if m == 0 || len(x) < 1+m {
			return "unknown"
		}
		x = x[1+m:]
		if len(x) > 0 {
			if len(x) < 2 || int(be.Uint16(x)) != len(x)-2 {
				return "unknown"
			}
			for x = x[2:]; len(x) > 0; {
				if len(x) < 4 {
					return "unknown"
				}
				k := 4 + int(be.Uint16(x[2:]))
				if k > len(x) {
					return "unknown"
				}
				x = x[k:]
			}
		}
		return "complete"
	}
	return "unknown"
}

type key struct{ peer, local netip.AddrPort }
type track struct {
	wire.Flow
	base    uint32
	data    *prefix
	fins    byte
	closeAt int64
}
type sensor struct {
	own     map[netip.Addr]bool
	local   map[netip.AddrPort]bool
	exclude map[netip.AddrPort]bool
	flows   map[key]*track
	stats   wire.Stats
	emit    func(*wire.Flow)
	mtu     int
}

func (s *sensor) finish(k key, f *track) {
	delete(s.flows, k)
	if f.Packets[1] == 0 {
		s.stats.MissingDirection++
		f.Incomplete = true
	}
	if !f.Fin && !f.Reset {
		f.Incomplete = true
	}
	if f.data != nil {
		clear(f.data.buf[:])
		f.data = nil
	}
	s.emit(&f.Flow)
}
func (s *sensor) expire(now int64) {
	for k, f := range s.flows {
		if now-f.Start >= 30000 || now-f.End >= 10000 || f.closeAt > 0 && now >= f.closeAt {
			// Only a normal idle or duration expiry can supply timing
			// without a close. Reuse and half-close are deliberately out.
			f.OpenAtExpiry = !f.Incomplete && f.fins == 0 && !f.Reset && !f.Fin && f.SynAck && f.Established &&
				f.Hello == "complete" && f.ReplyAt != 0 && f.Packets[0] > 0 && f.Packets[1] > 0
			s.finish(k, f)
		}
	}
}
func (s *sensor) packet(b []byte, now int64) {
	if len(b) < 20 {
		s.stats.Truncated++
		return
	}
	var src, dst netip.Addr
	var off, n int
	switch b[0] >> 4 {
	case 4:
		if b[9] != 6 {
			return
		}
		if be.Uint16(b[6:])&0x3fff != 0 {
			s.stats.Fragments++
			return
		}
		off = int(b[0]&15) * 4
		n = int(be.Uint16(b[2:]))
		src, _ = netip.AddrFromSlice(b[12:16])
		dst, _ = netip.AddrFromSlice(b[16:20])
	case 6:
		if len(b) < 40 {
			s.stats.Truncated++
			return
		}
		if b[6] != 6 {
			s.stats.Fragments++
			return
		}
		off = 40
		n = 40 + int(be.Uint16(b[4:]))
		src, _ = netip.AddrFromSlice(b[8:24])
		dst, _ = netip.AddrFromSlice(b[24:40])
	default:
		return
	}
	if off < 20 || n < off+20 {
		s.stats.Malformed++
		return
	}
	// The filter hands over only the beginning of a packet. Its real size is in
	// the header: a network card merges a whole burst into one of up to 64 kB.
	t := b[off:min(n, len(b))]
	if len(t) < 20 {
		s.stats.Truncated++
		return
	}
	h := int(t[12]>>4) * 4
	if h < 20 || h > len(t) {
		s.stats.Malformed++
		return
	}
	a, z := netip.AddrPortFrom(src, be.Uint16(t)), netip.AddrPortFrom(dst, be.Uint16(t[2:]))
	d := 0
	if s.local[a] {
		d = 1
		a, z = z, a
	}
	if !s.local[z] || s.exclude[a] || s.own[a.Addr()] || a == z {
		return
	}
	k := key{a, z}
	f := s.flows[k]
	seq := be.Uint32(t[4:])
	flags := t[13]
	syn := flags&0x12 == 2 && d == 0
	if syn && f != nil && f.base != seq+1 {
		s.stats.Reused++
		s.finish(k, f)
		f = nil
	}
	if f == nil {
		if !syn {
			s.stats.Midstream++
			return
		}
		if len(s.flows) >= 2048 {
			s.stats.Evicted++
			return
		}
		f = &track{Flow: wire.Flow{Peer: a.String(), Listener: z.String(), Start: now, Hello: "absent"}, base: seq + 1}
		s.flows[k] = f
	} else if syn {
		f.Repeated++
	}
	f.End = now
	f.Packets[d]++
	f.Bytes[d] += n
	if n > s.mtu {
		s.stats.Coalesced++
		f.Offload = true
	}
	if d == 1 && flags&0x12 == 0x12 {
		f.SynAck = true
	}
	if d == 0 && f.SynAck && flags&16 != 0 {
		f.Established = true
	}
	if d == 1 && n-off > h && f.HelloAt != 0 && f.ReplyAt == 0 {
		f.ReplyAt = now
	}
	if d == 0 && len(t) > h && f.Hello != "complete" && f.Hello != "unknown" {
		if f.data == nil {
			f.data = &prefix{}
		}
		if syn {
			seq++
		}
		dup, bad := f.data.add(int(int32(seq-f.base)), t[h:])
		if dup {
			f.Repeated++
		}
		f.Hello = hello(f.data.buf[:f.data.n])
		if bad && f.Hello != "complete" || bad && dup {
			f.Hello = "unknown"
		}
		if f.Hello == "complete" {
			f.HelloAt = now
		}
		if f.Hello == "unknown" {
			s.stats.ParseFailures++
			f.Incomplete = true
		}
		if f.Hello != "partial" {
			clear(f.data.buf[:])
			f.data = nil
		}
	}
	if flags&4 != 0 {
		f.Reset = true
	}
	if flags&1 != 0 {
		f.fins |= 1 << d
		f.Fin = f.fins == 3
	}
	if (f.Reset || f.Fin) && f.closeAt == 0 {
		f.closeAt = now + 250
	}
}
