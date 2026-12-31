package reachobserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"reflect"
	"time"
)

type Node struct {
	F, L, R       int
	T, V, Current float64
}
type Model struct {
	Version, Seed, Depth, Window, Count       int
	Lab, Warm                                 bool
	Schema                                    string
	Caps                                      []float64
	First, Last, Fitted, Clips, Held, Updated int64
	H, I, B                                   [][]Node
	Norm, CutIF, CutH                         float64
}
type Scores struct {
	HST, Isolation, ImpactMargin            *float64
	HSTUnusual, IsolationUnusual            bool // beyond 99 in 100 ordinary minutes
	Short, Historical, Supervised, Learning string
	AgeMinutes, SnapshotMinutes, Clips      int64
}

var fieldCaps = []float64{10000, 5000}
var labCaps = []float64{10000, 5000, 10000, 1, 1, 2000, 1, 30000, 60000, 60000, 1, 5000}

func fresh() *Model {
	m := &Model{Version: 1, Seed: 42, Window: 250, Depth: 8, Schema: "counts-v1", Caps: fieldCaps, Last: -1}
	rng := rand.New(rand.NewSource(42))
	for range 10 {
		var tree []Node
		var grow func([2]float64, [2]float64, int) int
		grow = func(lo, hi [2]float64, depth int) int {
			k := len(tree)
			tree = append(tree, Node{F: -1, L: -1, R: -1})
			if depth > 0 {
				f := 0
				w := hi[0] - lo[0]
				if rng.Float64()*(w+hi[1]-lo[1]) >= w {
					f = 1
				}
				t := lo[f] + (.15+.7*rng.Float64())*(hi[f]-lo[f])
				left, right := hi, lo
				left[f] = t
				right[f] = t
				l := grow(lo, left, depth-1)
				r := grow(right, hi, depth-1)
				tree[k] = Node{F: f, T: t, L: l, R: r}
			}
			return k
		}
		grow([2]float64{}, [2]float64{1, 1}, 8)
		m.H = append(m.H, tree)
	}
	return m
}
func (m *Model) valid(lab bool) bool {
	if m.Version != 1 || m.Lab != lab || m.Seed != 42 || m.Window != 250 || m.Count < 0 || m.Count >= 250 || m.Depth != 8 || len(m.H) != 10 {
		return false
	}
	if lab {
		if m.Schema != "lab12-v1" || !reflect.DeepEqual(m.Caps, labCaps) {
			return false
		}
	} else if m.Schema != "counts-v1" || !reflect.DeepEqual(m.Caps, fieldCaps) {
		return false
	}
	if len(m.I) != 0 && (len(m.I) != 64 || math.Abs(m.Norm-10.244770920119917) > 1e-8 || m.CutIF < 0 || m.CutIF > 1) || len(m.B) != 0 && len(m.B) != 64 {
		return false
	}
	for kind, ts := range [][][]Node{m.H, m.I, m.B} {
		for _, tree := range ts {
			if len(tree) < 1 || len(tree) > 511 || kind == 0 && len(tree) != 511 || kind == 2 && len(tree) > 29 {
				return false
			}
			seen := make([]bool, len(tree))
			var walk func(int, int) bool
			walk = func(k, d int) bool {
				if k < 0 || k >= len(tree) || seen[k] || d > 16 || kind < 2 && d > 8 {
					return false
				}
				seen[k] = true
				p := tree[k]
				if math.Abs(p.V) > 1e5 || math.Abs(p.T) > 1e6 || p.Current < 0 || p.Current > 250 {
					return false
				}
				if kind == 0 && (p.V < 0 || p.V > 250 || p.V != math.Trunc(p.V) || p.Current != math.Trunc(p.Current)) {
					return false
				}
				if p.F == -1 {
					return p.L == -1 && p.R == -1 && (kind != 0 || d == 8)
				}
				if p.F < 0 || p.F >= len(m.Caps) || !walk(p.L, d+1) || !walk(p.R, d+1) {
					return false
				}
				if kind == 0 {
					a, b := tree[p.L], tree[p.R]
					return p.V == a.V+b.V && p.Current == a.Current+b.Current && p.T >= 0 && p.T <= 1
				}
				return true
			}
			if !walk(0, 0) {
				return false
			}
			for _, s := range seen {
				if !s {
					return false
				}
			}
			if kind == 0 && (tree[0].Current != float64(m.Count) || m.Warm && tree[0].V != 250 || !m.Warm && tree[0].V != 0) {
				return false
			}
		}
	}
	return true
}

