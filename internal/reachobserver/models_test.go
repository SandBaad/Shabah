package reachobserver

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestContinuity(t *testing.T) {
	m := fresh()
	p := filepath.Join(t.TempDir(), "state")
	if !m.valid(false) {
		t.Fatal("initial")
	}
	for j := range 249 {
		if m.step(int64(j), []float64{2, 1}, false).HST != nil {
			t.Fatal("early verdict")
		}
	}
	if e := m.checkpoint(p); e != nil {
		t.Fatal(e)
	}
	n, e := readModel(p, false, true)
	if e != nil {
		t.Fatal(e)
	}
	for j := range 505 {
		a, b := m.step(int64(j+249), []float64{float64(j), 2}, false), n.step(int64(j+249), []float64{float64(j), 2}, false)
		if !reflect.DeepEqual(a, b) || (a.HST == nil) != (j == 0) {
			t.Fatal(j)
		}
	}
	if n.step(300, []float64{9, 9}, false).HST != nil {
		t.Fatal("duplicate")
	}
	data, _ := os.ReadFile(p)
	data[20] ^= 1
	os.WriteFile(p, data, 0600)
	if _, e = readModel(p, false, true); e == nil {
		t.Fatal("corrupt")
	}
	if m.checkpoint(filepath.Join(t.TempDir(), "gone", "state")) == nil {
		t.Fatal("disk failure")
	}
}
func TestGates(t *testing.T) {
	m := fresh()
	for i := range 250 {
		m.step(int64(i), []float64{5, 0}, false)
	}
	for i := range 520 {
		m.step(int64(250+i), []float64{800, 30}, true)
	}
	if m.Count != 0 || m.Updated != 250 || m.Held != 520 {
		t.Fatal("learned outage")
	}
	s := m.step(10081, []float64{100000, 10}, false)
	if s.Short != "review required" || s.Clips != 1 || s.Supervised != "INSUFFICIENT_LABELS" || s.Historical != "INSUFFICIENT_HISTORY" {
		t.Fatal(s)
	}
	if m.scale(nil) != nil || m.scale([]float64{math.NaN(), 1}) != nil {
		t.Fatal("missing")
	}
	m.H[0][0].L = 0
	if m.valid(false) {
		t.Fatal("cycle")
	}
}
func TestLabOnly(t *testing.T) {
	p := os.Getenv("LAB_MODEL")
	if p == "" {
		t.Skip("set LAB_MODEL after training")
	}
	m, e := readModel(p, true, false)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = readModel(p, false, false); e == nil {
		t.Fatal("lab escaped")
	}
	s := m.step(9001, []float64{44, 6, 9, .2, .9, 45, .3, 200, 40, 20, .1, 2}, false)
	if s.HST == nil || s.Isolation == nil || s.ImpactMargin == nil {
		t.Fatal(s)
	}
	t.Log(*s.HST, *s.Isolation, *s.ImpactMargin)
	m.B = nil
	s = m.step(9002, make([]float64, 12), true)
	if s.ImpactMargin != nil || s.Isolation == nil {
		t.Fatal("independent abstention")
	}
}
func TestCooldown(t *testing.T) {
	w := openWorker("", "")
	for i := range 4 {
		r := Report{Minute: int64(i), Visibility: "both", Flows: ptr(1), Rejections: ptr(0)}
		if i == 0 {
			r.Rule = "many early closes"
		}
		w.apply(&r, false)
		if (w.active == 0) != (i == 3) {
			t.Fatal(i)
		}
	}
}
func TestTrustedImport(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "model.json")
	cp := filepath.Join(dir, "state")
	m := fresh()
	for i := range 250 {
		m.step(int64(i), []float64{2, 1}, false)
	}
	m.Fitted = 250
	if err := save(p, m); err != nil {
		t.Fatal(err)
	}
	w := openWorker(cp, p)
	if w.failed || !w.m.Warm {
		t.Fatal("failed import")
	}
	if err := w.m.checkpoint(cp); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, []byte("{}"), 0600)
	after := openWorker(cp, p)
	if !after.failed || !after.m.Warm {
		t.Fatal("bad candidate replaced prior baseline")
	}
}
func TestLocalCandidateRing(t *testing.T) {
	dir := t.TempDir()
	for j := range 15 {
		r := Report{Minute: int64(j * 1440), Flows: ptr(8), Rejections: ptr(2), Rule: "private-canary"}
		for range 2 {
			if e := appendCandidate(dir, r); e != nil {
				t.Fatal(e)
			}
		}
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 14 {
		t.Fatal("unbounded history")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "counts-00.json"))
	if string(data) != `[{"minute":20160,"x":[8,2]}]` {
		t.Fatal("candidate privacy/expiry")
	}
}
