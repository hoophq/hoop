package telemetry

import (
	"context"
	"sync"
	"time"

	"github.com/hoophq/hoop/gateway/appconfig"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"google.golang.org/grpc/credentials"
)

// Audit log record vocabulary. The record names the change and who made
// it; nothing else of the row leaves the process.
const (
	// AuditEventName is the record's event name; its body is auditBody.
	AuditEventName = "hoop.gateway.audit"
	auditBody      = "security_audit"

	attrAuditID           = "hoop.audit.id"
	attrAuditResourceType = "hoop.audit.resource_type"
	attrAuditAction       = "hoop.audit.action"
	attrActorSubject      = "hoop.actor.subject"
)

// Audit outcomes, from the row's outcome.
const (
	AuditSuccess = "success"
	AuditFailure = "failure"
)

// Queue bounds. Fixed, as in the sidecar: the HOOP_OTEL_* settings do not
// tune them.
const (
	// logQueueSize is how many records wait for the collector. Past it the
	// oldest goes.
	logQueueSize = 2048
	// logBatchSize is how many records one export request carries.
	logBatchSize = 512
	// logBatchInterval is how long a partial batch waits for company
	// before it goes alone.
	logBatchInterval = time.Second
)

// AuditEntry is one row of private.security_audit_log as the collector sees
// it. The fields are all a record carries: the actor's email and name, the
// client IP, the raw path, the request payload and the error text have no
// field here, so they cannot be sent.
type AuditEntry struct {
	// ID is the row's id: a gap on the collector is found in the database.
	ID   string
	Time time.Time
	// OrgID and ActorSubject are the row's org and actor subject. The
	// subject is the one the gateway stores: with local login, and often
	// with SAML, it is the user's email.
	OrgID, ActorSubject string
	// ResourceType and Action are what the row says changed.
	ResourceType, Action string
	// Method and Status are the request's; Route is its template, empty
	// when no route matched.
	Method, Route string
	Status        int
	Success       bool
}

// AuditRecord sends a as one log record, when audit log records are on.
// Call it after the row is written: the database is the record of truth,
// and the collector gets a subset of it. It never waits on the collector:
// a collector that is down costs dropped records, counted, and nothing
// else. After Shutdown took the exporter out, AuditRecord counts the record
// as dropped in the stopped exporter's counts. That count reaches the collector only
// when the record comes before the final metrics collection; Shutdown does
// not wait for the audit writers, so a row written after that collection
// is not counted by this process.
func AuditRecord(a AuditEntry) {
	// Held to the emit: see auditMu.
	auditMu.RLock()
	defer auditMu.RUnlock()
	e, late := current.Load(), false
	if e == nil {
		e, late = stopped, true
	}
	if e == nil || e.logger == nil {
		return
	}
	if afterAuditPick != nil {
		afterAuditPick()
	}
	if late {
		// sdk/log (v1.47.0) drops a record emitted after its provider's
		// Shutdown started, before a processor sees it. Count it here.
		e.logs.counts.refuse()
		return
	}
	e.logger.Emit(context.Background(), auditRecord(a))
}

func auditRecord(a AuditEntry) otellog.Record {
	var r otellog.Record
	r.SetTimestamp(a.Time)
	r.SetEventName(AuditEventName)
	r.SetBody(attribute.StringValue(auditBody))
	outcome := AuditSuccess
	r.SetSeverity(otellog.SeverityInfo)
	r.SetSeverityText("INFO")
	if !a.Success {
		outcome = AuditFailure
		r.SetSeverity(otellog.SeverityWarn)
		r.SetSeverityText("WARN")
	}
	attrs := make([]attribute.KeyValue, 0, 9)
	str := func(k, v string) {
		if v != "" {
			attrs = append(attrs, attribute.String(k, v))
		}
	}
	str(attrAuditID, a.ID)
	str(attrAuditResourceType, a.ResourceType)
	str(attrAuditAction, a.Action)
	str(attrMethod, a.Method)
	str(attrRoute, a.Route)
	if a.Status != 0 {
		attrs = append(attrs, attribute.Int(attrStatusCode, a.Status))
	}
	attrs = append(attrs, attribute.String(attrOutcome, outcome))
	str(attrOrgID, a.OrgID)
	str(attrActorSubject, a.ActorSubject)
	r.AddAttributes(attrs...)
	return r
}

