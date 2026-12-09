package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// memLogs is an in-memory log exporter. With gate set, Export waits for it
// to close or for its context to end; with fail set, Export returns it;
// with onShutdown set, Shutdown runs it.
type memLogs struct {
	gate       chan struct{}
	entered    chan struct{}
	fail       error
	onShutdown func()

	mu  sync.Mutex
	got []sdklog.Record
}

func (m *memLogs) Export(ctx context.Context, records []sdklog.Record) error {
	if m.entered != nil {
		select {
		case m.entered <- struct{}{}:
		default:
		}
	}
	if m.gate != nil {
		select {
		case <-m.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if m.fail != nil {
		return m.fail
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range records {
		m.got = append(m.got, r.Clone())
	}
	return nil
}

func (m *memLogs) Shutdown(context.Context) error {
	if m.onShutdown != nil {
		m.onShutdown()
	}
	return nil
}
func (*memLogs) ForceFlush(context.Context) error { return nil }

func (m *memLogs) records() []sdklog.Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sdklog.Record(nil), m.got...)
}

func (m *memLogs) ids() []string {
	var out []string
	for _, r := range m.records() {
		out = append(out, recordAttrs(r)[attrAuditID])
	}
	return out
}

func recordAttrs(r sdklog.Record) map[string]string {
	m := map[string]string{}
	r.WalkAttributes(func(kv otellog.KeyValue) bool {
		m[kv.Key] = kv.Value.String()
		return true
	})
	return m
}

// startLogTest installs an exporter with logs on over exp and an in-memory
// metric reader. Nothing leaves the process.
func startLogTest(t *testing.T, exp sdklog.Exporter) (*sdkmetric.ManualReader, *exporter) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	q := newRecordQueue(exp, logQueueSize, time.Second)
	e, err := newExporter(buildResource(&appconfig.OTLPExport{}, "test"), reader, nil, q, sdktrace.AlwaysSample(), nil)
	require.NoError(t, err)
	current.Store(e)
	t.Cleanup(func() { _ = Shutdown(context.Background()) })
	return reader, e
}

// counter is the value of one of the queue's counters.
func counter(t *testing.T, reader *sdkmetric.ManualReader, name string) float64 {
	t.Helper()
	points := collect(t, reader, name)
	require.Len(t, points, 1, name)
	return points[0].value
}

func flush(t *testing.T, e *exporter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, e.logs.ForceFlush(ctx))
}

// One row is one record: the event name, the body, the severity, the
// row's time and exactly the listed attributes. Nothing else of the row
// (email, name, client IP, raw path, payload, error text) has a field to
// travel in.
func TestAnAuditRowIsOneRecordWithTheListedAttributes(t *testing.T) {
	logs := &memLogs{}
	reader, e := startLogTest(t, logs)
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	AuditRecord(AuditEntry{
		ID: "6f1d2c1e-7a0b-4f7e-9d1e-2b3c4d5e6f70", Time: at,
		OrgID: "org-1", ActorSubject: "auth0|123",
		ResourceType: "connections", Action: "update",
		Method: "PUT", Route: "/api/connections/:nameOrID", Status: 200, Success: true,
	})
	flush(t, e)

	got := logs.records()
	require.Len(t, got, 1)
	r := got[0]
	assert.Equal(t, AuditEventName, r.EventName())
	assert.Equal(t, "security_audit", r.Body().AsString())
	assert.Equal(t, otellog.SeverityInfo, r.Severity())
	assert.Equal(t, "INFO", r.SeverityText())
	assert.True(t, at.Equal(r.Timestamp()))
	assert.Equal(t, map[string]string{
		"hoop.audit.id":             "6f1d2c1e-7a0b-4f7e-9d1e-2b3c4d5e6f70",
		"hoop.audit.resource_type":  "connections",
		"hoop.audit.action":         "update",
		"http.request.method":       "PUT",
		"http.route":                "/api/connections/:nameOrID",
		"http.response.status_code": "200",
		"hoop.outcome":              "success",
		"hoop.org.id":               "org-1",
		"hoop.actor.subject":        "auth0|123",
	}, recordAttrs(r))
	schema, ok := r.Resource().Set().Value("hoop.schema.version")
	require.True(t, ok)
	assert.Equal(t, "1.1", schema.AsString())
	assert.Equal(t, scopeName, r.InstrumentationScope().Name)

	assert.Equal(t, float64(1), counter(t, reader, "hoop.gateway.audit.records.sent"))
	assert.Equal(t, float64(0), counter(t, reader, "hoop.gateway.audit.records.dropped"))
}

