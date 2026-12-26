package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"
)

// ---------------------------------------------------------------------------
// Clients behind an entry server keep their own address.
//
// To the core at the exit, all of them would come from the entry. So the exit
// has a door at its end of the tunnel: the entry says there, sealed with the
// key the two of them share, who a connection belongs to, and the door passes
// it on to the inbound from a stand-in address, one of 127.x.y.z for every
// client address. Whatever the core tells about a stand-in is said of the real
// address from then on.
//
// No inbound changes for this, and without a door (an older panel at the other
// end, a firewall kept by hand) connections go straight to the inbound as
// before.
//
// The GRE way is not encrypted by itself. There a client's address goes beside
// the connection in a sealed packet of its own, and the connection's bytes stay
// exactly what they were. In the other ways it goes first in the connection.
// ---------------------------------------------------------------------------

const (
	callerLen     = 24 // address (16), target port (2), source port (2), zero (4)
	callerSealed  = 12 + callerLen + 16
	noteWait      = 1500 * time.Millisecond
	standInKeep   = 24 * time.Hour
	doorMaxFlows  = 4000
	doorNoteLimit = 8192
)

// caller is who a connection belongs to and where it goes.
type caller struct {
	ip     netip.Addr
	target uint16
	from   uint16 // its port at the entry's end of the tunnel; a test note's number
	test   bool
}

func callerAEAD(key string) cipher.AEAD {
	k := sha256.Sum256([]byte("callers " + key))
	b, _ := aes.NewCipher(k[:])
	a, _ := cipher.NewGCM(b)
	return a
}

func sealCaller(a cipher.AEAD, c caller) []byte {
	m := make([]byte, callerLen)
	if c.ip.IsValid() {
		ip := c.ip.As16()
		copy(m, ip[:])
	}
	binary.BigEndian.PutUint16(m[16:], c.target)
	binary.BigEndian.PutUint16(m[18:], c.from)
	if c.test {
		m[20] = 1
	}
	nonce := make([]byte, 12, callerSealed)
	_, _ = rand.Read(nonce)
	return a.Seal(nonce, nonce, m, nil)
}

func openCaller(a cipher.AEAD, b []byte) (caller, bool) {
	if len(b) != callerSealed {
		return caller{}, false
	}
	m, err := a.Open(nil, b[:12], b[12:], nil)
	if err != nil || len(m) != callerLen {
		return caller{}, false
	}
	return caller{ip: netip.AddrFrom16([16]byte(m[:16])).Unmap(), target: binary.BigEndian.Uint16(m[16:]), from: binary.BigEndian.Uint16(m[18:]), test: m[20] == 1}, true
}

// ---------- stand-ins ----------

type standIns struct {
	mu   sync.Mutex
	real map[netip.Addr]netip.Addr
	seen map[netip.Addr]time.Time
}

var callers = &standIns{real: map[netip.Addr]netip.Addr{}, seen: map[netip.Addr]time.Time{}}

// standIn is the address that stands for ip unless that one is taken.
func standIn(ip netip.Addr, try byte) netip.Addr {
	b := ip.As16()
	h := sha256.Sum256(append(b[:], try))
	// 127.0.x.x is left alone: things of this machine live there
	return netip.AddrFrom4([4]byte{127, 1 + h[0]%254, h[1], 1 + h[2]%254})
}

// of gives the stand-in of an address, the same one every time.
func (s *standIns) of(ip netip.Addr) netip.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if len(s.real) > 20000 {
		for a, t := range s.seen {
			if now.Sub(t) > standInKeep {
				delete(s.seen, a)
				delete(s.real, a)
			}
		}
	}
	a := standIn(ip, 0)
	for try := byte(1); try < 8; try++ {
		if r, ok := s.real[a]; !ok || r == ip {
			break
		}
		a = standIn(ip, try)
	}
	s.real[a], s.seen[a] = ip, now
	return a
}

// RealAddr turns a stand-in back into the address it stands for. Any other
// address stays what it is.
func RealAddr(ip string) string {
	if !strings.HasPrefix(ip, "127.") {
		return ip
	}
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	callers.mu.Lock()
	defer callers.mu.Unlock()
	if r, ok := callers.real[a]; ok {
		return r.String()
	}
	return ip
}

// standInFor names what stands for an address, whether it is here now or not.
func standInFor(ip string) string {
	a, err := netip.ParseAddr(strings.Trim(ip, "[]"))
	if err != nil || a.IsLoopback() {
		return ""
	}
	a = a.Unmap()
	callers.mu.Lock()
	defer callers.mu.Unlock()
	for try := range byte(8) {
		if s := standIn(a, try); callers.real[s] == a {
			return s.String()
		}
	}
	return standIn(a, 0).String()
}

