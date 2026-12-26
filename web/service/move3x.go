package service

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// Moving from 3x-ui on the same server.
//
// Only what is known is taken over into a new database: inbounds, clients,
// ports, paths, the subscription, outbounds and routing. The two databases
// look alike, but a copied file carries triggers and tables along that mean
// something else here.
//
// 3x-ui's files are only read. Before anything is stopped, the core config
// Shabah would run is compared with the one 3x-ui runs, and after the change
// every client's subscription is compared with what 3x-ui gave out. If
// something is off, 3x-ui is started again.
// ---------------------------------------------------------------------------

// Move3x says where things are. The zero value is no use; see NewMove3x.
type Move3x struct {
	OldData string // 3x-ui's /etc/x-ui
	OldHome string // 3x-ui's /usr/local/x-ui
	OldUnit string
	Unit    string
	Out     io.Writer
	// Render gives the links of one subscription as Shabah would, from the
	// database that is open; the subscription service sits above this package.
	Render func(subId, host, names string) ([]string, error)
	wait   time.Duration
	addr   map[int]string // learned from 3x-ui's own links
}

func NewMove3x(out io.Writer) *Move3x {
	m := &Move3x{OldData: "/etc/x-ui", OldHome: "/usr/local/x-ui", OldUnit: "x-ui", Unit: "shabah", Out: out, wait: 45 * time.Second}
	if v := os.Getenv("MOVE3X_DATA"); v != "" { // 3x-ui can be told other places, too
		m.OldData = v
	}
	if v := os.Getenv("MOVE3X_HOME"); v != "" {
		m.OldHome = v
	}
	return m
}

func (m *Move3x) say(f string, a ...any) { fmt.Fprintf(m.Out, f+"\n", a...) }

// Moved3x tells what came over.
type Moved3x struct {
	Inbounds, Clients, Renamed int
	Notes                      []string // what did not come over, or comes over differently
}

// settings with the same meaning on both sides
var move3xSettings = []string{
	"webListen", "webDomain", "webPort", "webCertFile", "webKeyFile", "webBasePath", "timeLocation", "expireDiff", "trafficDiff",
	"tgBotEnable", "tgBotToken", "tgBotChatId", "tgBotProxy", "tgRunTime", "tgBotBackup", "tgLang",
	"subEnable", "subListen", "subPort", "subPath", "subDomain", "subCertFile", "subKeyFile", "subUpdates", "subEncrypt",
	"subURI", "subJsonPath", "subJsonURI", "subTitle", "subAnnounce",
}

// what 3x-ui takes where nothing is stored
var move3xDefaults = map[string]string{"webPort": "2053", "webBasePath": "/", "subEnable": "true", "subPort": "2096", "subPath": "/sub/", "subJsonPath": "/json/", "subEncrypt": "true", "subUpdates": "12", "timeLocation": "Local"}

// how configs may be named in people's apps; the one nearest to 3x-ui's names is taken
var move3xNames = []string{"-i", "-io", "-ie", "-ieo", "-ei", "-eio"}

var move3xClientKeys = []string{"id", "password", "auth", "security", "method", "flow", "email", "limitIp", "totalGB", "expiryTime", "enable", "subId", "comment", "reset", "publicKey", "privateKey", "preSharedKey", "allowedIPs"}

func has(rows []string, name string) bool { return slices.Contains(rows, name) }

func fields3x(d *sql.DB, table string) []string {
	rows, err := d.Query("SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			out = append(out, n)
		}
	}
	return out
}

// cut3x lists clients 3x-ui has cut off: out of traffic or time.
func cut3x(d *sql.DB) map[string]bool {
	out := map[string]bool{}
	rows, err := d.Query("SELECT email FROM client_traffics WHERE enable = 0")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e string
		if rows.Scan(&e) == nil {
			out[e] = true
		}
	}
	return out
}