// A failed change is a WARN record. A request no route matched has no
// http.route: the raw path is never sent in its place.
func TestAFailedChangeIsAWarning(t *testing.T) {
	logs := &memLogs{}
	_, e := startLogTest(t, logs)
	AuditRecord(AuditEntry{ID: "id-1", Time: time.Now(), OrgID: "org-1", ActorSubject: "admin@hoop.dev",
		ResourceType: "users", Action: "delete", Method: "DELETE", Status: 403, Success: false})
	flush(t, e)

	got := logs.records()
	require.Len(t, got, 1)
	assert.Equal(t, otellog.SeverityWarn, got[0].Severity())
	assert.Equal(t, "WARN", got[0].SeverityText())
	attrs := recordAttrs(got[0])
	assert.Equal(t, "failure", attrs["hoop.outcome"])
	assert.Equal(t, "403", attrs["http.response.status_code"])
	assert.NotContains(t, attrs, "http.route")
}

// Logs are off by default: with export off, or with export on and
// HOOP_OTEL_LOGS_EXPORTER unset, no record is built and the queue's
// counters do not exist.
func TestNoRecordWhenLogsAreOff(t *testing.T) {
	require.Nil(t, current.Load())
	AuditRecord(AuditEntry{ID: "id-1", Success: true})

	reader, _ := startTest(t, nil, false)
	e := current.Load()
	require.NotNil(t, e)
	assert.Nil(t, e.lp)
	assert.Nil(t, e.logger)
	AuditRecord(AuditEntry{ID: "id-1", Success: true})
	assert.Empty(t, collect(t, reader, "hoop.gateway.audit.records.sent"))
	assert.Empty(t, collect(t, reader, "hoop.gateway.audit.records.dropped"))
}

// A full queue drops its oldest record and counts it. The emit never waits
// on a collector that holds the export.
func TestAFullQueueDropsTheOldestAndCountsIt(t *testing.T) {
	logs := &memLogs{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	q := newRecordQueue(logs, 4, 5*time.Second)
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(q))
	logger := lp.Logger("test")
	ctx := context.Background()
	emit := func(id string) { logger.Emit(ctx, auditRecord(AuditEntry{ID: id, Success: true})) }

	emit("r0")
	flushed := make(chan error, 1)
	go func() { flushed <- q.ForceFlush(ctx) }()
	select {
	case <-logs.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the queue never exported")
	}
	// The exporter holds r0. Seven more into a queue of four: r1 to r3 go.
	emitted := make(chan struct{})
	go func() {
		for i := 1; i <= 7; i++ {
			emit(fmt.Sprintf("r%d", i))
		}
		close(emitted)
	}()
	select {
	case <-emitted:
	case <-time.After(5 * time.Second):
		t.Fatal("an emit waited on the exporter")
	}
	close(logs.gate)
	require.NoError(t, <-flushed)
	require.NoError(t, lp.Shutdown(ctx))

	assert.Equal(t, []string{"r0", "r4", "r5", "r6", "r7"}, logs.ids())
	sent, dropped := q.counts.read()
	assert.Equal(t, int64(5), sent)
	assert.Equal(t, int64(3), dropped)
}

