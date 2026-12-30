package service

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

// A route goes on without the main panel only by somebody's word for that very route.
func TestPlanWithoutMainPanel(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	id := &NodeIdentity{NodeID: 5, Cluster: "lab"}
	a := RelaySpec{ID: 1, Listen: 2085, Target: "10.0.0.2:443", Pair: 7, Backup: RelayEnd{Target: "10.0.0.6:443", Pair: 8}}
	b := RelaySpec{ID: 2, Listen: 2086, Target: "10.0.0.2:444", Pair: 7, Backup: RelayEnd{Target: "10.0.0.6:444", Pair: 8}}
	c := RelaySpec{ID: 3, Listen: 2087, Target: "198.51.100.1:445"} // direct: nobody can be asked
	start := time.Now().Add(-13 * time.Hour)
	p := &nodePlan{}
	p.set([]RelaySpec{a, b, c}, []TunnelSpec{{Pair: 7}}, nil, start)
	if n := len(p.active(start.Add(11 * time.Hour))); n != 3 {
		t.Fatal("before the limit:", n)
	}
	p.confirm(1, false, start.Add(11*time.Hour))
	now := start.Add(13 * time.Hour)
	if r := p.active(now); len(r) != 1 || r[0].ID != 1 {
		t.Fatal("only the route the backup stands by goes on:", r)
	}
	must(t, p.save(id))
	q := loadPlan(id) // a reboot
	if r := q.active(now); len(r) != 1 || r[0].ID != 1 || !q.keepTunnels(now, false) {
		t.Fatal("after a reboot:", r)
	}
	ahead := &nodePlan{}
	ahead.set([]RelaySpec{a}, nil, nil, time.Now().Add(9000*time.Hour))
	must(t, ahead.save(id))
	if l := loadPlan(id); len(l.active(time.Now().Add(relayCacheTTL+time.Minute))) != 0 || l.keepTunnels(time.Now().Add(planHardLimit+time.Minute), true) {
		t.Error("a wrong clock made it last longer")
	}
	must(t, p.save(id))
	if loadPlan(&NodeIdentity{NodeID: 6, Cluster: "lab"}).keepTunnels(now, false) {
		t.Error("the plan of another server was taken")
	}
	// the backup's word ends with the hard limit, the main server's does not
	last := start.Add(planHardLimit)
	for x := now; x.Before(last.Add(24 * time.Hour)); x = x.Add(6 * time.Hour) {
		q.confirm(1, false, x)
	}
	if n := len(q.active(last.Add(-time.Hour))); n != 1 {
		t.Error("stopped too early", n)
	}
	if len(q.active(last.Add(time.Minute))) != 0 || q.keepTunnels(last.Add(time.Minute), false) || q.keepTunnels(last.Add(time.Minute), true) {
		t.Error("went on past the hard limit")
	}
	q.confirm(1, true, last.Add(time.Hour))
	if len(q.active(last.Add(2*time.Hour))) != 1 {
		t.Error("the main server's own word was not enough")
	}
	// the main server's own no ends a route at once; the backup, which has not
	// heard of it, cannot bring it back, not even after a reboot
	n := &nodePlan{}
	n.set([]RelaySpec{a, b}, []TunnelSpec{{Pair: 7}}, nil, time.Now())
	n.deny(1, time.Now())
	n.confirm(1, false, time.Now())
	must(t, n.save(id))
	n = loadPlan(id)
	n.confirm(1, false, time.Now())
	if r := n.active(time.Now()); len(r) != 1 || r[0].ID != 2 {
		t.Error("a route the main server denied:", r)
	}
	n.set([]RelaySpec{a, b}, nil, nil, time.Now())
	if len(n.active(time.Now())) != 2 {
		t.Error("the main panel sent it again")
	}
	// a backup has no routes of its own, but its tunnels
	m := &nodePlan{}
	m.set(nil, []TunnelSpec{{Pair: 8}}, nil, start)
	if m.keepTunnels(now, false) || !m.keepTunnels(now, true) {
		t.Error("tunnels of a backup")
	}
}

