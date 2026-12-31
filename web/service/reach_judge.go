package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

const (
	LevelNone  = 0 // no news
	LevelOK    = 1
	LevelHint  = 2 // worth a look, does not count towards the verdict
	LevelAlarm = 3
)

// Finding is one thing a sense noticed.
type Finding struct {
	Sense string
	Level int
	Code  string
	Args  map[string]string
	Since int64
}

func (f *Finding) key() string { return f.Sense + " " + f.Args["net"] + " " + f.Args["node"] }

// laneStat is what one server saw of one network lately.
type laneStat struct {
	Node             int
	Net              string
	OK, Frozen, Mute int
	Long             int
	People           int // different addresses whose connections froze
	Packs            []int
	KB               int
	Clients          int
}

// judge tells a filter from bad reception. A phone in a lift loses connections
// too, but each at another moment; a filter stops all of them at the same point,
// and more than one person notices.
func (s *laneStat) judge() string {
	bad := s.Frozen + s.Mute
	stuck := s.Frozen >= 4 && s.Frozen >= s.Long && samePoint(s.Packs)
	silent := s.Mute >= 4 && s.Mute >= s.OK
	switch {
	case bad+s.OK == 0:
		return "none"
	case (stuck || silent) && s.People >= 2:
		return "frozen"
	case bad >= 3 && (s.Frozen*3 >= s.Long*2 && s.Frozen > 0 || s.Mute*3 >= s.OK*2 && s.Mute > 0):
		return "doubt"
	}
	return "open"
}

func samePoint(packs []int) bool {
	m := middle(packs)
	near := 0
	for _, p := range packs {
		if d := p - m; max(d, -d) <= max(3, m*3/10) {
			near++
		}
	}
	return len(packs) > 0 && near*10 >= len(packs)*6
}

