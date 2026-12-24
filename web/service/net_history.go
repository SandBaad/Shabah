package service

import (
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/net"
)

// NetPoint is the network speed of the server at one moment, in bytes per second.
type NetPoint struct {
	Up   uint64 `json:"up"`
	Down uint64 `json:"down"`
}

const (
	netHistoryStep = 2 * time.Second
	netHistorySize = 150 // five minutes
)

// NetHistory remembers the last minutes of network speed. It is filled all the
// time, so whoever opens the panel sees what happened before they came.
type NetHistory struct {
	mu         sync.Mutex
	points     []NetPoint
	seq        int64 // number of the newest point; it only grows while the panel runs
	at         time.Time
	sent, recv uint64
}

// NetSpeed is the history of this server. It outlives a restart of the web part.
var NetSpeed = &NetHistory{}

// Sample reads the network counters and adds a point.
func (h *NetHistory) Sample() {
	stats, err := net.IOCounters(false)
	if err != nil || len(stats) == 0 {
		return
	}
	h.add(time.Now(), stats[0].BytesSent, stats[0].BytesRecv)
}

func (h *NetHistory) add(now time.Time, sent, recv uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	last, lastSent, lastRecv := h.at, h.sent, h.recv
	h.at, h.sent, h.recv = now, sent, recv
	if last.IsZero() {
		// starts at the clock, so numbers from before a restart are never reused
		h.seq = now.Unix()
		return
	}
	seconds := now.Sub(last).Seconds()
	if seconds <= 0 {
		return
	}
	// after a pause (a suspended server) the older points no longer fit the axis
	if seconds > 5*netHistoryStep.Seconds() {
		h.points = nil
	}
	h.points = append(h.points, NetPoint{Up: rate(lastSent, sent, seconds), Down: rate(lastRecv, recv, seconds)})
	h.seq++
	if n := len(h.points) - netHistorySize; n > 0 {
		h.points = append(h.points[:0], h.points[n:]...)
	}
}

// rate is zero when the counter went back, as it does when an interface is removed.
func rate(from, to uint64, seconds float64) uint64 {
	if to < from {
		return 0
	}
	return uint64(float64(to-from) / seconds)
}

// Since returns the points after number since, oldest first, and the number of
// the newest. When they do not simply follow what the caller has, it returns
// every kept point and full is true.
func (h *NetHistory) Since(since int64) (points []NetPoint, seq int64, full bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.seq - since
	if since <= 0 || n < 0 || n > int64(len(h.points)) {
		n, full = int64(len(h.points)), true
	}
	return append([]NetPoint{}, h.points[int64(len(h.points))-n:]...), h.seq, full
}

// Last is the newest point.
func (h *NetHistory) Last() (NetPoint, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.points) == 0 {
		return NetPoint{}, false
	}
	return h.points[len(h.points)-1], true
}