// A batch the collector refuses is dropped and counted, and the error
// reaches the handler as its class only.
func TestAFailingExporterDropsTheBatchAndCountsIt(t *testing.T) {
	var logged atomic.Value
	logged.Store("")
	prevWarn := warnf
	warnf = func(format string, args ...any) { logged.Store(fmt.Sprintf(format, args...)) }
	otel.SetErrorHandler(newRateLimitedHandler(time.Minute))
	t.Cleanup(func() { warnf = prevWarn })

	logs := &memLogs{fail: &exportError{signal: "logs", class: "connection"}}
	reader, e := startLogTest(t, logs)
	for i := range 3 {
		AuditRecord(AuditEntry{ID: fmt.Sprint(i), Success: true})
	}
	flush(t, e)

	assert.Empty(t, logs.records())
	assert.Equal(t, float64(0), counter(t, reader, "hoop.gateway.audit.records.sent"))
	assert.Equal(t, float64(3), counter(t, reader, "hoop.gateway.audit.records.dropped"))
	assert.Equal(t, "telemetry: logs export failed: connection; the collector has the details", logged.Load())
}

// Records emitted while Shutdown runs are each settled once: sent, or
// dropped (the queue was full, or intake had stopped). None is lost from
// the count.
func TestEmitDuringShutdownSettlesEveryRecord(t *testing.T) {
	logs := &memLogs{}
	_, e := startLogTest(t, logs)
	const workers, each = 8, 300
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				// The logger, not AuditRecord: a hook that loaded the
				// exporter before Shutdown swapped it out.
				e.logger.Emit(context.Background(), auditRecord(AuditEntry{ID: "x", Success: true}))
			}
		}()
	}
	time.Sleep(2 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, Shutdown(ctx))
	wg.Wait()

	sent, dropped := e.logs.counts.read()
	assert.Equal(t, int64(workers*each), sent+dropped)
	assert.Equal(t, int(sent), len(logs.records()))
}

// memMetrics keeps the dropped count of the last metrics export.
type memMetrics struct {
	exports atomic.Int64
	dropped atomic.Int64
}

func (*memMetrics) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(k)
}

func (*memMetrics) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}

// Export refuses an expired context, as a network exporter would.
func (m *memMetrics) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.exports.Add(1)
	for _, sm := range rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			if s, ok := mt.Data.(metricdata.Sum[int64]); ok && mt.Name == "hoop.gateway.audit.records.dropped" {
				for _, dp := range s.DataPoints {
					m.dropped.Store(dp.Value)
				}
			}
		}
	}
	return nil
}

func (*memMetrics) ForceFlush(context.Context) error { return nil }
func (*memMetrics) Shutdown(context.Context) error   { return nil }