func (r *reachWatcher) lanes(since time.Time) map[string]*laneStat {
	var rows []model.ReachMinute
	database.GetDB().Where("at >= ?", since.Unix()).Find(&rows)
	out := map[string]*laneStat{}
	for _, m := range rows {
		k := laneKey(m.Node, m.Net)
		s := out[k]
		if s == nil {
			s = &laneStat{Node: m.Node, Net: m.Net}
			out[k] = s
		}
		s.OK, s.Long, s.Frozen, s.Mute, s.Clients = s.OK+m.OK, s.Long+m.Long, s.Frozen+m.Frozen, s.Mute+m.Mute, max(s.Clients, m.People)
		if m.Frozen > 0 {
			s.Packs, s.KB = append(s.Packs, m.Packets), max(s.KB, m.KB)
		}
	}
	for k := range passersBy() {
		delete(out, k)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, s := range out {
		for _, at := range r.bad[k] {
			if at >= since.Unix() {
				s.People++
			}
		}
	}
	return out
}

// clientSigns is how many connections in a day must get far before a network
// nobody knows is taken for one that clients use.
const clientSigns = 10

// passersBy finds networks that only knocked on a server in Iran. Such a server
// passes traffic on and cannot tell a client from a scanner, and the rented
// servers of Iran's data centres are full of those. A scanner looks around and
// leaves; whoever really uses the way soon has many connections that go far.
func passersBy() map[string]bool {
	var rows []struct {
		Node int
		Net  string
	}
	database.GetDB().Model(&model.ReachMinute{}).Select("node, net").Where("node > 0 AND at >= ?", time.Now().Add(-24*time.Hour).Unix()).
		Group("node, net").Having("SUM(long) < ?", clientSigns).Find(&rows)
	out := map[string]bool{}
	if len(rows) == 0 {
		return out
	}
	nets := netNames()
	for _, x := range rows {
		if operatorNames[x.Net] == "" && !nets[x.Net].Usual {
			out[laneKey(x.Node, x.Net)] = true
		}
	}
	return out
}

// recentLanes takes the shortest stretch of time that has enough to say
// something, so that a filter switched on now is not outvoted by the time
// before, and one switched off does not linger.
func (r *reachWatcher) recentLanes(now time.Time) map[string]*laneStat {
	out := r.lanes(now.Add(-reachWindow))
	for _, d := range []time.Duration{11, 6, 3} {
		for k, s := range r.lanes(now.Add(-d * time.Minute)) {
			if s.Long+s.Frozen+s.Mute >= 8 {
				out[k] = s
			}
		}
	}
	return out
}

func judgeConns(lanes map[string]*laneStat, nodes map[int]string) []Finding {
	var out []Finding
	open, shut := 0, 0
	for _, s := range lanes {
		v := s.judge()
		if s.Node == 0 {
			switch v {
			case "open":
				open++
			case "frozen":
				shut++
			}
		}
		if v != "frozen" && v != "doubt" {
			continue
		}
		f := Finding{Sense: "conns", Level: LevelAlarm, Code: "frozen", Args: map[string]string{"net": s.Net, "n": strconv.Itoa(middle(s.Packs)), "node": strconv.Itoa(s.Node), "server": nodes[s.Node]}}
		if v == "doubt" {
			f.Level, f.Code = LevelHint, "doubt"
		} else if s.Mute*2 >= s.Frozen+s.Mute {
			f.Code = "mute"
		}
		out = append(out, f)
	}
	if shut >= 2 && open == 0 {
		out = append(out, Finding{Sense: "conns", Level: LevelAlarm, Code: "frozenAll", Args: map[string]string{"n": strconv.Itoa(shut), "net": "*"}})
	}
	return out
}

// judgeDoor weighs who knocked during the last day. Scanners that try every
// address of the internet are normal. Somebody who already knows which name
// the server hides behind is not, least of all from inside Iran.
func judgeDoor(l []model.ReachVisit, nets map[string]model.ReachNet, usual map[string]bool, now time.Time) []Finding {
	inside, home, hits, away := 0, 0, 0, 0
	since := int64(0)
	for _, v := range l {
		if v.Reason != "knew" || v.Last < now.Add(-24*time.Hour).Unix() {
			continue
		}
		switch n := nets[v.ASN]; {
		case n.Country != "IR":
			away++
			continue
		case usual[v.ASN]:
			home++ // more likely a client whose config is out of date
		default:
			inside++
			hits += v.Count
		}
		if since == 0 || v.First < since {
			since = v.First
		}
	}
	since = max(since, now.Add(-24*time.Hour).Unix())
	f := func(level int, code string, n int) []Finding {
		return []Finding{{Sense: "door", Level: level, Code: code, Args: map[string]string{"n": strconv.Itoa(n)}, Since: since}}
	}
	switch {
	case inside >= 3 || inside > 0 && hits >= 5:
		return f(LevelAlarm, "doorIran", inside)
	case inside > 0:
		return f(LevelHint, "doorOne", inside)
	case home > 0:
		return f(LevelHint, "doorHome", home)
	case away >= 20:
		since = now.Add(-24 * time.Hour).Unix()
		return f(LevelHint, "doorAway", away)
	}
	return nil
}

// ---------- the round ----------

// connEnd is a connection the kernel has closed. whole: nothing it sent was
// left without an answer.
type connEnd struct {
	connLook
	port  uint16
	whole bool
}

func reachPorts() map[uint16]bool {
	ports := map[uint16]bool{}
	if (&XrayService{}).IsXrayRunning() {
		ports = corePorts(p.GetConfig())
	}
	for _, l := range relays.clientPorts() {
		ports[uint16(l)] = true
	}
	return ports
}

// StartReach runs the watching until ctx ends.
func StartReach(ctx context.Context) {
	HearStrangers()
	observerControl.start(ctx, panelObserverOptions())
	go func() {
		w := &connWatch{}
		own := map[string]bool{}
		var ownAt time.Time
		tell := func(c connLook, v verdict) {
			if c.from.Unmap().IsLoopback() {
				return // passed on by an entry server, which sees to it itself
			}
			ip := c.from.String()
			o, ok := own[ip]
			if !ok {
				o = ownServers()(ip) != ""
				own[ip] = o
			}
			if !o {
				reach.count(time.Now(), c, v)
			}
		}
		ports, on := map[uint16]bool{}, false
		ends := make(chan connEnd, 4000)
		told := tcpEnds(ctx, ends)
		tick := time.NewTicker(sampleEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-ends:
				if on && ports[e.port] {
					w.ended(e.connLook, e.whole, tell)
				}
				continue
			case <-tick.C:
			}
			on = observerControl.refresh(ctx)
			if !on {
				w = &connWatch{}
				continue
			}
			now := time.Now()
			if now.Sub(ownAt) > time.Minute || len(own) > 20000 {
				own, ownAt = map[string]bool{}, now
			}
			ports = reachPorts()
			l, err := tcpLooks(ports)
			if err != nil {
				continue
			}
			w.told = told
			w.look(now, l, tell)
		}
	}()
	go func() {
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if ReachOn() {
					reach.round(ctx, time.Now())
				}
			}
		}
	}()
	go func() { // both can take a while, and must not hold up the others
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if !ReachOn() {
				wayOut.stop()
				continue
			}
			c, cancel := context.WithTimeout(ctx, 10*time.Minute)
			if reach.testsWay() {
				wayOut.step(c, time.Now())
			} else {
				wayOut.stop()
			}
			go doorTest.round(time.Now())
			if LoadNodeIdentity() == nil && reach.minds() {
				go worldOnce(c, cancel)
				continue
			}
			cancel()
		}
	}()
}

