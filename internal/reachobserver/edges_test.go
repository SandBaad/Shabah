package reachobserver

import "testing"

func TestSilentUnverifiedCore(t *testing.T) {
	for _, core := range []string{"unknown", "invalid"} {
		for _, recent := range []bool{false, true} {
			r, _ := summarize(1, nil, nil, Health{Xray: true, Packet: true, Core: core, RecentDelivery: recent})
			w := openWorker("", "")
			w.apply(&r, false)
			if r.Rejections != nil || !r.Health.Unconfirmed || w.m.Updated != 0 || r.Visibility != "packets_only" {
				t.Errorf("core %q recent %v reported %s and learned %d rows", core, recent, r.Visibility, w.m.Updated)
			}
		}
	}
}

func TestTimedReplyDenominator(t *testing.T) {
	for _, valid := range []int{1, 4, 5, 8} {
		w := openWorker("", "")
		for m := int64(1); m <= 4; m++ {
			var flows []Flow
			for i := range 8 {
				start := m*60000 + int64(i*100)
				f := Flow{Start: start, Hello: "complete", HelloAt: start + 10, ReplyAt: start + 20, End: start + 3000, Fin: true, Packets: [2]int{3, 3}}
				if m == 4 {
					f.ReplyAt = 0
					if i >= valid {
						f.HelloAt = 0
					}
				}
				flows = append(flows, f)
			}
			r, _ := summarize(m, flows, nil, Health{Packet: true, Xray: true, Core: "verified"})
			w.apply(&r, false)
			if m != 4 {
				continue
			}
			s, learned := r.Service, int64(4)
			if s.Disruption {
				learned = 3
			}
			if s.InvalidTiming != 8-valid || s.Change == nil || *s.Change != -1 || s.PriorHellos != 24 || s.Disruption != (valid >= 5) || w.m.Updated != learned {
				t.Errorf("%d valid observations, %d invalid, baseline %d, disruption %v, updates %d", valid, s.InvalidTiming, s.PriorHellos, s.Disruption, w.m.Updated)
			}
		}
	}
}
