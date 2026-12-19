package service

import "testing"

func TestLinkQualitySummary(t *testing.T) {
	q := summarize(LinkQuality{Up: true}, []int{880, 900, -1, 870, 890})
	if q.Loss != 20 || q.Last != 89 || q.Min != 87 || q.Max != 90 || q.Grade != "poor" {
		t.Fatalf("unexpected summary %+v", q)
	}
	good := make([]int, 60)
	for i := range good {
		good[i] = 880
	}
	if g := summarize(LinkQuality{Up: true}, good); g.Grade != "good" || g.Loss != 0 || g.Jitter != 0 {
		t.Fatalf("steady link not good: %+v", g)
	}
	if d := summarize(LinkQuality{Up: true}, []int{880, -1, -1, -1, -1, -1}); d.Grade != "down" {
		t.Fatalf("five lost in a row must be down: %+v", d)
	}
	if d := summarize(LinkQuality{Up: false}, good); d.Grade != "down" {
		t.Fatal("an interface that is not up is down")
	}
}
