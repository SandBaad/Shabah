package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"

	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// Relays: an entry server (usually in Iran) accepts users on a port and
// passes the bytes untouched to a port on an exit server abroad. The traffic
// is already protected end to end by Xray (REALITY, TLS), so the relay only
// moves it. It runs inside the panel process, needs no kernel settings and
// never touches other tools' firewall rules.
// ---------------------------------------------------------------------------

// RelaySpec is what one server needs to run a relay.
type RelaySpec struct {
	ID     int    `json:"id"`
	Listen int    `json:"listen"`
	Target string `json:"target"` // host:port
	// private routes: dial from the entry's tunnel address on the tunnel device only
	Pair   int    `json:"pair,omitempty"`
	Local  string `json:"local,omitempty"`
	Device string `json:"device,omitempty"`
	// leads to something else than an inbound, such as the subscription: its
	// connections say nothing about how clients' configs do
	Aux bool `json:"aux,omitempty"`
	// the server that holds the same users, and whether both are used at once
	Backup RelayEnd `json:"backup,omitzero"`
	Spread bool     `json:"spread,omitempty"`
}

// RelayStatus is reported back by the server that runs the relay.
type RelayStatus struct {
	ID          int    `json:"id"`
	Listen      int    `json:"listen"`
	Listening   bool   `json:"listening"`
	Active      int64  `json:"active"`  // established flows
	Pending     int64  `json:"pending"` // flows still dialing the exit
	Total       int64  `json:"total"`   // flows since start
	Failed      int64  `json:"failed"`  // dials to the exit that failed
	Rejected    int64  `json:"rejected"`
	Bytes       int64  `json:"bytes"` // finished flows, both directions
	Error       string `json:"error,omitempty"`
	LastErrorAt int64  `json:"lastErrorAt,omitempty"`
	Pair        int    `json:"pair,omitempty"`   // private tunnel it uses
	Target      string `json:"target,omitempty"` // where it sends users
	// a route with a backup: who answers right now
	HasBackup bool `json:"hasBackup,omitempty"`
	MainOK    bool `json:"mainOk,omitempty"`
	BackupOK  bool `json:"backupOk,omitempty"`
	BackupUp  bool `json:"backupUp,omitempty"` // it is there, maybe asleep
}

var (
	ErrRelayPort   = errors.New("choose a port between 1 and 65535")
	ErrRelayNode   = errors.New("choose an entry and an exit server")
	ErrRelaySame   = errors.New("the entry and the exit must be different servers")
	ErrRelayInUse  = errors.New("this entry server already uses that port for another route")
	ErrRelayTarget = errors.New("the exit server's address is not known yet; enter it by hand")
)

// Admission limits for one server. Sized for 1 GB servers: each flow needs
// two sockets (and splice pipes), so these stay well below the default
// 65k file limit while leaving room for Xray and the panel.
var (
	relayMaxFlows     int64 = 3000 // established + dialing, all routes on this server
	relayMaxPending   int64 = 256  // flows still dialing the exit
	relayPerSourceMax       = 200  // concurrent flows from one IP (mobile NAT shares IPs)
)

const (
	relayDialTimeout  = 8 * time.Second
	relayDrainTimeout = 2 * time.Minute // after one side finished
	relayCacheTTL     = 12 * time.Hour  // routes kept while the main panel is unreachable
)

type RelayService struct {
	cs ClusterService
}

func (s *RelayService) List() ([]model.Relay, error) {
	var out []model.Relay
	err := database.GetDB().Order("id").Find(&out).Error
	for i := range out {
		out[i].Issue = s.TargetIssue(out[i])
	}
	return out, err
}

// truncateRunes cuts at a character boundary, so Persian text stays valid.
func truncateRunes(v string, n int) string {
	r := []rune(v)
	if len(r) > n {
		return string(r[:n])
	}
	return v
}

