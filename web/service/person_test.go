package service

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"
)

func addTestInbound(t *testing.T, remark string, port int, proto model.Protocol, settings, stream string) int {
	t.Helper()
	in, _, err := (&InboundService{}).AddInbound(&model.Inbound{UserId: 1, Remark: remark, Port: port, Tag: remark, Protocol: proto, Enable: false, Settings: settings, StreamSettings: stream})
	if err != nil {
		t.Fatalf("%s: %v", remark, err)
	}
	return in.Id
}

func peopleForTest(t *testing.T) (*PersonService, map[string]int) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	const tcp = `{"network":"tcp","security":"none","tcpSettings":{"header":{"type":"none"}}}`
	ids := map[string]int{
		"plain":  addTestInbound(t, "plain", 1001, model.VLESS, `{"clients":[],"decryption":"none"}`, tcp),
		"trojan": addTestInbound(t, "tro jan", 1002, model.Trojan, `{"clients":[]}`, tcp),
		"ss":     addTestInbound(t, "ss", 1003, model.Shadowsocks, `{"method":"2022-blake3-aes-128-gcm","password":"AAAAAAAAAAAAAAAAAAAAAA==","network":"tcp","clients":[]}`, tcp),
		"wg":     addTestInbound(t, "wg", 1004, model.Wireguard, `{"secretKey":"yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=","clients":[]}`, ""),
	}
	return &PersonService{}, ids
}

func all(ids map[string]int) []int {
	out := []int{}
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

func only(t *testing.T, s *PersonService) PersonView {
	t.Helper()
	l, err := s.List()
	if err != nil || len(l) != 1 {
		t.Fatalf("list: %d people, %v", len(l), err)
	}
	return l[0]
}

func clientsOf(t *testing.T, id int) []map[string]any {
	t.Helper()
	in, err := (&InboundService{}).GetInbound(id)
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]any{}
	if err := json.Unmarshal([]byte(in.Settings), &set); err != nil {
		t.Fatal(err)
	}
	if set["clients"] == nil {
		t.Fatal("clients must be a list, never null")
	}
	return rawClients(set)
}

func TestPersonGetsTheChosenConfigs(t *testing.T) {
	s, ids := peopleForTest(t)
	_, made, err := s.Save(PersonInput{Name: "sara", Enable: true, Total: 100, ExpiryTime: -86400000, Inbounds: all(ids)})
	if err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	if len(p.Configs) != 4 || !p.Shared || !p.Active {
		t.Fatalf("%+v", p)
	}
	emails := map[string]bool{}
	for _, c := range p.Configs {
		emails[c.Email] = true
	}
	if len(emails) != 4 || !emails["sara"] {
		t.Fatalf("each config needs its own email: %v", emails)
	}
	if c := clientsOf(t, ids["ss"])[0]; len(str(c, "password")) != 24 {
		t.Fatalf("a 128 bit key expected: %v", c)
	}
	if c := clientsOf(t, ids["wg"])[0]; str(c, "publicKey") == "" || str(c, "privateKey") == "" {
		t.Fatalf("no keys: %v", c)
	}
	var tr xray.ClientTraffic
	database.GetDB().Where("email = ?", "sara").First(&tr)
	if tr.PersonId != made[0] {
		t.Fatal("traffic is not tied to the person")
	}

	// fewer configs, a new name: credentials of the others stay
	before := str(clientsOf(t, ids["plain"])[0], "id")
	in := PersonInput{Id: p.Id, Name: "sara2", Enable: true, Total: 200, SubID: p.SubID, UUID: p.UUID, Password: p.Password, Inbounds: []int{ids["plain"], ids["trojan"]}}
	if _, _, err := s.Save(in); err != nil {
		t.Fatal(err)
	}
	p = only(t, s)
	if len(p.Configs) != 2 || len(clientsOf(t, ids["wg"])) != 0 || str(clientsOf(t, ids["plain"])[0], "id") != before {
		t.Fatalf("%+v", p)
	}
	for _, c := range p.Configs {
		if !strings.HasPrefix(c.Email, "sara2") || c.Total != 200 {
			t.Fatalf("not updated: %+v", c)
		}
	}

	// new keys change every config's secret
	secret := str(clientsOf(t, ids["trojan"])[0], "password")
	if _, err := s.NewKeys(p.Id); err != nil {
		t.Fatal(err)
	}
	if str(clientsOf(t, ids["plain"])[0], "id") == before || str(clientsOf(t, ids["trojan"])[0], "password") == secret {
		t.Fatal("keys did not change")
	}

	if _, err := s.Delete(p.Id); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.List(); len(l) != 0 || len(clientsOf(t, ids["plain"])) != 0 {
		t.Fatal("not deleted")
	}
}

