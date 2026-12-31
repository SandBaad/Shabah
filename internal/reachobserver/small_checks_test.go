package reachobserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
)

// Eight synthetic users. Keep connection evidence constant across reader modes.
func smallWindow(w *worker, minute int64, n int, style string, h Health, unrelated int) Report {
	base := minute * 60000
	var fs []Flow
	for j := range n {
		start := base + int64(1000+j*3000)
		f := Flow{Peer: fmt.Sprintf("192.0.2.%d:30000", 1+(int(minute)+j)%8), Listener: "192.0.2.50:443", Start: start, End: start + 4200, Hello: "complete", HelloAt: start + 120, ReplyAt: start + 195, Fin: true, Packets: [2]int{4, 5}}
		switch style {
		case "late":
			f.ReplyAt = start + 2550
		case "failed":
			f.ReplyAt = 0
			f.Fin = false
			f.Reset = true
		case "isolated":
			if j == 0 {
				f.ReplyAt = 0
				f.Fin = false
				f.Reset = true
			}
		case "untimed":
			f.HelloAt = 0
		case "one-way":
			f.Packets[1] = 0
			f.Incomplete = true
		}
		fs = append(fs, f)
	}
	var es []Event
	for j := range unrelated {
		at := base + 30000 + int64(j*100)
		es = append(es, Event{Kind: "rejection", Peer: "198.51.100.1:41200", At: at, Ingest: at + 10, ID: uint64(j + 1)})
	}
	r, _ := summarize(minute, fs, es, h)
	w.apply(&r, impaired(h, Health{}))
	return r
}

func TestSmallIndependentReference(t *testing.T) {
	for _, mode := range []string{"absent", "quiet-file", "quiet-tap", "delivering"} {
		h := Health{Packet: true, Core: "unknown", Xray: mode != "absent", FileReader: mode == "quiet-file", Exporter: mode == "quiet-tap" || mode == "delivering", Unconfirmed: mode != "delivering", RecentDelivery: mode == "delivering"}
		extra := 0
		if h.RecentDelivery {
			extra = 1
		}
		w := openWorker("", "")
		for m := int64(1); m <= 4; m++ {
			smallWindow(w, m, 8, "ok", h, extra)
		}
		r := smallWindow(w, 5, 8, "late", h, extra)
		t.Log(mode, r.Service.PriorHellos, r.Service.Disruption, w.m.Updated)
		if r.Service.PriorHellos != 32 || !r.Service.Disruption || extra == 0 && (w.m.Updated != 0 || r.Rejections != nil || !r.Incomplete) {
			t.Error("wrong timing reference or joint eligibility", mode)
		}
	}
}

func TestSmallIndependentSparse(t *testing.T) {
	w := openWorker("", "")
	h := Health{Packet: true}
	first := 0
	for m := 1; m <= 12; m++ {
		r := smallWindow(w, int64(m), 1, "failed", h, 0)
		if r.Service.Disruption && first == 0 {
			first = m
		}
	}
	t.Log("first warning in 12 one-flow minutes", first)
	if first < 3 || first > 10 {
		t.Fatal("no bounded warning for persistent failure")
	}
}

func TestSmallIndependentRemote(t *testing.T) {
	h := Health{Packet: true, Xray: true, Core: "verified"}
	payload := func(style string) []byte {
		w := openWorker("", "")
		for m := int64(1); m <= 3; m++ {
			smallWindow(w, m, 8, "ok", h, 0)
		}
		r := smallWindow(w, 4, 8, style, h, 0)
		if r.Service.Disruption != (style == "late") {
			t.Fatal("local control")
		}
		data, _ := json.Marshal(aggregate(r))
		t.Log(style, string(data))
		return data
	}
	if bytes.Equal(payload("ok"), payload("late")) {
		t.Fatal("remote missed latency decline")
	}
}
