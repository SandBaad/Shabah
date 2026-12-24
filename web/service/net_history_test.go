package service

import (
	"testing"
	"time"
)

func TestNetHistory(t *testing.T) {
	h, at := &NetHistory{}, time.Unix(1000, 0)
	h.add(at, 100, 200)
	if _, ok := h.Last(); ok {
		t.Fatal("one reading is not a speed yet")
	}
	h.add(at.Add(2*time.Second), 300, 1200)
	if p, _ := h.Last(); p.Up != 100 || p.Down != 500 {
		t.Fatalf("speed %+v", p)
	}
	h.add(at.Add(4*time.Second), 0, 0)
	if p, _ := h.Last(); p.Up != 0 || p.Down != 0 {
		t.Fatalf("a counter that went back gave %+v", p)
	}
	for i := 3; i < 400; i++ {
		h.add(at.Add(time.Duration(i)*2*time.Second), uint64(i), uint64(i))
	}
	points, seq, full := h.Since(0)
	if len(points) != netHistorySize || seq != 1399 || !full {
		t.Fatalf("%d points, number %d", len(points), seq)
	}
	if points, _, full = h.Since(seq - 3); len(points) != 3 || full {
		t.Fatalf("%d points after a short absence, full %v", len(points), full)
	}
	for _, since := range []int64{seq - 200, seq + 5} {
		if points, _, full = h.Since(since); len(points) != netHistorySize || !full {
			t.Fatalf("since %d: %d points, full %v", since, len(points), full)
		}
	}
	if points, _, full = h.Since(seq); len(points) != 0 || full {
		t.Fatalf("%d points when nothing is new", len(points))
	}
	h.add(at.Add(time.Hour), 1000, 1000)
	if points, _, _ = h.Since(seq); len(points) != 1 {
		t.Fatalf("%d points after a long pause", len(points))
	}
}