func TestWhoStandsByARoute(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	openTestDB(t, "a.db")
	defer database.CloseDB()
	db, set := database.GetDB(), &SettingService{}
	must(t, set.setString("tunnelEndpoint", "198.51.100.8"))
	entry := model.Node{Name: "entry", Role: "entry", Status: "active", PublicIP: "203.0.113.12"}
	spare := model.Node{Name: "spare", Role: "exit", Status: "active", PublicIP: "198.51.100.15", Mirror: mirrorSleep}
	must(t, db.Create(&entry).Error)
	must(t, db.Create(&spare).Error)
	ts := &TunnelService{}
	pm, err := ts.EnsurePair(entry.Id, 0)
	must(t, err)
	pb, err := ts.EnsurePair(entry.Id, spare.Id)
	must(t, err)
	for i := range 2 {
		must(t, db.Create(&model.Relay{EntryNode: entry.Id, ListenPort: 15001 + i, TargetPort: 16001 + i, Mode: "private", Enable: true}).Error)
	}
	rs := &RelayService{}
	had, err := rs.SpecsFor(entry.Id)
	must(t, err)
	all, err := grantsFor(&spare)
	must(t, err)
	if len(all[pb.Id]) != 2 || !routeStands(pm.Id, had[0].grant()) || routeStands(pb.Id, had[0].grant()) {
		t.Fatal("the main server's answers", all)
	}
	// one deleted, the other leads elsewhere now: nobody stands by what they were
	must(t, rs.Delete(had[0].ID))
	must(t, db.Model(&model.Relay{}).Where("id = ?", had[1].ID).Update("target_port", 17000).Error)
	now, err := rs.SpecsFor(entry.Id)
	must(t, err)
	left, err := grantsFor(&spare)
	must(t, err)
	if routeStands(pm.Id, had[0].grant()) || routeStands(pm.Id, had[1].grant()) || !routeStands(pm.Id, now[0].grant()) {
		t.Error("the main server stands by a former route")
	}

	joined(t) // from here on this is the backup
	must(t, set.setString("nodeMirror", mirrorSleep))
	must(t, keepGrants(left, time.Now()))
	port := freePort(t)
	s := startEchoAnswer(pb.Id, "127.0.0.1", port, "secret")
	defer s.close()
	time.Sleep(100 * time.Millisecond)
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	must(t, err)
	defer conn.Close()
	for i, x := range []struct {
		code uint32
		want uint32
	}{{had[0].grant(), 0}, {had[1].grant(), 0}, {now[0].grant(), 1}} {
		if got, _, err := askExit(conn, "secret", askRoute, x.code, time.Second); err != nil || got != x.want {
			t.Error("question", i, got, err)
		}
	}
	must(t, keepGrants(left, time.Now().Add(-planHardLimit-time.Hour)))
	must(t, set.setString("mirrorGrants", `{"at":1,"pairs":{}}`))
	if routeStands(pb.Id, now[0].grant()) {
		t.Error("a backup that has not heard of the main panel for too long still answers yes")
	}
	// a new list without its copy: what is gone goes, nothing is added, nothing lasts longer
	must(t, set.setString("mirrorGrants", ""))
	long := time.Now().Add(-20 * 24 * time.Hour)
	must(t, keepGrants(map[int][]uint32{pb.Id: {1, 2}}, long))
	must(t, withdrawGrants(map[int][]uint32{pb.Id: {2, 3}}))
	if g := loadGrants(db); routeStands(pb.Id, 1) || !routeStands(pb.Id, 2) || routeStands(pb.Id, 3) || g.At != long.Unix() {
		t.Error("withdrawn without a copy", g)
	}
	must(t, endMirror(false))
	if v, _ := set.getString("mirrorGrants"); v != "" {
		t.Error("left over", v)
	}
}