// observeQueue registers the counters an operator reads to tell a gap the
// gateway made from one the collector made: records the collector
// accepted, and records the gateway dropped. A batch the collector accepts
// in part counts whole as dropped: see export.
func observeQueue(m metric.Meter, q *recordQueue) error {
	sent, err := m.Int64ObservableCounter("hoop.gateway.audit.records.sent",
		metric.WithDescription("Audit log records the collector accepted, in batches it accepted in full."),
		metric.WithUnit("{record}"))
	if err != nil {
		return err
	}
	dropped, err := m.Int64ObservableCounter("hoop.gateway.audit.records.dropped",
		metric.WithDescription("Audit log records not counted as sent: the queue was full, the export failed, "+
			"the collector rejected part of the batch, or the gateway stopped first."),
		metric.WithUnit("{record}"))
	if err != nil {
		return err
	}
	_, err = m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s, d := q.counts.read()
		o.ObserveInt64(sent, s)
		o.ObserveInt64(dropped, d)
		return nil
	}, sent, dropped)
	return err
}

// recordQueue is the log processor between the SDK logger and the OTLP
// exporter: a bounded queue that drops the oldest record when full and
// counts every record it does not deliver, drained by one goroutine that
// exports in batches. It is the sidecar's recordQueue
// (sidecar/telemetry/otlp/events.go), changed:
//   - the queue is a ring under one short-held lock, so the full check, the
//     eviction and the insert are one step against the worker's dequeue: a
//     record is dropped only when the ring is full;
//   - at shutdown intake stops, the drain runs within the shutdown
//     deadline, an export still in flight at the deadline is cancelled, and
//     what is left is counted as dropped before Shutdown returns, so the
//     last metrics export reads the final count.
//
// The SDK's BatchProcessor does the same work but keeps its drop count to
// itself (it logs a warning, through the SDK logger this package discards,
// and resets it).
type recordQueue struct {
	exp     sdklog.Exporter
	timeout time.Duration
	counts  queueCounts

	// mu guards the ring and closed. Once closed is set, no OnEmit adds a
	// record.
	mu         sync.Mutex
	ring       []sdklog.Record
	head, size int
	closed     bool
	// stopCtx is Shutdown's context, set before stop is closed. The worker
	// shuts the exporter down under it.
	stopCtx context.Context

	// runCtx is the parent of every export. It is cancelled at the
	// shutdown deadline, which cuts an export in flight, and when the
	// worker ends.
	runCtx    context.Context
	cancelRun context.CancelFunc
	// shutdownErr is the exporter's Shutdown error, written before done
	// is closed.
	shutdownErr error
	// atDeadline, when set, runs as Shutdown reaches its deadline, before
	// it settles the count. A test delays the settling with it.
	atDeadline func()

	notify chan struct{}
	flush  chan chan struct{}
	stop   chan struct{}
	done   chan struct{}
}

// queueCounts settles every record the queue took exactly once: sent or
// dropped. pending is what it took and has not settled yet. When Shutdown
// runs out of time, abandon counts pending as dropped and ignores every
// later settle, so the count is final when Shutdown returns. A batch in
// flight at that moment is counted as dropped, even if the collector gets
// it.
type queueCounts struct {
	mu                     sync.Mutex
	pending, sent, dropped int64
	abandoned              bool
}

func (c *queueCounts) take() {
	c.mu.Lock()
	c.pending++
	c.mu.Unlock()
}

func (c *queueCounts) settle(n int, sent bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.abandoned {
		return
	}
	c.pending -= int64(n)
	if sent {
		c.sent += int64(n)
	} else {
		c.dropped += int64(n)
	}
}

// refuse counts a record the queue never took: one emitted after Shutdown
// stopped intake. It counts after abandon too: a refusal before the final
// metrics collection is in the last metrics export; a later one is not.
func (c *queueCounts) refuse() {
	c.mu.Lock()
	c.dropped++
	c.mu.Unlock()
}

func (c *queueCounts) abandon() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.abandoned {
		c.abandoned = true
		c.dropped += c.pending
		c.pending = 0
	}
}

func (c *queueCounts) read() (sent, dropped int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent, c.dropped
}

