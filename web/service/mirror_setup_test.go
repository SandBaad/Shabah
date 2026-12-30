package service

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"
)

func TestMirrorSetup(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	openTestDB(t, "s.db")
	defer database.CloseDB()
	poll, long, next, try, probe := setupPoll, setupLong, setupNext, setupTryIt, SetupProbe
	setupPoll, setupLong, setupNext = 10*time.Millisecond, 3*time.Second, 0
	stopMirrorSetup()
	defer func() {
		setupPoll, setupLong, setupNext, setupTryIt, SetupProbe = poll, long, next, try, probe
		stopMirrorSetup()
	}()
	db, cs, set := database.GetDB(), &ClusterService{}, &SettingService{}
	must(t, set.setString("tunnelEndpoint", "198.51.100.8"))
	info := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	spare := model.Node{Name: "spare", Role: "exit", Status: "active", PublicIP: "198.51.100.15", LastSeen: time.Now().Unix(), Info: info(map[string]any{"mirror": MirrorReport{}})}
	must(t, db.Create(&spare).Error)
	in := model.Inbound{Tag: "in", Remark: "home", Port: 443, Enable: true, Protocol: model.VLESS, StreamSettings: `{"network":"tcp"}`,
		Settings: `{"clients":[{"id":"u","email":"a","enable":true,"subId":"s"}],"decryption":"none"}`}
	must(t, db.Create(&in).Error)
	must(t, db.Create(&xray.ClientTraffic{InboundId: in.Id, Email: "a", Enable: true}).Error)
	used := make(chan model.Client, 100)
	SetupProbe = func(_ *model.Inbound, c model.Client) (json.RawMessage, error) {
		used <- c
		return json.RawMessage("{}"), nil
	}
	fail := errors.New("nothing came back")
	setupTryIt = func(json.RawMessage) (int64, error) { return 12, fail }

	// what the backup would say, as long as the test runs
	left, stop, done := make(chan []string, 1), make(chan struct{}), make(chan struct{})
	defer func() { close(stop); <-done }()
	go func() {
		defer close(done)
		now := []string{"443 busy"}
		for {
			select {
			case <-stop:
				return
			case now = <-left:
			case <-time.After(10 * time.Millisecond):
			}
			var n model.Node
			if db.First(&n, spare.Id).Error != nil {
				continue
			}
			on := n.MirrorWake
			rep := &MirrorReport{Mode: n.Mirror, Awake: on, Core: &on, Left: now, Busy: map[string]string{"443": "nginx"}, Check: []string{}}
			if c := setupRun.checkOf(n.Id); c != nil {
				rep.CheckOf = c.Name
				for tag := range c.Clients {
					rep.Check = append(rep.Check, tag)
				}
			}
			setupRun.heardOf(n.Id, n.Mirror != "", rep)
		}
	}()
	wait := func() SetupState {
		t.Helper()
		for range 1000 {
			if s := cs.MirrorSetup(); s.Phase != "working" {
				return s
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("it never ended", cs.MirrorSetup())
		return SetupState{}
	}
	asleep := func() {
		t.Helper()
		time.Sleep(50 * time.Millisecond)
		var n model.Node
		must(t, db.First(&n, spare.Id).Error)
		if v, _ := set.getString("mirrorSetupWoke"); n.MirrorWake || v != "" {
			t.Error("left awake", n.MirrorWake, v)
		}
	}

	must(t, cs.StartMirrorSetup(spare.Id, ""))
	s := wait()
	if s.Phase != "problem" || s.Step != setupCore || s.Problem.Key != "busyBy" || !slices.Equal(s.Problem.Args, []string{"443", "nginx"}) || s.Configs != 1 || s.Clients != 1 {
		t.Fatalf("%+v %v", s, s.Problem)
	}
	asleep()

	left <- nil // the port is free now; next, nothing gets through
	time.Sleep(50 * time.Millisecond)
	before := len(s.Lines)
	must(t, cs.StartMirrorSetup(spare.Id, ""))
	if s = wait(); s.Problem == nil || s.Problem.Key != "tryAll" || s.Step != setupTry || len(s.Lines) <= before {
		t.Fatalf("%+v %v", s, s.Problem)
	}
	asleep()
	for _, l := range s.Lines[before:] {
		if l.Key == "copied" || l.Key == "reached" {
			t.Error("it began from the start:", s.Lines[before:])
		}
	}

	setupTryIt = func(json.RawMessage) (int64, error) { return 12, nil }
	must(t, cs.StartMirrorSetup(spare.Id, ""))
	if s = wait(); s.Phase != "done" || s.Tried != 1 || s.Step != setupSteps || s.Partial || s.Lines[len(s.Lines)-1].Key != "ready" {
		t.Fatalf("%+v %v", s, s.Problem)
	}
	asleep()
	for len(used) > 0 {
		if c := <-used; !isCheckUser(c.Email) || c.ID == "u" || c.ID == "" {
			t.Error("the test went through a client's account", c)
		}
	}
	if setupRun.checkOf(spare.Id) != nil {
		t.Error("the user of the setup is still wanted")
	}
	if v := count(t, "client_traffics"); v != 1 {
		t.Error("it left something in the list of clients", v)
	}

	// the admin wakes it while a setup runs: it stays awake
	setupTryIt = func(json.RawMessage) (int64, error) { must(t, cs.WakeMirror(spare.Id, true)); return 12, nil }
	must(t, cs.StartMirrorSetup(spare.Id, ""))
	if s = wait(); s.Phase != "done" || s.Lines[len(s.Lines)-2].Key != "stays" {
		t.Fatalf("%+v %v", s, s.Problem)
	}
	var kept model.Node
	must(t, db.First(&kept, spare.Id).Error)
	if !kept.MirrorWake {
		t.Error("the setup took back what the admin switched on")
	}
	must(t, cs.WakeMirror(spare.Id, false))

	// restarted in the middle: it does not stay awake for good
	must(t, set.setString("mirrorSetupWoke", strconv.Itoa(spare.Id)))
	must(t, cs.wakeMirror(spare.Id, true))
	EndBrokenSetup()
	asleep()

	must(t, cs.SetMirror(spare.Id, ""))
	if s := cs.MirrorSetup(); s.Phase != "" {
		t.Error("still shown after it was switched off", s)
	}
	entry := model.Node{Name: "e", Role: "entry", Status: "active"}
	must(t, db.Create(&entry).Error)
	if err := cs.StartMirrorSetup(entry.Id, ""); err != ErrMirrorRole {
		t.Error(err)
	}
}
