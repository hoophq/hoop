// Package telemetry pushes the gateway's own OpenTelemetry signals to an
// OTLP collector: sidecar handshakes, the session event ingest, the
// database pool and API latency per route, plus spans on the handshake and
// the ingest, and, when HOOP_OTEL_LOGS_EXPORTER=otlp, one log record per
// security audit log row. It is push only: nothing here serves a scrape
// endpoint.
//
// It is off unless HOOP_OTEL_EXPORTER_OTLP_ENDPOINT is set (appconfig). Off,
// every hook is one atomic load and a nil check.
//
// The SDK reads the standard OTEL_* variables by itself, and a platform can
// inject those into every pod. gateway.Run removes them from the process
// first (DropOTELEnv), so only the HOOP_OTEL_* settings shape the export.
//
// No global provider is set. The gateway links client libraries that read
// the global tracer and meter providers (gRPC, cloud SDKs), and their spans
// would then ride this exporter with this resource. The providers stay
// here. The SDK error handler is global by nature; it is rate-limited so a
// dead collector cannot flood the log.
package telemetry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/appconfig"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/credentials"
)

// SchemaVersion is the version of the vocabulary this package exports,
// carried as hoop.schema.version and in SchemaURL. An attribute or
// instrument added bumps the minor; one renamed or removed bumps the major,
// because a dashboard written against the old name goes dark.
const SchemaVersion = "1.1"

// SchemaURL names the vocabulary on the resource.
const SchemaURL = "https://hoop.dev/schemas/gateway-telemetry/" + SchemaVersion

// ServiceName is the service.name the gateway reports unless
// HOOP_OTEL_SERVICE_NAME overrides it.
const ServiceName = "hoop-gateway"

// scopeName names the meter, the tracer and the logger.
const scopeName = "github.com/hoophq/hoop/gateway"

// ShutdownTimeout bounds the final flush: a collector that is down must not
// hold the process past its termination grace period.
const ShutdownTimeout = 3 * time.Second

// durationBuckets are the bounds of every duration histogram here, in
// seconds: the OpenTelemetry HTTP server advice, plus 15 and 30 s, the
// sidecar's request timeout, so a handshake that waited on the database
// pool does not land in +Inf.
var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10, 15, 30}

// exporter is one started export: its providers and the instruments the
// hooks record into.
type exporter struct {
	mp *sdkmetric.MeterProvider
	// tp and tracer are nil when HOOP_OTEL_TRACES_SAMPLER is unset: the hooks
	// then start no span.
	tp     *sdktrace.TracerProvider
	tracer trace.Tracer
	// lp, logger and logs are nil unless HOOP_OTEL_LOGS_EXPORTER=otlp:
	// AuditRecord then sends nothing.
	lp     *sdklog.LoggerProvider
	logger otellog.Logger
	logs   *recordQueue

	handshakes        metric.Int64Counter
	handshakeDuration metric.Float64Histogram
	batches           metric.Int64Counter
	events            metric.Int64Counter
	batchDuration     metric.Float64Histogram
	httpDuration      metric.Float64Histogram
}

// current is the running export. Its writes and stopped's are under
// auditMu; the hooks in http.go load it without the lock, because they
// only record into the providers and keep no count.
var current atomic.Pointer[exporter]

// stopped is the exporter the last Shutdown took out of current, until the
// next Start clears it. Only AuditRecord reads it: sdk/log drops a record
// emitted after Shutdown started, so AuditRecord counts that record as
// dropped in the stopped exporter's counts. The count reaches the collector
// only if the record comes before the final metrics collection.
//
// auditMu fences the lifecycle for AuditRecord. AuditRecord holds it for
// reading from the load of current to the emit, so a Shutdown or a Start
// returns only after every call that picked the old exporter has counted
// into it. It is never taken with a queue lock held, and the flush runs
// outside it.
var (
	auditMu sync.RWMutex
	stopped *exporter
)