var worldBusy = make(chan struct{}, 1)

func worldOnce(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	select {
	case worldBusy <- struct{}{}:
		worldRoutes.step(ctx, time.Now())
		<-worldBusy
	default:
	}
}

// testsWay: this server stands in Iran, or its main panel says it does.
func (r *reachWatcher) testsWay() bool {
	self := localPublicIPv4()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.watch || r.inside[self] == "IR"
}

// minds reports whether Iran matters to this panel at all: one of its servers
// or its clients are there. Nobody else's servers are asked for nothing.
func (r *reachWatcher) minds() bool {
	r.mu.Lock()
	for _, c := range r.inside {
		if c == "IR" {
			r.mu.Unlock()
			return true
		}
	}
	r.mu.Unlock()
	var n int64
	database.GetDB().Model(&model.ReachNet{}).Where("country = ? AND usual = ?", "IR", true).Count(&n)
	return n > 0
}

func (r *reachWatcher) round(ctx context.Context, now time.Time) {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r.learn(c, now)
	r.close(now)
	r.file(c, now)
	r.judge(now)
}

func activeNodes() []model.Node {
	var ns []model.Node
	database.GetDB().Where("status = ?", "active").Order("id").Find(&ns)
	return ns
}

func (r *reachWatcher) judge(now time.Time) {
	nodes := map[int]string{}
	ns := activeNodes()
	for _, n := range ns {
		nodes[n.Id] = n.Name
	}
	all := judgeConns(r.recentLanes(now), nodes)

	var visits []model.ReachVisit
	database.GetDB().Where("last >= ? AND reason = ?", now.Add(-24*time.Hour).Unix(), "knew").Find(&visits)
	r.mu.Lock()
	usual := maps.Clone(r.usual)
	ways := map[int]reachWayOf{}
	for id, w := range r.way {
		ways[id] = w
	}
	r.mu.Unlock()
	all = append(all, judgeDoor(visits, netNames(), usual, now)...)
	blocks, _ := worldRoutes.state()
	all = append(all, judgeRoutes(blocks, now)...)
	if own := wayOut.state(); own != nil {
		all = append(all, judgeWay("", own, now)...)
	}
	all = append(all, r.judgeServers(ns, ways, now)...)
	r.settle(all, now)
}

