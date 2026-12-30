package service

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

// readyBackup is a main panel whose backup reports that all is well.
func readyBackup(t *testing.T, mode string) *ClusterService {
	t.Helper()
	cs := newClusterForTest(t)
	n, _, _ := enroll(t, cs, "spare", "backup")
	report := func(left string) {
		b, _ := json.Marshal(map[string]any{"mirror": MirrorReport{Mode: mode, At: 1, Serves: true, Left: strings.Fields(left)}})
		must(t, database.GetDB().Model(&model.Node{}).Where("id = ?", n.Id).Updates(map[string]any{"info": string(b), "last_seen": time.Now().Unix(), "mirror": mode, "public_ip": "198.51.100.20"}).Error)
		setupRun.heardOf(n.Id, true, &MirrorReport{Mode: mode, At: 1, Serves: true, Left: strings.Fields(left)})
	}
	report("")
	must(t, cs.settingService.saveSetting("tunnelEndpoint", "198.51.100.8"))
	return cs
}

func TestServeNeedsANameAndAReadyBackup(t *testing.T) {
	cs := readyBackup(t, mirrorSleep)
	for _, name := range []string{"", "198.51.100.8", "no spaces.example.com"} {
		if err := cs.StartServe(name); !errors.Is(err, ErrServeNoName) {
			t.Errorf("%q: %v", name, err)
		}
	}
	must(t, cs.settingService.saveSetting("tunnelEndpoint", "sub.example.com"))
	if err := cs.StartServe("sub.example.com"); !errors.Is(err, ErrServeOwnName) {
		t.Error("the tunnels would move along:", err)
	}
	must(t, cs.settingService.saveSetting("tunnelEndpoint", "198.51.100.8"))
	m := mirrorNode()
	setupRun.heardOf(m.Id, true, &MirrorReport{Mode: mirrorSleep, At: 1, Serves: true, Left: []string{"443 busy"}})
	if err := cs.StartServe("sub.example.com"); !errors.Is(err, ErrServeNotReady) || !strings.Contains(err.Error(), "443 busy") {
		t.Error(err)
	}
	setupRun.heardOf(m.Id, true, &MirrorReport{Mode: mirrorSleep, At: 1})
	if err := cs.StartServe("sub.example.com"); err == nil || !strings.Contains(err.Error(), "older") {
		t.Error("a backup that does not know how:", err)
	}
	if loadServe().Step != "" || mirrorNode().Mirror != mirrorSleep {
		t.Error("a refused move changed something")
	}
}

func TestServeThereAndBack(t *testing.T) {
	cs := readyBackup(t, mirrorSleep)
	row := `{"network":"tcp","externalProxy":[{"dest":"198.51.100.8","port":443},{"dest":"203.0.113.7","port":443}]}`
	in := model.Inbound{Tag: "a", Port: 443, Enable: true, Protocol: model.VLESS, Settings: `{"clients":[]}`, StreamSettings: row}
	must(t, database.GetDB().Create(&in).Error)
	must(t, cs.StartServe("Sub.Example.com"))
	first := loadServe()
	if first.Step != serveDNS || first.Name != "sub.example.com" || mirrorNode().Mirror != mirrorLive {
		t.Fatal(first, mirrorNode().Mirror)
	}
	if h, _, _ := ShareHosts(); !h.Moved || h.Name != "sub.example.com" || h.Main != "198.51.100.8" {
		t.Error(h)
	}
	_, hash, err := makeCopy(mirrorNode())
	must(t, err)
	time.Sleep(1100 * time.Millisecond)
	must(t, cs.StartServe("sub.example.com")) // pressed twice
	if loadServe().Since != first.Since {
		t.Error("the second press began anew")
	}
	must(t, cs.serveDone(first))
	must(t, cs.serveDone(first)) // a slow check comes in late
	if loadServe().Step != serveOn {
		t.Fatal(loadServe())
	}
	if err := cs.ServeBack("10.0.0.1"); !errors.Is(err, ErrServeAddress) {
		t.Error(err)
	}
	must(t, cs.ServeBack("198.51.100.99"))
	h, _, _ := ShareHosts()
	if h.Moved || h.Main != "198.51.100.99" {
		t.Error("on the way back:", h)
	}
	must(t, database.GetDB().First(&in, in.Id).Error)
	if !strings.Contains(in.StreamSettings, "198.51.100.99") || strings.Contains(in.StreamSettings, "198.51.100.8\"") || !strings.Contains(in.StreamSettings, "203.0.113.7") {
		t.Error(in.StreamSettings)
	}
	if v, _ := (&TunnelService{}).endpointOf(0); v != "198.51.100.8" {
		t.Error("the tunnels moved along:", v)
	}
	must(t, cs.serveDone(loadServe()))
	if loadServe().Step != "" || mirrorNode().Mirror != mirrorSleep {
		t.Error("not as before:", loadServe(), mirrorNode().Mirror)
	}
	if _, after, _ := makeCopy(mirrorNode()); after == hash {
		t.Error("the backup is not told")
	}
}

