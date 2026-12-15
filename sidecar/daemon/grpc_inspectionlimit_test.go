package daemon

import (
	"encoding/binary"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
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
