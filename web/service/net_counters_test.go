package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shirou/gopsutil/v4/net"
)

func TestSumTraffic(t *testing.T) {
	nic := func(name string, sent, recv uint64) net.IOCountersStat {
		return net.IOCountersStat{Name: name, BytesSent: sent, BytesRecv: recv}
	}
	virtual := func(names ...string) func(string) bool {
		return func(name string) bool {
			for _, n := range names {
				if n == name {
					return true
				}
			}
			return false
		}
	}
	for _, c := range []struct {
		what       string
		stats      []net.IOCountersStat
		virtual    func(string) bool
		sent, recv uint64
	}{
		{"loopback and tunnels stay out", []net.IOCountersStat{nic("lo", 900, 900), nic("eth0", 10, 20), nic("wg0", 7, 7), nic("docker0", 5, 5)}, virtual("lo", "wg0", "docker0"), 10, 20},
		{"two real cards add up", []net.IOCountersStat{nic("lo", 900, 900), nic("eth0", 10, 20), nic("eth1", 1, 2)}, virtual("lo"), 11, 22},
		{"a container without a real card", []net.IOCountersStat{nic("lo", 900, 900), nic("venet0", 10, 20)}, virtual("lo", "venet0"), 10, 20},
		{"a real card that has done nothing", []net.IOCountersStat{nic("lo", 900, 900), nic("eth0", 0, 0), nic("tun0", 5, 5)}, virtual("lo", "tun0"), 0, 0},
		{"nothing", nil, virtual(), 0, 0},
	} {
		if sent, recv := sumTraffic(c.stats, c.virtual); sent != c.sent || recv != c.recv {
			t.Errorf("%s: %d/%d, want %d/%d", c.what, sent, recv, c.sent, c.recv)
		}
	}
}

// Moving a lot inside the machine must not show up as traffic of the server.
func TestServerTrafficIgnoresLoopback(t *testing.T) {
	const size = 64 << 20
	body := make([]byte, size)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
	defer srv.Close()
	before, _, err := serverTraffic()
	if err != nil {
		t.Skip(err)
	}
	r, err := (&http.Client{Transport: &http.Transport{}}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := io.Copy(io.Discard, r.Body)
	r.Body.Close()
	after, _, err := serverTraffic()
	if err != nil || n != size {
		t.Fatal(n, err)
	}
	if after-before > size/2 {
		t.Errorf("%d bytes moved inside the machine, the server's total rose by %d", n, after-before)
	}
}
