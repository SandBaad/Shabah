package reachobserver

import (
	"fmt"
	"net/netip"
	"sort"
)

const oneSource = "concentrated apparent address (possibly shared)"

type Pattern struct {
	Authentication, NameMismatch, Unknown int
	Concentration, Timing                 string
}

// A single network address can still hide many devices. Never pool retry
// intervals across distinct, translated or unidentified apparent sources.
func oneApparentAddress(events []Event) bool {
	var first netip.Addr
	for _, e := range events {
		ap, err := netip.ParseAddrPort(e.Peer)
		if e.Translated || err != nil || ap.Port() == 0 || ap.Addr().IsUnspecified() {
			return false
		}
		a := ap.Addr().Unmap()
		if first.IsValid() && a != first {
			return false
		}
		first = a
	}
	return first.IsValid()
}

func patterns(events []Event) Pattern {
	p := Pattern{Concentration: "insufficient", Timing: "insufficient"}
	// Group only within the bucket, without source ports. Never expose keys.
	counts := map[netip.Addr]int{}
	var peak, known int
	for _, e := range events {
		switch e.Reason {
		case 1:
			p.Authentication++
		case 2:
			p.NameMismatch++
		default:
			p.Unknown++
		}
		if ep, err := netip.ParseAddrPort(e.Peer); err == nil && !e.Translated {
			a := ep.Addr().Unmap()
			counts[a]++
			known++
			peak = max(peak, counts[a])
		}
	}
	if known >= 5 && known == len(events) {
		p.Concentration = "mixed"
		if peak*5 >= 4*known {
			p.Concentration = oneSource
		} else if peak*4 <= known {
			p.Concentration = "dispersed apparent addresses"
		}
	}
	if len(events) < 5 {
		return p
	}
	if p.Authentication > 0 && p.Authentication < len(events) || p.NameMismatch > 0 && p.NameMismatch < len(events) {
		p.Timing = "mixed reasons"
		return p
	}
	if !oneApparentAddress(events) {
		p.Timing = "mixed or uncertain apparent addresses"
		return p
	}
	sort.Slice(events, func(i, j int) bool { return events[i].At < events[j].At })
	var gaps []int64
	for i, e := range events {
		if e.Uncertainty > 2 || e.Uncertainty < 0 {
			p.Timing = "uncertain receipt or coarse clock"
			return p
		}
		if i > 0 {
			gaps = append(gaps, e.At-events[i-1].At)
		}
	}
	m := median(gaps)
	if m < 20 {
		p.Timing = "below resolution"
		return p
	}
	p.Timing = "regular observed gaps"
	for _, g := range gaps {
		if float64(g) < m*.8 || float64(g) > m*1.2 {
			p.Timing = "variable observed gaps"
			break
		}
	}
	return p
}

type Service struct {
	OpenReplies, OpenPrompt                        int
	TimingCovered                                  bool
	MissingDirections, InvalidTiming, NoReplyReset int
	Limited, PacketCovered, Disruption             bool
	SparseMinutes, SparseHellos, SparseResets      int
	LateReplies, SparseLate                        int
	ReplyFraction, PriorFraction, Change           *float64
	PriorMinutes, PriorHellos                      int
}

func (r *Report) timedHellos() int {
	return r.Complete - r.Service.InvalidTiming + r.Service.OpenReplies
}

func (r *Report) promptReplies() int {
	return r.Replies + r.Service.OpenPrompt
}

func (r *Report) promptMajority() bool {
	return r.Service.TimingCovered && 2*r.promptReplies() > r.Eligible+r.Service.OpenReplies
}

func (r *Report) assess() {
	s := &r.Service
	s.Limited = r.Flows != nil && *r.Flows > r.Eligible || s.InvalidTiming > 0 || s.MissingDirections > 0
	n := r.timedHellos()
	if n > 0 {
		s.ReplyFraction = ptr(float64(r.promptReplies()) / float64(n))
	}
	if s.Limited {
		r.Unknown += " Limited packet coverage. Excluded flows are unresolved."
	}
}

// These counts are local, consecutive and bounded. No address or event
// history participates in the sparse decision.
type sparseMinute struct {
	minute               int64
	hellos, resets, late int
}

