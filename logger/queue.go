package logger

import (
	"sync/atomic"
	"time"

	"github.com/op/go-logging"
)

// queued stands between the panel and the log service of the system. Writing
// there waits when that service takes nothing (a full disk, a stuck journald),
// and everything that logs, Log In included, would wait along.
type queued struct {
	next  logging.Backend
	lines chan queuedLine
	stuck atomic.Bool
}

type queuedLine struct {
	level logging.Level
	depth int
	rec   *logging.Record
	done  chan struct{}
}

// logPatience is how long one line may hold its writer up.
const logPatience = 100 * time.Millisecond

func newQueued(next logging.Backend) *queued {
	q := &queued{next: next, lines: make(chan queuedLine, 2048)}
	go func() {
		for l := range q.lines {
			_ = next.Log(l.level, l.depth, l.rec)
			q.stuck.Store(false)
			close(l.done)
		}
	}()
	return q
}

func (q *queued) Log(level logging.Level, depth int, rec *logging.Record) error {
	rec.Formatted(depth + 1) // the text is made now; the record belongs to the queue after this
	l := queuedLine{level, depth + 1, rec, make(chan struct{})}
	select {
	case q.lines <- l:
	default:
		return nil // the panel's own log still has it
	}
	if q.stuck.Load() {
		return nil
	}
	t := time.NewTimer(logPatience)
	defer t.Stop()
	select {
	case <-l.done:
	case <-t.C:
		q.stuck.Store(true)
	}
	return nil
}
