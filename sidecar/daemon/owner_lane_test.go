package daemon

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/session"
)

// personTestAuth is a pooled lane's auth that records the person each
// selection ran for. The methods a test never reaches stay on the nil
// embedded interface.
type personTestAuth struct {
	LaneAuth

	mu      sync.Mutex
	persons []string
}

func (a *personTestAuth) record(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.persons = append(a.persons, session.PersonFrom(ctx))
}

func (a *personTestAuth) seen() []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	return slices.Clone(a.persons)
}

func (a *personTestAuth) Credential(ctx context.Context) (Credential, error) {
	a.record(ctx)

	return Credential{Name: "key"}, nil
}

func (a *personTestAuth) Swap(ctx context.Context) (codechttp.SwapResult, error) {
	a.record(ctx)

	return codechttp.SwapResult{Value: "Bearer upstream"}, nil
}

func (*personTestAuth) UpstreamHeader(Credential) codechttp.SwapResult {
	return codechttp.SwapResult{Value: "Bearer upstream"}
}

func (*personTestAuth) PoolSize() int { return 1 }

// sessionStarts waits for n sessions to end, then returns the principal of
// every session_start, in order.
func sessionStarts(t *testing.T, sink *audit.MemorySink, n int) []string {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for {
		var starts []string
		ended := 0

		for _, e := range sink.Events() {
			switch e.Kind {
			case audit.KindSessionStart:
				starts = append(starts, e.Principal)
			case audit.KindSessionEnd:
				ended++
			}
		}

		if ended >= n {
			return starts
		}

		if time.Now().After(deadline) {
			t.Fatalf("%d of %d sessions ended: %+v", ended, n, sink.Events())
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// startHTTPLane serves an http lane built the way Run builds it.
func startHTTPLane(t *testing.T, ln lane, sink audit.Sink) string {
	t.Helper()

	srv, err := buildServer(ln, AuditConfig{}, sink, nil, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("buildServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() { _ = srv.Serve(ctx) }()

	return waitForAddr(t, srv)
}

// On a pooled http lane the credential is selected for the caller the
// identity header names, when the lane dials and on every request. A
// request that names nobody is the owner's: the session is recorded under
// the owner, and the lane's auth selects for the owner.
func TestAPooledHTTPLaneSelectsForTheCallerAndRecordsTheOwner(t *testing.T) {
	upstream := newRecordingUpstream(t)
	auth := &personTestAuth{}
	sink := audit.NewMemorySink(64)

	ln := lane{name: "api", auth: auth, owner: "owner@acme.com", cfg: ListenerConfig{Name: "api", Protocol: "http",
		Listen: "127.0.0.1:0", Upstream: strings.TrimPrefix(upstream.URL, "http://"), IdentityHeader: "X-User"}}
	ln.codecFactory = authCodecFactory(ln.cfg, nil, auth, nil)

	addr := startHTTPLane(t, ln, sink)

	if status, _ := rawRequest(t, addr, "GET /a HTTP/1.1\r\nHost: h\r\nX-User:  alice@acme.com \r\nConnection: close\r\n\r\n"); status != http.StatusOK {
		t.Fatalf("the named caller's request: status %d", status)
	}

	if status, _ := rawRequest(t, addr, "GET /b HTTP/1.1\r\nHost: h\r\nConnection: close\r\n\r\n"); status != http.StatusOK {
		t.Fatalf("the request that names nobody: status %d", status)
	}

	if got, want := sessionStarts(t, sink, 2), []string{"alice@acme.com", "owner@acme.com"}; !slices.Equal(got, want) {
		t.Errorf("sessions were recorded under %q, want %q", got, want)
	}

	// Each connection selects twice: when it dials, and for its request.
	// With no caller the context names the owner the connection carries, or
	// nobody, and the lane's auth selects for the owner either way.
	got := auth.seen()
	if len(got) != 4 || got[0] != "alice@acme.com" || got[1] != "alice@acme.com" {
		t.Fatalf("selections ran for %q; want the named caller twice, then the connection that names nobody twice", got)
	}

	for _, person := range got[2:] {
		if person != "" && person != "owner@acme.com" {
			t.Errorf("a request that names nobody was selected for %q", person)
		}
	}
}

// A caller token names the lane's caller, not a person: the session keeps
// the token's name and the credential is not selected for it.
func TestACallerTokenNameIsNotAPerson(t *testing.T) {
	upstream := newRecordingUpstream(t)

	tokens := filepath.Join(t.TempDir(), "tokens")
	if err := os.WriteFile(tokens, []byte(goodToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	auth := &personTestAuth{}
	sink := audit.NewMemorySink(64)

	lanes := []lane{{name: "api", auth: auth, owner: "owner@acme.com", cfg: ListenerConfig{Name: "api", Protocol: "http",
		Listen: "127.0.0.1:0", Upstream: strings.TrimPrefix(upstream.URL, "http://"),
		CallerToken: &CallerTokenConfig{File: tokens, Name: "claude-agents"}}}}
	lanes[0].codecFactory = authCodecFactory(lanes[0].cfg, nil, auth, nil)

	if _, err := openCallerTokens(lanes, nil); err != nil {
		t.Fatal(err)
	}

	addr := startHTTPLane(t, lanes[0], sink)

	if status, _ := rawRequest(t, addr, getWith("/a", "X-Hoop-Token: "+goodToken)); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}

	if got, want := sessionStarts(t, sink, 1), []string{"claude-agents"}; !slices.Equal(got, want) {
		t.Errorf("the session was recorded under %q, want the caller token's name %q", got, want)
	}

	got := auth.seen()
	if len(got) != 2 {
		t.Fatalf("selections ran for %q; want one when the lane dials and one for the request", got)
	}

	for _, person := range got {
		if person != "" && person != "owner@acme.com" {
			t.Errorf("the credential was selected for %q, the name of a caller token", person)
		}
	}
}

// A lane with no pool is not changed by an owner: its sessions stay
// anonymous until something names the caller.
func TestALaneWithNoPoolIsNotChangedByAnOwner(t *testing.T) {
	upstream := newRecordingUpstream(t)

	cfg, err := LoadConfigBytes([]byte(`{"owner":"alice@acme.com","listeners":[{"name":"api","protocol":"http",
		"listen":"127.0.0.1:0","upstream":"` + strings.TrimPrefix(upstream.URL, "http://") + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	lanes, err := buildLanes(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	sink := audit.NewMemorySink(64)
	addr := startHTTPLane(t, lanes[0], sink)

	if status, _ := rawRequest(t, addr, "GET /a HTTP/1.1\r\nHost: h\r\nConnection: close\r\n\r\n"); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}

	if got, want := sessionStarts(t, sink, 1), []string{session.AnonymousPrincipal}; !slices.Equal(got, want) {
		t.Errorf("the session was recorded under %q, want %q", got, want)
	}
}

// On a pooled grpc lane the credential is selected for the caller the
// identity header names. An RPC that names nobody is recorded under the
// owner; with no owner it stays anonymous, as before.
func TestAPooledGRPCLaneSelectsForTheCallerAndRecordsTheOwner(t *testing.T) {
	for _, tc := range []struct {
		name, owner, caller string
		wantPerson          string
		wantPrincipal       string
	}{
		{"a named caller", "owner@acme.com", "alice@acme.com", "alice@acme.com", "alice@acme.com"},
		{"nobody, with an owner", "owner@acme.com", "", "", "owner@acme.com"},
		{"nobody, with no owner", "", "", "", session.AnonymousPrincipal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstreamAddr, stopUpstream := startGRPCTestH2C(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/grpc")
				w.Header().Set("Trailer", "Grpc-Status")
				w.WriteHeader(http.StatusOK)
				w.Header().Set("Grpc-Status", "0")
			}))
			defer stopUpstream()

			auth := &personTestAuth{}
			sink := newGRPCTestMemorySink()

			server, _, err := buildGRPCServer(lane{
				cfg: ListenerConfig{Name: "pooled", Protocol: "grpc", Listen: "127.0.0.1:0", Upstream: upstreamAddr,
					IdentityHeader: "x-user"},
				name:  "pooled",
				auth:  auth,
				owner: tc.owner,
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
			if tc.caller != "" {
				req.Header.Set("X-User", tc.caller)
			}

			resp, err := transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()

			select {
			case <-sink.ended:
			case <-time.After(time.Second):
				t.Fatal("session end was not audited")
			}

			if got := auth.seen(); !slices.Equal(got, []string{tc.wantPerson}) {
				t.Errorf("the credential was selected for %q, want %q", got, tc.wantPerson)
			}

			for _, e := range sink.snapshot() {
				if e.Kind == audit.KindSessionStart && e.Principal != tc.wantPrincipal {
					t.Errorf("the RPC was recorded under %q, want %q", e.Principal, tc.wantPrincipal)
				}
			}
		})
	}
}

// The owner is not a rule: a document that changes it is reported as the
// other restart-bound keys are, and never applied to half of the lanes.
func TestAnOwnerChangeIsRestartBound(t *testing.T) {
	rl, buf := testReloader(t, reloadBase)

	owned := editJSON(t, reloadBase, `"log_level": "info"`, `"log_level": "info", "owner": "alice@acme.com"`)
	if got := handleWith(rl, buf, owned); got != reloadRestart {
		t.Fatalf("outcome = %v, want restart; log:\n%s", got, buf)
	}

	if !strings.Contains(rl.lastReason, "restart to apply it") {
		t.Errorf("the reason does not say to restart: %q", rl.lastReason)
	}
}
