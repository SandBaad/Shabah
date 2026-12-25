package service

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
)

// TestWaysLive runs both ends of a tunnel with real cores and cuts one way
// after the other. It needs root, iptables and SHABAH_CORE=/path/to/xray.
func TestWaysLive(t *testing.T) {
	core := os.Getenv("SHABAH_CORE")
	if core == "" {
		t.Skip("SHABAH_CORE is not set")
	}
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	if err := database.InitDB(filepath.Join(t.TempDir(), "x.db")); err != nil {
		t.Fatal(err)
	}
	wayBinary = func() string { return core }
	pingUsable = func() string { return "" }
	cert, key, _, err := wayCert()
	if err != nil {
		t.Fatal(err)
	}
	pair, _ := tls.X509KeyPair([]byte(cert), []byte(key))
	site, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}, NextProtos: []string{"h2", "http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(site, http.NotFoundHandler())
	coverTarget = func(string) string { return site.Addr().String() }
	old := vlessKeys
	defer func() { vlessKeys = old }()

	// the core's own keys
	out, err := exec.Command(core, "vlessenc").Output()
	if err != nil {
		t.Fatal(err)
	}
	m := encLine.FindAllStringSubmatch(string(out), 2)
	vlessKeys = func() (string, string, error) { return m[0][2], m[1][2], nil }

	const entry, exit = "127.0.0.77", "127.0.0.88"
	in := CarrySpec{Pair: 1, Side: "entry", Remote: "127.0.0.1", Exit: exit, Entry: entry, Device: "lo", Echo: 33999, Key: "k", Smart: true}
	ex := in
	ex.Side, ex.Remote = "exit", "127.0.0.1"
	taken := map[int]bool{443: true}
	for _, k := range wayKinds[1:] {
		w, err := newWay(k, taken)
		if err != nil {
			t.Fatal(err)
		}
		if k == wayCover {
			w.Name = "www.example.org"
		}
		in.Ways = append(in.Ways, w)
		ex.Ways = append(ex.Ways, w)
	}
	// somebody at the exit
	ln, err := net.Listen("tcp", exit+":33998")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); c.Close() }()
		}
	}()
	drop := func(args ...string) {
		a := append([]string{"-I", "INPUT"}, args...)
		if b, err := exec.Command("iptables", a...).CombinedOutput(); err != nil {
			t.Fatal(string(b))
		}
		a[0] = "-D"
		t.Cleanup(func() { exec.Command("iptables", a...).Run() })
	}
	ends := &carrySet{run: map[int]*carry{}}
	mine := &carrySet{run: map[int]*carry{}}
	ends.Apply([]CarrySpec{ex})
	mine.Apply([]CarrySpec{in})
	defer func() { mine.Apply(nil); ends.Apply(nil) }()
	c := mine.of(1)
	show := func(when string) {
		cur, ways, _, _ := c.states()
		fmt.Printf("%-22s now %-6s", when, cur)
		for _, w := range ways {
			fmt.Printf(" %s:%v/%dms/%dKB/s%s", w.Kind, w.OK, w.RTT, w.KBps, w.Error)
		}
		fmt.Println()
	}
	time.Sleep(14 * time.Second)
	show("all open")
	_, ways, _, _ := c.states()
	for _, w := range ways {
		if !w.OK {
			t.Errorf("%s does not work: %+v", w.Kind, w)
		}
	}
	port := func(k string) string {
		for _, w := range in.Ways {
			if w.Kind == k {
				return fmt.Sprint(w.Port)
			}
		}
		return ""
	}
	cuts := [][]string{
		{"-s", entry, "-d", exit, "-p", "tcp"},
		{"-p", "tcp", "--dport", port(wayCover)},
		{"-p", "udp", "--dport", port(wayQuic)},
		{"-p", "udp", "--dport", port(wayCall)},
	}
	for i, cut := range cuts {
		way := c.use()
		conn, err := c.dial(t.Context(), way, exit+":33998")
		if err != nil {
			t.Fatal(way, err)
		}
		release := c.hold(way, conn)
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		b := make([]byte, 4)
		if _, err := conn.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(conn, b); err != nil {
			t.Fatal(way, err)
		}
		start := time.Now()
		drop(append(cut, "-j", "DROP")...)
		for c.use() == way || c.use() == "" {
			if time.Since(start) > time.Minute {
				show("stuck")
				t.Fatalf("still on %s", way)
			}
			time.Sleep(50 * time.Millisecond)
		}
		fmt.Printf("cut %d: %s -> %s after %.1f s\n", i+1, way, c.use(), time.Since(start).Seconds())
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := conn.Read(b); err == nil || isTimeout(err) {
			t.Error("the connection in the dead way was not closed")
		}
		release()
		show("")
	}
	if c.use() != wayPing {
		t.Error("the last way is not in use")
	}
}

func isTimeout(err error) bool {
	n, ok := err.(net.Error)
	return ok && n.Timeout()
}
