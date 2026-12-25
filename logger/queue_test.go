package logger

import (
	"sync"
	"testing"
	"time"

	"github.com/op/go-logging"
)

type slowLog struct {
	mu    sync.Mutex
	gate  chan struct{}
	lines []string
}

func (s *slowLog) Log(_ logging.Level, depth int, rec *logging.Record) error {
	<-s.gate
	s.mu.Lock()
	s.lines = append(s.lines, rec.Formatted(depth+1))
	s.mu.Unlock()
	return nil
}

// A log service that takes nothing must not hold the panel up, and what it
// missed is there in order once it works again.
func TestStuckLogServiceHoldsNobodyUp(t *testing.T) {
	s := &slowLog{gate: make(chan struct{})}
	l := logging.MustGetLogger("t")
	l.SetBackend(logging.AddModuleLevel(logging.NewBackendFormatter(newQueued(s), logging.MustStringFormatter(`%{message}`))))
	began := time.Now()
	for i := range 5000 { // more than the queue holds
		l.Infof("line %d", i)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("5000 lines held the panel up for %v", took)
	}
	close(s.gate)
	for range 100 {
		s.mu.Lock()
		n := len(s.lines)
		s.mu.Unlock()
		if n >= 2048 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	if len(s.lines) < 2048 || s.lines[0] != "line 0" || s.lines[7] != "line 7" {
		t.Fatalf("%d lines came through, first %q", len(s.lines), s.lines[:min(8, len(s.lines))])
	}
	n := len(s.lines)
	s.mu.Unlock()
	// working again: a line is written before Info returns, so the last words before an exit are kept
	time.Sleep(50 * time.Millisecond)
	l.Info("last")
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.lines) != n+1 || s.lines[n] != "last" {
		t.Fatalf("the last line was not written at once: %d, %q", len(s.lines)-n, s.lines[len(s.lines)-1])
	}
}
