package service

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alireza0/x-ui/iplimit"
	"github.com/alireza0/x-ui/xray"
)

func TestCallerIsSealed(t *testing.T) {
	a, b := callerAEAD("one"), callerAEAD("two")
	who := caller{ip: netip.MustParseAddr("5.116.7.8"), target: 443, from: 40123}
	s := sealCaller(a, who)
	if len(s) != callerSealed || strings.Contains(string(s), string(who.ip.AsSlice())) {
		t.Fatal("the address can be read on the way")
	}
	if got, ok := openCaller(a, s); !ok || got != who {
		t.Fatalf("came out as %+v, %v", got, ok)
	}
	if _, ok := openCaller(b, s); ok {
		t.Fatal("another tunnel's key opens it")
	}
	s[20] ^= 1
	if _, ok := openCaller(a, s); ok {
		t.Fatal("a changed one is taken")
	}
	six := caller{ip: netip.MustParseAddr("2a01:5ec0::9"), target: 8443}
	if got, ok := openCaller(a, sealCaller(a, six)); !ok || got != six {
		t.Fatalf("IPv6 came out as %+v", got)
	}
}

func freshCallers(t *testing.T) {
	old := callers
	callers = &standIns{real: map[netip.Addr]netip.Addr{}, seen: map[netip.Addr]time.Time{}}
	t.Cleanup(func() { callers = old })
}

func TestStandIns(t *testing.T) {
	freshCallers(t)
	seen := map[netip.Addr]netip.Addr{}
	for i := range 20000 {
		ip := netip.AddrFrom4([4]byte{5, 116, byte(i >> 8), byte(i)})
		s := callers.of(ip)
		if !s.IsLoopback() || s.As4()[1] == 0 || s.String() == "127.0.0.1" {
			t.Fatal(s, "is no stand-in")
		}
		if other, ok := seen[s]; ok {
			t.Fatal(ip, "and", other, "share", s)
		}
		seen[s] = ip
		if callers.of(ip) != s || RealAddr(s.String()) != ip.String() || standInFor(ip.String()) != s.String() {
			t.Fatal("not the same again for", ip)
		}
	}
	for _, ip := range []string{"127.0.0.1", "10.213.0.1", "5.1.1.1", "", "[::1]", "127.200.1.1"} {
		if RealAddr(ip) != ip {
			t.Error(ip, "became", RealAddr(ip))
		}
	}
	six := callers.of(netip.MustParseAddr("2a01:5ec0::9"))
	users := []xray.OnlineUserInfo{{Email: "a", IPs: map[string]int64{standInFor("5.116.0.1"): 7, "9.9.9.9": 3, six.String(): 5}}, {Email: "b", IPs: map[string]int64{"5.116.0.1": 9, standInFor("5.116.0.1"): 8}}}
	realUsers(users)
	if len(users[0].IPs) != 3 || users[0].IPs["5.116.0.1"] != 7 || users[0].IPs["9.9.9.9"] != 3 || users[0].IPs["[2a01:5ec0::9]"] != 5 {
		t.Error("online list:", users[0].IPs)
	}
	if len(users[1].IPs) != 1 || users[1].IPs["5.116.0.1"] != 9 {
		t.Error("one address over two ways:", users[1].IPs)
	}
}

// an inbound that writes down from where it is reached, and echoes
func hearing(t *testing.T, addr string) (string, chan string) {
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Skip("no second local address here: ", err)
	}
	t.Cleanup(func() { ln.Close() })
	from := make(chan string, 50)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
			from <- host
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String(), from
}

