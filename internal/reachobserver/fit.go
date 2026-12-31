package reachobserver

import (
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

// The historical model of tools/reach/train.py --if-only, fitted here from the
// counts this server kept itself, so that no Python and no copying is needed.
// Same data, same limits: two weeks at most, at least two days and 2880 ordinary
// minutes, 64 trees of 256 minutes, and the last day is held back to find how
// unusual the most unusual of 100 ordinary minutes is.
const (
	fitRows  = 2880
	fitTrees = 64
	fitSize  = 256
	fitDepth = 8
	fitAgain = 1440 // minutes between two fits
)

func readHistory(dir string) []Candidate {
	files, _ := filepath.Glob(filepath.Join(dir, "counts-*.json"))
	var out []Candidate
	for _, f := range files {
		st, e := os.Lstat(f)
		if e != nil || !st.Mode().IsRegular() || st.Size() > 128<<10 {
			continue
		}
		var rows []Candidate
		if b, e := os.ReadFile(f); e == nil && json.Unmarshal(b, &rows) == nil {
			out = append(out, rows...)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Minute < out[j].Minute })
	return out
}

func adjustment(n int) float64 {
	switch {
	case n <= 1:
		return 0
	case n == 2:
		return 1
	}
	return 2*(math.Log(float64(n-1))+0.5772156649015329) - 2*float64(n-1)/float64(n)
}

func isolationForest(rng *rand.Rand, x [][]float64) [][]Node {
	var trees [][]Node
	for range fitTrees {
		// without putting back, as scikit-learn does
		pick := rng.Perm(len(x))[:min(fitSize, len(x))]
		var tree []Node
		var grow func(l []int, depth int) int
		grow = func(l []int, depth int) int {
			k := len(tree)
			tree = append(tree, Node{F: -1, L: -1, R: -1, V: adjustment(len(l))})
			if depth == fitDepth || len(l) < 2 {
				return k
			}
			for _, f := range rng.Perm(len(x[0])) {
				lo, hi := math.Inf(1), math.Inf(-1)
				for _, i := range l {
					lo, hi = min(lo, x[i][f]), max(hi, x[i][f])
				}
				if hi <= lo {
					continue
				}
				t := lo + rng.Float64()*(hi-lo)
				var a, b []int
				for _, i := range l {
					// the same comparison that infer makes
					if float64(float32(x[i][f])) <= t {
						a = append(a, i)
					} else {
						b = append(b, i)
					}
				}
				if len(a) == 0 || len(b) == 0 {
					continue
				}
				left := grow(a, depth+1)
				right := grow(b, depth+1)
				tree[k] = Node{F: f, T: t, L: left, R: right}
				break
			}
			return k
		}
		grow(pick, 0)
		trees = append(trees, tree)
	}
	return trees
}

func (m *Model) clone() *Model {
	b, e := json.Marshal(m)
	var out Model
	if e != nil || json.Unmarshal(b, &out) != nil {
		return nil
	}
	return &out
}

// fitHistory returns the live model with a new historical part, or nil when
// there is too little to learn from or the last fit is fresh.
func fitHistory(dir string, live *Model) *Model {
	rows := readHistory(dir)
	if len(rows) == 0 {
		return nil
	}
	last := rows[len(rows)-1].Minute
	if live.Fitted > 0 && last-live.Fitted < fitAgain {
		return nil
	}
	split := last - 1440
	var fit, held [][]float64
	days, starts := map[int64]bool{}, map[int]bool{}
	out := live.clone()
	if out == nil {
		return nil
	}
	for _, r := range rows {
		if r.Minute <= last-20160 {
			continue
		}
		x := out.scale([]float64{float64(r.X[0]), float64(r.X[1])})
		if x == nil {
			continue
		}
		if r.Minute > split {
			held = append(held, x)
			continue
		}
		fit = append(fit, x)
		days[r.Minute/1440], starts[r.X[0]] = true, true
	}
	if len(fit) < fitRows || len(days) < 3 || len(starts) < 3 || len(held) < 50 {
		return nil
	}
	out.Clips = live.Clips
	out.I = isolationForest(rand.New(rand.NewSource(42)), fit)
	out.Norm = 10.244770920119917
	// the cut of the short-term model: warm a new one on what came before
	short := fresh()
	for _, x := range fit[max(0, len(fit)-500):] {
		short.infer(x, true)
	}
	short.I = out.I
	short.Norm = out.Norm
	var a, b []float64
	for _, x := range held {
		y := short.infer(x, true)
		a, b = append(a, y[0]), append(b, y[1])
	}
	slices.Sort(a)
	slices.Sort(b)
	at := int(math.Ceil(.99*float64(len(a)))) - 1
	out.CutH, out.CutIF = a[at], b[at]
	out.Fitted = last
	if !out.valid(false) {
		return nil
	}
	return out
}
