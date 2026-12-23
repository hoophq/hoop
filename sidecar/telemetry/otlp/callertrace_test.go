package otlp

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/telemetry"
)

// W3C example values: a sampled caller, the same caller unsampled, and a
// second sampled caller on another trace.
const (
	callerTrace     = "0af7651916cd43dd8448eb211c80319c"
	callerSpan      = "b7ad6b7169203331"
	callerSampled   = "00-" + callerTrace + "-" + callerSpan + "-01"
	callerUnsampled = "00-" + callerTrace + "-" + callerSpan + "-00"
	otherTrace      = "4bf92f3577b34da6a3ce929d0e0e4736"
	otherSpan       = "00f067aa0ba902b7"
	otherSampled    = "00-" + otherTrace + "-" + otherSpan + "-01"
	callerState     = "congo=t61rcWkgMzE"
)

func callerConfig(endpoint string, ratio float64, on bool) *telemetry.Config {
	cfg := httpConfig(endpoint)
	cfg.Traces = &telemetry.TracesConfig{SampleRatio: ratio, CallerContext: on}
	return cfg
}

func spansByName(spans []*tracepb.Span) map[string][]*tracepb.Span {
	out := map[string][]*tracepb.Span{}
	for _, s := range spans {
		out[s.Name] = append(out[s.Name], s)
	}
	return out
}

func hexID(b []byte) string { return hex.EncodeToString(b) }

// gRPC: the RPC span is the caller's child, tracestate included, and the
// statement and stage spans nest under it as before. The ratio is so low
// that no root span would be sampled: the caller's flag decides.
func TestCallerContextParentsTheRPCSpan(t *testing.T) {
	rcv := newReceiver(t)
	exp := mustNew(t, callerConfig(rcv.srv.URL, 1e-12, true))
	lane := exp.Lane("api", "grpc")

	ctx, endExchange := lane.BeginExchange(context.Background(), telemetry.ExchangeRPC,
		telemetry.TraceContext{Parent: callerSampled, State: callerState})
	stmtCtx, endStatement := lane.BeginStatement(ctx, inspect.Statement{Protocol: inspect.GRPC, Direction: inspect.FromClient,
		HTTP: &inspect.HTTPDetail{Method: "POST", Path: "/users.v1.Users/Get"}})
	stageCtx, endStage := lane.BeginStage(stmtCtx, telemetry.StagePolicy, telemetry.EngineOPA)
	toOPA := http.Header{}
	exp.Inject(stageCtx, toOPA)
	endStage(telemetry.OutcomeAllow, nil)
	endStatement(telemetry.Verdict{})
	endExchange(nil)
	shutdown(t, exp)

	by := spansByName(rcv.spans())
	if len(by["hoop.rpc"]) != 1 || len(by["hoop.statement"]) != 1 || len(by["policy"]) != 1 {
		t.Fatalf("spans = %v, want hoop.rpc, hoop.statement, policy", spanNames(rcv.spans()))
	}
	rpc, stmt, policy := by["hoop.rpc"][0], by["hoop.statement"][0], by["policy"][0]
	for _, s := range []*tracepb.Span{rpc, stmt, policy} {
		if got := hexID(s.TraceId); got != callerTrace {
			t.Errorf("%s trace = %s, want the caller's %s", s.Name, got, callerTrace)
		}
	}
	if got := hexID(rpc.ParentSpanId); got != callerSpan {
		t.Errorf("hoop.rpc parent = %s, want the caller's span %s", got, callerSpan)
	}
	if rpc.TraceState != callerState {
		t.Errorf("hoop.rpc tracestate = %q, want %q", rpc.TraceState, callerState)
	}
	if string(stmt.ParentSpanId) != string(rpc.SpanId) || string(policy.ParentSpanId) != string(stmt.SpanId) {
		t.Error("statement and stage do not nest under the RPC span")
	}
	if want := "00-" + callerTrace + "-" + hexID(policy.SpanId) + "-01"; toOPA.Get("traceparent") != want {
		t.Errorf("OPA traceparent = %q, want the stage's %q", toOPA.Get("traceparent"), want)
	}
	if got := toOPA.Get("tracestate"); got != "" {
		t.Errorf("OPA tracestate = %q, want none: the caller's stays off the sidecar's own calls", got)
	}
}

