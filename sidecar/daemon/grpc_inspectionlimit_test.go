package daemon

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/session"
	telem "github.com/hoophq/hoop/sidecar/telemetry"
	codecgrpc "github.com/hoophq/libhoop/v2/codec/grpc"
)

// ENG-1447. libhoop holds a gRPC message whole up to 16 MiB; a 17 MiB one is
// refused in either direction, with or without refuse_over_limit.
const inspectionLimitTestBytes = 17 << 20

var inspectionLimitBig = marshalOverLimitTestMessage(strings.Repeat("a", inspectionLimitTestBytes), "v")

func inspectionLimitWant(size int) string {
	return "message of " + strconv.Itoa(size) + " bytes exceeds the 16777216-byte inspection limit"
}

// A request over the limit reaches no upstream. The client reads
// RESOURCE_EXHAUSTED and `x-hoop-denied: limit`; the trail holds a violation
// under rule inspection-limit and a session end that counts the denial.
func TestGRPCLaneRecordsARequestOverTheInspectionLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, overLimitSmall)
	sink := newGRPCTestMemorySink()
	server := buildGRPCTestServer(t, "inspection-limit", up.addr, &GRPCCodecConfig{
		Descriptors:    DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload: true,
	}, nil, nil, sink)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, inspectionLimitBig))
	assertInspectionLimitRefusal(t, got, sink, inspect.FromClient, len(inspectionLimitBig))
	if body, _ := up.wait(t); len(body) >= len(inspectionLimitBig) {
		t.Fatalf("the upstream received the refused message (%d bytes)", len(body))
	}
}

// A response over the limit reaches no client, and is recorded the same way
// with the server direction.
func TestGRPCLaneRecordsAResponseOverTheInspectionLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, inspectionLimitBig)
	sink := newGRPCTestMemorySink()
	server := buildGRPCTestServer(t, "inspection-limit-response", up.addr, &GRPCCodecConfig{
		Descriptors:    DescriptorPaths{writeGRPCTestDescriptors(t)},
		CapturePayload: true,
	}, nil, nil, sink)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	got := callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, overLimitSmall))
	assertInspectionLimitRefusal(t, got, sink, inspect.FromServer, len(inspectionLimitBig))
	if len(got.body) >= len(inspectionLimitBig) {
		t.Fatalf("the client received the refused response (%d bytes)", len(got.body))
	}
}

// A spanner lane shares the grpc server and its callbacks, so it refuses and
// records the same way.
func TestSpannerLaneRecordsARequestOverTheInspectionLimit(t *testing.T) {
	up := startOverLimitTestUpstream(t, nil)
	sink := newGRPCTestMemorySink()
	server := buildSpannerTestServer(t, "spanner-inspection-limit", up.addr, &GRPCCodecConfig{
		Descriptors:    DescriptorPaths{writeSpannerTestDescriptors(t)},
		CapturePayload: true,
	}, nil, sink)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	// ExecuteSqlRequest field 1, the SQL, with a varint length.
	sql := "SELECT '" + strings.Repeat("a", inspectionLimitTestBytes) + "'"
	request := append(binary.AppendUvarint([]byte{0x0a}, uint64(len(sql))), sql...)
	got := callOverLimitTestLane(t, laneAddr, "/google.spanner.v1.Spanner/ExecuteSql", grpcTestFrame(0, request))
	assertInspectionLimitRefusal(t, got, sink, inspect.FromClient, len(request))
}

