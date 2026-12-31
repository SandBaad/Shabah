package reachobserver

import (
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"strings"
	"testing"
)

func TestClockSeparatesReaderFromPacketLoss(t *testing.T) {
	var c coverageClock
	c.restart(8)
	var b buffer
	w := openWorker("", "")
	next := int64(8)
	// Tick once per second through the real +95s boundary. Restart the
	// reader and then leave it stale. Include a loss during finalization.
	for sec := int64(8 * 60); sec <= 16*60+95; sec++ {
		now := sec * 1000
		var stats wire.Stats
		if sec >= 13*60+70 {
			stats.Loss = 1
		}
		b.add(update{Message: wire.Message{Health: &stats, Boot: 42}}, now)
		if sec < 10*60+10 {
			b.add(update{State: "reader"}, now)
		}
		if sec == 9*60+10 {
			b.add(update{State: "restart"}, now)
		}
		if sec == 10*60+15 {
			b.add(update{State: "bad", Upstream: 1}, now)
		}
		if sec%60 == 10 {
			for j := range 8 {
				t0 := (sec-6)*1000 + int64(j*100)
				f := Flow{Peer: "192.0.2.1:2345", Listener: "192.0.2.2:443", Start: t0, End: t0 + 4000,
					HelloAt: t0 + 40, ReplyAt: t0 + 80, Packets: [2]int{3, 3}, Fin: true, Hello: "complete"}
				if sec/60 == 12 || sec/60 == 13 {
					f.ReplyAt = t0 + 3050
				}
				b.add(update{Message: wire.Message{Flow: &f}}, now)
			}
		}
		h := b.health(now)
		c.observe(sec/60, h)
		if sec < next*60+95 {
			continue
		}
		r, _ := summarize(next, b.fs, b.es, h)
		w.process(&r, c.missing(next))
		covered := next != 8 && next != 13 && next != 14
		if r.Service.PacketCovered != covered || r.ModelEligible || !r.Incomplete || r.Rejections != nil || w.m.Updated != 0 {
			t.Fatal(next, r.Service, h)
		}
		if r.Service.Disruption != (next == 12) || next == 12 && r.Service.PriorHellos != 24 {
			t.Fatal(next, r.Service)
		}
		if next == 15 && r.Service.PriorHellos != 24 {
			t.Fatal("loss or incident entered prior", r.Service)
		}
		next++
		b.trim(next*60000 - 4000)
	}
	if next != 17 {
		t.Fatal("clock short")
	}
}

func TestCounterAttribution(t *testing.T) {
	var b buffer
	now := int64(100000)
	b.add(update{State: "reader"}, now)
	b.add(update{Message: wire.Message{Health: &wire.Stats{}, Boot: 1}}, now)
	old := b.health(now)
	for _, u := range []update{{State: "bad"}, {State: "restart"}, {State: "down"},
		{Event: &Event{Kind: "rejection", At: 1}}, {Event: &Event{Kind: "invalid"}}, {Upstream: 5}} {
		b.add(u, now)
		h := b.health(now)
		if !impaired(h, old) || packetImpaired(h, old) {
			t.Fatal("reader affected packet counter", h)
		}
		old = h
	}
	before, rb := drops.Load(), readerDrops.Load()
	defer func() { drops.Store(before); readerDrops.Store(rb) }()
	inbox := make(chan update)
	offer(inbox, update{State: "reader"})
	h := b.health(now)
	if !impaired(h, old) || packetImpaired(h, old) {
		t.Fatal("reader overflow")
	}
	old = h
	offer(inbox, update{Message: wire.Message{Flow: &Flow{}}})
	h = b.health(now)
	if !packetImpaired(h, old) {
		t.Fatal("packet overflow ignored")
	}
	old = h
	b.add(update{Message: wire.Message{Health: &wire.Stats{}, Boot: 2}}, now)
	if !packetImpaired(b.health(now), old) {
		t.Fatal("helper restart ignored")
	}
}

