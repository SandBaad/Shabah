package service

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
)

// PersonService manages users as people: one name, one quota and one
// subscription for whichever inbounds the admin picks. Behind it, every chosen
// inbound holds an ordinary client with the person's subscription id.
type PersonService struct {
	inboundService InboundService
}

// personMu keeps edits of people and their configs one after the other.
var personMu sync.Mutex

type PersonConfig struct {
	InboundId int    `json:"inboundId"`
	Email     string `json:"email"`
	Enable    bool   `json:"enable"` // as set by the admin
	Active    bool   `json:"active"` // not out of quota or time
	Up        int64  `json:"up"`
	Down      int64  `json:"down"`
	Total     int64  `json:"total"`
	Expiry    int64  `json:"expiry"`
}

type PersonView struct {
	model.Person
	Configs []PersonConfig `json:"configs"`
	Up      int64          `json:"up"`
	Down    int64          `json:"down"`
	Active  bool           `json:"active"`
	Devices int            `json:"devices"`
	TakenIn []int          `json:"takenIn"` // inbounds where the keys from before can come back
}

// PersonInput is the form for adding or editing a person.
type PersonInput struct {
	Id          int    `json:"id"`
	Name        string `json:"name"`
	Enable      bool   `json:"enable"`
	Total       int64  `json:"total"`
	ExpiryTime  int64  `json:"expiryTime"`
	Reset       int    `json:"reset"`
	LimitIP     uint16 `json:"limitIp"`
	DeviceLimit int    `json:"deviceLimit"`
	TgID        string `json:"tgId"`
	SubID       string `json:"subId"`
	Note        string `json:"note"`
	Group       string `json:"group"`
	UUID        string `json:"uuid"`
	Password    string `json:"password"`
	Inbounds    []int  `json:"inbounds"`
	Count       int    `json:"count"` // more than 1: name-1, name-2, ...
	Ads         *bool  `json:"ads"`   // the site filters; nil leaves them as they are
	Adult       *bool  `json:"adult"`
	Used        *int64 `json:"used"`      // correct what was used so far; nil leaves it as it is
	FreshKeys   bool   `json:"freshKeys"` // configs that are given back get new keys, not the ones from before
}

var (
	ErrPersonName     = errors.New("choose a name without spaces or the characters / \\ ? % # : , ; \" ' < >")
	ErrPersonExists   = errors.New("this name is already used")
	ErrPersonUnknown  = errors.New("this client no longer exists")
	ErrPersonSub      = errors.New("the subscription id needs 4 to 64 letters, digits, - or _, and must not be used by someone else")
	ErrPersonUUID     = errors.New("the ID is not a valid UUID")
	ErrPersonPassword = errors.New("the password needs 6 to 128 characters without spaces")

	subIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
	uuidPattern  = regexp.MustCompile(`^[0-9a-fA-F]{8}-([0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$`)
)

func randomFrom(alphabet string, n int) string {
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic(err) // no randomness: nothing here may continue
		}
		b[i] = alphabet[k.Int64()]
	}
	return string(b)
}

func randomToken(n int) string { return randomFrom("abcdefghijklmnopqrstuvwxyz0123456789", n) }

func randomUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func validPersonName(name string) bool {
	if name == "" || len([]rune(name)) > 48 {
		return false
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`/\?%#:,;"'<>&`, r) {
			return false
		}
	}
	return true
}

// multiUser reports whether an inbound can hold clients of its own.
func multiUser(in *model.Inbound, settings map[string]any) bool {
	switch in.Protocol {
	case model.VLESS, model.VMess, model.Trojan, model.Hysteria, model.Masque, model.Wireguard:
		return true
	case model.Shadowsocks:
		method, _ := settings["method"].(string)
		return !strings.EqualFold(method, "2022-blake3-chacha20-poly1305")
	}
	return false
}

