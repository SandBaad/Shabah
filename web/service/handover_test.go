package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"
)

func handSet(t *testing.T) (*ClusterService, *model.Node) {
	t.Helper()
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	cs := readyBackup(t, mirrorLive)
	m := mirrorNode()
	setupRun.heardOf(m.Id, true, &MirrorReport{Mode: mirrorLive, At: 1, Serves: true, Hands: true})
	must(t, writeTx(Serve{Step: serveOn, Name: "sub.example.com", Since: 1, Was: mirrorSleep}.save))
	return cs, m
}

func TestHandoverIsRefused(t *testing.T) {
	cs, m := handSet(t)
	must(t, writeTx(Serve{Step: serveDNS, Name: "sub.example.com", Since: 1}.save))
	if err := cs.StartHandover(); err == nil {
		t.Error("the name does not lead there yet")
	}
	must(t, writeTx(Serve{Step: serveOn, Name: "sub.example.com", Since: 1}.save))
	db := database.GetDB()
	old := model.Node{Name: "entry", Role: "entry", Status: "active", LastSeen: time.Now().Unix(), Info: `{}`}
	must(t, db.Create(&old).Error)
	if err := cs.StartHandover(); err == nil || err.Error() != "handOlder entry" {
		t.Error("an entry that cannot follow:", err)
	}
	must(t, db.Model(&old).Update("last_seen", 5).Error) // long away: it is shown the way later
	link := model.CtlLink{NodeId: m.Id, Net: "10.213.9.0/30"}
	must(t, db.Create(&link).Error)
	if err := cs.StartHandover(); err != ErrHandLink {
		t.Error("only over a link:", err)
	}
	must(t, db.Delete(&link).Error)
	setupRun.heardOf(m.Id, true, &MirrorReport{Mode: mirrorLive, At: 1, Serves: true})
	if err := cs.StartHandover(); err == nil {
		t.Error("an older backup")
	}
	if HandingOver() {
		t.Error("locked for nothing")
	}
	setupRun.heardOf(m.Id, true, &MirrorReport{Mode: mirrorLive, At: 1, Serves: true, Hands: true})
	must(t, cs.StartHandover())
	must(t, cs.StartHandover()) // twice
	if v, _ := cs.ServeView(); v.Hand == nil || v.Hand.Step != handAsk || HandingOver() {
		t.Error(v.Hand)
	}
	must(t, cs.CancelHandover())
	if v, _ := cs.ServeView(); v.Hand != nil {
		t.Error("still there:", v.Hand)
	}
}

// Everything leads to the same machines as before, under the other numbers.
func TestCrownSwapsNumbers(t *testing.T) {
	cs, m := handSet(t)
	db := database.GetDB()
	e := model.Node{Name: "entry", Role: "entry", Status: "active", PublicIP: "203.0.113.7"}
	must(t, db.Create(&e).Error)
	for _, r := range []model.Relay{{EntryNode: e.Id, ListenPort: 1, ExitNode: 0, TargetPort: 5, Enable: true}, {EntryNode: e.Id, ListenPort: 2, ExitNode: m.Id, TargetPort: 5, Enable: true}, {EntryNode: 0, ListenPort: 3, ExitNode: m.Id, TargetPort: 5}} {
		must(t, db.Create(&r).Error)
	}
	a := model.TunnelPair{EntryNode: e.Id, ExitNode: 0, Net: "10.213.0.0/30", Key: 11}
	b := model.TunnelPair{EntryNode: e.Id, ExitNode: m.Id, Net: "10.213.0.4/30", Key: 4000000000}
	must(t, db.Create(&a).Error)
	must(t, db.Create(&b).Error)
	c, err := cs.makeCrown(db, m, map[string]any{"id": m.Id, "name": "was main"}, 30000)
	must(t, err)
	raw, err := json.Marshal(c)
	must(t, err)
	var back crown
	must(t, json.Unmarshal(raw, &back))
	must(t, writeTxAll(back))
	var ps []model.TunnelPair
	must(t, db.Order("id").Find(&ps).Error)
	if len(ps) != 2 || ps[0].ExitNode != m.Id || ps[1].ExitNode != 0 || ps[1].Key != 4000000000 || ps[0].Net != a.Net {
		t.Errorf("tunnels: %+v", ps)
	}
	var rs []model.Relay
	must(t, db.Order("listen_port").Find(&rs).Error)
	if len(rs) != 3 || rs[0].ExitNode != 0 || rs[1].ExitNode != 0 || rs[2].EntryNode != m.Id || rs[2].ExitNode != 0 {
		t.Errorf("routes: %+v", rs)
	}
	var ns []model.Node
	must(t, db.Order("id").Find(&ns).Error)
	if len(ns) != 2 {
		t.Errorf("servers: %+v", ns)
	}
	for _, n := range ns {
		if n.Id == m.Id && n.Name != "was main" {
			t.Error("the backup is still a server of itself")
		}
	}
	if c.Set[keyClusterCAKey] == "" || c.Moved == nil || c.Moved.Name != "sub.example.com" || c.Set["webPort"] != "" || c.Set["secret"] != "" {
		t.Error("settings:", c.Moved)
	}
}

