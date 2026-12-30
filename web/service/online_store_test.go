package service

import (
	"sync"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/iplimit"
	"github.com/alireza0/x-ui/xray"
)

// fakeFirewall records what the store asks it to block instead of touching nftables.
type fakeFirewall struct {
	mu        sync.Mutex
	supported bool
	blocked   []iplimit.BlockKey
}

func (f *fakeFirewall) Supported() bool { return f.supported }
func (f *fakeFirewall) Init() error     { return nil }
func (f *fakeFirewall) Stop() error     { return nil }

func (f *fakeFirewall) Block(key iplimit.BlockKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blocked = append(f.blocked, key)
	return nil
}

func (f *fakeFirewall) calls() []iplimit.BlockKey {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]iplimit.BlockKey(nil), f.blocked...)
}

// resetStore puts the package-level store back to a known state. The store is a
// singleton, so every test has to start from a clean one.
func resetStore(t *testing.T, fw iplimit.Firewall, blockAfterRemove bool) {
	t.Helper()
	ipLimitMu.Lock()
	ipLimitClients = make(map[string]*IpLimitClientState)
	blockedIPs = make(map[blockedKey]int64)
	ipLimitMu.Unlock()
	ipLimitFw = fw
	ipBlockAfterRemove = blockAfterRemove
	t.Cleanup(func() {
		ipLimitMu.Lock()
		ipLimitClients = make(map[string]*IpLimitClientState)
		blockedIPs = make(map[blockedKey]int64)
		ipLimitMu.Unlock()
		ipLimitFw = nil
		ipBlockAfterRemove = false
	})
}

func onlineUser(email string, ips map[string]int64) xray.OnlineUserInfo {
	return xray.OnlineUserInfo{Email: email, IPs: ips}
}

func allowedSet(t *testing.T, email string) map[string]struct{} {
	t.Helper()
	ipLimitMu.RLock()
	defer ipLimitMu.RUnlock()
	state, ok := ipLimitClients[email]
	if !ok {
		t.Fatalf("no state for %q", email)
	}
	copied := make(map[string]struct{}, len(state.Allowed))
	for ip := range state.Allowed {
		copied[ip] = struct{}{}
	}
	return copied
}

func blockedIPSet(t *testing.T) map[string]struct{} {
	t.Helper()
	ipLimitMu.RLock()
	defer ipLimitMu.RUnlock()
	set := make(map[string]struct{}, len(blockedIPs))
	for key := range blockedIPs {
		set[key.IP] = struct{}{}
	}
	return set
}

// A nil firewall is the state before the web server initialises the store, and
// used to be a nil-interface panic on every inbound edit.
func TestIpLimitEnabledIsNilSafe(t *testing.T) {
	resetStore(t, nil, false)
	if ipLimitEnabled() {
		t.Fatal("ipLimitEnabled() = true with no firewall installed")
	}

	var service InboundService
	service.syncIpLimitStore([]IpLimitClientUpdate{{Email: "a@b.c", LimitIP: 1}}, nil)
	ProcessIpLimitCron([]xray.OnlineUserInfo{onlineUser("a@b.c", map[string]int64{"1.1.1.1": 1})})
	blockIPsForPort([]string{"1.1.1.1"}, 443)
}

func TestIpLimitEnabledUnsupportedPlatform(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: false}, true)
	if ipLimitEnabled() {
		t.Fatal("ipLimitEnabled() = true on an unsupported platform")
	}

	var service InboundService
	service.syncIpLimitStore([]IpLimitClientUpdate{{Email: "a@b.c", LimitIP: 1, ClientEnable: true, StatEnable: true, InboundEnable: true}}, nil)
	ipLimitMu.RLock()
	tracked := len(ipLimitClients)
	ipLimitMu.RUnlock()
	if tracked != 0 {
		t.Fatalf("tracked %d clients, want 0 when the firewall is unsupported", tracked)
	}
}