func newRecordQueue(exp sdklog.Exporter, size int, timeout time.Duration) *recordQueue {
	q := &recordQueue{
		exp:     exp,
		ring:    make([]sdklog.Record, size),
		timeout: timeout,
		notify:  make(chan struct{}, 1),
		flush:   make(chan chan struct{}),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	q.runCtx, q.cancelRun = context.WithCancel(context.Background())
	go q.run()
	return q
}

func (*recordQueue) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }

// OnEmit enqueues a copy of r without waiting. When the queue is full the
// oldest record goes, not the newest: the newest says what is happening
// now, and a collector that recovers wants the recent end. After Shutdown
// the record is counted as dropped. With sdk/log v1.47.0 that branch is only
// a guard: the provider stops emits before it shuts the queue down, and
// AuditRecord counts a late record itself.
func (q *recordQueue) OnEmit(_ context.Context, r *sdklog.Record) error {
	rec := r.Clone()
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		q.counts.refuse()
		return nil
	}
	if q.size == len(q.ring) {
		q.ring[q.head] = sdklog.Record{}
		q.head = (q.head + 1) % len(q.ring)
		q.size--
		q.counts.settle(1, false)
	}
	q.ring[(q.head+q.size)%len(q.ring)] = rec
	q.size++
	q.counts.take()
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
	return nil
}

// queued is how many records wait in the ring.
func (q *recordQueue) queued() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.size
}

// pop moves up to limit of the oldest records into batch.
func (q *recordQueue) pop(batch []sdklog.Record, limit int) []sdklog.Record {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.size > 0 && len(batch) < limit {
		batch = append(batch, q.ring[q.head])
		q.ring[q.head] = sdklog.Record{}
		q.head = (q.head + 1) % len(q.ring)
		q.size--
	}
	return batch
}

func (q *recordQueue) run() {
	defer close(q.done)
	batch := make([]sdklog.Record, 0, logBatchSize)
	for {
		if q.queued() == 0 {
			select {
			case <-q.notify:
			case reply := <-q.flush:
				q.exportAll(batch)
				close(reply)
			case <-q.stop:
				q.finish(batch)
				return
			}
			continue
		}
		// Collect company for the oldest record: up to a full batch, or
		// until the interval passes.
		timer := time.NewTimer(logBatchInterval)
	fill:
		for q.queued() < logBatchSize {
			select {
			case <-q.notify:
			case <-timer.C:
				break fill
			case reply := <-q.flush:
				q.exportAll(batch)
				close(reply)
				break fill
			case <-q.stop:
				timer.Stop()
				q.finish(batch)
				return
			}
		}
		timer.Stop()
		q.export(q.pop(batch[:0], logBatchSize))
	}
}

// exportAll exports what is queued, batch by batch.
func (q *recordQueue) exportAll(batch []sdklog.Record) {
	for {
		batch = q.pop(batch[:0], logBatchSize)
		if len(batch) == 0 {
			return
		}
		q.export(batch)
	}
}

// finish runs once intake has stopped: it exports what is queued until the
// shutdown deadline cancels runCtx, drops the rest, and shuts the exporter
// down. The exporter's Shutdown runs here, after the last export returned,
// so Shutdown never waits on an exporter lock an export holds.
func (q *recordQueue) finish(batch []sdklog.Record) {
	defer q.cancelRun()
	for {
		batch = q.pop(batch[:0], logBatchSize)
		if len(batch) == 0 {
			break
		}
		if q.runCtx.Err() != nil {
			q.counts.settle(len(batch), false)
			continue
		}
		q.export(batch)
	}
	q.shutdownErr = q.exp.Shutdown(q.stopCtx)
}

// export sends one batch, bounded by the export timeout and runCtx. A
// failed batch is dropped: a retry would hold newer records behind a
// collector that is down.
//
// A partial success, where the collector rejects some records of the
// batch, counts the whole batch as dropped. The OTLP log exporters
// (otlploggrpc and otlploghttp v0.23.0) return it as an error, and the
// rejected count is only in a type of their internal package. The count of
// accepted records is then low and the drop count high, never the reverse.
// TestAPartialSuccessCountsTheWholeBatchAsDropped fails when that changes.
func (q *recordQueue) export(batch []sdklog.Record) {
	if len(batch) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(q.runCtx, q.timeout)
	defer cancel()
	err := q.exp.Export(ctx, batch)
	q.counts.settle(len(batch), err == nil)
	if err != nil {
		otel.Handle(err)
	}
}

