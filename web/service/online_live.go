package service

import (
	"bytes"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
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
	idle := make(map[string]bool, len(a))
	for _, u := range a {
		old[u.Email], idle[u.Email] = u.IPs, u.Idle
	}
	for _, u := range b {
		ips, ok := old[u.Email]
		if !ok || len(ips) != len(u.IPs) || idle[u.Email] != u.Idle {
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

// peerSockets is what the kernel knows about the connections of one address.
type peerSockets struct {
	open bool // at least one is established
	busy bool // one of them carried data in the last four seconds
	lost bool // one was ended here and the other side is not answering
}

var (
	socketsRead time.Time // both only touched by the refresh job
	socketsSeen map[string]peerSockets
	socketsKnew = map[string]time.Time{} // when an address last had a connection open
)

// lookAtSockets returns the connections by the client's own address, or nil
// where the kernel does not tell. Listing them costs a little, and once in 3 s
// is plenty.
func lookAtSockets(ports map[uint16]bool) map[string]peerSockets {
	if len(ports) == 0 {
		return nil
	}
	if time.Since(socketsRead) < 3*time.Second {
		return socketsSeen
	}
	socketsRead, socketsSeen = time.Now(), nil
	view, ok := readSockets(ports)
	if !ok {
		return nil
	}
	socketsSeen = make(map[string]peerSockets, len(view))
	for ip, p := range view {
		ip = RealAddr(ip)
		o := socketsSeen[ip]
		socketsSeen[ip] = peerSockets{o.open || p.open, o.busy || p.busy, o.lost || p.lost}
		if p.open {
			socketsKnew[ip] = socketsRead
		}
	}
	maps.DeleteFunc(socketsKnew, func(_ string, at time.Time) bool { return socketsRead.Sub(at) > 2*coreIdle })
	return socketsSeen
}

func bareIP(ip string) string { return strings.Trim(ip, "[]") }

// markSpliced: with XTLS Vision the kernel moves the data itself and the core
// learns the amount only when the connection ends, so a long download looks
// like silence. The kernel knows when each connection last carried data. That
// is used only for an address one single user connects from; behind a relay, a
// CDN or a shared mobile address it would credit the wrong person.
func markSpliced(users []xray.OnlineUserInfo, seen map[string]peerSockets) {
	holders := map[string]int{}
	for i := range users {
		for ip := range users[i].IPs {
			holders[ip]++
		}
	}
	for i := range users {
		for ip := range users[i].IPs {
			if holders[ip] == 1 && seen[bareIP(ip)].busy {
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
		maps.Copy(out, parsePorts(string(bytes.Trim(in.Port, `" `))))
	}
	return out
}

var (
	portsRead time.Time // both only touched by the refresh job
	portsSeen map[uint16]bool
)

// portsInUse adds inbounds made since the core was started, which its start-up
// config does not have.
func portsInUse(cfg *xray.Config) map[uint16]bool {
	if time.Since(portsRead) < 10*time.Second && portsSeen != nil {
		return portsSeen
	}
	out := corePorts(cfg)
	if db := database.GetDB(); db != nil {
		var ins []model.Inbound
		db.Select("port, extra_ports").Where("enable = ?", true).Find(&ins)
		for i := range ins {
			maps.Copy(out, parsePorts(portsOf(&ins[i])))
		}
	}
	portsRead, portsSeen = time.Now(), out
	return out
}

// OnlineNow is the list pages get, in a steady order.
func OnlineNow() []xray.OnlineUserInfo {
	l := GetOnlineUsersCache()
	if l == nil {
		l = []xray.OnlineUserInfo{}
	}
	here := map[string]bool{}
	for _, u := range l {
		here[u.Email] = true
	}
	for _, email := range mirrorOnline.get() { // on the backup
		if !here[email] {
			l = append(l, xray.OnlineUserInfo{Email: email, IPs: map[string]int64{}})
		}
	}
	sort.Slice(l, func(i, j int) bool { return l[i].Email < l[j].Email })
	inboundNames.fill(l)
	return l
}

// inboundNames knows which inbound a client's config is on.
var inboundNames = &nameCache{}

type nameCache struct {
	mu   sync.Mutex
	at   time.Time
	name map[string]string // by email; empty for an unknown one
}

func (c *nameCache) fill(l []xray.OnlineUserInfo) {
	db := database.GetDB()
	if len(l) == 0 || db == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) > 30*time.Second { // names change, and clients move
		c.at, c.name = time.Now(), map[string]string{}
	}
	var ask []string
	for _, u := range l {
		if _, ok := c.name[u.Email]; !ok {
			ask = append(ask, u.Email)
			c.name[u.Email] = ""
		}
	}
	for part := range slices.Chunk(ask, safeBatchSize) {
		var rows []struct {
			Email, Remark string
			Port          int
		}
		db.Model(&xray.ClientTraffic{}).Select("client_traffics.email, inbounds.remark, inbounds.port").Joins("JOIN inbounds ON inbounds.id = client_traffics.inbound_id").Where("client_traffics.email IN ?", part).Scan(&rows)
		for _, r := range rows {
			if c.name[r.Email] = r.Remark; r.Remark == "" {
				c.name[r.Email] = strconv.Itoa(r.Port)
			}
		}
	}
	for i := range l {
		l[i].Inbound = c.name[l[i].Email]
	}
}
