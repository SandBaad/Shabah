package service

import (
	"errors"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/iplimit"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"
)

var (
	onlineUsersMu      sync.RWMutex
	onlineUsers        []xray.OnlineUserInfo
	ipLimitMu          sync.RWMutex
	ipLimitClients     map[string]*IpLimitClientState
	blockedIPs         map[blockedKey]int64
	ipLimitFw          iplimit.Firewall
	ipBlockAfterRemove bool

	onlineActivityMu sync.Mutex
	onlineSeen       = map[string]*presence{}
	onlineBytes      = map[string]int64{} // counters at the last look
)

const (
	// onlineActivityWindow is how long a client stays online after it was last
	// active, whatever its connections look like.
	onlineActivityWindow = 20 * time.Second
	coreIdle             = 300 * time.Second // the core's connIdle, which the panel leaves as it is
	sleepGrace           = 10 * time.Minute
)

type blockedKey struct {
	IP   string
	Port uint16
}

type IpLimitClientState struct {
	IpLimit uint16
	Port    uint16
	IPs     []string
	Allowed map[string]struct{}
}

type IpLimitClientUpdate struct {
	Email         string
	LimitIP       uint16
	Port          uint16
	ClientEnable  bool
	StatEnable    bool
	InboundEnable bool
	ResetIPs      bool
}

// ipLimitEnabled reports whether a usable firewall backend is installed. The
// store is initialised from the web server, so callers reachable before that
// (or from the CLI) can find ipLimitFw still nil.
func ipLimitEnabled() bool {
	return ipLimitFw != nil && ipLimitFw.Supported()
}

func cloneOnlineUsers(users []xray.OnlineUserInfo) []xray.OnlineUserInfo {
	if users == nil {
		return nil
	}
	result := make([]xray.OnlineUserInfo, len(users))
	for i, u := range users {
		result[i].Email = u.Email
		result[i].Bytes, result[i].Active, result[i].Idle = u.Bytes, u.Active, u.Idle
		result[i].IPs = make(map[string]int64, len(u.IPs))
		for ip, ts := range u.IPs {
			result[i].IPs[ip] = ts
		}
	}
	return result
}

func SetOnlineUsersCache(users []xray.OnlineUserInfo) {
	onlineUsersMu.Lock()
	changed := !sameOnline(onlineUsers, users)
	onlineUsers = cloneOnlineUsers(users)
	onlineUsersMu.Unlock()
	if changed {
		live.announce()
	}
}

func GetOnlineUsersCache() []xray.OnlineUserInfo {
	onlineUsersMu.RLock()
	defer onlineUsersMu.RUnlock()
	return cloneOnlineUsers(onlineUsers)
}

func ClearOnlineUsersCache() {
	onlineActivityMu.Lock()
	onlineSeen = map[string]*presence{}
	onlineBytes = map[string]int64{}
	onlineActivityMu.Unlock()
	SetOnlineUsersCache(nil)
}

// filterOnline decides who is online, out of the users the core has connections
// of. A phone whose VPN is on but does nothing is online, too: its connections
// are open. That an open connection alone says little (the core keeps one long
// after a client left) is why the kernel is asked: when a client leaves, its
// side is closed there at once.
//
// After coreIdle without a byte the core ends a connection by itself, and
// XHTTP clients do the same. Then nothing is left to see, although the VPN is
// still on, so such a client stays for sleepGrace, unless the end of the
// connection was not confirmed: then the phone is gone.
//
// seen is nil where the kernel tells nothing: then only activity counts.
func filterOnline(users []xray.OnlineUserInfo, seen map[string]peerSockets, now time.Time) []xray.OnlineUserInfo {
	onlineActivityMu.Lock()
	defer onlineActivityMu.Unlock()

	next := make(map[string]*presence, len(users))
	result := make([]xray.OnlineUserInfo, 0, len(users))
	listed, holders := make(map[string]bool, len(users)), map[string]int{}
	for _, u := range users {
		listed[u.Email] = true
		for ip := range u.IPs {
			holders[ip]++
		}
	}
	keep := func(u xray.OnlineUserInfo, p *presence) {
		u.Idle = now.Sub(p.active) > onlineActivityWindow
		next[u.Email] = p
		result = append(result, u)
	}
	for _, u := range users {
		p := onlineSeen[u.Email]
		u.IPs = stillThere(u.IPs, seen)
		if u.Active {
			if p == nil {
				p = &presence{}
			}
			p.active, p.ips = now, u.IPs
			p.asleep = time.Time{}
			keep(u, p)
			continue
		}
		open, known := false, false
		for ip := range u.IPs {
			s, ok := seen[bareIP(ip)]
			open, known = open || s.open, known || ok
		}
		// no TCP connection in any state: it comes by UDP or through a CDN, and
		// the core's own list is all there is
		if p == nil {
			if !open {
				continue // nothing has come from it since the panel looks
			}
			p = &presence{active: now.Add(-onlineActivityWindow - time.Second)} // the panel has just started
		}
		if seen != nil && len(u.IPs) > 0 && (open || !known) {
			p.ips, p.asleep = u.IPs, time.Time{}
			keep(u, p)
			continue
		}
		if now.Sub(p.active) <= onlineActivityWindow || p.sleeps(seen, now) {
			keep(u, p)
		}
	}
	for email, p := range onlineSeen {
		if listed[email] {
			continue
		}
		u := xray.OnlineUserInfo{Email: email, IPs: map[string]int64{}}
		for ip, at := range p.ips { // an XHTTP client's connection, with nothing going on in it
			if seen[bareIP(ip)].open && holders[ip] == 0 {
				u.IPs[ip] = at
			}
		}
		if len(u.IPs) > 0 {
			p.asleep = time.Time{}
			keep(u, p)
		} else if p.sleeps(seen, now) {
			keep(u, p)
		}
	}
	onlineSeen = next
	return result
}

