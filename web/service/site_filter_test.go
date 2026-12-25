package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"
)

func TestAdListsAreReadAndTidied(t *testing.T) {
	got := parseDomains([]byte("# a comment\n! another\n[Adblock]\nAds.Example.com\n0.0.0.0 pop.example.net # why\n||banner.example.org^\n*.wild.example.ir\n@@||not.example.org^\n1.2.3.4\nlocalhost\nbad domain.com\nx..y\n127.0.0.1 localhost\nsite.com/path\n"))
	want := []string{"ads.example.com", "pop.example.net", "banner.example.org", "wild.example.ir"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
	all := map[string]bool{}
	for _, d := range []string{"ads.com", "a.ads.com", "b.a.ads.com", "google.com", "com", "ads.google.com", "instagram.com", "notads.com"} {
		all[d] = true
	}
	if got := tidyDomains(all); !slices.Equal(got, []string{"ads.com", "ads.google.com", "notads.com"}) {
		t.Fatal(got)
	}
}

func adsForTest(t *testing.T) (serve map[string]string) {
	t.Helper()
	bin := t.TempDir()
	t.Setenv("XUI_BIN_FOLDER", bin)
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	serve = map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := serve[r.URL.Path]; ok {
			w.Write([]byte(b))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	old, old2 := AdFilter.sources, AdultFilter.sources
	t.Cleanup(func() { srv.Close(); AdFilter.sources, AdultFilter.sources = old, old2 })
	AdFilter.sources = []adSource{{min: 50, urls: []string{srv.URL + "/main", srv.URL + "/mirror"}}, {urls: []string{srv.URL + "/small"}}}
	AdultFilter.sources = []adSource{{min: 50, urls: []string{srv.URL + "/adult"}}}
	return serve
}

func manyAds(n int, extra ...string) string {
	b := strings.Builder{}
	for i := range n {
		fmt.Fprintf(&b, "ad%d.example.com\n", i)
	}
	return b.String() + strings.Join(extra, "\n")
}

func TestAdListIsSwappedSafely(t *testing.T) {
	newTestDB(t)
	serve := adsForTest(t)
	s, ctx := AdFilter, context.Background()
	if err := s.fetch(ctx); err == nil || AdFilter.readList() != nil {
		t.Fatal("nothing to be had, and no error")
	}
	// the first address is down, the second works, the small list is missing
	serve["/mirror"] = manyAds(100)
	if err := s.fetch(ctx); err != nil {
		t.Fatal(err)
	}
	one := AdFilter.readList()
	if one == nil || one.Domains != 100 || AdFilter.asset() != one.File {
		t.Fatalf("%+v", one)
	}
	if _, err := os.Stat(filepath.Join(config.GetBinFolderPath(), one.File)); err != nil {
		t.Fatal("not where the core looks")
	}
	// the same list again: nothing to swap
	one.At = 1
	_ = AdFilter.writeList(one)
	if err := s.fetch(ctx); err != nil || AdFilter.readList().File != one.File || AdFilter.readList().At == 1 {
		t.Fatalf("%v %+v", err, AdFilter.readList())
	}
	// an error page or a broken list never replaces a good one
	for _, bad := range []string{"<html>sorry</html>", manyAds(20), manyAds(49)} {
		serve["/main"], serve["/mirror"] = bad, bad
		if err := s.fetch(ctx); err == nil || AdFilter.readList().File != one.File {
			t.Fatalf("took %q", bad[:12])
		}
	}
	serve["/main"], serve["/small"] = manyAds(120, "youtube.com", "yekta.example.ir"), "ads.example.ir\n"
	if err := s.fetch(ctx); err != nil {
		t.Fatal(err)
	}
	two := AdFilter.readList()
	if two.Domains != 122 || two.Before != one.File || AdFilter.asset() != two.File {
		t.Fatalf("%+v", two)
	}
	// a panel update empties the core's folder: the list comes back
	_ = os.Remove(filepath.Join(config.GetBinFolderPath(), two.File))
	if AdFilter.asset() != two.File {
		t.Fatal("not restored")
	}
	if _, err := os.Stat(filepath.Join(config.GetBinFolderPath(), two.File)); err != nil {
		t.Fatal(err)
	}
	// the one before stays for a core that still has it, the one before that goes
	serve["/main"] = manyAds(130)
	if err := s.fetch(ctx); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(AdFilter.path(), AdFilter.prefix+"*"))
	if len(left) != 2 {
		t.Fatal(left)
	}
	// far fewer than before is suspicious
	serve["/main"], serve["/mirror"] = manyAds(60), manyAds(60)
	if err := s.fetch(ctx); err == nil || !strings.Contains(err.Error(), "the old one stays") {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"type": "field", "user": []string{"a"}, "domain": []string{"ext:" + AdFilter.asset() + ":ads"}, "outboundTag": blockTag})
	if err := xray.CheckRoutingRule(b); err != nil {
		t.Fatal("the core cannot read the file: ", err)
	}
}

