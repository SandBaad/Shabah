package service

import (
	"context"
	"errors"
	"hash/fnv"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/alireza0/x-ui/logger"
)

// ---------------------------------------------------------------------------
// Where a route leads: the exit, and the backup that holds the same users.
// The entry finds out by itself which of them is there, so users change over
// within seconds even when nobody and nothing else is left to tell it.
// ---------------------------------------------------------------------------

// RelayEnd is one server a route may lead to.
type RelayEnd struct {
	Target string `json:"target"`
	Pair   int    `json:"pair,omitempty"` // private: over this tunnel only
	Local  string `json:"local,omitempty"`
	Device string `json:"device,omitempty"`
}

func (sp RelaySpec) main() RelayEnd {
	return RelayEnd{Target: sp.Target, Pair: sp.Pair, Local: sp.Local, Device: sp.Device}
}

var errNoTunnel = errors.New("private tunnel is not ready")

func (e RelayEnd) dial(ctx context.Context) (net.Conn, string, error) { return e.dialFor(ctx, "") }

// dialFor opens a connection to this end for the client at an address, if
// there is one. way is the tunnel method it took.
func (e RelayEnd) dialFor(ctx context.Context, client string) (conn net.Conn, way string, err error) {
	ctx, cancel := context.WithTimeout(ctx, relayDialTimeout)
	defer cancel()
	if e.Pair == 0 {
		conn, err = (&net.Dialer{KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", e.Target)
		return conn, "", err
	}
	if c := carries.of(e.Pair); c != nil {
		if way = c.use(); way == "" {
			if _, up := tunnels.Spec(e.Pair); up {
				return nil, "", errors.New(errNoAnswer)
			}
			return nil, "", errNoTunnel
		}
		conn, err = c.dialFor(ctx, way, e.Target, client)
		return conn, way, err
	}
	// fail closed: no healthy tunnel, no flow; never fall back to a public path
	if !tunnels.Healthy(e.Pair) {
		if _, up := tunnels.Spec(e.Pair); up {
			return nil, "", errors.New(errNoAnswer)
		}
		return nil, "", errNoTunnel
	}
	d := net.Dialer{KeepAlive: 30 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(e.Local)}, Control: bindToDevice(e.Device)}
	conn, err = d.DialContext(ctx, "tcp4", e.Target)
	return conn, "", err
}

// answers checks whether somebody serves users at this end right now.
func (e RelayEnd) answers(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if c := carries.of(e.Pair); e.Pair > 0 && c != nil {
		way := c.use()
		if way == "" {
			return false
		}
		sp := c.plan()
		if conn, err := c.dial(ctx, way, net.JoinHostPort(sp.Exit, strconv.Itoa(sp.Echo))); err == nil {
			defer conn.Close()
			_, port, _ := net.SplitHostPort(e.Target)
			n, _ := strconv.Atoi(port)
			if got, _, err := askExit(conn, sp.Key, askPort, uint32(n), 4*time.Second); err == nil {
				return got == 1
			}
		}
		if way != wayGRE {
			return false
		}
	}
	conn, _, err := e.dial(ctx)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// wake asks the backup to take users, for a minute at a time.
func (e RelayEnd) wake(ctx context.Context) {
	c := carries.of(e.Pair)
	if e.Pair == 0 || c == nil {
		return // it notices by itself
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	sp := c.plan()
	if conn, err := c.dial(ctx, c.use(), net.JoinHostPort(sp.Exit, strconv.Itoa(sp.Echo))); err == nil {
		defer conn.Close()
		_, _, _ = askExit(conn, sp.Key, askWake, 60, 4*time.Second)
	}
}

// endState is how one end does. Only routes with a backup are watched.
type endState struct {
	ok    bool
	bad   int
	since time.Time // answering since
	conns map[net.Conn]struct{}
}

type endWatch struct {
	mu    sync.Mutex
	ends  map[RelayEnd]*endState
	pairs map[RelayEnd]RelayEnd // the end and its backup
	stop  context.CancelFunc
}

var relayEnds = &endWatch{ends: map[RelayEnd]*endState{}, pairs: map[RelayEnd]RelayEnd{}}

var (
	endEvery  = 4 * time.Second
	endSettle = time.Minute // a server that was gone is trusted again after this long
)

func (w *endWatch) apply(specs []RelaySpec) {
	w.mu.Lock()
	defer w.mu.Unlock()
	pairs := map[RelayEnd]RelayEnd{}
	keep := map[RelayEnd]bool{}
	for _, sp := range specs {
		if sp.Backup.Target != "" {
			pairs[sp.main()] = sp.Backup
			keep[sp.main()], keep[sp.Backup] = true, true
		}
	}
	for e := range w.ends {
		if !keep[e] {
			delete(w.ends, e)
		}
	}
	for e := range keep {
		if w.ends[e] == nil {
			_, first := pairs[e]
			w.ends[e] = &endState{ok: first, conns: map[net.Conn]struct{}{}}
		}
	}
	w.pairs = pairs
	switch {
	case len(pairs) == 0 && w.stop != nil:
		w.stop()
		w.stop = nil
	case len(pairs) > 0 && w.stop == nil:
		ctx, cancel := context.WithCancel(context.Background())
		w.stop = cancel
		go w.run(ctx)
	}
}

func (w *endWatch) run(ctx context.Context) {
	for {
		w.mu.Lock()
		ends := make([]RelayEnd, 0, len(w.ends))
		for e := range w.ends {
			ends = append(ends, e)
		}
		w.mu.Unlock()
		var wg sync.WaitGroup
		for _, e := range ends {
			wg.Go(func() {
				ok := e.answers(ctx)
				if ctx.Err() == nil {
					w.note(e, ok, time.Now())
				}
			})
		}
		wg.Wait()
		w.mu.Lock()
		var asleep []RelayEnd
		for e, b := range w.pairs {
			if s := w.ends[e]; s != nil && (!s.ok || s.bad > 0) {
				asleep = append(asleep, b)
			}
		}
		w.mu.Unlock()
		woken := map[int]bool{}
		for _, b := range asleep {
			if !woken[b.Pair] {
				woken[b.Pair] = true
				b.wake(ctx)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(endEvery):
		}
	}
}

func (w *endWatch) note(e RelayEnd, ok bool, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.ends[e]
	if s == nil {
		return
	}
	_, first := w.pairs[e]
	if !ok {
		s.since = time.Time{}
		if s.bad++; s.bad >= 2 && s.ok {
			s.ok = false
			logger.Warningf("routes: %s does not answer any more", e.Target)
			for c := range s.conns { // the apps open them again, and get to the other server
				_ = c.Close()
			}
			s.conns = map[net.Conn]struct{}{}
		}
		return
	}
	s.bad = 0
	if s.since.IsZero() {
		s.since = now
	}
	// the backup is used as soon as it answers; the main server only once it stays
	if !s.ok && (!first || now.Sub(s.since) >= endSettle) {
		s.ok = true
		logger.Infof("routes: %s answers again", e.Target)
	}
}

// order lists the ends a new connection tries, best first.
func (w *endWatch) order(sp RelaySpec, from string) []RelayEnd {
	first := sp.main()
	if sp.Backup.Target == "" {
		return []RelayEnd{first}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ok := func(e RelayEnd) bool { s := w.ends[e]; return s != nil && s.ok }
	a, b := first, sp.Backup
	if sp.Spread { // the same user always gets to the same server
		h := fnv.New32a()
		_, _ = h.Write([]byte(from))
		if h.Sum32()&1 == 1 {
			a, b = b, a
		}
	}
	if !ok(a) && ok(b) {
		a, b = b, a
	}
	return []RelayEnd{a, b}
}

func (w *endWatch) hold(e RelayEnd, c net.Conn) func() {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.ends[e]
	if s == nil {
		return func() {}
	}
	s.conns[c] = struct{}{}
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(s.conns, c)
	}
}

// state tells which ends of a route answer: main, backup.
func (w *endWatch) state(sp RelaySpec) (main, backup bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s := w.ends[sp.main()]; s != nil {
		main = s.ok
	}
	if s := w.ends[sp.Backup]; s != nil {
		backup = s.ok
	}
	return main, backup
}
