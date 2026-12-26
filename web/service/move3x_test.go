package service

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"

	"golang.org/x/crypto/bcrypt"
)

// a database as 3x-ui leaves it, cut down to what matters; every value is invented
func old3x(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "x-ui.db")
	d, err := sql.Open("sqlite3", file)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	hash, _ := bcrypt.GenerateFromPassword([]byte("lab-pass"), bcrypt.MinCost)
	reality := `{"network":"tcp","security":"reality","realitySettings":{"target":"example.org:443","serverNames":["example.org"],"privateKey":"k","shortIds":["ab"],"settings":{"publicKey":"p","fingerprint":"chrome"}},"tcpSettings":{"header":{"type":"none"}}}`
	client := func(email, id, sub string, on bool, tg int) map[string]any {
		return map[string]any{"id": id, "email": email, "subId": sub, "enable": on, "flow": "xtls-rprx-vision", "tgId": tg, "limitIp": 0, "totalGB": 0, "expiryTime": 0, "created_at": 1, "group": "x"}
	}
	set := func(cl ...map[string]any) string {
		b, _ := json.Marshal(map[string]any{"clients": cl, "decryption": "none", "fallbacks": []any{}})
		return string(b)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`CREATE TABLE users (id integer PRIMARY KEY, username text, password text, login_epoch integer)`, nil},
		{`INSERT INTO users VALUES (1,'lab',?,0)`, []any{string(hash)}},
		{`CREATE TABLE settings (id integer PRIMARY KEY, key text, value text)`, nil},
		{`INSERT INTO settings (key,value) VALUES ('webPort','7001'),('webBasePath','/abc/'),('subPort','7002'),('subPath','/mine/'),('subSupportUrl','https://t.example.org/x'),('secret','theirs'),('xrayTemplateConfig',?)`,
			[]any{`{"api":{"tag":"api"},"inbounds":[{"tag":"api"}],"outbounds":[{"tag":"direct","protocol":"freedom"},{"tag":"side","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":1}]}}],"routing":{"rules":[{"type":"field","inboundTag":["api"],"outboundTag":"api"},{"type":"field","domain":["domain:side.example.org"],"outboundTag":"side"}]}}`}},
		{`CREATE TABLE client_traffics (id integer PRIMARY KEY, email text, enable numeric, up integer, down integer)`, nil},
		{`INSERT INTO client_traffics (email,enable,up,down) VALUES ('ann',1,10,20),('bob',0,5,5),('eve',1,1,1)`, nil},
		{`CREATE TABLE inbounds (id integer PRIMARY KEY, up integer, down integer, total integer, remark text, enable numeric, expiry_time integer, listen text, port integer, protocol text, settings text, stream_settings text, tag text, sniffing text, node_id integer)`, nil},
		{`INSERT INTO inbounds VALUES (3,1,2,0,'direct',1,0,'',4431,'vless',?,?,'inbound-4431','{}',NULL)`, []any{set(client("ann", "u1", "s1", true, 77), client("bob", "u2", "s2", true, 0), client("eve", "u3", "s3", false, 0)), reality}},
		{`INSERT INTO inbounds VALUES (5,0,0,0,'tunnel',1,0,'',4432,'vless',?,?,'inbound-4432','{}',NULL)`, []any{set(client("ann", "u1", "s1", true, 77)), reality}},
		{`INSERT INTO inbounds VALUES (6,0,0,0,'far',1,0,'',4433,'vless',?,?,'inbound-4433','{}',2)`, []any{set(), reality}},
		{`INSERT INTO inbounds VALUES (7,0,0,0,'mt',1,0,'',4434,'mtproto','{}','{}','inbound-4434','{}',NULL)`, nil},
		{`CREATE TABLE hosts (id integer PRIMARY KEY, inbound_id integer, sort_order integer, remark text, is_disabled numeric, address text, port integer, security text, sni text, path text)`, nil},
		{`INSERT INTO hosts VALUES (1,5,0,'IR',0,'198.51.100.20',8443,'same','',''),(2,5,1,'off',1,'198.51.100.21',1,'same','','')`, nil},
		{`CREATE TRIGGER t AFTER INSERT ON inbounds BEGIN DELETE FROM settings; END`, nil},
	} {
		if _, err := d.Exec(q.sql, q.args...); err != nil {
			t.Fatal(q.sql, err)
		}
	}
	return file
}

