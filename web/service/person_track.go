package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// What the panel knows about a person beyond the quota: the devices that
// fetched the subscription (apps describe the device in request headers), the
// addresses the configs were used from, and traffic per day. Sites people
// visit are not recorded. Everything older than personKeep is dropped.
const personKeep = 90 * 24 * time.Hour

// ---------- devices ----------

// DeviceRequest is what an app says about its device when it fetches a
// subscription. The x-* headers are a convention most apps share.
type DeviceRequest struct {
	HWID, OS, OSVersion, Model, AppVersion, UserAgent, IP string
}

// DeviceVerdict tells the subscription server what to answer.
type DeviceVerdict struct {
	Allowed     bool
	Blocked     bool // this device was blocked by the admin
	Full        bool // no slot left
	NeedsDevice bool // a limit is set and the app sent no device id
	Limit       int
}

func clean(v string, n int) string {
	v = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.TrimSpace(v))
	return truncateRunes(v, n)
}

// CheckDevice records the device behind a subscription request and decides
// whether it may have the configs. Trouble with the records never keeps
// somebody from their subscription, unless a limit or a block says so.
func (s *PersonService) CheckDevice(subID string, r DeviceRequest) DeviceVerdict {
	db := database.GetDB()
	var p model.Person
	if err := db.Where("sub_id = ?", subID).First(&p).Error; err != nil {
		// clients made through the API get their person when the page is next
		// opened; until then there is nothing to check against
		return DeviceVerdict{Allowed: true}
	}
	d := describeDevice(r)
	v := DeviceVerdict{Allowed: true, Limit: p.DeviceLimit}
	now := time.Now().Unix()
	err := db.Transaction(func(tx *gorm.DB) error {
		var known model.PersonDevice
		err := tx.Where("person_id = ? AND key = ?", p.Id, d.Key).First(&known).Error
		if errors.Is(err, gorm.ErrRecordNotFound) && !d.Exact { // recorded when its name was read differently
			err = tx.Where("person_id = ? AND user_agent = ? AND exact = ?", p.Id, d.UserAgent, false).First(&known).Error
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if known.Blocked {
			v.Allowed, v.Blocked = false, true
			return tx.Model(&known).Updates(map[string]any{"last_seen": now, "last_ip": r.IP}).Error
		}
		if p.DeviceLimit > 0 {
			if !d.Exact {
				v.Allowed, v.NeedsDevice = false, true
				return nil
			}
			if known.Id == 0 {
				var n int64
				if err := tx.Model(&model.PersonDevice{}).Where("person_id = ? AND exact = ? AND blocked = ?", p.Id, true, false).Count(&n).Error; err != nil {
					return err
				}
				if n >= int64(p.DeviceLimit) {
					v.Allowed, v.Full = false, true
					return nil
				}
			}
		}
		if known.Id == 0 {
			// someone changing headers on purpose must not fill the disk
			var n int64
			if err := tx.Model(&model.PersonDevice{}).Where("person_id = ?", p.Id).Count(&n).Error; err != nil || n >= 100 {
				return err
			}
			d.FirstSeen = now
		}
		d.Id, d.PersonId, d.LastSeen, d.LastIP, d.Fetches = known.Id, p.Id, now, r.IP, known.Fetches+1
		if known.Id != 0 {
			d.FirstSeen = known.FirstSeen
		}
		return tx.Save(&d).Error
	})
	if err != nil {
		logger.Warning("subscription device record: ", err)
	}
	return v
}

func describeDevice(r DeviceRequest) model.PersonDevice {
	ua := clean(r.UserAgent, 200)
	d := model.PersonDevice{UserAgent: ua, Model: clean(r.Model, 80), OS: clean(r.OS, 40), OSVersion: clean(r.OSVersion, 40)}
	app, os, osVer := parseUserAgent(ua)
	d.App = app
	if v := clean(r.AppVersion, 30); v != "" && !strings.Contains(app, v) {
		d.App = strings.TrimSpace(strings.SplitN(app, " ", 2)[0] + " " + v)
	}
	if d.OS == "" {
		d.OS = os
	}
	if d.OSVersion == "" {
		d.OSVersion = osVer
	}
	if name, ok := appleModels[d.Model]; ok {
		d.Model = name
	}
	if id := strings.TrimSpace(r.HWID); len(id) >= 6 && len(id) <= 512 {
		d.Exact = true
		d.Key = digest("hwid", id)
	} else {
		// without an id, one app on one kind of device counts as one
		d.Key = digest("app", strings.SplitN(d.App, " ", 2)[0], d.OS, d.Model)
	}
	return d
}

func digest(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:])
}