func (s *RelayService) Save(r *model.Relay) error {
	r.Remark = truncateRunes(strings.TrimSpace(r.Remark), 40)
	r.TargetHost = strings.TrimSpace(r.TargetHost)
	if r.ListenPort < 1 || r.ListenPort > 65535 || r.TargetPort < 1 || r.TargetPort > 65535 {
		return ErrRelayPort
	}
	if r.EntryNode == r.ExitNode {
		return ErrRelaySame
	}
	db := database.GetDB()
	for _, id := range []int{r.EntryNode, r.ExitNode} {
		if id == 0 {
			continue
		}
		var n int64
		if err := db.Model(&model.Node{}).Where("id = ? AND status = ?", id, "active").Count(&n).Error; err != nil {
			return err
		}
		if n == 0 {
			return ErrRelayNode
		}
	}
	if r.Mode == "" {
		r.Mode = "private"
	}
	if r.Mode != "private" && r.Mode != "direct" {
		return errors.New("unknown route mode")
	}
	if r.Mode == "private" {
		r.TargetHost = "" // the target is the exit's tunnel address, never a typed host
	}
	if r.TargetHost != "" && (strings.ContainsAny(r.TargetHost, " /") || len(r.TargetHost) > 253) {
		return ErrRelayTarget
	}
	// an enabled route needs a destination now, not "maybe later"
	ts := &TunnelService{}
	if r.Enable && r.Mode == "private" {
		for _, id := range []int{r.EntryNode, r.ExitNode} {
			ep, err := ts.endpointOf(id)
			if err != nil {
				return err
			}
			if ep == "" {
				return ErrTunnelEndpoint
			}
		}
	} else if r.Enable {
		host, err := s.exitAddress(*r)
		if err != nil {
			return err
		}
		if host == "" {
			return ErrRelayTarget
		}
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&model.Relay{}).Where("entry_node = ? AND listen_port = ? AND id <> ?", r.EntryNode, r.ListenPort, r.Id).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrRelayInUse
		}
		return tx.Save(r).Error
	})
	if err == nil && r.Enable && r.Mode == "private" {
		_, err = ts.EnsurePair(r.EntryNode, r.ExitNode)
		ensureMirrorPairs()
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrRelayInUse
		}
		return err
	}
	_ = ts.Prune()
	s.ApplySelf()
	SyncShareAddresses()
	return nil
}

func (s *RelayService) Delete(id int) error {
	if err := database.GetDB().Delete(&model.Relay{}, id).Error; err != nil {
		return err
	}
	(&SettingService{}).forgetSubVia(id)
	_ = (&TunnelService{}).Prune()
	s.ApplySelf()
	return nil
}

// exitAddress is where an exit server can be reached from an entry.
// An empty result with no error means "not known yet"; an error means the
// database could not be read and nothing should change.
func (s *RelayService) exitAddress(r model.Relay) (string, error) {
	if r.TargetHost != "" {
		return r.TargetHost, nil
	}
	if r.ExitNode == 0 {
		return s.cs.Host(), nil
	}
	var node model.Node
	err := database.GetDB().First(&node, r.ExitNode).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if node.Status != "active" {
		return "", nil
	}
	return node.Address, nil
}

// errNoAnswer is reported by an entry whose tunnel is there, but nothing
// answers at the other end; the servers page translates it.
const errNoAnswer = "the inbound does not answer through the tunnel"

// TargetIssue says what is wrong with the inbound a route leads to, when that
// inbound is on this server: noInbound, inboundOff or wrongListen.
func (s *RelayService) TargetIssue(r model.Relay) string {
	if r.ExitNode != 0 || !r.Enable || r.TargetHost != "" {
		return ""
	}
	var ins []model.Inbound
	if database.GetDB().Where("port = ?", r.TargetPort).Find(&ins).Error != nil {
		return ""
	}
	if len(ins) == 0 {
		if (&SettingService{}).publicSubPort() == r.TargetPort {
			return "" // the subscription answers there
		}
		return "noInbound"
	}
	xa := ""
	var p model.TunnelPair
	if r.Mode != "direct" && database.GetDB().Where("entry_node = ? AND exit_node = 0", r.EntryNode).First(&p).Error == nil {
		_, xa, _ = pairAddrs(p.Net)
	}
	issue := "inboundOff"
	for _, in := range ins {
		if !in.Enable {
			continue
		}
		ip := net.ParseIP(strings.TrimSpace(in.Listen))
		if in.Listen == "" || ip != nil && ip.IsUnspecified() || xa == "" || in.Listen == xa {
			return ""
		}
		issue = "wrongListen"
	}
	return issue
}