// HTTP: one connection serves requests from two traces. Each request's
// statement span joins its own caller's trace and links to the session
// span; a response, which carries no trace context, stays under the session.
func TestCallerContextParentsEachHTTPStatement(t *testing.T) {
	rcv := newReceiver(t)
	exp := mustNew(t, callerConfig(rcv.srv.URL, 1, true))
	lane := exp.Lane("web", "http")

	sessCtx, endSession := lane.BeginExchange(context.Background(), telemetry.ExchangeSession, telemetry.TraceContext{})
	for _, parent := range []string{callerSampled, otherSampled} {
		ctx, end := lane.BeginStatement(sessCtx, inspect.Statement{Protocol: inspect.HTTP, Direction: inspect.FromClient,
			HTTP: &inspect.HTTPDetail{Method: "GET", Path: "/users", TraceParent: parent}})
		_, endStage := lane.BeginStage(ctx, telemetry.StagePolicy, telemetry.EngineRules)
		endStage(telemetry.OutcomeAllow, nil)
		end(telemetry.Verdict{})
	}
	_, endResponse := lane.BeginStatement(sessCtx, inspect.Statement{Protocol: inspect.HTTP, Direction: inspect.FromServer,
		HTTP: &inspect.HTTPDetail{StatusCode: 200}})
	endResponse(telemetry.Verdict{})
	endSession(nil)
	shutdown(t, exp)

	by := spansByName(rcv.spans())
	if len(by["hoop.session"]) != 1 || len(by["hoop.statement"]) != 3 || len(by["policy"]) != 2 {
		t.Fatalf("spans = %v", spanNames(rcv.spans()))
	}
	session := by["hoop.session"][0]
	if hexID(session.TraceId) == callerTrace || hexID(session.TraceId) == otherTrace {
		t.Error("the session span joined a request's trace; it belongs to the connection")
	}
	parents := map[string]string{}
	for _, s := range by["hoop.statement"] {
		if s.ParentSpanId != nil && string(s.ParentSpanId) == string(session.SpanId) {
			if len(s.Links) != 0 {
				t.Errorf("the response statement links %d spans, want none", len(s.Links))
			}
			continue
		}
		parents[hexID(s.TraceId)] = hexID(s.ParentSpanId)
		if len(s.Links) != 1 || string(s.Links[0].SpanId) != string(session.SpanId) ||
			string(s.Links[0].TraceId) != string(session.TraceId) {
			t.Errorf("statement in trace %s links %v, want the session span", hexID(s.TraceId), s.Links)
		}
	}
	if parents[callerTrace] != callerSpan || parents[otherTrace] != otherSpan {
		t.Errorf("request statements' trace -> parent = %v, want each caller's", parents)
	}
	for _, p := range by["policy"] {
		if id := hexID(p.TraceId); id != callerTrace && id != otherTrace {
			t.Errorf("a policy stage is in trace %s, not its request's", id)
		}
	}
}

