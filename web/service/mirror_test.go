package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"
)

func openTestDB(t *testing.T, name string) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), name)); err != nil {
		t.Fatal(err)
	}
}

// joined makes this test's folder look like a server that belongs to a network.
func joined(t *testing.T) {
	t.Helper()
	for name, text := range map[string]string{"identity.json": `{"cluster":"c","name":"b","role":"exit","nodeId":7}`, "cert.pem": "x"} {
		if err := writeSecret(name, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMirrorCopy(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	openTestDB(t, "main.db")
	db := database.GetDB()
	set := &SettingService{}
	cert := filepath.Join(t.TempDir(), "site.pem")
	if err := os.WriteFile(cert, []byte("CERTIFICATE"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = set.setString("tunnelEndpoint", "198.51.100.9")
	_ = set.setString("subPath", "/mine/")
	_ = set.setString("webPort", "1234")
	entry := model.Node{Name: "e", Role: "entry", Status: "active", PublicIP: "203.0.113.7"}
	spare := model.Node{Name: "b", Role: "exit", Status: "active", PublicIP: "198.51.100.20", Info: `{"mirror":{"mode":""}}`}
	db.Create(&entry)
	db.Create(&spare)
	cs := &ClusterService{}
	if cs.SetMirror(entry.Id, "live") == nil {
		t.Error("an entry server became the backup")
	}
	db.Create(&model.Relay{EntryNode: entry.Id, ListenPort: 443, TargetPort: 9443, Mode: "private", Enable: true})
	ts := &TunnelService{}
	first, err := ts.EnsurePair(entry.Id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.SetMirror(spare.Id, "sleep"); err != nil {
		t.Fatal(err)
	}
	var second model.TunnelPair
	if db.Where("exit_node = ?", spare.Id).First(&second).Error != nil {
		t.Fatal("the backup got no tunnel")
	}
	_, x1, _ := pairAddrs(first.Net)
	_, x2, _ := pairAddrs(second.Net)
	stream := `{"network":"tcp","security":"tls","tlsSettings":{"certificates":[{"certificateFile":"` + cert + `","keyFile":"/not/there"}]}}`
	clients := `{"clients":[{"id":"1","email":"a","enable":true}]}`
	db.Create(&model.Inbound{Tag: "t1", Port: 9443, Listen: x1, Enable: true, Protocol: model.VLESS, Settings: clients, StreamSettings: stream, Up: 5})
	db.Create(&xray.ClientTraffic{InboundId: 1, Email: "a", Enable: true, Up: 100, Down: 200, Total: 1000})
	db.Create(&model.Person{Name: "ali", SubID: "s", Group: "g", LastOnline: 5})

	// routes lead to both
	specs, err := (&RelayService{}).SpecsFor(entry.Id)
	if err != nil || len(specs) != 1 || specs[0].Backup.Target != x2+":9443" || specs[0].Backup.Pair != second.Id || specs[0].Spread {
		t.Fatalf("%v %+v", err, specs)
	}

	c, hash, err := makeCopy(&spare)
	if err != nil {
		t.Fatal(err)
	}
	db.Model(&xray.ClientTraffic{}).Where("email = ?", "a").Update("up", 150)
	db.Model(&model.Person{}).Where("id = 1").Update("last_online", 99)
	if _, again, _ := makeCopy(&spare); again != hash {
		t.Error("used traffic alone makes a new copy")
	}
	db.Model(&xray.ClientTraffic{}).Where("email = ?", "a").Update("enable", false)
	if _, again, _ := makeCopy(&spare); again == hash {
		t.Error("a switched off client is no news")
	}
	b, _ := json.Marshal(c)
	var got mirrorCopy
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}

	// the other server, with something of its own
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	joined(t)
	openTestDB(t, "spare.db")
	db = database.GetDB()
	_ = set.setString("webPort", "4321")
	_ = set.setString("subPath", "/own/")
	db.Create(&model.Inbound{Tag: "own", Port: 7000, Enable: true, Protocol: model.VLESS, Settings: `{"clients":[]}`})
	if err := beginMirror(mirrorSleep); err != nil {
		t.Fatal(err)
	}
	if !MirrorOn() || !MirrorAsleep() || !PanelSlim() {
		t.Error("not a sleeping backup")
	}
	if err := applyCopy(&got, hash); err != nil {
		t.Fatal(err)
	}
	var ins []model.Inbound
	db.Find(&ins)
	if len(ins) != 1 || ins[0].Tag != "t1" || ins[0].Listen != x2 || strings.Contains(ins[0].StreamSettings, cert) || !strings.Contains(ins[0].StreamSettings, "/not/there") {
		t.Fatalf("%+v", ins)
	}
	var p model.Person
	db.First(&p)
	if p.Name != "ali" || p.Group != "g" {
		t.Errorf("%+v", p)
	}
	if v, _ := set.getString("subPath"); v != "/mine/" {
		t.Error("links have another path:", v)
	}
	if v, _ := set.getString("webPort"); v != "4321" {
		t.Error("the panel's own port changed")
	}
	if h, _, ok := ShareHosts(); !ok || h.Main != "198.51.100.9" || h.Backup != "198.51.100.20" {
		t.Error("addresses", h, ok)
	}

	// back to what it was
	if err := endMirror(true); err != nil {
		t.Fatal(err)
	}
	ins = nil
	db.Find(&ins)
	if v, _ := set.getString("subPath"); len(ins) != 1 || ins[0].Tag != "own" || v != "/own/" || MirrorOn() {
		t.Errorf("%+v %s", ins, v)
	}
	var n int64
	db.Model(&model.Person{}).Count(&n)
	if n != 0 {
		t.Error("people of the main server stayed")
	}
}

func TestMirrorUsage(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	joined(t)
	openTestDB(t, "x.db")
	db := database.GetDB()
	set := &SettingService{}
	_ = set.setString("nodeMirror", mirrorLive)
	db.Create(&model.Inbound{Tag: "t1", Port: 9443, Enable: true, Protocol: model.VLESS, Settings: `{"clients":[{"id":"1","email":"a","enable":true}]}`})
	db.Create(&xray.ClientTraffic{InboundId: 1, Email: "a", Enable: true, Up: 100})
	use := func(up int64) {
		if err, _ := (&InboundService{}).AddTraffic([]*xray.Traffic{{IsInbound: true, Tag: "t1", Up: up}}, []*xray.ClientTraffic{{Email: "a", Up: up}}); err != nil {
			t.Fatal(err)
		}
	}
	upOf := func() int64 { var c xray.ClientTraffic; db.First(&c); return c.Up }
	use(10)
	use(5)
	seq, sent, _, err := pendingUsage()
	if err != nil || sent["c:a"].Up != 15 || sent["i:t1"].Up != 15 {
		t.Fatal(err, sent)
	}
	use(7) // after the report went out
	if s2, again, _, _ := pendingUsage(); s2 != seq || again["c:a"].Up != 15 {
		t.Error("an unconfirmed report changed", s2, again)
	}
	// the main panel had 100, counted another 1000 itself and now these 15
	if err := applyTotals(seq, map[string]mirrorCount{"c:a": {Up: 1115}, "i:t1": {Up: 15}}); err != nil {
		t.Fatal(err)
	}
	if upOf() != 1122 {
		t.Error("counted", upOf())
	}
	_, sent, _, _ = pendingUsage()
	if sent["c:a"].Up != 7 {
		t.Error("left to report", sent)
	}
	// the main panel switched the client off
	if err := applyTotals(0, map[string]mirrorCount{"c:a": {Up: 2000, Off: true}}); err != nil {
		t.Fatal(err)
	}
	var c xray.ClientTraffic
	if db.First(&c); c.Enable || c.Up != 2007 {
		t.Errorf("%+v", c)
	}

	// the main panel's side: a report that comes twice counts once
	_ = set.setString("nodeMirror", "")
	db.Model(&c).Updates(map[string]any{"up": 0, "enable": true})
	n := model.Node{Name: "b", Status: "active", Role: "exit"}
	db.Create(&n)
	for range 2 {
		if err := countMirror(n.Id, 50, map[string]mirrorCount{"c:a": {Up: 40}, "i:t1": {Up: 40}, "c:nobody": {Up: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if upOf() != 40 {
		t.Error("counted", upOf())
	}
}

func TestMirrorWakes(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	joined(t)
	openTestDB(t, "x.db")
	_ = (&SettingService{}).setString("nodeMirror", mirrorSleep)
	hasNet := true
	was := online
	online = func(context.Context) bool { return hasNet }
	defer func() { online = was }()
	now := time.Now()
	m := &mirrorNodeState{lastOK: now, backAt: now}
	m.look(t.Context(), now)
	if m.awake {
		t.Fatal("awake for no reason")
	}
	m.lastOK, m.backAt = now.Add(-2*mirrorLostIn), time.Time{}
	hasNet = false
	if m.look(t.Context(), now); m.awake {
		t.Error("woke although only its own internet is gone")
	}
	hasNet = true
	if m.look(t.Context(), now); !m.awake || m.why != "lost" {
		t.Error("the main server is lost and it sleeps on")
	}
	m.lastOK, m.backAt = time.Now(), now
	if m.look(t.Context(), now.Add(time.Minute)); !m.awake {
		t.Error("asleep again at once")
	}
	if m.look(t.Context(), now.Add(mirrorCalm+time.Minute)); m.awake {
		t.Error("still awake")
	}
	m.order = true
	if m.look(t.Context(), now); m.why != "asked" {
		t.Error("the main panel's word does not count")
	}
	m.order = false
	if m.look(t.Context(), now); m.awake {
		t.Error("not asleep after the order was taken back")
	}
}
