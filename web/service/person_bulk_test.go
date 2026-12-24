package service

import (
	"testing"
	"time"
)

func TestBulk(t *testing.T) {
	s, ids := peopleForTest(t)
	add := func(name string, total, end int64) int {
		_, got, err := s.Save(PersonInput{Name: name, Enable: true, Total: total, ExpiryTime: end, Inbounds: []int{ids["plain"]}, Group: "  Fam \n ily "})
		if err != nil {
			t.Fatal(err)
		}
		return got[0]
	}
	day, now := int64(24*time.Hour/time.Millisecond), time.Now().UnixMilli()
	timed, over, use, free := add("timed", 10<<30, now+5*day), add("over", 5<<30, now-9*day), add("use", 0, -30*day), add("free", 0, 0)
	everyone := []int{timed, over, use, free}
	get := func() map[int]PersonView {
		l, err := s.List()
		if err != nil {
			t.Fatal(err)
		}
		m := map[int]PersonView{}
		for _, v := range l {
			m[v.Id] = v
		}
		return m
	}
	if g := get()[timed].Group; g != "Fam ily" {
		t.Errorf("group kept as %q", g)
	}
	uuid := get()[timed].UUID
	if _, n, err := s.Bulk(PersonBulk{Ids: everyone, Action: "extend", Days: 10, GB: 2.5}); err != nil || n != 3 {
		t.Fatalf("extend: %d, %v", n, err)
	}
	m := get()
	near := func(got, want int64) bool { return got > want-60000 && got < want+60000 }
	if v := m[timed]; !near(v.ExpiryTime, now+15*day) || v.Total != 25<<29 || v.UUID != uuid || v.Group != "Fam ily" {
		t.Errorf("timed: %+v", v.Person)
	}
	if v := m[over]; !near(v.ExpiryTime, now+10*day) {
		t.Errorf("a term that is over counts from today: %d", v.ExpiryTime)
	}
	if v := m[use]; v.ExpiryTime != -40*day || v.Total != 0 {
		t.Errorf("first use: %+v", v.Person)
	}
	if v := m[free]; v.ExpiryTime != 0 || v.Total != 0 {
		t.Errorf("no limits must stay no limits: %+v", v.Person)
	}
	if _, n, err := s.Bulk(PersonBulk{Ids: []int{timed, free}, Action: "attach", Inbounds: []int{ids["plain"], ids["trojan"]}}); err != nil || n != 2 {
		t.Fatalf("attach: %d, %v", n, err)
	}
	if n := len(get()[free].Configs); n != 2 || len(clientsOf(t, ids["trojan"])) != 2 {
		t.Errorf("attached configs: %d", n)
	}
	if _, n, err := s.Bulk(PersonBulk{Ids: everyone, Action: "detach", Inbounds: []int{ids["plain"]}}); err != nil || n != 4 {
		t.Fatalf("detach: %d, %v", n, err)
	}
	if n := len(clientsOf(t, ids["plain"])); n != 0 {
		t.Errorf("%d clients left", n)
	}
	if _, _, err := s.Bulk(PersonBulk{Ids: []int{use}, Action: "group", Group: "work"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameGroup("Fam ily", "home"); err != nil {
		t.Fatal(err)
	}
	if m = get(); m[use].Group != "work" || m[free].Group != "home" {
		t.Errorf("groups: %q %q", m[use].Group, m[free].Group)
	}
	if _, n, err := s.Bulk(PersonBulk{Ids: []int{timed, 9999}, Action: "disable"}); err == nil || n != 1 || get()[timed].Enable {
		t.Errorf("disable: %d, %v", n, err)
	}
	if _, n, err := s.Bulk(PersonBulk{Ids: []int{timed, over}, Action: "delete"}); err != nil || n != 2 || len(get()) != 2 {
		t.Errorf("delete: %d, %v", n, err)
	}
	for _, b := range []PersonBulk{{Action: "enable"}, {Ids: []int{use}, Action: "explode"}} {
		if _, _, err := s.Bulk(b); err == nil {
			t.Errorf("%+v was accepted", b)
		}
	}
}