func TestServePeopleAreCountedOnce(t *testing.T) {
	cs := readyBackup(t, mirrorLive)
	must(t, cs.StartServe("sub.example.com"))
	at := loadServe().Since
	db := database.GetDB()
	for i, p := range []model.Person{{BackupAt: at + 1, EntryAt: at + 2}, {EntryAt: at + 1}, {BackupAt: at - 50}, {}, {BackupAt: at + 1}} {
		p.Name, p.SubID, p.Enable = fmt.Sprint("p", i), fmt.Sprint("sub", i), i != 4
		must(t, db.Create(&p).Error)
	}
	db.Model(&model.Person{}).Where("name = 'p4'").Update("enable", false)
	v, err := cs.ServeView()
	must(t, err)
	if v.People != (ServePeople{All: 4, Backup: 1, Entry: 1, Unseen: 2}) {
		t.Error(v.People)
	}
}

// a stand-in for Cloudflare
type fakeCF struct {
	records []cfRecord
	status  int
	patched []string
	racing  string
}

func (f *fakeCF) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	say := func(v any) { b, _ := json.Marshal(v); fmt.Fprintf(w, `{"success":true,"result":%s}`, b) }
	switch {
	case r.Header.Get("Authorization") != "Bearer good":
		w.WriteHeader(403)
		_, _ = io.WriteString(w, `{"success":false,"errors":[{"code":9109,"message":"Invalid access token"}]}`)
	case f.status != 0:
		w.WriteHeader(f.status)
	case r.URL.Path == "/zones" && r.URL.Query().Get("name") == "example.com":
		say([]map[string]string{{"id": "z"}})
	case r.URL.Path == "/zones":
		say([]int{})
	case r.Method == "PATCH":
		b, _ := io.ReadAll(r.Body)
		f.patched = append(f.patched, string(b))
		_ = json.Unmarshal(b, &f.records[0])
		say(f.records[0])
	default:
		say(f.records)
	}
}

