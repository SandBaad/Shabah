package service

import (
	"net"
	"testing"
	"time"
)

func TestCutOff(t *testing.T) {
	l, err := net.Listen("tcp", ":0") // like the core: one socket for IPv4 and IPv6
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
			defer c.Close()
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	dial := func(from string) net.Conn {
		c, err := (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}).Dial("tcp4", net.JoinHostPort("127.0.0.1", itoaPort(port)))
		if err != nil {
			t.Skip(err)
		}
		return c
	}
	open := func(c net.Conn) bool {
		_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		ne, ok := err.(net.Error)
		return ok && ne.Timeout()
	}
	a, b := dial("127.0.0.71"), dial("127.0.0.72")
	defer a.Close()
	defer b.Close()
	time.Sleep(100 * time.Millisecond)
	if !cutOff(nil, "1") {
		t.Error("nobody online: nothing to do")
	}
	if cutOff([]string{"127.0.0.71"}, "1,2-3") || !open(a) {
		t.Error("another port was touched")
	}
	if !cutOff([]string{"127.0.0.71"}, "9,"+itoaPort(port)) {
		t.Skip("this kernel does not close connections for us; the core restarts instead")
	}
	if open(a) || !open(b) {
		t.Error("exactly the one address had to go")
	}
	if cutOff([]string{"203.0.113.9"}, itoaPort(port)) {
		t.Error("an address without a connection must be reported")
	}
}

func itoaPort(p int) string { return (&net.TCPAddr{Port: p}).String()[1:] }
