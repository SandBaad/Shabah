package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"
)

func TestConnectionsAreFollowedToAVerdict(t *testing.T) {
	ip := netip.MustParseAddr("5.116.1.2")
	base := time.Unix(1_800_000_000, 0)
	c := func(f func(*connLook)) connLook {
		x := connLook{id: 1, from: ip, alive: true, received: 600, packets: 4}
		f(&x)
		return x
	}
	for name, tc := range map[string]struct {
		looks [][]connLook
		want  string
	}{
		"frozen":        {[][]connLook{{c(func(x *connLook) {})}, {c(func(x *connLook) { x.packets, x.backoff, x.unacked = 10, 3, 17 })}, {}}, "frozen"},
		"a short one":   {[][]connLook{{c(func(x *connLook) { x.packets = 9 })}, {}}, "arrived"},
		"a long one":    {[][]connLook{{c(func(x *connLook) { x.packets = 90 })}, {c(func(x *connLook) { x.packets, x.backoff, x.unacked = 95, 5, 9 })}, {}}, "arrived"},
		"silent":        {[][]connLook{{c(func(x *connLook) { x.received, x.packets = 0, 0 })}, {c(func(x *connLook) { x.received, x.packets = 0, 0 })}, {}}, "mute"},
		"not finished":  {[][]connLook{{c(func(x *connLook) { x.packets = 3 })}, {}}, ""},
		"a lost packet": {[][]connLook{{c(func(x *connLook) { x.packets, x.backoff, x.unacked = 8, 1, 2 })}, {c(func(x *connLook) { x.packets = 12 })}, {}}, "arrived"},
	} {
		w := &connWatch{warm: true}
		got := ""
		for i, l := range tc.looks {
			w.look(base.Add(time.Duration(i)*sampleEvery), l, func(_ connLook, v verdict) { got += []string{"arrived", "frozen", "mute"}[v] })
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// what was there before the first look has an unknown beginning
	w := &connWatch{}
	n := 0
	for i := range 3 {
		w.look(base.Add(time.Duration(i)*sampleEvery), []connLook{c(func(x *connLook) { x.packets, x.backoff, x.unacked = 10, 4, 3 })}, func(connLook, verdict) { n++ })
	}
	if n != 0 {
		t.Error("an old connection was judged")
	}
}

func TestAFilterIsToldFromBadReception(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    laneStat
		want string
	}{
		{"nobody", laneStat{}, "none"},
		{"all well", laneStat{OK: 40, Long: 30, Frozen: 2, People: 2, Packs: []int{4, 30}}, "open"},
		{"all stop at the same point", laneStat{OK: 2, Frozen: 9, People: 3, Packs: []int{10, 10, 11, 9, 10}}, "frozen"},
		{"short answers still fit through", laneStat{OK: 30, Long: 1, Frozen: 9, People: 3, Packs: []int{10, 10, 11}}, "frozen"},
		{"most get through", laneStat{OK: 30, Long: 25, Frozen: 6, People: 3, Packs: []int{10, 10, 11}}, "open"},
		{"one phone only", laneStat{OK: 1, Frozen: 9, People: 1, Packs: []int{10, 10, 10}}, "doubt"},
		{"each at another moment", laneStat{OK: 9, Long: 5, Frozen: 6, People: 3, Packs: []int{3, 30, 12, 37, 22, 8}}, "doubt"},
		{"nothing arrives", laneStat{Mute: 6, People: 2}, "frozen"},
		{"two are too few", laneStat{Frozen: 2, People: 2, Packs: []int{10, 10}}, "open"},
	} {
		if got := tc.s.judge(); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

func fakeNetworks(t *testing.T) {
	old := lookupTXT
	t.Cleanup(func() { lookupTXT = old })
	lookupTXT = func(_ context.Context, q string) ([]string, error) {
		switch {
		case strings.HasSuffix(q, ".116.5.origin.asn.cymru.com"):
			return []string{"44244 | 5.116.0.0/16 | IR | ripencc |"}, nil
		case strings.HasSuffix(q, ".33.2.origin.asn.cymru.com"):
			return []string{"197207 | 2.33.0.0/16 | IR | ripencc |"}, nil
		case strings.HasSuffix(q, ".55.185.origin.asn.cymru.com"):
			return []string{"64500 | 185.55.0.0/16 | IR | ripencc |"}, nil
		case strings.HasSuffix(q, "origin6.asn.cymru.com"):
			return []string{"44244 | 2a01:5ec0::/32 | IR | ripencc |"}, nil
		case strings.HasSuffix(q, ".origin.asn.cymru.com"):
			return []string{"64501 | 9.9.0.0/16 | US | arin |"}, nil
		}
		return []string{"x | IR | ripencc | 2010-01-01 | TEST-NET Some Hosting, IR"}, nil
	}
}

func reachForTest(t *testing.T) *reachWatcher {
	t.Helper()
	newTestDB(t)
	fakeNetworks(t)
	reachNetMu.Lock()
	reachNets = map[string]netInfo{}
	reachNetMu.Unlock()
	old := reach
	reach = newReach()
	t.Cleanup(func() { reach = old })
	return reach
}

func TestAFrozenNetworkIsFoundAndNamed(t *testing.T) {
	r := reachForTest(t)
	db := database.GetDB()
	now := time.Now()
	for i, n := range []string{"sara", "kaveh"} {
		p := model.Person{Name: n, SubID: n}
		if err := db.Create(&p).Error; err != nil {
			t.Fatal(err)
		}
		db.Create(&model.PersonIP{PersonId: p.Id, IP: fmt.Sprintf("5.116.1.%d", i+2), LastSeen: now.Unix()})
	}
	r.learn(context.Background(), now)
	min0 := now.Add(-2 * time.Minute)
	for i := range 8 {
		r.count(min0, connLook{from: netip.MustParseAddr(fmt.Sprintf("5.116.1.%d", 2+i%2)), packets: 10, acked: 13000, received: 700}, frozen)
	}
	r.count(min0, connLook{from: netip.MustParseAddr("5.116.1.2"), packets: 60}, arrived)
	for range 5 { // a scanner from elsewhere
		r.count(min0, connLook{from: netip.MustParseAddr("9.9.1.1"), packets: 10}, frozen)
	}
	r.round(context.Background(), now)
	v := ReachView("en-US")
	if v.Level != 1 || v.Title != "Irancell freezes connections" || len(v.Nets) != 1 || v.Nets[0].Lanes[0].State != "frozen" || v.Nets[0].Lanes[0].Packets != 10 {
		t.Fatalf("%+v", v)
	}
	if fa := ReachView("fa-IR"); fa.Title != "ایرانسل اتصال‌ها را یخ می‌زند" || !strings.Contains(fa.Text, "۱۰") {
		t.Fatalf("%q %q", fa.Title, fa.Text)
	}
	d := ReachNetwork("44244")
	if len(d.People) != 2 || d.People[0].N != 4 || len(d.Tracks) != 1 {
		t.Fatalf("%+v", d)
	}
	// it is over some time after the last sign, not at once
	r.judge(now.Add(reachWindow - 3*time.Minute))
	if r.level != 1 {
		t.Fatal("over too soon")
	}
	r.judge(now.Add(reachWindow + reachRest + 10*time.Minute))
	if r.level != 0 {
		t.Fatal("never over")
	}
	var e model.ReachEvent
	if db.First(&e); e.Until == 0 || e.Code != "frozen" {
		t.Fatalf("%+v", e)
	}
}

func TestServersTellEachMinuteOnce(t *testing.T) {
	r := reachForTest(t)
	db := database.GetDB()
	db.Create(&model.Node{Id: 7, Name: "tehran-1", Status: "active", PublicIP: "185.55.1.1"})
	inner := newReach()
	now := time.Now()
	inner.delivered(nil, true, true)
	for i := range 6 {
		inner.count(now.Add(-2*time.Minute), connLook{from: netip.MustParseAddr(fmt.Sprintf("2.33.4.%d", 1+i%3)), packets: 6}, frozen)
	}
	inner.close(now)
	rep := inner.report()
	b, _ := json.Marshal(rep)
	if strings.Contains(string(b), "2.33.4.1") || !strings.Contains(string(b), "2.33.4.0") {
		t.Fatalf("whole addresses must stay where they are: %s", b)
	}
	r.fromNode(7, rep)
	r.fromNode(7, rep) // the answer got lost, so it says it again
	r.round(context.Background(), now)
	var m model.ReachMinute
	if db.First(&m); m.Frozen != 6 || m.Node != 7 || m.Net != "197207" {
		t.Fatalf("%+v", m)
	}
	if v := ReachView("en-US"); v.Title != "MCI (Hamrah-e Aval) freezes connections through tehran-1" {
		t.Fatal(v.Title)
	}
	inner.delivered(rep, true, true)
	if inner.report() != nil {
		t.Fatal("told twice")
	}
	for want, n := range map[bool]model.Node{true: {PublicIP: "185.55.1.1"}, false: {PublicIP: "9.9.9.1", Role: "entry"}} {
		r.inside["9.9.9.1"] = "US"
		if r.insideOf(&n) != want {
			t.Fatal("where the server stands")
		}
	}
	if !r.insideOf(&model.Node{Address: "10.0.0.2", Role: "entry"}) || r.insideOf(&model.Node{Address: "10.0.0.2", Role: "exit"}) {
		t.Fatal("a server whose country cannot be told")
	}
}

// A client on an address that was never seen: the panel learns whose it is a
// little after the connection began, and must not have forgotten it by then.
func TestANewAddressIsNotForgotten(t *testing.T) {
	r := reachForTest(t)
	now := time.Now()
	r.count(now.Add(-2*time.Minute), connLook{from: netip.MustParseAddr("5.116.9.9"), packets: 60}, arrived)
	r.round(context.Background(), now)
	if v := ReachView("en-US"); len(v.Nets) != 0 {
		t.Fatal("whose is it?")
	}
	p := model.Person{Name: "sara", SubID: "sara"}
	database.GetDB().Create(&p)
	database.GetDB().Create(&model.PersonIP{PersonId: p.Id, IP: "5.116.9.9", LastSeen: now.Unix()})
	r.round(context.Background(), now.Add(40*time.Second))
	if v := ReachView("en-US"); len(v.Nets) != 1 || v.Nets[0].Lanes[0].Node != 0 || v.Nets[0].Lanes[0].OK != 1 {
		t.Fatalf("%+v", v.Nets)
	}
	// nobody ever claims this one
	r.count(now.Add(-2*time.Minute), connLook{from: netip.MustParseAddr("9.9.9.9"), packets: 60}, arrived)
	r.round(context.Background(), now)
	r.round(context.Background(), now.Add(6*time.Minute))
	if len(r.waiting) != 0 {
		t.Fatal("waits for ever")
	}
}

func TestLongConnectionsKeepCounting(t *testing.T) {
	w, n, now := &connWatch{told: true}, 0, time.Now()
	for i := range 200 { // over thirteen minutes, there before the watching began
		w.look(now.Add(time.Duration(i)*sampleEvery), []connLook{{id: 1, alive: true, received: 9, packets: 100 + 10*i}}, func(_ connLook, v verdict) {
			if v == arrived {
				n++
			}
		})
	}
	if n != 2 {
		t.Fatal(n)
	}
	for i := 200; i < 400; i++ { // idle
		w.look(now.Add(time.Duration(i)*sampleEvery), []connLook{{id: 1, alive: true, received: 9, packets: 2090}}, func(connLook, verdict) { n++ })
	}
	if n > 3 {
		t.Fatal("an idle connection says nothing")
	}
}

func TestOnlyRoutesToInboundsCount(t *testing.T) {
	newTestDB(t)
	db := database.GetDB()
	db.Create(&model.Inbound{Port: 443, Enable: true, Tag: "a"})
	db.Create(&model.Node{Id: 3, Name: "n", Status: "active"})
	for i, port := range []int{443, 2096} {
		db.Create(&model.Relay{EntryNode: 3, ListenPort: 1000 + i, TargetHost: "", TargetPort: port, Mode: "direct", Enable: true})
	}
	if err := (&ClusterService{}).SetHost("198.51.100.7"); err != nil {
		t.Fatal(err)
	}
	l, err := (&RelayService{}).SpecsFor(3)
	if err != nil || len(l) != 2 || l[0].Aux || !l[1].Aux {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestOnlyRealStrangersAlarm(t *testing.T) {
	now := time.Now()
	nets := map[string]model.ReachNet{"1": {Country: "IR"}, "2": {Country: "IR"}, "3": {Country: "US"}}
	v := func(n int, asn, reason string) (l []model.ReachVisit) {
		for range n {
			l = append(l, model.ReachVisit{ASN: asn, Reason: reason, Last: now.Unix(), First: now.Unix(), Count: 1})
		}
		return l
	}
	for name, tc := range map[string]struct {
		l     []model.ReachVisit
		level int
	}{
		"scanners":        {v(500, "3", "name"), 0},
		"junk from Iran":  {v(50, "1", "junk"), 0},
		"one from Iran":   {v(1, "1", "knew"), LevelHint},
		"three from Iran": {v(3, "1", "knew"), LevelAlarm},
		"an old config":   {v(9, "2", "knew"), LevelHint},
		"many abroad":     {v(30, "3", "knew"), LevelHint},
	} {
		got := 0
		if f := judgeDoor(tc.l, nets, map[string]bool{"2": true}, now); len(f) > 0 {
			got = f[0].Level
		}
		if got != tc.level {
			t.Errorf("%s: %d", name, got)
		}
	}
}

func TestDoorKeepsClientsOut(t *testing.T) {
	r := reachForTest(t)
	r.known = map[string][]string{"5.116.1.2": {"sara"}}
	r.note(knock{"5.116.1.2", "knew", ""})
	r.note(knock{"185.55.3.3", "knew", ""})
	r.note(knock{"185.55.3.3", "knew", ""})
	r.note(knock{"9.9.3.3", "name", "example.org"})
	l := ReachDetails("door", "en-US").([]ReachVisitView)
	if len(l) != 2 || l[0].Count != 2 || l[0].Country != "IR" || l[1].Asked != "example.org" {
		t.Fatalf("%+v", l)
	}
}

// The early sign of January 2026 and what followed, as RIPE recorded it: at
// 08:00 every block was there, at 16:00 no IPv6 block was, IPv4 stayed.
func TestTheSignOfJanuary(t *testing.T) {
	gone := map[string]bool{}
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		asked++
		res := q.URL.Query().Get("resource")
		if strings.Contains(q.URL.Path, "announced-prefixes") {
			n := res[len(res)-1:] + res[2:3]
			tl := `"timelines":[{"starttime":"2025-12-25T00:00:00","endtime":"2026-01-08T08:00:00"}]`
			fmt.Fprintf(w, `{"status":"ok","data":{"prefixes":[{"prefix":"5.%s.0.0/16",%s},{"prefix":"2a01:%s::/32",%s},{"prefix":"5.%s.4.0/24","timelines":[{"starttime":"2026-01-07T00:00:00","endtime":"2026-01-08T08:00:00"}]}]}}`, n, tl, n, tl, n)
			return
		}
		peers := strings.TrimSuffix(strings.Repeat(`{"prefix":"x"},`, 320), ",")
		if gone[blockFamily(res)] {
			peers = ""
		}
		fmt.Fprintf(w, `{"status":"ok","data":{"rrcs":[{"peers":[%s]}],"latest_time":%q}}`, peers, time.Now().UTC().Format("2006-01-02T15:04:05"))
	}))
	defer srv.Close()
	w := &routeWatch{base: srv.URL + "/", client: srv.Client()}
	now := time.Now()
	w.step(context.Background(), now)
	b, _ := w.state()
	if len(b[0]) != 8 || len(b[1]) != 8 || len(judgeRoutes(b, now)) != 0 {
		t.Fatalf("%d %d", len(b[0]), len(b[1]))
	}
	before := asked
	w.step(context.Background(), now.Add(routesStep))
	if asked != before+2 {
		t.Fatalf("a quiet round asked %d times", asked-before)
	}
	gone["IPv6"] = true
	now = now.Add(2 * routesStep)
	w.step(context.Background(), now)
	b, _ = w.state()
	f := judgeRoutes(b, now)
	if len(f) != 1 || f[0].Code != "v6Gone" || f[0].Level != LevelAlarm || f[0].Args["n"] != "8" {
		t.Fatalf("one step after they went: %+v", f)
	}
	// weeks later this is how things are
	if f = judgeRoutes(b, now.Add(4*24*time.Hour)); f[0].Level != LevelHint {
		t.Fatalf("%+v", f)
	}
	gone["IPv4"] = true
	now = now.Add(routesStep)
	w.step(context.Background(), now)
	if b, _ = w.state(); len(judgeRoutes(b, now)) != 2 {
		t.Fatal("the cut itself")
	}
	gone = map[string]bool{}
	for range 9 {
		now = now.Add(routesStep)
		w.step(context.Background(), now)
	}
	if b, _ = w.state(); len(judgeRoutes(b, now)) != 0 {
		t.Fatal("they came back")
	}
	// trouble with RIPE is not a sign
	srv.Close()
	w.step(context.Background(), now.Add(routesStep))
	if b, _ = w.state(); len(judgeRoutes(b, now)) != 0 {
		t.Fatal("no answer is no sign")
	}
}

func TestTheWayAbroad(t *testing.T) {
	down := map[string]bool{"b": true} // filtered from the start
	list := []wayAddress{{name: "a", host: "a"}, {name: "b", host: "b"}, {name: "c", host: "c"}, {name: "d", host: "d"}, {name: "home", host: "h", home: true}}
	w := &wayWatch{items: map[string]*wayItem{}, list: list, dial: func(_ context.Context, a wayAddress) error {
		if down[a.name] {
			return context.DeadlineExceeded
		}
		return nil
	}}
	now := time.Now()
	run := func(n int) []Finding {
		for range n {
			now = now.Add(wayStep)
			w.step(context.Background(), now)
		}
		return judgeWay("tehran-1", w.state(), now)
	}
	if f := run(4); len(f) != 0 {
		t.Fatalf("a site that was always filtered is no news: %+v", f)
	}
	down["a"], down["c"], down["d"] = true, true, true
	if f := run(2); len(f) != 0 {
		t.Fatal("two lost minutes are no cut")
	}
	if f := run(1); len(f) != 1 || f[0].Code != "wayCut" || f[0].Args["n"] != "3" {
		t.Fatalf("%+v", f)
	}
	down["home"] = true
	if f := run(3); f[0].Code != "wayOwn" || f[0].Level != LevelHint {
		t.Fatalf("%+v", f)
	}
	down = map[string]bool{"a": true}
	if f := run(1); f[0].Code != "waySome" {
		t.Fatalf("%+v", f)
	}
}

func TestSeveralSensesMakeDanger(t *testing.T) {
	a := func(s string, l int) Finding { return Finding{Sense: s, Level: l} }
	for want, l := range map[int][]Finding{
		0: {a("door", LevelHint), a("conns", LevelHint)},
		1: {a("conns", LevelAlarm), a("conns", LevelAlarm)},
		2: {a("conns", LevelAlarm), a("way", LevelAlarm), a("routes", LevelAlarm)},
	} {
		if got := verdictOf(l); got != want {
			t.Errorf("%d, want %d", got, want)
		}
	}
	for code, w := range reachWords {
		for i := range 2 {
			if w[i][0] == "" || strings.Count(w[0][0]+w[0][1], "{") != strings.Count(w[1][0]+w[1][1], "{") {
				t.Errorf("%s: texts do not match", code)
			}
		}
	}
}

func TestTheCoreTellsMoreButTheLogDoesNot(t *testing.T) {
	newTestDB(t)
	mk := func(log string) *xray.Config {
		return &xray.Config{LogConfig: []byte(log), InboundConfigs: []xray.InboundConfig{{StreamSettings: []byte(`{"security":"reality"}`)}}}
	}
	c := mk(`{"loglevel":"warning","access":"none"}`)
	if hearStrangers(c); !c.Quiet || !strings.Contains(string(c.LogConfig), `"info"`) || !strings.Contains(string(c.LogConfig), `"access":"none"`) {
		t.Fatal(string(c.LogConfig))
	}
	for _, l := range []string{`{"loglevel":"none"}`, `{"loglevel":"debug"}`, `{"loglevel":"warning","error":"./e.log"}`} {
		if c = mk(l); func() bool { hearStrangers(c); return c.Quiet }() || string(c.LogConfig) != l {
			t.Error("must stay as it is: ", l)
		}
	}
	if err := SetReach(false); err != nil {
		t.Fatal(err)
	}
	if c = mk(`{}`); func() bool { hearStrangers(c); return c.Quiet }() {
		t.Error("switched off")
	}
}

func newTestDB(t *testing.T) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
}

// Three servers inside, each telling its own story at the same time.
func TestSeveralServersStayApart(t *testing.T) {
	r := reachForTest(t)
	db := database.GetDB()
	now := time.Now()
	r.started = now.Add(-time.Hour)
	names := []string{"tehran-1", "tehran-2", "shiraz-1"}
	var ns []model.Node
	for i, n := range names {
		x := model.Node{Id: i + 1, Name: n, Status: "active", Role: "entry", PublicIP: fmt.Sprintf("185.55.%d.1", i), LastSeen: now.Unix()}
		db.Create(&x)
		ns = append(ns, x)
	}
	up := func(up bool) (l []WayTarget) {
		for i := range 4 {
			l = append(l, WayTarget{Name: fmt.Sprint(i), Up: up, Worked: now.Unix(), Since: now.Unix()})
		}
		return append(l, WayTarget{Name: "home", Home: true, Up: true, Worked: now.Unix()})
	}
	at := now.Add(-3*time.Minute).Unix() / 60 * 60
	// the same operator at the same minute: frozen on the way to tehran-2 only
	r.fromNode(1, &ReachReport{Way: up(true), Cells: []reachNodeCell{{At: at, Prefix: "5.116.1.0", OK: 20, Long: 20, People: 3}}})
	r.fromNode(2, &ReachReport{Way: up(true), Cells: []reachNodeCell{{At: at, Prefix: "5.116.1.0", Frozen: 9, People: 3, Bad: 3, Packs: []int{10, 10, 11}}, {At: at, Prefix: "2.33.1.0", OK: 7, Long: 7, People: 1}}})
	r.fromNode(3, &ReachReport{Way: up(true), Cells: []reachNodeCell{{At: at, Prefix: "2.33.1.0", OK: 5, Long: 5, People: 2}}})
	r.round(context.Background(), now)
	v := ReachView("en-US")
	if v.Level != 1 || v.Title != "Irancell freezes connections through tehran-2" {
		t.Fatalf("%d %s", v.Level, v.Title)
	}
	got := ""
	for _, n := range v.Nets {
		for _, l := range n.Lanes {
			got += fmt.Sprintf("%s/%s:%s %d,%d; ", n.Name, l.Name, l.State, l.OK, l.Bad)
		}
	}
	if got != "Irancell/tehran-1:open 20,0; Irancell/tehran-2:frozen 0,9; MCI (Hamrah-e Aval)/tehran-2:open 7,0; MCI (Hamrah-e Aval)/shiraz-1:open 5,0; " {
		t.Fatal(got)
	}
	if w := ReachDetails("way", "en-US").([]ReachWayView); len(w) != 3 || w[0].Server != "tehran-1" || w[2].Server != "shiraz-1" {
		t.Fatalf("%+v", w)
	}
	if s := v.Senses[3]; s.Level != LevelOK || !strings.Contains(s.Text, "All 3") {
		t.Fatalf("%+v", s)
	}

	judge := func(edit func(ways map[int]reachWayOf, ns []model.Node)) []Finding {
		ways := map[int]reachWayOf{}
		for i := range names {
			ways[i+1] = reachWayOf{up(true), now}
		}
		l := append([]model.Node{}, ns...)
		edit(ways, l)
		return r.judgeServers(l, ways, now)
	}
	f := judge(func(w map[int]reachWayOf, _ []model.Node) { w[2] = reachWayOf{up(false), now} })
	if len(f) != 1 || f[0].Args["server"] != "tehran-2" || f[0].Args["fine"] != "2" || verdictOf(f) != 1 {
		t.Fatalf("one of three: %+v", f)
	}
	f = judge(func(w map[int]reachWayOf, l []model.Node) {
		w[2] = reachWayOf{up(false), now}
		l[2].LastSeen = now.Add(-10 * time.Minute).Unix()
	})
	if len(f) != 3 || f[0].Code != "wayMany" || f[0].Args["n"] != "2" || f[0].Args["m"] != "3" || verdictOf(f) != 2 {
		t.Fatalf("two of three: %+v", f)
	}
	f = judge(func(_ map[int]reachWayOf, l []model.Node) {
		for i := range l {
			l[i].LastSeen = now.Add(-10 * time.Minute).Unix()
		}
	})
	if len(f) != 4 || f[0].Code != "wayManySilent" || verdictOf(f) != 1 {
		t.Fatalf("all silent: %+v", f)
	}
}

// A server in Iran passes everybody on, also what scans it from a data centre.
func TestScannersAreNoOperator(t *testing.T) {
	r := reachForTest(t)
	db := database.GetDB()
	now := time.Now()
	r.started = now.Add(-time.Hour)
	db.Create(&model.Node{Id: 1, Name: "tehran-1", Status: "active", Role: "entry", PublicIP: "5.116.9.1", LastSeen: now.Unix()})
	at := func(ago int) int64 { return now.Add(-time.Duration(ago)*time.Minute).Unix() / 60 * 60 }
	seen := func() string {
		r.round(context.Background(), now)
		got := ""
		for _, n := range ReachView("en-US").Nets {
			got += n.ID + " "
		}
		return got
	}
	// one client on an operator everybody knows, and a hosting company looking around
	r.fromNode(1, &ReachReport{Cells: []reachNodeCell{
		{At: at(3), Prefix: "5.116.1.0", OK: 1, Long: 1, People: 1},
		{At: at(3), Prefix: "185.55.1.0", OK: 6, Long: 2, People: 2, Frozen: 9, Bad: 3, Packs: []int{9, 9, 9}},
	}})
	if got := seen(); got != "44244 " {
		t.Fatal(got)
	}
	if v := ReachView("en-US"); v.Level != 0 {
		t.Fatalf("a scanner that left halfway raised an alarm: %s", v.Title)
	}
	// somebody on a small provider really uses the way
	r.fromNode(1, &ReachReport{Cells: []reachNodeCell{{At: at(2), Prefix: "185.55.1.0", OK: 12, Long: 9, People: 1}}})
	if got := seen(); !strings.Contains(got, "64500 ") {
		t.Fatal(got)
	}
}

// A network clients were seen on stays, however little they do there.
func TestAKnownNetworkStays(t *testing.T) {
	r := reachForTest(t)
	db := database.GetDB()
	now := time.Now()
	db.Create(&model.Node{Id: 1, Name: "tehran-1", Status: "active", Role: "entry", PublicIP: "5.116.9.1", LastSeen: now.Unix()})
	db.Create(&model.ReachNet{ASN: "64500", Name: "Small", Country: "IR", Usual: true})
	r.fromNode(1, &ReachReport{Cells: []reachNodeCell{{At: now.Add(-3*time.Minute).Unix() / 60 * 60, Prefix: "185.55.1.0", OK: 1, Long: 1, People: 1}}})
	r.round(context.Background(), now)
	if v := ReachView("en-US"); len(v.Nets) != 1 || v.Nets[0].ID != "64500" {
		t.Fatalf("%+v", v.Nets)
	}
}