var incompatible = errors.New("incompatible model")

func readModel(path string, lab, checkpoint bool) (*Model, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, incompatible
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return nil, incompatible
	}
	raw, e := io.ReadAll(io.LimitReader(f, 8<<20))
	if e != nil {
		return nil, e
	}
	if checkpoint {
		var c struct {
			Digest string
			State  json.RawMessage
		}
		if json.Unmarshal(raw, &c) != nil || c.Digest != fmt.Sprintf("%x", sha256.Sum256(c.State)) {
			return nil, incompatible
		}
		raw = c.State
	}
	var m Model
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&m) != nil || dec.Decode(new(any)) != io.EOF || !m.valid(lab) {
		return nil, incompatible
	}
	return &m, nil
}
func (m *Model) checkpoint(path string) error {
	data, e := json.Marshal(m)
	if e != nil {
		return e
	}
	return save(path, struct {
		Digest string
		State  json.RawMessage
	}{fmt.Sprintf("%x", sha256.Sum256(data)), data})
}
func (m *Model) scale(raw []float64) []float64 {
	if len(raw) != len(m.Caps) {
		return nil
	}
	x := make([]float64, len(raw))
	for i, v := range raw {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		if v > m.Caps[i] {
			m.Clips++
			v = m.Caps[i]
		}
		if m.Caps[i] > 1 {
			v = math.Log1p(v) / math.Log1p(m.Caps[i])
		}
		x[i] = v
	}
	return x
}
func (m *Model) infer(x []float64, learn bool) [3]float64 {
	var mass, path, margin float64
	for _, tree := range m.H {
		scoring := true
		for k, d := 0, 0; ; d++ {
			p := &tree[k]
			if scoring {
				mass += math.Ldexp(p.V, d)
				scoring = p.V >= 25
			}
			if learn {
				p.Current++
			}
			if p.F < 0 {
				break
			}
			if x[p.F] < p.T {
				k = p.L
			} else {
				k = p.R
			}
		}
	}
	if learn {
		m.Count++
		m.Updated++
		if m.Count == 250 {
			m.Count = 0
			m.Warm = true
			for _, tree := range m.H {
				for j := range tree {
					p := &tree[j]
					p.V, p.Current = p.Current, 0
				}
			}
		}
	}
	for _, tree := range m.I {
		for k := 0; ; {
			p := tree[k]
			if p.F < 0 {
				path += p.V
				break
			}
			path++
			if float64(float32(x[p.F])) <= p.T {
				k = p.L
			} else {
				k = p.R
			}
		}
	}
	for _, tree := range m.B {
		for k := 0; ; {
			p := tree[k]
			if p.F < 0 {
				margin += p.V
				break
			}
			if x[p.F] <= p.T {
				k = p.L
			} else {
				k = p.R
			}
		}
	}
	var iso float64
	if len(m.I) > 0 {
		iso = math.Exp2(-path / (float64(len(m.I)) * m.Norm))
	}
	return [3]float64{1 - mass/(10*250*511), iso, margin}
}
func (m *Model) step(minute int64, raw []float64, hold bool) *Scores {
	s := &Scores{Short: "warm-up", Historical: "INSUFFICIENT_HISTORY", Supervised: "INSUFFICIENT_LABELS", Learning: "abstain"}
	if minute <= m.Last || minute <= m.Fitted && m.Fitted > 0 {
		s.Short = "duplicate or pre-fit"
		return s
	}
	x := m.scale(raw)
	if x == nil {
		s.Short = "missing or invalid"
		return s
	}
	if m.Last < 0 {
		m.First = minute
	}
	warm := m.Warm
	y := m.infer(x, !hold)
	m.Last = minute
	s.AgeMinutes = minute - m.First
	s.Clips = m.Clips
	s.Learning = "updated"
	if hold {
		m.Held++
		s.Learning = "frozen"
		if m.Held >= 60 {
			s.Learning = "frozen, review drift"
		}
	} else {
		m.Held = 0
	}
	if warm {
		s.HST = &y[0]
		s.HSTUnusual = m.CutH > 0 && y[0] > m.CutH
		s.Short = "quiet"
		if s.AgeMinutes >= 1440 {
			s.Short = "shadow"
		}
		if s.AgeMinutes >= 10080 {
			s.Short = "review required"
		}
	}
	if m.Fitted > 0 {
		s.SnapshotMinutes = minute - m.Fitted
	}
	if len(m.I) > 0 {
		s.Isolation = &y[1]
		s.IsolationUnusual = m.CutIF > 0 && y[1] > m.CutIF
		s.Historical = "shadow"
	}
	if len(m.B) > 0 {
		s.ImpactMargin = &y[2]
		s.Supervised = "shadow, uncalibrated margin"
	}
	return s
}

