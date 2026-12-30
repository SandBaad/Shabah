package service

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

func testCarry(smart bool, kinds ...string) *carry {
	c := &carry{side: "entry", ways: map[string]*wayLive{}, conns: map[string]map[net.Conn]struct{}{}, cur: wayGRE}
	c.spec = CarrySpec{Pair: 1, Side: "entry", Smart: smart, Device: "shb1"}
	for _, k := range kinds {
		c.ways[k] = &wayLive{kind: k, rtt: -1}
	}
	return c
}

func TestWayChoice(t *testing.T) {
	c := testCarry(true, wayGRE, wayCover, wayCall)
	good := func(k string, ms int, n int) {
		for range n {
			c.note(k, time.Duration(ms)*time.Millisecond, nil)
		}
	}
	lost := errors.New("lost")
	good(wayGRE, 90, 3)
	good(wayCover, 100, 3)
	good(wayCall, 95, 3)
	now := time.Now()
	if c.decide(now); c.use() != wayGRE {
		t.Fatal("left a working way")
	}
	// one lost check is nothing
	c.note(wayGRE, 0, lost)
	if c.decide(now); c.use() != wayGRE {
		t.Fatal("left after a single lost check")
	}
	// a blackout of everything is no reason to change either
	c.note(wayGRE, 0, lost)
	c.note(wayCover, 0, lost)
	c.note(wayCall, 0, lost)
	if c.decide(now); c.cur != wayGRE || c.use() != "" {
		t.Fatal("changed the way although none works, or lets users into a dead one")
	}
	// GRE is gone: the cheaper of the others, and hanging connections end
	a, b := net.Pipe()
	defer b.Close()
	done := c.hold(wayGRE, a)
	good(wayCover, 100, 1)
	good(wayCall, 95, 1)
	c.decide(now)
	if c.use() != wayCover {
		t.Fatal("now over", c.use())
	}
	if _, err := a.Write([]byte{1}); err == nil {
		t.Error("a connection in the dead way is still open")
	}
	done()
	// back only after a rest and a good while
	good(wayGRE, 90, 50)
	if c.decide(now.Add(time.Minute)); c.use() != wayCover {
		t.Error("went back at once")
	}
	c.ways[wayGRE].since = now
	if c.decide(now.Add(wayHomeAfter + time.Second)); c.use() != wayGRE {
		t.Error("did not go back")
	}
	// the second failure makes the rest longer
	c.note(wayGRE, 0, lost)
	c.note(wayGRE, 0, lost)
	c.decide(now)
	if rest := c.ways[wayGRE].restAt.Sub(now); rest != 2*wayRest {
		t.Error("rest is", rest)
	}
	_, _, sw, _ := c.states()
	if len(sw) != 3 || sw[0].Why != "dead" || sw[1].Why != "back" {
		t.Error("changes", sw)
	}
}

func TestWayFixed(t *testing.T) {
	c := testCarry(false, wayGRE, wayCall)
	c.spec.Fixed = wayCall
	c.settle()
	for range 3 {
		c.note(wayGRE, time.Millisecond, nil)
		c.note(wayCall, 0, errors.New("lost"))
	}
	c.decide(time.Now())
	if c.cur != wayCall || c.use() != "" {
		t.Error("the choice was made by hand and still changed by itself")
	}
}

func TestWaysOfPair(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	old := vlessKeys
	vlessKeys = func() (string, string, error) { return "dec-secret", "enc-open", nil }
	defer func() { vlessKeys = old }()
	db := database.GetDB()
	n := model.Node{Name: "e", Role: "entry", Status: "active", PublicIP: "203.0.113.7", Info: `{"ports":[443],"cover":["www.example.com"]}`}
	db.Create(&n)
	(&SettingService{}).setString("tunnelEndpoint", "198.51.100.9")
	db.Create(&model.Relay{EntryNode: n.Id, ListenPort: 8443, TargetPort: 443, Mode: "private", Enable: true})
	ts := &TunnelService{}
	if _, err := ts.EnsurePair(n.Id, 0); err != nil {
		t.Fatal(err)
	}
	in, err := ts.CarriesFor(n.Id)
	if err != nil || len(in) != 1 || len(in[0].Ways) != 4 || in[0].Side != "entry" {
		t.Fatalf("%v %+v", err, in)
	}
	out, _ := ts.CarriesFor(0)
	again, _ := ts.CarriesFor(n.Id)
	if !carriesEqual(in, again) {
		t.Error("the plan changes by itself")
	}
	b, _ := json.Marshal(out)
	for _, w := range in[0].Ways {
		if w.Kind == wayCover && (w.Port == 443 || w.Port == 8443 || w.Name != "www.example.com") {
			t.Error("a port in use, or no site:", w)
		}
		for _, secret := range []string{w.Priv, w.Key} {
			if secret != "" && strings.Contains(string(b), secret) {
				t.Error(w.Kind, ": the exit got a key only the entry may have")
			}
		}
	}
	for _, c := range [][]CarrySpec{in, out} {
		if _, err := wayCoreConfig(c[0], 2000, "x"); err != nil {
			t.Error(err)
		}
	}
	// a port that turns out to be taken is replaced
	port := in[0].Ways[0].Port
	db.Model(&n).Update("info", `{"ports":[443],"cover":["www.example.com"],"tunnels":[{"pair":1,"ways":[{"kind":"cover","error":"busy"}]}]}`)
	in, _ = ts.CarriesFor(n.Id)
	if in[0].Ways[0].Port == port {
		t.Error("the taken port stayed")
	}
	// not automatic: only what is needed runs
	_ = ts.cs.settingService.setBool("smartTunnel", false)
	if in, _ = ts.CarriesFor(n.Id); len(in[0].Ways) != 0 {
		t.Error("ways run although they are off")
	}
	_ = ts.SetFixed(1, wayQuic)
	if in, _ = ts.CarriesFor(n.Id); len(in[0].Ways) != 1 || in[0].Fixed != wayQuic {
		t.Error("the chosen way is missing", in)
	}
	if ts.SetFixed(1, "nonsense") == nil {
		t.Error("took an unknown way")
	}
}