// An unsampled caller is followed too: no span opens, the stage under it
// opens none, and the statement is still counted. Its trace stays off the
// audit log record and off the sidecar's own outbound calls.
func TestAnUnsampledCallerOpensNoSpan(t *testing.T) {
	rcv := newReceiver(t)
	cfg := callerConfig(rcv.srv.URL, 1, true)
	cfg.Events = &telemetry.EventsConfig{Enabled: true}
	exp := mustNew(t, cfg)
	rpcLane, httpLane := exp.Lane("api", "grpc"), exp.Lane("web", "http")
	unsampled := telemetry.TraceContext{Parent: callerUnsampled}

	ctx, endExchange := rpcLane.BeginExchange(context.Background(), telemetry.ExchangeRPC, unsampled)
	if sc := trace.SpanContextFromContext(ctx); sc.TraceID().String() != callerTrace || sc.IsSampled() {
		t.Errorf("the RPC context carries %+v, want the caller's unsampled trace", sc)
	}
	stmtCtx, endStatement := rpcLane.BeginStatement(ctx, inspect.Statement{Direction: inspect.FromClient})
	stageCtx, endStage := rpcLane.BeginStage(stmtCtx, telemetry.StagePolicy, telemetry.EngineRules)
	toOPA := http.Header{}
	exp.Inject(stageCtx, toOPA)
	if len(toOPA) != 0 {
		t.Errorf("Inject under an unsampled caller wrote %v", toOPA)
	}
	var viaTransport http.Header
	tr := HTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		viaTransport = r.Header
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	}))
	outReq, _ := http.NewRequestWithContext(stageCtx, http.MethodPost, "http://opa.invalid/", nil)
	if _, err := tr.RoundTrip(outReq); err != nil {
		t.Fatal(err)
	}
	if viaTransport.Get("traceparent") != "" {
		t.Errorf("HTTPTransport under an unsampled caller sent traceparent %q", viaTransport.Get("traceparent"))
	}
	if err := exp.AuditSink(audit.SinkOptions{}).Write(stageCtx, audit.Event{Kind: audit.KindStatement, Allowed: true}); err != nil {
		t.Fatal(err)
	}
	endStage(telemetry.OutcomeAllow, nil)
	endStatement(telemetry.Verdict{})
	endExchange(nil)

	sessCtx, endSession := httpLane.BeginExchange(context.Background(), telemetry.ExchangeSession, telemetry.TraceContext{})
	stmtCtx, endStatement = httpLane.BeginStatement(sessCtx, inspect.Statement{Direction: inspect.FromClient,
		HTTP: &inspect.HTTPDetail{Method: "GET", Path: "/", TraceParent: callerUnsampled}})
	_, endStage = httpLane.BeginStage(stmtCtx, telemetry.StagePolicy, telemetry.EngineRules)
	endStage(telemetry.OutcomeAllow, nil)
	endStatement(telemetry.Verdict{})
	endSession(nil)
	shutdown(t, exp)

	if names := spanNames(rcv.spans()); len(names) != 1 || names[0] != "hoop.session" {
		t.Errorf("spans = %v, want only the HTTP connection's hoop.session", names)
	}
	var counted float64
	for _, p := range rcv.metric("hoop.sidecar.statements") {
		counted += p.value
	}
	if counted != 2 {
		t.Errorf("statements counted = %v, want 2", counted)
	}
	recs := rcv.logRecords()
	if len(recs) != 1 {
		t.Fatalf("log records = %d, want the one audit event", len(recs))
	}
	if len(recs[0].TraceId) != 0 || len(recs[0].SpanId) != 0 {
		t.Errorf("the audit record names trace %x span %x of an unsampled caller", recs[0].TraceId, recs[0].SpanId)
	}
}

// A traceparent that does not parse, an absent one, and any one with the
// key off: spans root and nest as they did before the key existed.
func TestAMalformedAbsentOrIgnoredCallerChangesNothing(t *testing.T) {
	cases := []struct {
		name, parent string
		on           bool
	}{
		{"absent", "", true},
		{"garbage", "not-a-traceparent", true},
		{"zero trace id", "00-00000000000000000000000000000000-" + callerSpan + "-01", true},
		{"forbidden version", "ff-" + callerTrace + "-" + callerSpan + "-01", true},
		{"key off", callerSampled, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rcv := newReceiver(t)
			exp := mustNew(t, callerConfig(rcv.srv.URL, 1, tc.on))
			caller := telemetry.TraceContext{Parent: tc.parent, State: callerState}

			_, endRPC := exp.Lane("api", "grpc").BeginExchange(context.Background(), telemetry.ExchangeRPC, caller)
			endRPC(nil)
			httpLane := exp.Lane("web", "http")
			sessCtx, endSession := httpLane.BeginExchange(context.Background(), telemetry.ExchangeSession, telemetry.TraceContext{})
			_, end := httpLane.BeginStatement(sessCtx, inspect.Statement{Direction: inspect.FromClient,
				HTTP: &inspect.HTTPDetail{Method: "GET", Path: "/", TraceParent: tc.parent, TraceState: callerState}})
			end(telemetry.Verdict{})
			endSession(nil)
			shutdown(t, exp)

			by := spansByName(rcv.spans())
			if len(by["hoop.rpc"]) != 1 || len(by["hoop.session"]) != 1 || len(by["hoop.statement"]) != 1 {
				t.Fatalf("spans = %v", spanNames(rcv.spans()))
			}
			rpc, session, stmt := by["hoop.rpc"][0], by["hoop.session"][0], by["hoop.statement"][0]
			if len(rpc.ParentSpanId) != 0 || hexID(rpc.TraceId) == callerTrace || rpc.TraceState != "" {
				t.Errorf("hoop.rpc parent %x trace %x state %q, want a root of its own", rpc.ParentSpanId, rpc.TraceId, rpc.TraceState)
			}
			if string(stmt.ParentSpanId) != string(session.SpanId) || len(stmt.Links) != 0 {
				t.Errorf("hoop.statement parent %x links %d, want the session %x and no link", stmt.ParentSpanId, len(stmt.Links), session.SpanId)
			}
		})
	}
}