var (
	uaApp     = regexp.MustCompile(`^([A-Za-z][\w .+-]{0,30}?)/v?([\w.+-]{1,20})`)
	uaAndroid = regexp.MustCompile(`(?i)\bandroid[ /]?([\d.]*)`)
	uaIOS     = regexp.MustCompile(`(?i)(?:iphone os|cpu os|\bios)[ /]?([\d_.]*)`)
	uaBrowser = regexp.MustCompile(`(Edg|OPR|SamsungBrowser|Firefox|FxiOS|CriOS|Chrome|Version)/(\d+)`)
)

// parseUserAgent reads the app and, if it is there, the system.
func parseUserAgent(ua string) (app, os, osVersion string) {
	low := strings.ToLower(ua)
	// PassWall on OpenWrt routers asks as v2rayN unless told otherwise, with a
	// version v2rayN itself never had
	if low == "v2rayn/9.99" || low == "clash.meta/v9.99.99" {
		return "PassWall", "OpenWrt", ""
	}
	switch {
	case uaAndroid.MatchString(ua): // Hiddify writes it small
		os = "Android"
		if m := uaAndroid.FindStringSubmatch(ua); m != nil {
			osVersion = m[1]
		}
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"), uaIOS.MatchString(ua):
		os = "iOS"
		if m := uaIOS.FindStringSubmatch(ua); m != nil {
			osVersion = strings.ReplaceAll(m[1], "_", ".")
		}
	case strings.HasPrefix(low, "passwall"), strings.Contains(low, "openwrt"):
		os = "OpenWrt"
	case strings.Contains(low, "windows"):
		os = "Windows"
	case strings.Contains(low, "macintosh"), strings.Contains(low, "macos"), strings.Contains(low, "mac os"):
		os = "macOS"
	case strings.Contains(low, "darwin"):
		os = "Apple"
	case strings.Contains(low, "linux"):
		os = "Linux"
	case strings.HasPrefix(low, "v2rayng"), strings.HasPrefix(low, "nekobox"), strings.HasPrefix(low, "sfa/"):
		os = "Android"
	case strings.HasPrefix(low, "streisand"), strings.HasPrefix(low, "shadowrocket"), strings.HasPrefix(low, "sfi/"), strings.HasPrefix(low, "foxray"):
		os = "iOS"
	case strings.HasPrefix(low, "v2rayn"):
		os = "Windows"
	}
	if strings.HasPrefix(ua, "Mozilla/") {
		app = "Browser"
		if m := uaBrowser.FindStringSubmatch(ua); m != nil {
			names := map[string]string{"Edg": "Edge", "OPR": "Opera", "SamsungBrowser": "Samsung Internet", "FxiOS": "Firefox", "CriOS": "Chrome", "Version": "Safari"}
			app = m[1]
			if n, ok := names[m[1]]; ok {
				app = n
			}
			app += " " + m[2]
		}
		return
	}
	if m := uaApp.FindStringSubmatch(ua); m != nil {
		app = strings.TrimSpace(m[1]) + " " + m[2]
		if v, ok := strings.CutPrefix(app, "passwall2 "); ok {
			app = "PassWall2 " + v
		}
	} else {
		app = truncateRunes(ua, 30)
	}
	return
}

// apps on iPhones report the hardware name
var appleModels = map[string]string{
	"iPhone11,2": "iPhone XS", "iPhone11,4": "iPhone XS Max", "iPhone11,6": "iPhone XS Max", "iPhone11,8": "iPhone XR",
	"iPhone12,1": "iPhone 11", "iPhone12,3": "iPhone 11 Pro", "iPhone12,5": "iPhone 11 Pro Max", "iPhone12,8": "iPhone SE (2nd gen)",
	"iPhone13,1": "iPhone 12 mini", "iPhone13,2": "iPhone 12", "iPhone13,3": "iPhone 12 Pro", "iPhone13,4": "iPhone 12 Pro Max",
	"iPhone14,2": "iPhone 13 Pro", "iPhone14,3": "iPhone 13 Pro Max", "iPhone14,4": "iPhone 13 mini", "iPhone14,5": "iPhone 13", "iPhone14,6": "iPhone SE (3rd gen)",
	"iPhone14,7": "iPhone 14", "iPhone14,8": "iPhone 14 Plus", "iPhone15,2": "iPhone 14 Pro", "iPhone15,3": "iPhone 14 Pro Max",
	"iPhone15,4": "iPhone 15", "iPhone15,5": "iPhone 15 Plus", "iPhone16,1": "iPhone 15 Pro", "iPhone16,2": "iPhone 15 Pro Max",
	"iPhone17,1": "iPhone 16 Pro", "iPhone17,2": "iPhone 16 Pro Max", "iPhone17,3": "iPhone 16", "iPhone17,4": "iPhone 16 Plus", "iPhone17,5": "iPhone 16e",
	"iPhone18,1": "iPhone 17 Pro", "iPhone18,2": "iPhone 17 Pro Max", "iPhone18,3": "iPhone 17", "iPhone18,4": "iPhone Air",
}