// A collector that is down at shutdown: Shutdown ends within its deadline,
// every record still queued is counted as dropped, and the last metrics
// export, which runs after the logs stop, carries that count.
func TestShutdownWithTheCollectorDownCountsTheRestBeforeTheLastMetricsExport(t *testing.T) {
	logs := &memLogs{gate: make(chan struct{})}
	q := newRecordQueue(logs, logQueueSize, time.Hour)
	// The goroutine may outlive Shutdown by one cut export; the next test
	// must not share the error handler with it.
	t.Cleanup(func() {
		close(logs.gate)
		<-q.done
	})
	mexp := &memMetrics{}
	reader := sdkmetric.NewPeriodicReader(mexp, sdkmetric.WithInterval(time.Hour))
	e, err := newExporter(buildResource(&appconfig.OTLPExport{}, "test"), reader, nil, q, sdktrace.AlwaysSample(), nil)
	require.NoError(t, err)
	current.Store(e)
	for i := range 10 {
		AuditRecord(AuditEntry{ID: fmt.Sprint(i), Success: true})
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	err = Shutdown(ctx)
	assert.Less(t, time.Since(start), 2*time.Second, "Shutdown outlived its deadline")
	if err != nil {
		assert.True(t, strings.HasPrefix(err.Error(), "logs export failed: "), err.Error())
	}

	sent, dropped := q.counts.read()
	assert.Equal(t, int64(0), sent)
	assert.Equal(t, int64(10), dropped)
	assert.Equal(t, int64(1), mexp.exports.Load(), "one metrics export, at shutdown")
	assert.Equal(t, int64(10), mexp.dropped.Load(), "the last metrics export carries the final count")
	assert.Empty(t, logs.records())
}

// A consumer that dequeues between two emits frees room: the next emit
// drops nothing, and only an emit into a full ring drops, the oldest
// record. The full check, the eviction and the insert are one step
// against the dequeue.
func TestADequeueBetweenEmitsLeavesRoom(t *testing.T) {
	logs := &memLogs{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	q := newRecordQueue(logs, 2, 5*time.Second)
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(q))
	logger := lp.Logger("test")
	ctx := context.Background()
	emit := func(id string) { logger.Emit(ctx, auditRecord(AuditEntry{ID: id, Success: true})) }
	dropped := func() int64 { _, d := q.counts.read(); return d }

	// The worker holds r0 in an export the gate blocks, so only the test
	// dequeues below.
	emit("r0")
	flushed := make(chan error, 1)
	go func() { flushed <- q.ForceFlush(ctx) }()
	select {
	case <-logs.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the queue never exported")
	}

	emit("r1")
	emit("r2")
	assert.Equal(t, int64(0), dropped(), "two records fit a ring of two")
	got := q.pop(nil, 1)
	require.Len(t, got, 1)
	assert.Equal(t, "r1", recordAttrs(got[0])[attrAuditID], "the consumer takes the oldest")
	emit("r3")
	assert.Equal(t, int64(0), dropped(), "the dequeue left room for r3")
	emit("r4")
	assert.Equal(t, int64(1), dropped(), "a full ring drops one record")

	close(logs.gate)
	require.NoError(t, <-flushed)
	require.NoError(t, lp.Shutdown(ctx))
	assert.Equal(t, []string{"r0", "r3", "r4"}, logs.ids(), "r2, the oldest in the full ring, went")
	assert.Equal(t, int64(1), dropped())
}

// stalledLogs is a gRPC collector that takes an export and never answers
// until the client gives up or the test ends.
type stalledLogs struct {
	collogspb.UnimplementedLogsServiceServer
	entered chan struct{}
	release chan struct{}
}

func (s *stalledLogs) Export(ctx context.Context, _ *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
		return &collogspb.ExportLogsServiceResponse{}, nil
	}
}

// An export to a gRPC collector that stalls, started before shutdown,
// does not hold Shutdown past its deadline. The OTLP gRPC log exporter
// holds a lock for the whole export and takes it again in its Shutdown:
// the export in flight must be cut at the deadline, and the exporter
// shut down after it, off the caller's path.
func TestAStalledGRPCExportIsCutAtTheShutdownDeadline(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	collector := &stalledLogs{entered: make(chan struct{}, 1), release: make(chan struct{})}
	collogspb.RegisterLogsServiceServer(srv, collector)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	t.Cleanup(func() {
		close(collector.release)
		srv.Stop()
		if err := <-served; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("grpc collector: %v", err)
		}
	})

	// The export timeout is ten seconds, the default: only the shutdown
	// deadline can end the stalled export in time.
	cfg := &appconfig.OTLPExport{Protocol: appconfig.OTLPProtocolGRPC, Host: ln.Addr().String(),
		Insecure: true, Timeout: 10 * time.Second, Interval: time.Hour}
	exp, err := newLogExporter(context.Background(), cfg)
	require.NoError(t, err)
	q := newRecordQueue(exp, logQueueSize, cfg.Timeout)
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(q))
	lp.Logger("test").Emit(context.Background(), auditRecord(AuditEntry{ID: "r0", Success: true}))
	go func() { _ = q.ForceFlush(context.Background()) }()
	select {
	case <-collector.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the export never reached the collector")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = q.Shutdown(ctx)
	elapsed := time.Since(start)
	assert.Less(t, elapsed, time.Second, "Shutdown took %s, past its 500ms deadline", elapsed)
	require.Error(t, err)
	assert.Equal(t, "logs export failed: timeout", err.Error())
	sent, dropped := q.counts.read()
	assert.Equal(t, int64(0), sent)
	assert.Equal(t, int64(1), dropped)

	// The worker ends soon after: the cut export returns, then the
	// exporter shuts down.
	select {
	case <-q.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker outlived the cut export")
	}
}

// stalledSpans is a span exporter whose export never returns until the
// test ends, whatever its context says.
type stalledSpans struct{ release chan struct{} }

