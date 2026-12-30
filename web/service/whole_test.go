package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// refuse makes the database fail one kind of write until the returned function is called.
func refuse(t *testing.T, name, on string) func() {
	t.Helper()
	db := database.GetDB()
	must(t, db.Exec("CREATE TRIGGER "+name+" BEFORE "+on+" BEGIN SELECT RAISE(ABORT,'refused'); END").Error)
	return func() { must(t, db.Exec("DROP TRIGGER "+name).Error) }
}

func used(t *testing.T, email string, up, down int64) {
	t.Helper()
	err, _ := (&InboundService{}).AddTraffic(nil, []*xray.ClientTraffic{{Email: email, Up: up, Down: down}})
	must(t, err)
}

func everything(t *testing.T) string {
	t.Helper()
	db := database.GetDB()
	var ps []model.Person
	var ts []xray.ClientTraffic
	var ins []model.Inbound
	must(t, errors.Join(db.Order("id").Find(&ps).Error, db.Order("id").Find(&ts).Error, db.Order("id").Find(&ins).Error))
	b, err := json.Marshal([]any{ps, ts, ins})
	must(t, err)
	return string(b)
}

func TestEditIsAllOrNothing(t *testing.T) {
	s, ids := peopleForTest(t)
	var in []int
	for _, id := range ids {
		in = append(in, id)
	}
	_, _, err := s.Save(PersonInput{Name: "mina", Enable: true, Inbounds: in[:1]})
	must(t, err)
	used(t, only(t, s).Configs[0].Email, 3, 4)
	edit := only(t, s).input()
	edit.Name, edit.Note, edit.Total, edit.Inbounds = "nora", "new", 99, in[1:]

	was := everything(t)
	stale := edit
	stale.Inbounds = append([]int{424242}, in[1:]...)
	if _, _, err := s.Save(stale); err == nil {
		t.Fatal("an inbound that is gone was accepted")
	}
	if everything(t) != was {
		t.Error("a refused edit changed something")
	}
	for i, on := range []string{"INSERT ON client_traffics", "DELETE ON client_traffics", "UPDATE OF taken ON people", "UPDATE OF settings ON inbounds"} {
		free := refuse(t, fmt.Sprint("r", i), on)
		if _, _, err := s.Save(edit); err == nil {
			t.Errorf("%s: the failure was not reported", on)
		}
		if everything(t) != was {
			t.Errorf("%s: half of the edit was saved", on)
		}
		free()
	}
	_, _, err = s.Save(edit)
	must(t, err)
	v := only(t, s)
	if v.Name != "nora" || v.Note != "new" || len(v.Configs) != len(in)-1 || v.Up+v.Down != 7 {
		t.Errorf("after all: %+v", v)
	}
}

func TestDeleteAndResetAreAllOrNothing(t *testing.T) {
	s, ids := peopleForTest(t)
	_, _, err := s.Save(PersonInput{Name: "mina", Enable: true, Inbounds: []int{ids["plain"]}})
	must(t, err)
	id := only(t, s).Id
	used(t, "mina", 0, 700)
	svc := &InboundService{}
	try := func(what, on string, f func() error, down, past int64) {
		t.Helper()
		was := everything(t)
		free := refuse(t, "r", on)
		if f() == nil {
			t.Errorf("%s: no error", what)
		}
		if everything(t) != was {
			t.Errorf("%s: half was saved", what)
		}
		free()
		must(t, f())
		if v := only(t, s); v.Down != down || v.PastDown != past {
			t.Errorf("%s: %d now and %d before, want %d and %d", what, v.Down, v.PastDown, down, past)
		}
	}
	reset := "UPDATE OF down ON client_traffics"
	try("reset one", reset, func() error { _, err := s.ResetTraffic(id); return err }, 0, 700)
	used(t, "mina", 0, 50)
	try("reset all", reset, func() error { return svc.ResetAllClientTraffics(-1) }, 0, 750)
	used(t, "mina", 0, 20)
	try("reset inbound", reset, func() error { return svc.ResetAllClientTraffics(ids["plain"]) }, 0, 770)
	used(t, "mina", 0, 9)
	try("delete inbound", "DELETE ON inbounds", func() error { _, err := svc.DelInbound(ids["plain"]); return err }, 9, 770)
}