// Unblocked says what a device needs after it was let in again.
type Unblocked int

const (
	UnblockedPlain  Unblocked = iota // its configs were never cut
	UnblockedBack                    // the configs on it work again
	UnblockedUpdate                  // it has to update the subscription first
)

// BlockDevice refuses a device. One that already has the configs keeps them
// until the keys change; newKeys does that right away, and the person's other
// devices follow with their next subscription update.
func (s *PersonService) BlockDevice(person, device int, newKeys bool) (bool, error) {
	personMu.Lock()
	defer personMu.Unlock()
	db := database.GetDB()
	var d model.PersonDevice
	if db.Where("id = ? AND person_id = ?", device, person).First(&d).Error != nil {
		return false, ErrPersonUnknown
	}
	if err := db.Model(&d).Updates(map[string]any{"blocked": true, "undo": ""}).Error; err != nil || !newKeys {
		return false, err
	}
	restart, was, err := s.newKeys(person)
	if was != nil {
		b, _ := json.Marshal(was)
		err = errors.Join(err, db.Model(&d).Update("undo", string(b)).Error)
	}
	return restart, err
}

// UnblockDevice lets a device in again. The configs still on it work at once,
// because the keys go back to what they were, unless somebody has started to
// use the new ones: then it has to update its subscription.
func (s *PersonService) UnblockDevice(person, device int) (restart bool, after Unblocked, err error) {
	personMu.Lock()
	defer personMu.Unlock()
	db := database.GetDB()
	var d model.PersonDevice
	if db.Where("id = ? AND person_id = ?", device, person).First(&d).Error != nil {
		return false, UnblockedPlain, ErrPersonUnknown
	}
	undo := d.Undo // the update below also empties it in d
	if err := db.Model(&d).Updates(map[string]any{"blocked": false, "undo": ""}).Error; err != nil {
		return false, UnblockedPlain, err
	}
	was := replacedKeys{}
	if undo == "" || json.Unmarshal([]byte(undo), &was) != nil {
		return false, UnblockedPlain, nil
	}
	var others int64
	if err := db.Model(&model.PersonDevice{}).Where("person_id = ? AND id <> ? AND blocked = ? AND last_seen >= ?", person, device, false, was.At).Count(&others).Error; err != nil {
		return false, UnblockedUpdate, err
	}
	var p model.Person
	if err := db.First(&p, person).Error; err != nil {
		return false, UnblockedUpdate, err
	}
	// a minute and a half: the last word about the connections that were cut
	if others > 0 || p.LastOnline > was.At+90 {
		return false, UnblockedUpdate, nil
	}
	restart, done, err := s.oldKeys(person, &was)
	if !done || d.LastSeen >= was.At { // it asked meanwhile, and got a notice in place of its configs
		return restart, UnblockedUpdate, err
	}
	return restart, UnblockedBack, err
}

// ForgetDevice frees the slot of a device that is not used any more.
func (s *PersonService) ForgetDevice(person, device int) error {
	return database.GetDB().Where("id = ? AND person_id = ?", device, person).Delete(&model.PersonDevice{}).Error
}

// ---------- addresses ----------

var (
	seenMu   sync.Mutex
	seenIPs  = map[string]int64{} // "person ip" -> last written
	seenLast = map[int]int64{}
)