// Import3x writes a new database at dst from the one of 3x-ui at src. addr says,
// by port, which address links of an inbound carry if it is not the asked one.
func Import3x(src, dst string, addr map[int]string) (*Moved3x, error) {
	if _, err := os.Stat(src); err != nil {
		return nil, err
	}
	if _, err := os.Stat(dst); err == nil {
		return nil, fmt.Errorf("%s is there already", dst)
	}
	old, err := gorm.Open(sqlite.Open("file:"+src+"?mode=ro&_busy_timeout=8000"), &gorm.Config{})
	if err != nil {
		return nil, err
	}
	from, err := old.DB()
	if err != nil {
		return nil, err
	}
	defer from.Close()
	from.SetMaxOpenConns(1)
	rep := &Moved3x{}
	inCols := fields3x(from, "inbounds")
	if !has(inCols, "stream_settings") || !has(fields3x(from, "settings"), "key") {
		return nil, errors.New("this is not a database of 3x-ui")
	}

	// settings
	stored := map[string]string{}
	rows, err := from.Query("SELECT key, COALESCE(value,'') FROM settings ORDER BY id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return nil, err
		}
		stored[k] = v
	}
	rows.Close()
	get := func(k string) (string, bool) {
		if v, ok := stored[k]; ok {
			return v, true
		}
		v, ok := move3xDefaults[k]
		return v, ok
	}
	set := []model.Setting{}
	put := func(k, v string) { set = append(set, model.Setting{Key: k, Value: v}) }
	for _, k := range move3xSettings {
		if v, ok := get(k); ok {
			put(k, v)
		}
	}
	if v := stored["subSupportUrl"]; v != "" {
		put("subSupport", v)
	}
	put("remarkModel", move3xNames[0])
	put("firewallManaged", "false") // ports stay exactly as open or closed as they are
	if stored["twoFactorEnable"] == "true" {
		rep.Notes = append(rep.Notes, "Two-step login is off in Shabah; turn it on again in Settings.")
	}
	template, err := move3xTemplate(stored["xrayTemplateConfig"], rep)
	if err != nil {
		return nil, err
	}
	if template != "" {
		put("xrayTemplateConfig", template)
	}

	// the login
	user := model.User{}
	if err := from.QueryRow("SELECT username, password FROM users ORDER BY id LIMIT 1").Scan(&user.Username, &user.Password); err != nil {
		return nil, fmt.Errorf("users: %w", err)
	}

	// usage
	usage := map[string][2]int64{}
	rows, err = from.Query("SELECT email, COALESCE(up,0), COALESCE(down,0) FROM client_traffics")
	if err == nil {
		for rows.Next() {
			var e string
			var u, d int64
			if rows.Scan(&e, &u, &d) == nil {
				usage[e] = [2]int64{u, d}
			}
		}
		rows.Close()
	}
	cut := cut3x(from)

	hosts, err := hostsOf3x(from, rep)
	if err != nil {
		return nil, fmt.Errorf("hosts: %w", err)
	}

	// inbounds with their clients
	node := "0"
	if has(inCols, "node_id") {
		node = "COALESCE(node_id,0)"
	}
	rows, err = from.Query("SELECT id, COALESCE(up,0), COALESCE(down,0), COALESCE(total,0), COALESCE(remark,''), enable, COALESCE(expiry_time,0), COALESCE(listen,''), port, protocol, COALESCE(settings,''), COALESCE(stream_settings,''), COALESCE(tag,''), COALESCE(sniffing,''), " + node + " FROM inbounds ORDER BY id")
	if err != nil {
		return nil, err
	}
	var ins []model.Inbound
	var stats []xray.ClientTraffic
	taken := map[string]bool{}
	for rows.Next() {
		var in model.Inbound
		var proto string
		var onNode int
		if err := rows.Scan(&in.Id, &in.Up, &in.Down, &in.Total, &in.Remark, &in.Enable, &in.ExpiryTime, &in.Listen, &in.Port, &proto, &in.Settings, &in.StreamSettings, &in.Tag, &in.Sniffing, &onNode); err != nil {
			rows.Close()
			return nil, err
		}
		if onNode > 0 {
			rep.Notes = append(rep.Notes, fmt.Sprintf("Inbound %q lives on another server of 3x-ui and was left out.", in.Remark))
			continue
		}
		switch model.Protocol(proto) {
		case model.VMess, model.VLESS, model.Trojan, model.Shadowsocks, model.Hysteria, model.Http:
		default:
			rep.Notes = append(rep.Notes, fmt.Sprintf("Inbound %q (%s, port %d) was left out: make it again in Shabah.", in.Remark, proto, in.Port))
			continue
		}
		list, ok := hosts[in.Id]
		if a := addr[in.Port]; a != "" && len(list) == 0 && !hasProxy(in.StreamSettings) {
			list, ok = []map[string]any{{"forceTls": "same", "dest": a, "port": in.Port, "remark": ""}}, true
		}
		for _, ep := range list {
			p, _ := ep["port"].(int)
			if p == 0 {
				p = in.Port
			}
			if ep["dest"] == "" {
				ep["dest"] = addr[p]
			}
		}
		if ok {
			if in.StreamSettings, err = withHosts(in, list); err != nil {
				rows.Close()
				return nil, fmt.Errorf("inbound %q: %w", in.Remark, err)
			}
		}
		in.UserId, in.Protocol = 1, model.Protocol(proto)
		var s map[string]any
		if err := json.Unmarshal([]byte(in.Settings), &s); err != nil {
			rows.Close()
			return nil, fmt.Errorf("inbound %q: %w", in.Remark, err)
		}
		all, _ := s["clients"].([]any)
		out := []any{}
		for _, x := range all {
			c, ok := x.(map[string]any)
			if !ok {
				continue
			}
			keep := map[string]any{}
			for _, k := range move3xClientKeys {
				if v, ok := c[k]; ok {
					keep[k] = v
				}
			}
			keep["tgId"] = ""
			if n, ok := c["tgId"].(float64); ok && n > 0 {
				keep["tgId"] = strconv.FormatInt(int64(n), 10)
			}
			// 3x-ui has one client on several inbounds; here each of its configs
			// has a name of its own, and the subscription id holds them together
			name := str(c, "email")
			email := name
			for i := 2; taken[email]; i++ {
				email = fmt.Sprintf("%s_%d", name, i)
			}
			taken[email] = true
			enable, _ := c["enable"].(bool)
			t := xray.ClientTraffic{InboundId: in.Id, Email: email, Enable: enable && !cut[name], ExpiryTime: asInt64(c["expiryTime"]), Total: asInt64(c["totalGB"]), Reset: int(asInt64(c["reset"]))}
			if email == name {
				t.Up, t.Down = usage[name][0], usage[name][1]
				rep.Clients++
			} else {
				rep.Renamed++
				if t.Total > 0 && email == name+"_2" {
					rep.Notes = append(rep.Notes, fmt.Sprintf("%s had one quota for several inbounds; each of them now has it.", name))
				}
			}
			keep["email"] = email
			out = append(out, keep)
			stats = append(stats, t)
		}
		if all != nil {
			s["clients"] = out
		}
		b, err := json.MarshalIndent(s, "", "  ")
		if err != nil {
			rows.Close()
			return nil, err
		}
		in.Settings = string(b)
		ins = append(ins, in)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(ins) == 0 {
		return nil, errors.New("there are no inbounds to take over")
	}
	rep.Inbounds = len(ins)
	for table, what := range map[string]string{"client_external_links": "extra links of clients", "inbound_fallbacks": "fallbacks between inbounds"} {
		var n int
		if from.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&n) == nil && n > 0 {
			rep.Notes = append(rep.Notes, fmt.Sprintf("Not taken over: %d %s.", n, what))
		}
	}

	// the new database, as an old x-ui would have left it; InitDB brings it up to date
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return nil, err
	}
	to, err := gorm.Open(sqlite.Open(dst), &gorm.Config{})
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(dst, 0o600)
	err = to.AutoMigrate(&model.User{}, &model.Inbound{}, &model.Setting{}, &xray.ClientTraffic{})
	if err == nil {
		err = to.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&user).Error; err != nil {
				return err
			}
			if err := tx.Create(&set).Error; err != nil {
				return err
			}
			for i := range ins {
				if err := tx.Omit("ClientStats").Create(&ins[i]).Error; err != nil {
					return err
				}
			}
			if len(stats) == 0 {
				return nil
			}
			return tx.CreateInBatches(&stats, 200).Error
		})
	}
	if d, e := to.DB(); e == nil {
		d.Close()
	}
	return rep, err
}

