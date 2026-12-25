package service

import (
	"encoding/json"
	"errors"
	"math"
	"net"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/alireza0/x-ui/logger"
	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

// Live link quality: every second each tunnel this server owns (route
// tunnels and control links) gets an ICMP echo to the far end of the
// tunnel. The last 60 results give packet loss, latency and jitter. Each
// server measures for itself, so both panels show their own view.

const qualityWindow = 60

type LinkQuality struct {
	Name    string  `json:"name"`
	Kind    string  `json:"kind"` // route or control
	Pair    int     `json:"pair"`
	Side    string  `json:"side"`
	Peer    string  `json:"peer"`
	Remote  string  `json:"remote"`
	Up      bool    `json:"up"`
	Samples []int   `json:"samples"` // RTT in 0.1 ms, -1 = lost; oldest first
	Loss    float64 `json:"loss"`    // percent
	Avg     float64 `json:"avg"`     // ms
	Min     float64 `json:"min"`
	Max     float64 `json:"max"`
	Jitter  float64 `json:"jitter"`        // ms
	Last    float64 `json:"last"`          // ms, -1 = lost
	Grade   string  `json:"grade"`         // good, fair, poor, down, unknown
	Way     string  `json:"way,omitempty"` // what carries it now, if that is not the GRE link measured here
	Error   string  `json:"error,omitempty"`
}

type probeKey struct {
	peer string
	seq  int
}

type linkTrack struct {
	q       LinkQuality
	samples []int
}

type qualityMonitor struct {
	mu      sync.Mutex
	links   map[string]*linkTrack
	pending map[probeKey]pendingProbe
	conn    *icmp.PacketConn
	seq     int
	err     string
	once    sync.Once
}

type pendingProbe struct {
	name string
	sent time.Time
	ch   chan float64 // for tests; nil for the background loop
}

var quality = &qualityMonitor{links: map[string]*linkTrack{}, pending: map[probeKey]pendingProbe{}}

func (m *qualityMonitor) start() {
	m.once.Do(func() {
		c, err := icmp.ListenPacket("ip4:icmp", "0.0.0.0")
		if err != nil {
			m.mu.Lock()
			m.err = "link quality needs root (raw ICMP): " + err.Error()
			m.mu.Unlock()
			logger.Warning(m.err)
			return
		}
		m.conn = c
		go m.readLoop()
		go m.sendLoop()
	})
}

func ownedLinks() []LinkQuality {
	var out []LinkQuality
	for _, x := range []struct {
		m    *tunnelManager
		kind string
	}{{tunnels, "route"}, {ctlLinks, "control"}} {
		x.m.mu.Lock()
		for _, t := range x.m.owned {
			st := x.m.status[t.Pair]
			out = append(out, LinkQuality{Name: t.Name, Kind: x.kind, Pair: t.Pair, Side: t.Side, Peer: t.Peer, Remote: t.Remote, Up: st != nil && st.Up})
		}
		x.m.mu.Unlock()
	}
	return out
}

func (m *qualityMonitor) send(name, peer string, ch chan float64) error {
	m.mu.Lock()
	m.seq = (m.seq + 1) & 0xffff
	seq := m.seq
	m.pending[probeKey{peer, seq}] = pendingProbe{name: name, sent: time.Now(), ch: ch}
	m.mu.Unlock()
	msg := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{ID: os.Getpid() & 0xffff, Seq: seq, Data: []byte("shabah-link")}}
	b, _ := msg.Marshal(nil)
	_, err := m.conn.WriteTo(b, &net.IPAddr{IP: net.ParseIP(peer)})
	return err
}

