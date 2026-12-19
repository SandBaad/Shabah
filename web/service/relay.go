package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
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
	if r.TargetHost != "" && (strings.ContainsAny(r.TargetHost, " /") || len(r.TargetHost) > 253) {
		return ErrRelayTarget
	}
	// an enabled route needs a destination now, not "maybe later"
	if r.Enable {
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
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrRelayInUse
		}
		return err
	}
	s.ApplySelf()
	return nil
}

func (s *RelayService) Delete(id int) error {
	if err := database.GetDB().Delete(&model.Relay{}, id).Error; err != nil {
		return err
	}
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

// SpecsFor returns the complete list of relays one server must run
// (node 0 = this server). On any read error it returns an error, so callers
// keep the last good list instead of withdrawing working routes.
func (s *RelayService) SpecsFor(node int) ([]RelaySpec, error) {
	var rs []model.Relay
	if err := database.GetDB().Where("entry_node = ? AND enable = ?", node, true).Order("id").Find(&rs).Error; err != nil {
		return nil, err
	}
	out := []RelaySpec{}
	for _, r := range rs {
		host, err := s.exitAddress(r)
		if err != nil {
			return nil, err
		}
		if host == "" {
			continue // not publishable yet; shown as such on the servers page
		}
		out = append(out, RelaySpec{ID: r.Id, Listen: r.ListenPort, Target: net.JoinHostPort(host, strconv.Itoa(r.TargetPort))})
	}
	return out, nil
}

// ApplySelf (re)starts the relays this main panel's own server runs.
func (s *RelayService) ApplySelf() {
	if !s.cs.Enabled() {
		return
	}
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
	target    atomic.Value // string; a target-only edit applies to new flows without a restart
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

func newRelayManager() *relayManager {
	return &relayManager{runs: map[int]*relayRunner{}, src: map[string]int{}}
}

// Apply makes the running relays match a complete snapshot: new ones start,
// a changed port restarts (after the old listener is really closed), a
// changed target is swapped in place, missing ones stop.
func (m *relayManager) Apply(specs []RelaySpec) {
	m.mu.Lock()
	want := map[int]RelaySpec{}
	for _, sp := range specs {
		want[sp.ID] = sp
	}
	changed := false
	for id, r := range m.runs {
		sp, ok := want[id]
		if ok && sp.Listen == r.listen {
			if r.target.Load().(string) != sp.Target {
				r.target.Store(sp.Target)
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
		r.target.Store(sp.Target)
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
			logger.Infof("route %d: :%d -> %s", r.id, r.listen, r.target.Load().(string))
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
	if m.flows.Add(1) > relayMaxFlows || m.pending.Add(1) > relayMaxPending {
		m.flows.Add(-1)
		m.pending.Add(-1)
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

	d := net.Dialer{Timeout: relayDialTimeout, KeepAlive: 30 * time.Second}
	target := r.target.Load().(string)
	out, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		r.failed.Add(1)
		r.setErr("cannot reach " + target)
		return
	}
	defer out.Close()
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

	done := make(chan error, 2)
	pipe := func(dst, src net.Conn) {
		n, err := io.Copy(dst, src) // uses splice on Linux: no copy through user space
		r.bytes.Add(n)
		if t, ok := dst.(*net.TCPConn); ok {
			_ = t.CloseWrite()
		}
		done <- err
	}
	go pipe(out, in)
	go pipe(in, out)

	closeBoth := func() {
		in.Close()
		out.Close()
		<-done
		<-done
	}
	select {
	case err := <-done:
		if err != nil {
			closeBoth()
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
		closeBoth()
	}
}

// ---------------------------------------------------------------------------
// keep a node's routes across restarts, so they come up even when the main
// panel cannot be reached ("never down"), but not forever
// ---------------------------------------------------------------------------

type relayCache struct {
	Cluster string      `json:"cluster"`
	Node    int         `json:"node"`
	Expires int64       `json:"expires"`
	Relays  []RelaySpec `json:"relays"`
}

func saveNodeRelays(id *NodeIdentity, specs []RelaySpec) error {
	c := relayCache{Relays: specs, Expires: time.Now().Add(relayCacheTTL).Unix()}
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

// loadNodeRelays returns the saved routes if they belong to this node and
// have not expired.
func loadNodeRelays(id *NodeIdentity) []RelaySpec {
	b, err := os.ReadFile(filepath.Join(nodeDir(), "relays.json"))
	if err != nil {
		return nil
	}
	var c relayCache
	if json.Unmarshal(b, &c) != nil {
		return nil
	}
	if id == nil || c.Cluster != id.Cluster || c.Node != id.NodeID || time.Now().Unix() > c.Expires {
		return nil
	}
	return c.Relays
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
