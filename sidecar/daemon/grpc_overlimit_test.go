package daemon

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	codecgrpc "github.com/hoophq/libhoop/v2/codec/grpc"
)

// The 64-byte limit these tests set cuts the rendering of overLimitBig and
// keeps overLimitSmall whole: {"secret":"s","visible":"v"} is 28 bytes.
const overLimitTestLimit = 64

var (
	overLimitSmall = marshalOverLimitTestMessage("s", "v")
	overLimitBig   = marshalOverLimitTestMessage(strings.Repeat("a", 100), "DROP TABLE orders")
)

// With refuse_over_limit on, a request message whose rendering the limit
// cuts reaches no upstream: the client reads RESOURCE_EXHAUSTED naming the
// limit, no rule judges the cut rendering, and the trail holds a denial.
func TestGRPCLaneRefusesARequestMessageOverTheLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	sink := newGRPCTestMemorySink()
	recorder := &spannerTestRecorder{}
	server := buildGRPCTestServer(t, "over-limit", up.addr, &GRPCCodecConfig{
		Descriptors:     DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload:  true,
		MaxPayloadBytes: overLimitTestLimit,
		RefuseOverLimit: true,
	}, recorder, nil, sink)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, overLimitBig))
	want := "request message larger than the inspection limit of 64 bytes (grpc.max_payload_bytes)"
	if got.status != "8" || got.message != want {
		t.Fatalf("refusal = %s %q, want 8 %q", got.status, got.message, want)
	}
	if got.denied != "policy" {
		t.Fatalf("x-hoop-denied = %q, want policy", got.denied)
	}
	body, err := up.wait(t)
	if len(body) != 0 {
		t.Fatalf("the upstream received %d byte(s) of a refused message", len(body))
	}
	if err == nil {
		t.Fatal("the upstream saw a clean end of a refused request")
	}
	for _, s := range recorder.snapshot() {
		if s.HTTP != nil && s.HTTP.BodyTruncated {
			t.Fatalf("policy judged a cut rendering: %q", s.HTTP.Body)
		}
	}

	select {
	case <-sink.ended:
	case <-time.After(2 * time.Second):
		t.Fatal("session end was not audited")
	}
	var denial *audit.Event
	for _, e := range sink.snapshot() {
		if e.Kind == audit.KindViolation {
			e := e
			denial = &e
		}
	}
	if denial == nil {
		t.Fatal("the refusal left no denial on the audit trail")
	}
	if denial.Rule != grpcOverLimitRule || denial.Message != want || denial.Direction != inspect.FromClient {
		t.Fatalf("denial = rule %q message %q direction %q", denial.Rule, denial.Message, denial.Direction)
	}
	if _, total, denied := server.Stats(); total != 1 || denied != 1 {
		t.Fatalf("stats total=%d denied=%d, want 1 and 1", total, denied)
	}
}

// A sink that cannot record the denial does not release the message: the
// refusal stands, with the same status.
func TestGRPCLaneRefusesOverTheLimitWhenTheAuditFails(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	server := buildGRPCTestServer(t, "over-limit-audit-down", up.addr, &GRPCCodecConfig{
		Descriptors:     DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload:  true,
		MaxPayloadBytes: overLimitTestLimit,
		RefuseOverLimit: true,
	}, nil, nil, overLimitFailingSink{})
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, overLimitBig))
	if got.status != "8" || !strings.Contains(got.message, "64 bytes") {
		t.Fatalf("refusal = %s %q, want 8 naming the limit", got.status, got.message)
	}
	if body, _ := up.wait(t); len(body) != 0 {
		t.Fatalf("the upstream received %d byte(s) of a refused message", len(body))
	}
}

// overLimitFailingSink records everything but the denial.
type overLimitFailingSink struct{}

func (overLimitFailingSink) Write(_ context.Context, e audit.Event) error {
	if e.Kind == audit.KindViolation {
		return errors.New("sink unavailable")
	}
	return nil
}

func (overLimitFailingSink) Close() error { return nil }

// A message under the limit behaves as it does without the setting: judged
// by policy, forwarded byte for byte.
func TestGRPCLaneRefusingOverTheLimitForwardsAMessageUnderIt(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	recorder := &spannerTestRecorder{}
	server := buildGRPCTestServer(t, "under-limit", up.addr, &GRPCCodecConfig{
		Descriptors:     DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload:  true,
		MaxPayloadBytes: overLimitTestLimit,
		RefuseOverLimit: true,
	}, recorder, nil, nil)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	frame := grpcTestFrame(0, overLimitSmall)
	if got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", frame); got.status != "0" {
		t.Fatalf("grpc-status = %s %q, want 0", got.status, got.message)
	}
	if body, err := up.wait(t); err != nil || !bytes.Equal(body, frame) {
		t.Fatalf("upstream got %x (%v), want %x", body, err, frame)
	}
	var judged bool
	for _, s := range recorder.snapshot() {
		if s.Direction == inspect.FromClient && s.HTTP != nil && s.HTTP.Body != "" {
			judged = true
		}
	}
	if !judged {
		t.Fatal("policy never judged the request message")
	}
}

