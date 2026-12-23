package otlp

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// The provider the integration test's analyzer blocks name. Its Classify
// calls a model server through the client the daemon hands every provider,
// so the model call carries the analyzer stage's traceparent the way a real
// provider's does.
const traceTestProvider = "caller-trace-test"

func init() {
	analyzer.Register(traceTestProvider, func(opts analyzer.Options) (analyzer.Provider, error) {
		return traceTestModel{endpoint: opts.Endpoint, client: opts.Client()}, nil
	})
}

type traceTestModel struct {
	endpoint string
	client   *http.Client
}

func (traceTestModel) Name() string { return traceTestProvider }

func (m traceTestModel) Classify(ctx context.Context, _, _ string) (*analyzer.Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, strings.NewReader("{}"))
	if err != nil {
		return nil, err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	return &analyzer.Result{RiskLevel: analyzer.RiskLow, Title: "read"}, nil
}

// headerLog keeps the traceparent and body of every request a test server
// saw, in arrival order.
type headerLog struct {
	mu      sync.Mutex
	parents []string
	bodies  []string
}

func (l *headerLog) add(r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.parents = append(l.parents, r.Header.Get("traceparent"))
	l.bodies = append(l.bodies, string(body))
}

func (l *headerLog) snapshot() ([]string, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.parents...), append([]string(nil), l.bodies...)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func grpcFrame(payload []byte) []byte {
	out := make([]byte, 5, 5+len(payload))
	binary.BigEndian.PutUint32(out[1:], uint32(len(payload)))
	return append(out, payload...)
}

