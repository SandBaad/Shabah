package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"

	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// What a server of the network does while its main panel is silent.
//
// The routes it has go on for relayCacheTTL. After that a route needs the word
// of a server it leads to: the main server itself, whose panel may only be cut
// off, or the backup, which knows the routes the main panel had. Each route is
// asked for by itself, so one that was deleted or leads elsewhere now is not
// carried on by another one that shares its tunnel. The backup's word never
// reaches further than planHardLimit after the main panel's own last word.
//
// The backup can only vouch for what it knew: a route that was deleted when
// neither the entry nor the backup could be told goes on until one of them
// hears of it, or until planHardLimit. The main server's own "no" ends a route
// at once, whatever the backup says.
// ---------------------------------------------------------------------------

var (
	relayCacheTTL = 12 * time.Hour      // without anybody's word
	planHardLimit = 30 * 24 * time.Hour // with the backup's word only
)

type nodePlan struct {
	Relays  []RelaySpec
	Tunnels []TunnelSpec
	Carries []CarrySpec
	heard   time.Time         // the main panel sent this plan
	word    map[int]time.Time // the main server's last word for a route
	until   map[int]time.Time // it works until then
	denied  map[int]bool      // the main server itself said no
	unsaved bool              // the file does not know about the last no, or that it is over
}

// relayCache is the plan on disk, so it comes up after a reboot even when the
// main panel cannot be reached. A restart never extends it.
type relayCache struct {
	Cluster string        `json:"cluster"`
	Node    int           `json:"node"`
	Expires int64         `json:"expires"` // for versions that know nothing else
	Relays  []RelaySpec   `json:"relays"`
	Tunnels []TunnelSpec  `json:"tunnels"`
	Carries []CarrySpec   `json:"carries"`
	Heard   int64         `json:"heard,omitempty"`
	Word    map[int]int64 `json:"word,omitempty"`
	Until   map[int]int64 `json:"until,omitempty"`
	Denied  map[int]bool  `json:"denied,omitempty"`
}

// set takes a new plan from the main panel, or its word for the present one.
func (p *nodePlan) set(rs []RelaySpec, ts []TunnelSpec, cs []CarrySpec, now time.Time) {
	p.Relays, p.Tunnels, p.Carries, p.heard = rs, ts, cs, now
	p.unsaved = p.unsaved || len(p.denied) > 0
	p.word, p.until, p.denied = map[int]time.Time{}, map[int]time.Time{}, map[int]bool{}
	for _, r := range rs {
		p.word[r.ID], p.until[r.ID] = now, now.Add(relayCacheTTL)
	}
}

// confirm notes that a server a route leads to stands by it.
func (p *nodePlan) confirm(id int, main bool, now time.Time) {
	if main {
		p.word[id] = now
		p.unsaved = p.unsaved || p.denied[id]
		delete(p.denied, id)
	} else if p.denied[id] {
		return // the backup has not heard of it yet
	}
	end := now.Add(relayCacheTTL)
	if last := p.word[id].Add(planHardLimit); !main && end.After(last) {
		end = last
	}
	if end.After(p.until[id]) {
		p.until[id] = end
	}
}

// deny ends a route: the main server answers and does not know it any more.
func (p *nodePlan) deny(id int, now time.Time) {
	if p.denied == nil {
		p.denied = map[int]bool{}
	}
	if p.denied[id] {
		return // known, and saved or about to be
	}
	p.denied[id], p.until[id], p.unsaved = true, now, true
}

// active are the routes that may run now.
func (p *nodePlan) active(now time.Time) []RelaySpec {
	out := []RelaySpec{}
	for _, r := range p.Relays {
		if now.Before(p.until[r.ID]) {
			out = append(out, r)
		}
	}
	return out
}

// keepTunnels: a tunnel is also needed to be asked, or to ask, for a word.
func (p *nodePlan) keepTunnels(now time.Time, backup bool) bool {
	if now.Before(p.heard.Add(relayCacheTTL)) || len(p.active(now)) > 0 {
		return true
	}
	if backup {
		return now.Before(p.heard.Add(planHardLimit))
	}
	return slices.ContainsFunc(p.Relays, func(r RelaySpec) bool {
		return !p.denied[r.ID] && (r.Pair > 0 || r.Backup.Pair > 0) && now.Before(p.word[r.ID].Add(planHardLimit))
	})
}

// end is when the last route stops if nobody stands by it any more.
func (p *nodePlan) end() time.Time {
	var t time.Time
	for _, r := range p.Relays {
		if e := p.until[r.ID]; e.After(t) {
			t = e
		}
	}
	return t
}

// limit is how long the backup can keep renewing that.
func (p *nodePlan) limit() time.Time {
	var t time.Time
	for _, r := range p.Relays {
		if e := p.word[r.ID].Add(planHardLimit); r.Backup.Pair > 0 && !p.denied[r.ID] && e.After(t) {
			t = e
		}
	}
	return t
}