// stillThere leaves out the addresses a client has left while it is connected
// from another one. The core lists them on for minutes, and they looked online.
func stillThere(ips map[string]int64, seen map[string]peerSockets) map[string]int64 {
	out := make(map[string]int64, len(ips))
	open := false
	for ip, at := range ips {
		s, known := seen[bareIP(ip)]
		if open = open || s.open; s.open || !known && socketsKnew[bareIP(ip)].IsZero() {
			out[ip] = at
		}
	}
	if !open {
		return ips
	}
	return out
}

// presence is what is remembered of somebody online.
type presence struct {
	active time.Time        // when something last moved
	asleep time.Time        // since when nothing is open any more
	ips    map[string]int64 // where it was connected from
}

// sleeps tells whether a client without an open connection is only asleep.
func (p *presence) sleeps(seen map[string]peerSockets, now time.Time) bool {
	if seen == nil {
		return false
	}
	for ip := range p.ips {
		if seen[bareIP(ip)].lost {
			return false
		}
	}
	if p.asleep.IsZero() {
		if now.Sub(p.active) < coreIdle-10*time.Second {
			return false // it was the client who ended it
		}
		p.asleep = now
	}
	return now.Sub(p.asleep) < sleepGrace
}

func InitOnlineStore(fw iplimit.Firewall, blockAfterRemove bool) error {
	ipLimitFw = fw
	ipBlockAfterRemove = blockAfterRemove
	ipLimitClients = make(map[string]*IpLimitClientState)
	blockedIPs = make(map[blockedKey]int64)

	var inboundService InboundService
	if err := RefreshIpLimitClients(&inboundService); err != nil {
		return err
	}
	return nil
}

func RefreshIpLimitClients(inboundService *InboundService) error {
	inbounds, err := inboundService.GetAllInbounds()
	if err != nil {
		return err
	}

	newMap := make(map[string]*IpLimitClientState)
	for _, inbound := range inbounds {
		if !inbound.Enable {
			continue
		}
		clients, err := inboundService.GetClients(inbound)
		if err != nil {
			continue
		}
		for _, client := range clients {
			if client.LimitIP <= 0 || !client.Enable {
				continue
			}
			if !isClientStatEnabled(inbound, client.Email) {
				continue
			}
			ipLimitMu.RLock()
			existingIPs, allowed := carryOverIPs(client.Email)
			ipLimitMu.RUnlock()
			newMap[client.Email] = &IpLimitClientState{
				IpLimit: client.LimitIP,
				Port:    uint16(inbound.Port),
				IPs:     existingIPs,
				Allowed: allowed,
			}
		}
	}

	ipLimitMu.Lock()
	ipLimitClients = newMap
	ipLimitMu.Unlock()
	return nil
}

