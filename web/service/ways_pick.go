package service

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	mrand "math/rand"

	"github.com/alireza0/x-ui/logger"

	"golang.org/x/net/proxy"
)

// Choosing the way. The one in use is checked every few seconds and the ones
// standing by less often. Two failed checks, each with an answer of its own to
// wait for, end it: new connections take the best of the others at once, and
// the ones hanging in the dead way are closed, so that the apps open them
// again instead of waiting. A way that only got worse is left without cutting
// anybody. The former way gets its place back once it has done well for a
// while, and each time it fails again that takes longer.

// WayState is how one way does, as the entry sees it.
type WayState struct {
	Kind  string  `json:"kind"`
	OK    bool    `json:"ok"`
	RTT   int     `json:"rtt"`             // ms, -1: no answer yet
	Loss  float64 `json:"loss"`            // share of failed checks lately
	KBps  int     `json:"kbps,omitempty"`  // the last time it was measured
	Wait  bool    `json:"wait,omitempty"`  // just started, still trying
	Error string  `json:"error,omitempty"` // why it cannot run here
}

// WaySwitch is one change of the way.
type WaySwitch struct {
	At   int64  `json:"at"`
	From string `json:"from"`
	To   string `json:"to"`
	Why  string `json:"why"` // dead, stalled, worse, back, set
}

type wayLive struct {
	kind    string
	err     string // cannot run here
	good    int    // checks in a row
	bad     int
	seen    bool
	rtt     float64 // ms
	loss    float64
	kbps    int
	since   time.Time // answering without a break since
	restAt  time.Time // not before, after it failed in use
	strikes int
	nextAsk time.Time
	flows   []bool // of the last connections: did anything come back
	trace   []int  // the last checks in 0.1 ms, -1 = lost
}

func (w *wayLive) up() bool { return w.err == "" && w.good > 0 }

// cost is what a way is worth: its delay, its losses, and how much it costs to run.
func (w *wayLive) cost() float64 { return w.calm() + w.loss*2000 }

// calm is the same for a way that lost nothing for a while.
func (w *wayLive) calm() float64 {
	return w.rtt + map[string]float64{wayCover: 40, wayQuic: 40, wayCall: 150, wayPing: 300}[w.kind]
}

func (w *wayLive) rank() int { return slices.Index(wayKinds, w.kind) }

const (
	wayAskEvery   = 2 * time.Second
	wayIdleEvery  = 15 * time.Second
	wayAskLimit   = 2200 * time.Millisecond
	wayHomeAfter  = 10 * time.Minute // a preferred way does well this long before it is used again
	wayRest       = 5 * time.Minute  // doubled with every failure in use
	wayRestMax    = 2 * time.Hour
	wayBulkEvery  = 2 * time.Minute
	wayBulkBytes  = 96 << 10
	wayBulkLimit  = 12 * time.Second
	waySwitchKeep = 12
)

// carry is one tunnel's ways on this server.
type carry struct {
	side     string
	mu       sync.Mutex
	spec     CarrySpec
	core     *wayCore
	tryAt    time.Time // when a port that was taken is looked at again
	door     int
	pass     string
	ways     map[string]*wayLive
	cur      string
	switches []WaySwitch
	conns    map[string]map[net.Conn]struct{}
	cancel   context.CancelFunc
	target   string // an inbound behind this tunnel, for servers that answer no checks
	bulkAt   time.Time
	muteAt   time.Time
}

type carrySet struct {
	applyMu sync.Mutex // one plan at a time; stopping a core takes a moment
	mu      sync.Mutex
	run     map[int]*carry
	echoes  echoSet
}

var carries = &carrySet{run: map[int]*carry{}}

func (s *carrySet) of(pair int) *carry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run[pair]
}

// Apply makes the ways match a complete list. An unchanged tunnel is not touched.
func (s *carrySet) Apply(cs []CarrySpec) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	s.echoes.apply(cs)
	want := map[int]CarrySpec{}
	for _, c := range cs {
		want[c.Pair] = c
	}
	var gone, fresh []*carry
	s.mu.Lock()
	for pair, c := range s.run {
		if w, ok := want[pair]; !ok || w.Side != c.side {
			gone = append(gone, c)
			delete(s.run, pair)
		}
	}
	for pair, w := range want {
		if s.run[pair] == nil {
			c := &carry{side: w.Side, ways: map[string]*wayLive{}, conns: map[string]map[net.Conn]struct{}{}, cur: wayGRE, pass: newDoorPass(), spec: w}
			s.run[pair] = c
			fresh = append(fresh, c)
		}
	}
	s.mu.Unlock()
	for _, c := range gone {
		c.close()
	}
	changed := len(gone)+len(fresh) > 0
	for pair, w := range want {
		if s.of(pair).set(w) {
			changed = true
		}
	}
	for _, c := range fresh {
		if c.entry() {
			ctx, cancel := context.WithCancel(context.Background())
			c.cancel = cancel
			go c.watch(ctx)
		}
	}
	if changed {
		(&FirewallService{}).SyncAsync()
	}
}

