package service

import (
	"bufio"
	"net"
	"strconv"
	"testing"
	"time"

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
	m := &relayManager{runs: map[int]*relayRunner{}}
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
	m := &relayManager{runs: map[int]*relayRunner{}}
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
	r := &model.Relay{EntryNode: exitNode.Id, ListenPort: 2083, ExitNode: 0, TargetHost: "203.0.113.9", TargetPort: 443, Enable: true}
	if err := rs.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := rs.Save(&model.Relay{EntryNode: exitNode.Id, ListenPort: 2083, ExitNode: 0, TargetPort: 8443}); err != ErrRelayInUse {
		t.Fatalf("port reuse: %v", err)
	}
	specs := rs.SpecsFor(exitNode.Id)
	if len(specs) != 1 || specs[0].Target != "203.0.113.9:443" || specs[0].Listen != 2083 {
		t.Fatalf("specs %+v", specs)
	}
}