// Off, the default, a message over the limit is judged on its cut
// rendering and forwarded whole: the gap the setting closes.
func TestGRPCLaneWithoutTheSettingForwardsAMessageOverTheLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	server := buildGRPCTestServer(t, "limit-off", up.addr, &GRPCCodecConfig{
		Descriptors:     DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload:  true,
		MaxPayloadBytes: overLimitTestLimit,
	}, nil, nil, nil)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	frame := grpcTestFrame(0, overLimitBig)
	if got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", frame); got.status != "0" {
		t.Fatalf("grpc-status = %s %q, want 0", got.status, got.message)
	}
	if body, err := up.wait(t); err != nil || !bytes.Equal(body, frame) {
		t.Fatalf("upstream got %d bytes (%v), want the whole %d", len(body), err, len(frame))
	}
}

// On a client stream the messages before the one over the limit reach the
// upstream; that one and everything after it do not.
func TestGRPCLaneRefusesTheStreamMessageOverTheLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	server := buildGRPCTestServer(t, "stream-over-limit", up.addr, &GRPCCodecConfig{
		Descriptors:     DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload:  true,
		MaxPayloadBytes: overLimitTestLimit,
		RefuseOverLimit: true,
	}, nil, nil, nil)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	first := grpcTestFrame(0, overLimitSmall)
	body := append(append(append([]byte{}, first...), grpcTestFrame(0, overLimitBig)...), first...)
	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", body)
	if got.status != "8" || !strings.Contains(got.message, "64 bytes") {
		t.Fatalf("refusal = %s %q, want 8 naming the limit", got.status, got.message)
	}
	if forwarded, _ := up.wait(t); !bytes.Equal(forwarded, first) {
		t.Fatalf("upstream got %x, want only the first message %x", forwarded, first)
	}
}

// Unset, the limit is the 64 KiB default, and the refusal names it: the
// lane passes the number to libhoop rather than trusting its default.
func TestGRPCLaneRefusesOverTheDefaultLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	server := buildGRPCTestServer(t, "default-limit", up.addr, &GRPCCodecConfig{
		Descriptors:     DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload:  true,
		RefuseOverLimit: true,
	}, nil, nil, nil)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say",
		grpcTestFrame(0, marshalOverLimitTestMessage(strings.Repeat("a", 70000), "v")))
	if got.status != "8" || !strings.Contains(got.message, "65536 bytes") {
		t.Fatalf("refusal = %s %q, want 8 naming 65536 bytes", got.status, got.message)
	}
	if body, _ := up.wait(t); len(body) != 0 {
		t.Fatalf("the upstream received %d byte(s) of a refused message", len(body))
	}
}

// Responses are out of the setting's reach: one over the limit is judged
// on its cut rendering and reaches the client whole, as without it.
func TestGRPCLaneRefusingOverTheLimitForwardsALargeResponse(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitBig)
	server := buildGRPCTestServer(t, "large-response", up.addr, &GRPCCodecConfig{
		Descriptors:     DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload:  true,
		MaxPayloadBytes: overLimitTestLimit,
		RefuseOverLimit: true,
	}, nil, nil, nil)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, overLimitSmall))
	if got.status != "0" {
		t.Fatalf("grpc-status = %s %q, want 0", got.status, got.message)
	}
	if !bytes.Equal(got.body, grpcTestFrame(0, overLimitBig)) {
		t.Fatalf("client got %d response bytes, want the whole %d", len(got.body), len(overLimitBig)+5)
	}
}

// A discovering lane applies the setting once its schema loads.
func TestADiscoveringLaneRefusesOverTheLimitOnceTheSchemaLoads(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	server := buildDiscoverTestServer(t, up.addr, &GRPCCodecConfig{
		Discover:        &GRPCDiscoverConfig{},
		CapturePayload:  true,
		MaxPayloadBytes: overLimitTestLimit,
		RefuseOverLimit: true,
	}, nil, func(context.Context) ([]byte, error) { return grpcTestDescriptorBytes(t), nil })
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()
	waitForDiscoverTestSchema(t, server)
	waitForGRPCTestAddress(t, server, nil)

	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, overLimitBig))
	if got.status != "8" || !strings.Contains(got.message, "64 bytes") {
		t.Fatalf("refusal = %s %q, want 8 naming the limit", got.status, got.message)
	}
	if body, _ := up.wait(t); len(body) != 0 {
		t.Fatalf("the upstream received %d byte(s) of a refused message", len(body))
	}
}