func rawClients(settings map[string]any) []map[string]any {
	list, _ := settings["clients"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		if m, ok := c.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// clientKey is what the inbound's client calls name a client by.
func clientKey(protocol model.Protocol, c map[string]any) string {
	key := "id"
	switch protocol {
	case model.Trojan:
		key = "password"
	case model.Hysteria:
		key = "auth"
	case model.Shadowsocks, model.Wireguard, model.Masque:
		key = "email"
	}
	v, _ := c[key].(string)
	return v
}

func str(c map[string]any, key string) string { v, _ := c[key].(string); return v }

func num(c map[string]any, key string) int64 {
	switch v := c[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}

// member is one client in one inbound.
type member struct {
	in   *model.Inbound
	raw  map[string]any
	stat *xray.ClientTraffic // what it used; nil if nothing is known
}

// load reads all inbounds and groups their clients by subscription id.
func (s *PersonService) load() ([]*model.Inbound, map[int]map[string]any, map[string][]member, error) {
	inbounds, err := s.inboundService.GetAllInbounds()
	if err != nil {
		return nil, nil, nil, err
	}
	settings := map[int]map[string]any{}
	members := map[string][]member{}
	for _, in := range inbounds {
		set := map[string]any{}
		if json.Unmarshal([]byte(in.Settings), &set) != nil || !multiUser(in, set) {
			continue
		}
		settings[in.Id] = set
		stats := make(map[string]*xray.ClientTraffic, len(in.ClientStats))
		for i := range in.ClientStats {
			stats[in.ClientStats[i].Email] = &in.ClientStats[i]
		}
		for _, c := range rawClients(set) {
			if email := str(c, "email"); email != "" {
				members[str(c, "subId")] = append(members[str(c, "subId")], member{in, c, stats[email]})
			}
		}
	}
	return inbounds, settings, members, nil
}

// adopt gives every client that has no person yet one, so clients from before,
// from the API or from an imported inbound show up too. Nothing a user has
// installed changes: only a missing subscription id is filled in.
func (s *PersonService) adopt() error {
	inbounds, settings, members, err := s.load()
	if err != nil {
		return err
	}
	db := s.conn()
	if len(members[""]) > 0 {
		for _, in := range inbounds {
			changed := false
			for _, c := range rawClients(settings[in.Id]) {
				if str(c, "subId") == "" && str(c, "email") != "" {
					c["subId"] = randomToken(16)
					changed = true
				}
			}
			if changed {
				b, _ := json.MarshalIndent(settings[in.Id], "", "  ")
				if err := db.Model(&model.Inbound{}).Where("id = ?", in.Id).Update("settings", string(b)).Error; err != nil {
					return err
				}
			}
		}
		if _, _, members, err = s.load(); err != nil {
			return err
		}
	}
	var people []model.Person
	if err := db.Find(&people).Error; err != nil {
		return err
	}
	bySub, names := map[string]*model.Person{}, map[string]bool{}
	for i := range people {
		bySub[people[i].SubID] = &people[i]
		names[strings.ToLower(people[i].Name)] = true
	}
	subs := make([]string, 0, len(members))
	for sub := range members {
		subs = append(subs, sub)
	}
	sort.Strings(subs)
	for _, sub := range subs {
		ms := members[sub]
		if bySub[sub] == nil {
			p := personFrom(sub, ms)
			base := p.Name
			for n := 2; names[strings.ToLower(p.Name)]; n++ {
				p.Name = base + "-" + strconv.Itoa(n)
			}
			if err := db.Create(p).Error; err != nil {
				return err
			}
			names[strings.ToLower(p.Name)] = true
			bySub[sub] = p
		}
		emails := []string{}
		for _, m := range ms {
			if st := m.stat; st != nil {
				if st.PersonId != bySub[sub].Id {
					emails = append(emails, st.Email)
				}
			}
		}
		if len(emails) > 0 {
			if err := db.Model(&xray.ClientTraffic{}).Where("email IN ?", emails).Update("person_id", bySub[sub].Id).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// personFrom describes the clients that already share a subscription id.
func personFrom(sub string, ms []member) *model.Person {
	p := &model.Person{SubID: sub, Shared: true, CreatedAt: time.Now().Unix()}
	first := ms[0].raw
	p.Total, p.ExpiryTime, p.Reset = num(first, "totalGB"), num(first, "expiryTime"), int(num(first, "reset"))
	p.LimitIP, p.TgID = uint16(num(first, "limitIp")), str(first, "tgId")
	for _, m := range ms {
		c := m.raw
		if email := str(c, "email"); p.Name == "" || len(email) < len(p.Name) {
			p.Name = email
		}
		if on, ok := c["enable"].(bool); !ok || on {
			p.Enable = true
		}
		// separate limits stay separate until the admin saves the person
		if len(ms) > 1 && (num(c, "totalGB") > 0 || num(c, "expiryTime") != p.ExpiryTime) {
			p.Shared = false
		}
		if id := str(c, "id"); p.UUID == "" && uuidPattern.MatchString(id) {
			p.UUID = id
		}
		for _, k := range []string{"password", "auth", "pass"} {
			if v := str(c, k); p.Password == "" && v != "" && m.in.Protocol != model.Shadowsocks {
				p.Password = v
			}
		}
	}
	if p.UUID == "" {
		p.UUID = randomUUID()
	}
	if p.Password == "" {
		p.Password = randomToken(18)
	}
	return p
}

// List returns everyone with the configs they may use.
func (s *PersonService) List() ([]PersonView, error) {
	personMu.Lock()
	defer personMu.Unlock()
	return s.views()
}

func (s *PersonService) views() ([]PersonView, error) {
	if err := s.adopt(); err != nil {
		return nil, err
	}
	_, _, members, err := s.load()
	if err != nil {
		return nil, err
	}
	var people []model.Person
	db := s.conn()
	if err := db.Order("id desc").Find(&people).Error; err != nil {
		return nil, err
	}
	var devices []struct{ PersonId, N int }
	db.Model(&model.PersonDevice{}).Select("person_id, count(*) as n").Where("blocked = ?", false).Group("person_id").Scan(&devices)
	count := map[int]int{}
	for _, d := range devices {
		count[d.PersonId] = d.N
	}
	out := make([]PersonView, 0, len(people))
	for _, p := range people {
		v := PersonView{Person: p, Configs: []PersonConfig{}, Active: true, Devices: count[p.Id]}
		out = append(out, withConfigs(v, members[p.SubID]))
	}
	return out, nil
}

func withConfigs(v PersonView, ms []member) PersonView {
	allOut := len(ms) > 0
	v.Up, v.Down = v.KeptUp, v.KeptDown
	v.TakenIn = []int{}
	if v.Taken != "" {
		taken := map[int]json.RawMessage{}
		_ = json.Unmarshal([]byte(v.Taken), &taken)
		v.TakenIn = slices.Sorted(maps.Keys(taken))
	}
	for _, m := range ms {
		on, ok := m.raw["enable"].(bool)
		c := PersonConfig{InboundId: m.in.Id, Email: str(m.raw, "email"), Enable: on || !ok, Active: true,
			Total: num(m.raw, "totalGB"), Expiry: num(m.raw, "expiryTime")}
		if m.stat != nil {
			c.Up, c.Down = m.stat.Up, m.stat.Down
			c.Active = m.stat.Enable || !c.Enable
		}
		if c.Active {
			allOut = false
		}
		v.Up += c.Up
		v.Down += c.Down
		v.Configs = append(v.Configs, c)
	}
	v.Active = !allOut
	if v.Shared && (v.Total > 0 && v.Up+v.Down >= v.Total || v.ExpiryTime > 0 && v.ExpiryTime <= time.Now().UnixMilli()) {
		v.Active = false
	}
	return v
}

// Save adds or edits a person and makes the chosen inbounds match.
func (s *PersonService) Save(in PersonInput) (needRestart bool, ids []int, err error) {
	personMu.Lock()
	defer personMu.Unlock()
	in.Name = strings.TrimSpace(in.Name)
	if in.Id == 0 && in.Count > 1 {
		if in.Count > 200 {
			in.Count = 200
		}
		base := in.Name
		in.SubID, in.UUID, in.Password = "", "", "" // everyone gets their own
		next := 1
		for i := 0; i < in.Count; i++ {
			for ; s.nameTaken(fmt.Sprintf("%s-%d", base, next), 0); next++ {
			}
			in.Name = fmt.Sprintf("%s-%d", base, next)
			r, id, err := s.save(in)
			needRestart = needRestart || r
			if err != nil {
				return needRestart, ids, err
			}
			ids = append(ids, id)
		}
		return needRestart, ids, nil
	}
	r, id, err := s.save(in)
	return r, []int{id}, err
}

func (s *PersonService) nameTaken(name string, except int) bool {
	var n int64
	s.conn().Model(&model.Person{}).Where("lower(name) = ? AND id <> ?", strings.ToLower(name), except).Count(&n)
	return n > 0
}

// save changes everything the form says or, with an error, nothing.
func (s *PersonService) save(in PersonInput) (restart bool, id int, err error) {
	restart, err = s.write(func(w *PersonService) (err error) {
		id, err = w.saveAll(in)
		return err
	})
	if err != nil {
		return false, in.Id, err
	}
	if in.Ads != nil {
		_ = AdFilter.Set(id, *in.Ads)
	}
	if in.Adult != nil {
		_ = AdultFilter.Set(id, *in.Adult)
	}
	return restart, id, nil
}

// saveAll is for inside of write.
func (s *PersonService) saveAll(in PersonInput) (int, error) {
	db := s.conn()
	if err := s.adopt(); err != nil {
		return 0, err
	}
	var old model.Person
	if in.Id > 0 {
		if err := db.First(&old, in.Id).Error; err != nil {
			return 0, ErrPersonUnknown
		}
	}
	if !validPersonName(in.Name) {
		return 0, ErrPersonName
	}
	if s.nameTaken(in.Name, in.Id) {
		return 0, ErrPersonExists
	}
	in.SubID, in.UUID, in.Password = strings.TrimSpace(in.SubID), strings.TrimSpace(in.UUID), strings.TrimSpace(in.Password)
	if in.SubID == "" {
		in.SubID = randomToken(16)
	}
	if in.UUID == "" {
		in.UUID = randomUUID()
	}
	if in.Password == "" {
		in.Password = randomToken(18)
	}
	if in.UUID != old.UUID && !uuidPattern.MatchString(in.UUID) {
		return 0, ErrPersonUUID
	}
	if in.Password != old.Password && (len(in.Password) < 6 || len(in.Password) > 128 || strings.ContainsAny(in.Password, " \t\r\n\"\\")) {
		return 0, ErrPersonPassword
	}
	if in.SubID != old.SubID {
		var n int64
		db.Model(&model.Person{}).Where("sub_id = ? AND id <> ?", in.SubID, in.Id).Count(&n)
		if n > 0 || !subIDPattern.MatchString(in.SubID) {
			return 0, ErrPersonSub
		}
	}
	p := old
	p.Name, p.Enable, p.Total, p.ExpiryTime, p.Reset = in.Name, in.Enable, max(in.Total, 0), in.ExpiryTime, max(in.Reset, 0)
	p.LimitIP, p.DeviceLimit, p.TgID, p.Note = in.LimitIP, max(in.DeviceLimit, 0), strings.TrimSpace(in.TgID), truncateRunes(strings.TrimSpace(in.Note), 200)
	p.Group = cleanGroup(in.Group)
	p.SubID, p.UUID, p.Password, p.Shared, p.Fresh = in.SubID, in.UUID, in.Password, true, in.FreshKeys
	if p.CreatedAt == 0 {
		p.CreatedAt = time.Now().Unix()
	}
	_, settings, members, err := s.load()
	if err != nil {
		return 0, err
	}
	if err := db.Save(&p).Error; err != nil {
		return 0, err
	}
	var mine []member
	if in.Id > 0 {
		mine = members[old.SubID]
	}
	err = s.apply(&old, &p, mine, in.Inbounds, settings)
	if err == nil {
		err = s.adopt() // ties the new clients' traffic to the person
	}
	if err == nil && in.Used != nil && in.Id > 0 {
		err = s.setUsed(p.Id, max(*in.Used, 0))
	}
	return p.Id, err
}

// apply makes the clients in the inbounds match the person. want nil keeps
// the present choice of inbounds. It is for inside of write.
func (s *PersonService) apply(old, p *model.Person, mine []member, want []int, settings map[int]map[string]any) error {
	var errs []error
	note := func(_ bool, err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	chosen := map[int]bool{}
	for _, id := range want {
		chosen[id] = true
	}
	have := map[int]bool{}
	taken := map[int]map[string]any{}
	if old.Taken != "" && p.UUID == old.UUID && p.Password == old.Password { // else the old keys are not wanted any more
		_ = json.Unmarshal([]byte(old.Taken), &taken)
	}
	for _, m := range mine {
		if want != nil && !chosen[m.in.Id] {
			taken[m.in.Id] = m.raw
			note(s.inboundService.DelInboundClient(m.in.Id, clientKey(m.in.Protocol, m.raw)))
			continue
		}
		have[m.in.Id] = true
		next := map[string]any{}
		for k, v := range m.raw {
			next[k] = v
		}
		if p.Name != old.Name && strings.HasPrefix(str(next, "email"), old.Name) {
			email := p.Name + strings.TrimPrefix(str(next, "email"), old.Name)
			if !s.emailTaken(email) {
				next["email"] = email
			}
		}
		setLimits(next, p)
		if p.Enable != old.Enable {
			next["enable"] = p.Enable
		}
		if p.UUID != old.UUID && (m.in.Protocol == model.VLESS || m.in.Protocol == model.VMess) {
			next["id"] = p.UUID
		}
		if p.Password != old.Password {
			setSecret(m.in.Protocol, settings[m.in.Id], next, p)
		}
		a, _ := json.Marshal(m.raw)
		b, _ := json.Marshal(next)
		if string(a) != string(b) {
			note(s.inboundService.UpdateInboundClient(clientData(m.in.Id, next), clientKey(m.in.Protocol, m.raw)))
		}
	}
	for _, id := range want {
		if have[id] {
			continue
		}
		have[id] = true
		in, err := s.inboundService.GetInbound(id)
		if err != nil || settings[id] == nil {
			errs = append(errs, fmt.Errorf("inbound %d is gone or takes no clients, nothing was changed", id))
			continue
		}
		who := p
		if p.Fresh && taken[id] != nil { // old links to this one stay dead
			q := *p
			q.UUID, q.Password = randomUUID(), randomToken(18)
			who = &q
			delete(taken, id)
		}
		if c := s.sameClient(in, settings[id], p, taken[id]); c != nil {
			if _, err := s.inboundService.AddInboundClient(clientData(id, c)); err == nil {
				delete(taken, id)
				continue
			}
		}
		delete(taken, id)
		c, err := s.newClient(in, settings[id], who)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		note(s.inboundService.AddInboundClient(clientData(id, c)))
	}
	text := ""
	if len(taken) > 0 {
		b, _ := json.Marshal(taken)
		text = string(b)
	}
	if text != old.Taken {
		note(false, s.conn().Model(&model.Person{}).Where("id = ?", p.Id).Update("taken", text).Error)
	}
	return errors.Join(errs...)
}

func clientData(inbound int, c map[string]any) *model.Inbound {
	b, _ := json.Marshal(map[string]any{"clients": []any{c}})
	return &model.Inbound{Id: inbound, Settings: string(b)}
}

func setLimits(c map[string]any, p *model.Person) {
	c["totalGB"], c["expiryTime"], c["reset"] = p.Total, p.ExpiryTime, p.Reset
	c["limitIp"], c["tgId"], c["subId"] = p.LimitIP, p.TgID, p.SubID
}

func setSecret(protocol model.Protocol, settings, c map[string]any, p *model.Person) {
	switch protocol {
	case model.Trojan:
		c["password"] = p.Password
	case model.Hysteria:
		c["auth"] = p.Password
	case model.Masque:
		c["pass"] = p.Password
	case model.Shadowsocks:
		// the 2022 methods need a key of an exact size
		method, _ := settings["method"].(string)
		key := make([]byte, 32)
		if strings.EqualFold(method, "2022-blake3-aes-128-gcm") {
			key = key[:16]
		}
		_, _ = rand.Read(key)
		c["password"] = base64.StdEncoding.EncodeToString(key)
	}
}

func (s *PersonService) emailTaken(email string) bool {
	all, err := s.inboundService.getAllEmails()
	return err != nil || s.inboundService.contains(all, email)
}

// freeEmail names a config: the person's name, then with the inbound's.
func (s *PersonService) freeEmail(name string, in *model.Inbound) string {
	if !s.emailTaken(name) {
		return name
	}
	tail := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`/\?%#:,;"'<>&`, r) {
			return '-'
		}
		return r
	}, strings.TrimSpace(in.Remark))
	if tail == "" {
		tail = strconv.Itoa(in.Port)
	}
	email := name + "-" + truncateRunes(tail, 24)
	for n := 2; s.emailTaken(email); n++ {
		email = name + "-" + truncateRunes(tail, 24) + "-" + strconv.Itoa(n)
	}
	return email
}

// sameClient is a config that was taken away before, with the same keys, so
// that apps which still have it work again. nil if that is not possible.
func (s *PersonService) sameClient(in *model.Inbound, settings map[string]any, p *model.Person, was map[string]any) map[string]any {
	key := clientKey(in.Protocol, was)
	if key == "" {
		return nil
	}
	c := maps.Clone(was)
	if s.emailTaken(str(c, "email")) {
		c["email"] = s.freeEmail(p.Name, in)
	}
	for _, other := range rawClients(settings) {
		if in.Protocol != model.Wireguard && clientKey(in.Protocol, other) == key || str(c, "publicKey") != "" && str(other, "publicKey") == str(c, "publicKey") {
			return nil
		}
		if in.Protocol == model.Wireguard { // its address may belong to somebody else by now
			a, _ := json.Marshal(other["allowedIPs"])
			b, _ := json.Marshal(c["allowedIPs"])
			if string(a) == string(b) {
				return nil
			}
		}
	}
	if in.Protocol == model.VLESS && bestFlow(in.StreamSettings) == "" {
		c["flow"] = "" // the transport was changed meanwhile
	}
	c["enable"] = p.Enable
	setLimits(c, p)
	return c
}

func (s *PersonService) newClient(in *model.Inbound, settings map[string]any, p *model.Person) (map[string]any, error) {
	c := map[string]any{"email": s.freeEmail(p.Name, in), "enable": p.Enable}
	setLimits(c, p)
	setSecret(in.Protocol, settings, c, p)
	switch in.Protocol {
	case model.VLESS:
		c["id"], c["flow"] = p.UUID, bestFlow(in.StreamSettings)
	case model.VMess:
		c["id"], c["security"] = p.UUID, "auto"
	case model.Shadowsocks:
		method, _ := settings["method"].(string)
		if strings.HasPrefix(strings.ToLower(method), "2022-") {
			method = ""
		}
		c["method"] = method
	case model.Wireguard:
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		priv := key.Bytes()
		priv[0], priv[31] = priv[0]&248, priv[31]&127|64
		if key, err = ecdh.X25519().NewPrivateKey(priv); err != nil {
			return nil, err
		}
		c["privateKey"] = base64.StdEncoding.EncodeToString(priv)
		c["publicKey"] = base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())
		ip := nextWireguardIP(rawClients(settings))
		if ip == "" {
			return nil, errors.New("no free address left in the WireGuard inbound")
		}
		c["allowedIPs"] = []string{ip}
	}
	return c, nil
}

// bestFlow is Vision where it works: over raw TCP with TLS or REALITY. On any
// other transport a flow would only break the connection.
func bestFlow(stream string) string {
	var st struct{ Network, Security string }
	_ = json.Unmarshal([]byte(stream), &st)
	if (st.Network == "tcp" || st.Network == "raw" || st.Network == "") && (st.Security == "tls" || st.Security == "reality") {
		return "xtls-rprx-vision"
	}
	return ""
}

func nextWireguardIP(clients []map[string]any) string {
	used := map[string]bool{}
	for _, c := range clients {
		ips, _ := c["allowedIPs"].([]any)
		for _, ip := range ips {
			v, _ := ip.(string)
			used[strings.SplitN(v, "/", 2)[0]] = true
		}
	}
	for b := 0; b < 256; b++ {
		for h := 2; h < 255; h++ {
			if ip := fmt.Sprintf("10.0.%d.%d", b, h); !used[ip] {
				return ip + "/32"
			}
		}
	}
	return ""
}

func (s *PersonService) find(id int) (*model.Person, []member, map[int]map[string]any, error) {
	if err := s.adopt(); err != nil {
		return nil, nil, nil, err
	}
	p := &model.Person{}
	if err := s.conn().First(p, id).Error; err != nil {
		return nil, nil, nil, ErrPersonUnknown
	}
	_, settings, members, err := s.load()
	return p, members[p.SubID], settings, err
}

// Delete removes a person, all their configs and everything recorded about them.
func (s *PersonService) Delete(id int) (bool, error) {
	personMu.Lock()
	defer personMu.Unlock()
	return s.delete(id)
}

func (s *PersonService) delete(id int) (bool, error) {
	return s.write(func(w *PersonService) error {
		p, mine, settings, err := w.find(id)
		if err != nil {
			return err
		}
		if err := w.apply(p, p, mine, []int{}, settings); err != nil {
			return err
		}
		for _, m := range []any{&model.PersonDevice{}, &model.PersonIP{}, &model.PersonDay{}} {
			if err := w.conn().Where("person_id = ?", id).Delete(m).Error; err != nil {
				return err
			}
		}
		return w.conn().Delete(&model.Person{}, id).Error
	})
}

// SetEnable switches all configs of a person on or off.
func (s *PersonService) SetEnable(id int, on bool) (bool, error) {
	personMu.Lock()
	defer personMu.Unlock()
	return s.write(func(w *PersonService) error {
		old, mine, _, err := w.find(id)
		if err != nil {
			return err
		}
		if err := w.conn().Model(old).Update("enable", on).Error; err != nil {
			return err
		}
		for _, m := range mine {
			if was, ok := m.raw["enable"].(bool); ok && was == on {
				continue
			}
			key := clientKey(m.in.Protocol, m.raw)
			m.raw["enable"] = on
			if _, err := w.inboundService.UpdateInboundClient(clientData(m.in.Id, m.raw), key); err != nil {
				return err
			}
		}
		return nil
	})
}

// setUsed corrects how much a person has used, for instance after the panel
// was restored from an older copy. The configs keep their own numbers unless
// the new one is lower. It is for inside of write.
func (s *PersonService) setUsed(id int, used int64) error {
	db := s.conn()
	var have int64
	if err := db.Raw(`SELECT kept_up + kept_down + COALESCE((SELECT SUM(up + down) FROM client_traffics WHERE person_id = people.id), 0) FROM people WHERE id = ?`, id).Scan(&have).Error; err != nil {
		return err
	}
	if used < have {
		var p model.Person
		if err := db.First(&p, id).Error; err != nil {
			return err
		}
		if err := s.resetTraffic(id); err != nil {
			return err
		}
		// a wrong number is no past
		if err := db.Model(&p).Updates(map[string]any{"past_up": p.PastUp, "past_down": p.PastDown}).Error; err != nil {
			return err
		}
		have = 0
	}
	if used <= have {
		return nil
	}
	return db.Model(&model.Person{}).Where("id = ?", id).Update("kept_down", gorm.Expr("kept_down + ?", used-have)).Error
}

// ResetTraffic starts a person's quota again.
func (s *PersonService) ResetTraffic(id int) (bool, error) {
	personMu.Lock()
	defer personMu.Unlock()
	return s.write(func(w *PersonService) error { return w.resetTraffic(id) })
}

func (s *PersonService) resetTraffic(id int) error {
	_, mine, _, err := s.find(id)
	if err != nil {
		return err
	}
	if err := forgetKept(s.conn(), "id = ?", id); err != nil {
		return err
	}
	for _, m := range mine {
		if m.stat == nil {
			continue // nothing counted, nothing to reset
		}
		if _, err := s.inboundService.ResetClientTraffic(m.in.Id, str(m.raw, "email")); err != nil {
			return err
		}
	}
	return nil
}

// NewKeys gives a person new credentials. Every device keeps working after its
// app updates the subscription; one that is blocked no longer can.
func (s *PersonService) NewKeys(id int) (bool, error) {
	personMu.Lock()
	defer personMu.Unlock()
	restart, _, err := s.newKeys(id)
	return restart, err
}

// replacedKeys is what newKeys changed, so that it can be taken back.
type replacedKeys struct {
	At       int64                     `json:"at"`
	UUID     string                    `json:"uuid"`
	Password string                    `json:"password"`
	NewUUID  string                    `json:"newUuid"`
	Configs  map[int]map[string][2]any `json:"configs"` // inbound -> field -> before, after
}

// newKeys changes all configs of a person or none: with only some of them
// changed, a blocked device would still get in through the others.
func (s *PersonService) newKeys(id int) (restart bool, was *replacedKeys, err error) {
	restart, err = s.write(func(w *PersonService) (err error) {
		was, err = w.changeKeys(id)
		return err
	})
	if err != nil {
		return false, nil, fmt.Errorf("the keys stay as they were: %w", err)
	}
	return restart, was, nil
}

func (s *PersonService) changeKeys(id int) (*replacedKeys, error) {
	old, mine, settings, err := s.find(id)
	if err != nil {
		return nil, err
	}
	p := *old
	p.UUID, p.Password = randomUUID(), randomToken(18)
	was := &replacedKeys{At: time.Now().Unix(), UUID: old.UUID, Password: old.Password, NewUUID: p.UUID, Configs: map[int]map[string][2]any{}}
	next := make([]map[string]any, len(mine))
	for i, m := range mine {
		next[i] = maps.Clone(m.raw)
		switch m.in.Protocol {
		case model.VLESS, model.VMess:
			next[i]["id"] = p.UUID
		case model.Wireguard:
			fresh, err := s.newClient(m.in, settings[m.in.Id], &p)
			if err != nil {
				return nil, err
			}
			next[i]["privateKey"], next[i]["publicKey"] = fresh["privateKey"], fresh["publicKey"]
		default:
			setSecret(m.in.Protocol, settings[m.in.Id], next[i], &p)
		}
		changed := map[string][2]any{}
		for _, k := range []string{"id", "password", "auth", "pass", "privateKey", "publicKey"} {
			if a, b := str(m.raw, k), str(next[i], k); a != b {
				changed[k] = [2]any{a, b}
			}
		}
		was.Configs[m.in.Id] = changed
	}
	for i, m := range mine {
		if _, err := s.inboundService.UpdateInboundClient(clientData(m.in.Id, next[i]), clientKey(m.in.Protocol, m.raw)); err != nil {
			return nil, err
		}
	}
	return was, s.conn().Model(old).Updates(map[string]any{"uuid": p.UUID, "password": p.Password, "taken": ""}).Error
}

// oldKeys takes back what newKeys did, when the keys are still those.
func (s *PersonService) oldKeys(id int, was *replacedKeys) (restart, done bool, err error) {
	restart, err = s.write(func(w *PersonService) (err error) {
		done, err = w.bringBackKeys(id, was)
		return err
	})
	return restart, done && err == nil, err
}

func (s *PersonService) bringBackKeys(id int, was *replacedKeys) (done bool, err error) {
	p, mine, _, err := s.find(id)
	if err != nil {
		return false, err
	}
	if p.UUID != was.NewUUID {
		return false, nil
	}
	for _, m := range mine {
		for k, v := range was.Configs[m.in.Id] {
			if str(m.raw, k) != v[1] {
				return false, nil // changed by hand since
			}
		}
	}
	if err := s.conn().Model(p).Updates(map[string]any{"uuid": was.UUID, "password": was.Password}).Error; err != nil {
		return false, err
	}
	for _, m := range mine {
		next := maps.Clone(m.raw)
		for k, v := range was.Configs[m.in.Id] {
			next[k] = v[0]
		}
		if len(was.Configs[m.in.Id]) == 0 {
			// added after the block; one identity for all configs
			switch m.in.Protocol {
			case model.VLESS, model.VMess:
				next["id"] = was.UUID
			default:
				continue
			}
		}
		if _, err := s.inboundService.UpdateInboundClient(clientData(m.in.Id, next), clientKey(m.in.Protocol, m.raw)); err != nil {
			return false, err
		}
	}
	return true, nil
}

// DeleteDepleted removes everyone whose quota or time has run out for good.
func (s *PersonService) DeleteDepleted() (bool, int, error) {
	list, err := s.List()
	if err != nil {
		return false, 0, err
	}
	personMu.Lock()
	defer personMu.Unlock()
	restart, n := false, 0
	for _, v := range list {
		if v.Active || v.Reset > 0 {
			continue
		}
		r, e := s.delete(v.Id)
		restart = restart || r
		if e != nil {
			err = errors.Join(err, e)
		} else {
			n++
		}
	}
	return restart, n, err
}

// syncPeople applies the limits a person's configs share. It runs with every
// traffic report: a term that started on one config starts on all, and when
// all configs together used up the quota, all of them stop.
func (s *InboundService) syncPeople(tx *gorm.DB) (bool, error) {
	// first use on one config starts the clock for all
	var started []struct {
		Id     int
		Expiry int64
	}
	err := tx.Raw(`SELECT people.id AS id, MAX(client_traffics.expiry_time) AS expiry FROM people JOIN client_traffics ON client_traffics.person_id = people.id
		WHERE people.shared = 1 AND (people.expiry_time < 0 OR (people.reset > 0 AND people.expiry_time > 0)) AND client_traffics.expiry_time > people.expiry_time AND client_traffics.expiry_time > 0
		GROUP BY people.id`).Scan(&started).Error
	if err != nil {
		return false, err
	}
	for _, p := range started {
		if err := tx.Model(&model.Person{}).Where("id = ?", p.Id).Update("expiry_time", p.Expiry).Error; err != nil {
			return false, err
		}
		var rest []xray.ClientTraffic
		if err := tx.Where("person_id = ? AND expiry_time < 0", p.Id).Find(&rest).Error; err != nil {
			return false, err
		}
		byInbound := map[int][]newExpiryTime{}
		for _, t := range rest {
			byInbound[t.InboundId] = append(byInbound[t.InboundId], newExpiryTime{Email: t.Email, NewExpiryTime: p.Expiry})
		}
		if err := s.adjustTraffics(tx, byInbound); err != nil {
			return false, err
		}
		if err := tx.Model(&xray.ClientTraffic{}).Where("person_id = ? AND expiry_time < 0", p.Id).Updates(map[string]any{"expiry_time": p.Expiry, "started": gorm.Expr("? + expiry_time", p.Expiry)}).Error; err != nil {
			return false, err
		}
	}
	var full []int
	err = tx.Raw(`SELECT people.id FROM people JOIN client_traffics ON client_traffics.person_id = people.id
		WHERE people.shared = 1 AND people.total > 0 GROUP BY people.id
		HAVING SUM(client_traffics.up + client_traffics.down) + people.kept_up + people.kept_down >= people.total AND SUM(client_traffics.enable) > 0`).Scan(&full).Error
	if err != nil || len(full) == 0 {
		return false, err
	}
	var users []liveUser
	err = tx.Table("inbounds").Select("inbounds.tag, inbounds.port, client_traffics.email").
		Joins("JOIN client_traffics ON inbounds.id = client_traffics.inbound_id").
		Where("client_traffics.person_id IN ? AND client_traffics.enable = ?", full, true).Scan(&users).Error
	if err != nil {
		return false, err
	}
	restart := s.dropUsers(users)
	logger.Debugf("%d client(s) used up their shared quota", len(full))
	return restart, tx.Model(&xray.ClientTraffic{}).Where("person_id IN ? AND enable = ?", full, true).Update("enable", false).Error
}