// carryOverIPs copies the tracked IPs and the safe set of an existing client
// state. The safe set has to survive an inbound edit: rebuilding it from scratch
// would hand fresh slots to whichever IPs happen to be oldest, letting an IP
// that was blocked a moment ago back in until the next cron tick.
// Callers must hold ipLimitMu.
func carryOverIPs(email string) ([]string, map[string]struct{}) {
	old, ok := ipLimitClients[email]
	if !ok {
		return []string{}, make(map[string]struct{})
	}
	allowed := make(map[string]struct{}, len(old.Allowed))
	for ip := range old.Allowed {
		allowed[ip] = struct{}{}
	}
	return append([]string(nil), old.IPs...), allowed
}

func ipLimitUpdatesFromClients(inbound *model.Inbound, clients []model.Client) []IpLimitClientUpdate {
	updates := make([]IpLimitClientUpdate, 0, len(clients))
	for _, client := range clients {
		if client.Email == "" {
			continue
		}
		updates = append(updates, IpLimitClientUpdate{
			Email:         client.Email,
			LimitIP:       uint16(client.LimitIP),
			Port:          uint16(inbound.Port),
			ClientEnable:  client.Enable,
			StatEnable:    isClientStatEnabled(inbound, client.Email),
			InboundEnable: inbound.Enable,
		})
	}
	return updates
}

func ipLimitRemovedEmails(oldClients, newClients []model.Client) []string {
	newEmails := make(map[string]struct{}, len(newClients))
	for _, client := range newClients {
		if client.Email != "" {
			newEmails[client.Email] = struct{}{}
		}
	}
	removed := make([]string, 0)
	for _, client := range oldClients {
		if client.Email == "" {
			continue
		}
		if _, ok := newEmails[client.Email]; !ok {
			removed = append(removed, client.Email)
		}
	}
	return removed
}

func applyIpLimitMemoryChanges(updates []IpLimitClientUpdate, removeEmails []string) {
	ipLimitMu.Lock()
	defer ipLimitMu.Unlock()

	for _, email := range removeEmails {
		delete(ipLimitClients, email)
	}
	for _, update := range updates {
		if update.Email == "" {
			continue
		}
		if !update.InboundEnable || !update.ClientEnable || !update.StatEnable || update.LimitIP <= 0 {
			delete(ipLimitClients, update.Email)
			continue
		}
		existingIPs := []string{}
		allowed := make(map[string]struct{})
		if !update.ResetIPs {
			existingIPs, allowed = carryOverIPs(update.Email)
		}
		ipLimitClients[update.Email] = &IpLimitClientState{
			IpLimit: update.LimitIP,
			Port:    update.Port,
			IPs:     existingIPs,
			Allowed: allowed,
		}
	}
}

func (s *InboundService) syncIpLimitStore(updates []IpLimitClientUpdate, removeEmails []string) {
	if !ipLimitEnabled() {
		return
	}
	applyIpLimitMemoryChanges(updates, removeEmails)
}

// blockIP keeps an address from a port, also when it comes in over a tunnel.
func blockIP(ip string, port uint16) error {
	err := ipLimitFw.Block(iplimit.BlockKey{IP: ip, Port: port})
	if s := standInFor(ip); s != "" && RealAddr(s) != s {
		err = errors.Join(err, ipLimitFw.Block(iplimit.BlockKey{IP: s, Port: port}))
	}
	return err
}

func blockIPsForPort(ips []string, port uint16) {
	if len(ips) == 0 || !ipBlockAfterRemove || !ipLimitEnabled() {
		return
	}
	for _, ip := range ips {
		if err := blockIP(ip, port); err != nil {
			logger.Debug("block ip failed:", err)
		}
	}
}

func isClientStatEnabled(inbound *model.Inbound, email string) bool {
	for _, stat := range inbound.ClientStats {
		if stat.Email == email {
			return stat.Enable
		}
	}
	return true
}

func sortIPsByLastSeen(ips map[string]int64) []string {
	type ipSeen struct {
		ip string
		ts int64
	}
	list := make([]ipSeen, 0, len(ips))
	for ip, ts := range ips {
		list = append(list, ipSeen{ip: ip, ts: ts})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].ts == list[j].ts {
			return list[i].ip < list[j].ip
		}
		return list[i].ts < list[j].ts
	})
	result := make([]string, len(list))
	for i, item := range list {
		result[i] = item.ip
	}
	return result
}

// allowedThere are the addresses that hold a place of a client's limit on the
// other server while the main one and its backup both serve. An address counts
// once, wherever it is.
var allowedThere struct {
	mu  sync.Mutex
	at  time.Time
	ips map[string][]string
}

