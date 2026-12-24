package service

import (
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

func TestTunnelPairAllocation(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	ts := &TunnelService{}
	a, err := ts.EnsurePair(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := ts.EnsurePair(1, 0)
	if again.Id != a.Id || again.Net != a.Net {
		t.Fatalf("same pair must keep its tunnel: %+v %+v", a, again)
	}
	b, err := ts.EnsurePair(2, 0)
	if err != nil || b.Net == a.Net || b.Key == 0 {
		t.Fatalf("second pair: %+v %v", b, err)
	}
	if !strings.HasPrefix(a.Net, "10.213.") || a.MTU != 1472 {
		t.Fatalf("unexpected pair %+v", a)
	}
	e, x, err := pairAddrs("10.213.0.4/30")
	if err != nil || e != "10.213.0.5" || x != "10.213.0.6" {
		t.Fatalf("pairAddrs: %s %s %v", e, x, err)
	}
	// no enabled private route -> pairs are pruned
	if err := ts.Prune(); err != nil {
		t.Fatal(err)
	}
	var n int64
	database.GetDB().Model(&model.TunnelPair{}).Count(&n)
	if n != 0 {
		t.Fatalf("unused pairs left: %d", n)
	}
}

func fakeIP(links map[string]bool, tunnelShow string, calls *[]string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		c := strings.Join(args, " ")
		*calls = append(*calls, c)
		switch {
		case c == "tunnel show":
			return tunnelShow, nil
		case strings.HasPrefix(c, "link show dev "):
			if links[args[3]] {
				return "", nil
			}
			return "", errors.New("no such device")
		case strings.HasPrefix(c, "tunnel add "):
			links[args[2]] = true
		case strings.HasPrefix(c, "link del "):
			delete(links, args[2])
		}
		return "", nil
	}
}

func spec(pair int, key uint32) TunnelSpec {
	return TunnelSpec{Pair: pair, Name: "shb" + strconv.Itoa(pair), Local: "198.51.100.1", Remote: "203.0.113.9", Key: key, Addr: "10.213.0.1", Peer: "10.213.0.2", MTU: 1472, Side: "entry"}
}

func TestTunnelOwnership(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	var calls []string
	links := map[string]bool{"shb2": true} // someone else's interface with our name pattern
	m := &tunnelManager{owned: map[string]TunnelSpec{}, status: map[int]*TunnelStatus{}, run: fakeIP(links, "", &calls)}
	m.Apply([]TunnelSpec{spec(1, 77), spec(2, 78)})
	if !links["shb1"] || !m.Healthy(1) {
		t.Fatal("own tunnel not created")
	}
	if m.Healthy(2) {
		t.Fatal("a foreign interface must not be adopted")
	}
	m.Apply(nil)
	if links["shb1"] {
		t.Fatal("own tunnel not removed")
	}
	if !links["shb2"] {
		t.Fatal("foreign interface was removed")
	}
	for _, c := range calls {
		if c == "link del shb2" {
			t.Fatal("tried to delete a foreign interface")
		}
	}
}

func TestTunnelKeyCollision(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	var calls []string
	show := "gre1: gre/ip remote 203.0.113.9 local 198.51.100.1 ttl 255 key 77\n"
	m := &tunnelManager{owned: map[string]TunnelSpec{}, status: map[int]*TunnelStatus{}, run: fakeIP(map[string]bool{}, show, &calls)}
	m.Apply([]TunnelSpec{spec(1, 77)})
	if m.Healthy(1) {
		t.Fatal("must refuse a key another tunnel already uses")
	}
	m.Apply([]TunnelSpec{spec(1, 99)})
	if !m.Healthy(1) {
		t.Fatal("a different key should work")
	}
}

func TestRelayPrivateFailsClosed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var hits atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Close()
		}
	}()
	m := newRelayManager()
	defer m.Apply(nil)
	// pair 99 has no tunnel on this host: the flow must not be dialled at all
	port := freePort(t)
	m.Apply([]RelaySpec{{ID: 1, Listen: port, Target: ln.Addr().String(), Pair: 99, Local: "127.0.0.1", Device: "lo"}})
	var c net.Conn
	for i := 0; i < 50; i++ {
		if c, err = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err == nil {
		buf := make([]byte, 1)
		_, _ = c.Read(buf)
		c.Close()
	}
	if hits.Load() != 0 {
		t.Fatal("private route reached the target without a healthy tunnel")
	}
}

