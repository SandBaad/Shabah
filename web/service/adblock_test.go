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
	old := adSources
	t.Cleanup(func() { srv.Close(); adSources = old })
	adSources = []adSource{{min: 50, urls: []string{srv.URL + "/main", srv.URL + "/mirror"}}, {urls: []string{srv.URL + "/small"}}}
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
	s, ctx := &AdBlockService{}, context.Background()
	if err := s.fetch(ctx); err == nil || readAdList() != nil {
		t.Fatal("nothing to be had, and no error")
	}
	// the first address is down, the second works, the small list is missing
	serve["/mirror"] = manyAds(100)
	if err := s.fetch(ctx); err != nil {
		t.Fatal(err)
	}
	one := readAdList()
	if one == nil || one.Domains != 100 || adsAsset() != one.File {
		t.Fatalf("%+v", one)
	}
	if _, err := os.Stat(filepath.Join(config.GetBinFolderPath(), one.File)); err != nil {
		t.Fatal("not where the core looks")
	}
	// the same list again: nothing to swap
	one.At = 1
	_ = writeAdList(one)
	if err := s.fetch(ctx); err != nil || readAdList().File != one.File || readAdList().At == 1 {
		t.Fatalf("%v %+v", err, readAdList())
	}
	// an error page or a broken list never replaces a good one
	for _, bad := range []string{"<html>sorry</html>", manyAds(20), manyAds(49)} {
		serve["/main"], serve["/mirror"] = bad, bad
		if err := s.fetch(ctx); err == nil || readAdList().File != one.File {
			t.Fatalf("took %q", bad[:12])
		}
	}
	serve["/main"], serve["/small"] = manyAds(120, "youtube.com", "yekta.example.ir"), "ads.example.ir\n"
	if err := s.fetch(ctx); err != nil {
		t.Fatal(err)
	}
	two := readAdList()
	if two.Domains != 122 || two.Before != one.File || adsAsset() != two.File {
		t.Fatalf("%+v", two)
	}
	// a panel update empties the core's folder: the list comes back
	_ = os.Remove(filepath.Join(config.GetBinFolderPath(), two.File))
	if adsAsset() != two.File {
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
	left, _ := filepath.Glob(filepath.Join(adsDir(), adsPrefix+"*"))
	if len(left) != 2 {
		t.Fatal(left)
	}
	// far fewer than before is suspicious
	serve["/main"], serve["/mirror"] = manyAds(60), manyAds(60)
	if err := s.fetch(ctx); err == nil || !strings.Contains(err.Error(), "the old one stays") {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"type": "field", "user": []string{"a"}, "domain": []string{"ext:" + adsAsset() + ":ads"}, "outboundTag": blockTag})
	if err := xray.CheckRoutingRule(b); err != nil {
		t.Fatal("the core cannot read the file: ", err)
	}
}

func TestWhoGetsAdsBlocked(t *testing.T) {
	newTestDB(t)
	serve := adsForTest(t)
	serve["/main"] = manyAds(100)
	db := database.GetDB()
	s := &AdBlockService{}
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
		r := s.rule()
		if r == nil {
			return "-"
		}
		return strings.Join(r["user"].([]string), " ")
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
	if strings.Index(r, adsRuleTag) < 0 || strings.Index(r, adsRuleTag) > strings.Index(r, "direct") || len(cfg.OutboundConfigs) != 1 {
		t.Fatal(r)
	}
	// a script decides alone
	cfg = &xray.Config{}
	if r := string(clientRules(cfg, json_util.RawMessage(`{"script":"x"}`))); strings.Contains(r, adsRuleTag) || len(cfg.OutboundConfigs) != 0 {
		t.Fatal(r)
	}
	_ = s.Save(false, true)
	if who() != "-" || s.ChooseBySub("sub-omid", false) != ErrAdsOff {
		t.Fatal("still there after switching it off")
	}
	// without the file there is no rule: a rule on a missing file would keep
	// the core from starting
	_ = s.Save(true, true)
	_ = os.RemoveAll(adsDir())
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
