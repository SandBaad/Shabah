package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/util/password"
	"github.com/alireza0/x-ui/xray"

	"golang.org/x/crypto/bcrypt"
)

func TestSamePassword(t *testing.T) {
	h, _ := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if !password.Same(string(h), "secret") || password.Same(string(h), "other") || password.Same(string(h), string(h)) {
		t.Error("a password kept as a hash")
	}
	if !password.Same("plain", "plain") || password.Same("plain", "plai") {
		t.Error("a password kept as it is")
	}
}

func TestFilteredPortMoves(t *testing.T) {
	old := filtered
	filtered = &filteredPorts{ways: map[string]*stuckWay{}}
	defer func() { filtered = old }()
	p := &model.TunnelPair{Id: 3}
	side := func(way string, ok bool, err string) entrySide {
		return entrySide{Tun: []TunnelStatus{{Pair: 3, Healthy: true, Way: way, Ways: []WayState{{Kind: wayGRE, OK: true}, {Kind: wayQuic, OK: ok, Error: err}, {Kind: wayPing}}}}}
	}
	later := func(d time.Duration) { // as if so much time had passed
		s := filtered.ways[stuckKey(3, wayQuic)]
		s.since = s.since.Add(-d)
	}
	if len(filtered.of(p, side(wayGRE, false, ""))) != 0 {
		t.Error("changed at the first failure")
	}
	later(9 * time.Minute)
	if len(filtered.of(p, side(wayGRE, false, ""))) != 0 {
		t.Error("changed too soon")
	}
	later(2 * time.Minute)
	if len(filtered.of(p, side(wayCover, false, ""))) != 0 {
		t.Error("changed while clients are on another way that would be cut")
	}
	got := filtered.of(p, side(wayGRE, false, ""))
	if len(got) != 1 || !got[wayQuic] {
		t.Error("not changed:", got)
	}
	if len(filtered.of(p, side(wayGRE, false, ""))) != 0 {
		t.Error("changed twice in a row")
	}
	later(11 * time.Minute)
	if len(filtered.of(p, side(wayGRE, false, ""))) != 0 {
		t.Error("the second wait is not longer")
	}
	later(time.Hour)
	filtered.of(p, side(wayGRE, true, "")) // works again
	if len(filtered.of(p, side(wayGRE, false, ""))) != 0 {
		t.Error("an old failure still counts")
	}
	if a, b := filtered.tried(3, wayQuic, 443), filtered.tried(3, wayQuic, 8443); len(a) != 1 || len(b) != 2 {
		t.Error("the ports already tried:", a, b)
	}
}

func TestCoreNews(t *testing.T) {
	n := &coreNewsState{}
	if n.newer("26.11.9") != "" {
		t.Error("news before anybody looked")
	}
	n.take([]Release{{TagName: "v26.13.1", Test: true}, {TagName: "v26.12.2"}, {TagName: "v26.12.22"}, {TagName: "v26.11.9"}})
	if got := n.newer("26.11.9"); got != "26.12.22" {
		t.Error("newest stable:", got)
	}
	if n.newer("26.12.22") != "" || n.newer("v27.1.1") != "" {
		t.Error("the same or an older one is no news")
	}
}

func TestInboundNamesOfOnline(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.CloseDB() })
	db := database.GetDB()
	db.Create(&model.Inbound{Id: 5, Remark: "tunnel", Port: 4431, Tag: "a"})
	db.Create(&model.Inbound{Id: 6, Port: 4432, Tag: "b"})
	db.Create(&xray.ClientTraffic{InboundId: 5, Email: "ann"})
	db.Create(&xray.ClientTraffic{InboundId: 6, Email: "bob"})
	l := []xray.OnlineUserInfo{{Email: "ann"}, {Email: "bob"}, {Email: "who"}}
	(&nameCache{}).fill(l)
	if l[0].Inbound != "tunnel" || l[1].Inbound != "4432" || l[2].Inbound != "" {
		t.Error(l)
	}
}