func TestCloneOnlineUsersIsADeepCopy(t *testing.T) {
	source := []xray.OnlineUserInfo{onlineUser("a@b.c", map[string]int64{"1.1.1.1": 10})}
	clone := cloneOnlineUsers(source)
	clone[0].Email = "changed"
	clone[0].IPs["1.1.1.1"] = 99
	clone[0].IPs["2.2.2.2"] = 5

	if source[0].Email != "a@b.c" {
		t.Fatalf("source email changed to %q", source[0].Email)
	}
	if source[0].IPs["1.1.1.1"] != 10 || len(source[0].IPs) != 1 {
		t.Fatalf("source IPs mutated: %v", source[0].IPs)
	}
	if cloneOnlineUsers(nil) != nil {
		t.Fatal("cloneOnlineUsers(nil) should stay nil")
	}
}

func TestOnlineUsersCacheRoundTrip(t *testing.T) {
	SetOnlineUsersCache([]xray.OnlineUserInfo{onlineUser("a@b.c", map[string]int64{"1.1.1.1": 10})})
	got := GetOnlineUsersCache()
	if len(got) != 1 || got[0].Email != "a@b.c" {
		t.Fatalf("cache = %v, want one entry for a@b.c", got)
	}

	got[0].IPs["1.1.1.1"] = 99
	if again := GetOnlineUsersCache(); again[0].IPs["1.1.1.1"] != 10 {
		t.Fatal("the cache handed out a reference callers can mutate")
	}

	ClearOnlineUsersCache()
	if len(GetOnlineUsersCache()) != 0 {
		t.Fatal("cache was not cleared")
	}
}

func TestSortIPsByLastSeen(t *testing.T) {
	got := sortIPsByLastSeen(map[string]int64{
		"3.3.3.3": 30,
		"1.1.1.1": 10,
		"2.2.2.2": 20,
		"0.0.0.0": 10, // ties break on the address, so the order is stable
	})
	want := []string{"0.0.0.0", "1.1.1.1", "2.2.2.2", "3.3.3.3"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestUpdateIpLimitOnlineIPsWithinLimit(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{IpLimit: 2, Port: 443}

	updateIpLimitOnlineIPs([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"1.1.1.1": 10, "2.2.2.2": 20}),
	})

	if len(blockedIPSet(t)) != 0 {
		t.Fatalf("blocked %v while inside the limit", blockedIPSet(t))
	}
	if len(allowedSet(t, "a@b.c")) != 2 {
		t.Fatalf("safe set = %v, want both IPs", allowedSet(t, "a@b.c"))
	}
}

func TestUpdateIpLimitOnlineIPsBlocksBeyondLimit(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{IpLimit: 2, Port: 443}

	updateIpLimitOnlineIPs([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"1.1.1.1": 10, "2.2.2.2": 20, "3.3.3.3": 30}),
	})

	allowed := allowedSet(t, "a@b.c")
	if len(allowed) != 2 {
		t.Fatalf("safe set = %v, want 2 entries", allowed)
	}
	if _, ok := allowed["3.3.3.3"]; ok {
		t.Fatal("the most recently seen IP took a slot instead of being blocked")
	}
	blocked := blockedIPSet(t)
	if _, ok := blocked["3.3.3.3"]; !ok || len(blocked) != 1 {
		t.Fatalf("blocked = %v, want only 3.3.3.3", blocked)
	}
	ipLimitMu.RLock()
	port := blockedIPs[blockedKey{IP: "3.3.3.3", Port: 443}]
	ipLimitMu.RUnlock()
	if port == 0 {
		t.Fatal("the block was not recorded against the client's inbound port")
	}
}

// Once an IP holds a slot it must keep it, otherwise a client's established
// connection is dropped the moment a newer IP shows up.
func TestUpdateIpLimitOnlineIPsKeepsAdmittedIPs(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{IpLimit: 1, Port: 443}

	updateIpLimitOnlineIPs([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"1.1.1.1": 10}),
	})
	updateIpLimitOnlineIPs([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"1.1.1.1": 5, "2.2.2.2": 1}),
	})

	allowed := allowedSet(t, "a@b.c")
	if _, ok := allowed["1.1.1.1"]; !ok {
		t.Fatalf("safe set = %v, want the already-admitted 1.1.1.1 to keep its slot", allowed)
	}
	if _, ok := blockedIPSet(t)["2.2.2.2"]; !ok {
		t.Fatalf("blocked = %v, want 2.2.2.2", blockedIPSet(t))
	}
}