// afterAuditPick, when set, runs in AuditRecord after it picked the
// exporter. A test pauses the call with it. Nil in production.
var afterAuditPick func()

// onFatal registers flushOnFatal with the logger once per process.
var onFatal sync.Once

// Start builds the exporters cfg names and starts pushing. A nil cfg is
// export off, and Start does nothing else. Every Start ends the last
// lifecycle: AuditRecord no longer counts into a stopped queue. db is the
// pool the gauges read; nil registers none. On an error Start shuts down
// what it built and export stays off: the caller may run without it.
//
// It removes every OTEL_* variable first, whoever calls it, so no
// OpenTelemetry code here runs while one is set. gateway.Run already did,
// and logged the names; a second call finds none.
func Start(cfg *appconfig.OTLPExport, version string, db *sql.DB) error {
	auditMu.Lock()
	stopped = nil
	auditMu.Unlock()
	if _, err := DropOTELEnv(); err != nil {
		return fmt.Errorf("telemetry: removing OTEL_* from the environment: %w", err)
	}
	if cfg == nil {
		return nil
	}
	otel.SetErrorHandler(newRateLimitedHandler(30 * time.Second))
	// The SDK's internal logger prints whole URLs (a URL it cannot parse,
	// for one) to stderr. Nothing of it reaches the gateway log.
	otel.SetLogger(sdkLogger)
	ctx := context.Background()
	mexp, err := newMetricExporter(ctx, cfg)
	if err != nil {
		return fmt.Errorf("telemetry: metrics exporter: %w", err)
	}
	reader := sdkmetric.NewPeriodicReader(mexp, sdkmetric.WithInterval(cfg.Interval))
	var spans sdktrace.SpanProcessor
	if cfg.Sampler != "" {
		texp, err := newTraceExporter(ctx, cfg)
		if err != nil {
			_ = reader.Shutdown(ctx)
			return fmt.Errorf("telemetry: traces exporter: %w", err)
		}
		spans = sdktrace.NewBatchSpanProcessor(texp)
	}
	var logs *recordQueue
	if cfg.Logs {
		lexp, err := newLogExporter(ctx, cfg)
		if err != nil {
			_ = reader.Shutdown(ctx)
			if spans != nil {
				_ = spans.Shutdown(ctx)
			}
			return fmt.Errorf("telemetry: logs exporter: %w", err)
		}
		logs = newRecordQueue(lexp, logQueueSize, cfg.Timeout)
	}
	e, err := newExporter(buildResource(cfg, version), reader, spans, logs, sampler(cfg), db)
	if err != nil {
		return err
	}
	auditMu.Lock()
	current.Store(e)
	auditMu.Unlock()
	// A startup error after this point exits through log.Fatal, not a
	// signal. The signals recorded until then go out first.
	onFatal.Do(func() { log.OnFatal(flushOnFatal) })
	// The host only: an endpoint path can carry a vendor key, the reason
	// appconfig keeps the endpoint out of its warnings.
	log.Infof("telemetry enabled, host=%s, protocol=%s, interval=%s, traces=%v, logs=%v",
		cfg.Host, cfg.Protocol, cfg.Interval, cfg.Sampler != "", cfg.Logs)
	return nil
}

