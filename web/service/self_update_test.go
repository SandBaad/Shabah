package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alireza0/x-ui/xray"
)

func TestReleaseList(t *testing.T) {
	f := "x-ui-linux-" + platform() + ".tar.gz"
	full := fmt.Sprintf(`[{"name":%q},{"name":%q}]`, f, f+".sha256")
	list := `[{"tag_name":"99.2.0-dev.1","prerelease":true,"assets":` + full + `},
	{"tag_name":"99.1.0","body":" better \n","assets":` + full + `},{"tag_name":"99.0.0","assets":` + full + `},{"tag_name":"v1.2","assets":` + full + `}`
	building := `,{"tag_name":"99.3.0","assets":[{"name":"` + f + `"}]}]`
	body, asked := list+building, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Header.Get("If-None-Match")
		if asked == `"a"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"a"`)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	old := panelReleasesAPI
	panelReleasesAPI = srv.URL
	defer func() { panelReleasesAPI, selfUp = old, &selfUpdate{} }()
	selfUp = &selfUpdate{}
	s := &SelfUpdateService{}
	ctx := context.Background()

	if err := s.Check(ctx); err != nil {
		t.Fatal(err)
	}
	// 99.3.0 is still being built: not offered, and asked for in full again
	if r := newest(selfUp.releases, ChannelStable, "1.0.0"); r == nil || r.Version != "99.1.0" || r.Notes != "better" {
		t.Fatalf("stable: %+v", r)
	}
	if r := newest(selfUp.releases, ChannelDev, "1.0.0"); r == nil || r.Version != "99.2.0-dev.1" || !r.Dev {
		t.Fatalf("dev: %+v", r)
	}
	// from a test version nobody goes back to an older stable one
	if r := newest(selfUp.releases, ChannelStable, "99.2.0-dev.1"); r != nil {
		t.Fatalf("offered a step back: %+v", r)
	}
	body = list + "]"
	if err := s.Check(ctx); err != nil || asked == `"a"` {
		t.Fatal(err, asked)
	}
	if err := s.Check(ctx); err != nil || asked != `"a"` || len(selfUp.releases) != 3 {
		t.Fatal("an unchanged list must be kept", err, asked, len(selfUp.releases))
	}
}

func TestMarkActivity(t *testing.T) {
	ClearOnlineUsersCache()
	t.Cleanup(ClearOnlineUsersCache)
	now := time.Unix(100000, 0)
	look := func(bytes, opened int64) bool {
		l := []xray.OnlineUserInfo{{Email: "a", Bytes: bytes, IPs: map[string]int64{"1.2.3.4": opened}}}
		markActivity(l, now)
		return l[0].Active
	}
	if !look(0, now.Unix()) {
		t.Error("a new connection has to count at once, before any traffic")
	}
	now = now.Add(5 * time.Second)
	if look(0, now.Unix()-5) {
		t.Error("an open connection alone is not activity")
	}
	if !look(10, now.Unix()-5) || look(10, now.Unix()-5) {
		t.Error("only a changed counter is activity")
	}
	if look(0, now.Unix()-5) {
		t.Error("the counters being set back is not activity")
	}
	if !look(3, now.Unix()-5) {
		t.Error("traffic after they were set back is")
	}
}

func TestOnlineChangeIsAnnounced(t *testing.T) {
	SetOnlineUsersCache(nil)
	t.Cleanup(ClearOnlineUsersCache)
	changed := func(l []xray.OnlineUserInfo) bool {
		c := OnlineChanged()
		SetOnlineUsersCache(l)
		select {
		case <-c:
			return true
		default:
			return false
		}
	}
	a := xray.OnlineUserInfo{Email: "a", IPs: map[string]int64{"1.1.1.1": 1}}
	later := xray.OnlineUserInfo{Email: "a", IPs: map[string]int64{"1.1.1.1": 9}}
	moved := xray.OnlineUserInfo{Email: "a", IPs: map[string]int64{"2.2.2.2": 9}}
	if !changed([]xray.OnlineUserInfo{a}) || changed([]xray.OnlineUserInfo{later}) || !changed([]xray.OnlineUserInfo{moved}) || !changed(nil) || changed(nil) {
		t.Fatal("wrong announcements")
	}
}

// An open panel looks for a new version by itself, but not at every request.
func TestLookWhileOpen(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked.Add(1); _, _ = w.Write([]byte("[]")) }))
	defer srv.Close()
	old := panelReleasesAPI
	panelReleasesAPI = srv.URL
	selfUp = &selfUpdate{}
	defer func() { panelReleasesAPI, selfUp = old, &selfUpdate{} }()
	s := &SelfUpdateService{}
	s.Look() // the first look after a start comes by itself
	selfUp.mu.Lock()
	selfUp.looked = time.Now().Add(-updateLookEvery - time.Second)
	selfUp.mu.Unlock()
	for range 5 {
		s.Look()
	}
	for i := 0; i < 100 && asked.Load() == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if n := asked.Load(); n != 1 {
		t.Fatal("asked GitHub ", n, " times")
	}
}
