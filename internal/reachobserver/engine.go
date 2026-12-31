package reachobserver

import (
	"fmt"
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"net/netip"
	"sort"
	"strings"
	"time"
)

type Flow = wire.Flow
type Event struct {
	Reason                  uint8
	subMS                   int
	Kind, Peer, Listener    string
	At, Ingest, Uncertainty int64
	ID                      uint64
	Self, Translated        bool
}

func xray(line string, now int64) (Event, bool) {
	const marker = "REALITY: processed invalid connection from "
	if len(line) > 8192 {
		return Event{}, false
	}
	header, tail, ok := strings.Cut(line, marker)
	if !ok {
		return Event{}, false
	}
	peer, reason, ok := strings.Cut(tail, ": ")
	ap, err := netip.ParseAddrPort(peer)
	if !ok || err != nil || ap.Port() == 0 {
		return Event{}, false
	}
	e := Event{Kind: "rejection", Peer: ap.String(), At: now, Ingest: now, Uncertainty: 1000}
	switch {
	case strings.HasPrefix(reason, "authentication failed"):
		e.Reason = 1
	case strings.HasPrefix(reason, "server name mismatch"):
		e.Reason = 2
	}
	if len(header) >= 19 {
		n := 19
		if len(header) > 19 && header[19] == '.' {
			n = 20
			for n < len(header) && n < 29 && header[n] >= '0' && header[n] <= '9' {
				n++
			}
		}
		if t, err := time.Parse("2006/01/02 15:04:05", header[:n]); err == nil {
			e.At = t.UnixMilli()
			e.subMS = t.Nanosecond() % 1000000
			if n >= 23 {
				e.Uncertainty = 2
			} else if n >= 21 {
				e.Uncertainty = 100
			}
		}
	}
	return e, true
}
func match(fs []Flow, e Event) (int, string) {
	if e.Peer == "" || e.Translated || e.Self || e.Uncertainty < 0 || e.Uncertainty > 2000 {
		return -1, "unmatched"
	}
	if len(fs) > 128 {
		return -1, "ambiguous"
	}
	idx := -1
	for i, f := range fs {
		if f.Peer != e.Peer || e.Listener != "" && f.Listener != e.Listener || e.At+e.Uncertainty < f.Start || e.At-e.Uncertainty > f.End {
			continue
		}
		if idx >= 0 {
			return -1, "ambiguous"
		}
		idx = i
	}
	if idx < 0 {
		return -1, "unmatched"
	}
	if e.Listener == "" || fs[idx].Incomplete {
		return idx, "partial"
	}
	return idx, "full"
}

type Health struct {
	Exporter, FileReader, RecentDelivery                          bool
	Core                                                          string
	Unconfirmed                                                   bool
	Packet, Xray                                                  bool
	ReaderStale                                                   bool
	ReaderFaults                                                  int64
	Stale, Snapshot, Maintenance                                  bool
	Capture                                                       wire.Stats
	QueueDrops, Invalid, Restarts, Late, Duplicate, UpstreamDrops int64
}

func (h Health) state() string {
	switch {
	case h.Stale:
		return "stale"
	case h.Unconfirmed && h.Xray && h.Packet:
		return "packets_only"
	case h.Unconfirmed && h.Xray:
		return "reader_only"
	case h.Packet && h.Xray:
		return "both"
	case h.Packet:
		return "packets_only"
	case h.Xray:
		return "xray_only"
	case h.Snapshot:
		return "snapshots_only"
	}
	return "none"
}

type Trace struct {
	Ref                                                             int
	Match, Fact, Outcome                                            string
	StartMS, EndMS, HelloMS, ReplyMS, EventMS, DelayMS, PrecisionMS *int64
	Packets, Bytes                                                  [2]int
	SynAck, Established, Reset, Orderly, Incomplete, Offload        bool
	Repeated                                                        int
}
type Report struct {
	Pattern                                                Pattern
	Service                                                Service
	Incomplete, ModelEligible                              bool
	MedianReplyMS, MedianLifetimeMS, MedianGapMS, GapMADMS *float64
	GapCount                                               int

	Version                                                                                               int
	Minute                                                                                                int64
	Visibility                                                                                            string
	Health                                                                                                Health
	Flows, Packets, Rejections, Acceptances, Fetches                                                      *int
	Full, Partial, Ambiguous, UnmatchedEvents, UnmatchedFlows, Early, Complete, Replies, Resets, Eligible int
	Timeline                                                                                              []Trace
	Rule, Impact, Unknown, Check                                                                          string
	Models                                                                                                *Scores `json:",omitempty"`
	Incident                                                                                              string
	Remote                                                                                                string
	RemoteVersion                                                                                         int `json:",omitempty"`
}
type sample struct {
	replies, lifetime, gaps []int64
	exact                   bool
}