// newExporter builds the providers over reader, spans and logs, the seam a
// test fills with an in-memory reader, span recorder and log exporter. A
// nil spans starts no span; a nil logs sends no log record.
func newExporter(res *resource.Resource, reader sdkmetric.Reader, spans sdktrace.SpanProcessor,
	logs *recordQueue, sampler sdktrace.Sampler, db *sql.DB) (*exporter, error) {
	e := &exporter{mp: sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(reader))}
	if spans != nil {
		e.tp = sdktrace.NewTracerProvider(
			sdktrace.WithResource(res),
			sdktrace.WithSampler(sampler),
			sdktrace.WithSpanProcessor(spans),
		)
		e.tracer = e.tp.Tracer(scopeName)
	}
	if logs != nil {
		// The limits are the SDK defaults, set so that no
		// OTEL_LOGRECORD_* variable can change them.
		e.lp = sdklog.NewLoggerProvider(
			sdklog.WithResource(res),
			sdklog.WithProcessor(logs),
			sdklog.WithAttributeCountLimit(128),
			sdklog.WithAttributeValueLengthLimit(-1),
		)
		e.logger = e.lp.Logger(scopeName)
		e.logs = logs
	}
	err := e.buildInstruments(e.mp.Meter(scopeName), db)
	if err != nil {
		_ = e.shutdown(context.Background())
		return nil, fmt.Errorf("telemetry: instruments: %w", err)
	}
	return e, nil
}

func (e *exporter) buildInstruments(m metric.Meter, db *sql.DB) error {
	var errs []error
	collect := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	buckets := metric.WithExplicitBucketBoundaries(durationBuckets...)
	var err error
	e.handshakes, err = m.Int64Counter("hoop.gateway.sidecar.handshakes",
		metric.WithDescription("Sidecar handshakes answered, by outcome."), metric.WithUnit("{handshake}"))
	collect(err)
	e.handshakeDuration, err = m.Float64Histogram("hoop.gateway.sidecar.handshake.duration",
		metric.WithDescription("Time to answer one sidecar handshake."), metric.WithUnit("s"), buckets)
	collect(err)
	e.batches, err = m.Int64Counter("hoop.gateway.session_events.batches",
		metric.WithDescription("Session event batches sidecars sent, by outcome."), metric.WithUnit("{batch}"))
	collect(err)
	e.events, err = m.Int64Counter("hoop.gateway.session_events.events",
		metric.WithDescription("Session events in the batches that were read, by outcome."), metric.WithUnit("{event}"))
	collect(err)
	e.batchDuration, err = m.Float64Histogram("hoop.gateway.session_events.batch.duration",
		metric.WithDescription("Time to answer one session event batch."), metric.WithUnit("s"), buckets)
	collect(err)
	e.httpDuration, err = m.Float64Histogram("http.server.request.duration",
		metric.WithDescription("Duration of HTTP server requests."), metric.WithUnit("s"), buckets)
	collect(err)
	if db != nil {
		collect(observePool(m, db))
	}
	if e.logs != nil {
		collect(observeQueue(m, e.logs))
	}
	return errors.Join(errs...)
}

// observePool registers the gauges sql.DBStats feeds, read on every
// collection. Waits are cumulative, so they are counters: a rate of
// hoop.gateway.db.connections.waits above zero is a pool too small for the
// load.
func observePool(m metric.Meter, db *sql.DB) error {
	conn := metric.WithUnit("{connection}")
	open, err1 := m.Int64ObservableGauge("hoop.gateway.db.connections.open",
		metric.WithDescription("Connections open, in use and idle."), conn)
	inUse, err2 := m.Int64ObservableGauge("hoop.gateway.db.connections.in_use",
		metric.WithDescription("Connections running a query."), conn)
	idle, err3 := m.Int64ObservableGauge("hoop.gateway.db.connections.idle",
		metric.WithDescription("Connections open and unused."), conn)
	maxOpen, err4 := m.Int64ObservableGauge("hoop.gateway.db.connections.max",
		metric.WithDescription("The pool cap, POSTGRES_MAX_OPEN_CONNS."), conn)
	waits, err5 := m.Int64ObservableCounter("hoop.gateway.db.connections.waits",
		metric.WithDescription("Queries that waited for a free connection."), metric.WithUnit("{wait}"))
	waited, err6 := m.Float64ObservableCounter("hoop.gateway.db.connections.wait_duration",
		metric.WithDescription("Total time queries waited for a free connection."), metric.WithUnit("s"))
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		return err
	}
	_, err := m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := db.Stats()
		o.ObserveInt64(open, int64(s.OpenConnections))
		o.ObserveInt64(inUse, int64(s.InUse))
		o.ObserveInt64(idle, int64(s.Idle))
		o.ObserveInt64(maxOpen, int64(s.MaxOpenConnections))
		o.ObserveInt64(waits, s.WaitCount)
		o.ObserveFloat64(waited, s.WaitDuration.Seconds())
		return nil
	}, open, inUse, idle, maxOpen, waits, waited)
	return err
}

