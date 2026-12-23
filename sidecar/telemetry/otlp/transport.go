package otlp

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/hoophq/hoop/sidecar/telemetry"
)

// propagator is the W3C trace context, also installed as the global in New.
// Named here so Inject and HTTPTransport work the same before New runs
// and in a binary where another library swapped the global.
var propagator = propagation.TraceContext{}

// callerCarrier reads a caller's telemetry.TraceContext as the two headers
// the W3C propagator asks for, so extracting it copies no http.Header.
type callerCarrier telemetry.TraceContext

func (c callerCarrier) Get(key string) string {
	switch key {
	case "traceparent":
		return c.Parent
	case "tracestate":
		return c.State
	}
	return ""
}

func (callerCarrier) Set(string, string) {}

func (callerCarrier) Keys() []string { return []string{"traceparent", "tracestate"} }

// Inject writes traceparent for the span in ctx into h. Nothing is written
// when ctx carries no sampled span context, so a caller outside a trace
// (traces off, exchange not sampled, a caller that sent sampled=0) pays a
// context lookup and no header. tracestate is never written: the sidecar
// sets none of its own, and a caller's must not reach OPA, a model or the
// control plane.
func (*Exporter) Inject(ctx context.Context, h http.Header) {
	inject(ctx, h)
}

// outbound is the span context an outbound call carries, and false when
// there is none to send.
func outbound(ctx context.Context) (trace.SpanContext, bool) {
	sc := trace.SpanContextFromContext(ctx)
	return sc.WithTraceState(trace.TraceState{}), sc.IsValid() && sc.IsSampled()
}

func inject(ctx context.Context, h http.Header) {
	sc, ok := outbound(ctx)
	if !ok {
		return
	}
	propagator.Inject(trace.ContextWithSpanContext(ctx, sc), propagation.HeaderCarrier(h))
}

// HTTPTransport wraps base so every request carries the trace context of
// its own context. Hand-rolled rather than otelhttp: that package starts a
// client span per request and reads the global tracer provider, neither of
// which this module wants (package doc), and the whole job is one header.
// A nil base is http.DefaultTransport.
func HTTPTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return propagatingTransport{base: base}
}

type propagatingTransport struct {
	base http.RoundTripper
}

// RoundTrip injects into a clone: a RoundTripper must not modify the
// request it is given (net/http contract), and the caller may reuse it.
func (t propagatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if _, ok := outbound(ctx); !ok {
		return t.base.RoundTrip(req)
	}
	req = req.Clone(ctx)
	inject(ctx, req.Header)
	return t.base.RoundTrip(req)
}
