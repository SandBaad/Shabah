package service

import (
	"context"
	"encoding/json"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm/clause"
)

// Reach notices filtering early. It puts four things together:
//
//	conns   connections of clients that freeze on the way, by network
//	door    strangers who knock on a REALITY inbound
//	routes  whether the world still knows the way to Iran (reach_routes.go)
//	way     whether a server inside Iran still gets out (reach_way.go)
//
// How much people use is never judged: a quiet night means nothing. Only
// connections that do happen count, and nobody connected is "no news".
type reachWatcher struct {
	mu      sync.Mutex
	cells   map[reachKey]*reachCell // minutes that are still counted
	waiting []reachWaiting          // finished minutes whose network is not known yet
	bad     map[string]map[string]int64
	names   map[string]map[string]int // lane + net -> client -> stopped connections
	lastAt  map[int]int64             // the newest minute each server has told
	way     map[int]reachWayOf

	outbox []reachNodeCell // on a joined server: not told to the main panel yet
	wanted bool            // the main panel can use what this server sees
	watch  bool            // this server is inside, so it tests the way out

	good    map[string]int64    // addresses a connection got through from
	known   map[string][]string // address -> clients seen on it
	usual   map[string]bool     // networks clients come from
	inside  map[string]string   // public address of a server -> country
	knownAt time.Time

	last     []Finding
	open     map[string]*openEvent
	level    int
	started  time.Time
	doneTick time.Time
}

type reachKey struct {
	at  int64
	pfx string
}

type reachCell struct {
	ok, long, frozen, mute int
	ips                    map[string]bool
	badIPs                 map[string]int // and how many of their connections stopped
	packs, kb              []int
}

// reachNodeCell is one minute of one /24 (or /48), as servers tell each other.
// Whole addresses stay on the server that saw them.
type reachNodeCell struct {
	At     int64  `json:"a"`
	Prefix string `json:"p"`
	OK     int    `json:"o,omitempty"`
	Long   int    `json:"l,omitempty"`
	Frozen int    `json:"f,omitempty"`
	Mute   int    `json:"m,omitempty"`
	People int    `json:"n,omitempty"`
	Bad    int    `json:"b,omitempty"`
	Packs  []int  `json:"k,omitempty"`
	KB     []int  `json:"q,omitempty"`
}

type ReachReport struct {
	Cells []reachNodeCell `json:"cells,omitempty"`
	Way   []WayTarget     `json:"way,omitempty"`
}

type reachWaiting struct {
	node  int
	cell  reachNodeCell
	ips   []string // only of connections to this server itself
	bad   map[string]int
	since time.Time
}

type reachWayOf struct {
	targets []WayTarget
	at      time.Time
}

type openEvent struct {
	id   int
	last time.Time
	at   int64
}

const (
	reachWindow = 20 * time.Minute // what counts as "now" at most
	reachRest   = 15 * time.Minute // a finding is over after this long without a sign
	reachKeep   = 14 * 24 * time.Hour
)

var reach = newReach()

func newReach() *reachWatcher {
	return &reachWatcher{cells: map[reachKey]*reachCell{}, bad: map[string]map[string]int64{}, names: map[string]map[string]int{}, lastAt: map[int]int64{},
		way: map[int]reachWayOf{}, good: map[string]int64{}, known: map[string][]string{}, usual: map[string]bool{}, inside: map[string]string{}, started: time.Now()}
}

// ReachOn reports whether the admin leaves the watching on.
func ReachOn() bool {
	on, _ := (&SettingService{}).getBool("reachEnable")
	return on
}

func SetReach(on bool) error {
	observerControl.mu.Lock()
	defer observerControl.mu.Unlock()
	if err := (&SettingService{}).setString("reachEnable", strconv.FormatBool(on)); err != nil {
		return err
	}
	observerControl.update(on)
	return nil
}

// prefixOf is the /24 or /48 an address belongs to.
func prefixOf(a netip.Addr) string {
	bits := 48
	if a = a.Unmap(); a.Is4() {
		bits = 24
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return ""
	}
	return p.Addr().String()
}

// ---------- connections ----------

