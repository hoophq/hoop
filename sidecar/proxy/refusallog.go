package proxy

import (
	"log/slog"
	"sync"
	"time"
)

// refusalLogEvery is the shortest time between two at-capacity lines of one
// lane.
const refusalLogEvery = 10 * time.Second

// refusalLog writes the at-capacity line: the first refusal at once, then at
// most one line per interval with the number refused since the last line.
// Every relay lane has a limit by default, and an overload refuses thousands
// of connections a second; a line for each adds log I/O to a process that is
// already saturated.
//
// The accept loop is the only caller of refused, and Serve calls finish when
// that loop exits, so no refusal comes after the last line. The lock guards
// the counts only: no line is written while it is held, so a slow log sink
// does not stall the accept loop.
type refusalLog struct {
	log      *slog.Logger
	maxConns int
	every    time.Duration
	now      func() time.Time                    // time.Now when nil
	after    func(time.Duration, func()) stopper // time.AfterFunc when nil

	mu       sync.Mutex
	last     time.Time // when the last line was taken; zero before the first
	pending  int64     // refused since that line
	timer    stopper   // writes the next line, while one is due
	writer   bool      // a line is being written; at most one at a time
	finished bool
	writing  sync.WaitGroup // timer lines being written outside mu
}

type stopper interface{ Stop() bool }

// refused counts one refused connection.
func (r *refusalLog) refused() {
	r.mu.Lock()
	r.pending++
	if r.timer != nil || r.writer || r.finished {
		r.mu.Unlock()
		return
	}
	now := r.clock()
	if !r.last.IsZero() {
		if wait := r.every - now.Sub(r.last); wait > 0 {
			r.timer = r.schedule(wait, r.flush)
			r.mu.Unlock()
			return
		}
	}
	n := r.takeLocked(now)
	r.writer = true
	r.mu.Unlock()
	r.write(n)
	r.doneWriting()
}

// flush is the timer's callback: the line for what came after the last one.
func (r *refusalLog) flush() {
	r.mu.Lock()
	r.timer = nil
	if r.finished || r.writer || r.pending == 0 {
		r.mu.Unlock()
		return
	}
	n := r.takeLocked(r.clock())
	r.writer = true
	r.writing.Add(1)
	r.mu.Unlock()
	defer r.writing.Done()
	r.write(n)
	r.doneWriting()
}

// doneWriting ends a line. What was refused while it was written gets the
// next line, an interval after the last one was taken, so a slow log sink
// never has two lines in flight.
func (r *refusalLog) doneWriting() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writer = false
	if r.finished || r.pending == 0 || r.timer != nil {
		return
	}
	r.timer = r.schedule(max(r.every-r.clock().Sub(r.last), 0), r.flush)
}

// finish writes what is pending once the accept loop has exited, after any
// timer line already being written, and cancels the next one.
func (r *refusalLog) finish() {
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.finished = true
	n := r.pending
	r.pending = 0
	r.mu.Unlock()
	r.writing.Wait()
	if n > 0 {
		r.write(n)
	}
}

func (r *refusalLog) takeLocked(now time.Time) int64 {
	n := r.pending
	r.pending, r.last = 0, now
	return n
}

func (r *refusalLog) write(n int64) {
	r.log.Warn("connection refused, at capacity", "max_conns", r.maxConns, "refused", n)
}

func (r *refusalLog) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *refusalLog) schedule(d time.Duration, f func()) stopper {
	if r.after != nil {
		return r.after(d, f)
	}
	return time.AfterFunc(d, f)
}
