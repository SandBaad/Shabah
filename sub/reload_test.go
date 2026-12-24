package sub

import (
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/web/service"
)

func TestReload(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x.db")); err != nil {
		t.Fatal(err)
	}
	defer database.CloseDB()
	set := service.SettingService{}
	if on, _ := set.GetSubEnable(); !on {
		t.Error("a new panel starts with subscriptions on")
	}
	if p, _ := set.GetSubPath(); p == "/sub/" {
		t.Error("the address of a new panel can be guessed")
	}
	busy, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := busy.Addr().(*net.TCPAddr).Port
	_ = set.SetSubPort(port)
	s := NewServer()
	defer s.Stop()
	if err := s.Reload(); err == nil {
		t.Error("a busy port went unnoticed")
	}
	busy.Close()
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	get := func() error {
		r, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/")
		if err == nil {
			r.Body.Close()
		}
		return err
	}
	if err := get(); err != nil {
		t.Fatal(err)
	}
	_ = set.SetPlain("subEnable", "false")
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	if get() == nil {
		t.Error("still answers after it was switched off")
	}
}