// trackOnline remembers the addresses in use, once a minute each.
func trackOnline(users []xray.OnlineUserInfo, now time.Time) {
	db := database.GetDB()
	if db == nil || len(users) == 0 {
		return
	}
	seenMu.Lock()
	defer seenMu.Unlock()
	type hit struct{ email, ip string }
	var hits []hit
	emails := map[string]bool{}
	for _, u := range users {
		for ip := range u.IPs {
			if now.Unix()-seenIPs[u.Email+" "+ip] >= 60 {
				hits = append(hits, hit{u.Email, ip})
				emails[u.Email] = true
			}
		}
	}
	if len(hits) == 0 {
		return
	}
	if len(seenIPs) > 20000 {
		seenIPs = map[string]int64{}
	}
	list := make([]string, 0, len(emails))
	for e := range emails {
		list = append(list, e)
	}
	owner := map[string]int{}
	for i := 0; i < len(list); i += safeBatchSize {
		var rows []xray.ClientTraffic
		if db.Select("email, person_id").Where("email IN ? AND person_id > 0", list[i:min(i+safeBatchSize, len(list))]).Find(&rows).Error != nil {
			return
		}
		for _, r := range rows {
			owner[r.Email] = r.PersonId
		}
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		for _, h := range hits {
			seenIPs[h.email+" "+h.ip] = now.Unix()
			id := owner[h.email]
			if id == 0 {
				continue
			}
			row := model.PersonIP{PersonId: id, IP: h.ip, Email: h.email, FirstSeen: now.Unix(), LastSeen: now.Unix()}
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "person_id"}, {Name: "ip"}},
				DoUpdates: clause.AssignmentColumns([]string{"last_seen", "email"})}).Create(&row).Error; err != nil {
				return err
			}
			if now.Unix()-seenLast[id] >= 60 {
				seenLast[id] = now.Unix()
				if err := tx.Model(&model.Person{}).Where("id = ?", id).Update("last_online", now.Unix()).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		logger.Debug("address records: ", err)
	}
}

// BlockIP keeps a person's configs from being used from an address. Others
// behind the same address (mobile networks share them) are not affected.
func (s *PersonService) BlockIP(person, id int, block bool) (bool, error) {
	res := database.GetDB().Model(&model.PersonIP{}).Where("id = ? AND person_id = ?", id, person).Update("blocked", block)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, ErrPersonUnknown
	}
	return true, nil // routing rules are part of the core's config
}

const blockTag = "shabah-block"

// clientRules puts what only concerns some clients in front of all other
// rules: addresses they may not come from, and sites that are kept from them.
func clientRules(cfg *xray.Config, routing json_util.RawMessage) json_util.RawMessage {
	r := map[string]any{}
	if json.Unmarshal(routing, &r) != nil {
		return routing
	}
	if script, _ := r["script"].(string); script != "" {
		return routing // a script decides alone; rules next to it are refused
	}
	rules := blockedIPRules()
	outs := filterOutbounds()
	if len(rules) > 0 && len(outs) == 0 {
		outs = append(outs, blockOutbound())
	}
	rules = append(rules, filterRules()...)
	cfg.OutboundConfigs = append(cfg.OutboundConfigs, outs...)
	if len(rules) == 0 {
		return routing
	}
	old, _ := r["rules"].([]any)
	r["rules"] = append(rules, old...)
	b, err := json.Marshal(r)
	if err != nil {
		return routing
	}
	return b
}

func blockOutbound() xray.OutboundConfig {
	return xray.OutboundConfig{Protocol: "blackhole", Tag: blockTag, Settings: json_util.RawMessage("{}")}
}

// blockedIPRules is one rule per person with blocked addresses.
func blockedIPRules() []any {
	db := database.GetDB()
	var ips []model.PersonIP
	if db.Where("blocked = ?", true).Order("person_id, id").Find(&ips).Error != nil {
		return nil
	}
	by := map[int][]string{}
	order := []int{}
	for _, ip := range ips {
		if net.ParseIP(ip.IP) == nil {
			continue
		}
		if by[ip.PersonId] == nil {
			order = append(order, ip.PersonId)
		}
		by[ip.PersonId] = append(by[ip.PersonId], ip.IP)
		if s := standInFor(ip.IP); s != "" { // the same address, behind an entry server
			by[ip.PersonId] = append(by[ip.PersonId], s)
		}
	}
	rules := []any{}
	for _, id := range order {
		var emails []string
		db.Model(&xray.ClientTraffic{}).Where("person_id = ?", id).Pluck("email", &emails)
		if len(emails) > 0 {
			rules = append(rules, map[string]any{"type": "field", "user": emails, "source": by[id], "outboundTag": blockTag})
		}
	}
	return rules
}

// ---------- traffic per day ----------

func localDay(t time.Time) string {
	if loc, err := (&SettingService{}).GetTimeLocation(); err == nil {
		t = t.In(loc)
	}
	return t.Format("2006-01-02")
}