func TestAsk(t *testing.T) {
	s := startEchoAnswer(1, "127.0.0.1", freePort(t), "secret")
	defer s.close()
	dial := func() net.Conn {
		for range 50 {
			if c, err := net.Dial("tcp", s.addr); err == nil {
				return c
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("no answer")
		return nil
	}
	c := dial()
	if n, _, err := askExit(c, "secret", askEcho, 7, time.Second); n != 7 || err != nil {
		t.Error(n, err)
	}
	c = dial()
	if n, _, err := askExit(c, "secret", askBulk, 100000, time.Second); n != 100000 || err != nil {
		t.Error(n, err)
	}
	c = dial()
	if _, _, err := askExit(c, "other", askEcho, 7, time.Second); err == nil {
		t.Error("answered a stranger")
	}
	_, port, _ := net.SplitHostPort(s.addr)
	var n uint32
	for _, d := range port {
		n = n*10 + uint32(d-'0')
	}
	if got, _, _ := askExit(dial(), "secret", askPort, n, time.Second); got != 1 {
		t.Error("an open port counts as closed")
	}
	if got, _, _ := askExit(dial(), "secret", askPort, 1, time.Second); got != 0 {
		t.Error("a closed port counts as open")
	}
}

func TestRouteEnds(t *testing.T) {
	w := &endWatch{ends: map[RelayEnd]*endState{}, pairs: map[RelayEnd]RelayEnd{}}
	sp := RelaySpec{ID: 1, Target: "a:1", Backup: RelayEnd{Target: "b:1"}}
	w.pairs[sp.main()] = sp.Backup
	w.ends[sp.main()] = &endState{ok: true, conns: map[net.Conn]struct{}{}}
	w.ends[sp.Backup] = &endState{conns: map[net.Conn]struct{}{}}
	now := time.Now()
	first := func(from string) string { return w.order(sp, from)[0].Target }
	if first("1.1.1.1") != "a:1" {
		t.Error("the main server comes first")
	}
	w.note(sp.Backup, true, now)
	a, b := net.Pipe()
	defer b.Close()
	w.hold(sp.main(), a)
	w.note(sp.main(), false, now)
	if first("x") != "a:1" {
		t.Error("changed after one lost check")
	}
	w.note(sp.main(), false, now)
	if first("x") != "b:1" {
		t.Error("the backup is not used")
	}
	if _, err := a.Write([]byte{1}); err == nil {
		t.Error("connections to the lost server stay open")
	}
	w.note(sp.main(), true, now)
	if first("x") != "b:1" {
		t.Error("back at once")
	}
	w.note(sp.main(), true, now.Add(endSettle))
	if first("x") != "a:1" {
		t.Error("not back")
	}
	sp.Spread = true
	seen := map[string]int{}
	for i := range 200 {
		ip := net.IPv4(10, 0, byte(i), 1).String()
		if first(ip) != first(ip) {
			t.Fatal("the same user goes to both")
		}
		seen[first(ip)]++
	}
	if seen["a:1"] < 60 || seen["b:1"] < 60 {
		t.Error("not spread", seen)
	}
}

// The end of a client's connection has to reach the exit at once, also over the
// ways that go through the core: that takes a connection one can half-close.
func TestWayHalfClose(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ended := make(chan error, 1)
	go func() { // as much of a SOCKS server as it takes
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b := make([]byte, 64)
		_, _ = c.Read(b)
		_, _ = c.Write([]byte{5, 2})
		_, _ = c.Read(b)
		_, _ = c.Write([]byte{1, 0})
		_, _ = c.Read(b)
		_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, err = c.Read(b)
		ended <- err
	}()
	c := &carry{door: ln.Addr().(*net.TCPAddr).Port, pass: "x"}
	conn, err := c.dial(t.Context(), wayQuic, "10.0.0.1:80")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	half, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("%T cannot be closed in one direction", conn)
	}
	_ = half.CloseWrite()
	if err := <-ended; !errors.Is(err, io.EOF) {
		t.Fatal("the other side was not told: ", err)
	}
}