// realUsers puts the real addresses in what the core tells about its users.
func realUsers(users []xray.OnlineUserInfo) {
	for i := range users {
		for ip, t := range users[i].IPs {
			if r := RealAddr(ip); r != ip {
				delete(users[i].IPs, ip)
				if strings.Contains(r, ":") {
					r = "[" + r + "]" // as the core writes them
				}
				users[i].IPs[r] = max(users[i].IPs[r], t)
			}
		}
	}
}

// ---------- the door at the exit ----------

type door struct {
	at      netip.Addr // the exit's end of the tunnel
	peer    netip.Addr // the entry's
	key     string
	leadsTo func(port uint16) bool
	aead    cipher.AEAD
	ln      net.Listener
	pc      net.PacketConn
	port    int
	slots   chan struct{}
	mu      sync.Mutex
	notes   map[uint16]caller
	noted   []uint16
	waiting map[uint16]chan caller
	tests   []uint16
}

var errNoDoor = errors.New("no door")

func openDoor(exit, entry, key string, leadsTo func(uint16) bool) (*door, error) {
	at, err1 := netip.ParseAddr(exit)
	peer, err2 := netip.ParseAddr(entry)
	if err1 != nil || err2 != nil {
		return nil, errNoDoor
	}
	d := &door{at: at, peer: peer, key: key, leadsTo: leadsTo, aead: callerAEAD(key), slots: make(chan struct{}, doorMaxFlows), notes: map[uint16]caller{}, waiting: map[uint16]chan caller{}}
	var err error
	for range 5 { // the same number for both kinds
		if d.ln, err = net.Listen("tcp4", net.JoinHostPort(exit, "0")); err != nil {
			return nil, err
		}
		d.port = d.ln.Addr().(*net.TCPAddr).Port
		if d.pc, err = net.ListenPacket("udp4", net.JoinHostPort(exit, strconv.Itoa(d.port))); err == nil {
			break
		}
		d.ln.Close()
	}
	if err != nil {
		return nil, err
	}
	go d.hear()
	go d.accept()
	return d, nil
}

func (d *door) close() {
	if d != nil {
		d.ln.Close()
		d.pc.Close()
	}
}

func (d *door) hear() {
	b := make([]byte, 512)
	for {
		n, from, err := d.pc.ReadFrom(b)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if a, ok := from.(*net.UDPAddr); !ok || a.AddrPort().Addr().Unmap() != d.peer {
			continue
		}
		c, ok := openCaller(d.aead, b[:n])
		if !ok {
			continue
		}
		d.mu.Lock()
		if c.test {
			if d.tests = append(d.tests, c.from); len(d.tests) > 32 {
				d.tests = d.tests[1:]
			}
		} else if w := d.waiting[c.from]; w != nil {
			delete(d.waiting, c.from)
			w <- c
		} else {
			d.notes[c.from] = c
			if d.noted = append(d.noted, c.from); len(d.noted) > doorNoteLimit {
				delete(d.notes, d.noted[0])
				d.noted = d.noted[1:]
			}
		}
		d.mu.Unlock()
	}
}

// heard tells whether a test note has arrived: sealed packets get through.
func (d *door) heard(n uint16) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Contains(d.tests, n)
}

// note waits for the packet that says who the connection from this port is.
func (d *door) note(from uint16) (caller, bool) {
	d.mu.Lock()
	if c, ok := d.notes[from]; ok {
		delete(d.notes, from)
		d.mu.Unlock()
		return c, true
	}
	w := make(chan caller, 1)
	d.waiting[from] = w
	d.mu.Unlock()
	select {
	case c := <-w:
		return c, true
	case <-time.After(noteWait):
		d.mu.Lock()
		if d.waiting[from] == w {
			delete(d.waiting, from)
		}
		d.mu.Unlock()
		return caller{}, false
	}
}

func (d *door) accept() {
	for {
		c, err := d.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		select {
		case d.slots <- struct{}{}:
			go func() { defer func() { <-d.slots }(); d.serve(c) }()
		default:
			c.Close()
		}
	}
}

