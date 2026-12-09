package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// grpcTestRefusingAuth is a pooled lane whose selection matches nothing. The
// methods a refused RPC never reaches stay on the nil embedded interface.
type grpcTestRefusingAuth struct{ LaneAuth }

func (grpcTestRefusingAuth) Credential(context.Context) (Credential, error) {
	return Credential{}, fmt.Errorf("%w: no credential rule matches this listener", codectypes.ErrLoginRefused)
}

// A pooled grpc lane with no credential to present forwards nothing: the
// RPC ends UNAUTHENTICATED and the trail holds one violation under rule
// credential.
func TestAGRPCLaneRefusesAnRPCWithoutACredential(t *testing.T) {
	var reached atomic.Bool
	upstreamAddr, stopUpstream := startGRPCTestH2C(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached.Store(true)
	}))
	defer stopUpstream()

	sink := newGRPCTestMemorySink()
	server, _, err := buildGRPCServer(lane{
		cfg: ListenerConfig{
			Name:     "pooled",
			Protocol: "grpc",
			Listen:   "127.0.0.1:0",
			Upstream: upstreamAddr,
		},
		name: "pooled",
		auth: grpcTestRefusingAuth{},
	}, AuditConfig{}, sink, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	laneAddr, stopLane := startGRPCTestServer(t, server)
	defer stopLane()

	transport := grpcTestTransport()
	defer transport.CloseIdleConnections()
	req, err := http.NewRequest(http.MethodPost, "http://"+laneAddr+"/test.v1.Echo/Say",
		bytes.NewReader(grpcTestFrame(0, nil)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/grpc")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	status := resp.Trailer.Get("Grpc-Status")
	if status == "" {
		status = resp.Header.Get("Grpc-Status")
	}
	if status != "16" {
		t.Fatalf("grpc-status = %q, want 16", status)
	}

	select {
	case <-sink.ended:
	case <-time.After(time.Second):
		t.Fatal("session end was not audited")
	}
	var violations []audit.Event
	for _, e := range sink.snapshot() {
		if e.Kind == audit.KindViolation {
			violations = append(violations, e)
		}
	}
	if len(violations) != 1 || violations[0].Rule != "credential" {
		t.Fatalf("violations = %+v, want one under rule credential", violations)
	}
	if reached.Load() {
		t.Fatal("the refused RPC reached the upstream")
	}
}
