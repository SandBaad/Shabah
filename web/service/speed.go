package service

import (
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alireza0/x-ui/xray"
)

// Rate is a speed in bytes per second: up, down.
type Rate [2]int64

// Speeds is what is moving right now. Whoever is not listed moves nothing.
type Speeds struct {
	Clients  map[string]Rate `json:"clients"`  // by the client's email
	Inbounds map[string]Rate `json:"inbounds"` // by tag
}

const speedWindow = 3 // looks, one second apart; a single one jumps too much

type speedLook struct {
	at    time.Time
	moved map[string][2]int64
}

// speedMeter turns the core's counters into speeds. The traffic job sets the
// counters back every ten seconds and hands what it took to settle, so nothing
// is lost and nothing counts twice.
type speedMeter struct {
	mu    sync.Mutex
	last  map[string][2]int64
	carry map[string][2]int64
	start time.Time
	looks []speedLook
}

func (m *speedMeter) settle(final map[string][2]int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last == nil {
		return
	}
	if m.carry == nil {
		m.carry = map[string][2]int64{}
	}
	for k, v := range final {
		d := moved(m.last[k], v)
		c := m.carry[k]
		m.carry[k] = [2]int64{c[0] + d[0], c[1] + d[1]}
	}
	m.last = map[string][2]int64{}
}

func (m *speedMeter) look(now map[string][2]int64, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// after a pause the difference would be spread over the wrong time
	if m.last == nil || at.Sub(m.start) > 5*time.Second {
		m.last, m.carry, m.start, m.looks = maps.Clone(now), nil, at, nil
		return
	}
	d := map[string][2]int64{}
	for k, v := range now {
		if x := moved(m.last[k], v); x != [2]int64{} {
			d[k] = x
		}
	}
	for k, c := range m.carry {
		x := d[k]
		d[k] = [2]int64{x[0] + c[0], x[1] + c[1]}
	}
	m.looks = append(m.looks, speedLook{m.start, d})
	if n := len(m.looks) - speedWindow; n > 0 {
		m.looks = append([]speedLook{}, m.looks[n:]...)
	}
	// whoever left is not in the list, but the job still reports their counter
	for k, v := range now {
		m.last[k] = v
	}
	m.carry, m.start = nil, at
}

func moved(from, to [2]int64) (d [2]int64) {
	for i := range to {
		if d[i] = to[i] - from[i]; d[i] < 0 {
			d[i] = to[i] // the core was restarted
		}
	}
	return d
}

func (m *speedMeter) rates(now time.Time) map[string]Rate {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Rate{}
	if len(m.looks) == 0 || now.Sub(m.start) > 5*time.Second {
		return out
	}
	seconds := m.start.Sub(m.looks[0].at).Seconds()
	if seconds <= 0 {
		return out
	}
	sum := map[string][2]int64{}
	for _, l := range m.looks {
		for k, v := range l.moved {
			s := sum[k]
			sum[k] = [2]int64{s[0] + v[0], s[1] + v[1]}
		}
	}
	for k, v := range sum {
		if r := (Rate{int64(float64(v[0]) / seconds), int64(float64(v[1]) / seconds)}); r != (Rate{}) {
			out[k] = r
		}
	}
	return out
}

var (
	// one reader of the core's counters at a time: a look that began before the
	// job set them back must not be counted after it
	countersMu   sync.Mutex
	clientSpeed  speedMeter
	inboundSpeed speedMeter
	speedWatched atomic.Int64 // unix time a page last asked
)

// SpeedsNow is the current speed of every client and inbound.
func SpeedsNow() Speeds {
	now := time.Now()
	speedWatched.Store(now.Unix())
	return Speeds{Clients: clientSpeed.rates(now), Inbounds: inboundSpeed.rates(now)}
}

func speedsWanted() bool { return time.Now().Unix()-speedWatched.Load() < 10 }

func settleSpeeds(traffics []*xray.Traffic, clients []*xray.ClientTraffic) {
	c, i := map[string][2]int64{}, map[string][2]int64{}
	for _, t := range clients {
		c[t.Email] = [2]int64{t.Up, t.Down}
	}
	for _, t := range traffics {
		if t.IsInbound {
			i[t.Tag] = [2]int64{t.Up, t.Down}
		}
	}
	clientSpeed.settle(c)
	inboundSpeed.settle(i)
}