// Only the main server can end a route, and only one it really took away.
func TestWhoMayEndARoute(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	openTestDB(t, "a.db")
	defer database.CloseDB()
	db, set := database.GetDB(), &SettingService{}
	must(t, set.setString("tunnelEndpoint", "198.51.100.8"))
	entry := model.Node{Name: "entry", Role: "entry", Status: "active", PublicIP: "203.0.113.12"}
	exit := model.Node{Name: "exit", Role: "exit", Status: "active", PublicIP: "198.51.100.15"}
	must(t, db.Create(&entry).Error)
	must(t, db.Create(&exit).Error)
	rs := &RelayService{}
	must(t, rs.Save(&model.Relay{EntryNode: entry.Id, ListenPort: 15001, TargetPort: 16001, Mode: "private", Enable: true}))
	must(t, rs.Save(&model.Relay{EntryNode: entry.Id, ExitNode: exit.Id, ListenPort: 15002, TargetPort: 16002, Mode: "private", Enable: true}))
	specs, err := rs.SpecsFor(entry.Id)
	must(t, err)
	if len(specs) != 2 || !specs[0].Main || specs[1].Main {
		t.Fatal("which one leads to the main server:", specs)
	}
	ask := func(sp RelaySpec) [2]bool { yes, sure := routeAnswer(sp.Pair, sp.grant()); return [2]bool{yes, sure} }
	if ask(specs[0]) != [2]bool{true, true} || ask(specs[1]) != [2]bool{false, false} {
		t.Error("the main server's answers", ask(specs[0]), ask(specs[1]))
	}
	// it is there, but its entry's address is not known this moment
	must(t, db.Model(&entry).Update("public_ip", "").Error)
	if now, _ := rs.SpecsFor(entry.Id); len(now) != 0 {
		t.Fatal("still published", now)
	}
	if ask(specs[0]) != [2]bool{false, false} {
		t.Error("a route that only cannot be published now was called gone")
	}
	must(t, db.Model(&model.Relay{}).Where("id = ?", specs[0].ID).Update("enable", false).Error)
	if ask(specs[0]) != [2]bool{false, true} {
		t.Error("one that was switched off is not", ask(specs[0]))
	}
	joined(t) // an ordinary server of the network
	if ask(specs[1]) != [2]bool{false, false} {
		t.Error("an ordinary exit decides about a route")
	}
}

// A refusal is not forgotten because the disk was full for a moment, and it is
// over on disk as well once the main panel sends the route again.
func TestRefusalIsSaved(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dir)
	id := &NodeIdentity{NodeID: 5, Cluster: "lab"}
	r := []RelaySpec{{ID: 1, Listen: 2085, Target: "10.0.0.2:443", Pair: 7, Main: true}}
	p := &nodePlan{}
	p.set(r, nil, nil, time.Now())
	must(t, p.save(id))
	if p.unsaved {
		t.Error("nothing to save")
	}
	p.deny(1, time.Now())
	must(t, os.MkdirAll(filepath.Join(nodeDir(), "relays.json.tmp"), 0o700)) // writing fails
	if p.save(id) == nil || !p.unsaved {
		t.Fatal("a failed write counts as saved")
	}
	must(t, os.RemoveAll(filepath.Join(nodeDir(), "relays.json.tmp")))
	must(t, p.save(id))
	at := p.until[1]
	p.deny(1, time.Now().Add(time.Minute))
	if p.unsaved || p.until[1] != at || len(loadPlan(id).active(time.Now())) != 0 {
		t.Error("the same no again is written again")
	}
	p.set(r, nil, nil, time.Now())
	if !p.unsaved {
		t.Error("the end of a refusal has to be saved as well")
	}
	must(t, p.save(id))
	if len(loadPlan(id).active(time.Now())) != 1 {
		t.Error("it is still refused after a restart")
	}
}
