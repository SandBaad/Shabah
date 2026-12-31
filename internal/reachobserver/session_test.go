package reachobserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alireza0/x-ui/internal/reachobserver/wire"
)

func TestObserverBounded(t *testing.T) {
	o := &Observer{ctx: context.Background(), input: make(chan rejection, 512)}
	a := netip.MustParseAddrPort("192.0.2.1:1234")
	var wg sync.WaitGroup
	for j := 0; j < 20; j++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 1000 {
				o.Reject(a, "authentication failed: never-retain-this", 60000, false)
			}
		}()
	}
	wg.Wait()
	if len(o.input) != 512 || o.lost.Load() != 20000-512 {
		t.Fatal("unaccounted pressure")
	}
	r := (<-o.input).event(60001)
	if r.Reason != 1 || r.Uncertainty != 500 {
		t.Fatal("lost fallback semantics")
	}
	o.Reject(netip.MustParseAddrPort("127.0.0.1:3456"), "authentication failed", 60000, true)
	if len(o.input) != 511 {
		t.Fatal("internal stand-in accepted")
	}
}

func TestObserverCorrelation(t *testing.T) {
	// Drive the same bounded input, wire decoder and minute finalizer
	// as panel mode, with an explicit UTC clock and no live packets.
	const base = int64(200 * 60000)
	local := netip.MustParseAddrPort("192.0.2.7:443")
	peer := netip.MustParseAddrPort("198.51.100.9:4321")
	o := &Observer{ctx: context.Background(), input: make(chan rejection, 512)}
	b := buffer{}
	w := windows{w: openWorker("", "")}
	w.reset(time.UnixMilli(base - 60000))
	var found *Report
	for sec := int64(-60); sec <= 95; sec++ {
		now := base + sec*1000
		b.add(update{Message: wire.Message{Health: &wire.Stats{}, Boot: 99}}, now)
		b.add(update{State: "reader"}, now)
		if sec == 0 || sec == 55 {
			o.Reject(peer, "authentication failed: secret-canary", now, true)
			e := (<-o.input).event(now)
			b.add(update{Event: &e}, now)
		}
		if sec == 1 {
			f := Flow{Peer: peer.String(), Listener: local.String(), Start: base, End: base + 90, Packets: [2]int{3, 3}, Hello: "complete", HelloAt: base + 5, ReplyAt: base + 10, Fin: true}
			raw, _ := json.Marshal(wire.Message{Flow: &f, Boot: 99})
			if err := consumeSensor(bytes.NewReader(raw), map[string]bool{local.String(): true}, func(msg wire.Message) { b.add(update{Message: msg}, now) }); err != io.EOF {
				t.Fatal(err)
			}
		}
		h := b.withLoss(now, 0, 0)
		if r := w.tick(time.UnixMilli(now), &b, h); r != nil && r.Minute == 200 {
			if sec != 95 {
				t.Fatal("early finalization")
			}
			found = r
		}
	}
	if found == nil || found.Partial != 1 || found.Full != 0 || *found.Rejections != 2 || *found.Flows != 1 || !found.Service.PacketCovered || !found.ModelEligible || found.UnmatchedEvents != 1 {
		t.Fatalf("bad observation %#v", found)
	}
	data, _ := json.Marshal(found)
	for _, secret := range []string{"secret-canary", peer.Addr().String(), local.Addr().String(), "4321"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Error("event detail escaped")
		}
	}
	if w.tick(time.UnixMilli(base-60000), &b, Health{}) != nil || len(b.fs)+len(b.es) > 0 || len(w.w.prior) > 0 {
		t.Fatal("clock discontinuity")
	}
}

func TestObserverSensorTrustBoundary(t *testing.T) {
	local := netip.MustParseAddrPort("192.0.2.7:443")
	for _, line := range []string{"not json", strings.Repeat("x", 8192), `{"Boot":1,"Event":{"Kind":"rejection"}}`, `{"Boot":1,"Flow":{},"Health":{}}`, `{"Boot":1,"Flow":{"Peer":"192.0.2.8:1234","Listener":"192.0.2.4:443","Hello":"absent"}}`, `{"Boot":1,"Flow":{"Peer":"127.0.0.1:1234","Listener":"192.0.2.7:443","Hello":"absent"}}`} {
		if err := consumeSensor(strings.NewReader(line), map[string]bool{local.String(): true}, func(wire.Message) { t.Error("untrusted sample") }); err == io.EOF {
			t.Error("accepted invalid helper message")
		}
	}
}

func TestObserverSensorLifecycle(t *testing.T) {
	var running atomic.Bool
	var started, stopped atomic.Int64
	running.Store(true)
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil {
		t.Fatal("permissions")
	}
	o := Start(context.Background(), Options{
		StateDir: dir,
		Scope: func() Scope {
			if running.Load() {
				return Scope{PID: 7, Reader: true, Sensor: "ready"}
			}
			return Scope{Sensor: "waiting"}
		},
		Capture: func(string) func(context.Context, func(wire.Message)) error {
			return func(ctx context.Context, emit func(wire.Message)) error {
				started.Add(1)
				defer stopped.Add(1)
				emit(wire.Message{Boot: 9, Health: &wire.Stats{}})
				<-ctx.Done()
				return ctx.Err()
			}
		},
	})
	defer o.Stop()
	wait := func(test func(Status) bool) {
		t.Helper()
		until := time.Now().Add(8 * time.Second)
		for time.Now().Before(until) {
			if test(o.Status()) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("state transition failed", o.Status().Sensor)
	}
	wait(func(s Status) bool { return s.Sensor == "running" && s.Health.Packet })
	if o.Status().Health.RecentDelivery {
		t.Fatal("quiet counted as delivered")
	}
	running.Store(false)
	wait(func(s Status) bool { return s.Sensor == "waiting" && !s.Health.Packet && s.Reader == "stopped" })
	running.Store(true)
	wait(func(s Status) bool { return s.Sensor == "running" })
	o.Stop()
	if started.Load() != 2 || stopped.Load() != 2 || o.Status().Enabled {
		t.Fatal("child lifetime")
	}
	fi, e := os.Stat(filepath.Join(dir, "status.json"))
	if e != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("unsafe view")
	}
}
