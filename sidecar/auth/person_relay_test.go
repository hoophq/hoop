package auth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pgauth "github.com/hoophq/libhoop/v2/codec/postgres/auth"

	"github.com/hoophq/hoop/sidecar/audit"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	// The relay builds a postgres lane's codec from the registry.
	_ "github.com/hoophq/hoop/sidecar/codec/postgres"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

// startRelay serves cfg on a loopback port, as the daemon would, until the
// test ends.
func startRelay(t *testing.T, cfg proxy.Config) *proxy.Server {
	t.Helper()

	cfg.Listen = "127.0.0.1:0"
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	srv, err := proxy.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() { cancel(); srv.Close() })

	deadline := time.Now().Add(2 * time.Second)
	for srv.Addr() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the relay did not bind")
		}

		time.Sleep(time.Millisecond)
	}

	return srv
}

// sessionEvents waits for one session to end and returns its events.
func sessionEvents(t *testing.T, sink *audit.MemorySink) []audit.Event {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for {
		events := sink.Events()
		if slices.ContainsFunc(events, func(e audit.Event) bool { return e.Kind == audit.KindSessionEnd }) {
			return events
		}

		if time.Now().After(deadline) {
			t.Fatalf("no session end recorded: %+v", events)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// trustingPostgres is an upstream that accepts every login, as a server
// with trust or certificate authentication does, and keeps the user of
// each.
type trustingPostgres struct {
	ln net.Listener

	mu    sync.Mutex
	users []string
}

func startTrustingPostgres(t *testing.T) *trustingPostgres {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	p := &trustingPostgres{ln: ln}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go p.serve(conn)
		}
	}()

	return p
}

func (p *trustingPostgres) serve(conn net.Conn) {
	defer conn.Close()

	params, _, err := pgauth.ReadStartup(conn)
	if err != nil {
		return
	}

	p.mu.Lock()
	p.users = append(p.users, params["user"])
	p.mu.Unlock()

	for _, msg := range [][]byte{pgauth.AuthOk(), pgauth.ParameterStatus("server_version", "16.2"),
		pgauth.BackendKeyData(4242, 777), pgauth.ReadyForQuery()} {
		if _, err := conn.Write(msg); err != nil {
			return
		}
	}

	_, _ = io.Copy(io.Discard, conn)
}

func (p *trustingPostgres) logins() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.users)
}

// pgLogin logs in to the relay as user, with no password, and reports
// whether the relay let it in.
func pgLogin(t *testing.T, addr net.Addr, user string) bool {
	t.Helper()

	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := conn.Write(pgauth.Startup(map[string]string{"user": user, "database": "appdb"})); err != nil {
		t.Fatal(err)
	}

	for {
		typ, _, err := pgauth.ReadBackend(conn)
		if err != nil {
			t.Fatalf("the login of %s got no answer: %v", user, err)
		}

		switch typ {
		case pgauth.TagReadyForQuery:
			return true
		case pgauth.TagErrorResponse:
			return false
		}
	}
}