// SpecsFor returns the complete list of relays one server must run
// (node 0 = this server). On any read error it returns an error, so callers
// keep the last good list instead of withdrawing working routes.
func (s *RelayService) SpecsFor(node int) ([]RelaySpec, error) {
	var rs []model.Relay
	if err := database.GetDB().Where("entry_node = ? AND enable = ?", node, true).Order("id").Find(&rs).Error; err != nil {
		return nil, err
	}
	var ports []int
	if err := database.GetDB().Model(&model.Inbound{}).Where("enable = ?", true).Pluck("port", &ports).Error; err != nil {
		return nil, err
	}
	out := []RelaySpec{}
	backup := mirrorNode()
	for _, r := range rs {
		aux := r.ExitNode == 0 && r.TargetHost == "" && !slices.Contains(ports, r.TargetPort)
		if r.Mode != "direct" {
			// private: only through the pair's tunnel; never the exit's public address
			var p model.TunnelPair
			err := database.GetDB().Where("entry_node = ? AND exit_node = ?", r.EntryNode, r.ExitNode).First(&p).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			ent, err1 := (&TunnelService{}).endpointOf(r.EntryNode)
			ext, err2 := (&TunnelService{}).endpointOf(r.ExitNode)
			if err1 != nil || err2 != nil {
				return nil, errors.Join(err1, err2)
			}
			if ent == "" || ext == "" {
				continue
			}
			ea, xa, err := pairAddrs(p.Net)
			if err != nil {
				continue
			}
			out = append(out, withBackup(RelaySpec{ID: r.Id, Listen: r.ListenPort, Target: net.JoinHostPort(xa, strconv.Itoa(r.TargetPort)),
				Pair: p.Id, Local: ea, Device: "shb" + strconv.Itoa(p.Id), Aux: aux}, r, backup))
			continue
		}
		host, err := s.exitAddress(r)
		if err != nil {
			return nil, err
		}
		if host == "" {
			continue // not publishable yet; shown as such on the servers page
		}
		out = append(out, withBackup(RelaySpec{ID: r.Id, Listen: r.ListenPort, Target: net.JoinHostPort(host, strconv.Itoa(r.TargetPort)), Aux: aux}, r, backup))
	}
	return out, nil
}

// ApplySelf (re)starts the relays this main panel's own server runs.
func (s *RelayService) ApplySelf() {
	if !s.cs.Enabled() {
		return
	}
	(&TunnelService{}).ApplySelf() // tunnels first, then the routes that use them
	specs, err := s.SpecsFor(0)
	if err != nil {
		logger.Warning("routes: keeping the current routes, cannot read them: ", err)
		return
	}
	relays.Apply(specs)
}

// ---------------------------------------------------------------------------
// runtime
// ---------------------------------------------------------------------------

type relayRunner struct {
	m         *relayManager
	id        int
	listen    int
	target    atomic.Value // RelaySpec; a target-only edit applies to new flows without a restart
	cancel    context.CancelFunc
	done      chan struct{} // closed when the accept loop has exited
	listening atomic.Bool
	active    atomic.Int64
	pending   atomic.Int64
	total     atomic.Int64
	failed    atomic.Int64
	rejected  atomic.Int64
	bytes     atomic.Int64
	err       atomic.Value // string
	errAt     atomic.Int64
}

