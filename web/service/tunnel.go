package service

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"

	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// Private tunnels: one keyed GRE tunnel per (entry, exit) pair. Routes in
// "private" mode reach the exit's inbound on its tunnel address, so the exit
// opens no new public port. GRE carries no TCP/UDP listener; the exit only
// needs "proto gre from <entry>", which the owner's servers already allow.
//
// Ownership: Shabah only ever touches interfaces it created and recorded in
// its own manifest (node/tunnels.json). A name, prefix or key alone never
// counts as proof. Anything unexpected is reported, never repaired.
// ---------------------------------------------------------------------------

const (
	tunnelPoolDefault = "10.213.0.0/16" // avoids Docker 172.17/16 and Podman 10.88/16
	tunnelMTUDefault  = 1472            // keyed GRE on a 1500-byte path
)

var tunnelName = regexp.MustCompile(`^shbc?[0-9]{1,8}$`)

var (
	ErrTunnelEndpoint = errors.New("the public address of one of the servers is not known yet")
	ErrTunnelPool     = errors.New("no free address block left in the tunnel pool")
)

// TunnelSpec is one side of a pair, as a server must build it.
type TunnelSpec struct {
	Pair   int    `json:"pair"`
	Name   string `json:"name"`   // shb<pair>
	Local  string `json:"local"`  // own public IPv4
	Remote string `json:"remote"` // peer public IPv4
	Key    uint32 `json:"key"`
	Addr   string `json:"addr"` // own tunnel address, e.g. 10.213.0.1
	Peer   string `json:"peer"` // peer tunnel address
	MTU    int    `json:"mtu"`
	Side   string `json:"side"` // entry or exit
}

// TunnelStatus is what a server reports about one tunnel.
type TunnelStatus struct {
	Pair    int    `json:"pair"`
	Up      bool   `json:"up"`
	RTTms   int    `json:"rtt"` // last echo through the tunnel, -1 if none
	Healthy bool   `json:"healthy"`
	Error   string `json:"error,omitempty"`
	// at the entry: the way in use, how all of them do, and the last changes
	Way      string      `json:"way,omitempty"`
	Smart    bool        `json:"smart,omitempty"`
	Ways     []WayState  `json:"ways,omitempty"`
	Switches []WaySwitch `json:"switches,omitempty"`
	// its last checks of that way, 0.1 ms each, -1: no answer
	Trace []int `json:"trace,omitempty"`
	// changes whenever the entry's core starts anew
	Core int64 `json:"core,omitempty"`
}

type TunnelService struct {
	cs ClusterService
}

func nodeEndpoint(n *model.Node) string {
	if n.Endpoint != "" {
		return n.Endpoint
	}
	return n.PublicIP
}

// endpointOf returns the public IPv4 used for GRE by a node (0 = this server).
func (s *TunnelService) endpointOf(id int) (string, error) {
	if id == 0 {
		if v, _ := s.cs.settingService.getString("tunnelEndpoint"); v != "" {
			return v, nil
		}
		return localPublicIPv4(), nil
	}
	var n model.Node
	if err := database.GetDB().First(&n, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", nil
		}
		return "", err
	}
	if n.Status != "active" {
		return "", nil
	}
	return nodeEndpoint(&n), nil
}

func randomKey() uint32 {
	var b [4]byte
	for {
		_, _ = rand.Read(b[:])
		if k := binary.BigEndian.Uint32(b[:]); k != 0 {
			return k
		}
	}
}