func (s stalledSpans) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	<-s.release
	return nil
}

func (stalledSpans) Shutdown(context.Context) error { return nil }

// Stalled traces and failing logs at shutdown: each takes at most its
// share of the deadline, and the last metrics export still goes out with
// the final dropped count.
func TestStalledTracesLeaveTimeForTheLastMetricsExport(t *testing.T) {
	spans := stalledSpans{release: make(chan struct{})}
	t.Cleanup(func() { close(spans.release) })
	logs := &memLogs{fail: &exportError{signal: "logs", class: "connection"}}
	q := newRecordQueue(logs, logQueueSize, time.Second)
	mexp := &memMetrics{}
	reader := sdkmetric.NewPeriodicReader(mexp, sdkmetric.WithInterval(time.Hour))
	e, err := newExporter(buildResource(&appconfig.OTLPExport{}, "test"), reader,
		sdktrace.NewBatchSpanProcessor(spans), q, sdktrace.AlwaysSample(), nil)
	require.NoError(t, err)
	current.Store(e)

	_, span := e.tracer.Start(context.Background(), "x")
	span.End()
	AuditRecord(AuditEntry{ID: "r0", Success: true})
	AuditRecord(AuditEntry{ID: "r1", Success: true})

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = Shutdown(ctx)
	elapsed := time.Since(start)
	assert.Less(t, elapsed, 2*time.Second, "Shutdown took %s, past its deadline", elapsed)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "traces export failed: timeout")
	assert.Equal(t, int64(1), mexp.exports.Load(), "the last metrics export went out")
	assert.Equal(t, int64(2), mexp.dropped.Load(), "it carries the final dropped count")
}

// The logs' share ends with an export in flight, and the queue settles its
// count late: the metrics do not start before the count is final, so the
// last metrics export carries it. No traces: the metrics follow the logs
// directly.
func TestTheLastMetricsExportWaitsForTheLogsCount(t *testing.T) {
	logs := &memLogs{gate: make(chan struct{})}
	q := newRecordQueue(logs, logQueueSize, time.Hour)
	t.Cleanup(func() {
		close(logs.gate)
		<-q.done
	})
	// Hold the settling past the logs' share, which ends at 500ms.
	settled := make(chan struct{})
	q.atDeadline = func() {
		time.Sleep(300 * time.Millisecond)
		close(settled)
	}
	mexp := &memMetrics{}
	reader := sdkmetric.NewPeriodicReader(mexp, sdkmetric.WithInterval(time.Hour))
	e, err := newExporter(buildResource(&appconfig.OTLPExport{}, "test"), reader, nil, q, sdktrace.AlwaysSample(), nil)
	require.NoError(t, err)
	current.Store(e)
	for i := range 5 {
		AuditRecord(AuditEntry{ID: fmt.Sprint(i), Success: true})
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err = Shutdown(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "logs export failed: timeout")
	select {
	case <-settled:
	default:
		t.Fatal("Shutdown returned before the logs settled their count")
	}
	_, dropped := q.counts.read()
	assert.Equal(t, int64(5), dropped)
	assert.Equal(t, int64(1), mexp.exports.Load(), "the last metrics export went out")
	assert.Equal(t, int64(5), mexp.dropped.Load(), "it carries the settled count")
}

// A row written after Shutdown took the exporter out of current (an audit
// insert in a goroutine that ends during SIGTERM) reaches the stopped
// queue: it is counted as dropped. Here it comes before the final metrics
// collection, so the last metrics export carries it.
func TestAnAuditRecordAfterShutdownStartedIsCountedAsDropped(t *testing.T) {
	logs := &memLogs{}
	// The queue shuts the exporter down after intake stopped and after
	// Shutdown set current to nil, before the metrics stop.
	logs.onShutdown = func() { AuditRecord(AuditEntry{ID: "late", Success: true}) }
	q := newRecordQueue(logs, logQueueSize, time.Second)
	mexp := &memMetrics{}
	reader := sdkmetric.NewPeriodicReader(mexp, sdkmetric.WithInterval(time.Hour))
	e, err := newExporter(buildResource(&appconfig.OTLPExport{}, "test"), reader, nil, q, sdktrace.AlwaysSample(), nil)
	require.NoError(t, err)
	current.Store(e)
	AuditRecord(AuditEntry{ID: "r0", Success: true})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, Shutdown(ctx))
	require.Nil(t, current.Load())

	sent, dropped := q.counts.read()
	assert.Equal(t, int64(1), sent)
	assert.Equal(t, int64(1), dropped)
	assert.Equal(t, []string{"r0"}, logs.ids())
	assert.Equal(t, int64(1), mexp.dropped.Load(), "the last metrics export carries the late record")
}

