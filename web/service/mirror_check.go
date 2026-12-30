package service

import (
	cryptorand "crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/random"
	"github.com/alireza0/x-ui/xray"
)

// ---------------------------------------------------------------------------
// The setup opens a website through the backup as an app would. It never does
// that as one of the clients: their quota, first use, address limit and
// presence are theirs. The backup's running core gets a user of its own for it,
// for a few minutes. That user is in no database, no link and no config file,
// so whatever goes wrong, it is gone with its time or with the core.
// ---------------------------------------------------------------------------

const (
	checkPrefix = "shabah-check:" // what the core calls such a user
	checkFor    = 3 * time.Minute
)

// mirrorCheck travels from the main panel to the backup.
type mirrorCheck struct {
	Name    string                  `json:"name"`
	For     int                     `json:"for"`     // seconds, so that clocks do not matter
	Clients map[string]model.Client `json:"clients"` // by inbound tag
}

func isCheckUser(email string) bool { return strings.HasPrefix(email, checkPrefix) }

// checkClient makes the user for one inbound, or nil where a core takes none
// while it runs.
func checkClient(in *model.Inbound, name string) *model.Client {
	settings := map[string]any{}
	if json.Unmarshal([]byte(in.Settings), &settings) != nil {
		return nil
	}
	switch in.Protocol {
	case model.VLESS, model.VMess, model.Trojan, model.Hysteria:
	case model.Shadowsocks:
		if len(rawClients(settings)) == 0 {
			return nil // it has one password for all and no users
		}
	default:
		return nil
	}
	p := &model.Person{Name: name, UUID: randomUUID(), Password: random.Seq(18), SubID: random.Seq(16), Enable: true}
	c, err := (&PersonService{}).newClient(in, settings, p)
	if err != nil {
		return nil
	}
	c["email"] = name
	b, _ := json.Marshal(c)
	out := &model.Client{}
	if json.Unmarshal(b, out) != nil {
		return nil
	}
	return out
}

// ---------- on the main panel ----------

func newCheck(ins []*model.Inbound) *mirrorCheck {
	c := &mirrorCheck{Name: checkPrefix + strings.ToLower(cryptorand.Text()[:10]), Clients: map[string]model.Client{}}
	for _, in := range ins {
		if u := checkClient(in, c.Name); u != nil {
			c.Clients[in.Tag] = *u
		}
	}
	return c
}

// checkOf is what the backup is asked to let in now.
func (r *mirrorSetup) checkOf(node int) *mirrorCheck {
	r.mu.Lock()
	defer r.mu.Unlock()
	left := time.Until(r.checkEnd)
	if r.check == nil || r.checkNode != node || left < time.Second {
		return nil
	}
	c := *r.check
	c.For = int(left / time.Second)
	return &c
}

func (r *mirrorSetup) setCheck(node int, c *mirrorCheck) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.check, r.checkNode, r.checkEnd = c, node, time.Now().Add(checkFor)
}

// ---------- on the backup ----------

// checkUsers lets the present check in, or the last one out. It is called with
// every question for news, answered or not.
func (m *mirrorNodeState) checkUsers(c *mirrorCheck, answered bool) {
	m.mu.Lock()
	if answered {
		if c != nil {
			m.checkEnd = time.Now().Add(min(time.Duration(c.For)*time.Second, checkFor))
		}
		if m.check != nil && (c == nil || c.Name != m.check.Name) {
			m.checkGone = append(m.checkGone, m.check)
		}
		m.check = c
	}
	if m.check != nil && time.Now().After(m.checkEnd) {
		m.checkGone, m.check = append(m.checkGone, m.check), nil
	}
	now, gone := m.check, m.checkGone
	m.checkGone, m.checkIn = nil, nil
	m.mu.Unlock()
	if now == nil && len(gone) == 0 {
		return
	}
	in, still, err := letCheckIn(now, gone)
	if err != nil {
		logger.Debug("backup: the user for the check: ", err)
	}
	m.mu.Lock()
	m.checkIn = in
	m.checkGone = append(m.checkGone, still...) // once more with the next look
	m.mu.Unlock()
}

var letCheckIn = (&XrayService{}).letCheckIn

// letCheckIn changes the running core only; it returns the inbounds that took
// the user, and what could not be taken out yet.
func (s *XrayService) letCheckIn(now *mirrorCheck, gone []*mirrorCheck) (in []string, still []*mirrorCheck, err error) {
	lock.Lock()
	defer lock.Unlock()
	if !s.IsXrayRunning() {
		return nil, nil, nil // and with the core its users are gone
	}
	if err := s.xrayAPI.Init(p.GetAPIAddr()); err != nil {
		return nil, gone, err
	}
	defer s.xrayAPI.Close()
	for _, g := range gone {
		left := map[string]model.Client{}
		for tag, c := range g.Clients {
			if err := s.xrayAPI.RemoveUser(tag, c.Email); err != nil && !strings.Contains(err.Error(), "not found") {
				logger.Debug("backup: ", err)
				left[tag] = c
			}
		}
		if len(left) > 0 {
			still = append(still, &mirrorCheck{Name: g.Name, Clients: left})
		}
	}
	if now == nil {
		return nil, still, nil
	}
	in = []string{}
	for _, i := range p.GetConfig().InboundConfigs {
		c, ok := now.Clients[i.Tag]
		if !ok || !isCheckUser(c.Email) {
			continue
		}
		settings := map[string]any{}
		_ = json.Unmarshal(i.Settings, &settings)
		if err := s.xrayAPI.AddUser(i.Protocol, i.Tag, xrayUserPayload(settings, &c)); err != nil && !strings.Contains(err.Error(), "already exists") {
			logger.Debug("backup: the user for the check: ", i.Tag, ": ", err)
			continue
		}
		in = append(in, i.Tag)
	}
	slices.Sort(in)
	return in, still, nil
}

// withoutChecks keeps such a user out of traffic and presence.
func withoutChecks(l []xray.OnlineUserInfo) []xray.OnlineUserInfo {
	return slices.DeleteFunc(l, func(u xray.OnlineUserInfo) bool { return isCheckUser(u.Email) })
}