// EnsurePair reserves the tunnel for an entry/exit pair (one transaction).
func (s *TunnelService) EnsurePair(entry, exit int) (*model.TunnelPair, error) {
	var out model.TunnelPair
	err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		err := tx.Where("entry_node = ? AND exit_node = ?", entry, exit).First(&out).Error
		if err == nil {
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		cidr, err := s.freeNet(tx)
		if err != nil {
			return err
		}
		out = model.TunnelPair{EntryNode: entry, ExitNode: exit, Net: cidr, Key: randomKey(), MTU: tunnelMTUDefault, CreatedAt: time.Now().Unix()}
		return tx.Create(&out).Error
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// freeNet finds a free /30 in the pool, avoiding route tunnels and control links.
func (s *TunnelService) freeNet(tx *gorm.DB) (string, error) {
	pool, _ := s.cs.settingService.getString("tunnelPool")
	if pool == "" {
		pool = tunnelPoolDefault
	}
	_, ipn, err := net.ParseCIDR(pool)
	if err != nil || ipn.IP.To4() == nil {
		return "", fmt.Errorf("invalid tunnel pool %q", pool)
	}
	taken := map[string]bool{}
	for _, m := range []any{&model.TunnelPair{}, &model.CtlLink{}} {
		var used []string
		if err := tx.Model(m).Pluck("net", &used).Error; err != nil {
			return "", err
		}
		for _, u := range used {
			taken[u] = true
		}
	}
	base := binary.BigEndian.Uint32(ipn.IP.To4())
	ones, _ := ipn.Mask.Size()
	size := uint32(1) << (32 - ones)
	for off := uint32(0); off+4 <= size; off += 4 {
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, base+off)
		if cidr := ip.String() + "/30"; !taken[cidr] {
			return cidr, nil
		}
	}
	return "", ErrTunnelPool
}

// pairAddrs returns the entry (+1) and exit (+2) tunnel addresses.
func pairAddrs(cidr string) (string, string, error) {
	ip, _, err := net.ParseCIDR(cidr)
	if err != nil || ip.To4() == nil {
		return "", "", fmt.Errorf("bad tunnel block %q", cidr)
	}
	b := binary.BigEndian.Uint32(ip.To4())
	e, x := make(net.IP, 4), make(net.IP, 4)
	binary.BigEndian.PutUint32(e, b+1)
	binary.BigEndian.PutUint32(x, b+2)
	return e.String(), x.String(), nil
}

// pairLeads joins a pair with the routes that need it: those to its exit, and
// where the exit is the backup, also those to the main server.
const pairLeads = "(r.exit_node = tunnel_pairs.exit_node OR (tunnel_pairs.exit_node = ? AND r.exit_node = 0 AND r.target_host = ''))"

// Prune deletes pairs no enabled private route uses any more.
func (s *TunnelService) Prune() error {
	// a switched-off route keeps its pair, so switching it on again brings
	// back the same addresses (the exit inbound listens on one of them)
	return database.GetDB().Exec(`DELETE FROM tunnel_pairs WHERE NOT EXISTS (
		SELECT 1 FROM relays r WHERE r.entry_node = tunnel_pairs.entry_node AND `+pairLeads+`
		AND (r.mode = 'private' OR r.mode = '' OR r.mode IS NULL))`, mirrorID()).Error
}

// SpecsFor returns the tunnels one server must have (node 0 = this server).
// An endpoint that is not known yet leaves that tunnel out (and its routes
// unavailable); a read error is returned so nothing is withdrawn.
func (s *TunnelService) SpecsFor(node int) ([]TunnelSpec, error) {
	var pairs []model.TunnelPair
	// only pairs with a switched-on private route get an interface
	if err := database.GetDB().Where(`(entry_node = ? OR exit_node = ?) AND EXISTS (
		SELECT 1 FROM relays r WHERE r.entry_node = tunnel_pairs.entry_node AND `+pairLeads+`
		AND r.enable = 1 AND r.mode <> 'direct')`, node, node, mirrorID()).Order("id").Find(&pairs).Error; err != nil {
		return nil, err
	}
	out := []TunnelSpec{}
	for _, p := range pairs {
		ent, err := s.endpointOf(p.EntryNode)
		if err != nil {
			return nil, err
		}
		ext, err := s.endpointOf(p.ExitNode)
		if err != nil {
			return nil, err
		}
		if ent == "" || ext == "" {
			continue
		}
		ea, xa, err := pairAddrs(p.Net)
		if err != nil {
			continue
		}
		sp := TunnelSpec{Pair: p.Id, Name: "shb" + strconv.Itoa(p.Id), Key: p.Key, MTU: p.MTU}
		if p.EntryNode == node {
			sp.Side, sp.Local, sp.Remote, sp.Addr, sp.Peer = "entry", ent, ext, ea, xa
		} else {
			sp.Side, sp.Local, sp.Remote, sp.Addr, sp.Peer = "exit", ext, ent, xa, ea
		}
		out = append(out, sp)
	}
	return out, nil
}

// ApplySelf builds this main panel's own side of its tunnels.
func (s *TunnelService) ApplySelf() {
	if !s.cs.Enabled() {
		return
	}
	specs, err := s.SpecsFor(0)
	if err != nil {
		logger.Warning("tunnels: keeping the current tunnels, cannot read them: ", err)
		return
	}
	tunnels.Apply(specs)
	if car, err := s.CarriesFor(0); err != nil {
		logger.Warning("tunnels: keeping their current methods, cannot read them: ", err)
	} else {
		carries.Apply(car)
	}
}

// localPublicIPv4 is the source address this server uses towards the internet.
func localPublicIPv4() string {
	c, err := net.Dial("udp4", "1.1.1.1:53")
	if err != nil {
		return ""
	}
	defer c.Close()
	ip := c.LocalAddr().(*net.UDPAddr).IP
	if ip.IsPrivate() || ip.IsLoopback() {
		return ""
	}
	return ip.String()
}

// ---------------------------------------------------------------------------
// reconciler (runs on every server with tunnels)
// ---------------------------------------------------------------------------

type tunnelManager struct {
	mu     sync.Mutex
	owned  map[string]TunnelSpec // what we created, from the manifest
	status map[int]*TunnelStatus
	loaded bool
	run    func(args ...string) (string, error) // ip command, replaceable in tests
	file   string                               // manifest name in the node folder
}

func (m *tunnelManager) manifest() string {
	if m.file == "" {
		return "tunnels.json"
	}
	return m.file
}

// tunnels carry routes; ctlLinks carry only server-network traffic. Each keeps
// its own manifest, so neither ever removes the other's interfaces.
var (
	tunnels  = &tunnelManager{owned: map[string]TunnelSpec{}, status: map[int]*TunnelStatus{}, run: runIP}
	ctlLinks = &tunnelManager{owned: map[string]TunnelSpec{}, status: map[int]*TunnelStatus{}, run: runIP, file: "ctllinks.json"}
)

// keepOpen starts the echoes; set in init because the monitor lists the tunnels.
var keepOpen func()

func init() { keepOpen = quality.start }

func runIP(args ...string) (string, error) {
	// a stuck command must not hold up whoever waits for the tunnels
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("ip %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	if len(args) > 1 && (args[1] == "add" || args[1] == "show") && args[0] != "addr" {
		// filters on the way let GRE in only while this side keeps sending, so
		// the echoes run as long as there is a link, not only while the page
		// is open
		keepOpen()
	}
	return string(out), nil
}

func (m *tunnelManager) loadManifest() {
	if m.loaded {
		return
	}
	m.loaded = true
	b, err := os.ReadFile(filepath.Join(nodeDir(), m.manifest()))
	if err != nil {
		return
	}
	var list []TunnelSpec
	if json.Unmarshal(b, &list) == nil {
		for _, t := range list {
			if tunnelName.MatchString(t.Name) {
				m.owned[t.Name] = t
			}
		}
	}
}

func (m *tunnelManager) saveManifest() error {
	list := make([]TunnelSpec, 0, len(m.owned))
	for _, t := range m.owned {
		list = append(list, t)
	}
	b, _ := json.Marshal(list)
	if err := os.MkdirAll(nodeDir(), 0o700); err != nil {
		return err
	}
	return writeSecret(m.manifest(), b)
}

// keepManifest writes the record again after the node folder was cleared.
func (m *tunnelManager) keepManifest() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.owned) > 0 {
		_ = m.saveManifest()
	}
}

