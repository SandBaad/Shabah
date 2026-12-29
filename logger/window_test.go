package logger

import "testing"

func TestAsManyLinesAsAskedFor(t *testing.T) {
	for range 5 {
		Info("line")
	}
	for _, n := range []int{-1, 0, 1, 2, 5} {
		if got := len(GetLogs(n, "INFO")); got != max(n, 0) {
			t.Errorf("asked for %d, got %d", n, got)
		}
	}
}
