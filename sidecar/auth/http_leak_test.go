package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

// keyedUpstream is an http upstream that keeps the X-API-Key and the
// Authorization of every request, and answers 401 when refuse is set, as a
// server does for a key it revoked.
func keyedUpstream(t *testing.T, refuse bool) (*httptest.Server, func() []string) {
	t.Helper()

	var (
		mu   sync.Mutex
		seen []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("X-API-Key")+"|"+r.Header.Get("Authorization"))
		mu.Unlock()

		if refuse {
			w.Header().Set("WWW-Authenticate", `Basic realm="api"`)
			http.Error(w, "this credential was revoked", http.StatusUnauthorized)

			return
		}

		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(seen)
	}
}

// httpLeakLane is an http lane whose pool holds entry, read from src.
func httpLeakLane(t *testing.T, entry daemon.CredentialEntry, src daemon.CredentialSource) *laneAuth {
	t.Helper()

	lc := daemon.ListenerConfig{Name: "api", Protocol: "http", Listen: ":1", Upstream: "h:1",
		Credentials: &daemon.CredentialsConfig{
			Pool:   []daemon.CredentialEntry{entry},
			Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: entry.Name}}},
		}}

	built, err := buildLaneAuth(lc, "api", daemon.AuthDeps{}, map[string]daemon.CredentialSource{daemon.SourceVault: src})
	if err != nil {
		t.Fatal(err)
	}

	return built.(*laneAuth)
}

// httpLeakExchange sends one request with the client's own credentials
// through a relay in front of upstream, and returns every byte the client
// received, the log and the audit trail.
func httpLeakExchange(t *testing.T, a *laneAuth, upstream *httptest.Server) (answer, logged, trail []byte) {
	t.Helper()

	log, out := captureLog(t)
	a.log = log

	sink := audit.NewMemorySink(64)
	srv := startRelay(t, proxy.Config{
		Upstream:         strings.TrimPrefix(upstream.URL, "http://"),
		Protocol:         inspect.HTTP,
		Connection:       "api",
		Audit:            sink,
		DenyWriter:       proxy.ProtocolDenyWriter{},
		Logger:           log,
		SelectCredential: a.Credential,
		// The lane captures the headers the credential is written into,
		// and the bodies: the gate decodes the head after the swap.
		CodecFactory: func() inspect.Codec {
			return codechttp.New(codechttp.Options{Swap: a.Swap, SwapHeaders: []string{"X-API-Key"},
				Headers: []string{"x-api-key", "authorization"}, CaptureBody: true})
		},
	})

	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	request := "GET /v1/items HTTP/1.1\r\nHost: api\r\nX-API-Key: the-clients-own\r\nAuthorization: Bearer the-clients-own\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}

	if answer, err = io.ReadAll(conn); err != nil {
		t.Fatal(err)
	}

	if trail, err = json.Marshal(sessionEvents(t, sink)); err != nil {
		t.Fatal(err)
	}

	return answer, out.sessionClosed(t, 1), trail
}

// A pooled http lane, through the relay and its codec. The secret reaches
// the upstream in the header the entry gives it, in base64 when the
// credential is Basic, and nothing else holds it in either form: not the
// answer the client reads, not a log line, not an audit event. An upstream
// that refuses the credential changes none of that.
func TestAnHTTPLaneLeaksNoSecret(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte("app:" + leakSecret))

	for _, tc := range []struct {
		name  string
		entry daemon.CredentialEntry
		// want is the upstream's "X-API-Key|Authorization".
		want string
	}{
		{"basic", daemon.CredentialEntry{Name: "api", Source: daemon.SourceVault, User: "app", Path: "secret/data/api"},
			"the-clients-own|Basic " + basic},
		{"bearer", daemon.CredentialEntry{Name: "api", Source: daemon.SourceVault, Path: "secret/data/api"},
			"the-clients-own|Bearer " + leakSecret},
		{"a named header", daemon.CredentialEntry{Name: "api", Source: daemon.SourceVault, Path: "secret/data/api",
			ValueKey: "key", Header: "X-API-Key"}, leakSecret + "|"},
	} {
		for _, refuse := range []bool{false, true} {
			name, status := tc.name, "HTTP/1.1 200"
			if refuse {
				name, status = name+", and the upstream refuses it", "HTTP/1.1 401"
			}

			t.Run(name, func(t *testing.T) {
				upstream, seen := keyedUpstream(t, refuse)

				answer, logged, trail := httpLeakExchange(t, httpLeakLane(t, tc.entry, markedSource{}), upstream)
				if !bytes.HasPrefix(answer, []byte(status)) {
					t.Fatalf("answer = %q, want %s", answer, status)
				}

				// The upstream did receive the secret.
				if got := seen(); !slices.Equal(got, []string{tc.want}) {
					t.Fatalf("the upstream saw X-API-Key|Authorization = %q, want %q", got, tc.want)
				}

				forms := leakForms(map[string][]byte{
					"the secret":                    []byte(leakSecret),
					"the user and the secret":       []byte("app:" + leakSecret),
					"the secret after a Basic user": []byte(":" + leakSecret),
				})

				requireNoLeak(t, forms, map[string][]byte{"the client": answer, "the log": logged, "the audit trail": trail})

				if !bytes.Contains(trail, []byte(`"credential":"api"`)) || !bytes.Contains(trail, []byte("/v1/items")) {
					t.Errorf("the trail does not hold the request and the credential's name: %s", trail)
				}
			})
		}
	}
}

// A store that fails refuses the request. The lane logs the cause, and
// neither the client nor the audit trail gets it; nothing is forwarded.
func TestAnHTTPLaneLeaksNoStoreFailure(t *testing.T) {
	upstream, seen := keyedUpstream(t, false)

	entry := daemon.CredentialEntry{Name: "api", Source: daemon.SourceVault, Path: "secret/data/api"}
	a := httpLeakLane(t, entry, markedSource{fail: errors.New(storeFailure)})

	answer, logged, trail := httpLeakExchange(t, a, upstream)
	if !bytes.HasPrefix(answer, []byte("HTTP/1.1 403")) {
		t.Fatalf("answer = %q, want 403", answer)
	}

	requireNoLeak(t, leakForms(map[string][]byte{"the cause of the failure": []byte(storeFailure)}),
		map[string][]byte{"the client": answer, "the audit trail": trail})

	if !bytes.Contains(logged, []byte(storeFailure)) {
		t.Errorf("the log does not hold the cause of the refusal: %s", logged)
	}

	if got := seen(); len(got) != 0 || !bytes.Contains(trail, []byte(`"rule":"credential"`)) {
		t.Errorf("the upstream saw %q and the trail is %s; want nothing forwarded and a violation under rule credential", got, trail)
	}
}