func asInt64(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

// hostsOf3x reads the addresses 3x-ui 3.x hands out instead of the server's
// own; older ones keep them within the inbound, as Shabah does.
func hostsOf3x(from *sql.DB, rep *Moved3x) (map[int][]map[string]any, error) {
	cols := fields3x(from, "hosts")
	if !has(cols, "inbound_id") {
		return nil, nil
	}
	rows, err := from.Query("SELECT * FROM hosts ORDER BY sort_order, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int][]map[string]any{}
	for rows.Next() {
		cells := make([]any, len(cols))
		to := make([]any, len(cols))
		for i := range cells {
			to[i] = &cells[i]
		}
		if err := rows.Scan(to...); err != nil {
			return nil, err
		}
		h := map[string]string{}
		for i, c := range cols {
			switch v := cells[i].(type) {
			case nil:
			case []byte:
				h[c] = string(v)
			case bool: // as the driver gives a boolean column
				if h[c] = "0"; v {
					h[c] = "1"
				}
			default:
				h[c] = fmt.Sprint(v)
			}
		}
		id, _ := strconv.Atoi(h["inbound_id"])
		if out[id] == nil {
			out[id] = []map[string]any{}
		}
		if h["is_disabled"] == "1" {
			continue
		}
		port, _ := strconv.Atoi(h["port"])
		ep := map[string]any{"forceTls": "same", "dest": h["address"], "port": port, "remark": h["remark"]}
		if v := h["security"]; v != "" {
			ep["forceTls"] = v
		}
		sni := h["sni"]
		if h["override_sni_from_address"] == "1" {
			sni = h["address"]
		}
		if h["keep_sni_blank"] != "1" && sni != "" {
			ep["sni"] = sni
		}
		if v := h["fingerprint"]; v != "" {
			ep["utls"] = v
		}
		var alpn []any
		if json.Unmarshal([]byte(h["alpn"]), &alpn) == nil && len(alpn) > 0 {
			ep["alpn"] = alpn
		}
		if h["allow_insecure"] == "1" {
			ep["allowInsecure"] = true
		}
		out[id] = append(out[id], ep)
		for _, c := range []string{"host_header", "path", "cipher_suites", "pinned_peer_cert_sha256", "verify_peer_cert_by_name", "ech_config_list", "mux_params", "sockopt_params", "final_mask", "vless_route"} {
			if v := h[c]; v != "" && v != "[]" && v != "null" {
				rep.Notes = append(rep.Notes, fmt.Sprintf("The address %q has a setting Shabah does not know (%s).", h["remark"], c))
			}
		}
	}
	return out, rows.Err()
}

func hasProxy(stream string) bool {
	eps, _ := rawSettings(stream)["externalProxy"].([]any)
	return len(eps) > 0
}

// withHosts writes those addresses into the inbound.
func withHosts(in model.Inbound, list []map[string]any) (string, error) {
	var st map[string]any
	if err := json.Unmarshal([]byte(in.StreamSettings), &st); err != nil {
		return "", err
	}
	eps := []any{}
	for _, ep := range list {
		if ep["port"] == 0 {
			ep["port"] = in.Port
		}
		eps = append(eps, ep)
	}
	st["externalProxy"] = eps
	b, err := json.MarshalIndent(st, "", "  ")
	return string(b), err
}

// move3xTemplate puts what the admin may have changed in 3x-ui's core config
// into Shabah's own.
func move3xTemplate(old string, rep *Moved3x) (string, error) {
	if strings.TrimSpace(old) == "" {
		return "", nil
	}
	var was, now map[string]any
	if err := json.Unmarshal([]byte(old), &was); err != nil {
		return "", fmt.Errorf("the core config of 3x-ui: %w", err)
	}
	if err := json.Unmarshal([]byte(config.GetDefaultXrayTemplate()), &now); err != nil {
		return "", err
	}
	for _, k := range []string{"outbounds", "dns", "fakedns", "reverse", "observatory", "burstObservatory", "routing"} {
		if v, ok := was[k]; ok && v != nil {
			now[k] = v
		}
	}
	if r, ok := now["routing"].(map[string]any); ok {
		kept := []any{}
		rules, _ := r["rules"].([]any)
		for _, x := range rules {
			if rule, ok := x.(map[string]any); ok && str(rule, "outboundTag") == "api" {
				continue // Shabah has its own
			}
			kept = append(kept, x)
		}
		r["rules"] = kept
	}
	if ins, _ := was["inbounds"].([]any); len(ins) > 1 {
		rep.Notes = append(rep.Notes, "Inbounds written by hand into the core config of 3x-ui were left out.")
	}
	b, err := json.MarshalIndent(now, "", "  ")
	return string(b), err
}

// ---------- comparing ----------

// inboundFace is what a client, or somebody who looks at the server from
// outside, can tell about an inbound.
func inboundFace(listen string, port any, protocol string, settings, stream any) (string, map[string]string) {
	face := map[string]string{}
	add := func(k string, v any) {
		b, _ := json.Marshal(v)
		if s := string(b); s != "null" && s != `""` && s != "[]" && s != "{}" && s != "false" && s != "0" {
			face[k] = s
		}
	}
	add("protocol", strings.ToLower(protocol))
	if s, ok := settings.(map[string]any); ok {
		for k, v := range s {
			if k != "clients" && k != "encryption" && !(k == "decryption" && v == "none") {
				add("settings."+k, v)
			}
		}
		list, _ := s["clients"].([]any)
		people := []string{}
		for _, x := range list {
			if c, ok := x.(map[string]any); ok {
				people = append(people, strings.Join([]string{str(c, "id"), str(c, "password"), str(c, "auth"), str(c, "flow")}, "|"))
			}
		}
		sort.Strings(people)
		add("clients", people)
	}
	var walk func(p string, v any)
	walk = func(p string, v any) {
		if m, ok := v.(map[string]any); ok {
			for k, x := range m {
				switch p + "." + k {
				case "stream.xhttpSettings.xmux", "stream.xhttpSettings.scMinPostsIntervalMs", "stream.xhttpSettings.downloadSettings":
					continue // only clients use these; the links are compared for them
				}
				walk(p+"."+k, x)
			}
			return
		}
		add(p, v)
	}
	if st, ok := stream.(map[string]any); ok {
		if r, ok := st["realitySettings"].(map[string]any); ok { // two names for one thing
			if v, ok := r["dest"]; ok && r["target"] == nil {
				r["target"] = v
				delete(r, "dest")
			}
		}
		walk("stream", st)
	}
	if listen == "" {
		listen = "0.0.0.0"
	}
	b, _ := json.Marshal(port)
	return net.JoinHostPort(listen, strings.Trim(string(b), `"`)), face
}

func facesOf(cfg []byte) (map[string]map[string]string, error) {
	var c struct {
		Inbounds []struct {
			Listen   any
			Port     any
			Protocol string
			Tag      string
			Settings any
			Stream   any `json:"streamSettings"`
		}
	}
	if err := json.Unmarshal(cfg, &c); err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	for _, in := range c.Inbounds {
		if in.Tag == "api" || in.Protocol == "tunnel" || in.Protocol == "dokodemo-door" {
			continue
		}
		listen, _ := in.Listen.(string)
		at, f := inboundFace(listen, in.Port, in.Protocol, in.Settings, in.Stream)
		out[at] = f
	}
	return out, nil
}

// peopleOf3x lists who may enter where, as 3x-ui has it stored. The core config
// in its folder is from the last start: whoever was added since is only here.
func peopleOf3x(db string) (map[string]string, error) {
	d, err := sql.Open("sqlite3", "file:"+db+"?mode=ro&_busy_timeout=8000")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	cut := cut3x(d)
	where := "enable = 1"
	if has(fields3x(d, "inbounds"), "node_id") {
		where += " AND COALESCE(node_id,0) = 0"
	}
	rows, err := d.Query("SELECT COALESCE(listen,''), port, protocol, COALESCE(settings,'') FROM inbounds WHERE " + where)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var listen, proto, settings string
		var port int
		if err := rows.Scan(&listen, &port, &proto, &settings); err != nil {
			return nil, err
		}
		s := rawSettings(settings)
		on := []any{}
		for _, c := range rawClients(s) {
			if e, _ := c["enable"].(bool); e && !cut[str(c, "email")] {
				on = append(on, c)
			}
		}
		at, f := inboundFace(listen, port, proto, map[string]any{"clients": on}, nil)
		out[at] = f["clients"]
	}
	return out, rows.Err()
}

// compareCores lists where the two core configs differ to the outside. It
// names settings, never their values: keys are among them.
func compareCores(old, now []byte, stored map[string]string) ([]string, int, error) {
	a, err := facesOf(old)
	if err != nil {
		return nil, 0, err
	}
	b, err := facesOf(now)
	if err != nil {
		return nil, 0, err
	}
	var diff []string
	for at, f := range a {
		g, ok := b[at]
		if _, on := stored[at]; !ok && !on {
			continue // switched off or deleted since the last start
		}
		if !ok {
			diff = append(diff, at+" is missing")
			continue
		}
		keys := maps.Clone(f)
		maps.Copy(keys, g)
		for k := range keys {
			if f[k] != g[k] && !(k == "clients" && g[k] == stored[at]) {
				diff = append(diff, at+": "+k)
			}
		}
	}
	for at, g := range b {
		if _, ok := a[at]; !ok && g["clients"] != stored[at] {
			diff = append(diff, at+" is new")
		}
	}
	sort.Strings(diff)
	return diff, len(b), nil
}

// subOf is what the subscription service answers, asked as people's apps do.
type subPlace struct {
	at, path, host string
	tls            bool
}

func (s subPlace) fetch(id string) ([]byte, error) {
	d := &net.Dialer{Timeout: 4 * time.Second}
	c := http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return d.DialContext(ctx, "tcp", s.at) },
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, ServerName: s.host}, // our own server, by a local address
		DisableKeepAlives: true,
	}}
	scheme := "http"
	if s.tls {
		scheme = "https"
	}
	req, err := http.NewRequest(http.MethodGet, scheme+"://"+s.host+s.path+id, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "v2rayNG/1.10.0"+MoveCheckAgent)
	r, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err == nil && r.StatusCode != http.StatusOK {
		err = fmt.Errorf("answer %d", r.StatusCode)
	}
	return b, err
}