func TestTrafficIsCountedOnceOrNotAtAll(t *testing.T) {
	s, ids := peopleForTest(t)
	_, _, err := s.Save(PersonInput{Name: "mina", Enable: true, Inbounds: []int{ids["plain"]}})
	must(t, err)
	svc := &InboundService{}
	report := []*xray.ClientTraffic{{Email: "mina", Up: 200, Down: 500}}
	days := func() (n int64) {
		must(t, database.GetDB().Raw("SELECT COALESCE(SUM(up+down),0) FROM person_days").Scan(&n).Error)
		return n
	}
	for i, on := range []string{"UPDATE ON client_traffics", "INSERT ON client_traffics", "INSERT ON person_days"} {
		free := refuse(t, fmt.Sprint("r", i), on)
		if err, _ := svc.AddTraffic(nil, report); err == nil {
			t.Errorf("%s: reported as saved", on)
		}
		if v := only(t, s); v.Up+v.Down != 0 || days() != 0 {
			t.Errorf("%s: %d counted, %d for the day", on, v.Up+v.Down, days())
		}
		free()
	}
	// a check that fails costs nothing of what was counted
	db := database.GetDB()
	must(t, db.Model(&model.Inbound{}).Where("id = ?", ids["plain"]).Updates(map[string]any{"enable": true, "total": 1, "down": 1}).Error)
	free := refuse(t, "late", "UPDATE OF enable ON inbounds")
	err, _ = svc.AddTraffic(nil, report)
	must(t, err)
	if v := only(t, s); v.Up+v.Down != 700 || days() != 700 {
		t.Errorf("%d counted, %d for the day", v.Up+v.Down, days())
	}
	free()
	err, _ = svc.AddTraffic(nil, nil)
	must(t, err)
	if in, _ := svc.GetInbound(ids["plain"]); in.Enable {
		t.Error("the check did not get another try")
	}
}

func TestJoinTraffic(t *testing.T) {
	a := []*xray.ClientTraffic{{Email: "a", Up: 1}, {Email: "b", Down: 2}}
	b := []*xray.ClientTraffic{{Email: "b", Down: 3}, {Email: "c", Up: 4}}
	j := JoinClientTraffic(JoinClientTraffic(nil, a), b)
	if len(j) != 3 || j[0].Up != 1 || j[1].Down != 5 || j[2].Up != 4 || a[1].Down != 2 {
		t.Errorf("%+v", j)
	}
	k := JoinTraffic([]*xray.Traffic{{Tag: "x", IsInbound: true, Up: 1}}, []*xray.Traffic{{Tag: "x", Up: 2}, {Tag: "x", IsInbound: true, Up: 5}})
	if len(k) != 2 || k[0].Up != 6 || k[1].Up != 2 {
		t.Errorf("%+v", k)
	}
}

// The panel is used while the core reports: nothing may be refused or lost.
func TestReportsWhileEditing(t *testing.T) {
	s, ids := peopleForTest(t)
	_, _, err := s.Save(PersonInput{Name: "mina", Enable: true, Inbounds: []int{ids["plain"]}})
	must(t, err)
	var wg sync.WaitGroup
	wg.Add(2)
	var bad []error
	var mu sync.Mutex
	note := func(err error) {
		if err != nil {
			mu.Lock()
			bad = append(bad, err)
			mu.Unlock()
		}
	}
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			err, _ := (&InboundService{}).AddTraffic(nil, []*xray.ClientTraffic{{Email: "mina", Down: 1}})
			note(err)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_, _, err := s.Save(PersonInput{Name: fmt.Sprintf("other-%d", i), Enable: true, Inbounds: []int{ids["plain"]}})
			note(err)
		}
	}()
	wg.Wait()
	if len(bad) > 0 {
		t.Errorf("%d refused, first: %v", len(bad), bad[0])
	}
	var row xray.ClientTraffic
	must(t, database.GetDB().Where("email = ?", "mina").First(&row).Error)
	if row.Down != 60 {
		t.Errorf("%d of 60 counted", row.Down)
	}
}