// Shutdown flushes and stops the export, bounded by ctx. The hooks go back
// to doing nothing first, so a request in flight does not record into a
// provider that is shutting down; AuditRecord goes to stopped instead.
// Safe to call when export never started, and a second call changes
// nothing. Its error is the bounded description of describe, never an
// exporter's text, so a caller may log it.
func Shutdown(ctx context.Context) error {
	auditMu.Lock()
	e := current.Load()
	if e == nil {
		auditMu.Unlock()
		return nil
	}
	stopped = e
	current.Store(nil)
	auditMu.Unlock()
	if err := e.shutdown(ctx); err != nil {
		return errors.New(describe(err))
	}
	return nil
}

// flushOnFatal is Shutdown for a log.Fatal exit, with the signal path's bound.
func flushOnFatal() {
	ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()
	if err := Shutdown(ctx); err != nil {
		log.Warnf("telemetry shutdown reported an error: %v", err)
	}
}

// shutdown stops the logs first, then the traces, then the metrics: the
// last metrics export then carries the final count of dropped records.
// ctx's time is split in equal shares, one per signal, and each of logs and
// traces must end by the close of its own share, so a collector that is
// down cannot spend the last metrics export's time. A signal that ends
// early leaves its time to the next.
//
// The logs run synchronously: the only log processor is recordQueue, whose
// Shutdown returns by its ctx and settles the dropped count before it
// returns. Running it through within could move on to the metrics before
// that count is final. The traces and the metrics run through within, so
// no step waits past its share even when the SDK under it does.
func (e *exporter) shutdown(ctx context.Context) error {
	type step struct {
		name string
		stop func(context.Context) error
		// sync is a stop that returns by its ctx and must finish its
		// bookkeeping before the next step.
		sync bool
	}
	var steps []step
	if e.lp != nil {
		steps = append(steps, step{"logs", e.lp.Shutdown, true})
	}
	if e.tp != nil {
		steps = append(steps, step{"traces", e.tp.Shutdown, false})
	}
	steps = append(steps, step{"metrics", e.mp.Shutdown, false})

	var errs []error
	start := time.Now()
	deadline, bounded := ctx.Deadline()
	for i, s := range steps {
		sctx, cancel := ctx, context.CancelFunc(func() {})
		if bounded && i < len(steps)-1 {
			share := deadline.Sub(start) * time.Duration(i+1) / time.Duration(len(steps))
			sctx, cancel = context.WithDeadline(ctx, start.Add(share))
		}
		var err error
		if s.sync {
			err = s.stop(sctx)
		} else {
			err = within(sctx, s.name, s.stop)
		}
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.name, err))
		}
	}
	return errors.Join(errs...)
}