func assertInspectionLimitRefusal(t *testing.T, got overLimitTestResult, sink *grpcTestMemorySink, direction inspect.Direction, size int) {
	t.Helper()
	want := inspectionLimitWant(size)
	if got.status != "8" || got.message != want {
		t.Fatalf("refusal = %s %q, want 8 %q", got.status, got.message, want)
	}
	if got.denied != "limit" {
		t.Fatalf("x-hoop-denied = %q, want limit", got.denied)
	}
	select {
	case <-sink.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("session end was not audited")
	}
	var violations []audit.Event
	var end *audit.Event
	for _, e := range sink.snapshot() {
		switch e.Kind {
		case audit.KindViolation:
			violations = append(violations, e)
		case audit.KindSessionEnd:
			e := e
			end = &e
		}
	}
	if len(violations) != 1 {
		t.Fatalf("violations = %d, want 1", len(violations))
	}
	v := violations[0]
	if v.Rule != grpcOverLimitRule || v.Message != want || v.Direction != direction {
		t.Fatalf("violation = rule %q message %q direction %q", v.Rule, v.Message, v.Direction)
	}
	if end == nil || end.DeniedCount != 1 {
		t.Fatalf("session end = %+v, want denied_count 1", end)
	}
}

// inspectionLimitPolicy reserves an approval on the call's headers, as an
// approval rule does on a lane that settles, and judges the response
// trailers by trailer: "deny", "review", or "" to allow them.
type inspectionLimitPolicy struct{ trailer string }

func (p inspectionLimitPolicy) Evaluate(stmt inspect.Statement) policy.Verdict {
	switch {
	case stmt.Direction == inspect.FromClient && stmt.Text == "/test.v1.Echo/Say":
		return policy.Verdict{Review: &policy.Review{ID: settleReviewID, Status: "PROCESSING", Reserved: true}}
	case stmt.Direction == inspect.FromServer && stmt.Metadata[inspect.MetadataGRPCStatusCode] != "":
		switch p.trailer {
		case "deny":
			return policy.Deny("trailer-deny", "trailer refused by test")
		case "review":
			v := policy.Deny("trailer-review", "trailer held for review by test")
			v.Review = &policy.Review{ID: "trailer-review", Status: "PENDING", Return: true}
			return v
		}
	}
	return policy.Allow()
}

// A limit refusal is not judged again on its way out: with a deny or a
// review rule on the response trailers, the client still gets
// RESOURCE_EXHAUSTED, `x-hoop-denied: limit` and the limit message, and the
// trail one violation. The refusal spends the call's reserved approval
// once, as accepted, in either direction.
func TestAGRPCLimitRefusalIsNotJudgedAgainAndSpendsTheApprovalOnce(t *testing.T) {
	for _, rule := range []string{"", "deny", "review"} {
		for _, direction := range []string{"request", "response", "bidi after answer"} {
			t.Run(direction+"/trailer rule "+rule, func(t *testing.T) {
				var upstream string
				var call func(laneAddr string) overLimitTestResult
				dir := inspect.FromClient
				switch direction {
				case "request":
					upstream = startOverLimitTestUpstream(t, overLimitSmall).addr
					call = func(laneAddr string) overLimitTestResult {
						return callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, inspectionLimitBig))
					}
				case "response":
					upstream = startOverLimitTestUpstream(t, inspectionLimitBig).addr
					dir = inspect.FromServer
					call = func(laneAddr string) overLimitTestResult {
						return callOverLimitTestLane(t, laneAddr, "/test.v1.Echo/Say", grpcTestFrame(0, overLimitSmall))
					}
				default:
					upstream = startInspectionLimitBidiUpstream(t)
					call = func(laneAddr string) overLimitTestResult { return callInspectionLimitBidi(t, laneAddr) }
				}
				sink := newGRPCTestMemorySink()
				rec := &settleRecorder{}
				server, _, err := buildGRPCServer(lane{
					cfg: ListenerConfig{
						Name: "inspection-limit", Protocol: "grpc", Listen: "127.0.0.1:0", Upstream: upstream,
						GRPC: &GRPCCodecConfig{Descriptors: DescriptorPaths{writeGRPCTestDescriptors(t)}, CapturePayload: true},
					},
					name:   "inspection-limit",
					policy: inspectionLimitPolicy{trailer: rule},
				}, AuditConfig{}, sink, rec.settle, slog.New(slog.NewTextHandler(io.Discard, nil)))
				if err != nil {
					t.Fatal(err)
				}
				laneAddr, stop := startGRPCTestServer(t, server)
				defer stop()

				assertInspectionLimitRefusal(t, call(laneAddr), sink, dir, len(inspectionLimitBig))
				if got := rec.settled(); !slices.Equal(got, []string{settleCall(settleReviewID, true)}) {
					t.Errorf("settles = %v, want [%s]", got, settleCall(settleReviewID, true))
				}
			})
		}
	}
}