func TestUpdateIpLimitOnlineIPsReleasesGoneIPs(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{IpLimit: 1, Port: 443}

	updateIpLimitOnlineIPs([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"1.1.1.1": 10}),
	})
	// 1.1.1.1 disconnected; its slot must go to the newcomer rather than stay reserved.
	updateIpLimitOnlineIPs([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"2.2.2.2": 20}),
	})

	allowed := allowedSet(t, "a@b.c")
	if _, ok := allowed["2.2.2.2"]; !ok || len(allowed) != 1 {
		t.Fatalf("safe set = %v, want only 2.2.2.2", allowed)
	}
	if _, ok := blockedIPSet(t)["2.2.2.2"]; ok {
		t.Fatal("2.2.2.2 was blocked even though a slot was free")
	}
}

func TestUpdateIpLimitOnlineIPsClearsOfflineClients(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{
		IpLimit: 2,
		Port:    443,
		IPs:     []string{"1.1.1.1"},
		Allowed: map[string]struct{}{"1.1.1.1": {}},
	}

	updateIpLimitOnlineIPs(nil)

	ipLimitMu.RLock()
	state := ipLimitClients["a@b.c"]
	ips, allowed := state.IPs, len(state.Allowed)
	ipLimitMu.RUnlock()
	if ips != nil || allowed != 0 {
		t.Fatalf("offline client kept IPs=%v allowed=%d", ips, allowed)
	}
}

// Lowering a client's IP limit has to shrink a safe set that was carried over
// from before the edit, keeping the connections seen longest ago.
func TestUpdateIpLimitOnlineIPsTrimsAfterLimitLowered(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{
		IpLimit: 1,
		Port:    443,
		Allowed: map[string]struct{}{"1.1.1.1": {}, "2.2.2.2": {}, "3.3.3.3": {}},
	}

	updateIpLimitOnlineIPs([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"1.1.1.1": 10, "2.2.2.2": 20, "3.3.3.3": 30}),
	})

	allowed := allowedSet(t, "a@b.c")
	if len(allowed) != 1 {
		t.Fatalf("safe set = %v, want 1 entry after the limit was lowered", allowed)
	}
	if _, ok := allowed["1.1.1.1"]; !ok {
		t.Fatalf("safe set = %v, want the longest-seen 1.1.1.1 to keep the slot", allowed)
	}
	blocked := blockedIPSet(t)
	if _, ok := blocked["2.2.2.2"]; !ok {
		t.Fatalf("blocked = %v, want 2.2.2.2 released and blocked", blocked)
	}
	if _, ok := blocked["3.3.3.3"]; !ok {
		t.Fatalf("blocked = %v, want 3.3.3.3 released and blocked", blocked)
	}
}

// An inbound edit must not hand a blocked IP a fresh slot.
func TestApplyIpLimitMemoryChangesCarriesSafeSet(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{
		IpLimit: 1,
		Port:    443,
		IPs:     []string{"1.1.1.1", "2.2.2.2"},
		Allowed: map[string]struct{}{"1.1.1.1": {}},
	}

	applyIpLimitMemoryChanges([]IpLimitClientUpdate{{
		Email: "a@b.c", LimitIP: 1, Port: 443,
		ClientEnable: true, StatEnable: true, InboundEnable: true,
	}}, nil)

	allowed := allowedSet(t, "a@b.c")
	if _, ok := allowed["1.1.1.1"]; !ok || len(allowed) != 1 {
		t.Fatalf("safe set = %v, want it carried over as {1.1.1.1}", allowed)
	}

	updateIpLimitOnlineIPs([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"1.1.1.1": 30, "2.2.2.2": 10}),
	})
	if _, ok := blockedIPSet(t)["2.2.2.2"]; !ok {
		t.Fatalf("blocked = %v, want 2.2.2.2 to stay blocked across the edit", blockedIPSet(t))
	}
}