func (r Report) sparseText() string {
	s := r.Service
	if s.SparseMinutes == 0 {
		return ""
	}
	if s.SparseLate > 0 {
		return fmt.Sprintf(" Across %d consecutive low-volume minutes, %d of %d timed hellos received late replies.", s.SparseMinutes, s.SparseLate, s.SparseHellos)
	}
	return fmt.Sprintf(" Across %d consecutive low-volume minutes, %d of %d timed hellos reset without reply.", s.SparseMinutes, s.SparseResets, s.SparseHellos)
}

func (w *worker) trackSparse(r *Report) {
	s := &r.Service
	n := r.timedHellos()
	// Require actual late replies and an established local comparison.
	// Never infer latency from silence or mix resets into a late-reply run.
	slow := s.Change != nil && *s.Change <= -.5 && 2*s.LateReplies > n
	resets := s.NoReplyReset*2 > n
	if !s.TimingCovered || r.Health.Maintenance || n < 1 || n >= 5 || (!slow && !resets) {
		w.sparse = nil
		return
	}
	if l := len(w.sparse); l > 0 {
		prev := w.sparse[l-1]
		if prev.minute >= r.Minute {
			w.sparse = nil
			return
		}
		if prev.minute+1 != r.Minute || (prev.late > 0) != slow {
			w.sparse = nil
		} else if l == 6 {
			w.sparse = w.sparse[1:]
		}
	}
	x := sparseMinute{minute: r.Minute, hellos: n}
	if slow {
		x.late = s.LateReplies
	} else {
		x.resets = s.NoReplyReset
	}
	w.sparse = append(w.sparse, x)
	s.SparseMinutes = len(w.sparse)
	for _, x := range w.sparse {
		s.SparseHellos += x.hellos
		s.SparseResets += x.resets
		s.SparseLate += x.late
	}
	if s.SparseMinutes < 3 {
		return
	}
	if s.SparseResets >= 6 && 5*s.SparseResets >= 4*s.SparseHellos {
		r.warn("sustained low-volume resets without reply")
	} else if s.SparseLate >= 6 && 5*s.SparseLate >= 4*s.SparseHellos {
		r.warn("sustained low-volume delay in replies")
	}
}

func (r *Report) warn(rule string) {
	r.Service.Disruption = true
	r.Rule = rule
	r.Impact = "possible connectivity disruption"
	r.Check = "Compare independent service availability and listener errors during the observed interval."
}

type observation struct {
	minute         int64
	total, replied int
}

func (w *worker) compareService(r *Report, packetGap bool) {
	s := &r.Service
	var replies int
	retained := w.prior[:0]
	for _, o := range w.prior {
		if o.minute < r.Minute-60 {
			continue
		}
		retained = append(retained, o)
		if o.minute >= r.Minute {
			continue
		}
		s.PriorMinutes++
		s.PriorHellos += o.total
		replies += o.replied
	}
	w.prior = retained
	if packetGap || s.MissingDirections > 0 || r.Health.Maintenance {
		w.sparse = nil
		return
	}
	if r.Eligible >= 5 && 2*r.Early >= r.Eligible+s.OpenReplies {
		r.warn("many early closes")
	}
	if r.timedHellos() >= 5 && s.NoReplyReset*2 > r.timedHellos() {
		r.warn("majority of observed hellos reset without reply")
	}
	if s.PriorMinutes >= 3 && s.PriorHellos >= 20 && s.ReplyFraction != nil {
		s.PriorFraction = ptr(float64(replies) / float64(s.PriorHellos))
		s.Change = ptr(*s.ReplyFraction - *s.PriorFraction)
		if !s.Disruption && r.timedHellos() >= 5 && *s.Change <= -.5 {
			r.warn("large decline in prompt reply fraction")
		}
	}
	w.trackSparse(r)
	// Do not rebuild the reference from a few surviving hellos when
	// most attempts still close early. This decision is reader-independent.
	if 2*r.Early >= r.Eligible+s.OpenReplies {
		return
	}
	// Only comparable packet evidence contributes. Unrelated reader alerts
	// still freeze joint learning, but cannot select the packet population.
	if !s.TimingCovered || s.Disruption || s.SparseMinutes > 0 || r.timedHellos() <= 0 {
		return
	}
	if len(w.prior) == 0 || w.prior[len(w.prior)-1].minute < r.Minute {
		w.prior = append(w.prior, observation{r.Minute, r.timedHellos(), r.promptReplies()})
	}
}
