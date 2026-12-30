package service

import (
	"os"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
)

const testDay = int64(86400000)

// lateReport is a backup that counted something for the only person and could
// not tell the main panel yet.
type lateReport struct {
	t     *testing.T
	s     *PersonService
	in    PersonInput
	node  int
	seq   int64
	usage map[string]mirrorCount
	v     PersonView
}

func usedOnBackup(t *testing.T, in PersonInput, inbounds ...string) *lateReport {
	t.Helper()
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	s, ids := peopleForTest(t)
	for _, n := range inbounds {
		in.Inbounds = append(in.Inbounds, ids[n])
	}
	in.Name, in.Enable = "mina", true
	_, _, err := s.Save(in)
	must(t, err)
	n := model.Node{Name: "b", Role: "backup", Status: "active"}
	must(t, database.GetDB().Create(&n).Error)
	r := &lateReport{t: t, s: s, in: in, node: n.Id, v: only(t, s)}
	r.use(12345)
	return r
}

// use counts on the backup and makes the report there.
func (r *lateReport) use(down int64) {
	r.t.Helper()
	must(r.t, writeSecret("identity.json", []byte(`{"cluster":"c","name":"b","role":"backup","addr":"127.0.0.1:1","pin":"p"}`)))
	must(r.t, writeSecret("cert.pem", []byte("x")))
	must(r.t, (&SettingService{}).saveSetting("nodeMirror", mirrorLive))
	must(r.t, writeTx(func(tx *gorm.DB) error {
		return keepUsage(tx, nil, []*xray.ClientTraffic{{Email: only(r.t, r.s).Configs[0].Email, Down: down}})
	}))
	var err error
	r.seq, r.usage, _, err = pendingUsage()
	must(r.t, err)
	if len(r.usage) != 1 {
		r.t.Fatal("no report", r.usage)
	}
	must(r.t, (&SettingService{}).saveSetting("nodeMirror", ""))
	must(r.t, os.RemoveAll(nodeDir()))
}

func (r *lateReport) arrives() PersonView {
	r.t.Helper()
	for range 2 { // the answer gets lost once
		must(r.t, countMirror(r.node, r.seq, r.usage))
	}
	return only(r.t, r.s)
}

func (r *lateReport) row() (t xray.ClientTraffic) {
	must(r.t, database.GetDB().Order("id").First(&t).Error)
	return t
}

func near(a, b int64) bool { return a-b < 200 && b-a < 200 }

func TestLateReportOfSomebodyGone(t *testing.T) {
	for _, old := range []bool{false, true} { // a backup that sends no numbers
		r := usedOnBackup(t, PersonInput{ExpiryTime: -testDay}, "plain")
		if old {
			for k, u := range r.usage {
				r.usage[k] = mirrorCount{Up: u.Up, Down: u.Down}
			}
		}
		_, err := r.s.Delete(r.v.Id)
		must(t, err)
		_, _, err = r.s.Save(r.in)
		must(t, err)
		if v := r.arrives(); v.Id == r.v.Id || v.Down != 0 || v.ExpiryTime != -testDay {
			t.Errorf("old backup %v: somebody else was charged: %d bytes, term %d", old, v.Down, v.ExpiryTime)
		}
	}
}

func TestLateReportAfterRename(t *testing.T) {
	r := usedOnBackup(t, PersonInput{}, "plain")
	in := r.in
	in.Id, in.Name, in.SubID, in.UUID = r.v.Id, "sara", r.v.SubID, r.v.UUID
	_, _, err := r.s.Save(in)
	must(t, err)
	if v := r.arrives(); v.Name != "sara" || v.Down != 12345 {
		t.Errorf("%s has %d", v.Name, v.Down)
	}
}

