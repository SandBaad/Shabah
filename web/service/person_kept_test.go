package service

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"
)

const gb = int64(1) << 30

// Taking a config away must not make somebody's usage smaller.
func TestUsageSurvivesALostConfig(t *testing.T) {
	s, ids := peopleForTest(t)
	db := database.GetDB()
	in := PersonInput{Name: "sara", Enable: true, Total: 1000 * gb, Inbounds: []int{ids["plain"], ids["trojan"]}}
	if _, _, err := s.Save(in); err != nil {
		t.Fatal(err)
	}
	use := func(inbound int, up, down int64) {
		t.Helper()
		r := db.Model(&xray.ClientTraffic{}).Where("inbound_id = ?", inbound).Updates(map[string]any{"up": up, "down": down})
		if r.Error != nil || r.RowsAffected != 1 {
			t.Fatalf("%v, %d rows", r.Error, r.RowsAffected)
		}
	}
	used := func(what string, want int64) {
		t.Helper()
		if p := only(t, s); p.Up+p.Down != want {
			t.Errorf("%s: %d GB used, want %d", what, (p.Up+p.Down)/gb, want/gb)
		}
	}
	edit := func(change func(*PersonInput)) {
		t.Helper()
		in := only(t, s).input()
		change(&in)
		if _, _, err := s.Save(in); err != nil {
			t.Fatal(err)
		}
	}
	past := func(what string, want int64) {
		t.Helper()
		if p := only(t, s); p.PastUp+p.PastDown != want {
			t.Errorf("%s: %d GB in the past, want %d", what, (p.PastUp+p.PastDown)/gb, want/gb)
		}
	}
	use(ids["plain"], 100*gb, 568*gb)
	use(ids["trojan"], 0, 2*gb)
	used("at first", 670*gb)

	both := []int{ids["plain"], ids["trojan"]}
	edit(func(in *PersonInput) { in.Inbounds = both[1:] })
	used("without the config", 670*gb)
	if p := only(t, s); len(p.Configs) != 1 || p.KeptUp != 100*gb || p.KeptDown != 568*gb {
		t.Errorf("%d configs, kept %d and %d", len(p.Configs), p.KeptUp, p.KeptDown)
	}
	edit(func(in *PersonInput) { in.Inbounds = both })
	used("with the config again", 670*gb)
	if _, done, err := s.Bulk(PersonBulk{Action: "detach", Ids: []int{only(t, s).Id}, Inbounds: both}); err != nil || done != 1 {
		t.Fatal(done, err)
	}
	used("without any config", 670*gb)
	edit(func(in *PersonInput) { in.Inbounds = both })

	// what is kept counts for the quota
	enabled := func() (n int64) {
		db.Model(&xray.ClientTraffic{}).Where("enable = ?", true).Count(&n)
		return n
	}
	tick := func() {
		t.Helper()
		if _, err := s.inboundService.syncPeople(db); err != nil {
			t.Fatal(err)
		}
	}
	use(ids["plain"], 0, 329*gb)
	if tick(); enabled() != 2 {
		t.Error("stopped before the quota")
	}
	use(ids["plain"], 0, 330*gb)
	if tick(); enabled() != 0 {
		t.Error("still running with the quota used up")
	}

	// the admin corrects the number, up and down
	set := func(n int64) {
		t.Helper()
		edit(func(in *PersonInput) { in.Used = &n })
		used("corrected", n)
	}
	set(1200 * gb)
	set(700 * gb)
	if tick(); enabled() != 2 {
		t.Error("below the quota again, but stopped")
	}
	set(0)
	past("a wrong number is no past", 0)

	// a whole inbound goes
	use(ids["trojan"], 0, 5*gb)
	if _, err := s.inboundService.DelInbound(ids["trojan"]); err != nil {
		t.Fatal(err)
	}
	used("without the inbound", 5*gb)

	// and a reset starts at nothing
	if _, err := s.ResetTraffic(only(t, s).Id); err != nil {
		t.Fatal(err)
	}
	used("after a reset", 0)
	past("after a reset", 5*gb)
	use(ids["plain"], 0, 3*gb)
	db.Model(&model.Person{}).Where("1 = 1").Update("kept_down", gb)
	if err := s.inboundService.ResetAllClientTraffics(-1); err != nil {
		t.Fatal(err)
	}
	used("after the reset for all", 0)
	past("after the reset for all", 9*gb)

	// the same when the account renews itself
	db.Model(&model.Person{}).Where("1 = 1").Update("kept_down", gb)
	db.Model(&xray.ClientTraffic{}).Where("1 = 1").Updates(map[string]any{"reset": 30, "expiry_time": 1000, "down": gb})
	if _, n, err := s.inboundService.autoRenewClients(db); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	used("after renewal", 0)
	past("after renewal", 11*gb)

	// the daily numbers stay with the person as well
	id := only(t, s).Id
	db.Create(&model.PersonDay{PersonId: id, Day: "2020-01-01", Down: gb})
	CleanupPeopleRecords()
	if err := s.Forget(id); err != nil {
		t.Fatal(err)
	}
	var n int64
	if db.Model(&model.PersonDay{}).Count(&n); n != 1 {
		t.Error("the daily usage is gone")
	}
	if _, err := s.Delete(id); err != nil {
		t.Fatal(err)
	}
	if db.Model(&model.PersonDay{}).Count(&n); n != 0 {
		t.Error("the usage of a deleted client is still there")
	}
}