func (m *qualityMonitor) sendLoop() {
	for {
		links := ownedLinks()
		seen := map[string]bool{}
		for _, l := range links {
			seen[l.Name] = true
			m.mu.Lock()
			t := m.links[l.Name]
			if t == nil || t.q.Peer != l.Peer {
				t = &linkTrack{}
				m.links[l.Name] = t
			}
			samples := t.samples
			t.q = l
			t.samples = samples
			m.mu.Unlock()
			if l.Up {
				_ = m.send(l.Name, l.Peer, nil)
			}
		}
		m.mu.Lock()
		for name := range m.links {
			if !seen[name] {
				delete(m.links, name)
			}
		}
		// anything not answered in 2 s is lost
		now := time.Now()
		for k, p := range m.pending {
			if now.Sub(p.sent) > 2*time.Second {
				delete(m.pending, k)
				if p.ch != nil {
					p.ch <- -1
				} else if t := m.links[p.name]; t != nil {
					t.add(-1)
				}
			}
		}
		for _, t := range m.links {
			if !t.q.Up {
				t.add(-1)
			}
		}
		m.mu.Unlock()
		time.Sleep(time.Second)
	}
}

func (m *qualityMonitor) readLoop() {
	buf := make([]byte, 1500)
	for {
		n, from, err := m.conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		msg, err := icmp.ParseMessage(1, buf[:n])
		if err != nil || msg.Type != ipv4.ICMPTypeEchoReply {
			continue
		}
		echo, ok := msg.Body.(*icmp.Echo)
		if !ok || echo.ID != os.Getpid()&0xffff {
			continue
		}
		peer := from.String()
		if a, ok := from.(*net.IPAddr); ok {
			peer = a.IP.String()
		}
		m.mu.Lock()
		k := probeKey{peer, echo.Seq}
		if p, ok := m.pending[k]; ok {
			delete(m.pending, k)
			rtt := float64(time.Since(p.sent).Microseconds()) / 1000
			if p.ch != nil {
				p.ch <- rtt
			} else if t := m.links[p.name]; t != nil {
				t.add(rtt)
			}
		}
		m.mu.Unlock()
	}
}

func (t *linkTrack) add(rtt float64) {
	v := -1
	if rtt >= 0 {
		v = int(math.Round(rtt * 10))
	}
	t.samples = append(t.samples, v)
	if len(t.samples) > qualityWindow {
		t.samples = t.samples[len(t.samples)-qualityWindow:]
	}
}

func summarize(q LinkQuality, samples []int) LinkQuality {
	q.Samples = append([]int{}, samples...)
	q.Last, q.Min, q.Max = -1, 0, 0
	var sum, jit float64
	ok, lost, prev, pairs := 0, 0, -1.0, 0
	for _, s := range samples {
		if s < 0 {
			lost++
			prev = -1
			continue
		}
		v := float64(s) / 10
		if ok == 0 || v < q.Min {
			q.Min = v
		}
		if v > q.Max {
			q.Max = v
		}
		sum += v
		ok++
		if prev >= 0 {
			jit += math.Abs(v - prev)
			pairs++
		}
		prev = v
	}
	if n := len(samples); n > 0 {
		q.Loss = math.Round(float64(lost)/float64(n)*1000) / 10
		if samples[n-1] >= 0 {
			q.Last = float64(samples[n-1]) / 10
		}
	}
	if ok > 0 {
		q.Avg = math.Round(sum/float64(ok)*10) / 10
	}
	if pairs > 0 {
		q.Jitter = math.Round(jit/float64(pairs)*10) / 10
	}
	q.Grade = grade(q, samples)
	return q
}

func grade(q LinkQuality, samples []int) string {
	if !q.Up {
		return "down"
	}
	if len(samples) < 3 {
		return "unknown"
	}
	tail := samples
	if len(tail) > 5 {
		tail = tail[len(tail)-5:]
	}
	allLost := true
	for _, s := range tail {
		if s >= 0 {
			allLost = false
		}
	}
	switch {
	case allLost:
		return "down"
	case q.Loss > 5 || q.Avg > 300:
		return "poor"
	case q.Loss > 1 || q.Jitter > 30 || q.Avg > 150:
		return "fair"
	}
	return "good"
}