func TestMoveNameThroughCloudflare(t *testing.T) {
	cs := readyBackup(t, mirrorLive)
	f := &fakeCF{records: []cfRecord{{ID: "r", Type: "A", Content: "198.51.100.8", TTL: 300}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	old := cloudflareAPI
	cloudflareAPI = srv.URL
	defer func() { cloudflareAPI = old }()
	ctx := context.Background()
	if _, err := cs.MoveName(ctx, "good", "", false); !errors.Is(err, ErrServeStep) {
		t.Error("nothing moves, and the record could be changed:", err)
	}
	must(t, cs.StartServe("sub.example.com"))
	if _, err := cs.MoveName(ctx, "bad", "198.51.100.8", true); !errors.Is(err, ErrDNSToken) {
		t.Error(err)
	}
	ch, err := cs.MoveName(ctx, "good", "", false)
	if err != nil || ch.From != "198.51.100.8" || ch.To != "198.51.100.20" || ch.TTL != 300 || len(f.patched) != 0 {
		t.Fatal(ch, err, f.patched)
	}
	f.records[0].Content = "192.0.2.1" // somebody was faster
	if _, err := cs.MoveName(ctx, "good", ch.From, true); !errors.Is(err, ErrDNSChanged) || len(f.patched) != 0 {
		t.Error(err, f.patched)
	}
	f.records[0].Content = "198.51.100.8"
	for range 2 {
		if ch, err = cs.MoveName(ctx, "good", f.records[0].Content, true); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.patched) != 1 || f.patched[0] != `{"content":"198.51.100.20"}` || f.records[0].TTL != 300 {
		t.Error(f.patched, f.records)
	}
	if v, _ := cs.settingService.getString(serveKey); strings.Contains(v, "good") || !strings.Contains(v, "198.51.100.8") && !strings.Contains(v, "198.51.100.20") {
		t.Error("saved:", v)
	}
	must(t, cs.ServeBack(""))
	if ch, err = cs.MoveName(ctx, "good", "198.51.100.20", true); err != nil || f.records[0].Content != "198.51.100.8" {
		t.Error("back:", ch, err, f.records)
	}
	for want, recs := range map[error][]cfRecord{ErrDNSSix: {{Type: "A", Content: "1.1.1.1"}, {Type: "AAAA", Content: "2001:db8::1"}}, ErrDNSAlias: {{Type: "CNAME", Content: "x"}},
		ErrDNSRecord: {{Type: "A"}, {Type: "A"}}} {
		f.records = recs
		if _, err := cs.MoveName(ctx, "good", "", false); !errors.Is(err, want) {
			t.Errorf("want %v, got %v", want, err)
		}
	}
	for st, want := range map[int]error{429: ErrDNSDown, 502: ErrDNSDown} {
		f.status = st
		if _, err := cs.MoveName(ctx, "good", "", false); !errors.Is(err, want) {
			t.Error(st, err)
		}
	}
}

func TestEntryTraffic(t *testing.T) {
	newTestDB(t)
	db := database.GetDB()
	n := model.Node{Name: "tehran", Role: "entry", Status: "active"}
	must(t, db.Create(&n).Error)
	const gb = 1 << 30
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.Local)
	say := func(boot string, up, down uint64) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"net": meterReport{Boot: boot, Up: up, Down: down}})
		must(t, takeMeter(&n, b, now))
	}
	get := func() EntryBudget {
		t.Helper()
		var m model.EntryMeter
		must(t, db.First(&m, n.Id).Error)
		b, err := budgetOf(db, n, m, now)
		must(t, err)
		return b
	}
	say("a", 500*gb, 500*gb) // from before anybody looked
	if b := get(); b.Used != 0 || b.Rate != -1 || b.Hours != -1 {
		t.Error("made up:", b)
	}
	must(t, (&ClusterService{}).SetEntryLimit(n.Id, 100*gb, 15, "both", -1))
	for i := range 6 {
		now = now.Add(10 * time.Minute)
		say("a", 500*gb+uint64(i+1)*gb/2, 500*gb+uint64(i+1)*gb/2)
		say("a", 500*gb+uint64(i+1)*gb/2, 500*gb+uint64(i+1)*gb/2) // the same word twice
	}
	b := get()
	if b.Used != 6*gb || b.Rate < 5*gb || b.Rate > 8*gb || b.Hours < 11 || b.Hours > 19 {
		t.Errorf("used %d, rate %d, hours %d", b.Used/gb, b.Rate/gb, b.Hours)
	}
	now = now.Add(10 * time.Minute)
	say("b", gb/2, gb/2) // started again
	if b = get(); b.Used != 7*gb {
		t.Error("after a restart:", b.Used/gb)
	}
	now = now.Add(5 * time.Hour)
	say("b", 3*gb, 3*gb) // was silent, then says all at once
	if b = get(); b.Used != 12*gb || b.Rate > 4*gb {
		t.Errorf("after a silence: used %d, rate %.1f", b.Used/gb, float64(b.Rate)/gb)
	}
	must(t, (&ClusterService{}).SetEntryLimit(n.Id, 100*gb, 15, "both", 70*gb))
	db.Model(&model.EntryMeter{}).Where("1=1").Update("base_at", now.Unix())
	if b = get(); b.Used != 70*gb {
		t.Error("what the provider shows:", b.Used/gb)
	}
	now = time.Date(2026, 4, 15, 0, 30, 0, 0, time.Local)
	if b = get(); b.Used != 0 {
		t.Error("the new month has", b.Used/gb)
	}
	must(t, (&ClusterService{}).SetEntryLimit(n.Id, 100*gb, 15, "down", -1))
	now = time.Date(2026, 3, 21, 0, 0, 0, 0, time.Local)
	db.Model(&model.EntryMeter{}).Where("1=1").Update("base_at", 0)
	if b = get(); b.Used != 6*gb {
		t.Error("download alone:", b.Used/gb)
	}
}

