package reachobserver

import (
	"fmt"
	"strings"
	"testing"
)

func iHealth() Health { return Health{Packet: true, Xray: true, Core: "verified"} }

func TestISustainedSlowReplies(t *testing.T) {
	for _, h := range []Health{iHealth(), {Packet: true}, {Packet: true, Xray: true, FileReader: true, Unconfirmed: true}} {
		w := openWorker("", "")
		for m := int64(1); m <= 4; m++ {
			smallWindow(w, m, 8, "ok", h, 0)
		}
		priorUpdates := w.m.Updated
		first := int64(0)
		var r Report
		for m := int64(5); m <= 19; m++ {
			r = smallWindow(w, m, 2, "late", h, 0)
			if r.Service.Disruption && first == 0 {
				first = m
			}
		}
		t.Logf("first warning minute=%d prior=%d added training rows=%d", first, r.Service.PriorHellos, w.m.Updated-priorUpdates)
		if first != 7 || !r.Service.Disruption || r.Service.PriorHellos != 32 || w.m.Updated != priorUpdates || aggregate(r).advice().Code != 3 {
			t.Error("persistent low-volume slowdown ignored or learned")
		}
	}
}

func iEarly(w *worker, m int64, n, early int, h Health) Report {
	var fs []Flow
	for j := 0; j < n; j++ {
		st := m*60000 + int64(j)*1000 + 1
		f := Flow{Peer: fmt.Sprintf("192.0.2.3:%d", 10000+j), Start: st, End: st + 600, Hello: "partial", Packets: [2]int{3, 3}, Reset: true}
		if j >= early {
			f.Hello = "complete"
			f.HelloAt = st + 100
			f.ReplyAt = st + 150
			f.Reset = false
			f.Fin = true
		}
		fs = append(fs, f)
	}
	r, _ := summarize(m, fs, nil, h)
	w.apply(&r, false)
	return r
}

func TestIRecoveryCountsEarlyCloses(t *testing.T) {
	w := openWorker("", "")
	h := iHealth()
	iEarly(w, 1, 8, 8, h)
	var r Report
	for m := int64(2); m <= 4; m++ {
		r = iEarly(w, m, 4, 3, h)
	}
	t.Logf("three early closes, one reply per minute, episode=%q, learned=%d", r.Incident, w.m.Updated)
	if w.active == 0 || w.m.Updated != 0 || len(w.prior) > 0 {
		t.Error("one reply among four attempts counted as recovery")
	}
	for m := int64(5); m <= 7; m++ {
		r = iEarly(w, m, 4, 0, h)
	}
	if w.active != 0 || !strings.Contains(r.Incident, "subsided") {
		t.Error("healthy evidence did not close the episode")
	}
}

func TestIRejectionsOnlyCannotRecover(t *testing.T) {
	w := openWorker("", "")
	h := iHealth()
	smallWindow(w, 1, 0, "ok", h, 6)
	var r Report
	for m := int64(2); m <= 4; m++ {
		r = smallWindow(w, m, 0, "ok", h, 4)
	}
	t.Logf("four rejections and no other activity per minute, episode=%q, learned=%d", r.Incident, w.m.Updated)
	if w.active == 0 || w.m.Updated != 0 {
		t.Error("continued rejections without recovery evidence")
	}
	for m := int64(5); m <= 7; m++ {
		smallWindow(w, m, 8, "ok", h, 1)
	}
	if w.active != 0 {
		t.Error("scattered unrelated events kept incident open")
	}
}

func TestIMixedSourcesHaveNoRetryCadence(t *testing.T) {
	var es []Event
	for j := 0; j < 8; j++ {
		es = append(es, Event{Kind: "rejection", Reason: 1, Peer: fmt.Sprintf("192.0.2.%d:30000", j+1), At: 60000 + int64(j)*1000, Uncertainty: 2})
	}
	r, _ := summarize(1, nil, es, iHealth())
	t.Logf("one event per address, gaps=%d timing=%s", r.GapCount, r.Pattern.Timing)
	if r.GapCount != 0 || r.MedianGapMS != nil || r.GapMADMS != nil || strings.Contains(r.Pattern.Timing, "regular") || *r.Rejections != 8 || !strings.HasPrefix(r.Pattern.Concentration, "dispersed") {
		t.Error("a retry cadence cannot be inferred across addresses")
	}
	for j := range es {
		es[j].Peer = fmt.Sprintf("192.0.2.1:%d", 2000+j)
	}
	r, _ = summarize(1, nil, es, iHealth())
	if r.GapCount != 7 || *r.MedianGapMS != 1000 || !strings.HasPrefix(r.Pattern.Timing, "regular") {
		t.Error("lost precise single-address timing")
	}
	es[0].Translated = true
	r, _ = summarize(1, nil, es, iHealth())
	if r.GapCount != 0 || strings.Contains(r.Pattern.Timing, "regular") {
		t.Error("address uncertainty ignored")
	}
}