func (d *door) serve(in net.Conn) {
	defer in.Close()
	from := in.RemoteAddr().(*net.TCPAddr).AddrPort()
	var (
		who caller
		ok  bool
	)
	if from.Addr().Unmap() == d.peer { // straight over GRE
		who, ok = d.note(from.Port())
	} else { // out of one of the other ways, which end on this server
		b := make([]byte, callerSealed)
		_ = in.SetReadDeadline(time.Now().Add(8 * time.Second))
		if _, err := io.ReadFull(in, b); err != nil {
			return
		}
		_ = in.SetReadDeadline(time.Time{})
		who, ok = openCaller(d.aead, b)
	}
	if !ok || !who.ip.IsValid() || !d.leadsTo(who.target) {
		logger.Debug("tunnels: a connection was turned away at the door, port ", who.target)
		return
	}
	me := callers.of(who.ip)
	dial := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second, LocalAddr: &net.TCPAddr{IP: me.AsSlice()}}
	out, err := dial.Dial("tcp4", netip.AddrPortFrom(d.at, who.target).String())
	if err != nil {
		return
	}
	defer out.Close()
	join(in, out)
}

// doorPorts are the ports the door leads to, read again every few seconds.
var doorPorts struct {
	mu    sync.Mutex
	at    time.Time
	ports map[uint16]bool
}

// doorLeadsTo keeps the door to what a route may lead to: inbounds and the
// subscription. Everything else on this server stays out of reach.
func doorLeadsTo(port uint16) bool {
	d := &doorPorts
	d.mu.Lock()
	defer d.mu.Unlock()
	age := time.Since(d.at)
	if age > 10*time.Second || age > time.Second && !d.ports[port] { // it may be a new one
		var ins []model.Inbound
		if err := database.GetDB().Select("port", "extra_ports").Where("enable = ?", true).Find(&ins).Error; err == nil {
			d.ports = map[uint16]bool{}
			for i := range ins {
				maps.Copy(d.ports, parsePorts(portsOf(&ins[i])))
			}
			if sub := (&SettingService{}).publicSubPort(); sub > 0 {
				d.ports[uint16(sub)] = true
			}
		}
		d.at = time.Now() // a busy database: what was known stays
	}
	return d.ports[port]
}

// join passes bytes both ways until both sides are done.
func join(a, b net.Conn) {
	done := make(chan error, 2)
	pipe := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src) // in the kernel where it can
		if t, ok := dst.(*net.TCPConn); ok {
			_ = t.CloseWrite()
		}
		done <- err
	}
	go pipe(a, b)
	go pipe(b, a)
	if err := <-done; err == nil {
		select {
		case <-done:
			return
		case <-time.After(relayDrainTimeout):
		}
	}
	a.Close()
	b.Close()
	<-done
}

// doorSet are the doors of this server, by tunnel.
type doorSet struct {
	mu      sync.Mutex
	run     map[int]*door
	want    map[int]CarrySpec
	leadsTo func(port uint16) bool
	opened  func() // the firewall has to know
}

var doors = &doorSet{run: map[int]*door{}, leadsTo: doorLeadsTo}

func init() { doors.opened = func() { (&FirewallService{}).SyncAsync() } }

func (s *doorSet) apply(cs []CarrySpec) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.want = map[int]CarrySpec{}
	for _, c := range cs {
		if c.Side == "exit" && c.Echo > 0 && c.Key != "" {
			s.want[c.Pair] = c
		}
	}
	for pair, d := range s.run {
		if c, ok := s.want[pair]; !ok || c.Exit != d.at.String() || c.Entry != d.peer.String() || c.Key != d.key {
			d.close()
			delete(s.run, pair)
		}
	}
}

// ask answers an entry that wants to know this server's door. It is opened
// when first asked for, so with an older entry there is none.
func (s *doorSet) ask(exit string, test uint16) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	for pair, c := range s.want {
		if c.Exit != exit {
			continue
		}
		d := s.run[pair]
		if d == nil {
			var err error
			if d, err = openDoor(c.Exit, c.Entry, c.Key, s.leadsTo); err != nil {
				logger.Debug("tunnels: no door for ", c.Device, ": ", err)
				return 0
			}
			s.run[pair] = d
			if s.opened != nil {
				s.opened()
			}
		}
		n := uint32(d.port)
		if d.heard(test) {
			n |= 1 << 16
		}
		return n
	}
	return 0
}

// ports lists them for the firewall: port by tunnel device.
func (s *doorSet) ports() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for pair, d := range s.run {
		out[s.want[pair].Device] = d.port
	}
	return out
}

// ---------- the entry's side ----------

// exitDoor is what an entry knows of the door at the other end.
type exitDoor struct {
	port  int
	notes bool // sealed packets get there over GRE
	next  time.Time
}