// holdMinutes is how long strangers alone hold learning up.
const holdMinutes = 10

type worker struct {
	prior                          []observation
	sparse                         []sparseMinute
	readerIncident, packetIncident bool
	settled                        bool
	steady                         int
	lastQuiet                      int64
	m                              *Model
	path                           string
	active                         int64
	quiet                          int
	failed                         bool
}

func openWorker(path, importPath string) *worker {
	w := &worker{path: path, m: fresh()}
	if path != "" {
		m, e := readModel(path, false, true)
		if e == nil {
			w.m = m
		} else if !os.IsNotExist(e) {
			w.failed = true
		}
	}
	if importPath != "" {
		m, e := readModel(importPath, false, false)
		if e == nil && m.Fitted == w.m.Fitted && w.m.Fitted > 0 {
			return w
		}
		if e != nil || m.Fitted <= w.m.Fitted || m.Fitted >= time.Now().Unix()/60 {
			w.failed = true
		} else {
			if w.m.Last >= 0 {
				w.m.I = m.I
				w.m.Norm = m.Norm
				w.m.CutIF, w.m.CutH = m.CutIF, m.CutH
				if len(m.B) > 0 {
					w.m.B = m.B
				}
				w.m.Fitted = m.Fitted
			} else {
				w.m = m
			}
			w.failed = false
		}
	}
	return w
}

// Replay uses individual interval counters. Live processing supplies
// separately latched deltas from coverageClock instead.
func (w *worker) apply(r *Report, broken bool) {
	packetGap := packetImpaired(r.Health, Health{})
	// Treat a legacy unattributed gap with both feeds present conservatively.
	if broken && !impaired(r.Health, Health{}) && r.Visibility == "both" && !r.Health.Unconfirmed {
		packetGap = true
	}
	w.process(r, gaps{joint: broken, packet: packetGap})
}