type relayManager struct {
	mu      sync.Mutex
	runs    map[int]*relayRunner
	flows   atomic.Int64 // established + dialing, all routes
	pending atomic.Int64
	srcMu   sync.Mutex
	src     map[string]int // concurrent flows per source IP
}

var relays = newRelayManager()

var probeOnce sync.Once

// startTunnelProbes checks private routes' tunnels every 15 s (with jitter).
func startTunnelProbes() {
	probeOnce.Do(func() {
		go func() {
			for {
				time.Sleep(15*time.Second + time.Duration(time.Now().UnixNano()%3000)*time.Millisecond)
				targets := map[int]string{}
				relays.mu.Lock()
				for _, r := range relays.runs {
					if sp := r.target.Load().(RelaySpec); sp.Pair > 0 {
						targets[sp.Pair] = sp.Target
					}
				}
				relays.mu.Unlock()
				if len(targets) > 0 {
					tunnels.probe(targets)
				}
			}
		}()
	})
}

func newRelayManager() *relayManager {
	return &relayManager{runs: map[int]*relayRunner{}, src: map[string]int{}}
}

// Apply makes the running relays match a complete snapshot: new ones start,
// a changed port restarts (after the old listener is really closed), a
// changed target is swapped in place, missing ones stop.
func (m *relayManager) Apply(specs []RelaySpec) {
	if m == relays {
		startTunnelProbes()
		relayEnds.apply(specs)
		for _, sp := range specs {
			if c := carries.of(sp.Pair); sp.Pair > 0 && c != nil && !sp.Aux {
				c.setTarget(sp.Target)
			}
		}
	}
	m.mu.Lock()
	want := map[int]RelaySpec{}
	for _, sp := range specs {
		want[sp.ID] = sp
	}
	changed := false
	for id, r := range m.runs {
		sp, ok := want[id]
		if ok && sp.Listen == r.listen {
			if r.target.Load().(RelaySpec) != sp {
				r.target.Store(sp)
				logger.Infof("route %d: now -> %s", id, sp.Target)
			}
			continue
		}
		r.stopWait()
		delete(m.runs, id)
		changed = true
	}
	for id, sp := range want {
		if _, ok := m.runs[id]; ok {
			continue
		}
		r := &relayRunner{m: m, id: sp.ID, listen: sp.Listen, done: make(chan struct{})}
		r.target.Store(sp)
		r.start()
		m.runs[id] = r
		changed = true
	}
	m.mu.Unlock()
	if changed {
		(&FirewallService{}).SyncAsync()
	}
}

// Ports returns the ports relays are actually listening on (for the firewall).
func (m *relayManager) Ports() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []int{}
	for _, r := range m.runs {
		if r.listening.Load() {
			out = append(out, r.listen)
		}
	}
	sort.Ints(out)
	return out
}

// clientPorts are those of them that lead to inbounds.
func (m *relayManager) clientPorts() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []int{}
	for _, r := range m.runs {
		if sp, ok := r.target.Load().(RelaySpec); ok && !sp.Aux && r.listening.Load() {
			out = append(out, r.listen)
		}
	}
	return out
}