// Links returns the live quality of every tunnel on this server.
func Links() ([]LinkQuality, string) {
	quality.start()
	quality.mu.Lock()
	defer quality.mu.Unlock()
	out := []LinkQuality{}
	for _, t := range quality.links {
		out = append(out, summarize(t.q, t.samples))
	}
	if len(out) == 0 {
		// before the first round: show what exists
		for _, l := range ownedLinks() {
			out = append(out, summarize(l, nil))
		}
	}
	for i := range out {
		if out[i].Kind == "route" {
			out[i] = overWay(out[i])
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, quality.err
}

// TestLink sends 20 quick echoes through one tunnel and reports the result.
func TestLink(name string) (*LinkQuality, error) {
	quality.start()
	if quality.conn == nil {
		return nil, errors.New(quality.err)
	}
	var l *LinkQuality
	for _, x := range ownedLinks() {
		if x.Name == name {
			x := x
			l = &x
		}
	}
	if l == nil {
		return nil, errors.New("no such tunnel on this server")
	}
	if !l.Up {
		r := summarize(*l, nil)
		r.Grade, r.Error = "down", "the tunnel interface is not up"
		return &r, nil
	}
	var samples []int
	for i := 0; i < 20; i++ {
		ch := make(chan float64, 1)
		if err := quality.send(l.Name, l.Peer, ch); err != nil {
			samples = append(samples, -1)
		} else {
			select {
			case v := <-ch:
				if v < 0 {
					samples = append(samples, -1)
				} else {
					samples = append(samples, int(math.Round(v*10)))
				}
			case <-time.After(2 * time.Second):
				samples = append(samples, -1)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	r := summarize(*l, samples)
	return &r, nil
}

// overWay replaces the echoes of a GRE link that is not in use with how the
// way in use does. The entry measures it; the other end goes by its report.
func overWay(q LinkQuality) LinkQuality {
	if q.Side == "entry" {
		c := carries.of(q.Pair)
		if c == nil {
			return q
		}
		way, samples := c.samples()
		if way == wayGRE {
			return q
		}
		q = summarize(q, samples)
		q.Way = way
		return q
	}
	st, ok := pairReports.get(q.Pair)
	if !ok || st.Way == "" || st.Way == wayGRE {
		return q
	}
	for _, w := range st.Ways {
		if w.Kind != st.Way {
			continue
		}
		n := LinkQuality{Name: q.Name, Kind: q.Kind, Pair: q.Pair, Side: q.Side, Peer: q.Peer, Remote: q.Remote, Up: q.Up, Way: st.Way, Samples: []int{}}
		n.Loss, n.Last, n.Avg, n.Min, n.Max = math.Round(w.Loss*1000)/10, float64(w.RTT), float64(w.RTT), float64(w.RTT), float64(w.RTT)
		n.Grade = "good"
		switch {
		case !w.OK:
			n.Grade = "down"
		case w.Loss > .1:
			n.Grade = "poor"
		case w.Loss > .02 || w.RTT > 400:
			n.Grade = "fair"
		}
		return n
	}
	return q
}

// pairReports are what the entries last said about their tunnels.
type pairNews struct {
	mu   sync.Mutex
	last map[int]TunnelStatus
	at   map[int]time.Time
}

var pairReports = &pairNews{last: map[int]TunnelStatus{}, at: map[int]time.Time{}}

func (p *pairNews) take(info []byte) {
	var in struct {
		Tunnels []TunnelStatus `json:"tunnels"`
	}
	if json.Unmarshal(info, &in) != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range in.Tunnels {
		if t.Way != "" { // only the entry's side has one
			p.last[t.Pair], p.at[t.Pair] = t, time.Now()
		}
	}
}

func (p *pairNews) get(pair int) (TunnelStatus, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last[pair], time.Since(p.at[pair]) < 90*time.Second
}
