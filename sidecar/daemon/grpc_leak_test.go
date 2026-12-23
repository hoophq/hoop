package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// leakSecret is the secret of the lane's credential in the leak tests. No
// other text of a test holds it.
const leakSecret = "pw-9f2c-leak-marker"

// leakTestAuth is a pooled lane whose credential holds leakSecret, written
// into header as value makes it. fail, when set, is what the selection
// answers instead. The methods a test never reaches stay on the nil
// embedded interface.
type leakTestAuth struct {
	LaneAuth
	header string
	value  func(secret string) string
	fail   error
}

func (a leakTestAuth) Credential(context.Context) (Credential, error) {
	if a.fail != nil {
		return Credential{}, a.fail
	}

	return Credential{Name: "key", Password: leakSecret}, nil
}

func (a leakTestAuth) UpstreamHeader(cred Credential) codechttp.SwapResult {
	return codechttp.SwapResult{Header: a.header, Value: a.value(cred.Password)}
}

func (a leakTestAuth) Swap(ctx context.Context) (codechttp.SwapResult, error) {
	cred, err := a.Credential(ctx)
	if err != nil {
		return codechttp.SwapResult{}, err
	}

	return a.UpstreamHeader(cred), nil
}

func (leakTestAuth) PoolSize() int { return 1 }

// captureLog makes a JSON logger at Debug level the process logger until
// the test ends, and returns it with what it writes.
func captureLog(t *testing.T) (*slog.Logger, *syncBuffer) {
	t.Helper()

	out := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))

	previous := slog.Default()
	slog.SetDefault(log)
	t.Cleanup(func() { slog.SetDefault(previous) })

	return log, out
}

// leakForms is each value as a surface could hold it: as it is, in base64
// (JSON writes bytes so, and Basic sends them so) and in hex.
func leakForms(values map[string][]byte) map[string][]byte {
	forms := make(map[string][]byte, 3*len(values))

	for name, v := range values {
		forms[name] = v
		forms[name+", in base64"] = []byte(base64.StdEncoding.EncodeToString(v))
		forms[name+", in hex"] = []byte(hex.EncodeToString(v))
	}

	return forms
}

// requireNoLeak fails for every surface that holds a form of the secret.
func requireNoLeak(t *testing.T, forms, surfaces map[string][]byte) {
	t.Helper()

	for where, text := range surfaces {
		for form, needle := range forms {
			if bytes.Contains(text, needle) {
				t.Errorf("%s holds %s: %q", where, form, text)
			}
		}
	}
}

// grpcLeakExchange runs one RPC, with credentials of the client's own,
// through a pooled grpc lane in front of upstream. It returns the status of
// the RPC, everything the client received, the log and the audit trail.
func grpcLeakExchange(t *testing.T, auth LaneAuth, upstream http.Handler) (status string, received, logged, trail []byte) {
	t.Helper()

	log, out := captureLog(t)

	upstreamAddr, stopUpstream := startGRPCTestH2C(t, upstream)
	defer stopUpstream()

	sink := newGRPCTestMemorySink()

	server, _, err := buildGRPCServer(lane{
		cfg: ListenerConfig{
			Name:     "pooled",
			Protocol: "grpc",
			Listen:   "127.0.0.1:0",
			Upstream: upstreamAddr,
			// The lane captures the metadata the credential is written into.
			GRPC: &GRPCCodecConfig{Metadata: []string{"x-api-key", "authorization"}},
		},
		name: "pooled",
		auth: auth,
	}, AuditConfig{}, sink, nil, log)
	if err != nil {
		t.Fatal(err)
	}

	laneAddr, stopLane := startGRPCTestServer(t, server)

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

	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	received = fmt.Appendf(nil, "%v\n%s\n%v", resp.Header, body, resp.Trailer)

	if status = resp.Trailer.Get("Grpc-Status"); status == "" {
		status = resp.Header.Get("Grpc-Status")
	}

	select {
	case <-sink.ended:
	case <-time.After(time.Second):
		t.Fatal("session end was not audited")
	}

	// The lane is stopped before the log is read: no line is still to come.
	stopLane()

	if trail, err = json.Marshal(sink.snapshot()); err != nil {
		t.Fatal(err)
	}

	return status, received, []byte(out.String()), trail
}