// A config that is given back is the one that was taken away: apps that still
// have it must not need a new link.
func TestConfigComesBackTheSame(t *testing.T) {
	s, ids := peopleForTest(t)
	every := all(ids)
	if _, _, err := s.Save(PersonInput{Name: "sara", Enable: true, Inbounds: every}); err != nil {
		t.Fatal(err)
	}
	// as after a move from another panel: keys of its own in every inbound
	p := only(t, s)
	_, mine, _, err := s.find(p.Id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mine {
		if m.in.Protocol == model.VLESS {
			next := maps.Clone(m.raw)
			next["id"], next["comment"] = "11111111-2222-4333-8444-555555555555", "hers"
			if _, err := s.inboundService.UpdateInboundClient(clientData(m.in.Id, next), clientKey(m.in.Protocol, m.raw)); err != nil {
				t.Fatal(err)
			}
		}
	}
	look := func() map[int]string {
		t.Helper()
		_, mine, _, err := s.find(p.Id)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int]string{}
		for _, m := range mine {
			b, _ := json.Marshal(m.raw)
			out[m.in.Id] = string(b)
		}
		return out
	}
	choose := func(l []int, change func(*PersonInput)) {
		t.Helper()
		in := only(t, s).input()
		in.Inbounds = l
		if change != nil {
			change(&in)
		}
		if _, _, err := s.Save(in); err != nil {
			t.Fatal(err)
		}
	}
	before := look()
	choose([]int{}, nil)
	if len(look()) != 0 {
		t.Fatal("still there")
	}
	if b, _ := json.Marshal(only(t, s)); strings.Contains(string(b), "11111111") {
		t.Error("the list shows keys that are not in use")
	}
	choose(every, nil)
	if after := look(); !maps.Equal(before, after) || len(after) != 4 {
		t.Errorf("not the same:\n%v\n%v", before, after)
	}

	// the admin may want new keys instead: then every old link stays dead
	choose([]int{}, nil)
	if in := only(t, s).TakenIn; len(in) != 4 {
		t.Errorf("the panel can ask about %v only", in)
	}
	choose(every, func(in *PersonInput) { in.FreshKeys = true })
	if p := only(t, s); len(p.TakenIn) != 0 || len(p.Configs) != 4 {
		t.Errorf("%d configs, still to ask about %v", len(p.Configs), p.TakenIn)
	}
	fresh := look()
	_, mine, _, _ = s.find(p.Id)
	for _, m := range mine {
		var was map[string]any
		_ = json.Unmarshal([]byte(before[m.in.Id]), &was)
		secret := func(c map[string]any) string { return str(c, "id") + str(c, "password") + str(c, "privateKey") }
		if now := secret(m.raw); now == "" || now == secret(was) {
			t.Errorf("inbound %d (%s) has its old keys", m.in.Id, m.in.Protocol)
		}
	}
	choose(every, nil) // a later save changes nothing
	if !maps.Equal(fresh, look()) {
		t.Error("the new keys did not last")
	}
	if _, _, err := s.Bulk(PersonBulk{Action: "detach", Ids: []int{p.Id}, Inbounds: every}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Bulk(PersonBulk{Action: "attach", Ids: []int{p.Id}, Inbounds: every}); err != nil || !maps.Equal(fresh, look()) {
		t.Error("for many at once: not the same keys", err)
	}
	before = look()

	// somebody else has the address and the key by now
	var plain map[string]any
	_ = json.Unmarshal([]byte(before[ids["plain"]]), &plain)
	plainKey := str(plain, "id")
	choose([]int{}, nil)
	if _, _, err := s.Save(PersonInput{Name: "thief", Enable: true, UUID: plainKey, Inbounds: every}); err != nil {
		t.Fatal(err)
	}
	in := PersonInput{}
	l, _ := s.List()
	for _, v := range l {
		if v.Name == "sara" {
			in = v.input()
		}
	}
	in.Inbounds = every
	if _, _, err := s.Save(in); err != nil {
		t.Fatal(err)
	}
	if after := look(); len(after) != 4 || after[ids["plain"]] == before[ids["plain"]] || after[ids["wg"]] == before[ids["wg"]] || after[ids["trojan"]] != before[ids["trojan"]] {
		t.Errorf("with somebody in the way: %v", after)
	}
	for _, v := range l {
		if v.Name == "thief" {
			if _, err := s.Delete(v.Id); err != nil {
				t.Fatal(err)
			}
		}
	}

	// new keys are there to shut out old links: those must stay dead
	before = look()
	choose([]int{}, nil)
	if _, err := s.NewKeys(p.Id); err != nil {
		t.Fatal(err)
	}
	choose(every, nil)
	for id, now := range look() {
		if now == before[id] {
			t.Errorf("inbound %d has its old keys again", id)
		}
	}
	before = look()
	choose([]int{}, nil)
	choose(every, func(in *PersonInput) { in.UUID, in.Password = "", "" })
	for id, now := range look() {
		if now == before[id] {
			t.Errorf("inbound %d ignores the new identity", id)
		}
	}
}
