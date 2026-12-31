// Package reachobserver correlates redacted service events with optional
// summaries of one authorized listener. It never makes routing decisions.
package reachobserver

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alireza0/x-ui/internal/reachobserver/wire"
)

// Scope is sampled by the host. A changed process or listener is a hard
// boundary: two Xray instances must never share a correlation window.
type Scope struct {
	PID    int
	Reader bool
	Sensor string // off, invalid, waiting, ready
	Listen string // interface and endpoints the sensor watches
	// The host knocked on its own listener lately and the rejection arrived, so
	// a minute without any is really quiet.
	Verified bool
}

type Options struct {
	Scope                               func() Scope
	Capture                             func(listen string) func(context.Context, func(wire.Message)) error
	Tap, StateDir, Model, Remote, Certs string
	History                             bool
}

// Status contains counts and relative times only. Event, Flow and Tap never
// belong here. Previous reports are immutable after publication.
type Status struct {
	Received uint64
	View
	Enabled    bool
	At         int64
	Sensor     string
	Reader     string
	Storage    string
	ModelState string
	TapDrops   int64
	Learned    int64 // minutes the short-term model has learned from
	Fitted     int64 // the minute up to which the historical model knows this server, 0: not yet
}
type rejection struct {
	peer        netip.AddrPort
	reason      uint8
	at          int64
	uncertainty int64
	id          uint64
}
type Observer struct {
	ctx            context.Context
	cancel         context.CancelFunc
	done           chan struct{}
	input          chan rejection
	lost, sequence atomic.Uint64
	last           atomic.Pointer[Status]
}

func Start(parent context.Context, opt Options) *Observer {
	ctx, cancel := context.WithCancel(parent)
	o := &Observer{ctx: ctx, cancel: cancel, done: make(chan struct{}), input: make(chan rejection, 512)}
	go func() {
		defer close(o.done)
		defer cancel()
		o.run(opt)
	}()
	return o
}

// Stop waits only on the observer, never on a core restart or a database.
func (o *Observer) Stop() {
	if o != nil {
		o.cancel()
		<-o.done
	}
}

func (o *Observer) Status() Status {
	if o == nil || o.ctx.Err() != nil {
		return Status{Reader: "disabled", Sensor: "off"}
	}
	if s := o.last.Load(); s != nil {
		out := *s
		out.Recent = append([]Report(nil), s.Recent...)
		if time.Now().Unix()-s.At > 5 {
			out.Visibility = "stale"
			out.Health.Stale = true
			out.Health.Xray = false
			out.Health.Packet = false
			out.Health.Unconfirmed = true
			out.Health.RecentDelivery = false
			out.Reader = "stale"
			if out.Sensor == "running" {
				out.Sensor = "stale"
			}
		}
		return out
	}
	return Status{Enabled: true, Reader: "starting", Sensor: "starting"}
}

// Reject runs under the Xray output writer lock. No I/O, formatting,
// database, model work, unbounded allocations or waits on consumers.
func (o *Observer) Reject(a netip.AddrPort, why string, at int64, precise bool) {
	if o == nil || o.ctx.Err() != nil || !a.IsValid() || a.Port() == 0 {
		return
	}
	ip := a.Addr().Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() || ip.Zone() != "" {
		return
	}
	r := rejection{peer: netip.AddrPortFrom(ip, a.Port()), at: at, id: o.sequence.Add(1), uncertainty: 500}
	if precise {
		r.uncertainty = 2
	}
	switch {
	case strings.HasPrefix(why, "authentication failed"):
		r.reason = 1
	case strings.HasPrefix(why, "server name mismatch"):
		r.reason = 2
	}
	select {
	case o.input <- r:
	default:
		o.lost.Add(1)
	}
}

func (r rejection) event(now int64) Event {
	return Event{Peer: r.peer.String(), Reason: r.reason, At: r.at, Ingest: now, Uncertainty: r.uncertainty, ID: r.id, Kind: "rejection"}
}

type packetFeed struct {
	cancel context.CancelFunc
	q      chan wire.Message
	done   chan struct{}
	lost   atomic.Int64
}

func (p *packetFeed) stop() {
	if p.cancel != nil {
		p.cancel()
		<-p.done
		p.cancel = nil
	}
	p.done = nil
	p.q = nil
}
func (p *packetFeed) start(parent context.Context, run func(context.Context, func(wire.Message)) error) {
	ctx, cancel := context.WithCancel(parent)
	p.q = make(chan wire.Message, 512)
	p.cancel = cancel
	p.done = make(chan struct{})
	go func() {
		defer close(p.done)
		_ = run(ctx, func(msg wire.Message) {
			select {
			case p.q <- msg:
			default:
				p.lost.Add(1)
			}
		})
	}()
}