func TestMonthOfTraffic(t *testing.T) {
	for _, c := range [][4]string{{"2026-03-20", "31", "2026-02-28", "2026-03-31"}, {"2026-03-31", "31", "2026-03-31", "2026-04-30"}, {"2026-01-01", "15", "2025-12-15", "2026-01-15"}, {"2028-02-29", "30", "2028-02-29", "2028-03-30"}} {
		at, _ := time.ParseInLocation("2006-01-02", c[0], time.Local)
		var day int
		fmt.Sscan(c[1], &day)
		s, e := monthOf(at.Add(time.Hour), day)
		if s.Format("2006-01-02") != c[2] || e.Format("2006-01-02") != c[3] {
			t.Error(c, s, e)
		}
	}
}

// Whatever the way to it, the answer has to be from the right server.
func TestServeAnswerFromTheRightServer(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	cs := readyBackup(t, mirrorLive)
	orig := PlannedLinks
	defer func() { PlannedLinks = orig }()
	PlannedLinks = func(string) []string { return []string{"a", "b"} }
	pub, priv, err := ed25519.GenerateKey(nil)
	must(t, err)
	must(t, cs.StartServe("sub.example.com"))
	ways := []string{"", "192.0.2.41", "2001:db8::23", mainAddress()}
	for _, step := range []string{serveDNS, serveBack} {
		st := loadServe()
		st.Step = step
		must(t, writeTx(st.save))
		c, err := cs.newServeCheck(st)
		must(t, err)
		c.node.PublicKey = base64.StdEncoding.EncodeToString(pub)
		r := httptest.NewRequest("GET", "https://sub.example.com/sub/shabah-check", nil)
		r.Header.Set(CheckHeader, c.header)
		ans, ok := AnswerServeCheck(r, st.Name)
		if !ok {
			t.Fatal("no answer")
		}
		main := ans.(serveSays)
		backup := main
		backup.Who = c.node.Id
		backup.Sig = ed25519.Sign(priv, backup.text())
		good, bad := backup, main
		if step == serveBack {
			good, bad = main, backup
		}
		other := good
		other.Links = "other"
		if other.Who == 0 {
			other = good
			other.Who = c.node.Id + 100
		} else {
			other.Sig = ed25519.Sign(priv, other.text())
		}
		for _, ip := range append(ways, nodeEndpoint(c.node)) {
			for _, x := range []struct {
				a    serveSays
				want string
			}{{good, ""}, {bad, "old"}} {
				b, _ := json.Marshal(x.a)
				got := ""
				if err := c.right(b, c.nonce, ip); err != nil {
					got = err.Error()
				}
				if got != x.want {
					t.Errorf("%s by %q: %q, want %q", step, ip, got, x.want)
				}
			}
			if b, _ := json.Marshal(other); c.right(b, c.nonce, ip) == nil {
				t.Errorf("%s by %q: a wrong answer passed", step, ip)
			}
		}
	}
}