func TestImport3x(t *testing.T) {
	src := old3x(t)
	before, _ := os.ReadFile(src)
	dst := filepath.Join(t.TempDir(), "new", "x-ui.db")
	rep, err := Import3x(src, dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(src); string(after) != string(before) {
		t.Error("the file of 3x-ui was written to")
	}
	if rep.Inbounds != 2 || rep.Clients != 3 || rep.Renamed != 1 || len(rep.Notes) != 2 {
		t.Errorf("report: %+v", rep)
	}
	if err := database.InitDB(dst); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.CloseDB() })
	st := &SettingService{}
	port, _ := st.GetPort()
	base, _ := st.GetBasePath()
	path, _ := st.getString("subPath")
	support, _ := st.getString("subSupport")
	fw, _ := st.getString("firewallManaged")
	if port != 7001 || base != "/abc/" || path != "/mine/" || support == "" || fw != "false" {
		t.Error("settings:", port, base, path, support, fw)
	}
	var n int64
	if database.GetDB().Model(&model.Setting{}).Where("key = ?", "secret").Count(&n); n != 0 {
		t.Error("a setting only 3x-ui knows came along")
	}
	u := &UserService{}
	if got, err := u.CheckUser("lab", "lab-pass"); err != nil || got == nil {
		t.Error("the old password is not accepted:", err)
	}
	if got, _ := u.CheckUser("lab", "wrong"); got != nil {
		t.Error("a wrong password is accepted")
	}
	var stored model.User
	database.GetDB().First(&stored)
	if got, _ := u.CheckUser("lab", stored.Password); got != nil {
		t.Error("the stored hash works as a password")
	}
	var ins []model.Inbound
	database.GetDB().Order("id").Preload("ClientStats").Find(&ins)
	if len(ins) != 2 || ins[0].Id != 3 || ins[0].Port != 4431 || ins[0].Tag != "inbound-4431" || len(ins[0].ClientStats) != 3 {
		t.Fatalf("inbounds: %+v", ins)
	}
	ann, twin := rawClients(rawSettings(ins[0].Settings))[0], rawClients(rawSettings(ins[1].Settings))[0]
	if ann["tgId"] != "77" || ann["email"] != "ann" || twin["email"] != "ann_2" || twin["id"] != "u1" || twin["subId"] != "s1" {
		t.Error("clients:", ann, twin)
	}
	for _, c := range ins[0].ClientStats {
		if want := c.Email == "ann"; c.Enable != want {
			t.Errorf("%s is on: %v", c.Email, c.Enable)
		}
		if c.Email == "ann" && c.Up+c.Down != 30 {
			t.Error("usage is lost")
		}
	}
	eps, _ := rawSettings(ins[1].StreamSettings)["externalProxy"].([]any)
	if len(eps) != 1 || str(eps[0].(map[string]any), "dest") != "198.51.100.20" {
		t.Error("hosts:", eps)
	}
	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(cfg)
	for _, want := range []string{"side.example.org", `"side"`} {
		if !strings.Contains(string(b), want) {
			t.Error("the core config lost", want)
		}
	}

	// what 3x-ui stored agrees with what runs, and a change of anything shows
	who, err := peopleOf3x(src)
	if err != nil || len(who) != 3 {
		t.Fatal(who, err)
	}
	if diff, n, err := compareCores(b, b, who); err != nil || len(diff) != 0 || n != 2 {
		t.Error(diff, n, err)
	}
	for _, c := range [][2]string{{`"privateKey":"k"`, `"privateKey":"z"`}, {"4432", "4439"}, {"example.org:443", "example.net:443"}, {`"u1"`, `"u9"`}} {
		other := strings.ReplaceAll(string(b), c[0], c[1])
		if other == string(b) {
			t.Fatal("nothing to change:", c)
		}
		if diff, _, _ := compareCores(b, []byte(other), who); len(diff) == 0 {
			t.Error("not noticed:", c)
		} else if s := strings.Join(diff, " "); strings.Contains(s, `"`) {
			t.Error("a value is shown:", s)
		}
	}
	named := filepath.Join(t.TempDir(), "named.db")
	if _, err := Import3x(src, named, map[int]string{4431: "203.0.113.9", 4432: "203.0.113.9"}); err != nil {
		t.Fatal(err)
	}
	d, err := sql.Open("sqlite3", named)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for port, want := range map[int]string{4431: "203.0.113.9", 4432: "198.51.100.20"} { // what is set under Hosts stays
		var stream string
		if err := d.QueryRow("SELECT stream_settings FROM inbounds WHERE port = ?", port).Scan(&stream); err != nil {
			t.Fatal(err)
		}
		if eps, _ := rawSettings(stream)["externalProxy"].([]any); len(eps) != 1 || str(eps[0].(map[string]any), "dest") != want {
			t.Error(port, eps)
		}
	}
	if _, err := Import3x(src, dst, nil); err == nil {
		t.Error("an existing database was overwritten")
	}
	if _, err := Import3x(dst, filepath.Join(t.TempDir(), "x.db"), nil); err != nil {
		t.Error("any x-ui of the family can be read:", err)
	}
	_ = xray.ClientTraffic{}
}