func privateState(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return false
	}
	f, err := os.Lstat(filepath.Join(dir, "baseline.json"))
	return os.IsNotExist(err) || (err == nil && f.Mode().IsRegular())
}

func (o *Observer) run(opt Options) {
	s := Status{Enabled: true, View: View{Version: 1}, Storage: "memory", ModelState: "memory"}
	var path, dir string
	if opt.StateDir != "" {
		if privateState(opt.StateDir) {
			dir = opt.StateDir
			path = filepath.Join(dir, "baseline.json")
			s.Storage = "private"
		} else {
			s.Storage = "unavailable"
		}
	}
	w := openWorker(path, opt.Model)
	if w.failed {
		s.ModelState = "rejected"
	} else if w.m.Fitted > 0 {
		s.ModelState = "loaded"
	}
	s.Learned, s.Fitted = w.m.Updated, w.m.Fitted
	l := connectContext(o.ctx, opt.Remote, opt.Certs, 2)
	tap := startTap(opt.Tap)
	defer tap.close()
	var packets packetFeed
	defer packets.stop()
	var b buffer
	clock := windows{w: w}
	var scope Scope
	var retry time.Time
	var epoch, saved int64
	fit := time.Now().Add(5 * time.Minute)
	tick := func(t time.Time) {
		ms := t.UnixMilli()
		current := opt.Scope()
		verified := current.Verified
		current.Verified = false // a passing answer, not another scope
		if epoch == 0 || current != scope {
			packets.stop()
			if epoch != 0 {
				b.h.Restarts++
			}
			scope = current
			epoch = ms
			b = buffer{h: Health{Restarts: b.h.Restarts}}
			clock.reset(t)
			retry = time.Time{}
			s.Sensor = scope.Sensor
			s.Reader = "unavailable"
			if scope.Reader {
				s.Reader = "connected"
			}
			if scope.PID == 0 {
				s.Reader = "stopped"
			}
		}
		if scope.Sensor == "ready" && opt.Capture != nil && packets.cancel == nil && !t.Before(retry) {
			packets.start(o.ctx, opt.Capture(scope.Listen))
			s.Sensor = "starting"
		}
		// An installed callback is not evidence that an idle core actually
		// delivered an event. Quiet minutes keep a null rejection count.
		if scope.Reader {
			b.lastX = ms
		}
		h := b.withLoss(ms, packets.lost.Load(), int64(o.lost.Load()))
		if !scope.Reader {
			h.Xray = false
			h.Unconfirmed = true
			h.Exporter = false
		}
		if verified && h.Xray {
			h.Core, h.Unconfirmed, h.Exporter = "verified", false, false
		}
		if scope.PID == 0 {
			h.Core = "stopped"
		}
		if packets.cancel != nil {
			if h.Packet {
				s.Sensor = "running"
			} else if h.Stale {
				s.Sensor = "stale"
			}
		}
		s.At = t.Unix()
		s.Health = h
		s.Visibility = h.state()
		if r := clock.tick(t, &b, h); r != nil {
			if opt.History && dir != "" && r.ModelEligible && r.Models.Learning == "updated" && appendCandidate(dir, *r) != nil {
				s.Storage = "history_failed"
			}
			if dir != "" && t.After(fit) {
				fit = t.Add(6 * time.Hour)
				if m := fitHistory(dir, w.m); m != nil && !w.failed {
					w.m = m
					s.ModelState = "loaded"
				}
			}
			s.Learned, s.Fitted = w.m.Updated, w.m.Fitted
			l.submit(r)
			s.push(*r)
		}
		l.refresh(&s.View)
		if tap != nil {
			tap.heartbeat(scope.Reader)
			s.TapDrops = tap.lost
		}
		if dir != "" && s.At-saved >= 60 {
			saved = s.At
			if save(filepath.Join(dir, "status.json"), s) != nil {
				s.Storage = "write_failed"
			}
		}
		snapshot := s
		snapshot.Recent = append([]Report(nil), s.Recent...)
		o.last.Store(&snapshot)
	}
	tick(time.Now())
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-o.ctx.Done():
			return
		case <-ticker.C:
			tick(time.Now())
		case <-packets.done:
			packets.stop()
			b.h.Restarts++
			b.lastP = 0
			retry = time.Now().Add(30 * time.Second)
			s.Sensor = "unavailable"
		case msg := <-packets.q:
			b.add(update{Message: msg}, time.Now().UnixMilli())
		case r := <-o.input:
			now := time.Now().UnixMilli()
			if r.at < epoch && epoch-r.at > 1000 {
				b.add(update{State: "bad"}, now)
				continue
			}
			e := r.event(now)
			s.Received++
			b.add(update{Event: &e}, now)
			if tap != nil {
				tap.send(Tap{At: e.At, Peer: e.Peer, Reason: e.Reason, ID: e.ID})
			}
		}
	}
}