func (w *worker) process(r *Report, g gaps) {
	h := r.Health
	// Version-zero reports constructed directly by legacy callers supply
	// visibility instead of sensor flags.
	available := h.packetAvailable() || r.Version == 0 && r.Visibility == "both" && !h.Stale
	g.packet = g.packet || !available
	r.Service.PacketCovered = !g.packet && !r.Service.Limited && r.Flows != nil
	// Only explicitly timed open flows can fill a lifetime gap for
	// timing. Packet, close and model eligibility stay conservative.
	s := &r.Service
	s.TimingCovered = s.PacketCovered || (!g.packet && r.Flows != nil && s.OpenReplies > 0 && *r.Flows == r.Eligible+s.OpenReplies && s.MissingDirections == 0 && s.InvalidTiming == 0)
	// The models see two counts only. A client that stays connected for hours,
	// or a flow whose end is unclear, is counted all the same.
	r.Incomplete = g.joint || g.packet || h.Unconfirmed || r.Visibility != "both" || r.Rejections == nil || r.Flows == nil
	w.compareService(r, g.packet)
	if r.Incomplete {
		r.Unknown += " Joint inputs incomplete. Check individual sensor coverage."
		if g.packet && r.Flows != nil && *r.Flows == 0 {
			r.Flows = nil
			r.Packets = nil
		}
		if r.Rejections != nil && *r.Rejections == 0 {
			r.Rejections = nil
		}
	}
	rejectionAlert := r.Rejections != nil && *r.Rejections >= 5
	suspect := r.Service.Disruption || r.Rule == "many early closes" || rejectionAlert
	if suspect {
		if w.active == 0 {
			w.active = r.Minute + 1
		}
		w.readerIncident = w.readerIncident || rejectionAlert
		w.packetIncident = w.packetIncident || r.Service.Disruption
		w.quiet = 0
		r.Incident = fmt.Sprintf("episode %d active", w.active)
	} else if w.active != 0 {
		// Silence, missing coverage and failed attempts are not recovery.
		clear := !r.Incomplete
		promptMajority := r.promptMajority()
		if w.packetIncident {
			clear = promptMajority
		}
		if w.readerIncident {
			// With a nonzero rejection count, require independent positive
			// evidence. A prompt response is not proof of authentication.
			clear = clear && !r.Incomplete && r.Rejections != nil && (*r.Rejections == 0 || (promptMajority && 2*(*r.Rejections) < r.promptReplies()))
		}
		if clear && !h.Maintenance && r.Service.SparseMinutes == 0 {
			if w.lastQuiet+1 != r.Minute {
				w.quiet = 0
			}
			w.lastQuiet = r.Minute
			w.quiet++
		} else {
			w.quiet = 0
		}
		r.Incident = fmt.Sprintf("episode %d cooldown", w.active)
		if w.quiet >= 3 {
			r.Incident = fmt.Sprintf("episode %d indicators subsided", w.active)
			w.active = 0
			w.readerIncident, w.packetIncident = false, false
		}
	}
	if r.Incomplete {
		r.Models = &Scores{Learning: "incomplete inputs"}
		return
	}
	// Knocks that go on for ten minutes while everybody else is served are old
	// configs on some phones, or scanners. That is how this server's days look
	// then, and waiting for it to stop would mean never to learn.
	if w.active == 0 || r.Service.Disruption || w.packetIncident {
		w.settled, w.steady = false, 0
	} else if w.steady++; w.steady >= holdMinutes {
		w.settled = true
	}
	wHold := (suspect || w.active != 0) && !w.settled || h.Maintenance || r.Service.SparseMinutes > 0
	r.Models = w.m.step(r.Minute, []float64{float64(*r.Flows), float64(*r.Rejections)}, wHold)
	r.ModelEligible = r.Models.Learning != "abstain"
	if w.failed {
		r.Models.Learning += "; snapshot rejected"
	}
	if (!w.failed || w.m.Fitted > 0) && w.path != "" && w.m.checkpoint(w.path) != nil {
		r.Models.Learning += "; save failed"
	}
}
func labScore(dir string) {
	m, e := readModel(dir+"/model.json", true, false)
	require(e == nil)
	require(stream(os.Stdin, func(b []byte) error {
		var row struct {
			Minute int64
			X      []*float64
			Hold   bool
		}
		if json.Unmarshal(b, &row) != nil {
			return incompatible
		}
		var raw []float64
		for _, p := range row.X {
			if p == nil {
				raw = nil
				break
			}
			raw = append(raw, *p)
		}
		s := m.step(row.Minute, raw, row.Hold)
		return json.NewEncoder(os.Stdout).Encode(struct {
			Minute     int64
			LabOnly    bool
			Models     *Scores
			Hcut, Icut float64
		}{row.Minute, true, s, m.CutH, m.CutIF})
	}) == nil)
}