func TestLinkFace(t *testing.T) {
	base := "vless://u1@h.example.org:443?type=xhttp&security=reality&pbk=p&sni=a&sid=ab&spx=%2Fx"
	face := func(l string) []map[string]string { return []map[string]string{linkFace(l)} }
	for _, l := range []string{base + "#x", strings.Replace(base, "sid=ab", "sid=cd", 1) + "&support-x25519mlkem768=true#other-name", base + "&host=",
		base + "&x_padding_bytes=100-1000&extra=%7B%22mode%22%3A%22auto%22%2C%22xPaddingBytes%22%3A%22100-1000%22%7D"} {
		if !sameLinks(face(l), face(base)) {
			t.Error("should count as the same:", l)
		}
	}
	for from, to := range map[string]string{"u1@": "u2@", ":443": ":444", "pbk=p": "pbk=q", "h.example": "i.example", "sni=a": "sni=b",
		"&spx": "&extra=%7B%22xPaddingBytes%22%3A%22200-300%22%7D&spx"} {
		l := strings.Replace(base, from, to, 1)
		if sameLinks(face(l), face(base)) {
			t.Error("not noticed:", l)
		}
		if d := linkDiff(face(base), face(l)); d == "" || strings.ContainsAny(d, ", .") {
			t.Error("named as", d)
		}
	}
	if a, b := face("ss://m:p%3D@h:1#a"), face("ss://bTpwPQ==@h:1#b"); !sameLinks(a, b) {
		t.Error(a, b)
	}
	if got := linksOf([]byte("dmxlc3M6Ly91QGg6MQp2bGVzczovL3dAaDoy")); len(got) != 2 {
		t.Error(got)
	}

	// the address is learned per port, whatever order the links come in
	was := linksOf([]byte("vless://u1@203.0.113.9:1?type=tcp&pbk=p\nvless://u1@198.51.100.2:2?type=xhttp&path=x\nvless://u1@h:3?type=ws"))
	now := linksOf([]byte("vless://u1@h:1?type=tcp&pbk=p\nvless://u1@h:2?type=xhttp&path=x\nvless://u1@h:3?type=ws"))
	if d := linkDiff(was, now); d != "address" {
		t.Error("differs in", d)
	}
	got := map[int]string{}
	learnAddresses(was, now, got)
	if len(got) != 2 || got[1] != "203.0.113.9" || got[2] != "198.51.100.2" {
		t.Error("learned", got)
	}
	learnAddresses(linksOf([]byte("vless://u2@203.0.113.8:1?type=tcp&pbk=p")), linksOf([]byte("vless://u2@h:1?type=tcp&pbk=p")), got)
	if got[1] != "" {
		t.Error("two addresses on one port must not become one")
	}
}

func TestLinksWithSeveralNames(t *testing.T) {
	p := &movePlan{snis: map[string][]string{}}
	p.addNames(`{"realitySettings":{"serverNames":["a.example","b.example"],"settings":{"publicKey":"p"}}}`)
	p.addNames(`{"realitySettings":{"serverNames":["only.example"],"settings":{"publicKey":"q"}}}`)
	get := func(pbk, sni string) []map[string]string {
		l, _ := p.links([]byte("vless://u@h:1?security=reality&pbk=" + pbk + "&sni=" + sni))
		return l
	}
	if !sameLinks(get("p", "a.example"), get("p", "b.example")) {
		t.Error("one of several names, chosen at random, is no difference")
	}
	if sameLinks(get("p", "a.example"), get("p", "c.example")) || sameLinks(get("q", "only.example"), get("q", "a.example")) {
		t.Error("a name the server does not know was not noticed")
	}
	n := 0
	got := choices(func() ([]byte, error) {
		n++
		return []byte("vless://u@h:1?pbk=p&sni=" + []string{"a", "b"}[n%2]), nil
	})
	for _, names := range got {
		if len(got) != 1 || len(names) != 2 {
			t.Error(got)
		}
	}
}