// After Shutdown returned, AuditRecord neither panics nor waits. The
// stopped queue counts the record as dropped, but no metrics export reads
// that count: the final one has run.
func TestAnAuditRecordAfterShutdownReturnedDoesNotBlock(t *testing.T) {
	_, e := startLogTest(t, &memLogs{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, Shutdown(ctx))

	done := make(chan struct{})
	go func() {
		defer close(done)
		AuditRecord(AuditEntry{ID: "late", Success: true})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("AuditRecord waited after Shutdown returned")
	}
	sent, dropped := e.logs.counts.read()
	assert.Equal(t, int64(0), sent)
	assert.Equal(t, int64(1), dropped)
}

// A Start after an enabled Shutdown ends that lifecycle, a Start with
// export off too: AuditRecord no longer counts into the stopped queue. A
// second Shutdown is safe.
func TestStartClearsTheStoppedQueue(t *testing.T) {
	_, e := startLogTest(t, &memLogs{})
	require.NoError(t, Shutdown(context.Background()))
	require.NoError(t, Shutdown(context.Background()), "a second Shutdown")
	require.NoError(t, Start(nil, "test", nil))
	require.Nil(t, current.Load())

	AuditRecord(AuditEntry{ID: "off", Success: true})
	sent, dropped := e.logs.counts.read()
	assert.Equal(t, int64(0), sent+dropped, "export is off: nothing counts")
}

// A Start that fails (here: its CA file is gone) leaves export off, so the
// gateway can run without it: no exporter is current, the last lifecycle's
// queue is cleared, and AuditRecord counts nothing.
func TestAFailedStartLeavesExportOff(t *testing.T) {
	_, e := startLogTest(t, &memLogs{})
	require.NoError(t, Shutdown(context.Background()))
	err := Start(&appconfig.OTLPExport{
		Protocol: appconfig.OTLPProtocolGRPC, Host: "127.0.0.1:4317", CAFile: "/nonexistent/hoop-otlp-ca.pem",
		Timeout: time.Second, Interval: time.Hour, Sampler: "always_on", SamplerArg: 1, Logs: true,
	}, "test", nil)
	require.Error(t, err)
	assert.Nil(t, current.Load())
	auditMu.RLock()
	assert.Nil(t, stopped)
	auditMu.RUnlock()

	AuditRecord(AuditEntry{ID: "off", Success: true})
	sent, dropped := e.logs.counts.read()
	assert.Equal(t, int64(0), sent+dropped, "export is off: nothing counts")
}

// pauseAuditRecord starts one AuditRecord and returns once the call has
// picked its exporter and paused there. free lets it go on; the test's
// cleanup frees it too and waits for it.
func pauseAuditRecord(t *testing.T, id string) (free func()) {
	t.Helper()
	picked := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	free = func() { once.Do(func() { close(release) }) }
	afterAuditPick = func() {
		close(picked)
		<-release
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		free()
		<-done
		afterAuditPick = nil
	})
	go func() {
		defer close(done)
		AuditRecord(AuditEntry{ID: id, Success: true})
	}()
	select {
	case <-picked:
	case <-time.After(5 * time.Second):
		t.Fatal("AuditRecord never picked an exporter")
	}
	return free
}

