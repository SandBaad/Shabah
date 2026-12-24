package service

import (
	"bytes"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/xray"
)

// Pages wait here for the next change of who is online.
type liveHub struct {
	mu   sync.Mutex
	next chan struct{}
}

var live = &liveHub{next: make(chan struct{})}

func (h *liveHub) announce() {
	h.mu.Lock()
	close(h.next)
	h.next = make(chan struct{})
	h.mu.Unlock()
}

// OnlineChanged is closed when somebody comes online, leaves or changes address.
func OnlineChanged() <-chan struct{} {
	live.mu.Lock()
	defer live.mu.Unlock()
	return live.next
}

func sameOnline(a, b []xray.OnlineUserInfo) bool {
	if len(a) != len(b) {
		return false
	}
	old := make(map[string]map[string]int64, len(a))
	for _, u := range a {
		old[u.Email] = u.IPs
	}
	for _, u := range b {
		ips, ok := old[u.Email]
		if !ok || len(ips) != len(u.IPs) {
			return false
		}
		for ip := range u.IPs {
			if _, ok := ips[ip]; !ok {
				return false
			}
		}
	}
	return true
}

// markActivity finds who did something since the last look: opened a
// connection, or moved a byte in either direction. The core's own counters are
// set back every 10 seconds, so a smaller number is new traffic too.
func markActivity(users []xray.OnlineUserInfo, now time.Time) {
	onlineActivityMu.Lock()
	defer onlineActivityMu.Unlock()
	next := make(map[string]int64, len(users))
	for i := range users {
		u := &users[i]
		before, known := onlineBytes[u.Email]
		u.Active = u.Bytes > 0 && (!known || u.Bytes != before)
		for _, opened := range u.IPs {
			if now.Unix()-opened <= 2 {
				u.Active = true
			}
		}
		next[u.Email] = u.Bytes
	}
	onlineBytes = next
}

var socketsRead time.Time // only touched by the refresh job

// With XTLS Vision the kernel moves the data itself and the core learns the
// amount only when the connection ends, so a long download looks like silence.
// The kernel knows when each connection last carried data. That is used only
// for an address one single user connects from; behind a relay, a CDN or a
// shared mobile address it would credit the wrong person.
func markSpliced(users []xray.OnlineUserInfo, ports map[uint16]bool) {
	holders := map[string]int{}
	quiet := false
	for i := range users {
		quiet = quiet || !users[i].Active
		for ip := range users[i].IPs {
			holders[ip]++
		}
	}
	// listing every connection costs a little, and once in 3 s is plenty for
	// something that lasts far longer
	if !quiet || len(ports) == 0 || time.Since(socketsRead) < 3*time.Second {
		return
	}
	socketsRead = time.Now()
	busy := busyAddresses(ports)
	for i := range users {
		for ip := range users[i].IPs {
			if holders[ip] == 1 && busy[strings.Trim(ip, "[]")] {
				users[i].Active = true
			}
		}
	}
}

// corePorts lists the ports the running core listens on.
func corePorts(cfg *xray.Config) map[uint16]bool {
	out := map[uint16]bool{}
	if cfg == nil {
		return out
	}
	for i := range cfg.InboundConfigs {
		in := &cfg.InboundConfigs[i]
		if in.Tag == "api" {
			continue
		}
		for _, part := range strings.Split(string(bytes.Trim(in.Port, `" `)), ",") {
			from, to, ranged := strings.Cut(strings.TrimSpace(part), "-")
			a, err := strconv.ParseUint(from, 10, 16)
			if err != nil {
				continue
			}
			b := a
			if ranged {
				if b, err = strconv.ParseUint(to, 10, 16); err != nil {
					continue
				}
			}
			for ; a <= b; a++ {
				out[uint16(a)] = true
			}
		}
	}
	return out
}

// OnlineNow is the list pages get, in a steady order.
func OnlineNow() []xray.OnlineUserInfo {
	l := GetOnlineUsersCache()
	if l == nil {
		l = []xray.OnlineUserInfo{}
	}
	sort.Slice(l, func(i, j int) bool { return l[i].Email < l[j].Email })
	return l
}