func TestLimitsInTheInboundForm(t *testing.T) {
	s, ids := peopleForTest(t)
	_, _, err := s.Save(PersonInput{Name: "mina", Enable: true, Inbounds: []int{ids["plain"]}, ExpiryTime: -86400000, Reset: 30})
	must(t, err)
	svc := &InboundService{}
	open, err := svc.GetInbound(ids["plain"]) // the form is opened
	must(t, err)
	used(t, "mina", 0, 700) // and the term begins
	row := func() (r xray.ClientTraffic) {
		must(t, database.GetDB().Where("email = ?", "mina").First(&r).Error)
		return r
	}
	began := row().ExpiryTime
	if began <= 0 {
		t.Fatal("the term did not begin")
	}
	open.Remark = "other"
	_, _, err = svc.UpdateInbound(open)
	must(t, err)
	if c := clientsOf(t, open.Id)[0]; row().ExpiryTime != began || num(c, "expiryTime") != began || row().Down != 700 {
		t.Errorf("an old form began the term again: row %d, config %d, want %d", row().ExpiryTime, num(c, "expiryTime"), began)
	}
	// an older date than the renewed one is no reason to renew and forget again
	c := clientsOf(t, open.Id)[0]
	c["expiryTime"] = time.Now().Add(-time.Hour).UnixMilli()
	open.Settings = strings.Replace(clientData(open.Id, c).Settings, "{", `{"decryption":"none",`, 1)
	_, _, err = svc.UpdateInbound(open)
	must(t, err)
	used(t, "mina", 0, 0)
	if row().ExpiryTime != began || row().Down != 700 {
		t.Errorf("renewed because of an old form: %+v", row())
	}
	// what is changed on purpose counts
	c["expiryTime"], c["totalGB"] = began, 500
	open.Settings = strings.Replace(clientData(open.Id, c).Settings, "{", `{"decryption":"none",`, 1)
	_, _, err = svc.UpdateInbound(open)
	must(t, err)
	used(t, "mina", 0, 1)
	if r := row(); r.Total != 500 || r.Enable || r.Down != 701 {
		t.Errorf("the new quota does not count: %+v", r)
	}
}

func TestRenewLeavesOthersAlone(t *testing.T) {
	s, ids := peopleForTest(t)
	for _, n := range []string{"mina", "nora"} {
		_, _, err := s.Save(PersonInput{Name: n, Enable: true, Inbounds: []int{ids["plain"]}})
		must(t, err)
		used(t, n, 0, 700)
	}
	db := database.GetDB()
	must(t, db.Model(&xray.ClientTraffic{}).Where("1 = 1").Updates(map[string]any{"expiry_time": 1, "reset": 30}).Error)
	in, err := (&InboundService{}).GetInbound(ids["plain"])
	must(t, err)
	var keep []map[string]any
	for _, c := range clientsOf(t, in.Id) {
		if str(c, "email") == "nora" {
			keep = append(keep, c)
		}
	}
	in.Settings = strings.Replace(clientData(in.Id, keep[0]).Settings, "{", `{"decryption":"none",`, 1)
	must(t, db.Save(in).Error) // mina's row has no config any more
	for i := 0; i < 3; i++ {
		err, _ := (&InboundService{}).AddTraffic(nil, nil)
		must(t, err)
	}
	var ps []model.Person
	must(t, db.Order("name").Find(&ps).Error)
	if ps[0].PastDown != 0 || ps[1].PastDown != 700 {
		t.Errorf("past: mina %d, nora %d", ps[0].PastDown, ps[1].PastDown)
	}
}

func TestBackupReportsOldNames(t *testing.T) {
	s, ids := peopleForTest(t)
	db := database.GetDB()
	for _, n := range []string{"mina", "nora", "omid"} {
		_, _, err := s.Save(PersonInput{Name: n, Enable: true, Inbounds: []int{ids["plain"]}})
		must(t, err)
	}
	byName := func(name string) PersonView {
		l, err := s.List()
		must(t, err)
		for _, v := range l {
			if v.Name == name {
				return v
			}
		}
		t.Fatal(name, " is not there")
		return PersonView{}
	}
	n := model.Node{Name: "backup", Role: "exit", Status: "active"}
	must(t, db.Create(&n).Error)
	for _, to := range []string{"mina2", "mina3"} { // twice, and one more
		in := byName(map[string]string{"mina2": "mina", "mina3": "mina2"}[to]).input()
		in.Name = to
		_, _, err := s.Save(in)
		must(t, err)
	}
	in := byName("omid").input()
	in.Inbounds = []int{}
	_, _, err := s.Save(in)
	must(t, err)
	late := map[string]mirrorCount{"c:mina": {Down: 700}, "c:mina2": {Up: 5}, "c:nora": {Down: 30}, "c:omid": {Down: 11}, "c:nobody": {Down: 1}}
	must(t, countMirror(n.Id, 100, late))
	must(t, countMirror(n.Id, 100, late)) // the answer got lost
	for name, want := range map[string]int64{"mina3": 705, "nora": 30, "omid": 11} {
		if v := byName(name); v.Up+v.Down != want {
			t.Errorf("%s: %d, want %d", name, v.Up+v.Down, want)
		}
	}
	var days int64
	must(t, db.Raw("SELECT SUM(up+down) FROM person_days").Scan(&days).Error)
	if days != 746 {
		t.Errorf("%d for the day", days)
	}
	// a name somebody has now is theirs
	_, _, err = s.Save(PersonInput{Name: "mina", Enable: true, Inbounds: []int{ids["plain"]}})
	must(t, err)
	at := time.Now().UnixMilli() + 2000
	must(t, countMirror(n.Id, at, map[string]mirrorCount{"c:mina": {Down: 7}})) // of before or after: nobody can tell
	if v := byName("mina"); v.Down != 0 {
		t.Errorf("new mina pays for somebody: %d", v.Down)
	}
	must(t, countMirror(n.Id, at+1, map[string]mirrorCount{"c:mina": {Down: 9}}))
	if v := byName("mina"); v.Down != 9 {
		t.Errorf("new mina: %d", v.Down)
	}
	if v := byName("mina3"); v.Up+v.Down != 705 {
		t.Errorf("the one who had the name: %d", v.Up+v.Down)
	}
}