func (m *relayManager) Status() []RelayStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []RelayStatus{}
	for _, r := range m.runs {
		st := RelayStatus{ID: r.id, Listen: r.listen, Listening: r.listening.Load(), Active: r.active.Load(), Pending: r.pending.Load(),
			Total: r.total.Load(), Failed: r.failed.Load(), Rejected: r.rejected.Load(), Bytes: r.bytes.Load(), LastErrorAt: r.errAt.Load()}
		if e, ok := r.err.Load().(string); ok {
			st.Error = e
		}
		if sp, ok := r.target.Load().(RelaySpec); ok {
			st.Pair, st.Target = sp.Pair, sp.Target
			if sp.Backup.Target != "" {
				st.HasBackup = true
				st.MainOK, st.BackupOK = relayEnds.state(sp)
				if c := carries.of(sp.Backup.Pair); c != nil {
					st.BackupUp = c.use() != ""
				}
			}
		}
		// a private route whose tunnel is healthy again stops showing an
		// error that is older than two checks
		if sp, ok := r.target.Load().(RelaySpec); ok && sp.Pair > 0 && st.Error != "" &&
			tunnels.Healthy(sp.Pair) && time.Now().Unix()-st.LastErrorAt > 30 {
			st.Error = ""
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *relayRunner) setErr(e string) {
	r.err.Store(e)
	if e != "" {
		r.errAt.Store(time.Now().Unix())
	}
}

func (r *relayRunner) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.setErr("")
	go func() {
		defer close(r.done)
		// a busy port is retried, so a relay comes up once the port is free
		for ctx.Err() == nil {
			ln, err := net.Listen("tcp", ":"+strconv.Itoa(r.listen))
			if err != nil {
				msg := "cannot listen on port " + strconv.Itoa(r.listen)
				if errors.Is(err, syscall.EADDRINUSE) {
					msg = "port " + strconv.Itoa(r.listen) + " is in use"
				}
				r.setErr(msg)
				select {
				case <-ctx.Done():
					return
				case <-time.After(15 * time.Second):
					continue
				}
			}
			r.setErr("")
			r.listening.Store(true)
			(&FirewallService{}).SyncAsync()
			logger.Infof("route %d: :%d -> %s", r.id, r.listen, r.target.Load().(RelaySpec).Target)
			stop := make(chan struct{})
			go func() {
				select {
				case <-ctx.Done():
				case <-stop:
				}
				ln.Close()
			}()
			for {
				c, err := ln.Accept()
				if err != nil {
					if ctx.Err() != nil {
						r.listening.Store(false)
						close(stop)
						return
					}
					var ne net.Error
					if errors.As(err, &ne) && ne.Timeout() {
						time.Sleep(50 * time.Millisecond)
						continue
					}
					// listener lost: report it and bind again
					r.listening.Store(false)
					r.setErr("listener stopped: " + err.Error())
					close(stop)
					break
				}
				if !r.admit(c) {
					continue
				}
				go r.serve(ctx, c)
			}
		}
	}()
}

// stopWait stops the relay and waits until its port is really released.
func (r *relayRunner) stopWait() {
	if r.cancel != nil {
		r.cancel()
	}
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
	}
	r.listening.Store(false)
}

func sourceIP(c net.Conn) string {
	if a, ok := c.RemoteAddr().(*net.TCPAddr); ok {
		return a.IP.String()
	}
	return c.RemoteAddr().String()
}

// admit reserves capacity before any goroutine or dial is started.
func (r *relayRunner) admit(c net.Conn) bool {
	m := r.m
	// reserve the two slots one at a time, and give back only what was taken
	if m.flows.Add(1) > relayMaxFlows {
		m.flows.Add(-1)
		r.rejected.Add(1)
		c.Close()
		return false
	}
	if m.pending.Add(1) > relayMaxPending {
		m.pending.Add(-1)
		m.flows.Add(-1)
		r.rejected.Add(1)
		c.Close()
		return false
	}
	ip := sourceIP(c)
	m.srcMu.Lock()
	if m.src[ip] >= relayPerSourceMax {
		m.srcMu.Unlock()
		m.flows.Add(-1)
		m.pending.Add(-1)
		r.rejected.Add(1)
		c.Close()
		return false
	}
	m.src[ip]++
	m.srcMu.Unlock()
	r.pending.Add(1)
	return true
}

func (r *relayRunner) release(ip string, established bool) {
	m := r.m
	m.flows.Add(-1)
	if !established {
		m.pending.Add(-1)
		r.pending.Add(-1)
	}
	m.srcMu.Lock()
	if m.src[ip]--; m.src[ip] <= 0 {
		delete(m.src, ip)
	}
	m.srcMu.Unlock()
}