func ptr[T any](v T) *T { return &v }
func median(v []int64) float64 {
	if len(v) == 0 {
		return 0
	}
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	return float64(v[len(v)/2]+v[(len(v)-1)/2]) / 2
}
func summarize(minute int64, fs []Flow, es []Event, h Health) (Report, sample) {
	base := minute * 60000
	// An omitted Core retains the v1 replay assertion. Explicitly unknown
	// or unrecognized states never certify an empty minute.
	quietVerified := h.Xray && !h.Unconfirmed && !h.FileReader && !h.Exporter &&
		(h.Core == "" || h.Core == "verified")
	switch h.Core {
	case "disabled", "stopped":
		h.Unconfirmed = true
	case "verified", "unknown":
	default:
		h.Core = "unknown"
	}
	r := Report{Version: 1, Minute: minute, Health: h, Visibility: h.state(), Impact: "unknown", Unknown: "No verified user impact or origin. Retries and unrelated background traffic can look alike.", Check: "Check the local service health and collection timestamps."}
	var s sample
	s.exact = true
	if h.Packet {
		r.Flows = ptr(0)
		r.Packets = ptr(0)
	}
	if quietVerified {
		r.Rejections = ptr(0)
	}
	byPeer := map[string][]Flow{}
	for _, f := range fs {
		byPeer[f.Peer] = append(byPeer[f.Peer], f)
	}
	matched := map[[2]string]map[int64]bool{}
	trace := func(f *Flow, e *Event, q string) {
		if len(r.Timeline) >= 12 {
			return
		}
		t := Trace{Ref: len(r.Timeline) + 1, Match: q, Outcome: "unknown", Fact: "no unique packet evidence"}
		if f != nil {
			t.StartMS = ptr(f.Start - base)
			t.EndMS = ptr(f.End - base)
			t.Packets = f.Packets
			t.Bytes = f.Bytes
			t.Reset = f.Reset
			t.Orderly = f.Fin
			t.Established = f.Established
			t.SynAck = f.SynAck
			t.Repeated = f.Repeated
			t.Offload = f.Offload
			t.Incomplete = f.Incomplete
			t.Fact = "TCP observed, hello " + f.Hello
			if f.HelloAt != 0 {
				t.HelloMS = ptr(f.HelloAt - base)
			}
			if f.ReplyAt != 0 {
				t.ReplyMS = ptr(f.ReplyAt - base)
			}
			if !f.Incomplete && (f.Reset || f.Fin) && (f.Hello == "absent" || f.Hello == "partial") {
				t.Fact = "closed before a complete visible hello"
			}
		}
		if e != nil {
			t.EventMS = ptr(e.At - base)
			t.DelayMS = ptr(e.Ingest - e.At)
			t.PrecisionMS = ptr(e.Uncertainty)
			t.Outcome = "Xray rejection recorded, cause unknown"
		}
		r.Timeline = append(r.Timeline, t)
	}
	var times []int64
	var rejected []Event
	for _, e := range es {
		if e.Self {
			continue
		}
		here := e.At >= base && e.At < base+60000
		if e.Kind != "rejection" {
			if here && e.Kind == "verified_accept" {
				if r.Acceptances == nil {
					r.Acceptances = ptr(0)
				}
				*r.Acceptances++
			}
			if here && e.Kind == "fetch" {
				if r.Fetches == nil {
					r.Fetches = ptr(0)
				}
				*r.Fetches++
			}
			continue
		}
		candidates := byPeer[e.Peer]
		i, q := match(candidates, e)
		var f *Flow
		if i >= 0 {
			f = &candidates[i]
			k := [2]string{f.Peer, f.Listener}
			if matched[k] == nil {
				matched[k] = map[int64]bool{}
			}
			matched[k][f.Start] = true
		}
		if !here {
			continue
		}
		if r.Rejections == nil {
			r.Rejections = ptr(0)
		}
		*r.Rejections++
		if e.Uncertainty < 0 || e.Uncertainty > 2 {
			s.exact = false
		}
		times = append(times, e.At)
		rejected = append(rejected, e)
		switch q {
		case "full":
			r.Full++
		case "partial":
			r.Partial++
		case "ambiguous":
			r.Ambiguous++
		default:
			r.UnmatchedEvents++
		}
		trace(f, &e, q)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	for i := 1; i < len(times); i++ {
		s.gaps = append(s.gaps, times[i]-times[i-1])
	}
	for _, f := range fs {
		if f.Start < base || f.Start >= base+60000 {
			continue
		}
		if r.Flows == nil {
			r.Flows = ptr(0)
			r.Packets = ptr(0)
		}
		*r.Flows++
		*r.Packets += f.Packets[0] + f.Packets[1]
		if !matched[[2]string{f.Peer, f.Listener}][f.Start] {
			r.UnmatchedFlows++
			trace(&f, nil, "unmatched")
		}
		if f.Packets[0] <= 0 || f.Packets[1] <= 0 {
			r.Service.MissingDirections++
			// Legacy replay may omit both counters. Keep its descriptive
			// counts, but never use such flows to certify packet coverage.
			if f.Packets != [2]int{} {
				continue
			}
		}
		// A timed reply can outlive the observation horizon. Use it for
		// response timing only, never for a close, lifetime or joint learning.
		open := f.OpenAtExpiry && f.Incomplete && !f.Fin && !f.Reset && f.SynAck && f.Established &&
			f.Hello == "complete" && f.Packets[0] > 0 && f.Packets[1] > 0 && f.HelloAt > 0 &&
			f.Start <= f.HelloAt && f.HelloAt <= f.ReplyAt && f.ReplyAt <= f.End
		if open {
			r.Service.OpenReplies++
		} else {
			if f.OpenAtExpiry || f.Incomplete || !(f.Reset || f.Fin) || f.Hello == "unknown" {
				continue
			}
			r.Eligible++
			s.lifetime = append(s.lifetime, f.End-f.Start)
			if f.Reset {
				r.Resets++
			}
			if f.Hello != "complete" {
				r.Early++
				continue
			}
			r.Complete++
		}
		if f.HelloAt < f.Start || f.HelloAt > f.End || f.HelloAt == 0 || f.ReplyAt != 0 && (f.ReplyAt < f.HelloAt || f.ReplyAt > f.End) {
			r.Service.InvalidTiming++
			continue
		}
		if f.ReplyAt >= f.HelloAt && f.HelloAt > 0 && f.ReplyAt-f.HelloAt <= 2000 {
			if open {
				r.Service.OpenPrompt++
			} else {
				r.Replies++
			}
			s.replies = append(s.replies, f.ReplyAt-f.HelloAt)
		} else if f.ReplyAt > 0 {
			r.Service.LateReplies++
		} else if f.Reset {
			r.Service.NoReplyReset++
		}
	}
	switch {
	case r.Rejections != nil && *r.Rejections >= 5:
		r.Rule = "repeated rejections"
		r.Check = "Review recent listener configuration changes locally."
	case r.Full+r.Partial > 0:
		r.Rule = "rejection linked to TCP evidence"
	default:
		r.Rule = "insufficient evidence of impact"
	}
	if r.Acceptances != nil {
		r.Unknown += " Other accepted sessions do not explain these failures."
	}
	if h.Unconfirmed {
		r.Unknown += " Recent rejection delivery unconfirmed."
	}
	if h.state() != "both" {
		r.Unknown += " Missing or stale input. Verify the readers first."
	}
	if len(s.replies) > 0 {
		r.MedianReplyMS = ptr(median(s.replies))
	}
	if len(s.lifetime) > 0 {
		r.MedianLifetimeMS = ptr(median(s.lifetime))
	}
	if s.exact && len(s.gaps) > 0 && sameReason(rejected) && oneApparentAddress(rejected) {
		r.GapCount = len(s.gaps)
		r.MedianGapMS = ptr(median(s.gaps))
		deviations := make([]int64, len(s.gaps))
		for j, g := range s.gaps {
			d := 2*g - int64(2**r.MedianGapMS)
			if d < 0 {
				d = -d
			}
			deviations[j] = d
		}
		r.GapMADMS = ptr(median(deviations) / 2)
	}
	r.Pattern = patterns(rejected)
	if (h.Exporter || h.FileReader || h.Xray && !quietVerified) && len(rejected) == 0 {
		r.Health.Unconfirmed = true
		r.Visibility = r.Health.state()
		r.Unknown += " No independent evidence of quiet service."
	}
	r.assess()
	return r, s
}
func (r Report) text() string {
	format := func(v *int) string {
		if v == nil {
			return "unknown"
		}
		return fmt.Sprint(*v)
	}
	return fmt.Sprintf("%s UTC | %s | %s | impact %s. %s %s", time.Unix(r.Minute*60, 0).UTC().Format("2006-01-02 15:04"), r.Visibility, fmt.Sprintf("%s (%s starts, %s rejections, %d links, %d ambiguous)", r.Rule, format(r.Flows), format(r.Rejections), r.Full+r.Partial, r.Ambiguous), r.Impact, r.Unknown, r.Check) + fmt.Sprintf(" Packet coverage complete %t, reply timing covered %t (%d open), joint model eligible %t. Eligible closes %d, prompt replies %d/%d, resets without reply %d. Pattern %s, timing %s.", r.Service.PacketCovered, r.Service.TimingCovered, r.Service.OpenReplies, r.ModelEligible, r.Eligible, r.promptReplies(), r.timedHellos(), r.Service.NoReplyReset, r.Pattern.Concentration, r.Pattern.Timing) + r.sparseText()
}
func sameReason(events []Event) bool {
	for _, e := range events {
		if e.Reason != events[0].Reason {
			return false
		}
	}
	return true
}