func TestIMaintenanceRemote(t *testing.T) {
	h := iHealth()
	h.Maintenance = true
	r := iEarly(openWorker("", ""), 10, 8, 8, h)
	b := aggregate(r)
	t.Logf("maintenance, packet warning=%v remote code=%d", r.Service.Disruption, b.advice().Code)
	if !b.valid(11) || r.Service.Disruption || b.advice().Code == 3 || b.legacy().advice().Code != 3 {
		t.Error("v2 reintroduced a suppressed warning or changed v1")
	}
	h.Maintenance = false
	if aggregate(iEarly(openWorker("", ""), 10, 8, 8, h)).advice().Code != 3 {
		t.Error("lost ordinary warning")
	}
}

func TestIDelayBreaks(t *testing.T) {
	for _, c := range []string{"loss", "reset", "recovery", "missing", "invalid", "maintenance", "duplicate", "no-reference"} {
		t.Run(c, func(t *testing.T) {
			h := iHealth()
			w := openWorker("", "")
			if c != "no-reference" {
				for m := int64(1); m <= 4; m++ {
					smallWindow(w, m, 8, "ok", h, 0)
				}
			}
			for m := int64(5); m <= 6; m++ {
				if smallWindow(w, m, 2, "late", h, 0).Service.Disruption {
					t.Fatal("premature")
				}
			}
			h1 := h
			style := "late"
			switch c {
			case "loss":
				h1.Capture.Loss = 1
			case "reset":
				style = "failed"
			case "recovery":
				style = "ok"
			case "invalid":
				style = "untimed"
			case "maintenance":
				h1.Maintenance = true
			case "duplicate":
				smallWindow(w, 6, 2, "late", h, 0)
			}
			if c != "missing" && smallWindow(w, 7, 2, style, h1, 0).Service.Disruption {
				t.Fatal("incorrect continuity")
			}
			r := smallWindow(w, 8, 2, "late", h, 0)
			if r.Service.Disruption {
				t.Fatal("bridged a gap or mixed resets with delays")
			}
		})
	}
}

func TestIOpenTimingOnly(t *testing.T) {
	f := Flow{Peer: "192.0.2.1:6789", Listener: "192.0.2.2:443", Start: 61000, End: 83500, Packets: [2]int{9, 9}, SynAck: true, Established: true, Hello: "complete", HelloAt: 61200, ReplyAt: 61400, Incomplete: true, OpenAtExpiry: true}
	for name, edit := range map[string]func(*Flow){
		"known":       func(*Flow) {},
		"legacy":      func(x *Flow) { x.OpenAtExpiry = false },
		"capture":     func(*Flow) {},
		"offload":     func(x *Flow) { x.Offload = true },
		"one-way":     func(x *Flow) { x.Packets[0] = 0 },
		"no-reply":    func(x *Flow) { x.ReplyAt = 0 },
		"invalid":     func(x *Flow) { x.ReplyAt = x.End + 1 },
		"missing-ack": func(x *Flow) { x.Established = false },
		"unknown":     func(x *Flow) { x.Hello = "unknown" },
		"closed":      func(x *Flow) { x.Fin = true },
	} {
		t.Run(name, func(t *testing.T) {
			g := f
			edit(&g)
			h := iHealth()
			if name == "capture" {
				h.Capture.Loss++
			}
			r, _ := summarize(1, []Flow{g}, nil, h)
			w := openWorker("", "")
			w.apply(&r, impaired(h, Health{}))
			// bursts merged by a network card are ordinary, and every counted
			// minute can be learned from
			timed := name == "known" || name == "offload"
			if timed != r.Service.TimingCovered || timed != (len(w.prior) == 1) || r.ModelEligible != (name != "capture") || r.Service.PacketCovered || r.Eligible != 0 || r.MedianLifetimeMS != nil || r.Complete != 0 {
				t.Fatal(r.Service)
			}
			r.Service.Disruption = true
			b := aggregate(r)
			if !b.valid(2) || b.advice().Code != 2 {
				t.Fatal("unsafe or invalid remote summary", b)
			}
		})
	}
}