// A pooled postgres lane, through the relay and its login driver. The
// client types a user that names nobody.
//
// With an owner the login is the owner's: the entry is read for the owner,
// the upstream sees the owner's user, and the session is recorded under the
// owner with the typed user beside it. With no owner a shared credential
// logs in as before, under the typed user; a per-person one is refused,
// even when the client types a person's name.
func TestAPooledPostgresLoginIsTheOwners(t *testing.T) {
	perPerson := daemon.CredentialEntry{Name: "own", Source: daemon.SourceVault, User: "{person}", Path: "secret/data/{person}"}
	shared := daemon.CredentialEntry{Name: "own", Source: daemon.SourceVault, User: "app", Path: "secret/data/app"}

	for _, tc := range []struct {
		name, owner, typed string
		entry              daemon.CredentialEntry
		loggedIn           bool
		principal, upUser  string
		metadata           map[string]string
	}{
		{"an owner", "alice@acme.com", "placeholder", perPerson, true, "alice@acme.com", "alice@acme.com",
			map[string]string{"login_user": "placeholder", "credential": "own", "upstream_user": "alice@acme.com"}},
		{"no owner, a shared credential", "", "placeholder", shared, true, "placeholder", "app",
			map[string]string{"credential": "own", "upstream_user": "app"}},
		{"no owner, and the client types a person", "", "alice@acme.com", perPerson, false, "alice@acme.com", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := startTrustingPostgres(t)
			sink := audit.NewMemorySink(64)

			lc := daemon.ListenerConfig{Name: "appdb", Protocol: "postgres", Listen: ":1", Upstream: "h:1",
				Credentials: &daemon.CredentialsConfig{
					Pool:   []daemon.CredentialEntry{tc.entry},
					Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: "own"}}},
				}}

			a, err := buildLaneAuth(lc, "appdb", daemon.AuthDeps{Owner: tc.owner, Log: slog.New(slog.DiscardHandler)},
				map[string]daemon.CredentialSource{daemon.SourceVault: &entrySource{}})
			if err != nil {
				t.Fatal(err)
			}

			srv := startRelay(t, proxy.Config{
				Upstream:         upstream.ln.Addr().String(),
				Protocol:         inspect.Postgres,
				Connection:       "appdb",
				Audit:            sink,
				DenyWriter:       proxy.ProtocolDenyWriter{},
				SelectCredential: a.Credential,
				Owner:            tc.owner,
			})

			if got := pgLogin(t, srv.Addr(), tc.typed); got != tc.loggedIn {
				t.Fatalf("logged in = %v, want %v", got, tc.loggedIn)
			}

			var violations []string
			for _, e := range sessionEvents(t, sink) {
				if e.Principal != tc.principal {
					t.Errorf("%s principal = %q, want %q", e.Kind, e.Principal, tc.principal)
				}

				if e.Kind == audit.KindSessionStart && !maps.Equal(e.Metadata, tc.metadata) {
					t.Errorf("session_start metadata = %v, want %v", e.Metadata, tc.metadata)
				}

				if e.Kind == audit.KindViolation {
					violations = append(violations, e.Rule)
				}
			}

			if tc.loggedIn {
				if got := upstream.logins(); !slices.Equal(got, []string{tc.upUser}) || len(violations) != 0 {
					t.Errorf("the upstream saw the logins %q and the trail holds %q; want one login as %q", got, violations, tc.upUser)
				}

				return
			}

			if got := upstream.logins(); len(got) != 0 || !slices.Equal(violations, []string{"credential"}) {
				t.Errorf("the upstream saw the logins %q and the trail holds %q; want no login and one violation under rule credential", got, violations)
			}
		})
	}
}

// seenRequest is what a TLS upstream saw of one request.
type seenRequest struct{ path, certificate string }

// certificateUpstream is an https upstream that asks for a client
// certificate and keeps, for every request, its path and the subject of the
// certificate its connection offered.
func certificateUpstream(t *testing.T) (*httptest.Server, func() []seenRequest) {
	t.Helper()

	var (
		mu   sync.Mutex
		seen []seenRequest
	)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := seenRequest{path: r.URL.Path}
		if len(r.TLS.PeerCertificates) > 0 {
			req.certificate = r.TLS.PeerCertificates[0].Subject.CommonName
		}

		mu.Lock()
		seen = append(seen, req)
		mu.Unlock()

		_, _ = io.WriteString(w, "ok")
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	return srv, func() []seenRequest {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(seen)
	}
}

// httpExchange writes one request on conn for person and returns the status
// of the answer.
func httpExchange(t *testing.T, conn net.Conn, br *bufio.Reader, path, person string) int {
	t.Helper()

	if _, err := io.WriteString(conn, "GET "+path+" HTTP/1.1\r\nHost: api\r\nX-User: "+person+"\r\n\r\n"); err != nil {
		t.Fatalf("%s: %v", path, err)
	}

	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("%s: no answer: %v", path, err)
	}
	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, resp.Body)

	return resp.StatusCode
}

// An http lane makes one upstream handshake per client connection, with the
// certificate of the person the first request names. On that connection a
// request for another person would ride the first person's TLS identity: it
// is refused under rule credential, and nothing of it reaches the upstream.
// The first person's requests passed, and the other person's own
// connection offers their own certificate.
func TestAnHTTPConnectionKeepsOnePersonsCertificate(t *testing.T) {
	dir := t.TempDir()
	personKeypair(t, dir, "alice@acme.com")
	personKeypair(t, dir, "bob@acme.com")

	upstream, seen := certificateUpstream(t)
	addr := upstream.Listener.Addr().String()

	lc := daemon.ListenerConfig{Name: "api", Protocol: "http", Listen: ":1", Upstream: addr,
		IdentityHeader: "X-User", UpstreamTLS: &daemon.TLSConfig{InsecureSkipVerify: true}}
	a := certificateLane(t, lc, dir, "")

	sink := audit.NewMemorySink(64)
	srv := startRelay(t, proxy.Config{
		Upstream:         addr,
		UpstreamTLS:      &tls.Config{InsecureSkipVerify: true},
		Protocol:         inspect.HTTP,
		Connection:       "api",
		Audit:            sink,
		DenyWriter:       proxy.ProtocolDenyWriter{},
		CredentialHeader: "x-user",
		RequestIdentity:  proxy.HeaderIdentity{},
		SelectCredential: a.Credential,
		CodecFactory: func() inspect.Codec {
			return codechttp.New(codechttp.Options{CredentialHeader: "x-user", Swap: a.Swap})
		},
	})

	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)

	for _, path := range []string{"/alice/1", "/alice/2"} {
		if status := httpExchange(t, conn, br, path, "alice@acme.com"); status != http.StatusOK {
			t.Fatalf("%s: status %d", path, status)
		}
	}

	if status := httpExchange(t, conn, br, "/bob/on-the-connection-of-alice", "bob@acme.com"); status != http.StatusForbidden {
		t.Errorf("a request for another person's certificate: status %d, want 403", status)
	}

	conn.Close()

	var violations []string
	for _, e := range sessionEvents(t, sink) {
		if e.Kind == audit.KindViolation {
			violations = append(violations, e.Rule+": "+e.Message)
		}
	}

	if len(violations) != 1 || !strings.HasPrefix(violations[0], "credential: ") ||
		!strings.Contains(violations[0], "another client certificate than the one the upstream connection offered") {
		t.Errorf("violations = %q, want one under rule credential that names the certificate", violations)
	}

	// Bob's own connection offers Bob's certificate.
	own, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()

	_ = own.SetDeadline(time.Now().Add(5 * time.Second))

	if status := httpExchange(t, own, bufio.NewReader(own), "/bob/1", "bob@acme.com"); status != http.StatusOK {
		t.Fatalf("/bob/1: status %d", status)
	}

	want := []seenRequest{{"/alice/1", "alice@acme.com"}, {"/alice/2", "alice@acme.com"}, {"/bob/1", "bob@acme.com"}}
	if got := seen(); !slices.Equal(got, want) {
		t.Errorf("the upstream saw %v, want %v", got, want)
	}
}