type connLook struct {
	id       uint64
	from     netip.Addr
	alive    bool // still open; false while the kernel is ending it
	backoff  uint8
	unacked  uint32
	received uint64
	acked    uint64
	packets  int // that got through, both ways
}

type connTrack struct {
	first   time.Time
	missing time.Time // when it was no longer there
	old     bool      // was there before us, its beginning is unknown
	settled bool
	last    connLook
	// when it was last spoken of, and how far it had got then
	toldAt time.Time
	toldAs int
}

const (
	longAfter    = 25              // a short answer fits in what a filter lets through
	arrivedAfter = 50              // packets; filters that freeze do it long before
	youngFor     = 2 * time.Minute // a connection that dies later was not filtered at its start
	silentAfter  = 3 * time.Second // a client speaks at once
	sampleEvery  = 4 * time.Second
	againAfter   = 5 * time.Minute // apps keep one connection for hours; it still gets through
)

// connWatch follows every connection from its beginning to a verdict.
type connWatch struct {
	seen map[uint64]*connTrack
	warm bool
	told bool // the kernel says when a connection ends, see ended
}

// ended is called for every connection the kernel closes. Most are far too
// short to be met by a look every few seconds, and leaving them out would make
// the ones that freeze, which stay for long, look like the majority.
func (w *connWatch) ended(c connLook, whole bool, tell func(connLook, verdict)) {
	if t := w.seen[c.id]; t != nil {
		settled := t.settled
		t.settled = true
		if settled {
			return
		}
	}
	if c.packets >= arrivedAfter || c.packets >= 8 && whole {
		tell(c, arrived)
	}
}

type verdict int

const (
	arrived verdict = iota
	frozen
	mute
)

// look compares the connections there are now with those from the last look.
func (w *connWatch) look(now time.Time, all []connLook, tell func(connLook, verdict)) {
	if w.seen == nil {
		w.seen = map[uint64]*connTrack{}
	}
	here := make(map[uint64]bool, len(all))
	for _, c := range all {
		here[c.id] = true
		t := w.seen[c.id]
		if t == nil {
			if !c.alive {
				continue
			}
			t = &connTrack{first: now, old: !w.warm, toldAt: now, toldAs: c.packets}
			w.seen[c.id] = t
		}
		t.last = c
		if t.settled || t.old {
			if c.alive && c.backoff == 0 && now.Sub(t.toldAt) >= againAfter && c.packets-t.toldAs >= longAfter {
				t.toldAt, t.toldAs = now, c.packets
				tell(c, arrived)
			}
			continue
		}
		t.toldAt, t.toldAs = now, c.packets
		age := now.Sub(t.first)
		switch {
		case c.packets >= arrivedAfter:
			t.settled = true
			tell(c, arrived)
		case age > youngFor:
			t.settled = true
			if c.backoff == 0 && c.received > 0 {
				tell(c, arrived)
			}
		case c.backoff >= 3 && c.unacked > 0 && c.received > 0:
			t.settled = true
			tell(c, frozen)
		case c.alive && c.received == 0 && age >= silentAfter:
			t.settled = true
			tell(c, mute)
		}
	}
	for id, t := range w.seen {
		if here[id] {
			continue
		}
		if w.told { // its end may be on the way to us
			if t.missing.IsZero() {
				t.missing = now
			}
			if now.Sub(t.missing) > 20*time.Second {
				delete(w.seen, id)
			}
			continue
		}
		// a short one that ended in order got through
		if !t.settled && !t.old && t.last.packets >= 8 && t.last.backoff == 0 && t.last.unacked == 0 {
			tell(t.last, arrived)
		}
		delete(w.seen, id)
	}
	w.warm = true
}