func (r *relayRunner) serve(ctx context.Context, in net.Conn) {
	ip := sourceIP(in)
	established := false
	defer func() { r.release(ip, established) }()
	defer in.Close()

	sp := r.target.Load().(RelaySpec)
	var (
		out net.Conn
		end RelayEnd
		way string
		err error
	)
	for _, end = range relayEnds.order(sp, ip) {
		if out, way, err = end.dialFor(ctx, ip); err == nil {
			break
		}
	}
	if err != nil {
		r.failed.Add(1)
		if msg := err.Error(); msg == errNoAnswer || errors.Is(err, errNoTunnel) {
			r.setErr(msg)
		} else {
			r.setErr("cannot reach " + end.Target)
		}
		return
	}
	defer out.Close()
	// a working flow clears an old error, so the route shows healthy again
	if e, _ := r.err.Load().(string); e != "" {
		r.setErr("")
	}
	// now established: move from "dialing" to "active"
	r.m.pending.Add(-1)
	r.pending.Add(-1)
	established = true
	r.active.Add(1)
	r.total.Add(1)
	defer r.active.Add(-1)
	if t, ok := in.(*net.TCPConn); ok {
		_ = t.SetNoDelay(true)
	}

	if sp.Backup.Target != "" {
		defer relayEnds.hold(end, out)()
	}
	var up, down atomic.Int64
	if c := carries.of(end.Pair); end.Pair > 0 && c != nil {
		start := time.Now()
		defer c.hold(way, out)()
		defer func() { c.flow(way, up.Load(), down.Load(), time.Since(start)) }()
	}
	done := make(chan error, 2)
	pipe := func(dst, src net.Conn, count *atomic.Int64) {
		n, err := io.Copy(dst, src) // uses splice on Linux: no copy through user space
		r.bytes.Add(n)
		count.Add(n)
		if t, ok := dst.(*net.TCPConn); ok {
			_ = t.CloseWrite()
		}
		done <- err
	}
	go pipe(out, in, &up)
	go pipe(in, out, &down)

	select {
	case err := <-done:
		if err != nil {
			// one copy failed: close both and wait only for the other worker
			in.Close()
			out.Close()
			<-done
			return
		}
		// one side finished cleanly: let the other drain, but not forever
		select {
		case <-done:
		case <-ctx.Done():
			in.Close()
			out.Close()
			<-done
		case <-time.After(relayDrainTimeout):
			in.Close()
			out.Close()
			<-done
		}
	case <-ctx.Done():
		in.Close()
		out.Close()
		<-done
		<-done
	}
}

// ---------------------------------------------------------------------------
// keep a node's routes across restarts, so they come up even when the main
// panel cannot be reached ("never down"), but not forever
// ---------------------------------------------------------------------------

type relayCache struct {
	Cluster string       `json:"cluster"`
	Node    int          `json:"node"`
	Expires int64        `json:"expires"`
	Relays  []RelaySpec  `json:"relays"`
	Tunnels []TunnelSpec `json:"tunnels"`
	Carries []CarrySpec  `json:"carries"`
}