func TestLateReportOfATermThatIsOver(t *testing.T) {
	r := usedOnBackup(t, PersonInput{Total: 1 << 30}, "plain")
	_, err := (&InboundService{}).ResetClientTraffic(r.v.Configs[0].InboundId, r.v.Configs[0].Email)
	must(t, err)
	if v := r.arrives(); v.Down != 0 {
		t.Errorf("the new term has %d of the old one", v.Down)
	}
	var d model.PersonDay
	must(t, database.GetDB().First(&d).Error)
	if d.Down != 12345 {
		t.Errorf("their history has %d", d.Down)
	}
	// and what is used in the new term counts
	r.seq = 0
	must(t, database.GetDB().Where("1 = 1").Delete(&model.MirrorUsage{}).Error)
	must(t, (&SettingService{}).saveSetting("mirrorSent", ""))
	r.use(7)
	if v := r.arrives(); v.Down != 7 {
		t.Errorf("the new term has %d", v.Down)
	}
}

func TestRenewedOnBothServers(t *testing.T) {
	r := usedOnBackup(t, PersonInput{Total: 1 << 30, Reset: 30, ExpiryTime: time.Now().Add(time.Hour).UnixMilli()}, "plain")
	// used on the backup after it renewed by itself; the main server was away and has not yet
	for k, u := range r.usage {
		u.Term++
		r.usage[k] = u
	}
	db := database.GetDB()
	past := time.Now().Add(-time.Hour).UnixMilli()
	must(t, db.Model(&xray.ClientTraffic{}).Where("1 = 1").Updates(map[string]any{"expiry_time": past, "down": 999}).Error)
	must(t, db.Model(&model.Person{}).Where("1 = 1").Update("expiry_time", past).Error)
	if v := r.arrives(); v.Down != 12345 || v.ExpiryTime < time.Now().UnixMilli() {
		t.Errorf("%d bytes, until %d", v.Down, v.ExpiryTime)
	}
}

func TestFirstUseOnTheBackup(t *testing.T) {
	for _, usedHere := range []bool{false, true} { // on the main server too, before the report came
		r := usedOnBackup(t, PersonInput{ExpiryTime: -30 * testDay}, "plain", "trojan")
		first := time.Now().UnixMilli() - 3*testDay
		for k, u := range r.usage {
			u.Since = first
			r.usage[k] = u
		}
		if usedHere {
			err, _ := (&InboundService{}).AddTraffic(nil, []*xray.ClientTraffic{{Email: r.v.Configs[1].Email, Down: 5}, {Email: r.v.Configs[0].Email, Down: 5}})
			must(t, err)
			if v := only(t, r.s); !near(v.ExpiryTime, time.Now().UnixMilli()+30*testDay) {
				t.Fatal("the term did not begin", v.ExpiryTime)
			}
		}
		v := r.arrives()
		if v.ExpiryTime != first+30*testDay {
			t.Errorf("used here %v: ends %d days off", usedHere, (v.ExpiryTime-first-30*testDay)/testDay)
		}
		var ts []xray.ClientTraffic
		must(t, database.GetDB().Find(&ts).Error)
		for _, x := range ts {
			if x.ExpiryTime != v.ExpiryTime || x.Started != first {
				t.Errorf("used here %v: %s ends %d, began %d", usedHere, x.Email, x.ExpiryTime, x.Started)
			}
		}
		for _, c := range v.Configs {
			in, err := (&InboundService{}).GetInbound(c.InboundId)
			must(t, err)
			cs, _ := (&InboundService{}).GetClients(in)
			for _, x := range cs {
				if x.ExpiryTime != v.ExpiryTime {
					t.Errorf("the config of %s says %d", x.Email, x.ExpiryTime)
				}
			}
		}
	}
}

func TestLateReportDoesNotTouchANewDate(t *testing.T) {
	r := usedOnBackup(t, PersonInput{ExpiryTime: -30 * testDay}, "plain")
	in := r.in
	in.Id, in.SubID, in.UUID, in.ExpiryTime = r.v.Id, r.v.SubID, r.v.UUID, time.Now().Add(90*24*time.Hour).UnixMilli()
	_, _, err := r.s.Save(in)
	must(t, err)
	if v := r.arrives(); v.ExpiryTime != in.ExpiryTime || v.Down != 12345 {
		t.Errorf("%d bytes, until %d", v.Down, v.ExpiryTime)
	}
}