func TestApplyIpLimitMemoryChangesResetIPs(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{
		IpLimit: 2, Port: 443,
		IPs:     []string{"1.1.1.1"},
		Allowed: map[string]struct{}{"1.1.1.1": {}},
	}

	applyIpLimitMemoryChanges([]IpLimitClientUpdate{{
		Email: "a@b.c", LimitIP: 2, Port: 443,
		ClientEnable: true, StatEnable: true, InboundEnable: true, ResetIPs: true,
	}}, nil)

	ipLimitMu.RLock()
	state := ipLimitClients["a@b.c"]
	ips, allowed := len(state.IPs), len(state.Allowed)
	ipLimitMu.RUnlock()
	if ips != 0 || allowed != 0 {
		t.Fatalf("reset left IPs=%d allowed=%d, want both empty", ips, allowed)
	}
}

func TestApplyIpLimitMemoryChangesDropsUntrackedClients(t *testing.T) {
	base := IpLimitClientUpdate{
		Email: "a@b.c", LimitIP: 2, Port: 443,
		ClientEnable: true, StatEnable: true, InboundEnable: true,
	}
	tests := []struct {
		name   string
		mutate func(u *IpLimitClientUpdate)
	}{
		{"inbound disabled", func(u *IpLimitClientUpdate) { u.InboundEnable = false }},
		{"client disabled", func(u *IpLimitClientUpdate) { u.ClientEnable = false }},
		{"stats disabled", func(u *IpLimitClientUpdate) { u.StatEnable = false }},
		{"no limit", func(u *IpLimitClientUpdate) { u.LimitIP = 0 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resetStore(t, &fakeFirewall{supported: true}, false)
			ipLimitClients["a@b.c"] = &IpLimitClientState{IpLimit: 2, Port: 443}

			update := base
			test.mutate(&update)
			applyIpLimitMemoryChanges([]IpLimitClientUpdate{update}, nil)

			ipLimitMu.RLock()
			_, tracked := ipLimitClients["a@b.c"]
			ipLimitMu.RUnlock()
			if tracked {
				t.Fatal("client is still tracked")
			}
		})
	}
}

func TestApplyIpLimitMemoryChangesRemovesEmails(t *testing.T) {
	resetStore(t, &fakeFirewall{supported: true}, false)
	ipLimitClients["gone@b.c"] = &IpLimitClientState{IpLimit: 2, Port: 443}
	ipLimitClients["stays@b.c"] = &IpLimitClientState{IpLimit: 2, Port: 443}

	applyIpLimitMemoryChanges(nil, []string{"gone@b.c"})

	ipLimitMu.RLock()
	_, gone := ipLimitClients["gone@b.c"]
	_, stays := ipLimitClients["stays@b.c"]
	ipLimitMu.RUnlock()
	if gone {
		t.Fatal("removed client is still tracked")
	}
	if !stays {
		t.Fatal("an unrelated client was removed")
	}
}

func TestProcessIpLimitCronReappliesAndExpiresBlocks(t *testing.T) {
	fw := &fakeFirewall{supported: true}
	resetStore(t, fw, false)
	ipLimitClients["a@b.c"] = &IpLimitClientState{IpLimit: 1, Port: 443}
	// An entry whose block window already closed must be forgotten, not re-pushed.
	blockedIPs[blockedKey{IP: "9.9.9.9", Port: 443}] = time.Now().Add(-time.Minute).Unix()

	ProcessIpLimitCron([]xray.OnlineUserInfo{
		onlineUser("a@b.c", map[string]int64{"1.1.1.1": 10, "2.2.2.2": 20}),
	})

	calls := fw.calls()
	if len(calls) != 1 || calls[0] != (iplimit.BlockKey{IP: "2.2.2.2", Port: 443}) {
		t.Fatalf("firewall calls = %v, want a single block of 2.2.2.2:443", calls)
	}
	if _, ok := blockedIPSet(t)["9.9.9.9"]; ok {
		t.Fatal("an expired block was kept")
	}
}

