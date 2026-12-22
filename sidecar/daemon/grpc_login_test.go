package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// grpcTestRefusingAuth is a pooled lane whose selection matches nothing. The
// methods a refused RPC never reaches stay on the nil embedded interface.
type grpcTestRefusingAuth struct{ LaneAuth }

func (grpcTestRefusingAuth) Credential(context.Context) (Credential, error) {
	return Credential{}, fmt.Errorf("%w: no credential rule matches this listener", codectypes.ErrLoginRefused)
}

// grpcTestHeaderAuth is a pooled lane whose credential is one header.
type grpcTestHeaderAuth struct {
	LaneAuth
	header codechttp.SwapResult
}

func (grpcTestHeaderAuth) Credential(context.Context) (Credential, error) {
	return Credential{Name: "key"}, nil
}

func (a grpcTestHeaderAuth) UpstreamHeader(Credential) codechttp.SwapResult { return a.header }

// A pooled grpc lane writes its credential into the header it names, else
// into Authorization. The client's own Authorization never leaves, and the
// trail holds what the client sent, never the credential.
func TestAGRPCLaneWritesTheCredentialIntoItsHeader(t *testing.T) {
	for _, tc := range []struct {
		name     string
		header   codechttp.SwapResult
		wantAuth []string
		wantKey  []string
	}{
		{"a named header", codechttp.SwapResult{Header: "x-api-key", Value: "k-123"}, nil, []string{"k-123"}},
		{"authorization", codechttp.SwapResult{Value: "Bearer k-123"}, []string{"Bearer k-123"}, []string{"mine"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := make(chan http.Header, 1)
			upstreamAddr, stopUpstream := startGRPCTestH2C(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen <- r.Header.Clone()
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/grpc")
				w.Header().Set("Trailer", "Grpc-Status")
				w.WriteHeader(http.StatusOK)
				w.Header().Set("Grpc-Status", "0")
			}))
			defer stopUpstream()

			sink := newGRPCTestMemorySink()
			server, _, err := buildGRPCServer(lane{
				cfg: ListenerConfig{
					Name:     "pooled",
					Protocol: "grpc",
					Listen:   "127.0.0.1:0",
					Upstream: upstreamAddr,
					GRPC:     &GRPCCodecConfig{Metadata: []string{"x-api-key", "authorization"}},
				},
				name: "pooled",
				auth: grpcTestHeaderAuth{header: tc.header},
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
			req.Header.Set("Authorization", "Bearer mine")
			req.Header.Set("X-Api-Key", "mine")

			resp, err := transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()

			var got http.Header
			select {
			case got = <-seen:
			case <-time.After(time.Second):
				t.Fatal("the RPC never reached the upstream")
			}

			if auth := got.Values("Authorization"); !slices.Equal(auth, tc.wantAuth) {
				t.Errorf("upstream Authorization = %q, want %q", auth, tc.wantAuth)
			}
			if key := got.Values("X-Api-Key"); !slices.Equal(key, tc.wantKey) {
				t.Errorf("upstream X-Api-Key = %q, want %q", key, tc.wantKey)
			}

			select {
			case <-sink.ended:
			case <-time.After(time.Second):
				t.Fatal("session end was not audited")
			}

			trail, err := json.Marshal(sink.snapshot())
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(trail, []byte("k-123")) {
				t.Errorf("the trail holds the upstream credential: %s", trail)
			}
			if !bytes.Contains(trail, []byte("mine")) {
				t.Errorf("the trail does not hold the metadata the client sent: %s", trail)
			}
		})
	}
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
