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
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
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
	ID     int    `json:"id"`
	Listen int    `json:"listen"`
	Active int64  `json:"active"` // open connections
	Total  int64  `json:"total"`  // connections since start
	Bytes  int64  `json:"bytes"`  // both directions
	Error  string `json:"error,omitempty"`
}

var (
	ErrRelayPort   = errors.New("choose a port between 1 and 65535")
	ErrRelayNode   = errors.New("choose an entry and an exit server")
	ErrRelaySame   = errors.New("the entry and the exit must be different servers")
	ErrRelayInUse  = errors.New("this entry server already uses that port for another route")
	ErrRelayTarget = errors.New("the exit server's address is not known yet; enter it by hand")
)

type RelayService struct {
	cs ClusterService
}

func (s *RelayService) List() ([]model.Relay, error) {
	var out []model.Relay
	err := database.GetDB().Order("id").Find(&out).Error
	return out, err
}

func (s *RelayService) Save(r *model.Relay) error {
	r.Remark = strings.TrimSpace(r.Remark)
	if len(r.Remark) > 40 {
		r.Remark = r.Remark[:40]
	}
	r.TargetHost = strings.TrimSpace(r.TargetHost)
	if r.ListenPort < 1 || r.ListenPort > 65535 || r.TargetPort < 1 || r.TargetPort > 65535 {
		return ErrRelayPort
	}
	if r.EntryNode == r.ExitNode {
		return ErrRelaySame
	}
	for _, id := range []int{r.EntryNode, r.ExitNode} {
		if id == 0 {
			continue
		}
		var n int64
		database.GetDB().Model(&model.Node{}).Where("id = ? AND status = ?", id, "active").Count(&n)
		if n == 0 {
			return ErrRelayNode
		}
	}
	if r.TargetHost != "" && strings.ContainsAny(r.TargetHost, " /") {
		return ErrRelayTarget
	}
	var n int64
	database.GetDB().Model(&model.Relay{}).Where("entry_node = ? AND listen_port = ? AND id <> ?", r.EntryNode, r.ListenPort, r.Id).Count(&n)
	if n > 0 {
		return ErrRelayInUse
	}
	if err := database.GetDB().Save(r).Error; err != nil {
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
func (s *RelayService) exitAddress(r model.Relay) string {
	if r.TargetHost != "" {
		return r.TargetHost
	}
	if r.ExitNode == 0 {
		return s.cs.Host()
	}
	var node model.Node
	if database.GetDB().First(&node, r.ExitNode).Error != nil {
		return ""
	}
	return node.Address
}

// SpecsFor returns the relays one server must run (node 0 = this server).
func (s *RelayService) SpecsFor(node int) []RelaySpec {
	var rs []model.Relay
	if database.GetDB().Where("entry_node = ? AND enable = ?", node, true).Order("id").Find(&rs).Error != nil {
		return nil
	}
	out := []RelaySpec{}
	for _, r := range rs {
		host := s.exitAddress(r)
		if host == "" {
			continue
		}
		out = append(out, RelaySpec{ID: r.Id, Listen: r.ListenPort, Target: net.JoinHostPort(host, strconv.Itoa(r.TargetPort))})
	}
	return out
}

// ApplySelf (re)starts the relays this main panel's own server runs.
func (s *RelayService) ApplySelf() {
	if !s.cs.Enabled() {
		return
	}
	relays.Apply(s.SpecsFor(0))
}

// ---------------------------------------------------------------------------
// runtime
// ---------------------------------------------------------------------------

type relayRunner struct {
	spec   RelaySpec
	ln     net.Listener
	cancel context.CancelFunc
	active atomic.Int64
	total  atomic.Int64
	bytes  atomic.Int64
	err    atomic.Value // string
}

type relayManager struct {
	mu   sync.Mutex
	runs map[int]*relayRunner
}

var relays = &relayManager{runs: map[int]*relayRunner{}}

// Apply makes the running relays match specs: new ones start, changed ones
// restart, missing ones stop. Open connections of unchanged relays stay up.
func (m *relayManager) Apply(specs []RelaySpec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := map[int]RelaySpec{}
	for _, sp := range specs {
		want[sp.ID] = sp
	}
	for id, r := range m.runs {
		if sp, ok := want[id]; !ok || sp != r.spec {
			r.stop()
			delete(m.runs, id)
		}
	}
	changed := false
	for id, sp := range want {
		if _, ok := m.runs[id]; ok {
			continue
		}
		r := &relayRunner{spec: sp}
		r.start()
		m.runs[id] = r
		changed = true
	}
	if changed || len(want) != len(m.runs) {
		(&FirewallService{}).SyncAsync()
	}
}

// Ports returns the ports relays listen on (for the firewall).
func (m *relayManager) Ports() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []int{}
	for _, r := range m.runs {
		out = append(out, r.spec.Listen)
	}
	sort.Ints(out)
	return out
}

func (m *relayManager) Status() []RelayStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []RelayStatus{}
	for _, r := range m.runs {
		st := RelayStatus{ID: r.spec.ID, Listen: r.spec.Listen, Active: r.active.Load(), Total: r.total.Load(), Bytes: r.bytes.Load()}
		if e, ok := r.err.Load().(string); ok {
			st.Error = e
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *relayRunner) setErr(e string) { r.err.Store(e) }

func (r *relayRunner) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.setErr("")
	go func() {
		// a busy port is retried, so a relay comes up once the port is free
		for ctx.Err() == nil {
			ln, err := net.Listen("tcp", ":"+strconv.Itoa(r.spec.Listen))
			if err != nil {
				r.setErr("port " + strconv.Itoa(r.spec.Listen) + " is in use")
				select {
				case <-ctx.Done():
					return
				case <-time.After(15 * time.Second):
					continue
				}
			}
			r.setErr("")
			r.ln = ln
			logger.Infof("route %d: :%d -> %s", r.spec.ID, r.spec.Listen, r.spec.Target)
			go func() { <-ctx.Done(); ln.Close() }()
			for {
				c, err := ln.Accept()
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					time.Sleep(100 * time.Millisecond)
					continue
				}
				go r.serve(ctx, c)
			}
		}
	}()
}