// An address in the settings is refused before anything changes.
func TestServeRefusesAnAddressInTheSettings(t *testing.T) {
	for _, set := range [][2]string{{"subURI", "https://198.51.100.8/sub/"}, {"subURI", "https://[2001:db8::8]:2096/sub/"}, {"subDomain", "198.51.100.8"}} {
		t.Run(set[1], func(t *testing.T) {
			t.Setenv("XUI_DB_FOLDER", t.TempDir())
			cs := readyBackup(t, mirrorSleep)
			must(t, cs.settingService.saveSetting(set[0], set[1]))
			if err := cs.StartServe("sub.example.com"); !errors.Is(err, ErrServeRaw) {
				t.Error(err)
			}
			if st := loadServe(); st.Step != "" {
				t.Error("it started:", st.Step)
			}
			if m := mirrorNode(); m.Mirror != mirrorSleep {
				t.Error("the backup woke up:", m.Mirror)
			}
			if h, _, ok := ShareHosts(); ok && h.Moved {
				t.Error("links lead to the backup")
			}
		})
	}
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	cs := readyBackup(t, mirrorSleep) // nothing in the settings: the typed one is all there is
	must(t, cs.StartServe("sub.example.com"))
}

// What the provider shows counts on from the moment it was typed in.
func TestEntryTrafficFromWhatTheProviderShows(t *testing.T) {
	newTestDB(t)
	db := database.GetDB()
	n := model.Node{Name: "entry", Role: "entry", Status: "active"}
	must(t, db.Create(&n).Error)
	const mb = 1 << 20
	at := time.Date(2026, 3, 20, 12, 1, 0, 0, time.Local)
	say := func(boot string, up, down uint64, at time.Time) {
		b, err := json.Marshal(map[string]any{"net": meterReport{Boot: boot, Up: up * mb, Down: down * mb}})
		must(t, err)
		must(t, takeMeter(&n, b, at))
	}
	used := func(at time.Time) int64 {
		var m model.EntryMeter
		must(t, db.First(&m, n.Id).Error)
		b, err := budgetOf(db, n, m, at)
		must(t, err)
		return b.Used / mb
	}
	base := func(count string, v int64, at time.Time) {
		must(t, (&ClusterService{}).SetEntryLimit(n.Id, 1000*mb, 1, count, v*mb))
		must(t, db.Model(&model.EntryMeter{}).Where("node_id = ?", n.Id).Update("base_at", at.Unix()).Error)
	}
	is := func(what string, at time.Time, want int64) {
		if v := used(at); v != want {
			t.Errorf("%s: %d, want %d", what, v, want)
		}
	}
	say("a", 100, 100, at)
	at = at.Add(time.Minute)
	say("a", 110, 120, at) // before it was typed in: the provider has it
	base("both", 500, at)
	is("right after", at, 500)
	at = at.Add(time.Minute)
	say("a", 111, 122, at)
	say("a", 111, 122, at) // twice
	is("in the same ten minutes", at, 503)
	at = at.Add(time.Minute)
	say("b", 2, 5, at)
	is("after a restart", at, 510)
	at = at.Add(3 * time.Hour)
	say("b", 12, 15, at)
	is("after a silence", at, 530)
	base("down", 40, at)
	at = at.Add(time.Minute)
	say("b", 20, 16, at)
	is("only down", at, 41)
	must(t, (&ClusterService{}).SetEntryLimit(n.Id, 2000*mb, 1, "down", -1)) // a new limit, nothing about the use
	is("a new limit", at, 41)
	base("both", 100, at.Add(30*time.Second)) // between two reports
	at = at.Add(time.Minute)
	say("b", 30, 26, at)
	is("half of it before", at, 110)
	at = time.Date(2026, 4, 1, 0, 0, 5, 0, time.Local)
	is("a new month", at, 0)
	say("b", 30, 27, at)
	at = at.Add(20 * time.Second)
	say("b", 30, 30, at)
	if v := used(at); v < 3 || v > 4 {
		t.Error("in the new month:", v)
	}
}
