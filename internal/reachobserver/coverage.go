package reachobserver

// Gaps are latched independently from the start of each UTC bucket until
// its finalization 35 seconds after the end. Any packet gap also breaks the
// joint observation. A missing log input does not imply a packet gap.
type gaps struct {
	packet, joint bool
}

type coverageClock struct {
	prior                   Health
	packetUntil, jointUntil int64
}

func (c *coverageClock) restart(minute int64) {
	*c = coverageClock{packetUntil: minute, jointUntil: minute}
}

func (c *coverageClock) observe(minute int64, h Health) {
	if !h.packetAvailable() || packetImpaired(h, c.prior) {
		c.packetUntil = minute
	}
	if h.Unconfirmed || h.state() != "both" || impaired(h, c.prior) {
		c.jointUntil = minute
	}
	c.prior = h
}

func (c *coverageClock) missing(minute int64) gaps {
	return gaps{packet: minute <= c.packetUntil, joint: minute <= c.jointUntil}
}

func (h Health) packetAvailable() bool {
	return h.Packet && (!h.Stale || h.ReaderStale && !h.Xray)
}

// ReaderFaults is the reader-only subset of the four legacy counters.
// Unclassified faults from older input remain conservatively packet faults.
func (h Health) packetFaults() int64 {
	return h.QueueDrops + h.Invalid + h.Restarts + h.Late - h.ReaderFaults
}

func packetImpaired(h, old Health) bool {
	// Packets outside a tracked SYN lifetime (including trailing ACKs)
	// and observed tuple reuse are descriptive counters, not loss counters.
	// So are bursts that the network card merged, and flows that spoke
	// something else than TLS, as many scanners do.
	a, b := h.Capture, old.Capture
	a.Midstream, a.Reused = b.Midstream, b.Reused
	a.Coalesced, a.ParseFailures = b.Coalesced, b.ParseFailures
	return a != b || h.packetFaults() != old.packetFaults()
}

func impaired(h, old Health) bool {
	return packetImpaired(h, old) || h.ReaderFaults != old.ReaderFaults ||
		h.QueueDrops != old.QueueDrops || h.Invalid != old.Invalid ||
		h.Restarts != old.Restarts || h.Late != old.Late || h.UpstreamDrops != old.UpstreamDrops
}