// The value of an opa_decision credential reaches the upstream header and
// nothing else: not the answer the client reads, not a log line of the
// lane, the relay or the process, and not an audit event. The lane's policy
// endpoint answers the statement queries too, with the same value.
func TestTheDecisionValueReachesTheUpstreamAndNothingElse(t *testing.T) {
	for _, tc := range []struct{ credential, want string }{
		{"decided", decisionSecret + "|"},
		{"bearer", "the-clients-own|" + decisionSecret},
	} {
		t.Run(tc.credential, func(t *testing.T) { decisionValueLeaks(t, tc.credential, tc.want) })
	}
}

// decisionValueLeaks runs one request through a lane whose policy names
// credential, and requires the upstream to see want as its
// "X-API-Key|Authorization" and nothing else to hold the value. The
// client's own X-API-Key leaves only when the credential is not written
// into it.
func decisionValueLeaks(t *testing.T, credential, want string) {
	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))

	previous := slog.Default()
	slog.SetDefault(log)
	t.Cleanup(func() { slog.SetDefault(previous) })

	var (
		mu  sync.Mutex
		got []string
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("X-API-Key")+"|"+r.Header.Get("Authorization"))
		mu.Unlock()

		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(upstream.Close)

	opa, _ := opaAnswering(t, `{"allow":true,"credential":"`+credential+`","credential_value":"`+decisionSecret+`"}`)
	a := decisionLane(t, "http", opa, &logged)
	a.log = log

	sink := audit.NewMemorySink(64)
	srv := startRelay(t, proxy.Config{
		Upstream:         strings.TrimPrefix(upstream.URL, "http://"),
		Protocol:         inspect.HTTP,
		Connection:       "api",
		Policy:           opa,
		Audit:            sink,
		DenyWriter:       proxy.ProtocolDenyWriter{},
		Logger:           log,
		SelectCredential: a.Credential,
		// The lane captures the headers the credential is written into,
		// and the bodies: the gate decodes the head after the swap.
		CodecFactory: func() inspect.Codec {
			return codechttp.New(codechttp.Options{Swap: a.Swap, Headers: []string{"x-api-key", "authorization"}, CaptureBody: true})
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

	answer, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasPrefix(answer, []byte("HTTP/1.1 200")) {
		t.Fatalf("answer = %q", answer)
	}

	mu.Lock()
	seen := slices.Clone(got)
	mu.Unlock()

	if !slices.Equal(seen, []string{want}) {
		t.Fatalf("the upstream saw X-API-Key|Authorization = %q, want %q", seen, want)
	}

	trail, err := json.Marshal(sessionEvents(t, sink))
	if err != nil {
		t.Fatal(err)
	}

	for where, text := range map[string][]byte{"the answer": answer, "the log": logged.Bytes(), "the audit trail": trail} {
		if bytes.Contains(text, []byte(decisionSecret)) {
			t.Errorf("%s holds the value: %s", where, text)
		}
	}

	// The trail did record this session, with the credential's name.
	if !bytes.Contains(trail, []byte(`"credential":"`+credential+`"`)) || !bytes.Contains(trail, []byte("/v1/items")) {
		t.Errorf("the trail does not hold the request and the credential's name: %s", trail)
	}
}
