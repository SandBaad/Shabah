package service

import (
	"testing"
	"time"
)

func TestSpeedMeter(t *testing.T) {
	m, at := &speedMeter{}, time.Unix(1000, 0)
	tick := func(n int, up, down int64) time.Time {
		now := at.Add(time.Duration(n) * time.Second)
		m.look(map[string][2]int64{"a": {up, down}}, now)
		return now
	}
	if r := m.rates(tick(0, 500, 9000)); len(r) != 0 {
		t.Fatalf("the first look is not a speed: %v", r)
	}
	tick(1, 600, 10000)
	if r := m.rates(tick(2, 700, 11000)); r["a"] != (Rate{100, 1000}) {
		t.Fatalf("steady transfer gave %v", r)
	}
	// the job takes 1500 more and sets the counters back; 500 follow
	m.settle(map[string][2]int64{"a": {750, 11500}})
	if r := m.rates(tick(3, 50, 500)); r["a"] != (Rate{100, 1000}) {
		t.Fatalf("around the job: %v", r)
	}
	tick(4, 50, 500)
	tick(5, 50, 500)
	if r := m.rates(tick(6, 50, 500)); len(r) != 0 {
		t.Fatalf("nothing moves any more: %v", r)
	}
	// somebody left: the job's report of the same bytes is not new traffic
	tick(7, 80, 5000)
	for n := 8; n < 12; n++ {
		m.look(map[string][2]int64{}, at.Add(time.Duration(n)*time.Second))
	}
	m.settle(map[string][2]int64{"a": {80, 5000}})
	now := at.Add(12 * time.Second)
	m.look(map[string][2]int64{}, now)
	if r := m.rates(now); len(r) != 0 {
		t.Fatalf("counted twice: %v", r)
	}
	if r := m.rates(tick(60, 9e9, 9e9)); len(r) != 0 {
		t.Fatalf("after a pause: %v", r)
	}
	tick(61, 9e9+10, 9e9)
	if r := m.rates(at.Add(90 * time.Second)); len(r) != 0 {
		t.Fatalf("an old speed is not a speed: %v", r)
	}
}
