package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"

	"github.com/xtls/xray-core/common/geodata"
	"google.golang.org/protobuf/proto"
)

func writeSites(t *testing.T, path string, codes map[string]int) {
	t.Helper()
	l := &geodata.GeoSiteList{}
	for c, n := range codes {
		e := &geodata.GeoSite{Code: c}
		for range n {
			e.Domain = append(e.Domain, &geodata.Domain{Type: geodata.Domain_Domain, Value: "a.example"})
		}
		l.Entry = append(l.Entry, e)
	}
	b, err := proto.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOnlySoundListsAreTaken(t *testing.T) {
	newTestDB(t)
	dir := t.TempDir()
	now, next := filepath.Join(dir, "now.dat"), filepath.Join(dir, "next.dat")
	f := &coreFile{name: "geosite.dat", must: []string{"CN"}}
	database.GetDB().Where("1 = 1").Delete(&model.RoutingRule{})
	database.GetDB().Create(&model.RoutingRule{Tag: "x", RawJson: `{"type":"field","domain":["geosite:telegram@ads","a.example"],"outboundTag":"direct"}`})
	writeSites(t, now, map[string]int{"CN": 100, "TELEGRAM": 10})
	for _, c := range []struct {
		codes map[string]int
		ok    bool
	}{
		{map[string]int{"CN": 110, "TELEGRAM": 10}, true},
		{map[string]int{"CN": 40, "TELEGRAM": 10}, false},  // most of it is gone
		{map[string]int{"US": 110, "TELEGRAM": 10}, false}, // not this list
		{map[string]int{"CN": 110}, false},                 // a rule would have nothing to go by
	} {
		writeSites(t, next, c.codes)
		if err := f.sound(next, now, false); (err == nil) != c.ok {
			t.Errorf("%v: %v", c.codes, err)
		}
	}
	b, _ := os.ReadFile(now)
	for _, bad := range [][]byte{nil, []byte("<html>not found</html>"), b[:len(b)-3]} {
		if _, err := scanCodes(bad); err == nil {
			t.Errorf("%d bytes were taken for a list", len(bad))
		}
	}
}

func TestRulesNameTheNewestList(t *testing.T) {
	listPins = map[string]string{"geosite.dat": "new.dat", "geoip_IR.dat": "ir.dat"}
	defer func() { listPins = map[string]string{} }()
	got := string(pinRule([]byte(`{"ruleTag":"x","domain":["geosite:cn@!ads","ext:geosite_IR.dat:ir","domain:geosite.example"],"ip":["!ext:geoip_IR.dat:ir","ext-ip:geoip_IR.dat:!ir","geoip:cn","1.1.1.1"]}`)))
	for _, want := range []string{`"ext:new.dat:cn@!ads"`, `"ext:geosite_IR.dat:ir"`, `"domain:geosite.example"`, `"!ext:ir.dat:ir"`, `"ext:ir.dat:!ir"`, `"geoip:cn"`, `"1.1.1.1"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
}

func TestEntryServerIsSlim(t *testing.T) {
	newTestDB(t)
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	db := database.GetDB()
	db.Where("1 = 1").Delete(&model.Inbound{})
	join := func(role string) {
		id, _ := json.Marshal(NodeIdentity{Cluster: "c", Name: "n", Role: role, Addr: "127.0.0.1:1", Pin: "p"})
		if err := writeSecret("identity.json", id); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeSecret("cert.pem", []byte("x")); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	defer func() { os.RemoveAll(nodeDir()); forgetOwn() }()
	if Slim() || NoOwnConfigs() {
		t.Error("a server on its own is slim")
	}
	join("entry")
	if followOwn(nil); Slim() {
		t.Error("an older main panel said nothing, yet the panel is slim")
	}
	if followOwn(&no); !Slim() {
		t.Error("not slim")
	}
	db.Create(&model.Inbound{Tag: "old", Port: 443})
	if Slim() || !NoOwnConfigs() {
		t.Error("a config from before must stay, and no new one be made")
	}
	db.Where("1 = 1").Delete(&model.Inbound{})
	if followOwn(&yes); Slim() || NoOwnConfigs() {
		t.Error("the main panel allowed it")
	}
	followOwn(&no)
	if join("exit"); Slim() {
		t.Error("an exit server needs its configs")
	}
	for path, hides := range map[string]bool{"inbound/add": true, "inbounds": true, "clients": true, "clients/list": true, "routing": true, "xray/": true, "API/inbounds/add": true, "lists/state": true, "nodes": false, "nodes/list": false, "settings": false, "setting/all": false, "": false, "updates": false} {
		if SlimHides(path) != hides {
			t.Errorf("%q: %v", path, !hides)
		}
	}
}
