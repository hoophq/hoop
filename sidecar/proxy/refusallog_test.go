package proxy

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/inspect"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// refusals is every at-capacity line written so far.
func (b *lockedBuffer) refusals() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, l := range strings.Split(b.buf.String(), "\n") {
		if strings.Contains(l, "connection refused, at capacity") {
			out = append(out, l)
		}
	}
	return out
}

// fakeTimers stands in for time.AfterFunc: it records each callback, and the
// test runs it.
type fakeTimers struct {
	mu    sync.Mutex
	waits []time.Duration
	fns   []func()
	stops int
}

type fakeTimer struct{ t *fakeTimers }

func (f fakeTimer) Stop() bool {
	f.t.mu.Lock()
	defer f.t.mu.Unlock()
	f.t.stops++
	return true
}

func (t *fakeTimers) after(d time.Duration, fn func()) stopper {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.waits = append(t.waits, d)
	t.fns = append(t.fns, fn)
	return fakeTimer{t}
}

func (t *fakeTimers) scheduled() ([]time.Duration, []func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]time.Duration(nil), t.waits...), append([]func(){}, t.fns...)
}

func newTestRefusalLog(logs *lockedBuffer, clock *time.Time, timers *fakeTimers) *refusalLog {
	return &refusalLog{log: slog.New(slog.NewTextHandler(logs, nil)), maxConns: 200, every: 10 * time.Second,
		now: func() time.Time { return *clock }, after: timers.after}
}

// A burst writes the first refusal at once, schedules one line for the end
// of the interval, and that line carries the count since. Once the interval
// has passed, the next refusal is written at once.
func TestARefusalBurstLogsTheFirstAndOneSummary(t *testing.T) {
	logs, timers := &lockedBuffer{}, &fakeTimers{}
	clock := time.Unix(1000, 0)
	r := newTestRefusalLog(logs, &clock, timers)

	r.refused()
	clock = clock.Add(time.Second)
	for range 99 {
		r.refused()
	}
	if got := logs.refusals(); len(got) != 1 || !strings.Contains(got[0], "max_conns=200 refused=1") {
		t.Fatalf("after the burst, lines = %q; want the first refusal alone", got)
	}
	waits, fns := timers.scheduled()
	if len(fns) != 1 || waits[0] != 9*time.Second {
		t.Fatalf("timers = %v; want one, due 9s after the burst", waits)
	}

	clock = clock.Add(9 * time.Second)
	fns[0]()
	got := logs.refusals()
	if len(got) != 2 || !strings.Contains(got[1], "max_conns=200 refused=99") {
		t.Fatalf("lines = %q; want the first, then one with refused=99", got)
	}

	clock = clock.Add(10 * time.Second)
	r.refused()
	if got := logs.refusals(); len(got) != 3 || !strings.Contains(got[2], "refused=1") {
		t.Fatalf("lines = %q; want a third line with refused=1, written at once", got)
	}
	if _, fns := timers.scheduled(); len(fns) != 1 {
		t.Errorf("%d timers scheduled; want no new one", len(fns))
	}
}

// finish writes what is pending and cancels the timer; the timer's callback,
// if it still runs, writes nothing.
func TestFinishingTheRefusalLogWritesThePendingCount(t *testing.T) {
	logs, timers := &lockedBuffer{}, &fakeTimers{}
	clock := time.Unix(1000, 0)
	r := newTestRefusalLog(logs, &clock, timers)
	r.refused()
	r.refused()
	r.refused()
	r.finish()
	_, fns := timers.scheduled()
	if len(fns) != 1 || timers.stops != 1 {
		t.Fatalf("timers scheduled %d, stopped %d; want 1 and 1", len(fns), timers.stops)
	}
	fns[0]()
	got := logs.refusals()
	if len(got) != 2 || !strings.Contains(got[0], "refused=1") || !strings.Contains(got[1], "refused=2") {
		t.Fatalf("lines = %q; want refused=1, then refused=2 at finish", got)
	}
}

// blockingHandler records the refused count of each line and, while gate is
// set, holds every line until it closes. It counts the lines in flight at
// the handler, before any lock of its own.
type blockingHandler struct {
	gate     atomic.Pointer[chan struct{}]
	inflight atomic.Int32
	peak     atomic.Int32
	mu       sync.Mutex
	counts   []int64
}

func (h *blockingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *blockingHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *blockingHandler) WithGroup(string) slog.Handler            { return h }