// A raw lane cuts its field-number rendering at the same limit.
func TestARawLaneRefusesOverTheLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	server := buildGRPCTestServer(t, "raw-over-limit", up.addr, &GRPCCodecConfig{
		Raw:             &GRPCRawConfig{},
		CapturePayload:  true,
		MaxPayloadBytes: overLimitTestLimit,
		RefuseOverLimit: true,
	}, nil, nil, nil)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, overLimitBig))
	if got.status != "8" {
		t.Fatalf("grpc-status = %s %q, want 8", got.status, got.message)
	}
	if body, _ := up.wait(t); len(body) != 0 {
		t.Fatalf("the upstream received %d byte(s) of a refused message", len(body))
	}
}

// A spanner lane refuses before it reads SQL out of a cut rendering, so
// no operation rule judges part of a statement.
func TestSpannerLaneRefusesOverTheLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, nil)
	recorder := &spannerTestRecorder{}
	server := buildSpannerTestServer(t, "spanner-over-limit", up.addr, &GRPCCodecConfig{
		Descriptors:     DescriptorPaths{writeSpannerTestDescriptors(t)},
		CapturePayload:  true,
		MaxPayloadBytes: 16,
		RefuseOverLimit: true,
	}, recorder, nil)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	got := callOverLimitTestLane(t, laneAddr, "/google.spanner.v1.Spanner/ExecuteSql",
		grpcTestFrame(0, marshalSpannerSQLRequest("SELECT 1; DELETE FROM accounts WHERE id = 7")))
	if got.status != "8" || !strings.Contains(got.message, "16 bytes") {
		t.Fatalf("refusal = %s %q, want 8 naming the limit", got.status, got.message)
	}
	if body, _ := up.wait(t); len(body) != 0 {
		t.Fatalf("the upstream received %d byte(s) of a refused message", len(body))
	}
	for _, s := range recorder.snapshot() {
		if s.Direction == inspect.FromClient && s.HTTP != nil && s.HTTP.Body != "" {
			t.Fatalf("policy judged the cut message: %+v", s)
		}
	}
}

func TestGRPCRefuseOverLimitNeedsCapture(t *testing.T) {
	descriptors := DescriptorPaths{"/etc/api.pb"}
	problems := (&GRPCCodecConfig{Descriptors: descriptors, RefuseOverLimit: true}).validate("lane", false)
	if len(problems) != 1 || !strings.Contains(problems[0], "grpc.refuse_over_limit needs grpc.capture_payload") {
		t.Fatalf("problems = %q, want one naming grpc.capture_payload", problems)
	}
	problems = (&GRPCCodecConfig{Descriptors: descriptors, CapturePayload: true, RefuseOverLimit: true}).validate("lane", false)
	if len(problems) != 0 {
		t.Fatalf("problems = %q, want none", problems)
	}
}

// marshalOverLimitTestMessage encodes the {secret=1, visible=2} message
// with varint lengths, so a value may exceed the 127 bytes
// marshalGRPCTestMessage allows.
func marshalOverLimitTestMessage(secret, visible string) []byte {
	out := binary.AppendUvarint([]byte{0x0a}, uint64(len(secret)))
	out = append(out, secret...)
	out = binary.AppendUvarint(append(out, 0x12), uint64(len(visible)))
	return append(out, visible...)
}

type overLimitTestUpstream struct {
	addr string
	got  chan overLimitTestRead
}

type overLimitTestRead struct {
	body []byte
	err  error
}

// startOverLimitTestUpstream answers each call with response, nil for an
// empty message, and reports what it read of the request.
func startOverLimitTestUpstream(t *testing.T, response []byte) *overLimitTestUpstream {
	t.Helper()
	up := &overLimitTestUpstream{got: make(chan overLimitTestRead, 4)}
	var once sync.Once
	addr, stop := startGRPCTestH2C(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		once.Do(func() { up.got <- overLimitTestRead{body, err} })
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(grpcTestFrame(0, response))
		w.Header().Set("Grpc-Status", "0")
	}))
	t.Cleanup(stop)
	up.addr = addr
	return up
}

// wait returns what the upstream read of the first call, or fails.
func (u *overLimitTestUpstream) wait(t *testing.T) ([]byte, error) {
	t.Helper()
	select {
	case r := <-u.got:
		return r.body, r.err
	case <-time.After(2 * time.Second):
		t.Fatal("the upstream saw no call")
		return nil, nil
	}
}

type overLimitTestResult struct {
	status, message, denied string
	body                    []byte
}

func callOverLimitTestLane(t *testing.T, addr, path string, body []byte) overLimitTestResult {
	t.Helper()
	transport := grpcTestTransport()
	defer transport.CloseIdleConnections()
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Te", "trailers")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	// A trailers-only response carries the status in the headers.
	h := resp.Trailer
	if h.Get("Grpc-Status") == "" {
		h = resp.Header
	}
	return overLimitTestResult{
		status:  h.Get("Grpc-Status"),
		message: codecgrpc.DecodeMessage(h.Get("Grpc-Message")),
		denied:  h.Get("X-Hoop-Denied"),
		body:    got,
	}
}
