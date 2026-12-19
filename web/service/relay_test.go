package service

import (
	"bufio"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestRelayPassesTraffic(t *testing.T) {
	// the "exit": an echo server
	exit, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer exit.Close()
	go func() {
		for {
			c, err := exit.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				b := bufio.NewReader(c)
				l, _ := b.ReadString('\n')
				c.Write([]byte("echo:" + l))
			}(c)
		}
	}()
	port := freePort(t)
	m := newRelayManager()
	m.Apply([]RelaySpec{{ID: 1, Listen: port, Target: exit.Addr().String()}})
	defer m.Apply(nil)

	var c net.Conn
	for i := 0; i < 50; i++ { // listener starts in the background
		if c, err = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("relay not listening: %v", err)
	}
	c.Write([]byte("hello\n"))
	got, _ := bufio.NewReader(c).ReadString('\n')
	c.Close()
	if got != "echo:hello\n" {
		t.Fatalf("got %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	st := m.Status()
	if len(st) != 1 || st[0].Total != 1 || st[0].Bytes == 0 {
		t.Fatalf("status %+v", st)
	}
	// removing the route closes the port
	m.Apply(nil)
	time.Sleep(50 * time.Millisecond)
	if c2, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond); err == nil {
		c2.Close()
		t.Fatal("port still open after the route was removed")
	}
}

func TestRelayUnreachableExitIsReported(t *testing.T) {
	port := freePort(t)
	dead := freePort(t) // nothing listens here
	m := newRelayManager()
	m.Apply([]RelaySpec{{ID: 7, Listen: port, Target: "127.0.0.1:" + strconv.Itoa(dead)}})
	defer m.Apply(nil)
	time.Sleep(100 * time.Millisecond)
	if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
		c.Close()
	}
	time.Sleep(200 * time.Millisecond)
	if st := m.Status(); len(st) != 1 || st[0].Error == "" {
		t.Fatalf("want an error, got %+v", st)
	}
}

func TestRelayValidation(t *testing.T) {
	cs := newClusterForTest(t)
	exitNode, _, _ := enroll(t, cs, "Nuremberg", "exit")
	rs := &RelayService{}
	if err := rs.Save(&model.Relay{EntryNode: 0, ListenPort: 0, ExitNode: exitNode.Id, TargetPort: 443}); err != ErrRelayPort {
		t.Fatalf("port: %v", err)
	}
	if err := rs.Save(&model.Relay{EntryNode: exitNode.Id, ListenPort: 443, ExitNode: exitNode.Id, TargetPort: 443}); err != ErrRelaySame {
		t.Fatalf("same: %v", err)
	}
	if err := rs.Save(&model.Relay{EntryNode: 99, ListenPort: 443, ExitNode: 0, TargetPort: 443}); err != ErrRelayNode {
		t.Fatalf("unknown node: %v", err)
	}
	// private route without known public IPs is refused, not half-built
	if err := rs.Save(&model.Relay{EntryNode: exitNode.Id, ListenPort: 2090, ExitNode: 0, TargetPort: 443, Enable: true}); err != ErrTunnelEndpoint {
		t.Fatalf("private without endpoints: %v", err)
	}
	r := &model.Relay{EntryNode: exitNode.Id, ListenPort: 2083, ExitNode: 0, TargetHost: "203.0.113.9", TargetPort: 443, Mode: "direct", Enable: true}
	if err := rs.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := rs.Save(&model.Relay{EntryNode: exitNode.Id, ListenPort: 2083, ExitNode: 0, TargetPort: 8443}); err != ErrRelayInUse {
		t.Fatalf("port reuse: %v", err)
	}
	specs, err := rs.SpecsFor(exitNode.Id)
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 1 || specs[0].Target != "203.0.113.9:443" || specs[0].Listen != 2083 {
		t.Fatalf("specs %+v", specs)
	}
}

func echoServer(t *testing.T, prefix string) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				b := bufio.NewReader(c)
				for {
					line, err := b.ReadString('\n')
					if err != nil {
						return
					}
					c.Write([]byte(prefix + line))
				}
			}(c)
		}
	}()
	return l
}

func dialRetry(t *testing.T, port int) net.Conn {
	t.Helper()
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			return c
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("port %d never opened", port)
	return nil
}