// MoveCheckAgent marks our own reading of subscriptions, which is no device.
const MoveCheckAgent = " shabah-move"

// ---------- the move ----------

func (m *Move3x) dir() string   { return filepath.Join(config.GetDBFolderPath(), "move-3x") }
func (m *Move3x) oldDB() string { return filepath.Join(m.OldData, "x-ui.db") }

func systemctl(args ...string) error {
	b, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %s", strings.Join(args, " "), strings.TrimSpace(string(b)))
	}
	return nil
}

func coreVersion(bin string) string {
	b, _ := exec.Command(bin, "version").Output()
	if f := strings.Fields(string(b)); len(f) > 1 {
		return f[1]
	}
	return "?"
}

func unitRuns(unit string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", unit).Run() == nil
}

type movePlan struct {
	rep     *Moved3x
	subs    map[string][]map[string]string
	place   subPlace
	web     string              // where the panel will listen
	ports   []string            // where inbounds will
	names   string              // how configs are named
	learned map[int]string      // addresses to look again with
	snis    map[string][]string // the names a REALITY key answers to
	off     map[string]bool     // subscriptions with a client that is switched off
}

// Look brings everything over into a database on the side and compares. It
// changes nothing.
func (m *Move3x) look(names string) (*movePlan, string, error) {
	db := filepath.Join(m.dir(), "x-ui.db")
	for _, s := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(db + s)
	}
	rep, err := Import3x(m.oldDB(), db, m.addr)
	if err != nil {
		return nil, "", err
	}
	if err := database.InitDB(db); err != nil {
		return nil, "", err
	}
	defer database.CloseDB()
	plan := &movePlan{rep: rep, subs: map[string][]map[string]string{}, off: map[string]bool{}, snis: map[string][]string{}}
	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		return nil, "", err
	}
	now, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, "", err
	}
	file := filepath.Join(m.dir(), "config.json")
	if err := os.WriteFile(file, now, 0o600); err != nil {
		return nil, "", err
	}
	defer os.Remove(file)
	cmd := exec.Command(xray.GetBinaryPath(), "run", "-test", "-c", file)
	cmd.Env = append(os.Environ(), "XRAY_LOCATION_ASSET="+config.GetBinFolderPath())
	if b, err := cmd.CombinedOutput(); err != nil {
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		return nil, "", fmt.Errorf("the core does not take the config: %s", lines[len(lines)-1])
	}
	faces, err := facesOf(now)
	if err != nil {
		return nil, "", err
	}
	for at, f := range faces {
		if _, p, err := net.SplitHostPort(at); err != nil || !onTCP(p, f) {
			continue
		}
		host, port, _ := net.SplitHostPort(at)
		if net.ParseIP(host) == nil {
			continue // a socket on this server
		}
		plan.ports = append(plan.ports, net.JoinHostPort(localOf(host), port))
	}

	st := &SettingService{}
	if names != "" {
		if err := st.setString("remarkModel", names); err != nil {
			return nil, "", err
		}
	}
	port, _ := st.GetPort()
	listen, _ := st.GetListen()
	plan.web = net.JoinHostPort(localOf(listen), strconv.Itoa(port))
	if on, _ := st.getBool("subEnable"); on {
		p, _ := st.getInt("subPort")
		listen, _ := st.getString("subListen")
		plan.place.at = net.JoinHostPort(localOf(listen), strconv.Itoa(p))
		plan.place.path, _ = st.getString("subPath")
		plan.place.path = "/" + strings.Trim(plan.place.path, "/") + "/"
		cert, _ := st.getString("subCertFile")
		plan.place.tls = cert != ""
		plan.place.host, _ = st.getString("subDomain")
		uri, _ := st.getString("subURI")
		if u, err := url.Parse(uri); plan.place.host == "" && err == nil && u.Hostname() != "" {
			plan.place.host = u.Hostname()
		}
		if plan.place.host == "" {
			plan.place.host = "localhost"
		}
		ins, err := (&InboundService{}).GetAllInbounds()
		if err != nil {
			return nil, "", err
		}
		for _, in := range ins {
			plan.addNames(in.StreamSettings)
			for _, c := range rawClients(rawSettings(in.Settings)) {
				if id := str(c, "subId"); id != "" {
					plan.subs[id] = nil
					on, _ := c["enable"].(bool)
					for _, t := range in.ClientStats {
						on = on && (t.Email != str(c, "email") || t.Enable)
					}
					if !on || !in.Enable {
						plan.off[id] = true
					}
				}
			}
		}
	}
	return plan, string(now), nil
}