func TestPersonInputIsChecked(t *testing.T) {
	s, ids := peopleForTest(t)
	ok := PersonInput{Name: "ali", Enable: true, Inbounds: []int{ids["plain"]}}
	if _, _, err := s.Save(ok); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	for name, bad := range map[string]PersonInput{
		"same name":  {Name: "ALI"},
		"space":      {Name: "a b"},
		"slash":      {Name: "a/b"},
		"empty":      {},
		"uuid":       {Name: "b", UUID: "123"},
		"password":   {Name: "b", Password: "a b c d e"},
		"taken sub":  {Name: "b", SubID: p.SubID},
		"broken sub": {Name: "b", SubID: "../x"},
	} {
		if _, _, err := s.Save(bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, ids, err := s.Save(PersonInput{Name: "team", Count: 3, Enable: true, Inbounds: []int{ids["plain"]}}); err != nil || len(ids) != 3 {
		t.Fatalf("bulk: %v %v", ids, err)
	}
	if l, _ := s.List(); len(l) != 4 {
		t.Fatalf("%d people", len(l))
	}
}

// All configs of one person draw on one quota, and one clock.
func TestPersonSharesLimits(t *testing.T) {
	s, ids := peopleForTest(t)
	if _, _, err := s.Save(PersonInput{Name: "reza", Enable: true, Total: 100, ExpiryTime: -86400000, Inbounds: []int{ids["plain"], ids["trojan"]}}); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	a, b := p.Configs[0].Email, p.Configs[1].Email
	in := InboundService{}
	if err, _ := in.AddTraffic(nil, []*xray.ClientTraffic{{Email: a, Up: 10, Down: 50}}); err != nil {
		t.Fatal(err)
	}
	p = only(t, s)
	if !p.Active || p.ExpiryTime <= time.Now().UnixMilli() {
		t.Fatalf("the term did not start: %+v", p)
	}
	for _, c := range p.Configs {
		if c.Expiry != p.ExpiryTime {
			t.Fatalf("one clock for all expected: %+v", p.Configs)
		}
	}
	if err, _ := in.AddTraffic(nil, []*xray.ClientTraffic{{Email: b, Down: 45}}); err != nil {
		t.Fatal(err)
	}
	p = only(t, s)
	if p.Active || p.Configs[0].Active || p.Configs[1].Active {
		t.Fatalf("105 of 100 used and still on: %+v", p)
	}
	d, err := s.Details(p.Id)
	if err != nil || len(d.Days) != 1 || d.Days[0].Up != 10 || d.Days[0].Down != 95 {
		t.Fatalf("day: %+v %v", d, err)
	}
	if _, err := s.ResetTraffic(p.Id); err != nil {
		t.Fatal(err)
	}
	if p = only(t, s); !p.Active || p.Up+p.Down != 0 {
		t.Fatalf("after reset: %+v", p)
	}
}

// Clients from before keep what they had, separate limits included.
func TestOldClientsBecomePeople(t *testing.T) {
	s, _ := peopleForTest(t)
	const tcp = `{"network":"tcp","security":"none","tcpSettings":{"header":{"type":"none"}}}`
	id := addTestInbound(t, "old", 2001, model.VLESS, `{"decryption":"none","clients":[
		{"id":"11111111-1111-4111-8111-111111111111","email":"mina-a","subId":"mina-sub","enable":true,"totalGB":50},
		{"id":"22222222-2222-4222-8222-222222222222","email":"solo","enable":true,"totalGB":7}]}`, tcp)
	addTestInbound(t, "old2", 2002, model.VLESS, `{"decryption":"none","clients":[
		{"id":"11111111-1111-4111-8111-111111111111","email":"mina","subId":"mina-sub","enable":true,"totalGB":50}]}`, tcp)
	l, err := s.List()
	if err != nil || len(l) != 2 {
		t.Fatalf("%d %v", len(l), err)
	}
	for _, p := range l {
		switch p.Name {
		case "mina":
			if p.Shared || len(p.Configs) != 2 {
				t.Fatalf("limits must stay separate: %+v", p)
			}
		case "solo":
			if !p.Shared || p.Total != 7 || p.SubID == "" {
				t.Fatalf("%+v", p)
			}
		default:
			t.Fatalf("unexpected %q", p.Name)
		}
	}
	if err, _ := (&InboundService{}).AddTraffic(nil, []*xray.ClientTraffic{{Email: "mina-a", Down: 50}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range clientsOf(t, id) {
		if str(c, "subId") == "" {
			t.Fatal("no subscription id given")
		}
	}
	l, _ = s.List()
	for _, p := range l {
		if p.Name == "mina" && !p.Active {
			t.Fatal("one config ran out, not both")
		}
	}
}

func TestDevices(t *testing.T) {
	s, ids := peopleForTest(t)
	if _, _, err := s.Save(PersonInput{Name: "neda", Enable: true, DeviceLimit: 1, Inbounds: []int{ids["plain"]}}); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	phone := DeviceRequest{HWID: "abcdef123456", OS: "iOS", OSVersion: "18.5", Model: "iPhone16,1", UserAgent: "Happ/3.13.0", IP: "203.0.113.5"}
	if v := s.CheckDevice(p.SubID, phone); !v.Allowed {
		t.Fatalf("%+v", v)
	}
	if v := s.CheckDevice(p.SubID, phone); !v.Allowed {
		t.Fatal("a known device must keep its place")
	}
	if v := s.CheckDevice(p.SubID, DeviceRequest{HWID: "other-device", UserAgent: "Happ/3.13.0"}); v.Allowed || !v.Full {
		t.Fatalf("second of one: %+v", v)
	}
	if v := s.CheckDevice(p.SubID, DeviceRequest{UserAgent: "curl/8"}); v.Allowed || !v.NeedsDevice {
		t.Fatalf("no id with a limit: %+v", v)
	}
	d, err := s.Details(p.Id)
	if err != nil || len(d.Devices) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	if x := d.Devices[0]; x.Model != "iPhone 15 Pro" || x.App != "Happ 3.13.0" || x.Fetches != 2 || !x.Exact || strings.Contains(x.Key, "abcdef") {
		t.Fatalf("%+v", x)
	}
	key := str(clientsOf(t, ids["plain"])[0], "id")
	if _, err := s.BlockDevice(p.Id, d.Devices[0].Id, true); err != nil {
		t.Fatal(err)
	}
	if v := s.CheckDevice(p.SubID, phone); v.Allowed || !v.Blocked {
		t.Fatalf("blocked device: %+v", v)
	}
	if str(clientsOf(t, ids["plain"])[0], "id") == key {
		t.Fatal("the blocked device could still use its old key")
	}
	if v := s.CheckDevice(p.SubID, DeviceRequest{HWID: "other-device", UserAgent: "v2raytun/ios"}); !v.Allowed {
		t.Fatalf("a blocked device must not hold a slot: %+v", v)
	}
}

func TestUserAgents(t *testing.T) {
	// app, system, its version, model
	for ua, want := range map[string][4]string{
		"HiddifyNext/5.9.15 (android) like ClashMeta v2ray sing-box": {"Hiddify 5.9.15", "Android", "", ""},
		"HiddifyNext/5.9.15 (ios) like ClashMeta v2ray sing-box":     {"Hiddify 5.9.15", "iOS", "", ""},
		"HiddifyNext/5.9.15 (macos) like ClashMeta v2ray sing-box":   {"Hiddify 5.9.15", "macOS", "", ""},
		"HiddifyNext/5.9.15 (windows) like ClashMeta v2ray sing-box": {"Hiddify 5.9.15", "Windows", "", ""},
		"HiddifyNext/5.9.15 (linux) like ClashMeta v2ray sing-box":   {"Hiddify 5.9.15", "Linux", "", ""},
		"Happ/4.4.8/Windows/2609281147602":                           {"Happ 4.4.8", "Windows", "", ""},
		"Happ/4.6.0/Android/17903218884031681667":                    {"Happ 4.6.0", "Android", "", ""},
		"Happ/4.6.0/ios/2609281147602":                               {"Happ 4.6.0", "iOS", "", ""},
		"Happ/3.13.0":                                                {"Happ 3.13.0", "", "", ""},
		"Happ/1.16.0 (iOS 18.3; iPhone 14 Pro)":                      {"Happ 1.16.0", "iOS", "18.3", "iPhone 14 Pro"},
		"INCY/3.7.0/android Dalvik/2.1.0":                            {"INCY 3.7.0", "Android", "", ""},
		"v2raytun/ios":                                               {"v2RayTun", "iOS", "", ""},
		"v2raytun/android":                                           {"v2RayTun", "Android", "", ""},
		"v2raytun/windows":                                           {"v2RayTun", "Windows", "", ""},
		"v2rayNG/1.10.5":                                             {"v2rayNG 1.10.5", "Android", "", ""},
		"v2rayN/7.15.2":                                              {"v2rayN 7.15.2", "Windows", "", ""},
		"v2rayN/9.99":                                                {"PassWall", "OpenWrt", "", ""}, // what PassWall on a router says
		"passwall2/26.12.1":                                          {"PassWall2 26.12.1", "OpenWrt", "", ""},
		"V2Box 10.2.1 iOS":                                           {"V2Box 10.2.1", "iOS", "", ""},
		"V2Box/10.2.1 CFNetwork/1568 Darwin/27.2.0":                  {"V2Box 10.2.1", "iOS", "27", ""},
		"Streisand/1.7.1 CFNetwork/3860 Darwin/25.1.0":               {"Streisand 1.7.1", "iOS", "26", ""},
		"Shadowrocket/2615 CFNetwork/1568 Darwin/24.0.0":             {"Shadowrocket 2615", "iOS", "18", ""},
		"Shadowrocket/2615 CFNetwork/1568 Darwin/24.0.0 iPhone17,1":  {"Shadowrocket 2615", "iOS", "18", "iPhone17,1"},
		"Quantumult%20X/1.4.1 (iPhone14,2; iOS 17.5)":                {"Quantumult X 1.4.1", "iOS", "17.5", "iPhone14,2"},
		"Surge iOS/3000":                                             {"Surge 3000", "iOS", "", ""},
		"Surge Mac/2500":                                             {"Surge 2500", "macOS", "", ""},
		"Stash/3.1.0 Clash/1.11.0":                                   {"Stash 3.1.0", "iOS", "", ""},
		"SFA/1.12.0 (Build 540; sing-box 1.12.0; language en_US)":    {"sing-box 1.12.0", "Android", "", ""},
		"SFI/1.12.0 (Build 540; sing-box 1.12.0; language en_US)":    {"sing-box 1.12.0", "iOS", "", ""},
		"SFM/1.12.0 (Build 540; sing-box 1.12.0; language en_US)":    {"sing-box 1.12.0", "macOS", "", ""},
		"NekoBox/Android/1.3.9 (Prefer ClashMeta Format)":            {"NekoBox 1.3.9", "Android", "", ""},
		"ClashMetaForAndroid/2.11.5.Meta":                            {"Clash Meta 2.11.5.Meta", "Android", "", ""},
		"FlClash/v0.8.80 clash-verge Platform/android":               {"FlClash 0.8.80", "Android", "", ""},
		"FlClashX/v0.2.0 Platform/windows":                           {"FlClashX 0.2.0", "Windows", "", ""},
		"clash-verge/v2.2.3":                                         {"Clash Verge 2.2.3", "", "", ""},
		"mihomo.party/v1.7.5 (clash.meta)":                           {"Mihomo Party 1.7.5", "", "", ""},
		"ClashforWindows/0.20.39":                                    {"Clash for Windows 0.20.39", "Windows", "", ""},
		"Karing/1.2.3 (Android 15; Xiaomi 2201117TY)":                {"Karing 1.2.3", "Android", "15", "Xiaomi 2201117TY"},
		"Throne/1.0.8 (Windows; x64)":                                {"Throne 1.0.8", "Windows", "", ""},
		"okhttp/4.12.0":                                              {"okhttp 4.12.0", "", "", ""},
		"curl/8.5.0":                                                 {"curl 8.5.0", "", "", ""},
		"SomethingNew":                                               {"SomethingNew", "", "", ""},
		"Mozilla/5.0 (Linux; Android 14; SM-S918B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Mobile Safari": {"Chrome 126", "Android", "14", "SM-S918B"},
		"Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Mobile Safari":        {"Chrome 126", "Android", "10", ""},
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605 Version/18.5 Mobile Safari/604":       {"Safari 18", "iOS", "18.5", ""},
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/126.0 Safari/537.36 Edg/126.0":           {"Edge 126", "Windows", "", ""},
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605 Version/18.5 Safari/605":                     {"Safari 18", "macOS", "", ""},
		"": {"", "", "", ""},
	} {
		s := parseUserAgent(ua)
		if got := [4]string{s.app, s.os, s.osVersion, s.model}; got != want {
			t.Errorf("%q:\n got %q\nwant %q", ua, got, want)
		}
	}
}

// What the headers say, as apps send them, and what is made of it.
func TestDeviceHeaders(t *testing.T) {
	for _, c := range []struct {
		r    DeviceRequest
		want [4]string // model, system, its version, app
	}{
		{DeviceRequest{UserAgent: "Happ/4.4.8/Windows/2609281147602", OS: "Windows", OSVersion: "11_10.0.26200", Model: "DESKTOP-7K2_x86_64"}, [4]string{"DESKTOP-7K2", "Windows", "11", "Happ 4.4.8"}},
		{DeviceRequest{UserAgent: "Happ/4.6.0/Android/17903218884031681667", OS: "Android", OSVersion: "14", Model: "ELP-NX1"}, [4]string{"ELP-NX1", "Android", "14", "Happ 4.6.0"}},
		{DeviceRequest{UserAgent: "INCY/3.7.0/android Dalvik/2.1.0", OS: "Android", OSVersion: "14", Model: "Xiaomi 23021RAA2Y", Client: "INCY", AppVersion: "3.7.0"}, [4]string{"Xiaomi 23021RAA2Y", "Android", "14", "INCY 3.7.0"}},
		{DeviceRequest{UserAgent: "Happ/4.6.0", OS: "android", OSVersion: "15", Model: "23021RAA2Y"}, [4]string{"Xiaomi 23021RAA2Y", "Android", "15", "Happ 4.6.0"}},
		{DeviceRequest{UserAgent: "Happ/4.6.0", OS: "Android", OSVersion: "15", Model: "SM-S918B"}, [4]string{"Samsung SM-S918B", "Android", "15", "Happ 4.6.0"}},
		{DeviceRequest{UserAgent: "v2raytun/android", OS: "Android", OSVersion: "15", Model: "samsung samsung SM-S918B", AppVersion: "5.27.84"}, [4]string{"Samsung SM-S918B", "Android", "15", "v2RayTun 5.27.84"}},
		{DeviceRequest{UserAgent: "Happ/3.13.0", OS: "iOS", OSVersion: "18.3", Model: "Iphone 14 Pro Max"}, [4]string{"iPhone 14 Pro Max", "iOS", "18.3", "Happ 3.13.0"}},
		{DeviceRequest{UserAgent: "Happ/3.13.0", OS: "iOS", OSVersion: "27.2.1", Model: "iPhone19,3"}, [4]string{"iPhone 18 Pro Max", "iOS", "27.2.1", "Happ 3.13.0"}},
		{DeviceRequest{UserAgent: "Happ/3.13.0", OS: "iOS 27.2", Model: "iPhone25,1"}, [4]string{"iPhone", "iOS", "27.2", "Happ 3.13.0"}},
		{DeviceRequest{UserAgent: "passwall2/26.12.1", OS: "OpenWrt", OSVersion: "25.12.6", Model: "GL.iNet GL-MT3000"}, [4]string{"GL.iNet GL-MT3000", "OpenWrt", "25.12.6", "PassWall2 26.12.1"}},
		{DeviceRequest{UserAgent: "okhttp/4.12.0", Client: "NewApp", AppVersion: "2.0", OS: "Android", Model: "Redmi%20Note%2012"}, [4]string{"Redmi Note 12", "Android", "", "NewApp 2.0"}},
		{DeviceRequest{UserAgent: "FlClashX/v0.2.0 Platform/macos", OS: "macos", OSVersion: "null", Model: "unknown"}, [4]string{"", "macOS", "", "FlClashX 0.2.0"}},
		{DeviceRequest{UserAgent: "Throne/1.0.8", OS: "KDE neon", OSVersion: "24.04", Model: "ThinkPad"}, [4]string{"ThinkPad", "KDE neon", "24.04", "Throne 1.0.8"}},
	} {
		d := describeDevice(c.r)
		if got := [4]string{d.Model, d.OS, d.OSVersion, d.App}; got != c.want {
			t.Errorf("%+v:\n got %q\nwant %q", c.r, got, c.want)
		}
	}
}

// A device known under a poorer name stays one entry, also when the app was
// updated in the meantime.
func TestDeviceGetsItsName(t *testing.T) {
	s, ids := peopleForTest(t)
	if _, _, err := s.Save(PersonInput{Name: "neda", Enable: true, Inbounds: []int{ids["plain"]}}); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	db := database.GetDB()
	for _, d := range []model.PersonDevice{
		{Key: digest("app", "HiddifyNext", "", ""), App: "HiddifyNext 5.9.15", UserAgent: "HiddifyNext/5.9.15 (android) like ClashMeta v2ray sing-box"},
		{Key: digest("app", "Streisand", "Apple", ""), OS: "Apple", App: "Streisand 1.7.1", UserAgent: "Streisand/1.7.1 CFNetwork/3860 Darwin/25.1.0"},
	} {
		d.PersonId = p.Id
		if err := db.Create(&d).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, ua := range []string{"HiddifyNext/6.0.0 (android) like ClashMeta v2ray sing-box", "HiddifyNext/6.0.1 (android) like ClashMeta v2ray sing-box", "Streisand/1.8.0 CFNetwork/3860 Darwin/25.1.0"} {
		s.CheckDevice(p.SubID, DeviceRequest{UserAgent: ua})
	}
	var l []model.PersonDevice
	if db.Where("person_id = ?", p.Id).Order("id").Find(&l); len(l) != 2 || l[0].OS != "Android" || l[0].App != "Hiddify 6.0.1" || l[1].OS != "iOS" || l[1].App != "Streisand 1.8.0" {
		t.Fatalf("%+v", l)
	}
}

func TestAddresses(t *testing.T) {
	s, ids := peopleForTest(t)
	if _, _, err := s.Save(PersonInput{Name: "omid", Enable: true, Inbounds: []int{ids["plain"]}}); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	asked := ""
	old := lookupTXT
	defer func() { lookupTXT = old }()
	lookupTXT = func(_ context.Context, name string) ([]string, error) {
		asked += name + " "
		if strings.HasPrefix(name, "AS") {
			return []string{"44244 | IR | ripencc | 2008-01-01 | IRANCELL-AS Iran Cell, IR"}, nil
		}
		return []string{"44244 | 5.112.0.0/12 | IR | ripencc | 2012-01-01"}, nil
	}
	seenIPs, seenLast = map[string]int64{}, map[int]int64{}
	now := time.Now()
	trackOnline([]xray.OnlineUserInfo{{Email: "omid", IPs: map[string]int64{"5.113.7.77": now.Unix()}}}, now)
	d, err := s.Details(p.Id)
	if err != nil || len(d.IPs) != 1 || d.IPs[0].Net != "Irancell" || d.IPs[0].Country != "IR" {
		t.Fatalf("%+v %v", d, err)
	}
	if strings.Contains(asked, "77") {
		t.Fatalf("the whole address was sent out: %s", asked)
	}
	if only(t, s).LastOnline != now.Unix() {
		t.Fatal("last online not kept")
	}
	if restart, err := s.BlockIP(p.Id, d.IPs[0].Id, true); err != nil || !restart {
		t.Fatal(err)
	}
	cfg := &xray.Config{}
	r := string(clientRules(cfg, json_util.RawMessage(`{"rules":[{"outboundTag":"direct"}]}`)))
	if !strings.Contains(r, "5.113.7.77") || strings.Index(r, blockTag) > strings.Index(r, "direct") || len(cfg.OutboundConfigs) != 1 {
		t.Fatalf("rule missing or behind others: %s", r)
	}
	if err := xray.CheckRoutingRule([]byte(`{"type":"field","user":["omid"],"source":["5.113.7.77"],"outboundTag":"` + blockTag + `"}`)); err != nil {
		t.Fatal(err)
	}
}

// Blocking a device with "cut off now" and letting it in again must leave the
// configs on it working, as if nothing had happened.
func TestUnblockedDeviceWorksAgain(t *testing.T) {
	s, ids := peopleForTest(t)
	db := database.GetDB()
	if _, _, err := s.Save(PersonInput{Name: "neda", Enable: true, Inbounds: all(ids)}); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	keys := func() string {
		out := ""
		for _, n := range []string{"plain", "trojan", "ss", "wg"} {
			c := clientsOf(t, ids[n])[0]
			out += str(c, "id") + "|" + str(c, "password") + "|" + str(c, "privateKey") + "|" + str(c, "publicKey") + "\n"
		}
		var row model.Person
		db.First(&row, p.Id)
		return out + row.UUID + row.Password
	}
	phone, laptop := DeviceRequest{HWID: "phone-1234", Model: "iPhone16,1"}, DeviceRequest{HWID: "laptop-1234", Model: "PC"}
	s.CheckDevice(p.SubID, phone)
	s.CheckDevice(p.SubID, laptop)
	db.Model(&model.PersonDevice{}).Where("1 = 1").Update("last_seen", time.Now().Unix()-3600)
	d, _ := s.Details(p.Id)
	id := map[string]int{}
	for _, x := range d.Devices {
		id[x.Model] = x.Id
	}
	first := keys()
	block := func(newKeys bool) {
		t.Helper()
		if _, err := s.BlockDevice(p.Id, id["iPhone 15 Pro"], newKeys); err != nil {
			t.Fatal(err)
		}
	}
	unblock := func(want Unblocked) {
		t.Helper()
		if _, got, err := s.UnblockDevice(p.Id, id["iPhone 15 Pro"]); err != nil || got != want {
			t.Fatal(got, err)
		}
	}

	block(true)
	for i, k := range strings.Split(keys(), "\n") {
		if k == strings.Split(first, "\n")[i] {
			t.Fatal("a key stayed the same:", k)
		}
	}
	unblock(UnblockedBack)
	if keys() != first {
		t.Fatalf("the keys did not come back:\n%s\n%s", first, keys())
	}
	block(false)
	unblock(UnblockedPlain)
	if keys() != first {
		t.Fatal("nothing was cut, nothing may change")
	}

	// the phone asked while it was blocked and lost its configs
	block(true)
	if v := s.CheckDevice(p.SubID, phone); !v.Blocked {
		t.Fatal(v)
	}
	unblock(UnblockedUpdate)
	if keys() != first {
		t.Fatal("the laptop still has the first keys")
	}
	db.Model(&model.PersonDevice{}).Where("1 = 1").Update("last_seen", time.Now().Unix()-3600)

	// the laptop already has the new keys
	block(true)
	s.CheckDevice(p.SubID, laptop)
	second := keys()
	unblock(UnblockedUpdate)
	if keys() != second {
		t.Fatal("the laptop was cut off")
	}
	db.Model(&model.PersonDevice{}).Where("1 = 1").Update("last_seen", time.Now().Unix()-3600)

	// somebody without a device record uses the new ones
	block(true)
	third := keys()
	db.Model(&model.Person{}).Where("id = ?", p.Id).Update("last_online", time.Now().Unix()+300)
	unblock(UnblockedUpdate)
	if keys() != third {
		t.Fatal("somebody was cut off")
	}
	db.Model(&model.Person{}).Where("id = ?", p.Id).Update("last_online", 0)

	// new keys made by hand are never undone
	block(true)
	if _, err := s.NewKeys(p.Id); err != nil {
		t.Fatal(err)
	}
	fourth := keys()
	unblock(UnblockedUpdate)
	if keys() != fourth {
		t.Fatal("keys made on purpose were replaced")
	}
}

// A router with PassWall used to be listed as a Windows PC. It must become the
// same entry under its right name, not a second device.
func TestPassWallIsARouter(t *testing.T) {
	s, ids := peopleForTest(t)
	if _, _, err := s.Save(PersonInput{Name: "neda", Enable: true, Inbounds: []int{ids["plain"]}}); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	db := database.GetDB()
	old := model.PersonDevice{PersonId: p.Id, Key: digest("app", "v2rayN", "Windows", ""), OS: "Windows", App: "v2rayN 9.99", UserAgent: "v2rayN/9.99", Blocked: true}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if v := s.CheckDevice(p.SubID, DeviceRequest{UserAgent: "v2rayN/9.99"}); v.Allowed {
		t.Fatal("a blocked router got in under its new name")
	}
	db.Model(&old).Update("blocked", false)
	s.CheckDevice(p.SubID, DeviceRequest{UserAgent: "v2rayN/9.99"})
	var l []model.PersonDevice
	if db.Where("person_id = ?", p.Id).Find(&l); len(l) != 1 || l[0].OS != "OpenWrt" || l[0].App != "PassWall" {
		t.Fatalf("%+v", l)
	}
}

// With "Send HWID" on, PassWall2 says which router it is on.
func TestRouterSaysItsModel(t *testing.T) {
	s, ids := peopleForTest(t)
	if _, _, err := s.Save(PersonInput{Name: "neda", Enable: true, Inbounds: []int{ids["plain"]}}); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	s.CheckDevice(p.SubID, DeviceRequest{UserAgent: "passwall2/26.12.1", HWID: strings.Repeat("ab", 32), OS: "OpenWrt", OSVersion: "25.12.6", Model: "GL.iNet GL-MT3000"})
	var l []model.PersonDevice
	database.GetDB().Where("person_id = ?", p.Id).Find(&l)
	if len(l) != 1 || l[0].Model != "GL.iNet GL-MT3000" || l[0].OS+" "+l[0].OSVersion != "OpenWrt 25.12.6" || l[0].App != "PassWall2 26.12.1" || !l[0].Exact {
		t.Fatalf("%+v", l)
	}
}

// New keys are for all configs or for none, whichever of them fails.
func TestNewKeysAllOrNone(t *testing.T) {
	s, ids := peopleForTest(t)
	db := database.GetDB()
	if _, _, err := s.Save(PersonInput{Name: "neda", Enable: true, Inbounds: all(ids)}); err != nil {
		t.Fatal(err)
	}
	p := only(t, s)
	keys := func() string {
		var row model.Person
		db.First(&row, p.Id)
		out := row.UUID + " " + row.Password + " " + row.Taken
		for _, n := range []string{"plain", "trojan", "ss", "wg"} {
			c := clientsOf(t, ids[n])[0]
			out += "\n" + str(c, "id") + "|" + str(c, "password") + "|" + str(c, "privateKey") + "|" + str(c, "publicKey")
		}
		return out
	}
	s.CheckDevice(p.SubID, DeviceRequest{HWID: "phone-1234", Model: "iPhone16,1"})
	d, _ := s.Details(p.Id)
	first := keys()
	tables := map[string]string{"the person": "people"}
	for n := range ids {
		tables[n] = "inbounds"
	}
	for n, table := range tables {
		id := ids[n]
		if table == "people" {
			id = p.Id
		}
		db.Exec(fmt.Sprintf("CREATE TRIGGER broken BEFORE UPDATE ON %s WHEN NEW.id = %d BEGIN SELECT RAISE(ABORT, 'disk trouble'); END", table, id))
		if _, err := s.NewKeys(p.Id); err == nil || !strings.Contains(err.Error(), "stay as they were") {
			t.Fatalf("%s: %v", n, err)
		}
		if keys() != first {
			t.Fatalf("%s failed, and this is left:\n%s\ninstead of\n%s", n, keys(), first)
		}
		if _, err := s.BlockDevice(p.Id, d.Devices[0].Id, true); err == nil {
			t.Fatal("the device still gets in, and nobody is told")
		}
		if _, _, err := s.UnblockDevice(p.Id, d.Devices[0].Id); err != nil || keys() != first {
			t.Fatal("nothing was replaced, so nothing comes back: ", err)
		}
		db.Exec("DROP TRIGGER broken")
	}
	if _, err := s.NewKeys(p.Id); err != nil {
		t.Fatal(err)
	}
	for i, k := range strings.Split(keys(), "\n") {
		if k == strings.Split(first, "\n")[i] {
			t.Fatal("a key stayed the same: ", k)
		}
	}
}