// judgeServers weighs every server inside on its own, and then all of them
// together: what one of them suffers can be its own trouble or its data
// center's, what several suffer at once is the country's.
func (r *reachWatcher) judgeServers(ns []model.Node, ways map[int]reachWayOf, now time.Time) []Finding {
	var out []Finding
	reporting, silent, cut, fine := 0, 0, 0, 0
	for i := range ns {
		n := &ns[i]
		w, told := ways[n.Id]
		quiet := now.Sub(time.Unix(n.LastSeen, 0))
		var f []Finding
		switch {
		// right after a start of this panel, servers are still finding back
		case quiet > 4*time.Minute && (told || r.insideOf(n)) && now.Sub(r.started) > 5*time.Minute:
			f = []Finding{{Sense: "way", Level: LevelAlarm, Code: "waySilent", Args: map[string]string{"server": n.Name}, Since: n.LastSeen}}
			silent++
		case !told || len(w.targets) == 0 || quiet > 4*time.Minute:
			continue
		default:
			f = judgeWay(n.Name, w.targets, now)
		}
		reporting++
		if len(f) == 0 {
			fine++
		}
		for i := range f {
			f[i].Args["node"] = strconv.Itoa(n.Id)
			if f[i].Level == LevelAlarm {
				cut++
			}
		}
		out = append(out, f...)
	}
	if cut >= 2 {
		x := Finding{Sense: "way", Level: LevelAlarm, Code: "wayMany", Args: map[string]string{"n": strconv.Itoa(cut), "m": strconv.Itoa(reporting), "node": "*"}}
		if silent == cut { // all of them silent: this server's own network may be the one that broke
			x.Code = "wayManySilent"
		}
		return append([]Finding{x}, out...)
	}
	for i := range out {
		if out[i].Level == LevelAlarm && fine > 0 {
			out[i].Args["fine"] = strconv.Itoa(fine)
		}
	}
	return out
}

// settle keeps a finding for a while after its last sign, writes down when it
// began and ended, and tells the admin when things get worse.
func (r *reachWatcher) settle(all []Finding, now time.Time) {
	db := database.GetDB()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open == nil {
		r.open = map[string]*openEvent{}
		var l []model.ReachEvent
		db.Where("until = 0").Find(&l)
		for _, e := range l {
			if r.open[e.Key] != nil {
				db.Model(&model.ReachEvent{}).Where("id = ?", e.Id).Update("until", now.Unix())
				continue
			}
			f := Finding{Sense: e.Sense, Level: e.Level, Code: e.Code}
			_ = json.Unmarshal([]byte(e.Args), &f.Args)
			f.Since = e.At
			r.open[e.Key] = &openEvent{id: e.Id, last: now, at: e.At}
			r.last = append(r.last, f)
		}
	}
	here := map[string]bool{}
	next := []Finding{}
	for _, f := range all {
		k := f.key()
		if here[k] {
			continue
		}
		here[k] = true
		args, _ := json.Marshal(f.Args)
		at := f.Since
		if at == 0 {
			at = now.Unix()
		}
		o := r.open[k]
		if o == nil {
			e := model.ReachEvent{Key: k, Sense: f.Sense, Level: f.Level, Code: f.Code, Args: string(args), At: at}
			if db.Create(&e).Error != nil {
				continue
			}
			o = &openEvent{id: e.Id, at: at}
			r.open[k] = o
		} else {
			i := slices.IndexFunc(r.last, func(x Finding) bool { return x.key() == k })
			// what was certain does not turn into a guess because it grew quiet
			if i >= 0 && r.last[i].Level > f.Level && now.Sub(o.last) < reachRest && f.Sense == "conns" {
				f = r.last[i]
				f.Since = o.at
				next = append(next, f)
				continue
			}
			db.Model(&model.ReachEvent{}).Where("id = ?", o.id).Updates(map[string]any{"level": f.Level, "code": f.Code, "args": string(args)})
		}
		o.last = now
		f.Since = o.at
		next = append(next, f)
	}
	for _, f := range r.last {
		k := f.key()
		o := r.open[k]
		if here[k] || o == nil {
			continue
		}
		rest := reachRest
		if f.Sense == "routes" || f.Sense == "way" { // these are asked again and again anyway
			rest = 2 * time.Minute
		}
		if now.Sub(o.last) < rest {
			f.Since = o.at
			next = append(next, f)
			continue
		}
		db.Model(&model.ReachEvent{}).Where("id = ?", o.id).Update("until", o.last.Unix())
		delete(r.open, k)
		if f.Sense == "conns" {
			delete(r.names, f.Args["node"]+" "+f.Args["net"])
		}
	}
	sort.SliceStable(next, func(i, j int) bool { return next[i].Level > next[j].Level })
	r.last = next
	r.doneTick = now
	level := verdictOf(next)
	if level > r.level && level >= 1 {
		text := []string{}
		lang := "en-US"
		if l, _ := (&SettingService{}).GetTgLang(); strings.HasPrefix(l, "fa") {
			lang = "fa-IR"
		}
		nets := netNames()
		for _, f := range next {
			if f.Level == LevelAlarm {
				t, d := reachText(lang, f, nets)
				text = append(text, t+". "+d)
			}
		}
		go Notify(EventReach, strconv.Itoa(level), strings.Join(text, "\n\n"))
	}
	r.level = level
}

