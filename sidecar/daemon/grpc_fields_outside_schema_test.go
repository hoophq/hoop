package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	codecgrpc "github.com/hoophq/libhoop/v2/codec/grpc"
)

// ENG-1277: a request field the descriptor set does not declare reaches the
// upstream, so it must not pass unseen by policy. test.v1.Request declares
// fields 1 and 2; field 5 is outside the schema.

// withGRPCTestField appends a string field to a marshalled message.
func withGRPCTestField(message []byte, number byte, value string) []byte {
	out := append([]byte(nil), message...)
	out = append(out, number<<3|2, byte(len(value)))
	return append(out, value...)
}

// A strict lane refuses a request message with a field outside the schema,
// names the path, and forwards no byte of it.
func TestAStrictGRPCLaneRefusesAFieldOutsideTheSchema(t *testing.T) {
	descriptorPath := writeGRPCTestDescriptors(t)
	for name, capture := range map[string]bool{"strict": false, "strict with capture": true} {
		t.Run(name, func(t *testing.T) {
			upstreamAddr, received, stopUpstream := startCountingRawTestUpstream(t, marshalGRPCTestMessage("s", "v"))
			defer stopUpstream()
			server := buildGRPCTestServer(t, "strict-unknown", upstreamAddr, &GRPCCodecConfig{
				Descriptors: DescriptorPaths{descriptorPath}, Strict: true, CapturePayload: capture,
			}, nil, nil, nil)
			laneAddr, stopLane := startGRPCTestServer(t, server)
			defer stopLane()

			message := withGRPCTestField(marshalGRPCTestMessage("c", "request"), 5, "DROP TABLE orders")
			status, text := callGRPCTestLaneMethod(t, laneAddr, "/test.v1.Echo/Say", message)
			if status != "3" {
				t.Fatalf("grpc-status = %s %q, want INVALID_ARGUMENT", status, text)
			}
			if want := "test.v1.Request carries fields outside the schema: 5"; text != want {
				t.Fatalf("grpc-message = %q, want %q", text, want)
			}
			if got := received(); strings.Contains(got, "DROP TABLE") {
				t.Fatalf("the upstream received the refused message: %q", got)
			}
		})
	}
}

// A capturing lane without strict shows the field to policy under
// "@unknown", after the known fields, and marks the statement
// grpc.rendering: schema. A rule that matches its value denies the message.
func TestACapturingGRPCLaneShowsAFieldOutsideTheSchemaUnderUnknown(t *testing.T) {
	descriptorPath := writeGRPCTestDescriptors(t)
	for name, tc := range map[string]struct {
		value      string
		wantStatus string
	}{
		"allowed": {value: "hello", wantStatus: "0"},
		"denied":  {value: "DROP TABLE orders", wantStatus: "7"},
	} {
		t.Run(name, func(t *testing.T) {
			upstreamAddr, received, stopUpstream := startCountingRawTestUpstream(t, marshalGRPCTestMessage("s", "v"))
			defer stopUpstream()
			pol := &grpcTestRecordingPolicy{needle: "DROP TABLE"}
			server := buildGRPCTestServer(t, "capture-unknown", upstreamAddr, &GRPCCodecConfig{
				Descriptors: DescriptorPaths{descriptorPath}, CapturePayload: true,
			}, pol, nil, nil)
			laneAddr, stopLane := startGRPCTestServer(t, server)
			defer stopLane()

			message := withGRPCTestField(marshalGRPCTestMessage("c", "request"), 5, tc.value)
			status, text := callGRPCTestLaneMethod(t, laneAddr, "/test.v1.Echo/Say", message)
			if status != tc.wantStatus {
				t.Fatalf("grpc-status = %s %q, want %s", status, text, tc.wantStatus)
			}
			req := pol.requestMessage(t)
			// protojson varies its spacing on purpose, so the known part is
			// matched by content; "@unknown" closes the rendering.
			want := `,"@unknown":{"5":["` + tc.value + `"]}}`
			var known struct{ Secret, Visible string }
			body := req.HTTP.Body
			if err := json.Unmarshal([]byte(body), &known); err != nil || known.Secret != "c" ||
				known.Visible != "request" || !strings.HasSuffix(body, want) {
				t.Fatalf("policy read %q (%v), want the known fields closed by %q", body, err, want)
			}
			if got := req.Metadata[inspect.MetadataGRPCRendering]; got != "schema" {
				t.Fatalf("grpc.rendering = %q, want schema", got)
			}
			forwarded := strings.Contains(received(), tc.value)
			if forwarded != (tc.wantStatus == "0") {
				t.Fatalf("upstream received the field = %v, want %v", forwarded, tc.wantStatus == "0")
			}
		})
	}
}