func (p *nodePlan) save(id *NodeIdentity) error {
	c := relayCache{Relays: p.Relays, Tunnels: p.Tunnels, Carries: p.Carries, Heard: unixOr0(p.heard), Word: map[int]int64{}, Until: map[int]int64{}, Denied: p.denied}
	if id != nil {
		c.Cluster, c.Node = id.Cluster, id.NodeID
	}
	if c.Relays == nil {
		c.Relays = []RelaySpec{}
	}
	c.Expires = p.heard.Add(relayCacheTTL).Unix()
	for _, r := range p.Relays {
		c.Word[r.ID], c.Until[r.ID] = unixOr0(p.word[r.ID]), unixOr0(p.until[r.ID])
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := writeSecret("relays.json", b); err != nil {
		return err
	}
	p.unsaved = false
	return nil
}

func unixOr0(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// loadPlan returns the saved plan if it belongs to this node.
func loadPlan(id *NodeIdentity) *nodePlan {
	p := &nodePlan{word: map[int]time.Time{}, until: map[int]time.Time{}, denied: map[int]bool{}}
	b, err := os.ReadFile(filepath.Join(nodeDir(), "relays.json"))
	if err != nil {
		return p
	}
	var c relayCache
	if json.Unmarshal(b, &c) != nil || id == nil || c.Cluster != id.Cluster || c.Node != id.NodeID {
		return p
	}
	if c.Heard == 0 { // saved by a version before this one
		if time.Now().Unix() > c.Expires {
			return p
		}
		c.Heard = c.Expires - int64(relayCacheTTL/time.Second)
	}
	p.Relays, p.Tunnels, p.Carries, p.heard = c.Relays, c.Tunnels, c.Carries, time.Unix(c.Heard, 0)
	if p.heard.After(time.Now()) {
		p.heard = time.Now()
	}
	for id, no := range c.Denied {
		p.denied[id] = no
	}
	for _, r := range c.Relays {
		p.word[r.ID], p.until[r.ID] = p.heard, time.Unix(c.Expires, 0)
		if w := c.Word[r.ID]; w > 0 {
			p.word[r.ID] = time.Unix(w, 0)
		}
		if u := c.Until[r.ID]; u > 0 {
			p.until[r.ID] = time.Unix(u, 0)
		}
		// a clock that was wrong when this was saved must not make it last longer
		now := time.Now()
		if p.word[r.ID].After(now) {
			p.word[r.ID] = now
		}
		if end := now.Add(relayCacheTTL); p.until[r.ID].After(end) {
			p.until[r.ID] = end
		}
	}
	return p
}

// ---------- asking for a word ----------

// grant is what a route is known by on both ends: its number, where users come
// in and which port they are led to. Any other route has another one.
func (sp RelaySpec) grant() uint32 {
	_, port, _ := net.SplitHostPort(sp.Target)
	h := sha256.Sum256(fmt.Appendf(nil, "%d %d %s", sp.ID, sp.Listen, port))
	return binary.BigEndian.Uint32(h[:4])
}

// stands asks the server at the other end of a tunnel for some routes. A
// server that does not know the question, or cannot tell right now, ends the
// line, which is no word either way.
func stands(ctx context.Context, pair int, rs []RelaySpec) (yes, no []int) {
	c := carries.of(pair)
	if c == nil {
		return
	}
	way := c.use()
	if way == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	sp := c.plan()
	conn, err := c.dial(ctx, way, net.JoinHostPort(sp.Exit, strconv.Itoa(sp.Echo)))
	if err != nil {
		return
	}
	defer conn.Close()
	for _, r := range rs {
		got, _, err := askExit(conn, sp.Key, askRoute, r.grant(), 4*time.Second)
		if err != nil {
			break
		}
		if got == 1 {
			yes = append(yes, r.ID)
		} else {
			no = append(no, r.ID)
		}
	}
	return
}

// ask gets a word for every route from the servers that can give one: the main
// server and the backup. Any other exit serves its routes without knowing the
// main panel's plan, so it is not asked, and those routes have relayCacheTTL.
func (p *nodePlan) ask(ctx context.Context) {
	mains, backups := map[int][]RelaySpec{}, map[int][]RelaySpec{}
	for _, r := range p.Relays {
		if r.Main && r.Pair > 0 {
			mains[r.Pair] = append(mains[r.Pair], r)
		}
		if r.Backup.Pair > 0 {
			backups[r.Backup.Pair] = append(backups[r.Backup.Pair], r)
		}
	}
	for pair, rs := range mains {
		yes, no := stands(ctx, pair, rs)
		for _, id := range yes {
			p.confirm(id, true, time.Now())
		}
		for _, id := range no {
			if !p.denied[id] {
				logger.Infof("server network: the main server does not know route %d any more", id)
			}
			p.deny(id, time.Now())
		}
	}
	for pair, rs := range backups {
		yes, _ := stands(ctx, pair, rs) // it may just not have heard of a new one
		for _, id := range yes {
			p.confirm(id, false, time.Now())
		}
	}
}

// ---------- giving it ----------

// mirrorGrants are the routes that lead to the backup, by tunnel.
type mirrorGrants struct {
	At    int64            `json:"at"` // the main panel's word for them
	Pairs map[int][]uint32 `json:"pairs"`
}

// grantsFor lists the routes the entries send to a backup when this server is gone.
func grantsFor(m *model.Node) (map[int][]uint32, error) {
	var pairs []model.TunnelPair
	if err := database.GetDB().Where("exit_node = ?", m.Id).Find(&pairs).Error; err != nil {
		return nil, err
	}
	out := map[int][]uint32{}
	for _, p := range pairs {
		specs, err := (&RelayService{}).SpecsFor(p.EntryNode)
		if err != nil {
			return nil, err
		}
		for _, sp := range specs {
			if sp.Backup.Pair == p.Id {
				out[p.Id] = append(out[p.Id], sp.grant())
			}
		}
	}
	return out, nil
}

// keepGrants notes them on the backup, which has the copy that belongs to them.
func keepGrants(pairs map[int][]uint32, now time.Time) error {
	return keepGrantsTx(database.GetDB(), pairs, now)
}

func keepGrantsTx(tx *gorm.DB, pairs map[int][]uint32, now time.Time) error {
	old := loadGrants(tx)
	if now.Unix()-old.At < 600 && sameGrants(old.Pairs, pairs) {
		return nil
	}
	b, err := json.Marshal(mirrorGrants{At: now.Unix(), Pairs: pairs})
	if err != nil {
		return err
	}
	return saveSettingTx(tx, "mirrorGrants", string(b))
}

// withdrawGrants takes away what the main panel no longer lists. Nothing is
// added and nothing lasts longer by it: that waits for the copy.
func withdrawGrants(pairs map[int][]uint32) error {
	old := loadGrants(database.GetDB())
	left := map[int][]uint32{}
	for pair, codes := range old.Pairs {
		for _, c := range codes {
			if slices.Contains(pairs[pair], c) {
				left[pair] = append(left[pair], c)
			}
		}
	}
	if sameGrants(old.Pairs, left) {
		return nil
	}
	b, err := json.Marshal(mirrorGrants{At: old.At, Pairs: left})
	if err != nil {
		return err
	}
	return saveSettingTx(database.GetDB(), "mirrorGrants", string(b))
}

func loadGrants(tx *gorm.DB) mirrorGrants {
	var g mirrorGrants
	var st model.Setting
	if tx.Where("key = ?", "mirrorGrants").Limit(1).Find(&st).Error == nil && st.Value != "" {
		_ = json.Unmarshal([]byte(st.Value), &g)
	}
	return g
}

func sameGrants(a, b map[int][]uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

// routeStands answers an entry: does this route still lead here?
func routeStands(pair int, code uint32) bool {
	yes, _ := routeAnswer(pair, code)
	return yes
}

// routeAnswer is that, and whether this server can tell at all right now.
func routeAnswer(pair int, code uint32) (yes, sure bool) {
	if database.GetDB() == nil {
		return false, false
	}
	if LoadNodeIdentity() != nil {
		if !MirrorOn() {
			return false, false // an ordinary server of the network: it was never told
		}
		g := loadGrants(database.GetDB())
		return time.Since(time.Unix(g.At, 0)) < planHardLimit && slices.Contains(g.Pairs[pair], code), true
	}
	var p model.TunnelPair
	if database.GetDB().Where("id = ? AND exit_node = 0", pair).First(&p).Error != nil {
		return false, false
	}
	specs, err := (&RelayService{}).SpecsFor(p.EntryNode)
	if err != nil {
		logger.Debug("routes: ", err)
		return false, false
	}
	if slices.ContainsFunc(specs, func(sp RelaySpec) bool { return sp.Pair == pair && sp.grant() == code }) {
		return true, true
	}
	// a route that exists but cannot be published this moment, because an address
	// is not known, say, was not taken away
	var rows []model.Relay
	if database.GetDB().Where("entry_node = ? AND exit_node = 0 AND enable = ?", p.EntryNode, true).Find(&rows).Error != nil {
		return false, false
	}
	there := slices.ContainsFunc(rows, func(r model.Relay) bool {
		return r.Mode != "direct" && RelaySpec{ID: r.Id, Listen: r.ListenPort, Target: net.JoinHostPort("", strconv.Itoa(r.TargetPort))}.grant() == code
	})
	return false, !there
}