func TestShareAddressForPrivateRoute(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	n := &model.Node{Name: "Sheelter", Role: "entry", Status: "active", PublicIP: "203.0.113.20"}
	if err := db.Create(n).Error; err != nil {
		t.Fatal(err)
	}
	p, err := (&TunnelService{}).EnsurePair(n.Id, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, xa, _ := pairAddrs(p.Net)
	db.Create(&model.Relay{EntryNode: n.Id, ListenPort: 2087, ExitNode: 0, TargetPort: 2087, Mode: "private", Enable: true})
	mine := &model.Inbound{Port: 2087, Listen: xa, Protocol: "vless", Tag: "a", StreamSettings: `{"network":"tcp"}`}
	typed := &model.Inbound{Port: 2087, Listen: xa, Protocol: "vless", Tag: "b", StreamSettings: `{"externalProxy":[{"dest":"my.host","port":1}]}`}
	db.Create(mine)
	db.Create(typed)
	SyncShareAddresses()
	db.First(mine, mine.Id)
	db.First(typed, typed.Id)
	if !strings.Contains(mine.StreamSettings, "203.0.113.20") || !strings.Contains(mine.StreamSettings, "2087") {
		t.Fatalf("share address not filled: %s", mine.StreamSettings)
	}
	if !strings.Contains(typed.StreamSettings, "my.host") || strings.Contains(typed.StreamSettings, "94.184") {
		t.Fatalf("an address the admin typed was replaced: %s", typed.StreamSettings)
	}
}

func TestInviteWithControlLink(t *testing.T) {
	cs := newClusterForTest(t)
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	var calls []string
	old := ctlLinks.run
	ctlLinks.run = fakeIP(map[string]bool{}, "", &calls)
	defer func() { clusterStart.Wait(); ctlLinks.run = old }()
	if err := cs.settingService.setString("tunnelEndpoint", "198.51.100.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Invite("Bad", "entry", "", "10.0.0.5"); !errors.Is(err, ErrPeerIP) {
		t.Fatalf("private peer IP accepted: %v", err)
	}
	inv, err := cs.Invite("Sheelter", "entry", "", "203.0.113.20")
	if err != nil {
		t.Fatal(err)
	}
	jc, err := ParseJoinCode(inv.Code)
	if err != nil || jc.Link == nil {
		t.Fatalf("code without link: %v", err)
	}
	if jc.Link.Local != "203.0.113.20" || jc.Link.Remote != "198.51.100.10" || !strings.HasPrefix(jc.Addr, jc.Link.Peer+":") {
		t.Fatalf("wrong link in code: %+v addr %s", jc.Link, jc.Addr)
	}
	var l model.CtlLink
	if err := database.GetDB().First(&l).Error; err != nil || l.CodeHash == "" || l.NodeId != 0 {
		t.Fatalf("link not stored: %+v %v", l, err)
	}
	clusterStart.Wait() // it writes to calls as well
	// the main panel's side came up with a separate manifest
	found := false
	for _, c := range calls {
		if strings.HasPrefix(c, "tunnel add shbc") && strings.Contains(c, "remote 203.0.113.20") {
			found = true
		}
	}
	if !found {
		t.Fatalf("main side of the link not built: %v", calls)
	}
	// expired code -> link removed
	database.GetDB().Exec("DELETE FROM node_invites")
	database.GetDB().Exec("UPDATE ctl_links SET created_at = created_at - 600")
	cleanupCtlLinks(database.GetDB())
	var n int64
	database.GetDB().Model(&model.CtlLink{}).Count(&n)
	if n != 0 {
		t.Fatal("link of an unused code was kept")
	}
}

func TestGreKey(t *testing.T) {
	// GRE with key 0xA1B2C3D4, protocol IPv4
	pkt := []byte{0x20, 0x00, 0x08, 0x00, 0xA1, 0xB2, 0xC3, 0xD4, 0x45}
	if k, ok := greKey(pkt); !ok || k != 0xA1B2C3D4 {
		t.Fatalf("key: %x %v", k, ok)
	}
	// with checksum
	pkt = []byte{0xA0, 0x00, 0x08, 0x00, 0, 0, 0, 0, 0, 0, 0, 7, 0x45}
	if k, ok := greKey(pkt); !ok || k != 7 {
		t.Fatalf("key with checksum: %d %v", k, ok)
	}
	// no key
	if _, ok := greKey([]byte{0x00, 0x00, 0x08, 0x00, 0x45, 0, 0, 0}); ok {
		t.Fatal("unkeyed packet")
	}
	// with an IPv4 header in front
	ip := make([]byte, 20)
	ip[0] = 0x45
	if k, ok := greKey(append(ip, 0x20, 0x00, 0x08, 0x00, 0, 0, 1, 0)); !ok || k != 256 {
		t.Fatalf("after IP header: %d %v", k, ok)
	}
}

func TestInviteAutoPeer(t *testing.T) {
	cs := newClusterForTest(t)
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	var calls []string
	old := ctlLinks.run
	ctlLinks.run = fakeIP(map[string]bool{}, "", &calls)
	defer func() { clusterStart.Wait(); ctlLinks.run = old }()
	_ = cs.settingService.setString("tunnelEndpoint", "198.51.100.10")
	inv, err := cs.Invite("Auto", "entry", "", "auto")
	if err != nil {
		t.Fatal(err)
	}
	jc, _ := ParseJoinCode(inv.Code)
	if jc.Link == nil || jc.Link.Local != "" || jc.Link.Remote != "198.51.100.10" {
		t.Fatalf("auto link: %+v", jc.Link)
	}
	for _, c := range calls {
		if strings.HasPrefix(c, "tunnel add") {
			t.Fatal("main side must wait until the address is learned")
		}
	}
}

func TestInboundFollowsNewTunnelAddress(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	n := &model.Node{Name: "NewOne", Role: "entry", Status: "active", PublicIP: "203.0.113.20"}
	db.Create(n)
	p, _ := (&TunnelService{}).EnsurePair(n.Id, 0)
	_, xa, _ := pairAddrs(p.Net)
	db.Create(&model.Relay{EntryNode: n.Id, ListenPort: 2087, ExitNode: 0, TargetPort: 2087, Mode: "private", Enable: true})
	old := &model.Inbound{Port: 2087, Listen: "10.213.200.2", Protocol: "vless", Tag: "a", StreamSettings: `{"externalProxy":[{"dest":"x","port":1}]}`}
	other := &model.Inbound{Port: 2087, Listen: "203.0.113.5", Protocol: "vless", Tag: "b"}
	db.Create(old)
	db.Create(other)
	SyncShareAddresses()
	db.First(old, old.Id)
	db.First(other, other.Id)
	if old.Listen != xa {
		t.Fatalf("stale tunnel address not moved: %s (want %s)", old.Listen, xa)
	}
	if other.Listen != "203.0.113.5" {
		t.Fatal("an address outside the tunnel pool was changed")
	}
}