// The core still tells of the last seconds under the old name.
func TestLastSecondsBeforeAChange(t *testing.T) {
	s, ids := peopleForTest(t)
	_, _, err := s.Save(PersonInput{Name: "mina", Enable: true, Inbounds: []int{ids["plain"]}})
	must(t, err)
	in := only(t, s).input()
	in.Name = "nora"
	_, _, err = s.Save(in)
	must(t, err)
	used(t, "mina", 1, 2)
	in = only(t, s).input()
	in.Inbounds = []int{ids["trojan"]}
	_, _, err = s.Save(in)
	must(t, err)
	used(t, "nora", 0, 4) // a new config has this name already
	used(t, "mina", 0, 8)
	if v := only(t, s); v.Up+v.Down != 15 {
		t.Errorf("%d of 15", v.Up+v.Down)
	}
	_, err = s.Delete(only(t, s).Id)
	must(t, err)
	used(t, "nora", 0, 16)
	var days int64
	must(t, database.GetDB().Model(&model.PersonDay{}).Count(&days).Error)
	if days != 0 {
		t.Error("days of somebody who was deleted")
	}
}

func TestBackupClockWentBack(t *testing.T) {
	s, ids := peopleForTest(t)
	_, _, err := s.Save(PersonInput{Name: "mina", Enable: true, Inbounds: []int{ids["plain"]}})
	must(t, err)
	db := database.GetDB()
	n := model.Node{Name: "backup", Role: "exit", Status: "active", MirrorSeq: time.Now().Add(time.Hour).UnixMilli()}
	must(t, db.Create(&n).Error)
	must(t, db.Create(&model.MirrorUsage{Key: "c:mina", Down: 700}).Error)
	seq, u, _, err := pendingUsage()
	must(t, err)
	var old errOldReport
	if err := countMirror(n.Id, seq, u); !errors.As(err, &old) || int64(old) != n.MirrorSeq {
		t.Fatal("not refused:", err)
	}
	must(t, numberAbove(int64(old)))
	again, u, _, err := pendingUsage()
	must(t, err)
	if again <= n.MirrorSeq || u["c:mina"].Down != 700 {
		t.Fatal(again, u)
	}
	must(t, countMirror(n.Id, again, u))
	must(t, countMirror(n.Id, again, u))
	must(t, applyTotals(again, nil))
	if v := only(t, s); v.Down != 700 {
		t.Errorf("counted %d", v.Down)
	}
	if _, u, _, _ := pendingUsage(); len(u) != 0 {
		t.Error("still waiting:", u)
	}
	// the next one is above it, although the clock is an hour behind
	must(t, db.Create(&model.MirrorUsage{Key: "c:mina", Down: 1}).Error)
	if next, _, _, _ := pendingUsage(); next <= again {
		t.Error("numbered below:", next)
	}
}

func TestSettingsAreAllOrNothing(t *testing.T) {
	svc := newSettingService(t)
	base := baselineSetting()
	base.GlobalReset = "@weekly"
	must(t, svc.UpdateAllSetting(base))
	must(t, svc.SetGlobalResetLast(4102444800))
	free := refuse(t, "r", "UPDATE ON settings WHEN OLD.key='globalReset'")
	base.GlobalReset, base.WebPort = "@daily", base.WebPort+1
	if svc.UpdateAllSetting(base) == nil {
		t.Fatal("no error")
	}
	if last, _ := svc.GetGlobalResetLast(); last != 4102444800 {
		t.Error("the boundary was forgotten")
	}
	if port, _ := svc.getInt("webPort"); port == base.WebPort {
		t.Error("the port was saved")
	}
	free()
	must(t, svc.UpdateAllSetting(base))
	spec, _ := svc.GetGlobalReset()
	port, _ := svc.getInt("webPort")
	if last, _ := svc.GetGlobalResetLast(); last != 0 || spec != "@daily" || port != base.WebPort {
		t.Error(last, spec, port)
	}
}