func TestWhoGetsAdsBlocked(t *testing.T) {
	newTestDB(t)
	serve := adsForTest(t)
	serve["/main"] = manyAds(100)
	db := database.GetDB()
	s := AdFilter
	ids := map[string]int{}
	for i, n := range []string{"ali", "omid", "sara"} {
		p := model.Person{Name: n, SubID: "sub-" + n, Ads: []int{0, 1, -1}[i]}
		db.Create(&p)
		ids[n] = p.Id
		for _, c := range []string{"", "-2"} {
			db.Create(&xray.ClientTraffic{Email: n + c, PersonId: p.Id, Enable: true})
		}
	}
	db.Create(&xray.ClientTraffic{Email: "loose", Enable: true})
	who := func() string {
		r := s.rules()
		if r == nil {
			return "-"
		}
		return strings.Join(r[0].(map[string]any)["user"].([]string), " ")
	}
	if who() != "-" {
		t.Fatal("on without being asked")
	}
	if err := s.fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(true, false); err != nil {
		t.Fatal(err)
	}
	if got := who(); got != "omid omid-2" {
		t.Fatal(got)
	}
	if st := s.State(); !st.On || st.All || st.Clients != 1 || st.Of != 3 || st.Domains != 100 {
		t.Fatalf("%+v", st)
	}
	_ = s.Save(true, true)
	if got := who(); got != "ali ali-2 loose omid omid-2" {
		t.Fatal(got)
	}
	if st := s.State(); st.Clients != 2 {
		t.Fatalf("%+v", st)
	}
	// the button on the client's own page
	if err := s.ChooseBySub("sub-ali", false); err != nil {
		t.Fatal(err)
	}
	if err := s.ChooseBySub("sub-ali", true); err != ErrAdsTooSoon {
		t.Fatal(err)
	}
	if err := s.ChooseBySub("sub-nobody", true); err != ErrPersonUnknown {
		t.Fatal(err)
	}
	if err := s.Choose(ids["sara"], true); err != nil {
		t.Fatal(err)
	}
	if got := who(); got != "loose omid omid-2 sara sara-2" {
		t.Fatal(got)
	}
	cfg := &xray.Config{}
	r := string(clientRules(cfg, json_util.RawMessage(`{"rules":[{"outboundTag":"direct"}]}`)))
	if strings.Index(r, "shabah-ads") < 0 || strings.Index(r, "shabah-ads") > strings.Index(r, "direct") || len(cfg.OutboundConfigs) != 1 {
		t.Fatal(r)
	}
	// a script decides alone
	cfg = &xray.Config{}
	if r := string(clientRules(cfg, json_util.RawMessage(`{"script":"x"}`))); strings.Contains(r, "shabah-ads") || len(cfg.OutboundConfigs) != 0 {
		t.Fatal(r)
	}
	_ = s.Save(false, true)
	if who() != "-" || s.ChooseBySub("sub-omid", false) != ErrAdsOff {
		t.Fatal("still there after switching it off")
	}
	// without the file there is no rule: a rule on a missing file would keep
	// the core from starting
	_ = s.Save(true, true)
	_ = os.RemoveAll(AdFilter.path())
	if who() != "-" {
		t.Fatal(who())
	}
}

func TestSniffingForAds(t *testing.T) {
	same := func(a, b string) bool {
		var x, y any
		_ = json.Unmarshal([]byte(a), &x)
		_ = json.Unmarshal([]byte(b), &y)
		i, _ := json.Marshal(x)
		j, _ := json.Marshal(y)
		return string(i) == string(j)
	}
	for in, want := range map[string]string{
		``:                  `{"enabled":true,"routeOnly":true,"destOverride":["http","tls","quic"]}`,
		`{"enabled":false}`: `{"enabled":true,"routeOnly":true,"destOverride":["http","tls","quic"]}`,
		`null`:              `{"enabled":true,"routeOnly":true,"destOverride":["http","tls","quic"]}`,
		`{"enabled":true,"destOverride":["http","tls","quic","fakedns"]}`:                         `{"enabled":true,"destOverride":["http","tls","quic","fakedns"]}`,
		`{"enabled":true,"destOverride":["http","tls"]}`:                                          `{"enabled":true,"destOverride":["http","tls","quic"]}`,
		`{"enabled":true,"metadataOnly":true,"destOverride":["fakedns"],"domainsExcluded":["a"]}`: `{"enabled":true,"routeOnly":true,"destOverride":["fakedns","http","tls","quic"],"domainsExcluded":["a"]}`,
		`not json`: `not json`,
	} {
		if got := withSniffing(in); !same(got, want) || withSniffing(got) != got {
			t.Errorf("%s -> %s", in, got)
		}
	}
}