func TestIsClientStatEnabled(t *testing.T) {
	inbound := &model.Inbound{ClientStats: []xray.ClientTraffic{
		{Email: "on@b.c", Enable: true},
		{Email: "off@b.c", Enable: false},
	}}
	if !isClientStatEnabled(inbound, "on@b.c") {
		t.Fatal("enabled stat read as disabled")
	}
	if isClientStatEnabled(inbound, "off@b.c") {
		t.Fatal("disabled stat read as enabled")
	}
	// A client with no stat row yet has not been disabled.
	if !isClientStatEnabled(inbound, "new@b.c") {
		t.Fatal("a client without a stat row should count as enabled")
	}
}

func TestIpLimitUpdatesFromClients(t *testing.T) {
	inbound := &model.Inbound{
		Port:        443,
		Enable:      true,
		ClientStats: []xray.ClientTraffic{{Email: "off@b.c", Enable: false}},
	}
	updates := ipLimitUpdatesFromClients(inbound, []model.Client{
		{Email: "on@b.c", LimitIP: 3, Enable: true},
		{Email: "off@b.c", LimitIP: 3, Enable: true},
		{Email: "", LimitIP: 3, Enable: true}, // no email means no traffic stats to key on
	})

	if len(updates) != 2 {
		t.Fatalf("got %d updates, want 2 (the unnamed client is skipped)", len(updates))
	}
	if updates[0].Port != 443 || updates[0].LimitIP != 3 || !updates[0].StatEnable || !updates[0].InboundEnable {
		t.Fatalf("update for on@b.c = %+v", updates[0])
	}
	if updates[1].StatEnable {
		t.Fatalf("update for off@b.c should carry StatEnable=false, got %+v", updates[1])
	}
}

func TestIpLimitRemovedEmails(t *testing.T) {
	removed := ipLimitRemovedEmails(
		[]model.Client{{Email: "keep@b.c"}, {Email: "drop@b.c"}, {Email: ""}},
		[]model.Client{{Email: "keep@b.c"}, {Email: "new@b.c"}},
	)
	if len(removed) != 1 || removed[0] != "drop@b.c" {
		t.Fatalf("removed = %v, want [drop@b.c]", removed)
	}
}

func activeUser(email string, active bool) xray.OnlineUserInfo {
	user := onlineUser(email, map[string]int64{"1.1.1.1": 1})
	user.Active = active
	return user
}

func emails(users []xray.OnlineUserInfo) []string {
	result := make([]string, 0, len(users))
	for _, user := range users {
		result = append(result, user.Email)
	}
	return result
}

func onlineAt(t *testing.T) (look func(at time.Duration, seen map[string]peerSockets, users ...xray.OnlineUserInfo) string) {
	t.Helper()
	ClearOnlineUsersCache()
	t.Cleanup(ClearOnlineUsersCache)
	start := time.Unix(100000, 0)
	return func(at time.Duration, seen map[string]peerSockets, users ...xray.OnlineUserInfo) string {
		l := filterOnline(users, seen, start.Add(at))
		if len(l) == 0 {
			return "off"
		}
		if len(l) > 1 {
			t.Fatal("more than one:", l)
		}
		if l[0].Idle {
			return "idle"
		}
		return "on"
	}
}

// Where the kernel tells nothing, only activity counts, and a traffic reset,
// which zeroes every counter, must not throw anybody out.
func TestOnlineByActivityAlone(t *testing.T) {
	look, s := onlineAt(t), time.Second
	if got := look(0, nil, activeUser("idle", false)); got != "off" {
		t.Error("never carried anything:", got)
	}
	for _, c := range []struct {
		at     time.Duration
		active bool
		want   string
	}{{s, true, "on"}, {3 * s, false, "on"}, {20 * s, false, "on"}, {23 * s, false, "off"}, {24 * s, false, "off"}} {
		if got := look(c.at, nil, activeUser("a", c.active)); got != c.want {
			t.Errorf("after %s: %s, want %s", c.at, got, c.want)
		}
	}
}