func (h *blockingHandler) Handle(_ context.Context, rec slog.Record) error {
	n := h.inflight.Add(1)
	defer h.inflight.Add(-1)
	for p := h.peak.Load(); n > p && !h.peak.CompareAndSwap(p, n); p = h.peak.Load() {
	}
	if g := h.gate.Load(); g != nil {
		<-*g
	}
	rec.Attrs(func(a slog.Attr) bool {
		if a.Key == "refused" {
			h.mu.Lock()
			h.counts = append(h.counts, a.Value.Int64())
			h.mu.Unlock()
		}
		return true
	})
	return nil
}

func (h *blockingHandler) written() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int64(nil), h.counts...)
}

// waitFor polls cond: it waits on a state change, and asserts no timing.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// A line blocked in the log sink is the only one in flight: refusals keep
// being counted, no second line starts, the next is scheduled when the write
// returns, and finish writes last, after the blocked line. The counts add up.
func TestABlockedLogSinkHasOneLineInFlight(t *testing.T) {
	h, timers := &blockingHandler{}, &fakeTimers{}
	var clockMu sync.Mutex
	clock := time.Unix(1000, 0)
	advance := func(d time.Duration) { clockMu.Lock(); clock = clock.Add(d); clockMu.Unlock() }
	r := &refusalLog{log: slog.New(h), maxConns: 200, every: 10 * time.Second, after: timers.after,
		now: func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }}

	r.refused() // written at once
	gate := make(chan struct{})
	h.gate.Store(&gate)
	for range 10 {
		r.refused()
	}
	_, fns := timers.scheduled()
	if len(fns) != 1 {
		t.Fatalf("%d timers; want one", len(fns))
	}
	advance(10 * time.Second)
	flushed := make(chan struct{})
	go func() { defer close(flushed); fns[0]() }()
	waitFor(t, "the summary line to block", func() bool { return h.inflight.Load() == 1 })

	// The sink is stuck. Refusals go on, an interval passes, and nothing
	// schedules or starts a second line.
	for range 5 {
		r.refused()
	}
	advance(30 * time.Second)
	r.refused()
	if _, fns := timers.scheduled(); len(fns) != 1 {
		t.Fatalf("%d timers while a line is blocked; want still one", len(fns))
	}

	// finish waits for the blocked line, then writes the rest.
	finished := make(chan struct{})
	go func() { defer close(finished); r.finish() }()
	h.gate.Store(nil)
	close(gate)
	<-flushed
	<-finished

	if got := h.written(); len(got) != 3 || got[0] != 1 || got[1] != 10 || got[2] != 6 {
		t.Fatalf("refused counts = %v; want [1 10 6]", got)
	}
	if p := h.peak.Load(); p != 1 {
		t.Errorf("%d lines were in flight at once; want 1", p)
	}
}

// The relay counts each refused connection, and the line for the last ones
// is written when Serve's accept loop exits: every refusal is in a line once
// Serve returns.
func TestAClosedRelayLogsEveryRefusal(t *testing.T) {
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = up.Close() })
	var held []net.Conn // every upstream connection, open until the test ends
	var heldMu sync.Mutex
	t.Cleanup(func() {
		heldMu.Lock()
		defer heldMu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	go func() {
		for {
			c, err := up.Accept()
			if err != nil {
				return
			}
			heldMu.Lock()
			held = append(held, c)
			heldMu.Unlock()
		}
	}()

	logs, timers := &lockedBuffer{}, &fakeTimers{}
	s, err := NewServer(Config{Listen: "127.0.0.1:0", Upstream: up.Addr().String(), Protocol: inspect.Postgres,
		MaxConns: 1, Logger: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	s.refusals.after = timers.after // never fires: the summary comes from Serve's exit
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = s.Serve(ctx)
	}()

	dial := func() net.Conn {
		c, err := net.Dial("tcp", s.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	dial()
	for deadline := time.Now().Add(5 * time.Second); s.active.Load() < 1; {
		if time.Now().After(deadline) {
			t.Fatal("the first connection was not admitted")
		}
		time.Sleep(time.Millisecond)
	}
	const refused = 5
	for range refused {
		c := dial()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Fatal("a connection past max_conns was served")
		}
	}

	cancel()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after the cancel")
	}
	got := logs.refusals()
	if len(got) != 2 || !strings.Contains(got[0], "max_conns=1 refused=1") || !strings.Contains(got[1], "max_conns=1 refused=4") {
		t.Fatalf("lines = %q; want refused=1, then refused=4 when Serve returned", got)
	}
}