func validSpec(t TunnelSpec) error {
	if !tunnelName.MatchString(t.Name) || t.Key == 0 || t.MTU < 1280 || t.MTU > 1500 {
		return fmt.Errorf("invalid tunnel %q", t.Name)
	}
	for _, a := range []string{t.Local, t.Remote, t.Addr, t.Peer} {
		if ip := net.ParseIP(a); ip == nil || ip.To4() == nil {
			return fmt.Errorf("invalid address %q in tunnel %s", a, t.Name)
		}
	}
	return nil
}

// linkExists reports whether an interface with that name exists at all.
func (m *tunnelManager) linkExists(name string) bool {
	_, err := m.run("link", "show", "dev", name)
	return err == nil
}

func (m *tunnelManager) create(t TunnelSpec) error {
	// another GRE tunnel (e.g. Tunnel-Panel's) to the same peer with the same
	// key would steal packets; refuse instead of guessing
	if out, err := m.run("tunnel", "show"); err == nil {
		k := "key " + strconv.FormatUint(uint64(t.Key), 10)
		for _, line := range strings.Split(out, "\n") {
			f := " " + strings.Join(strings.Fields(line), " ") + " "
			if strings.Contains(f, " remote "+t.Remote+" ") && (strings.Contains(f, " "+k+" ") || !strings.Contains(f, " key ")) && !strings.HasPrefix(strings.TrimSpace(line), t.Name+":") {
				if !strings.Contains(f, " key ") {
					continue // an unkeyed tunnel and a keyed one do not share packets
				}
				return fmt.Errorf("another tunnel to %s already uses key %d", t.Remote, t.Key)
			}
		}
	}
	steps := [][]string{
		{"tunnel", "add", t.Name, "mode", "gre", "local", t.Local, "remote", t.Remote, "key", strconv.FormatUint(uint64(t.Key), 10), "ttl", "255"},
		{"link", "set", t.Name, "mtu", strconv.Itoa(t.MTU)},
		{"addr", "add", t.Addr + "/30", "dev", t.Name},
		{"link", "set", t.Name, "up"},
	}
	for i, st := range steps {
		if _, err := m.run(st...); err != nil {
			if i > 0 { // undo only what this attempt created
				_, _ = m.run("link", "del", t.Name)
				delete(m.owned, t.Name)
				_ = m.saveManifest()
			}
			return err
		}
		if i == 0 {
			m.owned[t.Name] = t // record ownership as soon as the link exists
			_ = m.saveManifest()
		}
	}
	return nil
}