const (
	doorAskEvery = 15 * time.Second
	doorAskOld   = 30 * time.Second // the other end knows of no door, or hears no notes
)

// askDoor finds out about the door now and then.
func (c *carry) askDoor(ctx context.Context) {
	way := c.use()
	c.mu.Lock()
	sp, now, known := c.spec, time.Now(), c.theirs
	due := way != "" && sp.Echo > 0 && now.After(c.theirs.next)
	c.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	test := uint16(1+randomBytes(1)[0])<<8 | uint16(randomBytes(1)[0])
	if known.port > 0 && way == wayGRE {
		_ = c.sendNote(known.port, caller{from: test, test: true})
	}
	got := exitDoor{next: now.Add(doorAskOld)}
	if conn, err := c.dial(ctx, way, net.JoinHostPort(sp.Exit, strconv.Itoa(sp.Echo))); err == nil {
		n, _, err := askExit(conn, sp.Key, askDoor, uint32(test), 4*time.Second)
		conn.Close()
		if err == nil && n&0xffff > 0 {
			got = exitDoor{port: int(n & 0xffff), next: now.Add(doorAskEvery)}
			heard := n>>16 == 1
			switch {
			case known.port != got.port: // just found: make sure at once that notes get there
				c.deaf, got.next = 0, now.Add(time.Second)
			case way != wayGRE:
				got.notes = known.notes
			case heard:
				c.deaf, got.notes = 0, true
			default: // lost on the way, or a firewall in between
				c.deaf++
				got.notes = known.notes && c.deaf < 3
				got.next = now.Add(time.Second)
				if c.deaf > 5 {
					got.next = now.Add(doorAskOld)
				}
			}
		}
	} else {
		got = known // the way is in trouble, which says nothing about the door
		got.next = now.Add(doorAskEvery)
	}
	c.mu.Lock()
	if c.theirs.port != known.port { // it failed meanwhile
		got = exitDoor{next: now.Add(2 * time.Second)}
	}
	c.theirs = got
	c.mu.Unlock()
}

// noDoor forgets a door that does not open; the next look finds the new one.
func (c *carry) noDoor() {
	c.mu.Lock()
	c.theirs = exitDoor{next: time.Now().Add(time.Second)}
	c.mu.Unlock()
}

func (c *carry) sendNote(port int, who caller) error {
	sp := c.plan()
	d := net.Dialer{Timeout: time.Second, LocalAddr: &net.UDPAddr{IP: net.ParseIP(sp.Entry)}, Control: bindToDevice(sp.Device)}
	u, err := d.Dial("udp4", net.JoinHostPort(sp.Exit, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer u.Close()
	_, err = u.Write(sealCaller(callerAEAD(sp.Key), who))
	return err
}

// dialFor opens a client's connection to target over one way, with its
// address if the exit can take it.
func (c *carry) dialFor(ctx context.Context, way, target, client string) (net.Conn, error) {
	c.mu.Lock()
	sp, dr := c.spec, c.theirs
	c.mu.Unlock()
	ip, err := netip.ParseAddr(client)
	_, port, _ := net.SplitHostPort(target)
	to, err2 := strconv.ParseUint(port, 10, 16)
	if dr.port == 0 || way == wayGRE && !dr.notes || err != nil || err2 != nil {
		return c.dial(ctx, way, target)
	}
	who := caller{ip: ip.Unmap(), target: uint16(to)}
	conn, err := c.dial(ctx, way, net.JoinHostPort(sp.Exit, strconv.Itoa(dr.port)))
	if err != nil {
		c.noDoor()
		return c.dial(ctx, way, target)
	}
	if way != wayGRE {
		if _, err := conn.Write(sealCaller(callerAEAD(sp.Key), who)); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}
	who.from = uint16(conn.LocalAddr().(*net.TCPAddr).Port)
	if err := c.sendNote(dr.port, who); err != nil {
		conn.Close()
		return nil, err
	}
	go func() { // packets may get lost, and one that comes twice does no harm
		for _, wait := range []time.Duration{120 * time.Millisecond, 300 * time.Millisecond, 500 * time.Millisecond} {
			time.Sleep(wait)
			_ = c.sendNote(dr.port, who)
		}
	}()
	return conn, nil
}

// withStandIns adds what stands for the addresses to them.
func withStandIns(ips map[string]bool) map[string]bool {
	out := maps.Clone(ips)
	for ip := range ips {
		if s := standInFor(ip); s != "" {
			out[s] = false
		}
	}
	return out
}