func TestDoorKeepsClientsAddresses(t *testing.T) {
	freshCallers(t)
	const exit, entry = "127.0.0.2", "127.0.0.3"
	target, from := hearing(t, exit+":0")
	_, port, _ := net.SplitHostPort(target)
	n, _ := strconv.Atoi(port)
	key := "k1"
	set := doors
	doors = &doorSet{run: map[int]*door{}, leadsTo: func(p uint16) bool { return int(p) == n }}
	defer func() { doors.apply(nil); doors = set }()
	spec := CarrySpec{Pair: 1, Side: "exit", Exit: exit, Entry: entry, Echo: 1, Key: key, Device: "shb1"}
	doors.apply([]CarrySpec{spec})
	got := doors.ask(exit, 0)
	if got == 0 || got>>16 != 0 {
		t.Fatal("asked for the door:", got)
	}
	dr := int(got & 0xffff)
	if again := doors.ask(exit, 0); again != got || doors.ports()["shb1"] != dr {
		t.Fatal("another door the second time")
	}
	if doors.ask("127.0.0.9", 0) != 0 {
		t.Fatal("a door for a tunnel that is not there")
	}

	c := testCarry(true, wayGRE)
	c.spec = CarrySpec{Pair: 1, Side: "entry", Exit: exit, Entry: entry, Key: key}
	c.theirs = exitDoor{port: dr}
	talk := func(conn net.Conn, err error) error {
		if err != nil {
			return err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
		if _, err := conn.Write([]byte("hello")); err != nil {
			return err
		}
		b := make([]byte, 5)
		_, err = io.ReadFull(conn, b)
		return err
	}
	// GRE before it is known whether notes arrive: straight there, as it used to be
	if err := talk(c.dialFor(t.Context(), wayGRE, target, "5.116.7.8")); err != nil {
		t.Fatal(err)
	}
	if ip := <-from; ip != entry {
		t.Fatal("came from", ip)
	}
	if err := c.sendNote(dr, caller{from: 77, test: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if doors.ask(exit, 77)>>16 != 1 || doors.ask(exit, 78)>>16 != 0 {
		t.Fatal("test notes are not told apart")
	}
	c.theirs.notes = true
	for _, client := range []string{"5.116.7.8", "2a01:5ec0::9", "::ffff:5.116.7.9"} {
		if err := talk(c.dialFor(t.Context(), wayGRE, target, client)); err != nil {
			t.Fatal(client, err)
		}
		want := netip.MustParseAddr(client).Unmap().String()
		if ip := RealAddr(<-from); ip != want {
			t.Fatal("came from", ip, "not", want)
		}
	}
	// the other ways end on the exit itself
	conn, err := net.Dial("tcp4", net.JoinHostPort(exit, strconv.Itoa(dr)))
	if err == nil {
		_, err = conn.Write(sealCaller(callerAEAD(key), caller{ip: netip.MustParseAddr("2.177.1.1"), target: uint16(n)}))
	}
	if err := talk(conn, err); err != nil {
		t.Fatal(err)
	}
	if ip := RealAddr(<-from); ip != "2.177.1.1" {
		t.Fatal("came from", ip)
	}
	// nobody gets through it with another key, or to another port
	for name, m := range map[string][]byte{
		"key":  sealCaller(callerAEAD("k2"), caller{ip: netip.MustParseAddr("2.177.1.1"), target: uint16(n)}),
		"port": sealCaller(callerAEAD(key), caller{ip: netip.MustParseAddr("2.177.1.1"), target: 22}),
	} {
		conn, err := net.Dial("tcp4", net.JoinHostPort(exit, strconv.Itoa(dr)))
		if err == nil {
			_, err = conn.Write(m)
		}
		if talk(conn, err) == nil {
			t.Error("got through with a wrong", name)
		}
	}
	// a door that is gone: users go straight there at once
	doors.apply(nil)
	time.Sleep(50 * time.Millisecond)
	if err := talk(c.dialFor(t.Context(), wayGRE, target, "5.116.7.8")); err != nil {
		t.Fatal("no way without the door:", err)
	}
	if ip := <-from; ip != entry || c.theirs.port != 0 {
		t.Fatal("came from", ip, "and the door is still", c.theirs.port)
	}
}

// exitStub answers checks like an exit, while it is on.
func exitStub(t *testing.T, key string, once bool) (int, *atomic.Bool, *atomic.Int64) {
	ln, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { ln.Close() })
	on, conns := &atomic.Bool{}, &atomic.Int64{}
	on.Store(true)
	s := &echoAnswer{key: key}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			go func() {
				defer c.Close()
				for on.Load() {
					if !s.one(gate{c, on}, "127.0.0.2") || once {
						return
					}
				}
				time.Sleep(3 * time.Second)
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, on, conns
}

// gate swallows what goes out while it is shut, as a filter does.
type gate struct {
	net.Conn
	on *atomic.Bool
}

func (g gate) Write(b []byte) (int, error) {
	if !g.on.Load() {
		return len(b), nil
	}
	return g.Conn.Write(b)
}

func TestLostWayIsNoticedFast(t *testing.T) {
	for _, once := range []bool{false, true} { // a new exit, and one of an older version
		key := "k"
		port, on, conns := exitStub(t, key, once)
		c := testCarry(true, wayGRE, wayCover)
		c.spec = CarrySpec{Pair: 1, Side: "entry", Smart: true, Exit: "127.0.0.2", Entry: "127.0.0.3", Echo: port, Key: key}
		c.bulkAt = time.Now().Add(time.Hour)
		c.theirs.next = time.Now().Add(time.Hour)
		ctx, cancel := context.WithCancel(t.Context())
		// the other way answers all the time
		c.ways[wayCover].asking = true
		go func() {
			for ctx.Err() == nil {
				c.note(wayCover, 100*time.Millisecond, nil)
				time.Sleep(200 * time.Millisecond)
			}
		}()
		go c.watch(ctx)
		time.Sleep(3500 * time.Millisecond)
		if c.use() != wayGRE {
			t.Fatal("left a working way for", c.use())
		}
		if n := conns.Load(); !once && n > 3 {
			t.Errorf("%d connections for a handful of checks", n)
		}
		on.Store(false)
		start := time.Now()
		for c.use() != wayCover && time.Since(start) < 10*time.Second {
			time.Sleep(20 * time.Millisecond)
		}
		if took := time.Since(start); took > 3600*time.Millisecond {
			t.Errorf("changed over after %v (older exit: %v)", took, once)
		} else {
			t.Log("changed over after", took)
		}
		cancel()
	}
}

type blockList struct {
	iplimit.Firewall
	keys []iplimit.BlockKey
}

func (b *blockList) Block(k iplimit.BlockKey) error { b.keys = append(b.keys, k); return nil }

func TestBlocksReachClientsBehindAnEntry(t *testing.T) {
	freshCallers(t)
	fw := &blockList{}
	old := ipLimitFw
	ipLimitFw = fw
	defer func() { ipLimitFw = old }()
	s := callers.of(netip.MustParseAddr("5.116.7.8")).String()
	_ = blockIP("5.116.7.8", 443)
	_ = blockIP("5.116.7.9", 443) // came straight here
	if len(fw.keys) != 3 || fw.keys[1].IP != s || fw.keys[2].IP != "5.116.7.9" {
		t.Fatal(fw.keys)
	}
}