func writeTxAll(c crown) error {
	for _, n := range []string{"nodes", "relays", "tunnel_pairs"} {
		if err := fillTable(database.GetDB(), n, c.Tables[n]); err != nil {
			return err
		}
	}
	return nil
}

// The backup asks again if it did not hear the answer, and gets the same one;
// if it cannot take over, everything stays as it was.
func TestHandoverGivesOnce(t *testing.T) {
	cs, m := handSet(t)
	db := database.GetDB()
	defer handRun.stop()
	must(t, db.Create(&xray.ClientTraffic{Email: "ann", Down: 100, Enable: true}).Error)
	must(t, cs.StartHandover())
	st := loadHand(db)
	next := st
	out := mirrorResponse{Seq: 7}
	_, hash, err := makeCopy(m)
	must(t, err)
	out.Hash = "older"
	if err := cs.give(m, &st, "198.51.100.20:30000", 30000, &out); !errors.Is(err, errHandAgain) || HandingOver() {
		t.Fatal("given although something changed:", err)
	}
	out.Hash = hash
	must(t, cs.give(m, &st, "198.51.100.20:30000", 30000, &out))
	if !HandingOver() || !notesUse(db) {
		t.Fatal("not given")
	}
	h := &clusterHandler{cs: cs}
	ref := &nodeRef{m}
	ask := func(r *MirrorReport) mirrorResponse {
		w := httptest.NewRecorder()
		if !h.handGave(w, ref, &mirrorRequest{Report: r}) {
			return mirrorResponse{}
		}
		if w.Code != http.StatusOK {
			t.Fatal(w.Code)
		}
		var o mirrorResponse
		must(t, json.Unmarshal(w.Body.Bytes(), &o))
		return o
	}
	// used here meanwhile: told later, not twice
	must(t, db.Model(&xray.ClientTraffic{}).Where("email = ?", "ann").Update("down", 150).Error)
	for range 2 {
		if o := ask(nil); o.Hand == nil || o.Hand.Crown == nil || o.Totals["c:ann"].Down != 100 || o.Seq != 7 {
			t.Fatal("another answer:", o.Totals)
		}
	}
	if err := cs.CancelHandover(); err == nil {
		t.Error("cancelled while the other one may have begun")
	}
	if o := ask(&MirrorReport{Hand: &handReport{Nonce: next.Nonce, Err: "disk full"}}); o.Hand != nil {
		t.Error("given again")
	}
	if HandingOver() {
		t.Error("still locked")
	}
	if v, _ := cs.ServeView(); v.Hand == nil || v.Hand.Err != "disk full" {
		t.Error("nobody is told why:", v.Hand)
	}
	if _, err := os.Stat(filepath.Join(nodeDir(), handFile)); err == nil {
		t.Error("the keys lie around")
	}
	if s := loadServe(); s.Step != serveOn {
		t.Error("the move was lost:", s.Step)
	}
}