func TestReferenceGuards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		health Health
		style  string
	}{
		{"absent", Health{}, "ok"},
		{"stale", Health{Packet: true, Stale: true}, "ok"},
		{"drops", Health{Packet: true, Capture: wire.Stats{Drops: 1}}, "ok"},
		{"direction", Health{Packet: true, Capture: wire.Stats{MissingDirection: 1}}, "ok"},
		{"unknown queue", Health{Packet: true, QueueDrops: 1}, "ok"},
		{"maintenance", Health{Packet: true, Maintenance: true}, "ok"},
		{"timing", Health{Packet: true}, "untimed"},
		{"one-way", Health{Packet: true}, "one-way"},
		{"disruption", Health{Packet: true}, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := openWorker("", "")
			for m := int64(1); m <= 5; m++ {
				smallWindow(w, m, 8, tc.style, tc.health, 0)
			}
			r := smallWindow(w, 6, 8, "late", Health{Packet: true}, 0)
			if r.Service.PriorHellos != 0 || r.Service.Disruption {
				t.Fatal(r.Service)
			}
		})
	}
	w := openWorker("", "")
	h := Health{Packet: true, Xray: true, Core: "unknown", Exporter: true, RecentDelivery: true}
	for m := int64(1); m <= 5; m++ {
		smallWindow(w, m, 8, "ok", h, 8)
	}
	r := smallWindow(w, 6, 8, "late", h, 0)
	if r.Service.PriorHellos != 40 || !r.Service.Disruption || w.m.Updated != 0 || r.ModelEligible {
		t.Fatal("reader alerts selected packet sample", r.Service)
	}
	r = smallWindow(w, 70, 8, "late", h, 0)
	if r.Service.PriorHellos != 0 || r.Service.Disruption {
		t.Fatal("expired reference")
	}
}

func TestSmallSparseBoundRecovery(t *testing.T) {
	h := Health{Packet: true, FileReader: true, Xray: true, Unconfirmed: true, Core: "unknown"}
	w := openWorker("", "")
	for m := int64(1); m <= 100; m++ {
		r := smallWindow(w, m, 2, "failed", h, 0)
		if r.Service.Disruption != (m >= 3) || len(w.sparse) > 6 || len(w.prior) > 0 || r.Service.SparseResets != min(12, int(m)*2) {
			t.Fatal(m, r.Service)
		}
		if m >= 3 && !strings.Contains(r.Incident, "episode 4 active") {
			t.Fatal("episode split", r.Incident)
		}
	}
	for m := int64(101); m <= 103; m++ {
		smallWindow(w, m, 0, "ok", h, 0)
	}
	if w.active == 0 {
		t.Fatal("silence is not recovery")
	}
	for m := int64(104); m <= 106; m++ {
		r := smallWindow(w, m, 2, "ok", h, 0)
		if r.Service.Disruption || (w.active == 0) != (m == 106) || len(w.sparse) > 0 {
			t.Fatal(m, r.Incident)
		}
	}
	for m := int64(107); m <= 200; m++ {
		style := "isolated"
		if m%4 == 0 {
			style = "failed"
		}
		r := smallWindow(w, m, 2, style, h, 0)
		if r.Service.Disruption || r.Incident != "" || len(w.prior) > 61 {
			t.Fatal("isolated retries", m, r.Service)
		}
	}
}

func TestSparseBreaks(t *testing.T) {
	clean := Health{Packet: true, Xray: true, Core: "verified"}
	for _, cause := range []string{"maintenance", "capture", "bad-time", "one-way", "missing-minute", "duplicate", "normal", "quiet"} {
		t.Run(cause, func(t *testing.T) {
			w := openWorker("", "")
			for m := int64(1); m <= 2; m++ {
				r := smallWindow(w, m, 2, "failed", clean, 0)
				if r.Incident != "" || w.m.Updated != 0 || !r.ModelEligible {
					t.Fatal("premature warning or fitting")
				}
			}
			h := clean
			n, style := 2, "failed"
			switch cause {
			case "maintenance":
				h.Maintenance = true
			case "capture":
				h.Capture.Loss = 1
			case "bad-time":
				style = "untimed"
			case "one-way":
				style = "one-way"
			case "normal":
				style = "ok"
			case "quiet":
				n = 0
			case "duplicate":
				smallWindow(w, 2, 2, style, h, 0)
			}
			if cause != "missing-minute" && cause != "duplicate" {
				r := smallWindow(w, 3, n, style, h, 0)
				if r.Service.Disruption {
					t.Fatal("invalid minute included")
				}
			}
			for m := int64(4); m <= 6; m++ {
				r := smallWindow(w, m, 2, "failed", clean, 0)
				if r.Service.Disruption != (m == 6) {
					t.Fatal(cause, m, r.Service)
				}
			}
		})
	}
}

func TestSparseRequiresBothDirections(t *testing.T) {
	for _, counts := range [][2]int{{0, 3}, {3, 0}, {0, 0}, {3, 3}} {
		w := openWorker("", "")
		for m := int64(1); m <= 4; m++ {
			var flows []Flow
			for j := int64(0); j < 2; j++ {
				t0 := m*60000 + j + 100
				flows = append(flows, Flow{Start: t0, End: t0 + 4000, HelloAt: t0 + 30, Hello: "complete", Reset: true, Packets: counts})
			}
			r, _ := summarize(m, flows, nil, Health{Packet: true})
			w.apply(&r, false)
			complete := counts == [2]int{3, 3}
			if r.Service.PacketCovered != complete || r.Service.Disruption != (complete && m >= 3) {
				t.Fatal(m, counts, r.Service)
			}
		}
	}
}