func (r *reachWatcher) count(now time.Time, c connLook, v verdict) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ip := c.from.Unmap().String()
	_, known := r.known[ip]
	if v == mute && !known && r.good[ip] == 0 {
		return // opened and silent: that is also what port scanners do
	}
	if v == arrived {
		if len(r.good) > 20000 {
			r.good = map[string]int64{}
		}
		r.good[ip] = now.Unix()
	}
	k := reachKey{now.Unix() / 60 * 60, prefixOf(c.from)}
	if k.pfx == "" {
		return
	}
	x := r.cells[k]
	if x == nil {
		if len(r.cells) > 20000 {
			return
		}
		x = &reachCell{ips: map[string]bool{}, badIPs: map[string]int{}}
		r.cells[k] = x
	}
	x.ips[ip] = true
	if v == arrived {
		x.ok++
		if c.packets >= longAfter {
			x.long++
		}
		return
	}
	x.badIPs[ip]++
	if v == mute {
		x.mute++
		return
	}
	x.frozen++
	if len(x.packs) < 20 {
		x.packs = append(x.packs, c.packets)
		x.kb = append(x.kb, int((c.acked+c.received+512)/1024))
	}
}

// close takes the minutes that are over.
func (r *reachWatcher) close(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var keys []reachKey
	for k := range r.cells {
		if k.at+60 <= now.Unix() {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].at < keys[j].at || keys[i].at == keys[j].at && keys[i].pfx < keys[j].pfx
	})
	for _, k := range keys {
		x := r.cells[k]
		delete(r.cells, k)
		c := reachNodeCell{At: k.at, Prefix: k.pfx, OK: x.ok, Long: x.long, Frozen: x.frozen, Mute: x.mute, People: len(x.ips), Bad: len(x.badIPs), Packs: x.packs, KB: x.kb}
		r.waiting = append(r.waiting, reachWaiting{cell: c, ips: slices.Collect(maps.Keys(x.ips)), bad: x.badIPs, since: now})
		if r.wanted {
			r.outbox = append(r.outbox, c)
		}
	}
	if n := len(r.outbox) - 5000; n > 0 { // a long cut; the newest matter
		r.outbox = append([]reachNodeCell{}, r.outbox[n:]...)
	}
}

// ---------- between servers ----------

// report is what goes with the next heartbeat: whole minutes, oldest first.
func (r *reachWatcher) report() *ReachReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep := &ReachReport{Way: wayOut.state()}
	n := len(r.outbox)
	if n > 400 {
		for n = 400; n > 0 && r.outbox[n-1].At == r.outbox[n].At; n-- {
		}
	}
	rep.Cells = append(rep.Cells, r.outbox[:n]...)
	if len(rep.Cells) == 0 && len(rep.Way) == 0 {
		return nil
	}
	return rep
}

func (r *reachWatcher) delivered(rep *ReachReport, wanted, watch bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rep != nil {
		r.outbox = append([]reachNodeCell{}, r.outbox[min(len(rep.Cells), len(r.outbox)):]...)
	}
	r.wanted, r.watch = wanted, watch
	if !wanted {
		r.outbox = nil
	}
}

func (r *reachWatcher) fromNode(node int, rep *ReachReport) {
	if rep == nil || !ReachOn() {
		return
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if rep.Way != nil {
		if len(rep.Way) > 30 {
			rep.Way = rep.Way[:30]
		}
		r.way[node] = reachWayOf{rep.Way, now}
	}
	if _, ok := r.lastAt[node]; !ok {
		var at int64
		database.GetDB().Model(&model.ReachMinute{}).Where("node = ?", node).Select("COALESCE(MAX(at), 0)").Scan(&at)
		r.lastAt[node] = at
	}
	newest := r.lastAt[node]
	for i, c := range rep.Cells {
		// an answer that got lost makes a server tell the same minutes twice
		if i >= 500 || c.At <= r.lastAt[node] || c.At > now.Unix()+300 || c.At < now.Add(-reachKeep).Unix() || min(c.OK, c.Long, c.Frozen, c.Mute, c.People, c.Bad) < 0 {
			continue
		}
		if _, err := netip.ParseAddr(c.Prefix); err != nil {
			continue
		}
		w := reachWaiting{node: node, cell: c, bad: map[string]int{}, since: now}
		for n := range min(c.Bad, 50) {
			w.bad[c.Prefix+"#"+strconv.Itoa(n)] = 1
		}
		r.waiting = append(r.waiting, w)
		newest = max(newest, c.At)
	}
	r.lastAt[node] = newest
}

// insideOf reports whether a server stands in Iran. One behind a private
// address cannot be looked up; an entry server is taken for one then.
func (r *reachWatcher) insideOf(n *model.Node) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	known := false
	for _, ip := range []string{n.PublicIP, n.Endpoint, n.Address} {
		if c := r.inside[ip]; ip != "" && c != "" {
			if c == "IR" {
				return true
			}
			known = true
		}
	}
	return !known && n.Role == "entry"
}