// verdictOf: 0 calm, 1 one sense is alarmed, 2 several are, or several servers
// inside see the same.
func verdictOf(l []Finding) int {
	s := map[string]bool{}
	for _, f := range l {
		if f.Code == "wayMany" {
			return 2
		}
	}
	for _, f := range l {
		if f.Level == LevelAlarm {
			s[f.Sense] = true
		}
	}
	return min(len(s), 2)
}

func netNames() map[string]model.ReachNet {
	var l []model.ReachNet
	database.GetDB().Find(&l)
	out := make(map[string]model.ReachNet, len(l))
	for _, n := range l {
		out[n.ASN] = n
	}
	return out
}

// ---------- the page ----------

type ReachSense struct {
	ID    string `json:"id"`
	Level int    `json:"level"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Since int64  `json:"since"`
	// at the door: when the panel last knocked itself, and was heard
	Checked int64 `json:"checked,omitempty"`
}

type ReachLane struct {
	Node    int    `json:"node"`
	Name    string `json:"name"` // empty: straight to this server
	State   string `json:"state"`
	OK      int    `json:"ok"`
	Bad     int    `json:"bad"`
	Packets int    `json:"packets"`
	KB      int    `json:"kb"`
	Since   int64  `json:"since"`
}

type ReachNetView struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Clients int         `json:"clients"`
	Lanes   []ReachLane `json:"lanes"`
}

// ReachServer is an entry server on the way.
type ReachServer struct {
	Node  int    `json:"node"`
	Name  string `json:"name"`
	Level int    `json:"level"` // how its own way abroad looks, 0: it does not say
}

type ReachNow struct {
	On      bool           `json:"on"`
	Member  string         `json:"member"` // the network's main panel shows more
	Level   int            `json:"level"`
	Learned bool           `json:"learned"` // there is something to judge by
	Learn   ReachLearn     `json:"learn"`   // the observer and its models
	Servers []ReachServer  `json:"servers"` // the entry servers, for the map
	Title   string         `json:"title"`
	Text    string         `json:"text"`
	Since   int64          `json:"since"`
	Senses  []ReachSense   `json:"senses"`
	Nets    []ReachNetView `json:"nets"`
	At      int64          `json:"at"`
}

func ReachView(lang string) *ReachNow {
	r, now := reach, time.Now()
	v := &ReachNow{On: ReachOn(), Senses: []ReachSense{}, Nets: []ReachNetView{}, Servers: []ReachServer{}, Learn: reachLearnView(), At: now.Unix()}
	if id := LoadNodeIdentity(); id != nil {
		v.Member = id.Cluster
	}
	if !v.On {
		return v
	}
	nets := netNames()
	nodes := map[int]string{}
	for _, n := range activeNodes() {
		nodes[n.Id] = n.Name
	}
	r.mu.Lock()
	last := slices.Clone(r.last)
	v.Level = r.level
	hasWay := wayOut.state() != nil
	inIran := 0
	levels := map[int]int{}
	for id, w := range r.way {
		if nodes[id] != "" && len(w.targets) > 0 {
			hasWay = true
			inIran++
			levels[id] = LevelOK
		}
	}
	r.mu.Unlock()
	for _, f := range last {
		if id, _ := strconv.Atoi(f.Args["node"]); f.Sense == "way" && id > 0 {
			levels[id] = max(levels[id], f.Level)
		}
	}

	hour, recent := r.lanes(now.Add(-time.Hour)), r.recentLanes(now)
	day := r.lanes(now.Add(-24 * time.Hour))
	byNet := map[string]*ReachNetView{}
	for k, d := range day {
		if d.Node > 0 && nodes[d.Node] == "" {
			continue // a server that is gone
		}
		n := byNet[d.Net]
		if n == nil {
			n = &ReachNetView{ID: d.Net, Name: netName(lang, d.Net, nets)}
			byNet[d.Net] = n
		}
		l := ReachLane{Node: d.Node, Name: nodes[d.Node], State: "none"}
		if h := hour[k]; h != nil {
			l.OK, l.Bad, l.State = h.OK, h.Frozen+h.Mute, "open"
			n.Clients = max(n.Clients, h.Clients)
			if s := recent[k]; s != nil && s.judge() != "none" {
				l.Packets, l.KB = middle(s.Packs), s.KB
			}
		}
		for _, f := range last {
			if f.Sense == "conns" && f.Args["net"] == d.Net && f.Args["node"] == strconv.Itoa(d.Node) {
				l.Since, l.State = f.Since, f.Code
				if p, _ := strconv.Atoi(f.Args["n"]); p > 0 {
					l.Packets = p
				}
			}
		}
		n.Lanes = append(n.Lanes, l)
	}
	weight := func(n *ReachNetView) (w int) {
		for _, l := range n.Lanes {
			w += l.OK + l.Bad
			switch l.State {
			case "frozen", "mute":
				w += 1 << 30
			case "doubt":
				w += 1 << 20
			}
		}
		return w
	}
	for _, n := range byNet {
		sort.Slice(n.Lanes, func(i, j int) bool { return n.Lanes[i].Node < n.Lanes[j].Node })
		v.Nets = append(v.Nets, *n)
	}
	for _, n := range v.Nets {
		for _, l := range n.Lanes {
			if _, ok := levels[l.Node]; !ok && l.Node > 0 {
				levels[l.Node] = LevelNone
			}
		}
	}
	for id, l := range levels {
		if nodes[id] != "" {
			v.Servers = append(v.Servers, ReachServer{id, nodes[id], l})
		}
	}
	sort.Slice(v.Servers, func(i, j int) bool { return v.Servers[i].Node < v.Servers[j].Node })
	sort.Slice(v.Nets, func(i, j int) bool {
		a, b := weight(&v.Nets[i]), weight(&v.Nets[j])
		return a > b || a == b && v.Nets[i].ID < v.Nets[j].ID
	})

	blocks, answered := worldRoutes.state()
	seen := 0
	for _, s := range recent {
		seen += s.OK + s.Frozen + s.Mute
	}
	quiet := map[string]string{}
	if seen == 0 {
		quiet["conns"] = "connsNone"
	}
	doorAt, doorWell := doorTest.state()
	if !hearsStrangers() {
		quiet["door"] = "doorOff"
	} else if !doorAt.IsZero() && !doorWell {
		quiet["door"] = "doorDeaf"
	}
	if answered.IsZero() || now.Sub(answered) > time.Hour {
		quiet["routes"] = "routesNone"
		if !r.minds() {
			quiet["routes"] = "routesOff"
		}
	}
	if !hasWay {
		quiet["way"] = "wayOff"
	}
	for _, id := range []string{"conns", "door", "routes", "way"} {
		s := ReachSense{ID: id, Level: LevelOK}
		f := Finding{Sense: id, Code: id + "OK", Args: map[string]string{}}
		if c := quiet[id]; c != "" {
			s.Level, f.Code = LevelNone, c
		}
		switch f.Code {
		case "connsOK":
			fine := map[string]bool{}
			for _, l := range recent {
				if j := l.judge(); j != "none" && (nodes[l.Node] != "" || l.Node == 0) {
					was, seen := fine[l.Net]
					fine[l.Net] = j == "open" && (was || !seen)
				}
			}
			ok, all := 0, len(fine)
			for _, x := range fine {
				if x {
					ok++
				}
			}
			f.Args["n"], f.Args["m"] = strconv.Itoa(ok), strconv.Itoa(all)
		case "doorOK":
			var n int64
			database.GetDB().Model(&model.ReachVisit{}).Where("last >= ?", now.Add(-24*time.Hour).Unix()).Count(&n)
			if f.Args["n"] = fmt.Sprint(n); n == 0 {
				f.Code = "doorNone"
			}
		case "wayOK":
			if f.Args["n"] = strconv.Itoa(inIran); inIran > 1 {
				f.Code = "wayAllOK"
			}
		case "routesOK":
			f.Args["n"] = strconv.Itoa(len(blocks[0]) + len(blocks[1]))
		}
		for _, x := range last { // sorted, the worst first
			if x.Sense == id {
				f, s.Level, s.Since = x, x.Level, x.Since
				break
			}
		}
		if id == "door" && doorWell && s.Level > LevelNone {
			s.Checked = doorAt.Unix()
		}
		s.Title, s.Text = reachText(lang, f, nets)
		v.Senses = append(v.Senses, s)
		v.Learned = v.Learned || s.Level >= LevelOK && id != "door"
	}
	code := []string{"calm", "", ""}[v.Level]
	if v.Level == 0 && !v.Learned {
		code = "learning"
	}
	head := Finding{Code: code}
	if v.Level > 0 {
		head = last[0]
		v.Since = head.Since
	}
	v.Title, v.Text = reachText(lang, head, nets)
	alarmed := 0
	for _, s := range v.Senses {
		if s.Level == LevelAlarm {
			alarmed++
		}
	}
	if alarmed > 1 {
		v.Title, _ = reachText(lang, Finding{Code: "danger"}, nets)
		v.Text = ""
		for _, s := range v.Senses {
			if s.Level == LevelAlarm {
				v.Text += s.Title + ". "
			}
		}
		v.Text = strings.TrimSpace(v.Text)
	}
	return v
}

func hearsStrangers() bool {
	var n int64
	database.GetDB().Model(&model.Inbound{}).Where("enable = ? AND stream_settings LIKE ?", true, `%"reality"%`).Count(&n)
	return n > 0 && (&XrayService{}).IsXrayRunning() && p.ObservesRejections()
}

type ReachSpan struct {
	State string `json:"s"`
	OK    int    `json:"ok"`
	Bad   int    `json:"bad"`
}

type ReachTrack struct {
	Node  int         `json:"node"`
	Name  string      `json:"name"`
	Spans []ReachSpan `json:"spans"`
}

type ReachPerson struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

type ReachNetDetail struct {
	From   int64         `json:"from"`
	Step   int64         `json:"step"`
	Tracks []ReachTrack  `json:"tracks"`
	People []ReachPerson `json:"people"`
}

const reachStep = 600

// ReachNetwork is the last day of one network.
func ReachNetwork(asn string) *ReachNetDetail {
	now := time.Now().Unix()
	d := &ReachNetDetail{From: now/reachStep*reachStep - 143*reachStep, Step: reachStep, Tracks: []ReachTrack{}, People: []ReachPerson{}}
	var rows []model.ReachMinute
	database.GetDB().Where("net = ? AND at >= ?", asn, d.From).Order("node, at").Find(&rows)
	names := map[int]string{}
	for _, n := range activeNodes() {
		names[n.Id] = n.Name
	}
	for _, m := range rows {
		if m.Node > 0 && names[m.Node] == "" {
			continue
		}
		if n := len(d.Tracks); n == 0 || d.Tracks[n-1].Node != m.Node {
			d.Tracks = append(d.Tracks, ReachTrack{Node: m.Node, Name: names[m.Node], Spans: make([]ReachSpan, 144)})
		}
		i := (m.At - d.From) / reachStep
		if i < 0 || i > 143 {
			continue
		}
		s := &d.Tracks[len(d.Tracks)-1].Spans[i]
		s.OK, s.Bad = s.OK+m.OK, s.Bad+m.Frozen+m.Mute
	}
	for _, t := range d.Tracks {
		for i := range t.Spans {
			s := &t.Spans[i]
			switch all := s.OK + s.Bad; {
			case all == 0:
				s.State = "none"
			case s.Bad >= 2 && s.Bad*2 >= all:
				s.State = "bad"
			case s.Bad > 0 && s.Bad*5 >= all*2:
				s.State = "doubt"
			default:
				s.State = "ok"
			}
		}
	}
	reach.mu.Lock()
	for name, n := range reach.names[laneKey(0, asn)] {
		d.People = append(d.People, ReachPerson{name, n})
	}
	reach.mu.Unlock()
	sort.Slice(d.People, func(i, j int) bool {
		return d.People[i].N > d.People[j].N || d.People[i].N == d.People[j].N && d.People[i].Name < d.People[j].Name
	})
	d.People = d.People[:min(len(d.People), 8)]
	return d
}

type ReachVisitView struct {
	model.ReachVisit
	Net     string `json:"net"`
	Country string `json:"country"`
	Home    bool   `json:"home"` // a network clients use too
}

type ReachWayView struct {
	Server  string      `json:"server"`
	At      int64       `json:"at"`
	Silent  bool        `json:"silent"`
	Targets []WayTarget `json:"targets"`
}

type ReachRouteView struct {
	routeBlock
	Family string `json:"family"`
	Net    string `json:"net"`
}

type ReachEventView struct {
	Sense string `json:"sense"`
	Level int    `json:"level"`
	Title string `json:"title"`
	At    int64  `json:"at"`
	Until int64  `json:"until"`
}

// ReachDetails is what lies behind one sense, or the list of what happened.
func ReachDetails(what, lang string) any {
	db, nets := database.GetDB(), netNames()
	switch what {
	case "door":
		var l []model.ReachVisit
		db.Where("last >= ?", time.Now().Add(-7*24*time.Hour).Unix()).Order("reason = 'knew' DESC, last DESC").Limit(60).Find(&l)
		out := []ReachVisitView{}
		reach.mu.Lock()
		usual := maps.Clone(reach.usual)
		reach.mu.Unlock()
		for _, x := range l {
			out = append(out, ReachVisitView{x, netName(lang, x.ASN, nets), nets[x.ASN].Country, usual[x.ASN]})
		}
		sort.SliceStable(out, func(i, j int) bool {
			a, b := out[i], out[j]
			return (a.Reason == "knew") && (b.Reason == "knew") && a.Country == "IR" && b.Country != "IR"
		})
		return out
	case "routes":
		blocks, _ := worldRoutes.state()
		out := []ReachRouteView{}
		for _, l := range blocks {
			for _, b := range l {
				if b.At > 0 {
					out = append(out, ReachRouteView{b, blockFamily(b.Prefix), netName(lang, b.ASN, nets)})
				}
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].Gone > 0 && out[j].Gone == 0 })
		return out
	case "way":
		out := []ReachWayView{}
		if t := wayOut.state(); t != nil {
			out = append(out, ReachWayView{Server: "", At: time.Now().Unix(), Targets: t})
		}
		reach.mu.Lock()
		defer reach.mu.Unlock()
		for _, n := range activeNodes() {
			if w, ok := reach.way[n.Id]; ok && len(w.targets) > 0 {
				out = append(out, ReachWayView{n.Name, w.at.Unix(), time.Since(w.at) > 4*time.Minute, w.targets})
			}
		}
		return out
	case "events":
		var l []model.ReachEvent
		db.Order("at DESC, id DESC").Limit(60).Find(&l)
		out := []ReachEventView{}
		for _, e := range l {
			f := Finding{Sense: e.Sense, Level: e.Level, Code: e.Code}
			_ = json.Unmarshal([]byte(e.Args), &f.Args)
			t, _ := reachText(lang, f, nets)
			out = append(out, ReachEventView{e.Sense, e.Level, t, e.At, e.Until})
		}
		return out
	}
	return nil
}
