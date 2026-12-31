package reachobserver

import (
	"math/rand"
	"testing"
)

func history(t *testing.T, dir string, from, to int64) {
	t.Helper()
	rng := rand.New(rand.NewSource(5))
	byDay := map[int64][]Candidate{}
	for m := from; m < to; m++ {
		n := 3 + rng.Intn(6)
		if h := m / 60 % 24; h > 15 && h < 22 {
			n += 12 + rng.Intn(10)
		}
		byDay[m/1440] = append(byDay[m/1440], Candidate{m, [2]int{n, rng.Intn(2)}})
	}
	for day, rows := range byDay {
		if err := save(dir+"/counts-"+string([]byte{byte('0' + day%14/10), byte('0' + day%14%10)})+".json", rows); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHistoryIsFittedHere(t *testing.T) {
	dir := t.TempDir()
	from := int64(20000 * 1440)
	history(t, dir, from, from+2*1440)
	if fitHistory(dir, fresh()) != nil {
		t.Fatal("fitted from two days")
	}
	history(t, dir, from, from+5*1440)
	live := fresh()
	for m := from + 3*1440; m < from+5*1440; m++ {
		live.step(m, []float64{8, 0}, false)
	}
	m := fitHistory(dir, live)
	if m == nil || len(m.I) != fitTrees || m.Fitted != from+5*1440-1 || m.CutIF <= 0 || m.CutH <= 0 || m.Updated != live.Updated {
		t.Fatal("not fitted")
	}
	if fitHistory(dir, m) != nil {
		t.Fatal("fitted twice on the same data")
	}
	usual, odd := *m, *m
	usual.Last, odd.Last = m.Fitted, m.Fitted
	a, b := usual.step(m.Fitted+1, []float64{9, 0}, true), odd.step(m.Fitted+1, []float64{900, 40}, true)
	if a.IsolationUnusual || !b.IsolationUnusual || *b.Isolation <= *a.Isolation {
		t.Fatalf("usual %v, odd %v, cut %v", *a.Isolation, *b.Isolation, m.CutIF)
	}
	path := dir + "/baseline.json"
	if m.checkpoint(path) != nil {
		t.Fatal("not saved")
	}
	if w := openWorker(path, ""); w.failed || w.m.Fitted != m.Fitted || len(w.m.I) != fitTrees {
		t.Fatal("not read back")
	}
}

// What a server with real clients sees: connections that last, a scanner, a
// network card that merges, and most minutes without any stranger.
func TestOrdinaryMinutesAreLearned(t *testing.T) {
	w := openWorker("", "")
	for m := int64(1); m <= 300; m++ {
		at := m * 60000
		fs := []Flow{
			{Peer: "192.0.2.1:6789", Listener: "192.0.2.9:443", Start: at + 100, End: at + 29000, Packets: [2]int{90, 90}, SynAck: true, Established: true, Hello: "complete", HelloAt: at + 120, ReplyAt: at + 180, Incomplete: true, OpenAtExpiry: true, Offload: true},
			{Peer: "192.0.2.1:6790", Listener: "192.0.2.9:443", Start: at + 900, End: at + 29900, Packets: [2]int{90, 90}, SynAck: true, Established: true, Hello: "complete", HelloAt: at + 920, Incomplete: true, Offload: true},
			{Peer: "192.0.2.7:6791", Listener: "192.0.2.9:443", Start: at + 5000, End: at + 5100, Packets: [2]int{3, 3}, SynAck: true, Established: true, Hello: "unknown", Incomplete: true, Fin: true},
		}
		h := Health{Packet: true, Xray: true, Core: "verified"}
		r, _ := summarize(m, fs, nil, h)
		w.process(&r, gaps{})
		if r.Rejections == nil || *r.Rejections != 0 || r.Models.Learning != "updated" {
			t.Fatalf("minute %d: %+v", m, r.Models)
		}
	}
	if w.m.Updated != 300 || !w.m.Warm {
		t.Fatalf("%d", w.m.Updated)
	}
}

// An old config on one phone knocks day and night. Learning waits an hour, then
// goes on. Strangers from everywhere, or trouble of the clients, still hold it.
func TestOldConfigDoesNotStopLearning(t *testing.T) {
	for name, tc := range map[string]struct {
		addresses int
		trouble   bool
		learns    bool
	}{"one phone": {1, false, true}, "many": {9, false, false}, "clients in trouble": {1, true, false}} {
		w := openWorker("", "")
		for m := int64(1); m <= 200; m++ {
			at := m * 60000
			var fs []Flow
			for i := range 8 {
				f := Flow{Peer: "192.0.2.1:" + string(rune('1'+i)) + "000", Listener: "192.0.2.9:443", Start: at + int64(i)*100, End: at + 3000, Packets: [2]int{9, 9}, SynAck: true, Established: true, Hello: "complete", HelloAt: at + 900, ReplyAt: at + 950, Fin: true}
				if tc.trouble && m > 80 {
					f.ReplyAt, f.Fin, f.Reset = 0, false, true
				}
				fs = append(fs, f)
			}
			var es []Event
			for i := range int(m%2)*9 + 1 {
				es = append(es, Event{Kind: "rejection", Peer: "198.51.100." + string(rune('1'+i%tc.addresses)) + ":" + string(rune('1'+i%9)) + "001", At: at + int64(i)*50, Ingest: at + 9000, Uncertainty: 2, Reason: 1})
			}
			r, _ := summarize(m, fs, es, Health{Packet: true, Xray: true, Core: "verified"})
			w.process(&r, gaps{})
		}
		if (w.m.Updated > 100) != tc.learns {
			t.Errorf("%s: learned from %d minutes", name, w.m.Updated)
		}
	}
}