// A capturing lane judges each request message of a method its descriptor
// set does not define by field number under "@raw", marked
// grpc.rendering: raw, instead of forwarding it with no statement.
func TestACapturingGRPCLaneJudgesAnUndescribedMethodUnderRaw(t *testing.T) {
	descriptorPath := writeGRPCTestDescriptors(t)
	upstreamAddr, received, stopUpstream := startCountingRawTestUpstream(t, marshalGRPCTestMessage("s", "v"))
	defer stopUpstream()
	pol := &grpcTestRecordingPolicy{needle: "DROP TABLE"}
	server := buildGRPCTestServer(t, "undescribed-raw", upstreamAddr, &GRPCCodecConfig{
		Descriptors: DescriptorPaths{descriptorPath}, CapturePayload: true,
	}, pol, nil, nil)
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	status, text := callGRPCTestLaneMethod(t, laneAddr, "/test.v1.Echo/Missing",
		marshalGRPCTestMessage("DROP TABLE orders", "x"))
	if status != "7" {
		t.Fatalf("grpc-status = %s %q, want PERMISSION_DENIED", status, text)
	}
	req := pol.requestMessage(t)
	if want := `{"@raw":{"1":"DROP TABLE orders","2":"x"}}`; req.HTTP.Body != want {
		t.Fatalf("policy read %q, want %q", req.HTTP.Body, want)
	}
	if got := req.Metadata[inspect.MetadataGRPCRendering]; got != "raw" {
		t.Fatalf("grpc.rendering = %q, want raw", got)
	}
	if got := received(); strings.Contains(got, "DROP TABLE") {
		t.Fatalf("the upstream received the denied message: %q", got)
	}
}

// grpcTestRecordingPolicy denies a statement whose body holds needle and
// keeps every statement it judged.
type grpcTestRecordingPolicy struct {
	needle string
	mu     sync.Mutex
	seen   []inspect.Statement
}

func (p *grpcTestRecordingPolicy) Evaluate(s inspect.Statement) policy.Verdict {
	p.mu.Lock()
	p.seen = append(p.seen, s)
	p.mu.Unlock()
	if s.HTTP != nil && strings.Contains(s.HTTP.Body, p.needle) {
		return policy.Deny("fields-outside-schema-test", "refused by test")
	}
	return policy.Allow()
}

// requestMessage is the one per-message request statement policy judged.
func (p *grpcTestRecordingPolicy) requestMessage(t *testing.T) inspect.Statement {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []inspect.Statement
	for _, s := range p.seen {
		if s.Direction == inspect.FromClient && s.Metadata[inspect.MetadataGRPCMessageIndex] != "" {
			out = append(out, s)
		}
	}
	if len(out) != 1 {
		t.Fatalf("policy judged %d request messages, want 1", len(out))
	}
	return out[0]
}

// callGRPCTestLaneMethod makes one unary call and returns its grpc-status and
// decoded grpc-message.
func callGRPCTestLaneMethod(t *testing.T, addr, method string, message []byte) (string, string) {
	t.Helper()
	transport := grpcTestTransport()
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://"+addr+method, bytes.NewReader(grpcTestFrame(0, message)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Te", "trailers")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	status, text := resp.Trailer.Get("Grpc-Status"), resp.Trailer.Get("Grpc-Message")
	if status == "" {
		status, text = resp.Header.Get("Grpc-Status"), resp.Header.Get("Grpc-Message")
	}
	return status, codecgrpc.DecodeMessage(text)
}
