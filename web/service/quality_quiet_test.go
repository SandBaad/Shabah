package service

import (
	"context"
	"testing"
	"time"
)

func row(n, v int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// A server that drops ping must not make a working tunnel look dead.
func TestQuietLinks(t *testing.T) {
	const pair = 9301
	silent := summarize(LinkQuality{Name: "shb9", Kind: "route", Pair: pair, Side: "exit", Peer: "10.213.9.2", Up: true}, row(60, -1))
	if silent.Grade != "down" {
		t.Fatalf("without any other word it is down: %+v", silent)
	}
	put := func(st TunnelStatus) {
		pairReports.mu.Lock()
		pairReports.last[pair], pairReports.at[pair] = st, time.Now()
		pairReports.mu.Unlock()
	}
	put(TunnelStatus{Pair: pair, Way: wayGRE, Trace: row(40, 810)})
	if q := truly(silent); q.Grade != "good" || !q.Quiet || q.Loss != 0 || q.Avg != 81 {
		t.Fatalf("the checks of the entry count: %+v", q)
	}
	put(TunnelStatus{Pair: pair, Way: wayGRE, Trace: row(40, -1)})
	if q := truly(silent); q.Grade != "down" || q.Quiet {
		t.Fatalf("nothing gets through at all: %+v", q)
	}
	put(TunnelStatus{Pair: pair, Way: wayGRE}) // a version from before
	if q := truly(silent); q.Grade != "down" {
		t.Fatalf("no word about the checks: %+v", q)
	}
	put(TunnelStatus{Pair: pair, Way: wayGRE, Ways: []WayState{{Kind: wayGRE, OK: true, RTT: 81}}})
	if q := truly(silent); q.Grade != "good" || !q.Quiet || q.Avg != 81 || q.Way != "" {
		t.Fatalf("an older entry says that GRE works: %+v", q)
	}
	put(TunnelStatus{Pair: pair, Way: wayCover, Trace: row(40, 760), Ways: []WayState{{Kind: wayCover, OK: true, RTT: 76}}})
	if q := truly(silent); q.Grade != "good" || q.Way != wayCover || len(q.Samples) != 40 {
		t.Fatalf("the way in use counts: %+v", q)
	}
	good := summarize(LinkQuality{Kind: "route", Pair: pair, Side: "exit", Up: true}, row(60, 800))
	put(TunnelStatus{Pair: pair, Way: wayGRE, Trace: row(40, 900)})
	if q := truly(good); q.Quiet || q.Avg != 80 {
		t.Fatalf("ping that works is left alone: %+v", q)
	}

	ctl := summarize(LinkQuality{Name: "shbc9", Kind: "control", Peer: "10.213.9.6", Up: true}, row(60, -1))
	if q := truly(ctl); q.Grade != "down" {
		t.Fatalf("no reports, no ping: %+v", q)
	}
	ctlHeard.note("203.0.113.7")
	ctlHeard.note("10.213.9.6")
	if q := truly(ctl); q.Grade != "good" || !q.Quiet || ctlHeard.lately("203.0.113.7") {
		t.Fatalf("reports come through it: %+v", q)
	}
	ctl.Up = false
	if q := truly(ctl); q.Quiet {
		t.Fatalf("an interface that is gone is gone: %+v", q)
	}
}

// When the entry's core is a new one, the exit calls it again, once.
func TestEntryCoreAnew(t *testing.T) {
	ends := 0
	core := &wayCore{}
	stop := context.CancelFunc(func() { ends++ })
	core.end.Store(&stop)
	core.began.Store(1)
	c := &carry{core: core, spec: CarrySpec{Side: "exit", Ways: []WaySpec{{Kind: wayCover}, {Kind: wayCall}}}}
	step := func(id int64, way string, want int) {
		t.Helper()
		if c.entryCore(id, way); ends != want {
			t.Fatalf("core %d over %s: called again %d times, want %d", id, way, ends, want)
		}
	}
	step(100, wayGRE, 0)
	step(100, wayGRE, 0)
	step(200, wayCover, 0) // clients are on it
	step(200, wayGRE, 1)
	core.began.Store(2)
	step(200, wayGRE, 1)
	core.began.Store(3) // both have started anew
	step(300, wayGRE, 1)
	step(400, wayGRE, 2)
	core.began.Store(5)
	step(0, wayGRE, 2) // an older entry, which is then updated
	step(0, wayGRE, 2)
	step(450, wayGRE, 3)
	step(450, wayGRE, 3)
	ends = 2
	c.spec.Ways = []WaySpec{{Kind: wayCover}}
	core.began.Store(6)
	step(400, wayGRE, 2)
	step(500, wayGRE, 2) // the others find back by themselves
}
