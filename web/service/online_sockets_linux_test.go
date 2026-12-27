package service

import (
	"net"
	"testing"
	"time"

	"github.com/alireza0/x-ui/xray"
)

// A connection the core is silent about still counts while the kernel carries
// data on it, but only for an address that belongs to one user.
func TestSplicedConnectionIsActive(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("data"))
			defer c.Close()
		}
	}()
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.77")}}
	c, err := d.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Skip(err)
	}
	defer c.Close()
	_, _ = c.Read(make([]byte, 4))
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	seen, ok := readSockets(map[uint16]bool{port: true})
	if !ok || !seen["127.0.0.77"].open {
		t.Skip("socket information is not available here")
	}
	if other, _ := readSockets(map[uint16]bool{port + 1: true}); other["127.0.0.77"].open {
		t.Error("another port's connection counted")
	}
	user := func(e string) xray.OnlineUserInfo {
		return xray.OnlineUserInfo{Email: e, IPs: map[string]int64{"127.0.0.77": 1}}
	}
	one := []xray.OnlineUserInfo{user("a")}
	markSpliced(one, seen)
	if !one[0].Active {
		t.Error("a carried connection must count")
	}
	two := []xray.OnlineUserInfo{user("a"), user("b")}
	markSpliced(two, seen)
	if two[0].Active || two[1].Active {
		t.Error("nobody can tell whose connection this is")
	}
	c.Close() // the client leaves, the server has not closed its side
	time.Sleep(50 * time.Millisecond)
	if seen, _ = readSockets(map[uint16]bool{port: true}); seen["127.0.0.77"].open {
		t.Error("a client that left still counts as connected")
	} else if _, known := seen["127.0.0.77"]; !known {
		t.Error("what is left of its connection is not seen")
	}
}
