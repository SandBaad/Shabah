package service

import (
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

func TestFreeEntryPort(t *testing.T) {
	if err := database.InitDB(t.TempDir() + "/x.db"); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	n := model.Node{Name: "a", Status: "active", Info: `{"ports":[2096,2097]}`}
	db.Create(&n)
	mine, other := model.Relay{EntryNode: n.Id, ListenPort: 2099}, model.Relay{EntryNode: n.Id, ListenPort: 2098}
	db.Create(&other)
	db.Create(&mine)
	s := &RelayService{}
	if p, err := s.freeEntryPort(n.Id, 2096, &mine); p != 2099 || err != nil {
		t.Fatal(p, err)
	}
	if p, _ := s.freeEntryPort(n.Id, 2443, nil); p != 2443 {
		t.Fatal(p)
	}
	set := &SettingService{}
	_ = set.setString("subURI", "http://typed.example/")
	set.forgetSubVia(other.Id)
	if v, _ := set.getString("subURI"); v == "" {
		t.Fatal("an address the admin typed was removed")
	}
	_ = set.setInt("subViaRelay", mine.Id)
	if s.SubVia() != n.Id {
		t.Fatal("not found")
	}
	set.forgetSubVia(mine.Id)
	if v, _ := set.getString("subURI"); v != "" || s.SubVia() != 0 {
		t.Fatal("the address stayed")
	}
}