func setAllowedThere(m map[string][]string) {
	allowedThere.mu.Lock()
	defer allowedThere.mu.Unlock()
	allowedThere.ips, allowedThere.at = m, time.Now()
}

func allowedElsewhere(email string) []string {
	allowedThere.mu.Lock()
	defer allowedThere.mu.Unlock()
	if time.Since(allowedThere.at) > 40*time.Second {
		return nil
	}
	return allowedThere.ips[email]
}

// allowedHere is what the other server has to know.
func allowedHere() map[string][]string {
	out := map[string][]string{}
	if !ipLimitEnabled() {
		return out
	}
	ipLimitMu.Lock()
	defer ipLimitMu.Unlock()
	for email, s := range ipLimitClients {
		for ip := range s.Allowed {
			out[email] = append(out[email], ip)
		}
	}
	return out
}

func updateIpLimitOnlineIPs(onlineUsers []xray.OnlineUserInfo) {
	updateIpLimitOnlineIPsAs(MirrorOn(), onlineUsers)
}

// updateIpLimitOnlineIPsAs: where both servers let somebody in at the same
// moment, the backup yields.
func updateIpLimitOnlineIPsAs(yields bool, onlineUsers []xray.OnlineUserInfo) {

	onlineMap := make(map[string]xray.OnlineUserInfo, len(onlineUsers))
	for _, user := range onlineUsers {
		onlineMap[user.Email] = user
	}

	ipLimitMu.Lock()
	defer ipLimitMu.Unlock()

	deadline := time.Now().Add(iplimit.BlockDuration).Unix()

	for email, state := range ipLimitClients {
		if state.Allowed == nil {
			state.Allowed = make(map[string]struct{})
		}
		info, online := onlineMap[email]
		if !online {
			state.IPs = nil
			for ip := range state.Allowed {
				delete(state.Allowed, ip)
			}
			continue
		}

		for ip := range state.Allowed {
			if _, ok := info.IPs[ip]; !ok {
				delete(state.Allowed, ip)
			}
		}

		limit := int(state.IpLimit)
		ordered := sortIPsByLastSeen(info.IPs)
		if there := allowedElsewhere(email); len(there) > 0 {
			taken := 0
			for _, ip := range there {
				if _, here := info.IPs[ip]; here {
					state.Allowed[ip] = struct{}{} // the same phone on both
				} else {
					taken++
				}
			}
			slices.SortStableFunc(ordered, func(a, b string) int { // those keep their place first
				x, y := slices.Contains(there, a), slices.Contains(there, b)
				switch {
				case x == y:
					return 0
				case x:
					return -1
				}
				return 1
			})
			if limit = max(limit-taken, 0); !yields {
				limit = max(limit, min(len(state.Allowed), int(state.IpLimit))) // who has a place here keeps it
			}
		}
		state.IPs = ordered

		// A carried-over safe set can outgrow a limit that was lowered since;
		// keep the slots of the IPs seen longest ago and release the rest.
		if len(state.Allowed) > limit {
			kept := 0
			for _, ip := range ordered {
				if _, ok := state.Allowed[ip]; !ok {
					continue
				}
				if kept < limit {
					kept++
					continue
				}
				delete(state.Allowed, ip)
			}
		}

		for _, ip := range ordered {
			if _, ok := state.Allowed[ip]; ok {
				continue // already within the safe set
			}
			if len(state.Allowed) < limit {
				state.Allowed[ip] = struct{}{} // reserve a safe slot
				continue
			}
			// Beyond the limit: block this IP on the client's inbound port.
			key := blockedKey{IP: ip, Port: state.Port}
			if _, exists := blockedIPs[key]; !exists {
				logger.Debug("blocked ip: ", ip, " for user:", email)
			}
			blockedIPs[key] = deadline
		}
	}
}

func ProcessIpLimitCron(onlineUsers []xray.OnlineUserInfo) {
	if !ipLimitEnabled() {
		return
	}
	updateIpLimitOnlineIPs(onlineUsers)
	reapplyBlocks()
}

func reapplyBlocks() {
	ipLimitMu.Lock()
	defer ipLimitMu.Unlock()
	now := time.Now().Unix()
	for key, deadline := range blockedIPs {
		if deadline <= now {
			delete(blockedIPs, key)
			continue
		}
		if err := blockIP(key.IP, key.Port); err != nil {
			logger.Debug("block ip limit failed:", err)
		}
	}
}