func (r *relayRunner) stop() {
	if r.cancel != nil {
		r.cancel()
	}
}

func (r *relayRunner) serve(ctx context.Context, in net.Conn) {
	defer in.Close()
	d := net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	out, err := d.DialContext(ctx, "tcp", r.spec.Target)
	if err != nil {
		r.setErr("cannot reach " + r.spec.Target)
		return
	}
	defer out.Close()
	r.setErr("")
	r.active.Add(1)
	r.total.Add(1)
	defer r.active.Add(-1)
	if t, ok := in.(*net.TCPConn); ok {
		_ = t.SetNoDelay(true)
	}
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		n, _ := io.Copy(dst, src) // uses splice on Linux: no copy through user space
		r.bytes.Add(n)
		if t, ok := dst.(*net.TCPConn); ok {
			_ = t.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(out, in)
	go pipe(in, out)
	select {
	case <-done:
		<-done
	case <-ctx.Done():
	}
}

// ---------------------------------------------------------------------------
// keep a node's routes across restarts, so they come up even when the main
// panel cannot be reached ("never down")
// ---------------------------------------------------------------------------

func saveNodeRelays(specs []RelaySpec) {
	b, err := json.Marshal(specs)
	if err != nil {
		return
	}
	_ = writeSecret("relays.json", b)
}

func loadNodeRelays() []RelaySpec {
	b, err := os.ReadFile(filepath.Join(nodeDir(), "relays.json"))
	if err != nil {
		return nil
	}
	var specs []RelaySpec
	if json.Unmarshal(b, &specs) != nil {
		return nil
	}
	return specs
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