func (p *movePlan) addNames(stream string) {
	re, _ := rawSettings(stream)["realitySettings"].(map[string]any)
	se, _ := re["settings"].(map[string]any)
	list, _ := re["serverNames"].([]any)
	for _, x := range list {
		if n, _ := x.(string); n != "" && !slices.Contains(p.snis[str(se, "publicKey")], n) {
			p.snis[str(se, "publicKey")] = append(p.snis[str(se, "publicKey")], n)
		}
	}
}

const anyName = "(one of the server's names)"

// links reads a subscription. A REALITY inbound with several names gives out
// one of them at random each time, in both panels: any of them is the same.
func (p *movePlan) links(body []byte) (list []map[string]string, loose bool) {
	list = linksOf(body)
	for _, l := range list {
		if names := p.snis[l["pbk"]]; len(names) > 1 && slices.Contains(names, l["sni"]) {
			l["sni"], loose = anyName, true
		}
	}
	sortLinks(list)
	return list, loose
}

// choices collects which names a subscription gives out for each config when
// it is asked again and again.
func choices(ask func() ([]byte, error)) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for range 40 {
		body, err := ask()
		if err != nil {
			continue
		}
		for _, l := range linksOf(body) {
			sni := l["sni"]
			delete(l, "sni")
			k := faceKey(l)
			if out[k] == nil {
				out[k] = map[string]bool{}
			}
			out[k][sni] = true
		}
	}
	return out
}