func ask(t *testing.T, c net.Conn, msg string) string {
	t.Helper()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	c.Write([]byte(msg + "\n"))
	got, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	return got
}

func TestRelayTargetSwapKeepsListener(t *testing.T) {
	a, b := echoServer(t, "A:"), echoServer(t, "B:")
	defer a.Close()
	defer b.Close()
	port := freePort(t)
	m := newRelayManager()
	defer m.Apply(nil)
	m.Apply([]RelaySpec{{ID: 1, Listen: port, Target: a.Addr().String()}})
	old := dialRetry(t, port)
	defer old.Close()
	if got := ask(t, old, "x"); got != "A:x\n" {
		t.Fatalf("got %q", got)
	}
	m.Apply([]RelaySpec{{ID: 1, Listen: port, Target: b.Addr().String()}})
	// the open flow keeps going to A, new flows go to B, with no 15-second gap
	if got := ask(t, old, "y"); got != "A:y\n" {
		t.Fatalf("open flow broke: %q", got)
	}
	nw := dialRetry(t, port)
	defer nw.Close()
	if got := ask(t, nw, "z"); got != "B:z\n" {
		t.Fatalf("new flow went to %q", got)
	}
}

func TestRelayStopClosesIdleFlowsAndPort(t *testing.T) {
	a := echoServer(t, "A:")
	defer a.Close()
	port := freePort(t)
	m := newRelayManager()
	m.Apply([]RelaySpec{{ID: 1, Listen: port, Target: a.Addr().String()}})
	c := dialRetry(t, port)
	defer c.Close()
	ask(t, c, "hi")
	// half-close from the client: the exit keeps its side open and quiet
	c.(*net.TCPConn).CloseWrite()
	time.Sleep(50 * time.Millisecond)
	m.Apply(nil) // must not hang on the quiet flow
	deadline := time.Now().Add(2 * time.Second)
	for m.flows.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if m.flows.Load() != 0 {
		t.Fatalf("flow still counted after stop: %d", m.flows.Load())
	}
	// the port is free again right away (rebind does not wait 15 s)
	l, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("port not released: %v", err)
	}
	l.Close()
}

func TestRelayPerSourceLimit(t *testing.T) {
	a := echoServer(t, "A:")
	defer a.Close()
	old := relayPerSourceMax
	relayPerSourceMax = 2
	defer func() { relayPerSourceMax = old }()
	port := freePort(t)
	m := newRelayManager()
	defer m.Apply(nil)
	m.Apply([]RelaySpec{{ID: 1, Listen: port, Target: a.Addr().String()}})
	c1, c2 := dialRetry(t, port), dialRetry(t, port)
	defer c1.Close()
	defer c2.Close()
	ask(t, c1, "1")
	ask(t, c2, "2")
	c3 := dialRetry(t, port)
	defer c3.Close()
	c3.SetDeadline(time.Now().Add(time.Second))
	c3.Write([]byte("3\n"))
	if _, err := bufio.NewReader(c3).ReadString('\n'); err == nil {
		t.Fatal("third flow from one address should be refused")
	}
	if st := m.Status(); st[0].Rejected != 1 {
		t.Fatalf("rejected = %d", st[0].Rejected)
	}
}

func TestEnabledRouteNeedsDestination(t *testing.T) {
	cs := newClusterForTest(t)
	entry, _, _ := enroll(t, cs, "Shelter", "entry")
	exit, _, _ := enroll(t, cs, "Falkenstein", "backup") // never reported: no address yet
	rs := &RelayService{}
	if err := rs.Save(&model.Relay{EntryNode: entry.Id, ListenPort: 2083, ExitNode: exit.Id, TargetPort: 443, Mode: "direct", Enable: true}); err != ErrRelayTarget {
		t.Fatalf("want ErrRelayTarget, got %v", err)
	}
	// a draft (disabled) can be saved and enabled later
	if err := rs.Save(&model.Relay{EntryNode: entry.Id, ListenPort: 2083, ExitNode: exit.Id, TargetPort: 443}); err != nil {
		t.Fatal(err)
	}
}

func TestSpecsForReportsStorageErrors(t *testing.T) {
	newClusterForTest(t)
	sqlDB, _ := database.GetDB().DB()
	sqlDB.Close()
	if _, err := (&RelayService{}).SpecsFor(1); err == nil {
		t.Fatal("a failed read must be an error, not an empty route list")
	}
}
