package reachobserver

import (
	"encoding/json"
	"fmt"
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"os"
	"strings"
	"testing"
)

func TestJoinKit(t *testing.T) {
	f, _ := os.Open("fixtures/join-cases.jsonl")
	defer f.Close()
	count := 0
	err := stream(f, func(line []byte) error {
		var c struct {
			Flows    [][]any
			Event    []any
			Expected string
			Index    *int `json:"flow_index"`
		}
		if e := json.Unmarshal(line, &c); e != nil {
			return e
		}
		var fs []Flow
		for _, x := range c.Flows {
			fs = append(fs, Flow{Peer: x[0].(string), Listener: x[1].(string), Start: int64(x[2].(float64)), End: int64(x[3].(float64))})
		}
		p, _ := c.Event[0].(string)
		l, _ := c.Event[1].(string)
		i, q := match(fs, Event{Peer: p, Listener: l, At: int64(c.Event[2].(float64))})
		if q != c.Expected || c.Index != nil && *c.Index != i {
			t.Error(count, q, i)
		}
		count++
		return nil
	})
	if err != nil || count != 6 {
		t.Fatal(err, count)
	}
}
func TestPipeline(t *testing.T) {
	e, ok := xray("2026/01/02 10:00:00.001000 [Info] transport/internet/tcp: REALITY: processed invalid connection from 192.0.2.1:4000: canary", 1767348000002)
	if !ok || e.Uncertainty != 2 {
		t.Fatal("format")
	}
	b := buffer{}
	b.add(update{Event: &e}, e.At+100)
	b.add(update{Event: &e}, e.At+200)
	f := Flow{Peer: e.Peer, Listener: "192.0.2.2:443", Start: e.At - 1, End: e.At + 300, Hello: "complete", Reset: true}
	b.add(update{Message: wire.Message{Flow: &f}}, e.At+1000)
	r, _ := summarize(e.At/60000, b.fs, b.es, b.health(e.At+1000))
	out, _ := json.Marshal(r)
	if r.Partial != 1 || r.Health.Duplicate != 1 || r.Visibility != "both" || strings.Contains(string(out), "192.0") || strings.Contains(string(out), "canary") {
		t.Fatal(string(out))
	}
	t.Log(string(out))
	if !b.health(e.At + 6000).Stale {
		t.Fatal("stale")
	}
	e.Translated = true
	if _, q := match(b.fs, e); q != "unmatched" {
		t.Fatal(q)
	}
	b.trim(e.At + 1000)
	if len(b.fs)+len(b.es)+len(b.ids) != 0 {
		t.Fatal("expiry")
	}
}
func TestHealth(t *testing.T) {
	for _, h := range []Health{{}, {Packet: true}, {Xray: true}, {Packet: true, Xray: true}, {Snapshot: true}, {Stale: true}} {
		r, _ := summarize(1, nil, nil, h)
		if (r.Rejections != nil) != h.Xray {
			t.Fatal(h)
		}
		fmt.Println(r.Visibility)
	}
}
func TestBoundsAndMissing(t *testing.T) {
	c := make(chan update, 1)
	before := drops.Load()
	offer(c, update{})
	offer(c, update{})
	if drops.Load() != before+1 {
		t.Fatal("unbounded")
	}
	drops.Store(before)
	b := buffer{}
	for i := range 16400 {
		e := Event{ID: uint64(i), At: 40001, Kind: "rejection"}
		b.add(update{Event: &e}, 40001)
	}
	b.add(update{Event: &Event{At: 1}}, 40001)
	b.add(update{Event: &Event{At: 50000}}, 40001)
	if b.h.Invalid != 2 {
		t.Fatal("untyped event admitted")
	}
	b.add(update{Event: &Event{Kind: "rejection", At: 1}}, 40001)
	b.add(update{Event: &Event{Kind: "rejection", At: 50000}}, 40001)
	if b.h.QueueDrops != 16 || b.h.Late != 2 {
		t.Fatal(b.h)
	}
	for _, boot := range []int64{100, 101} {
		b.add(update{Message: wire.Message{Health: &wire.Stats{Loss: 3}, Boot: boot}}, 40200)
	}
	if b.h.Restarts != 1 || b.h.Capture.Loss != 3 {
		t.Fatal(b.h)
	}
}
func TestComparison(t *testing.T) {
	var fs []Flow
	var es []Event
	for i := range 8 {
		p := fmt.Sprintf("192.0.2.3:%d", 9000+i)
		f := Flow{Peer: p, Listener: "192.0.2.4:443", Start: 1, End: 22, Reset: true, Hello: "partial"}
		if i > 4 {
			f.Hello = "complete"
			es = append(es, Event{Kind: "rejection", Peer: p, At: 10, Ingest: 11})
		}
		fs = append(fs, f)
	}
	es = append(es, Event{Kind: "rejection", Self: true}, Event{Kind: "fetch"}, Event{Kind: "verified_accept"})
	both, _ := summarize(0, fs, es, Health{Packet: true, Xray: true})
	packets, _ := summarize(0, fs, nil, Health{Packet: true})
	logs, _ := summarize(0, nil, es, Health{Xray: true})
	if both.Partial != 3 || both.Early != 5 || *both.Acceptances != 1 || *both.Fetches != 1 || packets.Rejections != nil || logs.Flows != nil || logs.UnmatchedEvents != 3 {
		t.Fatal("populations")
	}
	for _, r := range []Report{logs, packets, both} {
		t.Log(r.Visibility, r.Rule, "early", r.Early, "linked", r.Partial)
	}
}
func TestUnknownAndDuplicate(t *testing.T) {
	b := buffer{}
	f := Flow{Peer: "192.0.2.1:123", Listener: "192.0.2.2:443", Start: 1, End: 88, Hello: "partial"}
	for range 2 {
		b.add(update{Message: wire.Message{Flow: &f}}, 100)
	}
	if len(b.fs) != 1 || b.h.Duplicate != 1 {
		t.Fatal("duplicate flow")
	}
	b.trim(99)
	if len(b.seen) != 0 {
		t.Fatal("transient ids")
	}
	r, _ := summarize(0, nil, nil, Health{Packet: true, Xray: true})
	openWorker("", "").apply(&r, true)
	if r.Rejections != nil || r.Flows != nil || !r.Incomplete {
		t.Fatal("censored")
	}
	e, ok := xray("REALITY: processed invalid connection from [2001:db8::1]:4321: canary", 9)
	if !ok || e.Uncertainty != 1000 {
		t.Fatal("receipt")
	}
}
func TestQuietFileIsUnknown(t *testing.T) {
	b := buffer{file: true}
	b.add(update{State: "reader"}, 100000)
	h := b.health(100000)
	r, _ := summarize(1, nil, nil, h)
	if !h.Xray || !h.Unconfirmed || r.Rejections != nil {
		t.Fatal("unverified quiet file")
	}
}