func (c *carry) entry() bool { return c.side == "entry" }

// all lists the running ones.
func (s *carrySet) all() []*carry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*carry, 0, len(s.run))
	for _, c := range s.run {
		out = append(out, c)
	}
	return out
}

func (c *carry) plan() CarrySpec {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spec
}

func (c *carry) close() {
	if c.cancel != nil {
		c.cancel()
	}
	c.mu.Lock()
	core := c.core
	c.core = nil
	c.mu.Unlock()
	core.stop()
}

// set takes a new plan over and reports whether the core was started again.
func (c *carry) set(w CarrySpec) bool {
	c.mu.Lock()
	old := c.spec
	c.spec = w
	usable := w
	usable.Ways = []WaySpec{}
	key := w
	key.Smart, key.Fixed, key.Main = false, "", 0
	same := c.core != nil && carriesEqual([]CarrySpec{key}, []CarrySpec{func() CarrySpec {
		o := old
		o.Smart, o.Fixed, o.Main = false, "", 0
		return o
	}()})
	if same && c.cur == wayGRE && c.missing() && time.Now().After(c.tryAt) {
		same = false // a port that was taken may be free by now
	}
	if same || len(w.Ways) == 0 && c.core == nil && len(c.ways) > 0 {
		c.settle()
		c.mu.Unlock()
		return false
	}
	core := c.core
	c.core = nil
	c.tryAt = time.Now().Add(5 * time.Minute)
	c.mu.Unlock()
	core.stop() // its ports are free again before they are looked at
	errs := map[string]string{}
	for _, x := range w.Ways {
		if w.Side == "entry" {
			if e := wayUsable(x); e != "" {
				errs[x.Kind] = e
				continue
			}
		} else if x.Kind == wayPing && pingUsable() != "" {
			continue
		}
		usable.Ways = append(usable.Ways, x)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kinds := []string{wayGRE}
	for _, x := range w.Ways {
		kinds = append(kinds, x.Kind)
	}
	for k := range c.ways {
		if !slices.Contains(kinds, k) {
			delete(c.ways, k)
		}
	}
	for _, k := range kinds {
		if c.ways[k] == nil {
			c.ways[k] = &wayLive{kind: k, rtt: -1}
		}
		l := c.ways[k]
		if k != wayGRE { // it starts from nothing again
			l.good, l.bad, l.err, l.seen, l.rtt, l.nextAsk = 0, 0, errs[k], false, -1, time.Now().Add(4*time.Second)
		}
	}
	c.settle()
	if g := c.ways[wayGRE]; w.Smart && c.cur != wayGRE && g.up() {
		c.move(wayGRE, "back", true) // the core starts anew; nobody waits for that
	}
	if len(usable.Ways) == 0 {
		return true
	}
	c.door = pickFreeLocalPort(21000, 8000)
	conf, err := wayCoreConfig(usable, c.door, c.pass)
	if err != nil {
		logger.Warning("tunnels: ", err)
		return true
	}
	c.core = startWayCore(conf, w.Device)
	return true
}

func (c *carry) missing() bool {
	for _, l := range c.ways {
		if l.err == wayBusy {
			return true
		}
	}
	return false
}

// settle keeps the way in use a possible one. Called with the lock held.
func (c *carry) settle() {
	want := c.cur
	if !c.spec.Smart {
		want = c.spec.Fixed
		if want == "" {
			want = wayGRE
		}
	}
	if c.ways[want] == nil {
		want = wayGRE
	}
	if want != c.cur {
		c.move(want, "set", false)
	}
}

// move changes the way in use. Called with the lock held.
func (c *carry) move(to, why string, cut bool) {
	from := c.cur
	c.cur = to
	c.switches = append(c.switches, WaySwitch{At: time.Now().Unix(), From: from, To: to, Why: why})
	if len(c.switches) > waySwitchKeep {
		c.switches = c.switches[1:]
	}
	c.bulkAt = time.Now().Add(30 * time.Second)
	if l := c.ways[to]; l != nil {
		l.flows = nil
	}
	logger.Infof("tunnel %s: now over %s, before %s (%s)", c.spec.Device, to, from, why)
	if cut {
		for conn := range c.conns[from] {
			_ = conn.Close()
		}
		delete(c.conns, from)
	}
}

// watch checks the ways until the tunnel goes.
func (c *carry) watch(ctx context.Context) {
	for {
		var wg sync.WaitGroup
		c.mu.Lock()
		now := time.Now()
		doubt := c.ways[c.cur] == nil || !c.ways[c.cur].up()
		for kind, l := range c.ways {
			if l.err != "" || kind != c.cur && !doubt && now.Before(l.nextAsk) {
				continue
			}
			l.nextAsk = now.Add(wayIdleEvery + time.Duration(mrand.Int63n(int64(5*time.Second))))
			if !l.seen && l.bad < 15 {
				l.nextAsk = now // just started: it takes a moment until the exit has called
			}
			wg.Go(func() {
				rtt, err := c.check(ctx, kind)
				if ctx.Err() == nil {
					c.note(kind, rtt, err)
				}
			})
		}
		c.mu.Unlock()
		wg.Wait()
		if ctx.Err() != nil {
			return
		}
		c.decide(time.Now())
		c.measure(ctx)
		wait := wayAskEvery + time.Duration(mrand.Int63n(int64(time.Second)))
		c.mu.Lock()
		if l := c.ways[c.cur]; l != nil && l.bad == 1 {
			wait = 700 * time.Millisecond // make sure quickly
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// check asks the exit for a sign of life over one way.
func (c *carry) check(ctx context.Context, kind string) (time.Duration, error) {
	c.mu.Lock()
	sp, target := c.spec, c.target
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, wayAskLimit)
	defer cancel()
	one := func() (time.Duration, error) {
		conn, err := c.dial(ctx, kind, net.JoinHostPort(sp.Exit, strconv.Itoa(sp.Echo)))
		if err != nil {
			return 0, err
		}
		defer conn.Close()
		_, took, err := askExit(conn, sp.Key, askEcho, 1, wayAskLimit)
		return took, err
	}
	if kind != wayGRE || target == "" {
		return one()
	}
	// an older exit, or one whose firewall is kept by hand, answers no checks:
	// its inbound does
	type res struct {
		d   time.Duration
		err error
	}
	ch := make(chan res, 2)
	go func() { d, err := one(); ch <- res{d, err} }()
	go func() {
		start := time.Now()
		conn, err := c.dial(ctx, kind, target)
		if err == nil {
			conn.Close()
		}
		ch <- res{time.Since(start), err}
	}()
	r := <-ch
	if r.err != nil {
		r = <-ch
	}
	return r.d, r.err
}

func (c *carry) note(kind string, rtt time.Duration, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.ways[kind]
	if l == nil {
		return
	}
	t := -1
	if err == nil {
		t = int(rtt.Microseconds() / 100)
	}
	if l.trace = append(l.trace, t); len(l.trace) > qualityWindow {
		l.trace = l.trace[1:]
	}
	lost := 0.0
	if err != nil {
		lost = 1
		l.good = 0
		l.bad++
		l.since = time.Time{}
	} else {
		if l.good == 0 {
			l.since = time.Now()
		}
		l.good++
		l.bad = 0
		ms := float64(rtt.Microseconds()) / 1000
		if l.rtt < 0 {
			l.rtt = ms
		} else {
			l.rtt += (ms - l.rtt) * .2
		}
	}
	if l.seen {
		l.loss += (lost - l.loss) * .1
	} else if err == nil {
		l.seen = true
	}
}

// best is the way to go to when the one in use is lost.
func (c *carry) best(now time.Time) *wayLive {
	var out *wayLive
	for _, l := range c.ways {
		if l.kind == c.cur || !l.up() {
			continue
		}
		if out == nil {
			out = l
			continue
		}
		if a, b := now.Before(l.restAt), now.Before(out.restAt); a != b {
			if b {
				out = l
			}
			continue
		}
		if l.cost() < out.cost() {
			out = l
		}
	}
	return out
}

func (c *carry) decide(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.spec.Smart {
		return
	}
	cur := c.ways[c.cur]
	if cur == nil {
		c.settle()
		return
	}
	if cur.bad >= 2 || cur.err != "" {
		if to := c.best(now); to != nil {
			c.fail(cur, now)
			c.move(to.kind, "dead", true)
		}
		return
	}
	if !cur.up() {
		return
	}
	for _, l := range c.ways {
		if l == cur || !l.up() || now.Before(l.restAt) || l.since.IsZero() {
			continue
		}
		well := now.Sub(l.since)
		switch {
		case l.rank() < cur.rank() && well > wayHomeAfter && l.calm() <= cur.cost()+50:
			l.loss = 0
			c.move(l.kind, "back", false)
			return
		case cur.loss > .15 && cur.good < 60 && well > time.Minute && l.calm() < cur.cost()*.6:
			c.fail(cur, now)
			c.move(l.kind, "worse", false)
			return
		}
	}
	if !cur.since.IsZero() && now.Sub(cur.since) > 6*time.Hour {
		cur.strikes = 0
	}
}

func (c *carry) fail(l *wayLive, now time.Time) {
	rest := wayRest << min(l.strikes, 6)
	l.strikes++
	l.restAt = now.Add(min(rest, wayRestMax))
}

// measure loads a piece through the way in use now and then, and at once when
// the users' connections go silent on it: a filter may let checks pass and
// hold back everything longer.
func (c *carry) measure(ctx context.Context) {
	c.mu.Lock()
	kind, l, now := c.cur, c.ways[c.cur], time.Now()
	quiet := 0
	if l != nil {
		for _, ok := range l.flows {
			if !ok {
				quiet++
			}
		}
	}
	doubt := l != nil && len(l.flows) >= 8 && quiet*10 >= len(l.flows)*6 && now.Sub(c.muteAt) > time.Minute
	due := l != nil && l.up() && (doubt || now.After(c.bulkAt))
	if due {
		c.bulkAt = now.Add(wayBulkEvery + time.Duration(mrand.Int63n(int64(30*time.Second))))
		if doubt {
			c.muteAt = now
		}
	}
	c.mu.Unlock()
	if !due {
		return
	}
	speed, err := c.bulk(ctx, kind)
	if ctx.Err() != nil {
		return
	}
	if err != nil { // once more: a single break proves nothing
		speed, err = c.bulk(ctx, kind)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ways[kind] != l || ctx.Err() != nil {
		return
	}
	if err == nil {
		l.kbps = speed
		if doubt {
			l.flows = nil
		}
		return
	}
	if errors.Is(err, errNoBulk) || !c.spec.Smart || c.cur != kind {
		return
	}
	if to := c.best(time.Now()); to != nil {
		c.fail(l, time.Now())
		l.loss = max(l.loss, .5)
		l.since = time.Now()
		c.move(to.kind, "stalled", true)
	}
}

var errNoBulk = errors.New("nothing answers there")

func (c *carry) bulk(ctx context.Context, kind string) (int, error) {
	c.mu.Lock()
	sp := c.spec
	c.mu.Unlock()
	dctx, cancel := context.WithTimeout(ctx, wayAskLimit)
	defer cancel()
	conn, err := c.dial(dctx, kind, net.JoinHostPort(sp.Exit, strconv.Itoa(sp.Echo)))
	if err != nil {
		return 0, errNoBulk
	}
	defer conn.Close()
	n, took, err := askExit(conn, sp.Key, askBulk, wayBulkBytes, wayBulkLimit)
	if err != nil && took == 0 {
		return 0, errNoBulk // not even its first word: the checks judge that
	}
	if err != nil {
		return 0, err
	}
	return int(float64(n) / 1024 / max(took.Seconds(), .001)), nil
}

// dial opens a connection to an address at the exit over one way.
func (c *carry) dial(ctx context.Context, kind, target string) (net.Conn, error) {
	c.mu.Lock()
	sp, door, pass := c.spec, c.door, c.pass
	c.mu.Unlock()
	if kind == wayGRE {
		d := net.Dialer{KeepAlive: 30 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(sp.Entry)}, Control: bindToDevice(sp.Device)}
		return d.DialContext(ctx, "tcp4", target)
	}
	if door == 0 {
		return nil, errors.New("this way is not ready")
	}
	s, err := proxy.SOCKS5("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(door)), &proxy.Auth{User: kind, Password: pass}, &net.Dialer{KeepAlive: 30 * time.Second})
	if err != nil {
		return nil, err
	}
	return s.(proxy.ContextDialer).DialContext(ctx, "tcp", target)
}

// use tells which way new connections take, "" while none works.
func (c *carry) use() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.ways[c.cur]
	if l == nil || l.err != "" || l.bad >= 2 || c.cur != wayGRE && l.good == 0 && !l.seen {
		return ""
	}
	return c.cur
}

// hold keeps a connection's record for as long as it lasts, so that it can be
// closed when its way dies.
func (c *carry) hold(kind string, conn net.Conn) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conns[kind] == nil {
		c.conns[kind] = map[net.Conn]struct{}{}
	}
	c.conns[kind][conn] = struct{}{}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.conns[kind], conn)
	}
}

