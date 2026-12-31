package service

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	mrand "math/rand"

	"github.com/alireza0/x-ui/logger"

	"golang.org/x/net/proxy"
)

// Choosing the way. The one in use is checked every second and the ones
// standing by less often. A check without an answer is followed by three more
// almost at once, and when none of those comes back either, the way is lost:
// new connections take the best of the others that answered just now, and the
// ones hanging in the dead way are closed, so that the apps open them again
// instead of waiting. A way that only got worse is left without cutting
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
	okAt    time.Time
	asking  bool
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
	wayAskEvery   = time.Second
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
	side      string
	mu        sync.Mutex
	spec      CarrySpec
	core      *wayCore
	called    int64     // at the exit: the entry's core that ours has called
	calledBy  int64     // and which start of ours did
	tryAt     time.Time // when a port that was taken is looked at again
	door      int
	pass      string
	ways      map[string]*wayLive
	cur       string
	switches  []WaySwitch
	conns     map[string]map[net.Conn]struct{}
	cancel    context.CancelFunc
	target    string // an inbound behind this tunnel, for servers that answer no checks
	bulkAt    time.Time
	muteAt    time.Time
	round     time.Time // when the present checks began
	busy      bool      // measuring, or asking for the door
	theirs    exitDoor
	deaf      int      // looks in a row at a door that hears no notes
	line      net.Conn // stays open for checks
	lineWay   string
	lineAsked int
	short     bool // the exit answers one question per connection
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
	doors.apply(cs)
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

func (c *carry) coreBegan() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.core == nil {
		return 0
	}
	return c.core.began.Load()
}

// entryCore hears from the entry which core it runs. A core that started anew
// there knows nothing of the calls ours keeps open. Over mKCP it answers their
// signs of life all the same, so ours would hold them for good, and the ways
// "call" and "ping" stay dead. Ours then calls again, unless clients are on one
// of the ways it carries that did come back.
func (c *carry) entryCore(id int64, way string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.spec.Side == "entry" || c.core == nil {
		return
	}
	if id == 0 {
		id = -1 // none yet, or a version that does not say; the next one is new
	}
	ours := c.core.began.Load()
	if c.called == 0 || c.calledBy != ours {
		c.called, c.calledBy = id, ours // ours has started since, and calls that one
		return
	}
	if id == c.called {
		return
	}
	if way == wayCover || way == wayQuic {
		return // once the clients are back on GRE
	}
	c.called = id
	if slices.ContainsFunc(c.spec.Ways, func(w WaySpec) bool { return w.Kind == wayCall || w.Kind == wayPing }) {
		c.core.again()
		logger.Infof("tunnel %s: the entry server started anew, calling it again", c.spec.Device)
	}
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
	defer c.hangUp()
	for n := 0; ; n++ {
		var others sync.WaitGroup
		c.mu.Lock()
		now := time.Now()
		c.round = now
		cur := c.ways[c.cur]
		doubt := cur == nil || !cur.up()
		for kind, l := range c.ways {
			if l.err != "" || kind == c.cur || l.asking || !doubt && now.Before(l.nextAsk) {
				continue
			}
			l.nextAsk = now.Add(wayIdleEvery + time.Duration(mrand.Int63n(int64(5*time.Second))))
			if !l.seen && l.bad < 15 {
				l.nextAsk = now // just started: it takes a moment until the exit has called
			}
			l.asking = true
			others.Go(func() {
				rtt, err := c.check(ctx, kind, wayAskLimit)
				c.mu.Lock()
				l.asking = false
				c.mu.Unlock()
				if ctx.Err() == nil {
					c.note(kind, rtt, err)
				}
			})
		}
		kind, sure, patience := c.cur, cur != nil && cur.bad > 0, wayAskLimit
		if cur != nil {
			patience = cur.patience()
		}
		ask := cur != nil && cur.err == ""
		c.mu.Unlock()
		if ask {
			var rtt time.Duration
			var err error
			if sure {
				rtt, err = c.surely(ctx, kind, patience)
			} else {
				rtt, err = c.askLine(ctx, kind, patience, n%5 == 0)
			}
			if ctx.Err() == nil {
				c.note(kind, rtt, err)
			}
		}
		if ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		lost := cur == nil || cur.bad > 0 || cur.err != ""
		first := cur != nil && cur.bad == 1
		c.mu.Unlock()
		if lost && !first { // who else is there? they were asked at the same time
			all := make(chan struct{})
			go func() { others.Wait(); close(all) }()
			select {
			case <-all:
			case <-time.After(700 * time.Millisecond):
			}
		}
		c.decide(time.Now())
		c.aside(ctx)
		if first {
			continue // make sure at once
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wayAskEvery + time.Duration(mrand.Int63n(int64(wayAskEvery/3)))):
		}
	}
}

// aside does what may take longer, without holding the checks up.
func (c *carry) aside(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busy {
		return
	}
	c.busy = true
	go func() {
		c.askDoor(ctx)
		c.measure(ctx)
		c.mu.Lock()
		c.busy = false
		c.mu.Unlock()
	}()
}

