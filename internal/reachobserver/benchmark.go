package reachobserver

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

func cpu() float64 {
	var u syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return float64(u.Stime.Nano()+u.Utime.Nano()) * 1e-9
}
func memory() map[string]int {
	b, _ := os.ReadFile("/proc/self/status")
	m := map[string]int{}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS:") || strings.HasPrefix(line, "VmHWM:") {
			var v int
			fmt.Sscanf(strings.Fields(line)[1], "%d", &v)
			m[line[:5]] = v
		}
	}
	return m
}
func bench(dir string, long bool) {
	out := json.NewEncoder(os.Stdout)
	start := time.Now()
	m, e := readModel(filepath.Join(dir, "model.json"), true, false)
	require(e == nil)
	out.Encode(map[string]any{"stage": "load", "seconds": time.Since(start).Seconds(), "kib": memory()})
	f, e := os.Open(filepath.Join(dir, "golden.jsonl"))
	require(e == nil)
	defer f.Close()
	var xs [][]float64
	var diff [3]float64
	require(stream(f, func(line []byte) error {
		var row struct{ X, Y []float64 }
		if json.Unmarshal(line, &row) != nil || len(row.X) != 12 || len(row.Y) != 3 {
			return incompatible
		}
		for _, v := range row.X {
			if v < 0 || v > 1 {
				return incompatible
			}
		}
		xs = append(xs, row.X)
		y := m.infer(row.X, true)
		for i, z := range y {
			diff[i] = math.Max(diff[i], math.Abs(z-row.Y[i]))
		}
		return nil
	}) == nil)
	out.Encode(map[string]any{"stage": "compatibility", "rows": len(xs), "max_error": diff})
	require(len(xs) == 610 && max(diff[0], diff[1], diff[2]) < 1e-8)
	path := filepath.Join(dir, "resume.json")
	require(m.checkpoint(path) == nil)
	info, _ := os.Stat(path)
	m, e = readModel(path, true, true)
	require(e == nil)
	run := func(n int, step time.Duration) {
		samples := make([]int64, n)
		start := time.Now()
		c := cpu()
		for j := range n {
			t := time.Now()
			m.infer(xs[j%len(xs)], true)
			samples[j] = time.Since(t).Nanoseconds()
			if step > 0 {
				time.Sleep(time.Until(start.Add(time.Duration(j+1) * step)))
			}
		}
		used := cpu() - c
		wall := time.Since(start).Seconds()
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		out.Encode(map[string]any{"stage": "compact", "rows": n, "interval": step.Seconds(), "seconds": wall, "cpu": used, "core_pct": 100 * used / wall, "cpu_us_row": 1e6 * used / float64(n), "p95_us": float64(samples[(n-1)*95/100]) / 1000, "kib": memory(), "checkpoint": info.Size()})
	}
	if long {
		run(2, time.Minute)
		run(20, time.Second)
	}
	run(120000, 0)
}