func addPersonDays(tx *gorm.DB, rows []*xray.ClientTraffic, traffics []*xray.ClientTraffic) {
	owner := map[string]int{}
	for _, r := range rows {
		if r.PersonId > 0 {
			owner[r.Email] = r.PersonId
		}
	}
	sum := map[int]*model.PersonDay{}
	for _, t := range traffics {
		id := owner[t.Email]
		if id == 0 || t.Up+t.Down == 0 {
			continue
		}
		if sum[id] == nil {
			sum[id] = &model.PersonDay{PersonId: id}
		}
		sum[id].Up += t.Up
		sum[id].Down += t.Down
	}
	if len(sum) == 0 {
		return
	}
	day := localDay(time.Now())
	for _, d := range sum {
		d.Day = day
		if err := tx.Exec(`INSERT INTO person_days (person_id, day, up, down) VALUES (?, ?, ?, ?)
			ON CONFLICT(person_id, day) DO UPDATE SET up = up + excluded.up, down = down + excluded.down`, d.PersonId, d.Day, d.Up, d.Down).Error; err != nil {
			logger.Debug("daily traffic: ", err)
			return
		}
	}
}

// CleanupPeopleRecords drops what is older than personKeep. Blocks stay.
func CleanupPeopleRecords() {
	db := database.GetDB()
	old := time.Now().Add(-personKeep)
	db.Where("last_seen < ? AND blocked = ?", old.Unix(), false).Delete(&model.PersonIP{})
	db.Where("last_seen < ? AND blocked = ?", old.Unix(), false).Delete(&model.PersonDevice{})
	db.Where("day < ?", old.Format("2006-01-02")).Delete(&model.PersonDay{})
}

// ---------- details of one person ----------

type PersonDetails struct {
	Devices []model.PersonDevice `json:"devices"`
	IPs     []PersonIPView       `json:"ips"`
	Days    []model.PersonDay    `json:"days"`
	Today   string               `json:"today"`
}

type PersonIPView struct {
	model.PersonIP
	Via string `json:"via"` // one of our own servers passed the traffic on
}

func (s *PersonService) Details(id int) (*PersonDetails, error) {
	db := database.GetDB()
	if err := db.First(&model.Person{}, id).Error; err != nil {
		return nil, ErrPersonUnknown
	}
	d := &PersonDetails{Devices: []model.PersonDevice{}, IPs: []PersonIPView{}, Days: []model.PersonDay{}, Today: localDay(time.Now())}
	if err := db.Where("person_id = ?", id).Order("blocked, last_seen desc").Find(&d.Devices).Error; err != nil {
		return nil, err
	}
	var ips []model.PersonIP
	if err := db.Where("person_id = ?", id).Order("last_seen desc").Limit(100).Find(&ips).Error; err != nil {
		return nil, err
	}
	own := ownServers()
	lookupNets(ips, own)
	newest := int64(0) // of the addresses that are the person's own
	for _, ip := range ips {
		if own(ip.IP) == "" {
			newest = max(newest, ip.LastSeen)
		}
	}
	for _, ip := range ips {
		via := own(ip.IP)
		if via != "" && !ip.Blocked && ip.LastSeen < newest {
			continue // from before our servers told whose connections they pass on
		}
		d.IPs = append(d.IPs, PersonIPView{ip, via})
	}
	from := time.Now().Add(-30 * 24 * time.Hour).Format("2006-01-02")
	err := db.Where("person_id = ? AND day >= ?", id, from).Order("day").Find(&d.Days).Error
	return d, err
}

// Forget erases what was recorded about a person; blocks stay in force.
func (s *PersonService) Forget(id int) error {
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		return errors.Join(
			tx.Where("person_id = ? AND blocked = ?", id, false).Delete(&model.PersonDevice{}).Error,
			tx.Where("person_id = ? AND blocked = ?", id, false).Delete(&model.PersonIP{}).Error,
			tx.Where("person_id = ?", id).Delete(&model.PersonDay{}).Error,
			tx.Model(&model.Person{}).Where("id = ?", id).Update("last_online", 0).Error)
	})
}