func saveNodeRelays(id *NodeIdentity, specs []RelaySpec, tun []TunnelSpec, car []CarrySpec) error {
	c := relayCache{Relays: specs, Tunnels: tun, Carries: car, Expires: time.Now().Add(relayCacheTTL).Unix()}
	if id != nil {
		c.Cluster, c.Node = id.Cluster, id.NodeID
	}
	if specs == nil {
		c.Relays = []RelaySpec{}
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeSecret("relays.json", b)
}

// loadNodeRelays returns the saved plan if it belongs to this node and has
// not expired, with its absolute deadline (a restart never extends it).
func loadNodeRelays(id *NodeIdentity) ([]RelaySpec, []TunnelSpec, []CarrySpec, time.Time) {
	b, err := os.ReadFile(filepath.Join(nodeDir(), "relays.json"))
	if err != nil {
		return nil, nil, nil, time.Time{}
	}
	var c relayCache
	if json.Unmarshal(b, &c) != nil {
		return nil, nil, nil, time.Time{}
	}
	if id == nil || c.Cluster != id.Cluster || c.Node != id.NodeID || time.Now().Unix() > c.Expires {
		return nil, nil, nil, time.Time{}
	}
	return c.Relays, c.Tunnels, c.Carries, time.Unix(c.Expires, 0)
}

func relaysEqual(a, b []RelaySpec) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SyncShareAddresses fills the share address of inbounds on this server that
// are the target of a private route, so links and subscriptions point at the
// entry server's public address and port. It only fills an empty setting:
// an address the admin typed is never replaced.
func SyncShareAddresses() {
	db := database.GetDB()
	var rs []model.Relay
	if db.Where("enable = ? AND exit_node = 0 AND mode <> ?", true, "direct").Find(&rs).Error != nil {
		return
	}
	ts := &TunnelService{}
	for _, r := range rs {
		var p model.TunnelPair
		if db.Where("entry_node = ? AND exit_node = 0", r.EntryNode).First(&p).Error != nil {
			continue
		}
		_, xa, err := pairAddrs(p.Net)
		if err != nil {
			continue
		}
		host, err := ts.endpointOf(r.EntryNode)
		if err != nil || host == "" {
			continue
		}
		name := ""
		var n model.Node
		if db.First(&n, r.EntryNode).Error == nil {
			name = n.Name
		}
		// an inbound left on an old tunnel address of this route (the route was
		// deleted and made again) moves to the current one
		var stale []model.Inbound
		if db.Where("port = ? AND listen <> ? AND listen <> ''", r.TargetPort, xa).Find(&stale).Error == nil {
			for _, in := range stale {
				if isOldTunnelAddr(db, in.Listen) {
					if db.Model(&model.Inbound{}).Where("id = ?", in.Id).Update("listen", xa).Error == nil {
						logger.Infof("inbound %d: listen address moved from %s to the route's tunnel %s", in.Id, in.Listen, xa)
						(&XrayService{}).SetToNeedRestart()
					}
				}
			}
		}
		var ins []model.Inbound
		if db.Where("port = ? AND listen = ?", r.TargetPort, xa).Find(&ins).Error != nil {
			continue
		}
		for _, in := range ins {
			stream := map[string]any{}
			if in.StreamSettings != "" && json.Unmarshal([]byte(in.StreamSettings), &stream) != nil {
				continue
			}
			if ep, ok := stream["externalProxy"].([]any); ok && len(ep) > 0 {
				continue
			}
			stream["externalProxy"] = []any{map[string]any{"forceTls": "same", "dest": host, "port": r.ListenPort, "remark": name}}
			b, err := json.MarshalIndent(stream, "", "  ")
			if err != nil {
				continue
			}
			if db.Model(&model.Inbound{}).Where("id = ?", in.Id).Update("stream_settings", string(b)).Error == nil {
				logger.Infof("inbound %d: share links now point at %s:%d", in.Id, host, r.ListenPort)
			}
		}
	}
}

// isOldTunnelAddr reports whether ip lies in the tunnel pool but belongs to
// no current tunnel or control link (so nothing else is using it).
func isOldTunnelAddr(db *gorm.DB, ip string) bool {
	p := net.ParseIP(ip)
	if p == nil || p.To4() == nil {
		return false
	}
	pool, _ := (&SettingService{}).getString("tunnelPool")
	if pool == "" {
		pool = tunnelPoolDefault
	}
	_, ipn, err := net.ParseCIDR(pool)
	if err != nil || !ipn.Contains(p) {
		return false
	}
	var nets []string
	db.Model(&model.TunnelPair{}).Pluck("net", &nets)
	var ctl []string
	db.Model(&model.CtlLink{}).Pluck("net", &ctl)
	for _, n := range append(nets, ctl...) {
		if _, sub, err := net.ParseCIDR(n); err == nil && sub.Contains(p) {
			return false
		}
	}
	return true
}