// Ratio 0 with the key on traces only what a caller sampled: its calls get
// spans in its trace, and a call with no traceparent or an unsampled one
// gets none and is still counted.
func TestRatioZeroTracesOnlySampledCallers(t *testing.T) {
	rcv := newReceiver(t)
	exp := mustNew(t, callerConfig(rcv.srv.URL, 0, true))
	rpcLane, httpLane := exp.Lane("api", "grpc"), exp.Lane("web", "http")
	request := func(parent string) inspect.Statement {
		return inspect.Statement{Direction: inspect.FromClient,
			HTTP: &inspect.HTTPDetail{Method: "GET", Path: "/", TraceParent: parent}}
	}

	for _, parent := range []string{callerSampled, "", callerUnsampled} {
		ctx, endExchange := rpcLane.BeginExchange(context.Background(), telemetry.ExchangeRPC, telemetry.TraceContext{Parent: parent})
		stmtCtx, endStatement := rpcLane.BeginStatement(ctx, inspect.Statement{Direction: inspect.FromClient})
		_, endStage := rpcLane.BeginStage(stmtCtx, telemetry.StagePolicy, telemetry.EngineRules)
		endStage(telemetry.OutcomeAllow, nil)
		endStatement(telemetry.Verdict{})
		endExchange(nil)
	}

	sessCtx, endSession := httpLane.BeginExchange(context.Background(), telemetry.ExchangeSession, telemetry.TraceContext{})
	for _, parent := range []string{otherSampled, "", callerUnsampled} {
		stmtCtx, endStatement := httpLane.BeginStatement(sessCtx, request(parent))
		_, endStage := httpLane.BeginStage(stmtCtx, telemetry.StagePolicy, telemetry.EngineRules)
		endStage(telemetry.OutcomeAllow, nil)
		endStatement(telemetry.Verdict{})
	}
	endSession(nil)
	shutdown(t, exp)

	by := spansByName(rcv.spans())
	if len(by["hoop.rpc"]) != 1 || len(by["hoop.statement"]) != 2 || len(by["policy"]) != 2 || len(by["hoop.session"]) != 0 {
		t.Fatalf("spans = %v, want one hoop.rpc and, for each sampled caller, one hoop.statement and one policy", spanNames(rcv.spans()))
	}
	rpc := by["hoop.rpc"][0]
	if hexID(rpc.TraceId) != callerTrace || hexID(rpc.ParentSpanId) != callerSpan {
		t.Errorf("hoop.rpc trace %x parent %x, want the caller's %s/%s", rpc.TraceId, rpc.ParentSpanId, callerTrace, callerSpan)
	}
	for _, s := range by["hoop.statement"] {
		switch hexID(s.TraceId) {
		case callerTrace:
			if string(s.ParentSpanId) != string(rpc.SpanId) {
				t.Errorf("the grpc hoop.statement parent %x, want the RPC span %x", s.ParentSpanId, rpc.SpanId)
			}
		case otherTrace:
			if hexID(s.ParentSpanId) != otherSpan || len(s.Links) != 0 {
				t.Errorf("the http hoop.statement parent %x links %d, want the caller's %s and no link to an unsampled session",
					s.ParentSpanId, len(s.Links), otherSpan)
			}
		default:
			t.Errorf("a hoop.statement is in trace %x, not a sampled caller's", s.TraceId)
		}
	}
	var counted float64
	for _, p := range rcv.metric("hoop.sidecar.statements") {
		counted += p.value
	}
	if counted != 6 {
		t.Errorf("statements counted = %v, want 6", counted)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A caller tracestate over 512 bytes is dropped whole; its traceparent
// still parents the span.
func TestALongCallerTraceStateIsDropped(t *testing.T) {
	long := strings.Join([]string{"k0=" + strings.Repeat("a", 250), "k1=" + strings.Repeat("b", 250),
		"k2=" + strings.Repeat("c", 250)}, ",")
	rcv := newReceiver(t)
	exp := mustNew(t, callerConfig(rcv.srv.URL, 1, true))
	_, end := exp.Lane("api", "grpc").BeginExchange(context.Background(), telemetry.ExchangeRPC,
		telemetry.TraceContext{Parent: callerSampled, State: long})
	end(nil)
	shutdown(t, exp)

	by := spansByName(rcv.spans())
	if len(by["hoop.rpc"]) != 1 {
		t.Fatalf("spans = %v, want one hoop.rpc", spanNames(rcv.spans()))
	}
	rpc := by["hoop.rpc"][0]
	if hexID(rpc.TraceId) != callerTrace || hexID(rpc.ParentSpanId) != callerSpan {
		t.Errorf("hoop.rpc trace %x parent %x, want the caller's", rpc.TraceId, rpc.ParentSpanId)
	}
	if rpc.TraceState != "" {
		t.Errorf("hoop.rpc kept a %d-byte caller tracestate", len(rpc.TraceState))
	}
}

// SQL read from an HTTP body has no HTTP detail and carries its request's
// trace context on the statement: at ratio 0 it joins the sampled caller's
// trace as its request does.
func TestSQLFromABodyJoinsItsRequestTrace(t *testing.T) {
	rcv := newReceiver(t)
	exp := mustNew(t, callerConfig(rcv.srv.URL, 0, true))
	lane := exp.Lane("dbx", "http")
	sessCtx, endSession := lane.BeginExchange(context.Background(), telemetry.ExchangeSession, telemetry.TraceContext{})
	for _, stmt := range []inspect.Statement{
		{Protocol: inspect.HTTP, Direction: inspect.FromClient,
			HTTP: &inspect.HTTPDetail{Method: "POST", Path: "/api/2.0/sql/statements", TraceParent: callerSampled}},
		{Protocol: inspect.HTTP, Direction: inspect.FromClient, Operation: inspect.OpSelect, Text: "SELECT 1",
			TraceParent: callerSampled},
	} {
		_, end := lane.BeginStatement(sessCtx, stmt)
		end(telemetry.Verdict{})
	}
	endSession(nil)
	shutdown(t, exp)

	stmts := spansByName(rcv.spans())["hoop.statement"]
	if len(stmts) != 2 {
		t.Fatalf("spans = %v, want the request and its SQL", spanNames(rcv.spans()))
	}
	for _, s := range stmts {
		if hexID(s.TraceId) != callerTrace || hexID(s.ParentSpanId) != callerSpan {
			t.Errorf("hoop.statement %v trace %x parent %x, want the caller's", attrMap(s.Attributes), s.TraceId, s.ParentSpanId)
		}
	}
}

// With 0 < sample_ratio < 1, a session span the ratio did not sample is
// never exported, so a sampled caller's request span gets no link to it.
func TestNoLinkToAnUnsampledSession(t *testing.T) {
	rcv := newReceiver(t)
	exp := mustNew(t, callerConfig(rcv.srv.URL, 1e-12, true))
	lane := exp.Lane("web", "http")
	sessCtx, endSession := lane.BeginExchange(context.Background(), telemetry.ExchangeSession, telemetry.TraceContext{})
	_, end := lane.BeginStatement(sessCtx, inspect.Statement{Direction: inspect.FromClient,
		HTTP: &inspect.HTTPDetail{Method: "GET", Path: "/", TraceParent: callerSampled}})
	end(telemetry.Verdict{})
	endSession(nil)
	shutdown(t, exp)

	by := spansByName(rcv.spans())
	if len(by["hoop.session"]) != 0 || len(by["hoop.statement"]) != 1 {
		t.Fatalf("spans = %v, want only the request's hoop.statement", spanNames(rcv.spans()))
	}
	if s := by["hoop.statement"][0]; hexID(s.TraceId) != callerTrace || len(s.Links) != 0 {
		t.Errorf("hoop.statement trace %x links %d, want the caller's trace and no link", s.TraceId, len(s.Links))
	}
}