// onTCP tells whether a plain connection to the port shows that it is open.
func onTCP(port string, f map[string]string) bool {
	if _, err := strconv.Atoi(port); err != nil || f["protocol"] == `"hysteria"` {
		return false
	}
	switch strings.Trim(f["stream.network"], `"`) {
	case "kcp", "mkcp", "quic", "hysteria":
		return false
	}
	return f["stream.tlsSettings.alpn"] != `["h3"]`
}

func rawSettings(s string) map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(s), &m)
	return m
}

func localOf(listen string) string {
	if ip := net.ParseIP(listen); ip == nil || ip.IsUnspecified() {
		return "127.0.0.1"
	}
	return listen
}

// Check looks whether the move would work, and changes nothing.
func (m *Move3x) Check() (*movePlan, error) {
	if !unitRuns(m.OldUnit) {
		return nil, fmt.Errorf("3x-ui (%s) is not running", m.OldUnit)
	}
	if err := m.ownIsEmpty(); err != nil {
		return nil, err
	}
	plan, now, err := m.look("")
	if err != nil {
		return nil, err
	}
	m.say("Found: %d inbounds, %d clients, %d subscriptions.", plan.rep.Inbounds, plan.rep.Clients, len(plan.subs))
	m.say("Core: 3x-ui runs Xray %s, Shabah brings %s.", coreVersion(filepath.Join(m.OldHome, "bin", filepath.Base(xray.GetBinaryPath()))), coreVersion(xray.GetBinaryPath()))
	running, err := os.ReadFile(filepath.Join(m.OldHome, "bin", "config.json"))
	if err != nil {
		return nil, fmt.Errorf("what 3x-ui runs cannot be read: %w", err)
	}
	for _, s := range plan.rep.Notes {
		m.say("  note: %s", s)
	}
	stored, err := peopleOf3x(m.oldDB())
	if err != nil {
		return nil, err
	}
	diff, n, err := compareCores(running, []byte(now), stored)
	if err != nil {
		return nil, err
	}
	if len(diff) > 0 {
		for _, d := range diff {
			m.say("  different: %s", d)
		}
		return nil, errors.New("the configs would not stay the same, so nothing was changed")
	}
	m.say("Same to the outside: all %d inbounds, with their ports, keys and clients.", n)
	if err := m.compareSubs(plan); err != nil {
		return nil, err
	}
	if len(plan.learned) > 0 { // once more from the start, with the addresses people have now
		m.addr = plan.learned
		if plan, _, err = m.look(""); err != nil {
			return nil, err
		}
		if err := m.compareSubs(plan); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

// compareSubs reads every subscription from 3x-ui and sets it beside the one
// Shabah would give out, while 3x-ui still runs.
func (m *Move3x) compareSubs(plan *movePlan) error {
	if len(plan.subs) == 0 {
		return nil
	}
	if err := database.InitDB(filepath.Join(m.dir(), "x-ui.db")); err != nil {
		return err
	}
	defer database.CloseDB()
	empty, off, sampled := 0, 0, 0
	what, hint := map[string]int{}, ""
	named, match, learned := 0, map[string]int{}, map[int]string{}
	for id := range plan.subs {
		body, err := plan.place.fetch(id)
		was, loose := plan.links(body)
		if err != nil || len(was) == 0 {
			delete(plan.subs, id) // a client that is off, for one
			empty++
			continue
		}
		plan.subs[id] = was
		links, err := m.Render(id, plan.place.host, move3xNames[0])
		if err != nil {
			return err
		}
		if named++; named <= 40 {
			theirs := namesOf(rawLinks(body))
			for _, model := range move3xNames {
				ours, _ := m.Render(id, plan.place.host, model)
				for name, n := range namesOf(ours) {
					match[model] += min(n, theirs[name])
				}
			}
		}
		now, _ := plan.links([]byte(strings.Join(links, "\n")))
		if sameLinks(was, now) {
			if loose && sampled < 3 { // at random on both sides, or always the same one in 3x-ui?
				sampled++
				theirs := choices(func() ([]byte, error) { return plan.place.fetch(id) })
				ours := choices(func() ([]byte, error) {
					l, err := m.Render(id, plan.place.host, move3xNames[0])
					return []byte(strings.Join(l, "\n")), err
				})
				for k, names := range theirs {
					if len(names) == 1 && len(ours[k]) > 1 {
						what["sni (always the same one in 3x-ui)"]++
					}
				}
			}
			continue
		}
		if plan.off[id] { // 3x-ui hands out configs that are off, Shabah does not
			extra := slices.DeleteFunc(slices.Clone(now), func(l map[string]string) bool {
				return slices.ContainsFunc(was, func(x map[string]string) bool { return maps.Equal(x, l) })
			})
			if len(extra) == 0 {
				if plan.subs[id] = now; len(now) == 0 {
					delete(plan.subs, id)
				}
				off++
				continue
			}
		}
		what[linkDiff(was, now)]++
		pairLinks(was, now, func(x, y map[string]string, diff []string) {
			if slices.Contains(diff, "sni") {
				hint = fmt.Sprintf("the server has %d names; the one of 3x-ui is among them: %v, the one of Shabah: %v", len(plan.snis[x["pbk"]]), x["sni"] == anyName || slices.Contains(plan.snis[x["pbk"]], x["sni"]), y["sni"] == anyName || slices.Contains(plan.snis[y["pbk"]], y["sni"]))
			}
		})
		learnAddresses(was, now, learned)
	}
	if len(what) > 0 && m.addr == nil && len(learned) > 0 {
		plan.learned = learned
		return nil
	}
	if len(what) > 0 {
		for w, n := range what {
			m.say("  %d subscriptions differ in: %s", n, w)
		}
		if hint != "" {
			m.say("  about sni: %s", hint)
		}
		return errors.New("the subscriptions would not stay the same, so nothing was changed")
	}
	if len(plan.subs) == 0 {
		return fmt.Errorf("the subscriptions of 3x-ui cannot be read on %s, so nothing was changed", plan.place.at)
	}
	plan.names = move3xNames[0]
	for _, model := range move3xNames {
		if match[model] > match[plan.names] {
			plan.names = model
		}
	}
	m.say("Same subscriptions: %d people get the same configs from the same address.", len(plan.subs))
	if empty > 0 {
		m.say("  %d more are empty in 3x-ui, too.", empty)
	}
	if off > 0 {
		m.say("  %d people have a config that is switched off; Shabah leaves it out of their subscription.", off)
	}
	return nil
}

// ownIsEmpty makes sure no work in Shabah is thrown away.
func (m *Move3x) ownIsEmpty() error {
	if LoadNodeIdentity() != nil {
		return errors.New("this Shabah belongs to a main panel; leave it first: shabah node leave")
	}
	own := config.GetDBPath()
	if _, err := os.Stat(own); err != nil {
		return nil
	}
	if err := database.InitDB(own); err != nil {
		return err
	}
	defer database.CloseDB()
	var ins, nodes int64
	if err := database.GetDB().Model(&model.Inbound{}).Count(&ins).Error; err != nil {
		return err
	}
	_ = database.GetDB().Model(&model.Node{}).Count(&nodes)
	if ins > 0 || nodes > 1 {
		return errors.New("this Shabah already has inbounds or servers of its own; only a fresh one can take over 3x-ui")
	}
	return nil
}

// Go stops 3x-ui and starts Shabah in its place. If anything is not as it was,
// 3x-ui runs again.
func (m *Move3x) Go(plan *movePlan) error {
	own := config.GetDBPath()
	keep := filepath.Join(m.dir(), "before")
	if err := os.MkdirAll(keep, 0o700); err != nil {
		return err
	}
	_ = systemctl("stop", m.Unit)
	start := time.Now()
	if err := systemctl("stop", m.OldUnit); err != nil {
		return errors.Join(err, m.back(keep))
	}
	// once more, now that nothing changes any longer: usage counts to the end
	_, _, err := m.look(plan.names)
	if err != nil {
		return errors.Join(err, m.back(keep))
	}
	err = func() error {
		if _, err := os.Stat(own); err == nil {
			if err := os.Rename(own, filepath.Join(keep, "x-ui.db")); err != nil {
				return err
			}
		}
		if err := os.Rename(filepath.Join(m.dir(), "x-ui.db"), own); err != nil {
			return err
		}
		if err := systemctl("start", m.Unit); err != nil {
			return err
		}
		want := append([]string{plan.web}, plan.ports...)
		if len(plan.subs) > 0 {
			want = append(want, plan.place.at)
		}
		for _, at := range want {
			for !answers(at) {
				if time.Since(start) > m.wait {
					return fmt.Errorf("nothing answers on %s", at)
				}
				time.Sleep(200 * time.Millisecond)
			}
		}
		m.say("Shabah runs. Clients were cut off for %.0f seconds.", time.Since(start).Seconds())
		for id, was := range plan.subs {
			body, err := plan.place.fetch(id)
			if err != nil {
				return fmt.Errorf("a subscription does not answer: %w", err)
			}
			now, _ := plan.links(body)
			if !sameLinks(was, now) {
				return fmt.Errorf("a subscription is not what it was (%s)", linkDiff(was, now))
			}
		}
		if len(plan.subs) > 0 {
			m.say("All %d subscriptions give the same configs at the same address.", len(plan.subs))
		}
		return nil
	}()
	if err != nil {
		m.say("Not as it was: %v. Going back to 3x-ui...", err)
		return errors.Join(err, m.back(keep))
	}
	_ = systemctl("disable", m.OldUnit)
	_ = systemctl("enable", m.Unit)
	if err := m.hold(); err != nil {
		m.say("  note: %v", err)
	}
	return nil
}

func answers(at string) bool {
	c, err := net.DialTimeout("tcp", at, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (m *Move3x) holdFile() string {
	return filepath.Join("/etc/systemd/system", m.OldUnit+".service.d", "shabah.conf")
}

// hold keeps 3x-ui from starting by itself, from a cron job of its own for one:
// both want the same ports. Back takes it away again.
func (m *Move3x) hold() error {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return nil
	}
	mark := filepath.Join(m.dir(), "moved")
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.holdFile()), 0o755); err != nil {
		return err
	}
	text := "# Shabah has taken over from 3x-ui; \"shabah move-3x back\" removes this\n[Unit]\nConditionPathExists=!" + mark + "\n"
	if err := os.WriteFile(m.holdFile(), []byte(text), 0o644); err != nil {
		return err
	}
	return systemctl("daemon-reload")
}

func (m *Move3x) release() {
	_ = os.Remove(filepath.Join(m.dir(), "moved"))
	if os.Remove(m.holdFile()) == nil {
		_ = os.Remove(filepath.Dir(m.holdFile())) // only if nothing else is in it
		_ = systemctl("daemon-reload")
	}
}

// Back puts 3x-ui in charge again.
func (m *Move3x) Back() error {
	if unitRuns(m.OldUnit) {
		return errors.New("3x-ui is running already; there is nothing to go back from")
	}
	if _, err := os.Stat(m.oldDB()); err != nil {
		return fmt.Errorf("3x-ui is no longer here: %w", err)
	}
	return m.back("")
}

func (m *Move3x) back(keep string) error {
	_ = systemctl("stop", m.Unit)
	own := config.GetDBPath()
	if keep != "" { // the move failed half way: Shabah is fresh again, for another try
		if _, err := os.Stat(filepath.Join(keep, "x-ui.db")); err == nil {
			_ = os.Rename(filepath.Join(keep, "x-ui.db"), own)
		}
	} else {
		_ = os.Rename(own, filepath.Join(m.dir(), "after-move.db"))
		if _, err := os.Stat(filepath.Join(m.dir(), "before", "x-ui.db")); err == nil {
			_ = os.Rename(filepath.Join(m.dir(), "before", "x-ui.db"), own)
		}
		_ = systemctl("disable", m.Unit)
	}
	m.release()
	_ = systemctl("enable", m.OldUnit)
	if err := systemctl("start", m.OldUnit); err != nil {
		return err
	}
	for range 50 {
		if unitRuns(m.OldUnit) {
			m.say("3x-ui is running again.")
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("3x-ui did not start; see: systemctl status " + m.OldUnit)
}
