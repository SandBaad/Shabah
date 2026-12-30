package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

// A device that got its configs from the backup, and a choice made there, reach
// the main panel; a block of the main panel is never undone by that.
func TestNotesFromTheBackup(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	openTestDB(t, "b.db")
	defer database.CloseDB()
	db, set := database.GetDB(), &SettingService{}
	person := func() model.Person {
		p := model.Person{Name: "a", SubID: "sub-a", DeviceLimit: 2}
		must(t, db.Create(&p).Error)
		return p
	}
	dev := func(id string) DeviceRequest {
		return DeviceRequest{HWID: "hwid-" + id, OS: "Android", Model: id, UserAgent: "App/1"}
	}
	s := &PersonService{}
	p := person()
	must(t, set.setBool("adBlock", true))

	if s.CheckDevice("sub-a", dev("zero")); count(t, "mirror_notes") != 0 {
		t.Fatal("a server that is no backup keeps notes")
	}
	must(t, db.Exec("DELETE FROM person_devices").Error)
	joined(t)
	must(t, set.setString("nodeMirror", mirrorSleep))
	for range 3 {
		s.CheckDevice("sub-a", dev("new"))
	}
	s.CheckDevice("sub-a", dev("bad"))
	must(t, AdFilter.ChooseBySub("sub-a", true))
	notes, err := notesForMain(db, noteBatch)
	must(t, err)
	if len(notes) != 3 {
		t.Fatal("notes:", notes)
	}
	// a copy that came before the main panel knew: they stay
	c, hash, err := makeCopy(&model.Node{Id: 9, Name: "x"})
	must(t, err)
	c.Tables["person_devices"] = nil
	c.Tables["people"][0]["ads"] = float64(0)
	b, _ := json.Marshal(c)
	c = &mirrorCopy{}
	must(t, json.Unmarshal(b, c))
	must(t, applyCopy(c, hash))
	var q model.Person
	must(t, db.First(&q, p.Id).Error)
	if count(t, "person_devices") != 2 || q.Ads != 1 {
		t.Fatal("a copy took away what the main panel did not know:", count(t, "person_devices"), q.Ads)
	}
	b, _ = json.Marshal(notes)
	must(t, json.Unmarshal(b, &notes))
	database.CloseDB()

	openTestDB(t, "m.db") // the main panel
	db = database.GetDB()
	must(t, set.setBool("adBlock", true))
	must(t, set.setString("nodeMirror", ""))
	p = person()
	var bad string
	for _, n := range notes {
		if n.Device != nil && n.Device.Model == "bad" {
			bad = n.Key
		}
	}
	must(t, db.Create(&model.PersonDevice{PersonId: p.Id, Key: bad, Exact: true, Model: "bad", Blocked: true, LastSeen: 5}).Error)
	must(t, db.Create(&model.PersonDevice{PersonId: p.Id, Key: "x", Exact: true, Model: "own"}).Error)
	must(t, db.Create(&model.PersonDevice{PersonId: p.Id, Key: "y", Exact: true, Model: "own2"}).Error)
	for range 2 { // the answer got lost once
		taken, err := takeNotes(notes)
		must(t, err)
		if len(taken) != 3 {
			t.Fatal("taken", taken)
		}
	}
	must(t, db.First(&q, p.Id).Error)
	if n := count(t, "person_devices"); n != 4 || q.Ads != 1 {
		t.Error("devices", n, "ads", q.Ads)
	}
	if v := s.CheckDevice("sub-a", dev("bad")); v.Allowed || !v.Blocked {
		t.Error("a block was undone", v)
	}
	if v := s.CheckDevice("sub-a", dev("new")); !v.Allowed {
		t.Error("the device from the backup lost its place", v)
	}
	if v := s.CheckDevice("sub-a", dev("one more")); v.Allowed || !v.Full {
		t.Error("one too many, and yet another gets in", v)
	}
	// a new change of the same thing is a new note; an older one than what was
	// decided here is not taken over
	must(t, AdFilter.Choose(p.Id, false))
	again := []mirrorNote{{Id: 9, Event: "x1", Kind: noteAds, Person: p.Id, Sub: p.SubID, Ads: 1, At: time.Now().Add(-time.Hour).UnixMilli()}}
	_, err = takeNotes(again)
	must(t, err)
	if must(t, db.First(&q, p.Id).Error); q.Ads != -1 {
		t.Error("an older choice won", q.Ads)
	}
	again[0].Event, again[0].At = "x2", time.Now().Add(time.Second).UnixMilli()
	_, err = takeNotes(again)
	must(t, err)
	if must(t, db.First(&q, p.Id).Error); q.Ads != 1 {
		t.Error("a new choice was lost", q.Ads)
	}
	// the number belongs to somebody else by now
	must(t, db.Model(&q).Update("sub_id", "other").Error)
	must(t, db.Exec("DELETE FROM person_devices").Error)
	must(t, db.Exec("DELETE FROM mirror_receipts").Error)
	if taken, err := takeNotes(notes); err != nil || len(taken) != 3 || count(t, "person_devices") != 0 {
		t.Error("given to somebody else", taken, err)
	}
}

func TestNotesTakenOnlyAsSent(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	openTestDB(t, "b.db")
	defer database.CloseDB()
	db := database.GetDB()
	joined(t)
	must(t, (&SettingService{}).setString("nodeMirror", mirrorSleep))
	p := model.Person{Name: "a", SubID: "sub-a", Ads: 1}
	must(t, db.Create(&p).Error)
	must(t, noteForMain(db, noteAds, p.Id, ""))
	sent, err := notesForMain(db, 9)
	must(t, err)
	time.Sleep(3 * time.Millisecond)
	must(t, noteForMain(db, noteAds, p.Id, "")) // pressed again meanwhile
	must(t, notesTaken(sent, []int{sent[0].Id}))
	if count(t, "mirror_notes") != 1 {
		t.Fatal("a newer choice was forgotten")
	}
	sent, _ = notesForMain(db, 9)
	must(t, notesTaken(sent, []int{sent[0].Id}))
	if count(t, "mirror_notes") != 0 {
		t.Error("kept although it was taken")
	}
	must(t, noteForMain(db, noteDevice, 999, "k")) // a person that is gone
	if l, err := notesForMain(db, 9); err != nil || len(l) != 0 || count(t, "mirror_notes") != 0 {
		t.Error(l, err)
	}
}

func count(t *testing.T, table string) int {
	t.Helper()
	var n int64
	must(t, database.GetDB().Table(table).Count(&n).Error)
	return int(n)
}