// ForceFlush exports what is queued and waits for it, bounded by ctx.
func (q *recordQueue) ForceFlush(ctx context.Context) error {
	reply := make(chan struct{})
	select {
	case q.flush <- reply:
	case <-q.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-reply:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown stops intake and lets the worker export what is queued and shut
// the exporter down, all within ctx. At ctx's deadline the export in
// flight is cancelled, every record not yet settled is counted as dropped,
// and Shutdown returns: the count is final before the last metrics export
// reads it, and nothing here waits past ctx. A batch cut at the deadline
// is counted as dropped even if the collector got it.
func (q *recordQueue) Shutdown(ctx context.Context) error {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return nil
	}
	q.closed = true
	q.stopCtx = ctx
	q.mu.Unlock()
	close(q.stop)

	select {
	case <-q.done:
		return q.shutdownErr
	case <-ctx.Done():
		select {
		case <-q.done:
			return q.shutdownErr
		default:
		}
		if q.atDeadline != nil {
			q.atDeadline()
		}
		// Cut the export in flight: it would hold the exporter, and its
		// lock, past the deadline. The worker then drops the rest and
		// shuts the exporter down on its own.
		q.cancelRun()
		q.counts.abandon()
		return &exportError{signal: "logs", class: "timeout"}
	}
}

// logExporter returns an exportError for every failure.
type logExporter struct {
	sdklog.Exporter
	rec *statusRecorder
}

func (l logExporter) Export(ctx context.Context, records []sdklog.Record) error {
	l.rec.reset()
	if err := l.Exporter.Export(ctx, records); err != nil {
		return &exportError{signal: "logs", class: classify(err, l.rec.status())}
	}
	return nil
}

func (l logExporter) ForceFlush(ctx context.Context) error {
	if err := l.Exporter.ForceFlush(ctx); err != nil {
		return &exportError{signal: "logs", class: classify(err, 0)}
	}
	return nil
}

func (l logExporter) Shutdown(ctx context.Context) error {
	if err := l.Exporter.Shutdown(ctx); err != nil {
		return &exportError{signal: "logs", class: classify(err, 0)}
	}
	return nil
}

// newLogExporter is the log exporter, with the transport, TLS and headers
// of the metrics and traces exporters. Every option the SDK would read
// from OTEL_* is set here, as for the other two.
func newLogExporter(ctx context.Context, cfg *appconfig.OTLPExport) (sdklog.Exporter, error) {
	tlsCfg, err := clientTLS(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Protocol == appconfig.OTLPProtocolHTTP {
		ep, err := cfg.EndpointURL("/v1/logs")
		if err != nil {
			return nil, err
		}
		client, rec := httpClient(tlsCfg, cfg.Timeout)
		opts := []otlploghttp.Option{
			otlploghttp.WithEndpointURL(ep),
			otlploghttp.WithHeaders(cfg.Headers),
			otlploghttp.WithTimeout(cfg.Timeout),
			otlploghttp.WithHTTPClient(client),
		}
		if cfg.Insecure {
			opts = append(opts, otlploghttp.WithInsecure())
		} else {
			opts = append(opts, otlploghttp.WithTLSClientConfig(tlsCfg))
		}
		exp, err := otlploghttp.New(ctx, opts...)
		if err != nil {
			return nil, err
		}
		return logExporter{Exporter: exp, rec: rec}, nil
	}
	ep, err := cfg.EndpointURL("")
	if err != nil {
		return nil, err
	}
	opts := []otlploggrpc.Option{
		otlploggrpc.WithEndpointURL(ep),
		otlploggrpc.WithHeaders(cfg.Headers),
		otlploggrpc.WithTimeout(cfg.Timeout),
	}
	if cfg.Insecure {
		opts = append(opts, otlploggrpc.WithInsecure())
	} else {
		opts = append(opts, otlploggrpc.WithTLSCredentials(credentials.NewTLS(tlsCfg)))
	}
	exp, err := otlploggrpc.New(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return logExporter{Exporter: exp}, nil
}
