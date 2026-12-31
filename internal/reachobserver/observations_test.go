package reachobserver

import (
	"encoding/json"
	"fmt"
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"strings"
	"testing"
)

func TestQuietEvidence(t *testing.T) {
	for _, core := range []string{"verified", "disabled", "stopped"} {
		r, _ := summarize(1, nil, nil, Health{Packet: true, Xray: true, Core: core})
		w := openWorker("", "")
		w.apply(&r, false)
		if (r.Rejections != nil) != (core == "verified") || (w.m.Updated == 1) != (core == "verified") {
			t.Fatal(core)
		}
	}
	var b buffer
	b.add(update{State: "reader"}, 120100)
	b.add(update{Event: &Event{At: 120101, Kind: "rejection"}}, 120101)
	r, _ := summarize(1, nil, b.es, b.health(120102))
	if r.Rejections != nil || !r.Health.Unconfirmed {
		t.Fatal("future event certified quiet")
	}
}
func TestPatternPrecision(t *testing.T) {
	var es []Event
	for j := range 10 {
		line := fmt.Sprintf("2026/01/02 10:00:%02d.000123 [Info] REALITY: processed invalid connection from 192.0.2.1:%d: authentication failed canary", j, 2000+j)
		e, ok := xray(line, 1)
		if !ok {
			t.Fatal("parse")
		}
		es = append(es, e)
	}
	r, _ := summarize(es[0].At/60000, nil, es, Health{Xray: true})
	if r.Pattern.Authentication != 10 || !strings.HasPrefix(r.Pattern.Timing, "regular") || !strings.HasPrefix(r.Pattern.Concentration, "concentrated") {
		t.Fatal(r.Pattern)
	}
	es[4].At += 600
	if !strings.HasPrefix(patterns(es).Timing, "variable") {
		t.Fatal("irregular")
	}
	es[3].Reason = 0
	if patterns(es).Unknown != 1 || patterns(es).Timing != "mixed reasons" {
		t.Fatal("populations")
	}
	data, _ := json.Marshal(r)
	batch, _ := json.Marshal(aggregate(r))
	if strings.Contains(string(data), "192.0") || strings.Contains(string(data), "canary") || strings.Contains(string(batch), "Pattern") {
		t.Fatal("privacy")
	}
}
func TestReplyBaseline(t *testing.T) {
	w := openWorker("", "")
	for i := range 4 {
		r := Report{Minute: int64(i), Visibility: "both", Flows: ptr(8), Rejections: ptr(0), Complete: 8, Eligible: 8, Replies: 8}
		if i == 3 {
			r.Replies = 2
		}
		r.assess()
		w.apply(&r, false)
		if i == 3 && (!r.Service.Disruption || r.Service.PriorHellos != 24 || *r.Service.Change != -.75 || w.m.Updated != 3) {
			t.Fatal(r)
		}
	}
	r := Report{Complete: 1, Service: Service{NoReplyReset: 1}}
	r.assess()
	if r.Service.Disruption {
		t.Fatal("one reset")
	}
}
func TestCadenceAndLoss(t *testing.T) {
	var b buffer
	for i := range 250 * 215 {
		now := int64(60000 + 4*i)
		f := Flow{Peer: fmt.Sprintf("192.0.2.1:%d", 1000+i), Listener: "192.0.2.2:443", Start: now, End: now + 1, Fin: true, Hello: "partial"}
		b.add(update{Message: wire.Message{Flow: &f}}, now+1)
		if (i+1)%15000 == 8750 && i >= 23749 {
			minute := int64((i + 1 - 8750) / 15000)
			r, _ := summarize(minute, b.fs, b.es, Health{Packet: true})
			if *r.Flows != 15000 || b.h.QueueDrops != 0 {
				t.Fatal(minute, *r.Flows, b.h.QueueDrops)
			}
			b.trim((minute+1)*60000 - 4000)
		}
	}
	b.fs = make([]Flow, maxFlows)
	f := Flow{Peer: "192.0.2.1:32", Listener: "192.0.2.2:443", Hello: "absent"}
	b.add(update{Message: wire.Message{Flow: &f}}, 1)
	if !impaired(b.h, Health{}) || b.h.QueueDrops != 1 {
		t.Fatal("hidden overflow")
	}
}
func TestIndependentHealth(t *testing.T) {
	b := buffer{}
	b.add(update{State: "reader"}, 100000)
	h := b.health(100001)
	if !h.Exporter || h.Core != "unknown" || h.RecentDelivery || h.state() != "reader_only" {
		t.Fatal(h)
	}
	b.add(update{Event: &Event{At: 100002, Kind: "rejection"}}, 100002)
	if !b.health(100003).RecentDelivery {
		t.Fatal("delivery")
	}
	b.add(update{State: "reader"}, 200000)
	if b.health(200000).RecentDelivery {
		t.Fatal("heartbeat masked outage")
	}
}
func TestReasonAndDedup(t *testing.T) {
	line := "2026/01/02 10:00:00.002100 [Info] REALITY: processed invalid connection from 192.0.2.10:24000: server name mismatch: private.invalid"
	e, ok := xray(line, 1)
	if !ok || e.Reason != 2 {
		t.Fatal("reason")
	}
	var b buffer
	for i := range 2 {
		e.Ingest = e.At + int64(i)
		b.add(update{Event: &e}, e.Ingest)
	}
	if b.h.Duplicate != 1 || len(b.es) != 1 {
		t.Fatal("replay")
	}
	r, _ := summarize(e.At/60000, nil, b.es, Health{Xray: true})
	encoded, _ := json.Marshal(r)
	if r.Pattern.NameMismatch != 1 || strings.Contains(string(encoded), "private.invalid") {
		t.Fatal("privacy")
	}
}