// A pooled grpc lane, through the daemon's own server. The secret reaches
// the upstream in the header the credential names, in base64 when it is
// Basic, and nothing else holds it in either form: not the headers, the
// messages or the trailers the client receives, not a log line, not an
// audit event. An upstream that refuses the credential changes none of
// that.
func TestAGRPCLaneLeaksNoSecret(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte("app:" + leakSecret))

	for _, tc := range []struct {
		name, header string
		value        func(secret string) string
		// sentIn and want are the upstream header and its value.
		sentIn, want string
	}{
		{"a named header", "x-api-key", func(s string) string { return s }, "X-Api-Key", leakSecret},
		{"a bearer token", "", func(s string) string { return "Bearer " + s }, "Authorization", "Bearer " + leakSecret},
		{"basic", "", func(s string) string {
			return "Basic " + base64.StdEncoding.EncodeToString([]byte("app:"+s))
		}, "Authorization", "Basic " + basic},
	} {
		for _, refuse := range []bool{false, true} {
			name, wantStatus := tc.name, "0"
			if refuse {
				name, wantStatus = name+", and the upstream refuses it", "16"
			}

			t.Run(name, func(t *testing.T) {
				var (
					mu   sync.Mutex
					seen []string
				)

				upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					seen = append(seen, r.Header.Get(tc.sentIn))
					mu.Unlock()

					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "application/grpc")

					if refuse {
						w.Header().Set("Grpc-Status", "16")
						w.Header().Set("Grpc-Message", "invalid authentication credentials")
						w.WriteHeader(http.StatusOK)

						return
					}

					w.Header().Set("Trailer", "Grpc-Status")
					w.WriteHeader(http.StatusOK)
					w.Header().Set("Grpc-Status", "0")
				})

				auth := leakTestAuth{header: tc.header, value: tc.value}

				status, received, logged, trail := grpcLeakExchange(t, auth, upstream)
				if status != wantStatus {
					t.Fatalf("grpc-status = %q, want %q; the client received %s", status, wantStatus, received)
				}

				// The upstream did receive the secret.
				mu.Lock()
				got := slices.Clone(seen)
				mu.Unlock()

				if !slices.Equal(got, []string{tc.want}) {
					t.Fatalf("the upstream saw %s = %q, want %q", tc.sentIn, got, tc.want)
				}

				forms := leakForms(map[string][]byte{
					"the secret":                    []byte(leakSecret),
					"the user and the secret":       []byte("app:" + leakSecret),
					"the secret after a Basic user": []byte(":" + leakSecret),
				})

				requireNoLeak(t, forms, map[string][]byte{"the client": received, "the log": logged, "the audit trail": trail})

				// The trail did record this RPC, with the credential's name
				// and the metadata the client sent.
				for _, want := range []string{`"credential":"key"`, "/test.v1.Echo/Say", "mine"} {
					if !bytes.Contains(trail, []byte(want)) {
						t.Errorf("the trail does not hold %s: %s", want, trail)
					}
				}
			})
		}
	}
}

// A selection that fails for a reason that is no refusal is told to
// nobody: its text may quote what a store answered. The client and the
// trail get "login refused", and nothing is forwarded.
func TestAGRPCLaneLeaksNoSelectionFailure(t *testing.T) {
	var reached atomic.Bool
	upstream := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) })

	auth := leakTestAuth{fail: errors.New("the store answered 500: " + leakSecret)}

	status, received, logged, trail := grpcLeakExchange(t, auth, upstream)
	if status != "16" || !bytes.Contains(received, []byte("login refused")) {
		t.Fatalf("grpc-status = %q, want 16 and login refused; the client received %s", status, received)
	}

	requireNoLeak(t, leakForms(map[string][]byte{"the secret": []byte(leakSecret)}),
		map[string][]byte{"the client": received, "the log": logged, "the audit trail": trail})

	if reached.Load() || !bytes.Contains(trail, []byte(`"rule":"credential"`)) {
		t.Errorf("the upstream was reached = %v and the trail is %s; want nothing forwarded and a violation under rule credential",
			reached.Load(), trail)
	}
}

// An http lane built as Run builds it, whose pool entry writes X-API-Key.
// A client that holds a key of its own sends it in that header, and a vault
// fills the same key into the path. When the swap is refused on the first
// request of the connection, the key is in no audit event, no log line and
// not in the answer; the row still names the request.
func TestARefusedHTTPSwapLeaksNoPoolHeaderKey(t *testing.T) {
	// No token shape: only the pool's header says it is a credential.
	const key = "billing-key-of-the-carol-team"

	log, logged := captureLog(t)
	upstream := newRecordingUpstream(t)
	sink := audit.NewMemorySink(64)

	auth := leakTestAuth{fail: fmt.Errorf("%w: no credential rule matches this listener", codectypes.ErrLoginRefused)}

	ln := lane{name: "api", auth: auth, cfg: ListenerConfig{Name: "api", Protocol: "http",
		Listen: "127.0.0.1:0", Upstream: strings.TrimPrefix(upstream.URL, "http://"),
		Credentials: &CredentialsConfig{
			Pool: []CredentialEntry{{Name: "key", Source: SourceVault, Path: "secret/data/api",
				ValueKey: "key", Header: "X-API-Key"}},
			Select: SelectConfig{Rules: []CredentialRule{{Credential: "key"}}},
		}}}
	ln.codecFactory = authCodecFactory(ln.cfg, nil, auth, nil)

	srv, err := buildServer(ln, AuditConfig{}, sink, nil, nil, log)
	if err != nil {
		t.Fatalf("buildServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() { _ = srv.Serve(ctx) }()

	head := "POST /v1/keys/" + key + "/rotate HTTP/1.1\r\nHost: h\r\nX-API-Key: " + key + "\r\nConnection: close\r\n\r\n"

	status, body := rawRequest(t, waitForAddr(t, srv), head)
	if status != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %q", status, body)
	}

	sessionStarts(t, sink, 1)
	srv.Close()

	trail, err := json.Marshal(sink.Events())
	if err != nil {
		t.Fatal(err)
	}

	requireNoLeak(t, leakForms(map[string][]byte{"the client's key": []byte(key)}),
		map[string][]byte{"the client": []byte(body), "the log": []byte(logged.String()), "the audit trail": trail})

	if !bytes.Contains(trail, []byte(`"statement":"POST /v1/keys/[redacted]/rotate"`)) {
		t.Errorf("the trail does not name the refused request: %s", trail)
	}

	if got := upstream.received(); len(got) != 0 {
		t.Errorf("the refused request reached the upstream: %v", got)
	}
}
