// Package wire is the private, local-only datagram protocol.
package wire

type Stats struct{ Loss, Drops, Evicted, Malformed, Fragments, Truncated, Midstream, MissingDirection, Coalesced, ParseFailures, Reused int64 }
type Flow struct {
	// Explicit local provenance. A truncated, reused or legacy flow
	// cannot supply timing just because Incomplete is true.
	OpenAtExpiry                                         bool `json:",omitempty"`
	Peer, Listener                                       string
	Start, End, HelloAt, ReplyAt                         int64 // UTC ms
	Packets, Bytes                                       [2]int
	SynAck, Established, Reset, Fin, Incomplete, Offload bool
	Repeated                                             int
	Hello                                                string
}
type Message struct {
	Flow   *Flow
	Health *Stats
	Boot   int64
}
