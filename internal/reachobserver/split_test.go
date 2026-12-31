package reachobserver

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBoundedSplit(t *testing.T) {
	if private("0.0.0.0:1234") || private("1.1.1.1:1234") || !private("[::1]:9090") {
		t.Fatal("scope")
	}
	l := &link{queue: make(chan Batch, 4)}
	r := Report{Minute: 1, Rule: "secret-canary", Flows: ptr(8), Timeline: []Trace{{Fact: "private-canary"}}}
	for range 20 {
		l.submit(&r)
	}
	if l.lost.Load() != 16 || r.Remote != "stale" {
		t.Fatal("queue")
	}
	b := <-l.queue
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), "canary") || b.valid(7) || !b.valid(2) {
		t.Fatal("privacy/age")
	}
	if decode(strings.NewReader("{\"IP\":1}\n"), &b) == nil {
		t.Fatal("schema")
	}
}