// upstreamTimes counts the upstream measurements of one RPC.
type upstreamTimes struct {
	telem.LaneRecorder
	n int
}

func (u *upstreamTimes) Upstream(context.Context, time.Duration, telem.Pairing) { u.n++ }

// A response over the inspection limit ends the call before libhoop calls a
// response callback, so the refusal is the upstream's first answer and is
// timed once. A refused request got no answer and is not timed.
func TestAGRPCLimitRefusalTimesTheUpstreamAnswer(t *testing.T) {
	for _, tc := range []struct {
		direction inspect.Direction
		want      int
	}{{inspect.FromServer, 1}, {inspect.FromClient, 0}} {
		t.Run(string(tc.direction), func(t *testing.T) {
			g, err := gate.NewStatementGate(session.New(inspect.GRPC, session.Identity{}),
				gate.Config{Audit: audit.NewMemorySink(16)})
			if err != nil {
				t.Fatal(err)
			}
			rec := &upstreamTimes{}
			r := &grpcRPCState{
				gate: g,
				stmts: newLaneStatements(httptest.NewRequest(http.MethodPost, "/test.v1.Echo/Say", nil),
					"test.v1.Echo", "Say", nil, inspect.GRPC, nil),
				log:       slog.New(slog.DiscardHandler),
				telemetry: rec,
			}
			r.requestSent()
			r.limitRefused(context.Background(), tc.direction, 1,
				&codecgrpc.LimitError{Size: inspectionLimitTestBytes, Limit: 16 << 20})
			if rec.n != tc.want {
				t.Fatalf("upstream measurements = %d, want %d", rec.n, tc.want)
			}
		})
	}
}

// startInspectionLimitBidiUpstream answers each request message with an
// empty one as it arrives, until the request stream ends.
func startInspectionLimitBidiUpstream(t *testing.T) string {
	t.Helper()
	addr, stop := startGRPCTestH2C(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for {
			var head [5]byte
			if _, err := io.ReadFull(r.Body, head[:]); err != nil {
				break
			}
			if _, err := io.CopyN(io.Discard, r.Body, int64(binary.BigEndian.Uint32(head[1:]))); err != nil {
				break
			}
			_, _ = w.Write(grpcTestFrame(0, nil))
			w.(http.Flusher).Flush()
		}
		w.Header().Set("Grpc-Status", "0")
	}))
	t.Cleanup(stop)
	return addr
}

// callInspectionLimitBidi sends one message, reads the upstream's answer,
// then sends a message over the inspection limit on the same stream.
func callInspectionLimitBidi(t *testing.T, addr string) overLimitTestResult {
	t.Helper()
	transport := grpcTestTransport()
	defer transport.CloseIdleConnections()
	body, send := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/test.v1.Echo/Say", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Te", "trailers")
	go func() { _, _ = send.Write(grpcTestFrame(0, overLimitSmall)) }()
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var answer [5]byte
	if _, err := io.ReadFull(resp.Body, answer[:]); err != nil {
		t.Fatalf("the answer to the first message: %v", err)
	}
	go func() {
		_, err := send.Write(grpcTestFrame(0, inspectionLimitBig))
		_ = send.CloseWithError(err)
	}()
	got, _ := io.ReadAll(resp.Body)
	return overLimitTestResult{
		status:  resp.Trailer.Get("Grpc-Status"),
		message: codecgrpc.DecodeMessage(resp.Trailer.Get("Grpc-Message")),
		denied:  resp.Trailer.Get("X-Hoop-Denied"),
		body:    got,
	}
}