func TestOnlineWithoutTraffic(t *testing.T) {
	const s, m = time.Second, time.Minute
	open, half, lost, none := map[string]peerSockets{"192.0.2.1": {open: true}}, map[string]peerSockets{"192.0.2.1": {}}, map[string]peerSockets{"192.0.2.1": {lost: true}}, map[string]peerSockets{}
	user := func(active bool) xray.OnlineUserInfo {
		return xray.OnlineUserInfo{Email: "a", IPs: map[string]int64{"192.0.2.1": 1}, Active: active}
	}
	type step struct {
		at    time.Duration
		seen  map[string]peerSockets
		users []xray.OnlineUserInfo
		want  string
	}
	here, silent, gone := []xray.OnlineUserInfo{user(true)}, []xray.OnlineUserInfo{user(false)}, []xray.OnlineUserInfo(nil)
	for name, steps := range map[string][]step{
		"asleep with the VPN on, then awake":   {{0, open, here, "on"}, {30 * s, open, silent, "idle"}, {4 * m, open, silent, "idle"}, {301 * s, none, gone, "idle"}, {10 * m, none, gone, "idle"}, {11 * m, open, here, "on"}, {12 * m, none, gone, "off"}},
		"asleep for good":                      {{0, open, here, "on"}, {299 * s, none, gone, "idle"}, {14 * m, none, gone, "idle"}, {16 * m, none, gone, "off"}},
		"switched off while busy":              {{0, open, here, "on"}, {2 * s, none, gone, "off"}},
		"switched off after a silence":         {{0, open, here, "on"}, {90 * s, open, silent, "idle"}, {92 * s, none, gone, "off"}},
		"left, and the core has not noticed":   {{0, open, here, "on"}, {10 * s, half, silent, "on"}, {25 * s, half, silent, "off"}},
		"the phone lost its network":           {{0, open, here, "on"}, {200 * s, open, silent, "idle"}, {301 * s, lost, gone, "off"}},
		"XHTTP keeps its connection":           {{0, open, here, "on"}, {5 * s, open, gone, "on"}, {60 * s, open, gone, "idle"}, {62 * s, none, gone, "off"}},
		"by UDP or a CDN the core is believed": {{0, none, here, "on"}, {90 * s, none, silent, "idle"}, {92 * s, none, gone, "off"}},
		"the panel was started just now":       {{0, open, silent, "idle"}},
	} {
		look := onlineAt(t)
		for _, st := range steps {
			if got := look(st.at, st.seen, st.users...); got != st.want {
				t.Errorf("%s, after %s: %s, want %s", name, st.at, got, st.want)
			}
		}
	}
	// somebody else's connection from the same address keeps nobody online
	look := onlineAt(t)
	look(0, open, user(true))
	other := user(true)
	other.Email = "b"
	if l := filterOnline([]xray.OnlineUserInfo{other}, open, time.Unix(100030, 0)); len(l) != 1 || l[0].Email != "b" {
		t.Error("shared address:", l)
	}
}

func TestClearOnlineUsersCacheForgetsActivity(t *testing.T) {
	look := onlineAt(t)
	look(0, nil, activeUser("a", true))
	ClearOnlineUsersCache()
	if got := look(time.Second, nil, activeUser("a", false)); got != "off" {
		t.Fatal("activity survived a cleared cache, as after an xray stop")
	}
}