// ---------- which network ----------

type netInfo struct{ asn, name, country string }

var (
	reachNetMu sync.Mutex
	reachNets  = map[string]netInfo{} // prefix -> network
)

func netOfPrefix(ctx context.Context, pfx string) (netInfo, bool) {
	reachNetMu.Lock()
	n, ok := reachNets[pfx]
	reachNetMu.Unlock()
	if ok {
		return n, true
	}
	asn, name, country, _ := networkOf(ctx, pfx)
	if asn == "" {
		return n, false
	}
	n = netInfo{clean(asn, 12), clean(name, 60), clean(country, 2)}
	if n.name == "" {
		n.name = "AS" + n.asn
	}
	reachNetMu.Lock()
	if len(reachNets) > 20000 {
		reachNets = map[string]netInfo{}
	}
	reachNets[pfx] = n
	reachNetMu.Unlock()
	return n, true
}

// learn refreshes who is known here: the addresses clients use and the
// countries our servers stand in.
func (r *reachWatcher) learn(ctx context.Context, now time.Time) {
	if now.Sub(r.knownAt) < 30*time.Second {
		return
	}
	db := database.GetDB()
	var rows []struct{ IP, Name string }
	db.Table("person_ips").Select("person_ips.ip AS ip, people.name AS name").Joins("JOIN people ON people.id = person_ips.person_id").
		Where("person_ips.last_seen >= ?", now.Add(-7*24*time.Hour).Unix()).Order("person_ips.last_seen DESC").Limit(20000).Scan(&rows)
	known := map[string][]string{}
	for _, x := range rows {
		ip := strings.Trim(x.IP, "[]")
		if !slices.Contains(known[ip], x.Name) {
			known[ip] = append(known[ip], x.Name)
		}
	}
	places := map[string]string{}
	ask := []string{localPublicIPv4()}
	var ns []model.Node
	db.Select("public_ip", "endpoint", "address").Where("status = ?", "active").Find(&ns)
	for _, n := range ns {
		ask = append(ask, n.PublicIP, n.Endpoint, n.Address)
	}
	for _, ip := range ask {
		if a, err := netip.ParseAddr(ip); err == nil {
			if n, ok := netOfPrefix(ctx, prefixOf(a)); ok {
				places[ip] = n.country
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known, r.knownAt = known, now
	for ip, c := range r.inside { // an answer that did not come changes nothing
		if places[ip] == "" && slices.Contains(ask, ip) {
			places[ip] = c
		}
	}
	r.inside = places
}

// file finds the network of every finished minute and writes it down.
func (r *reachWatcher) file(ctx context.Context, now time.Time) {
	r.mu.Lock()
	todo := r.waiting
	r.waiting = nil
	if len(r.usual) == 0 {
		var l []string
		database.GetDB().Model(&model.ReachNet{}).Where("usual = ?", true).Pluck("asn", &l)
		for _, n := range l {
			r.usual[n] = true
		}
	}
	r.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	// ask for every prefix once, a few at a time
	need := map[string]bool{}
	for _, w := range todo {
		need[w.cell.Prefix] = true
	}
	found := map[string]netInfo{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for pfx := range need {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if n, ok := netOfPrefix(ctx, pfx); ok {
				mu.Lock()
				found[pfx] = n
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	type rowKey struct {
		at   int64
		node int
		net  string
	}
	rows := map[rowKey]*model.ReachMinute{}
	packs, kbs := map[rowKey][]int{}, map[rowKey][]int{}
	nets := map[string]netInfo{}
	r.mu.Lock()
	for _, w := range todo {
		n, ok := found[w.cell.Prefix]
		if !ok {
			if now.Sub(w.since) < 10*time.Minute {
				r.waiting = append(r.waiting, w)
			}
			continue
		}
		known := slices.ContainsFunc(w.ips, func(ip string) bool { return len(r.known[ip]) > 0 })
		if known {
			r.usual[n.asn] = true
		}
		// neither a client nor from where clients are: somebody passing by. A
		// server that only passes traffic on does not know the clients.
		if !known && !r.usual[n.asn] && !(w.node > 0 && n.country == "IR") {
			// or a client on a new address: who it was is known only a while
			// after the connection began
			if w.node == 0 && now.Sub(w.since) < 5*time.Minute {
				r.waiting = append(r.waiting, w)
			}
			continue
		}
		k := rowKey{w.cell.At, w.node, n.asn}
		m := rows[k]
		if m == nil {
			m = &model.ReachMinute{At: k.at, Node: k.node, Net: k.net}
			rows[k] = m
		}
		m.OK, m.Long, m.Frozen, m.Mute, m.People = m.OK+w.cell.OK, m.Long+w.cell.Long, m.Frozen+w.cell.Frozen, m.Mute+w.cell.Mute, m.People+w.cell.People
		packs[k], kbs[k] = append(packs[k], w.cell.Packs...), append(kbs[k], w.cell.KB...)
		nets[n.asn] = n
		lane := laneKey(w.node, n.asn)
		for b, times := range w.bad {
			if r.bad[lane] == nil {
				r.bad[lane] = map[string]int64{}
			}
			r.bad[lane][b] = w.cell.At
			if names := r.known[b]; len(names) == 1 { // a shared address would accuse somebody else
				if r.names[lane] == nil {
					r.names[lane] = map[string]int{}
				}
				r.names[lane][names[0]] += times
			}
		}
	}
	r.mu.Unlock()
	if len(rows) == 0 {
		return
	}
	db := database.GetDB()
	list := make([]model.ReachMinute, 0, len(rows))
	for k, m := range rows {
		m.Packets, m.KB = middle(packs[k]), middle(kbs[k])
		list = append(list, *m)
	}
	err := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "at"}, {Name: "node"}, {Name: "net"}}, DoUpdates: clause.Assignments(map[string]any{
		"ok": clause.Expr{SQL: "ok + excluded.ok"}, "long": clause.Expr{SQL: "long + excluded.long"}, "frozen": clause.Expr{SQL: "frozen + excluded.frozen"}, "mute": clause.Expr{SQL: "mute + excluded.mute"},
		"people": clause.Expr{SQL: "MAX(people, excluded.people)"}, "packets": clause.Expr{SQL: "MAX(packets, excluded.packets)"}, "kb": clause.Expr{SQL: "MAX(kb, excluded.kb)"},
	})}).CreateInBatches(list, 100).Error
	if err != nil {
		logger.Debug("reach records: ", err)
	}
	r.rememberNets(nets)
}

func (r *reachWatcher) rememberNets(nets map[string]netInfo) {
	if len(nets) == 0 {
		return
	}
	names := []model.ReachNet{}
	r.mu.Lock()
	for _, n := range nets {
		names = append(names, model.ReachNet{ASN: n.asn, Name: n.name, Country: n.country, Usual: r.usual[n.asn]})
	}
	r.mu.Unlock()
	database.GetDB().Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(names, 100)
}

func laneKey(node int, net string) string { return strconv.Itoa(node) + " " + net }

func middle(l []int) int {
	if len(l) == 0 {
		return 0
	}
	l = slices.Clone(l)
	slices.Sort(l)
	return l[len(l)/2]
}

// ---------- strangers at the door ----------

// hearStrangers makes the core say who knocks without a key. It says so only
// among its more talkative messages; the panel drops the others unread. This
// does not wait for a REALITY inbound: one that is added later joins the running
// core, and starting that anew would cut everybody off.
func hearStrangers(cfg *xray.Config) {
	if !ReachOn() {
		return
	}
	log := map[string]any{}
	if len(cfg.LogConfig) > 0 && json.Unmarshal(cfg.LogConfig, &log) != nil {
		return
	}
	level, _ := log["loglevel"].(string)
	file, _ := log["error"].(string)
	if file != "" || level != "" && level != "warning" && level != "error" {
		return // written to a file, off, or already talkative
	}
	log["loglevel"] = "info"
	b, err := json.Marshal(log)
	if err != nil {
		return
	}
	cfg.LogConfig, cfg.Quiet = json_util.RawMessage(b), true
}

type knock struct{ ip, reason, asked string }

var (
	knocks   = make(chan knock, 200)
	knockers sync.Once
)

// Install exactly once, before a core can write its first line. A panel
// reload can retain that same writer and must not race a callback change.
func init() { xray.OnStranger = recordStranger }

func recordStranger(addr, reason string, at int64, precise bool) {
	a, err := netip.ParseAddrPort(addr)
	if err == nil && doorTest.heard(a.Port()) {
		return
	}
	if err == nil {
		// The wire peer is meaningful only before stand-in translation.
		// Reject excludes loopback relays. Keep the existing Reach path intact.
		observerControl.active.Load().Reject(a, reason, at, precise)
		if r, err := netip.ParseAddr(RealAddr(a.Addr().String())); err == nil {
			a = netip.AddrPortFrom(r, a.Port())
		}
	}
	if err != nil || a.Addr().IsLoopback() {
		return
	}
	k := knock{ip: a.Addr().Unmap().String(), reason: "junk"}
	if name, ok := strings.CutPrefix(reason, "server name mismatch:"); ok {
		k.reason, k.asked = "name", clean(strings.TrimSpace(name), 80)
	} else if strings.HasPrefix(reason, "authentication failed") {
		k.reason = "knew"
	}
	select {
	case knocks <- k:
	default: // a flood; the first ones are enough to know
	}
}

// HearStrangers starts the existing, independent database consumer.
func HearStrangers() {
	knockers.Do(func() {
		go func() {
			for k := range knocks {
				reach.note(k)
			}
		}()
	})
}

func (r *reachWatcher) note(k knock) {
	db := database.GetDB()
	if db == nil || !ReachOn() {
		return
	}
	r.mu.Lock()
	_, known := r.known[k.ip]
	r.mu.Unlock()
	if known || ownServers()(k.ip) != "" {
		return // a client with an old config, or one of our own servers
	}
	a, _ := netip.ParseAddr(k.ip)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	n, ok := netOfPrefix(ctx, prefixOf(a))
	cancel()
	if ok {
		r.rememberNets(map[string]netInfo{n.asn: n})
	}
	now := time.Now().Unix()
	v := model.ReachVisit{IP: k.ip, Reason: k.reason, Asked: k.asked, First: now, Last: now, Count: 1, ASN: n.asn}
	err := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "ip"}, {Name: "reason"}}, DoUpdates: clause.Assignments(map[string]any{
		"last": now, "count": clause.Expr{SQL: "count + 1"}, "asked": k.asked, "asn": clause.Expr{SQL: "CASE WHEN excluded.asn <> '' THEN excluded.asn ELSE asn END"},
	})}).Create(&v).Error
	if err != nil {
		logger.Debug("reach visitors: ", err)
	}
}

// CleanupReach drops what is older than two weeks.
func CleanupReach() {
	db := database.GetDB()
	old := time.Now().Add(-reachKeep).Unix()
	db.Where("at < ?", old).Delete(&model.ReachMinute{})
	db.Where("last < ?", old).Delete(&model.ReachVisit{})
	db.Where("until > 0 AND until < ?", time.Now().Add(-90*24*time.Hour).Unix()).Delete(&model.ReachEvent{})
	// scanners come by the thousand; those who only knocked at random go first
	var n int64
	if db.Model(&model.ReachVisit{}).Count(&n); n > 5000 {
		db.Exec("DELETE FROM reach_visits WHERE rowid IN (SELECT rowid FROM reach_visits ORDER BY reason = 'knew', last LIMIT ?)", n-5000)
	}
	reach.mu.Lock()
	reach.names = map[string]map[string]int{}
	reach.mu.Unlock()
}