// within runs stop under ctx and returns when it does or when ctx ends,
// whichever comes first. An SDK shutdown that waits on a lock an export
// holds then cannot hold the caller past ctx; it finishes on its own. A
// cut shutdown is a timeout of signal, in describe's vocabulary.
func within(ctx context.Context, signal string, stop func(context.Context) error) error {
	done := make(chan error, 1)
	go func() { done <- stop(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		select {
		case err := <-done:
			return err
		default:
		}
		return &exportError{signal: signal, class: "timeout"}
	}
}

// buildResource is the resource every signal carries. The SDK's default
// resource is merged by hand rather than through resource.Merge, which
// refuses two schema URLs; ours must win. Later keys override earlier
// ones, and HOOP_OTEL_SERVICE_NAME beats service.name in
// HOOP_OTEL_RESOURCE_ATTRIBUTES, as the OpenTelemetry spec says for the
// standard names.
//
// resource.Default() reads OTEL_RESOURCE_ATTRIBUTES and OTEL_SERVICE_NAME,
// once per process. Start removed every OTEL_* before it gets here, so it
// adds only the SDK attributes and a service.name overridden below.
func buildResource(cfg *appconfig.OTLPExport, version string) *resource.Resource {
	attrs := resource.Default().Attributes()
	attrs = append(attrs,
		attribute.String("service.name", ServiceName),
		attribute.String("service.version", version),
		attribute.String("service.instance.id", uuid.NewString()),
		attribute.String("hoop.schema.version", SchemaVersion),
	)
	if host, err := os.Hostname(); err == nil && host != "" {
		attrs = append(attrs, attribute.String("host.name", host))
	}
	for k, v := range cfg.Resource {
		attrs = append(attrs, attribute.String(k, v))
	}
	if cfg.ServiceName != "" {
		attrs = append(attrs, attribute.String("service.name", cfg.ServiceName))
	}
	return resource.NewWithAttributes(SchemaURL, attrs...)
}

// sampler maps HOOP_OTEL_TRACES_SAMPLER, which appconfig validated.
func sampler(cfg *appconfig.OTLPExport) sdktrace.Sampler {
	switch cfg.Sampler {
	case "always_on":
		return sdktrace.AlwaysSample()
	case "always_off":
		return sdktrace.NeverSample()
	case "traceidratio":
		return sdktrace.TraceIDRatioBased(cfg.SamplerArg)
	case "parentbased_always_off":
		return sdktrace.ParentBased(sdktrace.NeverSample())
	case "parentbased_traceidratio":
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SamplerArg))
	default:
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	}
}

// clientTLS is the TLS config of a secure export: the pinned CA, else the
// host trust store. Nil for an insecure one.
func clientTLS(cfg *appconfig.OTLPExport) (*tls.Config, error) {
	if cfg.Insecure {
		return nil, nil
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile == "" {
		return tlsCfg, nil
	}
	pem, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE %q: no certificate found", cfg.CAFile)
	}
	tlsCfg.RootCAs = pool
	return tlsCfg, nil
}

// httpClient is the OTLP/HTTP exporters' client: the TLS choice made here,
// and a recorder that keeps the status of the last answer, so a failed
// export can name it without its text. The SDK ignores WithTimeout once it
// is handed a client, so the client carries HOOP_OTEL_EXPORTER_OTLP_TIMEOUT.
func httpClient(tlsCfg *tls.Config, timeout time.Duration) (*http.Client, *statusRecorder) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = tlsCfg
	rec := &statusRecorder{next: t}
	return &http.Client{Transport: rec, Timeout: timeout}, rec
}

