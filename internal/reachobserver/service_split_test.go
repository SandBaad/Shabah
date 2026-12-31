package reachobserver

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestServiceBatches(t *testing.T) {
	m := time.Now().Unix()/60 - 1
	w := openWorker("", "")
	h := Health{Packet: true, Core: "unknown"}
	for i := m - 2; i < m; i++ {
		smallWindow(w, i, 2, "failed", h, 0)
	}
	r := smallWindow(w, m, 2, "failed", h, 0)
	b := aggregate(r)
	if !b.valid(m+1) || b.Version != 2 || !b.Missing || b.Reader || b.Failures != nil || b.advice().Code != 3 || !b.Service.Covered {
		t.Fatal(b)
	}
	data, _ := json.Marshal(b)
	var fields map[string]json.RawMessage
	if len(data) >= 512 || json.Unmarshal(data, &fields) != nil || len(fields) != 12 || string(fields["Service"]) != `{"Covered":true,"Disruption":true}` {
		t.Fatal(string(data))
	}
	for _, name := range []string{"Version", "Minute", "Starts", "Failures", "Eligible", "Early", "Linked", "Packet", "Reader", "Missing", "Drops", "Service"} {
		if fields[name] == nil {
			t.Fatal(name)
		}
	}
	legacy := b.legacy()
	if !legacy.valid(m+1) || legacy.advice().Code != 2 || !legacy.advice().forVersion(1) {
		t.Fatal("legacy behavior")
	}
	wire, _ := json.Marshal(legacy)
	if strings.Contains(string(wire), "Service") {
		t.Fatal("v1 extension")
	}
	for _, edit := range []func(*Batch){
		func(b *Batch) { b.Version = 1 }, func(b *Batch) { b.Version = 3 },
		func(b *Batch) { b.Service = nil }, func(b *Batch) { b.Packet = false },
		func(b *Batch) { b.Missing = false }, func(b *Batch) { b.Starts = ptr(5) },
	} {
		bad := b
		edit(&bad)
		if bad.valid(m + 1) {
			t.Fatal("invalid batch", bad)
		}
	}
	partial := b
	partial.Service = &ServiceSignal{Disruption: true}
	if !partial.valid(m+1) || partial.advice().Code != 2 {
		t.Fatal("partial evidence")
	}
	for _, v1 := range []bool{false, true} {
		l := &link{legacy: v1, queue: make(chan Batch, 1)}
		l.submit(&r)
		batch := <-l.queue
		if (batch.Version == 1) != v1 || (batch.Service == nil) != v1 {
			t.Fatal(batch)
		}
		view := View{Recent: []Report{r}}
		a := batch.advice()
		a.Code = 1
		a.Minute--
		l.last.Store(&a)
		l.refresh(&view)
		if view.Recent[0].Remote != "stale" {
			t.Fatal("wrong-minute response")
		}
		a.Minute = m
		a.Version = 2
		if !v1 {
			a.Version = 0
		}
		l.refresh(&view)
		if view.Recent[0].Remote != "stale" {
			t.Fatal("wrong-version response")
		}
		a.Version = batch.advice().Version
		l.refresh(&view)
		got := view.Recent[0]
		if got.Remote != "no rule triggered" || !got.Service.Disruption || got.Rule != r.Rule || got.Incident != r.Incident || got.Impact != r.Impact {
			t.Fatal("remote overrode local evidence")
		}
	}
}