// patience is how long an answer over this way may take. Where packets get
// lost anyway (more than the one just now), one that comes late says little.
func (w *wayLive) patience() time.Duration {
	if w.rtt < 0 || w.loss > .12 {
		return wayAskLimit
	}
	return min(max(time.Duration(w.rtt*4)*time.Millisecond+500*time.Millisecond, 900*time.Millisecond), wayAskLimit)
}

// askLine checks the way in use over a line that stays open, which costs two
// small packets; now and then over a new one, as clients open them.
func (c *carry) askLine(ctx context.Context, kind string, limit time.Duration, fresh bool) (time.Duration, error) {
	c.mu.Lock()
	sp, line, short := c.spec, c.line, c.short
	if fresh || c.lineWay != kind || short {
		line = nil
	}
	c.mu.Unlock()
	if line != nil {
		_, took, err := askExit(line, sp.Key, askEcho, 1, limit)
		if err == nil {
			c.mu.Lock()
			c.lineAsked++
			c.mu.Unlock()
			return took, nil
		}
		c.hangUp()
		if !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) && !errors.Is(err, net.ErrClosed) {
			return 0, err
		}
		c.mu.Lock()
		c.short = c.lineAsked == 0 // an older exit answers once and hangs up
		short = c.short
		c.mu.Unlock()
	}
	if short || fresh {
		return c.check(ctx, kind, limit)
	}
	dctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	conn, err := c.dial(dctx, kind, net.JoinHostPort(sp.Exit, strconv.Itoa(sp.Echo)))
	if err == nil {
		var took time.Duration
		if _, took, err = askExit(conn, sp.Key, askEcho, 1, limit); err == nil {
			c.hangUp()
			c.mu.Lock()
			c.line, c.lineWay, c.lineAsked = conn, kind, 0
			c.mu.Unlock()
			return took, nil
		}
		conn.Close()
	}
	if kind == wayGRE { // nothing may answer checks there; the inbound does
		return c.check(ctx, kind, limit)
	}
	return 0, err
}

func (c *carry) hangUp() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.line != nil {
		c.line.Close()
		c.line = nil
	}
}

// surely asks three times, almost at once, and one answer is enough: a lost
// packet must not look like a lost way.
func (c *carry) surely(ctx context.Context, kind string, limit time.Duration) (time.Duration, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		d   time.Duration
		err error
	}
	waits := []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond}
	ch := make(chan res, len(waits))
	for _, w := range waits {
		go func() {
			select {
			case <-ctx.Done():
				ch <- res{0, ctx.Err()}
				return
			case <-time.After(w):
			}
			d, err := c.check(ctx, kind, limit)
			ch <- res{d, err}
		}()
	}
	var last error
	for range waits {
		r := <-ch
		if r.err == nil {
			return r.d, nil
		}
		last = r.err
	}
	return 0, last
}

// check asks the exit for a sign of life over one way, on a new connection.
func (c *carry) check(ctx context.Context, kind string, limit time.Duration) (time.Duration, error) {
	c.mu.Lock()
	sp, target := c.spec, c.target
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	one := func() (time.Duration, error) {
		conn, err := c.dial(ctx, kind, net.JoinHostPort(sp.Exit, strconv.Itoa(sp.Echo)))
		if err != nil {
			return 0, err
		}
		defer conn.Close()
		defer context.AfterFunc(ctx, func() { conn.Close() })()
		_, took, err := askExit(conn, sp.Key, askEcho, 1, limit)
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
		l.okAt = time.Now()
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
		// its last answer may be older than what stopped the present way
		if cur := c.ways[c.cur]; l.okAt.Before(c.round) && cur != nil && cur.err == "" && cur.bad > 0 && cur.bad < 4 {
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
		case cur.loss > .15 && cur.good < 130 && well > time.Minute && l.calm() < cur.cost()*.6:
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
	raw := &plainDialer{}
	s, err := proxy.SOCKS5("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(door)), &proxy.Auth{User: kind, Password: pass}, raw)
	if err != nil {
		return nil, err
	}
	if _, err = s.(proxy.ContextDialer).DialContext(ctx, "tcp", target); err != nil {
		return nil, err
	}
	return raw.conn, nil
}

// plainDialer keeps the TCP connection itself. What the SOCKS client hands out
// is a wrapper that cannot be closed in one direction: the end of a client's
// connection was not passed on, and it stayed until relayDrainTimeout. After a
// change of the way, those filled the places one address has.
type plainDialer struct{ conn net.Conn }

func (d *plainDialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, addr)
}

func (d *plainDialer) DialContext(ctx context.Context, network, addr string) (c net.Conn, err error) {
	c, err = (&net.Dialer{KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
	d.conn = c
	return c, err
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

// dialExit reaches a port of the server at the other end of one tunnel.
func (s *carrySet) dialExit(ctx context.Context, pair, port int) (net.Conn, error) {
	c := s.of(pair)
	if c == nil || !c.entry() || c.use() == "" {
		return nil, errors.New("no tunnel leads there")
	}
	return c.dial(ctx, c.use(), net.JoinHostPort(c.plan().Exit, strconv.Itoa(port)))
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
			one = func() (time.Duration, error) { return c.check(context.Background(), way, wayAskLimit) }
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