// ownServers names our own servers: behind a route, the exit sees the entry
// server's address instead of the person's.
func ownServers() func(ip string) string {
	db := database.GetDB()
	var nodes []model.Node
	db.Where("status <> ?", "revoked").Find(&nodes)
	names := map[string]string{}
	byID := map[int]string{}
	for i := range nodes {
		n := &nodes[i]
		byID[n.Id] = n.Name
		for _, a := range []string{n.Address, n.PublicIP, n.Endpoint} {
			if a != "" {
				names[a] = n.Name
			}
		}
	}
	var pairs []model.TunnelPair
	db.Find(&pairs)
	for _, p := range pairs {
		if e, x, err := pairAddrs(p.Net); err == nil && byID[p.EntryNode] != "" {
			// over GRE it is the entry's end that is seen, over the other ways our own
			names[e], names[x] = byID[p.EntryNode], byID[p.EntryNode]
		}
	}
	return func(ip string) string { return names[ip] }
}

// ---------- which network an address belongs to ----------

var (
	netMu     sync.Mutex
	netCache  = map[string][2]string{} // /24 -> operator, country
	lookupTXT = func(ctx context.Context, name string) ([]string, error) {
		return net.DefaultResolver.LookupTXT(ctx, name)
	}
)

// networkOf asks Team Cymru's DNS which network announces an address. Only the
// first three numbers are sent, never the whole address.
func networkOf(ctx context.Context, ip string) (asn, name, country, prefix string) {
	addr := net.ParseIP(ip)
	if addr == nil || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() {
		return
	}
	q := ""
	if v4 := addr.To4(); v4 != nil {
		q = strings.Join([]string{"0", itoa(v4[2]), itoa(v4[1]), itoa(v4[0])}, ".") + ".origin.asn.cymru.com"
	} else {
		for i := 5; i >= 0; i-- { // the first three groups
			q += strconv.FormatInt(int64(addr[i]&15), 16) + "." + strconv.FormatInt(int64(addr[i]>>4), 16) + "."
		}
		q += "origin6.asn.cymru.com"
	}
	txt, err := lookupTXT(ctx, q)
	if err != nil || len(txt) == 0 {
		return
	}
	f := splitBar(txt[0])
	if len(f) < 3 {
		return
	}
	asn = strings.Fields(f[0] + " ")[0]
	prefix, country = f[1], f[2]
	if txt, err = lookupTXT(ctx, "AS"+asn+".asn.cymru.com"); err == nil && len(txt) > 0 {
		if g := splitBar(txt[0]); len(g) >= 5 {
			name = g[4]
			// "MCCI-AS Mobile Communication Company of Iran PLC, IR"
			if i := strings.LastIndex(name, ","); i > 0 {
				name = name[:i]
			}
		}
	}
	if known, ok := operatorNames[asn]; ok {
		name = known
	}
	return
}

func itoa(b byte) string { return strconv.Itoa(int(b)) }

func splitBar(v string) []string {
	f := strings.Split(v, "|")
	for i := range f {
		f[i] = strings.TrimSpace(f[i])
	}
	return f
}

// the names people know the operators by
var operatorNames = map[string]string{
	"197207": "MCI (Hamrah-e Aval)", "44244": "Irancell", "57218": "RighTel", "58224": "TCI (Mokhaberat)", "12880": "TCI (Mokhaberat)",
	"31549": "Shatel", "43754": "Asiatech", "16322": "Pars Online", "50810": "MobinNet", "42337": "Respina", "56402": "HiWEB",
	"49666": "TIC (Zirsakht)", "48159": "TIC (Zirsakht)", "49100": "Pishgaman", "39501": "Sabanet", "25124": "DATAK", "24940": "Hetzner", "213230": "Hetzner", "16276": "OVH", "13335": "Cloudflare",
}

func lookupNets(ips []model.PersonIP, own func(string) string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range ips {
		ip := &ips[i]
		v4 := net.ParseIP(ip.IP).To4()
		if ip.Net != "" || v4 == nil || own(ip.IP) != "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			key := v4.Mask(net.CIDRMask(24, 32)).String()
			netMu.Lock()
			hit, ok := netCache[key]
			netMu.Unlock()
			if !ok {
				_, name, country, _ := networkOf(ctx, ip.IP)
				if name == "" {
					return
				}
				hit = [2]string{clean(name, 60), clean(country, 2)}
				netMu.Lock()
				if len(netCache) > 5000 {
					netCache = map[string][2]string{}
				}
				netCache[key] = hit
				netMu.Unlock()
			}
			ip.Net, ip.Country = hit[0], hit[1]
			database.GetDB().Model(&model.PersonIP{}).Where("id = ?", ip.Id).Updates(map[string]any{"net": ip.Net, "country": ip.Country})
		}()
	}
	wg.Wait()
}