// Somebody with two devices switches one off: its address has gone, although
// the core still lists it. One without TCP (UDP, a CDN) stays as it is listed.
func TestAddressLeft(t *testing.T) {
	ClearOnlineUsersCache()
	defer ClearOnlineUsersCache()
	defer func() { socketsKnew = map[string]time.Time{} }()
	now := time.Now()
	socketsKnew = map[string]time.Time{"3.3.3.3": now}
	u := onlineUser("two", map[string]int64{"1.1.1.1": 1, "2.2.2.2": 1, "3.3.3.3": 1, "4.4.4.4": 1})
	u.Active = true
	got := filterOnline([]xray.OnlineUserInfo{u}, map[string]peerSockets{"1.1.1.1": {open: true}, "2.2.2.2": {}}, now)
	if len(got) != 1 || len(got[0].IPs) != 2 || got[0].IPs["1.1.1.1"] == 0 || got[0].IPs["4.4.4.4"] == 0 {
		t.Fatalf("%+v", got)
	}
	// where the kernel tells nothing the core's list stands
	if got = filterOnline([]xray.OnlineUserInfo{u}, nil, now); len(got) != 1 || len(got[0].IPs) != 4 {
		t.Fatalf("%+v", got)
	}
}

func TestNoticeLost(t *testing.T) {
	set := func(s map[string]any) any {
		noticeLost(s)
		o, _ := s["sockopt"].(map[string]any)
		return o["tcpKeepAliveIdle"]
	}
	if v := set(map[string]any{"network": "xhttp"}); v != 120 {
		t.Fatal("not asked for: ", v)
	}
	if v := set(map[string]any{"network": "tcp", "sockopt": map[string]any{"tcpKeepAliveIdle": float64(30)}}); v != float64(30) {
		t.Fatal("the inbound's own value is gone: ", v)
	}
	if v := set(map[string]any{"network": "tcp", "sockopt": map[string]any{"tcpKeepAliveInterval": float64(-1)}}); v != nil {
		t.Fatal("turned off by hand, and on again: ", v)
	}
	if v := set(map[string]any{"network": "kcp"}); v != nil {
		t.Fatal("not TCP: ", v)
	}
}

// One limit for the main server and its backup, however people are spread.
func TestIpLimitAcrossBothServers(t *testing.T) {
	type side struct {
		clients map[string]*IpLimitClientState
		blocked map[blockedKey]int64
	}
	oldC, oldB := ipLimitClients, blockedIPs
	defer func() { ipLimitClients, blockedIPs = oldC, oldB; setAllowedThere(nil) }()
	sides := []*side{{}, {}}
	for _, s := range sides {
		s.clients = map[string]*IpLimitClientState{"ann": {IpLimit: 1, Port: 443, Allowed: map[string]struct{}{}}}
		s.blocked = map[blockedKey]int64{}
	}
	allowed := func(i int) (out []string) {
		for ip := range sides[i].clients["ann"].Allowed {
			out = append(out, ip)
		}
		return out
	}
	look := func(i int, there []string, ips ...string) {
		ipLimitClients, blockedIPs = sides[i].clients, sides[i].blocked
		setAllowedThere(map[string][]string{"ann": there})
		on := map[string]int64{}
		for n, ip := range ips {
			on[ip] = int64(n + 1)
		}
		updateIpLimitOnlineIPsAs(i == 1, []xray.OnlineUserInfo{{Email: "ann", IPs: on}})
	}
	is := func(what string, main, backup int) {
		t.Helper()
		if a, b := len(allowed(0)), len(allowed(1)); a != main || b != backup {
			t.Errorf("%s: %d and %d, want %d and %d", what, a, b, main, backup)
		}
	}
	look(1, nil, "192.0.2.1")
	look(0, allowed(1), "192.0.2.2")
	is("who was first stays", 0, 1)
	if len(sides[0].blocked) != 1 {
		t.Error("the second one was not turned away")
	}
	look(0, allowed(1), "192.0.2.1")
	look(1, allowed(0), "192.0.2.1")
	look(0, allowed(1), "192.0.2.1")
	is("the same phone on both", 1, 1)
	look(0, nil)
	look(1, nil)
	look(0, nil, "192.0.2.3") // at the same moment
	look(1, nil, "192.0.2.4")
	a, b := allowed(0), allowed(1)
	look(0, b, "192.0.2.3")
	look(1, a, "192.0.2.4")
	is("the backup gives way", 1, 0)
	look(0, allowed(1))
	look(1, allowed(0), "192.0.2.4")
	is("and gets its turn when the other one leaves", 0, 1)
}
