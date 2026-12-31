package reachobserver

import "time"

// The CLI and the embedded observer use the same event-time boundary.
// Hold the minute for 35 seconds so that the helper can retire a 30s flow.
type windows struct {
	next     int64
	coverage coverageClock
	w        *worker
}

func (s *windows) reset(t time.Time) {
	s.next = t.Unix() / 60
	s.coverage.restart(s.next)
	s.w.prior, s.w.sparse = nil, nil
	s.w.quiet, s.w.lastQuiet, s.w.active = 0, 0, 0
	s.w.packetIncident, s.w.readerIncident, s.w.settled = false, false, false
	s.w.steady = 0
}

func (s *windows) tick(t time.Time, b *buffer, h Health) *Report {
	minute := t.Unix() / 60
	if minute < s.next || minute > s.next+3 {
		s.reset(t)
		// A clock jump is a discontinuity. Never match old tuples to the
		// new epoch, including when the wall clock moved backwards.
		b.fs, b.es, b.ids, b.seen = nil, nil, nil, nil
		b.h.Restarts++
		b.lastP, b.lastX, b.lastVerified = 0, 0, 0
		return nil
	}
	s.coverage.observe(minute, h)
	if t.Unix() < s.next*60+95 {
		return nil
	}
	r, _ := summarize(s.next, b.fs, b.es, h)
	s.w.process(&r, s.coverage.missing(s.next))
	s.next++
	b.trim(s.next*60000 - 4000)
	return &r
}

func (v *View) push(r Report) {
	v.Recent = append(v.Recent, r)
	if len(v.Recent) > 15 {
		v.Recent = v.Recent[len(v.Recent)-15:]
	}
}