func TestAdultFilter(t *testing.T) {
	newTestDB(t)
	serve := adsForTest(t)
	serve["/adult"] = manyAds(80, "adult.example")
	db := database.GetDB()
	db.Create(&model.Person{Name: "kid", SubID: "sub-kid"})
	db.Create(&model.Person{Name: "mum", SubID: "sub-mum"})
	for i, n := range []string{"kid", "mum"} {
		db.Create(&xray.ClientTraffic{Email: n, PersonId: i + 1, Enable: true})
	}
	if err := AdultFilter.fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := AdultFilter.Save(true, false); err != nil {
		t.Fatal(err)
	}
	// a form that says what is so already is no choice
	if AdultFilter.Set(2, false) != nil || AdultFilter.Set(1, true) != nil || AdFilter.Set(1, true) != nil {
		t.Fatal("not saved")
	}
	var l []model.Person
	db.Order("id").Find(&l)
	if l[0].Adult != 1 || l[1].Adult != 0 || l[0].Ads != 0 {
		t.Fatalf("%+v", l)
	}
	r := filterRules()
	if len(r) != 1+len(safeSearch) || !isFilterRule(r[0].(map[string]any)["ruleTag"]) || isFilterRule("mine") {
		t.Fatalf("%v", r)
	}
	tags := map[string]bool{}
	for _, o := range filterOutbounds() {
		tags[o.Tag] = true
		if err := xray.CheckOutboundForCore(&o); err != nil {
			t.Fatal(o.Tag, err)
		}
	}
	for _, x := range r {
		m := x.(map[string]any)
		if strings.Join(m["user"].([]string), "") != "kid" || !tags[m["outboundTag"].(string)] {
			t.Fatalf("%v", m)
		}
		b, _ := json.Marshal(m)
		if err := xray.CheckRoutingRule(b); err != nil {
			t.Fatal(string(b), err)
		}
	}
	if AdFilter.On() || AdFilter.rules() != nil {
		t.Fatal("one filter switched the other on")
	}
}

func TestCountriesAreClosedForReal(t *testing.T) {
	newTestDB(t)
	db := database.GetDB()
	db.Where("1 = 1").Delete(&model.Outbound{})
	db.Create(&model.Outbound{Tag: "direct", Protocol: "freedom", Settings: `{"domainStrategy":"UseIP","finalRules":[{"action":"allow"}]}`})
	db.Create(&model.Outbound{Tag: "nowhere", Protocol: "blackhole", Settings: `{}`})
	for rule, want := range map[string]bool{
		`{"type":"field","ip":["ext:geoip_IR.dat:ir"],"outboundTag":"nowhere"}`:                                true,
		`{"type":"field","ip":["1.1.1.1","geoip:ir"],"domain":[],"user":[],"port":"","outboundTag":"nowhere"}`: true,
		`{"type":"field","ip":["geoip:ir"],"outboundTag":"direct"}`:                                            false,
		`{"type":"field","ip":["geoip:ir"],"user":["ali"],"outboundTag":"nowhere"}`:                            false,
		`{"type":"field","ip":["geoip:cn"],"outboundTag":"nowhere"}`:                                           true,
		`{"type":"field","ip":["geoip:us"],"outboundTag":"nowhere"}`:                                           false,
	} {
		db.Where("1 = 1").Delete(&model.RoutingRule{})
		db.Create(&model.RoutingRule{Tag: "x", RawJson: rule})
		outs := []xray.OutboundConfig{{Protocol: "freedom", Tag: "direct", Settings: json_util.RawMessage(`{"finalRules":[{"action":"allow"}]}`)}, {Protocol: "blackhole", Tag: "nowhere"}}
		closeCountries(outs)
		got := strings.HasPrefix(string(outs[0].Settings), `{"finalRules":[{"action":"block","ip":["`)
		if got != want || (len(closedIPs(adminRules())) > 0) != want || sniffingWanted() != want || len(outs[1].Settings) != 0 {
			t.Errorf("%s -> %s", rule, outs[0].Settings)
		}
		if want && !strings.Contains(string(outs[0].Settings), `{"action":"allow"}`) {
			t.Error("the admin's own final rules are gone")
		}
	}
	db.Where("1 = 1").Delete(&model.RoutingRule{})
	db.Create(&model.RoutingRule{Tag: torrentRuleTag, RawJson: `{"type":"field","protocol":["bittorrent"],"outboundTag":"nowhere"}`})
	if !sniffingWanted() || len(closedIPs(adminRules())) > 0 {
		t.Error("torrents are only seen by looking")
	}
}
