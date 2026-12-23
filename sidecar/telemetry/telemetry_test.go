package telemetry

import (
	"net/http"
	"testing"
)

// A grpc call's trace context is its one traceparent and its tracestate
// values. Two traceparent headers make it invalid (W3C): none is kept.
func TestCallerTraceContextIgnoresADuplicateTraceParent(t *testing.T) {
	const one = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	const two = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

	h := http.Header{}
	h.Add("Traceparent", one)
	h.Add("Tracestate", "congo=t61rcWkgMzE")
	h.Add("Tracestate", "rojo=00f067aa0ba902b7")
	if got, want := CallerTraceContext(h), (TraceContext{Parent: one, State: "congo=t61rcWkgMzE,rojo=00f067aa0ba902b7"}); got != want {
		t.Errorf("one traceparent: %+v, want %+v", got, want)
	}
	h.Add("Traceparent", two)
	if got := CallerTraceContext(h); got != (TraceContext{}) {
		t.Errorf("two traceparent headers: %+v, want none", got)
	}
	if got := CallerTraceContext(http.Header{}); got != (TraceContext{}) {
		t.Errorf("no traceparent: %+v, want none", got)
	}
}
