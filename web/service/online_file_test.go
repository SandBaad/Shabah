package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alireza0/x-ui/xray"
)

// The terminal shows the same number as the overview.
func TestOnlineFile(t *testing.T) {
	s, ids := peopleForTest(t)
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	defer func(f string) { onlineFile = f }(onlineFile)
	onlineFile = filepath.Join(t.TempDir(), "x", "online")
	if _, _, err := s.Save(PersonInput{Name: "sara", Enable: true, Inbounds: []int{ids["plain"], ids["trojan"]}}); err != nil {
		t.Fatal(err)
	}
	SetOnlineUsersCache(nil)
	defer SetOnlineUsersCache(nil)
	expect := func(want string) {
		t.Helper()
		writeOnlineFile()
		if b, err := os.ReadFile(onlineFile); err != nil || string(b) != want {
			t.Errorf("%q %v, want %q", b, err, want)
		}
	}
	expect("0\n")
	l := []xray.OnlineUserInfo{{Email: "nobody knows"}}
	for _, c := range only(t, s).Configs {
		l = append(l, xray.OnlineUserInfo{Email: c.Email})
	}
	if len(l) != 3 {
		t.Fatalf("%d configs", len(l)-1)
	}
	SetOnlineUsersCache(l)
	expect("1\n")
	if i, _ := os.Stat(onlineFile); i.Mode().Perm() != 0o600 {
		t.Error("others can read it")
	}
}