// One trace from the caller to the upstream, through a real sidecar: an
// http lane and a grpc lane, each with OPA and an analyzer, exporting to an
// in-process OTLP receiver. The caller and the upstream are a second
// service, traced by an SDK with an in-memory exporter. Every span shares
// the caller's trace id; the upstream gets the caller's traceparent as the
// caller sent it; and neither the OPA input nor the audit record carries it.
func TestCallerTraceRunsThroughTheSidecar(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	w3c := propagation.TraceContext{}

	// The upstream joins whatever trace its request carries.
	var upstreamSeen headerLog
	upstreamSpan := func(r *http.Request) trace.Span {
		upstreamSeen.add(r)
		_, span := tp.Tracer("upstream").Start(w3c.Extract(r.Context(), propagation.HeaderCarrier(r.Header)), "upstream",
			trace.WithSpanKind(trace.SpanKindServer))
		return span
	}
	httpUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer upstreamSpan(r).End()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer httpUpstream.Close()

	h2c := new(http.Protocols)
	h2c.SetUnencryptedHTTP2(true)
	grpcUpstreamLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcUpstream := &http.Server{Protocols: h2c, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer upstreamSpan(r).End()
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		_, _ = w.Write(grpcFrame([]byte("\x0a\x02ok")))
		w.Header().Set("Grpc-Status", "0")
	})}
	go func() { _ = grpcUpstream.Serve(grpcUpstreamLn) }()
	defer grpcUpstream.Close()

	var opaSeen, modelSeen headerLog
	opa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opaSeen.add(r)
		_, _ = w.Write([]byte(`{"result":{"allow":true}}`))
	}))
	defer opa.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelSeen.add(r)
	}))
	defer model.Close()

	rcv := newReceiver(t)
	prev := daemon.NewTelemetryExporter
	daemon.NewTelemetryExporter = New
	defer func() { daemon.NewTelemetryExporter = prev }()

	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	httpLane, grpcLane := freeAddr(t), freeAddr(t)
	laneAnalyzer := map[string]any{"high": "block", "medium": "allow", "low": "allow"}
	cfg := map[string]any{
		"audit":    map[string]any{"file": auditPath},
		"analyzer": map[string]any{"provider": traceTestProvider, "model": "m", "endpoint": model.URL},
		"telemetry": map[string]any{
			"otlp":    map[string]any{"endpoint": rcv.srv.URL, "protocol": "http", "timeout_sec": 2},
			"metrics": map[string]any{"enabled": false},
			"traces":  map[string]any{"sample_ratio": 1, "caller_context": true},
		},
		"listeners": []any{
			map[string]any{"name": "web", "protocol": "http", "listen": httpLane,
				"upstream": strings.TrimPrefix(httpUpstream.URL, "http://"),
				"opa":      map[string]any{"url": opa.URL}, "analyzer": laneAnalyzer},
			map[string]any{"name": "rpc", "protocol": "grpc", "listen": grpcLane,
				"upstream": grpcUpstreamLn.Addr().String(),
				"grpc":     map[string]any{"raw": map[string]any{}, "capture_payload": true},
				"opa":      map[string]any{"url": opa.URL}, "analyzer": laneAnalyzer},
		},
	}
	doc, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(daemon.HealthListenEnv, "")
	t.Setenv("HOOP_CONTROL_PLANE_URL", "")
	loaded, det, err := daemon.Setup(cfgPath, nil, nil)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var runErr error
	done := make(chan struct{})
	go func() { runErr = daemon.RunContext(runCtx, loaded, det); close(done) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		select {
		case <-done:
			t.Errorf("Run returned early: %v", runErr)
			return
		default:
		}
		cancel()
		select {
		case <-done:
			if runErr != nil {
				t.Errorf("Run: %v", runErr)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("Run did not stop")
		}
	}
	defer stop()
	for _, addr := range []string{httpLane, grpcLane} {
		waitDial(t, addr, done)
	}

	// The caller: one span, and under it one request to each lane. Then one
	// more to each lane with a second traceparent header, which makes the
	// trace context invalid (W3C): the sidecar must not join either trace.
	callerCtx, caller := tp.Tracer("caller").Start(context.Background(), "caller", trace.WithSpanKind(trace.SpanKindClient))
	sent := http.Header{}
	w3c.Inject(callerCtx, propagation.HeaderCarrier(sent))
	sent.Set("tracestate", "congo=t61rcWkgMzE")
	callerTraceID := caller.SpanContext().TraceID().String()
	callerSpanID := caller.SpanContext().SpanID().String()
	const otherTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	twice := sent.Clone()
	twice.Add("traceparent", "00-"+otherTraceID+"-00f067aa0ba902b7-01")

	for _, call := range []struct {
		httpPath, rpcPath string
		header            http.Header
	}{{"/users/42", "/test.v1.Echo/Say", sent}, {"/users/dup", "/test.v1.Echo/Dup", twice}} {
		req, _ := http.NewRequest(http.MethodGet, "http://"+httpLane+call.httpPath, nil)
		req.Header = call.header.Clone()
		resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err != nil {
			t.Fatalf("http lane: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("http lane status = %d", resp.StatusCode)
		}

		req, _ = http.NewRequest(http.MethodPost, "http://"+grpcLane+call.rpcPath, bytes.NewReader(grpcFrame([]byte("\x0a\x03abc"))))
		req.Header = call.header.Clone()
		req.Header.Set("Content-Type", "application/grpc")
		rpcTransport := &http.Transport{Protocols: h2c, DisableCompression: true}
		resp, err = rpcTransport.RoundTrip(req)
		if err != nil {
			t.Fatalf("grpc lane: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		rpcTransport.CloseIdleConnections()
		if got := resp.Trailer.Get("Grpc-Status"); got != "0" {
			t.Fatalf("grpc-status = %q", got)
		}
	}
	caller.End()
	stop()

	// The upstream got the caller's traceparent unchanged on both lanes,
	// the doubled one included: the sidecar does not change the request.
	parents, _ := upstreamSeen.snapshot()
	if len(parents) != 4 {
		t.Fatalf("the upstreams saw %d requests, want 4", len(parents))
	}
	for _, got := range parents {
		if got != sent.Get("traceparent") {
			t.Errorf("upstream traceparent = %q, want the caller's %q unchanged", got, sent.Get("traceparent"))
		}
	}

	// One trace id across the caller's SDK and the sidecar's export. The
	// upstream SDK reads the first of two traceparent headers.
	callerSide := spans.GetSpans()
	if len(callerSide) != 5 {
		t.Fatalf("caller-side spans = %d, want caller and four upstream", len(callerSide))
	}
	for _, s := range callerSide {
		if s.SpanContext.TraceID().String() != callerTraceID {
			t.Errorf("%s is in trace %s, want %s", s.Name, s.SpanContext.TraceID(), callerTraceID)
		}
	}
	hoop := rcv.spans()
	by := spansByName(hoop)
	ids := map[string]*tracepb.Span{}
	for _, s := range hoop {
		ids[hexID(s.SpanId)] = s
	}
	rpcs := map[string]*tracepb.Span{}
	for _, s := range by["hoop.rpc"] {
		rpcs[attrMap(s.Attributes)["rpc.method"]] = s
	}
	rpc, rpcTwice := rpcs["/test.v1.Echo/Say"], rpcs["/test.v1.Echo/Dup"]
	if len(by["hoop.rpc"]) != 2 || rpc == nil || rpcTwice == nil {
		t.Fatalf("sidecar spans = %v, want a hoop.rpc for each call", spanNames(hoop))
	}
	if hexID(rpc.TraceId) != callerTraceID || hexID(rpc.ParentSpanId) != callerSpanID {
		t.Errorf("hoop.rpc trace %x parent %x, want the caller's %s/%s", rpc.TraceId, rpc.ParentSpanId, callerTraceID, callerSpanID)
	}
	if rpc.TraceState != "congo=t61rcWkgMzE" {
		t.Errorf("hoop.rpc tracestate = %q", rpc.TraceState)
	}
	if id := hexID(rpcTwice.TraceId); len(rpcTwice.ParentSpanId) != 0 || id == callerTraceID || id == otherTraceID {
		t.Errorf("the doubled traceparent's hoop.rpc trace %s parent %x, want a root of its own", id, rpcTwice.ParentSpanId)
	}

	// The http lane's request statement is the caller's child and links
	// the session; every stage of both lanes is in the caller's trace,
	// under a statement of its own lane.
	var httpRequest, httpTwice *tracepb.Span
	doubled := func(a map[string]string) bool {
		return a["hoop.http.path"] == "/users/dup" || a["hoop.http.path"] == "/test.v1.Echo/Dup"
	}
	for _, s := range by["hoop.statement"] {
		a := attrMap(s.Attributes)
		if a["hoop.lane"] == "web" && a["hoop.direction"] == "client" {
			if doubled(a) {
				httpTwice = s
			} else {
				httpRequest = s
			}
		}
	}
	if httpRequest == nil || httpTwice == nil {
		t.Fatalf("no http request statement span for each request in %v", spanNames(hoop))
	}
	if hexID(httpRequest.TraceId) != callerTraceID || hexID(httpRequest.ParentSpanId) != callerSpanID {
		t.Errorf("http hoop.statement trace %x parent %x, want the caller's", httpRequest.TraceId, httpRequest.ParentSpanId)
	}
	if session := ids[hexID(httpTwice.ParentSpanId)]; session == nil || session.Name != "hoop.session" ||
		hexID(httpTwice.TraceId) == callerTraceID || len(httpTwice.Links) != 0 {
		t.Errorf("the doubled traceparent's http hoop.statement trace %x parent %x, want its session's", httpTwice.TraceId, httpTwice.ParentSpanId)
	}
	if len(httpRequest.Links) != 1 {
		t.Fatalf("http hoop.statement links %v, want the session span", httpRequest.Links)
	}
	if session := ids[hexID(httpRequest.Links[0].SpanId)]; session == nil || session.Name != "hoop.session" ||
		string(session.TraceId) != string(httpRequest.Links[0].TraceId) {
		t.Errorf("http hoop.statement links %x, not a hoop.session span", httpRequest.Links[0].SpanId)
	}
	stageLanes := map[string]map[string]bool{}
	for _, name := range []string{"policy", "analyzer"} {
		for _, s := range by[name] {
			parent := ids[hexID(s.ParentSpanId)]
			if parent == nil || parent.Name != "hoop.statement" {
				t.Errorf("a %s span's parent is not a statement span", name)
				continue
			}
			if a := attrMap(parent.Attributes); a["hoop.direction"] == "client" && !doubled(a) {
				if hexID(s.TraceId) != callerTraceID {
					t.Errorf("a request %s stage is in trace %x", name, s.TraceId)
				}
				lane := attrMap(s.Attributes)["hoop.lane"]
				if stageLanes[lane] == nil {
					stageLanes[lane] = map[string]bool{}
				}
				stageLanes[lane][name] = true
			}
		}
	}
	for _, lane := range []string{"web", "rpc"} {
		if !stageLanes[lane]["policy"] || !stageLanes[lane]["analyzer"] {
			t.Errorf("lane %s request stages in the caller's trace = %v, want policy and analyzer", lane, stageLanes[lane])
		}
	}

	// OPA and the model got a stage's traceparent in the caller's trace.
	for name, log := range map[string]*headerLog{"OPA": &opaSeen, "model": &modelSeen} {
		got, _ := log.snapshot()
		if len(got) == 0 {
			t.Errorf("%s was never called", name)
		}
		inTrace := 0
		for _, p := range got {
			parts := strings.Split(p, "-")
			if len(parts) == 4 && parts[1] == callerTraceID {
				if s := ids[parts[2]]; s == nil || (s.Name != "policy" && s.Name != "analyzer") {
					t.Errorf("%s traceparent %q names no stage span", name, p)
				}
				inTrace++
			}
		}
		if inTrace == 0 {
			t.Errorf("no %s call carried the caller's trace: %v", name, got)
		}
	}

	// The trace context never reaches policy input or the audit record.
	_, opaBodies := opaSeen.snapshot()
	trail, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{"OPA input": strings.Join(opaBodies, "\n"), "audit record": string(trail)} {
		for _, leak := range []string{callerTraceID, callerSpanID, otherTraceID, "traceparent", "congo"} {
			if strings.Contains(text, leak) {
				t.Errorf("the %s carries %q", where, leak)
			}
		}
	}
	if !strings.Contains(string(trail), "/users/42") {
		t.Error("the audit record misses the http statement; the check above proves nothing")
	}
}

func waitDial(t *testing.T, addr string, done <-chan struct{}) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			t.Fatal("Run returned before serving")
		default:
		}
		if c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
			_ = c.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("lane %s never listened", addr)
}