func newMetricExporter(ctx context.Context, cfg *appconfig.OTLPExport) (sdkmetric.Exporter, error) {
	tlsCfg, err := clientTLS(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Protocol == appconfig.OTLPProtocolHTTP {
		ep, err := cfg.EndpointURL("/v1/metrics")
		if err != nil {
			return nil, err
		}
		client, rec := httpClient(tlsCfg, cfg.Timeout)
		opts := []otlpmetrichttp.Option{
			otlpmetrichttp.WithEndpointURL(ep),
			otlpmetrichttp.WithHeaders(cfg.Headers),
			otlpmetrichttp.WithTimeout(cfg.Timeout),
			otlpmetrichttp.WithHTTPClient(client),
		}
		if cfg.Insecure {
			opts = append(opts, otlpmetrichttp.WithInsecure())
		} else {
			opts = append(opts, otlpmetrichttp.WithTLSClientConfig(tlsCfg))
		}
		exp, err := otlpmetrichttp.New(ctx, opts...)
		if err != nil {
			return nil, err
		}
		return metricExporter{Exporter: exp, rec: rec}, nil
	}
	ep, err := cfg.EndpointURL("")
	if err != nil {
		return nil, err
	}
	opts := []otlpmetricgrpc.Option{
		otlpmetricgrpc.WithEndpointURL(ep),
		otlpmetricgrpc.WithHeaders(cfg.Headers),
		otlpmetricgrpc.WithTimeout(cfg.Timeout),
	}
	if cfg.Insecure {
		opts = append(opts, otlpmetricgrpc.WithInsecure())
	} else {
		opts = append(opts, otlpmetricgrpc.WithTLSCredentials(credentials.NewTLS(tlsCfg)))
	}
	exp, err := otlpmetricgrpc.New(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return metricExporter{Exporter: exp}, nil
}

func newTraceExporter(ctx context.Context, cfg *appconfig.OTLPExport) (sdktrace.SpanExporter, error) {
	tlsCfg, err := clientTLS(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Protocol == appconfig.OTLPProtocolHTTP {
		ep, err := cfg.EndpointURL("/v1/traces")
		if err != nil {
			return nil, err
		}
		client, rec := httpClient(tlsCfg, cfg.Timeout)
		// No SDK retry: a failed batch is dropped, as for the logs. From
		// v1.48.0 the exporter retries a refused connection until the batch
		// processor's export timeout (30s), which holds newer spans behind a
		// collector that is down and keeps the failure from the error handler
		// at Shutdown.
		opts := []otlptracehttp.Option{
			otlptracehttp.WithEndpointURL(ep),
			otlptracehttp.WithHeaders(cfg.Headers),
			otlptracehttp.WithTimeout(cfg.Timeout),
			otlptracehttp.WithHTTPClient(client),
			otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
		}
		if cfg.Insecure {
			opts = append(opts, otlptracehttp.WithInsecure())
		} else {
			opts = append(opts, otlptracehttp.WithTLSClientConfig(tlsCfg))
		}
		exp, err := otlptracehttp.New(ctx, opts...)
		if err != nil {
			return nil, err
		}
		return spanExporter{SpanExporter: exp, rec: rec}, nil
	}
	ep, err := cfg.EndpointURL("")
	if err != nil {
		return nil, err
	}
	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpointURL(ep),
		otlptracegrpc.WithHeaders(cfg.Headers),
		otlptracegrpc.WithTimeout(cfg.Timeout),
	}
	if cfg.Insecure {
		opts = append(opts, otlptracegrpc.WithInsecure())
	} else {
		opts = append(opts, otlptracegrpc.WithTLSCredentials(credentials.NewTLS(tlsCfg)))
	}
	exp, err := otlptracegrpc.New(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return spanExporter{SpanExporter: exp}, nil
}

// warnf is where the error handler writes; a test captures it.
var warnf = log.Warnf

// rateLimitedHandler is the SDK's error handler. It never prints an error's
// text, which can hold the endpoint URL or a collector's answer: only the
// bounded description of describe. Export failures arrive once per
// interval per signal while a collector is down; one log line per distinct
// description per window keeps the gateway's log readable.
type rateLimitedHandler struct {
	window time.Duration
	mu     sync.Mutex
	last   map[string]time.Time
}

func newRateLimitedHandler(window time.Duration) *rateLimitedHandler {
	return &rateLimitedHandler{window: window, last: make(map[string]time.Time)}
}

func (h *rateLimitedHandler) Handle(err error) {
	if err == nil {
		return
	}
	msg := describe(err)
	now := time.Now()
	h.mu.Lock()
	if t, ok := h.last[msg]; ok && now.Sub(t) < h.window {
		h.mu.Unlock()
		return
	}
	h.last[msg] = now
	h.mu.Unlock()
	warnf("telemetry: %s; the collector has the details", msg)
}