func (m *tunnelManager) remove(name string) {
	if _, ok := m.owned[name]; !ok {
		return // never delete something we did not create
	}
	if m.linkExists(name) {
		if _, err := m.run("link", "del", name); err != nil {
			logger.Warning("tunnels: cannot remove ", name, ": ", err)
			return
		}
	}
	delete(m.owned, name)
	_ = m.saveManifest()
}

// Remotes lists the public addresses at the other end.
func (m *tunnelManager) Remotes() []string {
	var out []string
	for _, t := range m.Specs() {
		out = append(out, t.Remote)
	}
	return out
}

// Specs lists the tunnels this server keeps, by name.
func (m *tunnelManager) Specs() []TunnelSpec {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadManifest()
	out := make([]TunnelSpec, 0, len(m.owned))
	for _, t := range m.owned {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b TunnelSpec) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Apply makes the owned tunnels match a complete snapshot.
func (m *tunnelManager) Apply(specs []TunnelSpec) {
	before := m.Specs()
	defer func() {
		if !slices.Equal(before, m.Specs()) {
			(&FirewallService{}).SyncAsync()
		}
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadManifest()
	want := map[string]TunnelSpec{}
	for _, t := range specs {
		if err := validSpec(t); err != nil {
			logger.Warning("tunnels: ", err)
			continue
		}
		want[t.Name] = t
	}
	for name, have := range m.owned {
		if w, ok := want[name]; !ok || w != have {
			m.remove(name)
		}
	}
	for name, t := range want {
		st := m.status[t.Pair]
		if st == nil {
			// usable at once; three failed checks suspend it
			st = &TunnelStatus{Pair: t.Pair, RTTms: -1, Healthy: true}
			m.status[t.Pair] = st
		}
		if _, ok := m.owned[name]; ok && m.linkExists(name) {
			st.Up, st.Error = true, ""
			continue
		}
		if _, ok := m.owned[name]; !ok && m.linkExists(name) {
			st.Up, st.Error = false, "an interface named "+name+" exists but was not created by Shabah; it was left alone"
			continue
		}
		delete(m.owned, name) // recorded but gone (reboot): build it again
		if err := m.create(t); err != nil {
			st.Up, st.Error = false, err.Error()
			logger.Warning("tunnels: ", err)
			continue
		}
		st.Up, st.Error = true, ""
		logger.Infof("tunnels: %s up (%s <-> %s, %s)", name, t.Local, t.Remote, t.Addr)
	}
	for pair := range m.status {
		found := false
		for _, t := range want {
			if t.Pair == pair {
				found = true
			}
		}
		if !found {
			delete(m.status, pair)
		}
	}
}

// Spec returns the live spec of a pair on this server, if it is up.
func (m *tunnelManager) Spec(pair int) (TunnelSpec, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.owned {
		if t.Pair == pair {
			st := m.status[pair]
			return t, st != nil && st.Up
		}
	}
	return TunnelSpec{}, false
}

func (m *tunnelManager) Status() []TunnelStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []TunnelStatus{}
	for _, st := range m.status {
		one := *st
		if c := carries.of(st.Pair); m == tunnels && c != nil && c.entry() {
			one.Way, one.Ways, one.Switches, one.Smart = c.states()
			_, one.Trace = c.samples()
			one.Core = c.coreBegan()
			if one.Way != wayGRE {
				one.RTTms, one.Healthy = -1, c.use() != ""
				for _, w := range one.Ways {
					if w.Kind == one.Way {
						one.RTTms = w.RTT
					}
				}
			}
		}
		out = append(out, one)
	}
	return out
}

// Healthy reports whether new flows may use this pair.
func (m *tunnelManager) Healthy(pair int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.status[pair]
	return st != nil && st.Up && st.Healthy
}

// probe checks each entry-side tunnel: three failed checks suspend new
// flows, two good ones restore them. The check is a TCP connect to the
// exit's inbound through the tunnel (an echo alone proves little).
func (m *tunnelManager) probe(targets map[int]string) {
	type res struct {
		pair int
		ok   bool
		rtt  int
	}
	var results []res
	for pair, target := range targets {
		t, up := m.Spec(pair)
		if !up {
			results = append(results, res{pair, false, -1})
			continue
		}
		start := time.Now()
		d := net.Dialer{Timeout: 4 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(t.Addr)}, Control: bindToDevice(t.Name)}
		c, err := d.Dial("tcp4", target)
		if err != nil {
			results = append(results, res{pair, false, -1})
			continue
		}
		c.Close()
		results = append(results, res{pair, true, int(time.Since(start).Milliseconds())})
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range results {
		st := m.status[r.pair]
		if st == nil {
			continue
		}
		hs := healthStreak[r.pair]
		if r.ok {
			hs.good++
			hs.bad = 0
			st.RTTms = r.rtt
			if hs.good >= 2 || st.Healthy {
				st.Healthy = true
			}
		} else {
			hs.bad++
			hs.good = 0
			if hs.bad >= 3 {
				st.Healthy = false
			}
		}
		healthStreak[r.pair] = hs
	}
}

type streak struct{ good, bad int }

var healthStreak = map[int]streak{}