// heldBack runs step in a goroutine while an AuditRecord is paused, fails
// the test if step returns before free lets the call go on, and returns
// step's result. The wait before free only gives an unfenced step time to
// return early; the pass does not depend on it.
func heldBack(t *testing.T, free func(), step func() int64) int64 {
	t.Helper()
	result := make(chan int64, 1)
	go func() { result <- step() }()
	select {
	case n := <-result:
		t.Fatalf("returned while a paused AuditRecord held the exporter (count=%d)", n)
	case <-time.After(200 * time.Millisecond):
	}
	free()
	select {
	case n := <-result:
		return n
	case <-time.After(5 * time.Second):
		t.Fatal("did not return after the paused AuditRecord ended")
	}
	return 0
}

// An AuditRecord paused after it picked the running exporter holds
// Shutdown back, and the Start after it: when Start returns, the record
// went into the old queue before it closed, and the flush sent it.
func TestStartWaitsForAnAuditRecordOnTheRunningExporter(t *testing.T) {
	logs := &memLogs{}
	_, e := startLogTest(t, logs)
	free := pauseAuditRecord(t, "paused")
	settled := heldBack(t, free, func() int64 {
		assert.NoError(t, Shutdown(context.Background()))
		assert.NoError(t, Start(nil, "test", nil))
		sent, dropped := e.logs.counts.read()
		return sent + dropped
	})
	assert.Equal(t, int64(1), settled, "the paused record settled before Start returned")
	assert.Equal(t, []string{"paused"}, logs.ids())
}

// An AuditRecord paused after it picked the stopped queue holds Start
// back: when Start returns, that record has counted, in the old lifecycle.
func TestStartWaitsForAnAuditRecordOnTheStoppedQueue(t *testing.T) {
	_, e := startLogTest(t, &memLogs{})
	require.NoError(t, Shutdown(context.Background()))
	free := pauseAuditRecord(t, "paused")
	dropped := heldBack(t, free, func() int64 {
		assert.NoError(t, Start(nil, "test", nil))
		_, d := e.logs.counts.read()
		return d
	})
	assert.Equal(t, int64(1), dropped, "the paused record counted before Start returned")
}

// partialResponse is an OTLP partial success: the collector rejected one
// record of the batch.
var partialResponse = &collogspb.ExportLogsServiceResponse{
	PartialSuccess: &collogspb.ExportLogsPartialSuccess{RejectedLogRecords: 1},
}

// partialLogs is a gRPC collector that answers every export with
// partialResponse.
type partialLogs struct {
	collogspb.UnimplementedLogsServiceServer
}

func (partialLogs) Export(context.Context, *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
	return partialResponse, nil
}

// A collector that rejects one record of three counts the whole batch as
// dropped: the OTLP log exporters (v0.20.0) return a partial success as an
// error, and keep the rejected count in a type of their internal package.
// When this test fails, count the accepted records as sent, and change the
// counters' descriptions and the docs.
func TestAPartialSuccessCountsTheWholeBatchAsDropped(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	collogspb.RegisterLogsServiceServer(srv, partialLogs{})
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Stop()
		if err := <-served; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("grpc collector: %v", err)
		}
	})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		body, err := proto.Marshal(partialResponse)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(body)
	}))
	t.Cleanup(hs.Close)

	for _, cfg := range []*appconfig.OTLPExport{
		{Protocol: appconfig.OTLPProtocolGRPC, Host: ln.Addr().String()},
		{Protocol: appconfig.OTLPProtocolHTTP, Host: hs.Listener.Addr().String()},
	} {
		t.Run(cfg.Protocol, func(t *testing.T) {
			cfg.Insecure, cfg.Timeout, cfg.Interval = true, 5*time.Second, time.Hour
			exp, err := newLogExporter(context.Background(), cfg)
			require.NoError(t, err)
			q := newRecordQueue(exp, logQueueSize, cfg.Timeout)
			lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(q))
			t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })
			for i := range 3 {
				lp.Logger("test").Emit(context.Background(), auditRecord(AuditEntry{ID: fmt.Sprint(i), Success: true}))
			}
			require.NoError(t, q.ForceFlush(context.Background()))
			sent, dropped := q.counts.read()
			assert.Equal(t, int64(0), sent)
			assert.Equal(t, int64(3), dropped)
		})
	}
}