// flow records whether anything came back over a finished connection.
func (c *carry) flow(kind string, up, down int64, took time.Duration) {
	if up == 0 || down == 0 && took < 4*time.Second {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if l := c.ways[kind]; l != nil {
		l.flows = append(l.flows, down > 0)
		if len(l.flows) > 20 {
			l.flows = l.flows[1:]
		}
	}
}

func (c *carry) setTarget(t string) {
	c.mu.Lock()
	c.target = t
	c.mu.Unlock()
}

// samples are the last checks of the way in use.
func (c *carry) samples() (string, []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if l := c.ways[c.cur]; l != nil {
		return c.cur, slices.Clone(l.trace)
	}
	return c.cur, nil
}

// states lists the ways as the servers page shows them.
func (c *carry) states() (cur string, ways []WayState, switches []WaySwitch, smart bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range wayKinds {
		l := c.ways[k]
		if l == nil {
			continue
		}
		st := WayState{Kind: k, OK: l.up(), RTT: -1, Loss: float64(int(l.loss*1000)) / 1000, KBps: l.kbps, Error: l.err, Wait: !l.seen && l.bad < 15}
		if l.rtt >= 0 && l.up() {
			st.RTT = max(int(l.rtt+.5), 1)
		}
		ways = append(ways, st)
	}
	return c.cur, ways, slices.Clone(c.switches), c.spec.Smart
}

// Ports lists what the ways listen on here, for the firewall.
func (s *carrySet) Ports() (tcp, udp []int) {
	for _, c := range s.all() {
		if !c.entry() {
			continue
		}
		for _, w := range c.plan().Ways {
			switch w.Kind {
			case wayCover:
				tcp = append(tcp, w.Port)
			case wayQuic, wayCall:
				udp = append(udp, w.Port)
			}
		}
	}
	return tcp, udp
}

// checksAt lists where this server answers checks: port by tunnel device.
func (s *carrySet) checksAt() map[string]int {
	out := map[string]int{}
	for _, c := range s.all() {
		if p := c.plan(); p.Side == "exit" && p.Echo > 0 {
			out[p.Device] = p.Echo
		}
	}
	return out
}

// dialMain reaches the main panel's server network over a tunnel, for when
// the direct way there is filtered.
func (s *carrySet) dialMain(ctx context.Context) (net.Conn, error) {
	for _, c := range s.all() {
		p := c.plan()
		if way := c.use(); c.entry() && p.Main > 0 && way != "" {
			return c.dial(ctx, way, net.JoinHostPort(p.Exit, strconv.Itoa(p.Main)))
		}
	}
	return nil, errors.New("no tunnel leads to the main panel")
}

// Trial is the answer to "test the connection" on a server of the network.
type Trial struct {
	OK bool `json:"ok"`
	MS int  `json:"ms"`
}

// TryLink sends a few questions over a tunnel, the way users' connections go
// now, or without one opens connections to the main panel.
func TryLink(name string) Trial {
	var one func() (time.Duration, error)
	for _, c := range carries.all() {
		if c.entry() && c.plan().Device == name {
			way := c.use()
			if way == "" {
				return Trial{}
			}
			one = func() (time.Duration, error) { return c.check(context.Background(), way) }
		}
	}
	if one == nil {
		id := LoadNodeIdentity()
		if id == nil {
			return Trial{}
		}
		one = func() (time.Duration, error) {
			start := time.Now()
			c, err := net.DialTimeout("tcp", id.Addr, 4*time.Second)
			if err != nil {
				return 0, err
			}
			c.Close()
			return time.Since(start), nil
		}
	}
	good, sum := 0, time.Duration(0)
	for range 5 {
		if d, err := one(); err == nil {
			good++
			sum += d
		}
		time.Sleep(150 * time.Millisecond)
	}
	if good < 3 {
		return Trial{}
	}
	return Trial{OK: true, MS: max(int((sum / time.Duration(good)).Milliseconds()), 1)}
}
