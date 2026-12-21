package proxy_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hoophq/hoop/sidecar/audit"
	_ "github.com/hoophq/hoop/sidecar/codec/all"
	httpcodec "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/proxy"
	"github.com/hoophq/hoop/sidecar/session"
)

func pgQuery(sql string) []byte {
	var b bytes.Buffer
	b.WriteByte('Q')
	binary.Write(&b, binary.BigEndian, uint32(len(sql)+5))
	b.WriteString(sql)
	b.WriteByte(0)
	return b.Bytes()
}

// echoUpstream accepts one connection and echoes everything back, recording
// what it received so a test can assert nothing was forwarded on a denial.
type echoUpstream struct {
	ln       net.Listener
	mu       sync.Mutex
	received []byte
	reply    []byte
}

func newEchoUpstream(t *testing.T, reply []byte) *echoUpstream {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("upstream listen: %v", err)
	}
	u := &echoUpstream{ln: ln, reply: reply}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						u.mu.Lock()
						u.received = append(u.received, buf[:n]...)
						u.mu.Unlock()
						out := u.reply
						if out == nil {
							out = buf[:n]
						}
						if _, werr := c.Write(out); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return u
}

func (u *echoUpstream) addr() string { return u.ln.Addr().String() }

func (u *echoUpstream) got() []byte {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]byte(nil), u.received...)
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func startServer(t *testing.T, cfg proxy.Config) *proxy.Server {
	t.Helper()
	cfg.Listen = "127.0.0.1:0"
	if cfg.Logger == nil {
		cfg.Logger = quietLogger()
	}
	s, err := proxy.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	go func() {
		close(ready)
		_ = s.Serve(ctx)
	}()
	<-ready

	// Serve binds asynchronously; wait for the address.
	deadline := time.Now().Add(2 * time.Second)
	for s.Addr() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.Addr() == nil {
		t.Fatal("server did not bind")
	}

	t.Cleanup(func() { cancel(); s.Close() })
	return s
}

func denyDrops(t *testing.T) *policy.Rules {
	t.Helper()
	r, err := policy.NewRules([]policy.Rule{{
		Name:       "no-destructive",
		Type:       policy.MatchOperation,
		Operations: []inspect.Operation{inspect.OpDrop},
		Message:    "destructive statements are not permitted on appdb",
	}})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}
	return r
}

func TestAllowedTrafficIsRelayed(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)

	srv := startServer(t, proxy.Config{
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Policy:     denyDrops(t),
		Audit:      sink,
	})

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	msg := pgQuery("SELECT name FROM customers")
	if _, err := c.Write(msg); err != nil {
		t.Fatalf("write: %v", err)
	}

	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if !bytes.Equal(buf, msg) {
		t.Error("relayed bytes differ from what was sent")
	}
	if !bytes.Equal(up.got(), msg) {
		t.Error("upstream received different bytes")
	}
}

// The load-bearing assertion: on a denial the upstream must receive NOTHING.
func TestDeniedStatementNeverReachesUpstream(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)

	srv := startServer(t, proxy.Config{
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Policy:     denyDrops(t),
		Audit:      sink,
		DenyWriter: proxy.ProtocolDenyWriter{},
	})

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	if _, err := c.Write(pgQuery("DROP TABLE customers")); err != nil {
		t.Fatalf("write: %v", err)
	}

	// The client must receive a Postgres ErrorResponse carrying the message.
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 512)
	n, _ := c.Read(buf)
	got := string(buf[:n])

	if n == 0 {
		t.Fatal("connection closed with no explanation; the user cannot tell why")
	}
	if buf[0] != 'E' {
		t.Errorf("first byte = %q, want 'E' (ErrorResponse)", buf[0])
	}
	if !strings.Contains(got, "destructive statements are not permitted on appdb") {
		t.Errorf("error frame does not carry the operator message: %q", got)
	}

	// Give the relay a moment, then confirm the upstream saw nothing.
	time.Sleep(100 * time.Millisecond)
	if len(up.got()) != 0 {
		t.Errorf("upstream received %d bytes on a denied statement", len(up.got()))
	}

	// And the violation is on the record.
	var violations int
	for _, ev := range sink.Events() {
		if ev.Kind == audit.KindViolation {
			violations++
			if ev.Message != "destructive statements are not permitted on appdb" {
				t.Errorf("violation message = %q", ev.Message)
			}
		}
	}
	if violations != 1 {
		t.Errorf("violations recorded = %d, want 1", violations)
	}
}

// A client that is gone before its denial is written never learns why the
// connection ended, and the relay used to drop the socket error with it.
// The log line is the only trace of that, so the relay must write it.
func TestUndeliveredDenyFrameIsLogged(t *testing.T) {
	up := newEchoUpstream(t, nil)
	logs := &syncBuffer{}
	pol := &decidingPolicy{started: make(chan struct{}, 1), verdict: make(chan policy.Verdict)}
	srv := startServer(t, proxy.Config{
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Policy:     pol,
		DenyWriter: proxy.ProtocolDenyWriter{},
		Logger:     slog.New(slog.NewJSONHandler(logs, nil)),
	})

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := c.Write(pgQuery("DROP TABLE customers")); err != nil {
		t.Fatalf("write: %v", err)
	}
	<-pol.started
	// Reset instead of a FIN, so the relay's next write fails outright: a
	// write after a FIN still lands in the kernel buffer and reports
	// nothing.
	if err := c.(*net.TCPConn).SetLinger(0); err != nil {
		t.Fatalf("linger: %v", err)
	}
	c.Close()
	time.Sleep(50 * time.Millisecond)
	pol.verdict <- policy.Deny("drops", "no drops on appdb")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(logs.String(), "session closed") {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), `"deny frame not delivered"`) {
		t.Fatalf("the relay did not report the undelivered deny frame:\n%s", logs.String())
	}
}

func TestSessionAuditLifecycle(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)

	srv := startServer(t, proxy.Config{
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Audit:      sink,
		IdentityFn: func(net.Conn) session.Identity {
			return session.Identity{Subject: "alice@example.com"}
		},
	})

	c, _ := net.Dial("tcp", srv.Addr().String())
	c.Write(pgQuery("SELECT 1"))
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	io.ReadFull(c, make([]byte, len(pgQuery("SELECT 1"))))
	c.Close()

	// Wait for the session-end event.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if hasKind(sink.Events(), audit.KindSessionEnd) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	events := sink.Events()
	if !hasKind(events, audit.KindSessionStart) {
		t.Error("no session_start recorded")
	}
	if !hasKind(events, audit.KindStatement) {
		t.Error("no statement recorded")
	}
	if !hasKind(events, audit.KindSessionEnd) {
		t.Error("no session_end recorded")
	}
	for _, ev := range events {
		if ev.Principal != "alice@example.com" {
			t.Errorf("event %s has principal %q; identity must reach the audit trail",
				ev.Kind, ev.Principal)
		}
	}
}

// identityLane is an http lane that names its caller from X-Forwarded-User,
// with the codec lifting the same header the relay peeks.
func identityLane(upstream string, sink audit.Sink) proxy.Config {
	return proxy.Config{
		Upstream:   upstream,
		Protocol:   inspect.HTTP,
		Connection: "api",
		Audit:      sink,
		CodecFactory: func() inspect.Codec {
			return httpcodec.New(httpcodec.Options{CredentialHeader: "X-Forwarded-User"})
		},
		CredentialHeader: "X-Forwarded-User",
		RequestIdentity:  proxy.HeaderIdentity{},
	}
}

// viaLine matches the Via header the relay adds to every request it
// forwards, so a test can compare the rest of the bytes exactly.
var viaLine = regexp.MustCompile(`Via: 1\.1 hoop-[0-9a-f]+\r\n`)

// An http lane behind an authenticating proxy names its principal in a
// header. Before the relay read it, every http session was "anonymous"
// while the same key on a grpc lane worked, and nothing said why.
//
// The head is split across two writes with a pause between them so the
// peek has to grow past the first segment; the body follows the blank line
// in the second write so it must reach the upstream intact behind the head.
func TestHTTPIdentityHeaderNamesThePrincipal(t *testing.T) {
	up := newEchoUpstream(t, []byte("HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n"))
	sink := audit.NewMemorySink(64)

	srv := startServer(t, identityLane(up.addr(), sink))

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	const head1 = "POST /users HTTP/1.1\r\nHost: api\r\nx-forwarded-user: alice@example.com\r\n"
	const head2 = "Content-Type: text/plain\r\nContent-Length: 5\r\n\r\n"
	const body = "hello"
	if _, err := c.Write([]byte(head1)); err != nil {
		t.Fatalf("write: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := c.Write([]byte(head2 + body)); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	resp := make([]byte, 512)
	n, _ := c.Read(resp)
	if !strings.HasPrefix(string(resp[:n]), "HTTP/1.1 204") {
		t.Fatalf("response = %q; the request never came back through the relay", resp[:n])
	}
	c.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !hasKind(sink.Events(), audit.KindSessionEnd) {
		time.Sleep(10 * time.Millisecond)
	}

	got := string(up.got())
	if !viaLine.MatchString(got) {
		t.Errorf("upstream received %q with no Via from the relay", got)
	}
	if got := viaLine.ReplaceAllString(got, ""); got != head1+head2+body {
		t.Errorf("upstream received %q; the peek must not consume or reorder the request", got)
	}
	events := sink.Events()
	for _, k := range []audit.Kind{audit.KindSessionStart, audit.KindStatement, audit.KindSessionEnd} {
		if !hasKind(events, k) {
			t.Errorf("no %s recorded", k)
		}
	}
	for _, ev := range events {
		if ev.Principal != "alice@example.com" {
			t.Errorf("event %s has principal %q; the identity header must reach the audit trail",
				ev.Kind, ev.Principal)
		}
	}
}

// Envoy pools upstream connections, so alice's and bob's requests arrive on
// one socket. Each must be recorded under its own caller, in its own
// session, with the connection left open between them.
func TestHTTPPooledConnectionAttributesEachCaller(t *testing.T) {
	const ok = "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n"
	up := newEchoUpstream(t, []byte(ok))
	sink := audit.NewMemorySink(64)
	srv := startServer(t, identityLane(up.addr(), sink))

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	for _, user := range []string{"alice@example.com", "bob@example.com"} {
		req := "GET /api/v1/namespaces/prod/secrets HTTP/1.1\r\nHost: api\r\nX-Forwarded-User: " + user + "\r\n\r\n"
		if _, err := c.Write([]byte(req)); err != nil {
			t.Fatalf("write: %v", err)
		}
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, len(ok))
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != ok {
			t.Fatalf("%s: response %q, %v", user, buf, err)
		}
	}
	c.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && countKind(sink.Events(), audit.KindSessionEnd) < 2 {
		time.Sleep(10 * time.Millisecond)
	}

	sessions := map[session.ID]string{}
	for _, ev := range sink.Events() {
		if ev.Kind != audit.KindStatement {
			continue
		}
		if p, seen := sessions[ev.SessionID]; seen && p != ev.Principal {
			t.Errorf("session %s holds statements from %q and %q", ev.SessionID, p, ev.Principal)
		}
		sessions[ev.SessionID] = ev.Principal
	}
	principals := map[string]bool{}
	for _, p := range sessions {
		principals[p] = true
	}
	if len(sessions) != 2 || !principals["alice@example.com"] || !principals["bob@example.com"] {
		t.Errorf("statement sessions = %v, want one for alice and one for bob", sessions)
	}
}

// An http lane swaps per request in its codec, so the relay resolves the
// lane's credential once for the session record. A lane whose credential
// does not resolve still opens the session, and names none.
func TestHTTPSessionStartNamesTheCredential(t *testing.T) {
	const ok = "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n"
	cases := []struct {
		name   string
		choose func(context.Context) (proxy.Credential, error)
		want   map[string]string
	}{
		{"resolved", func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{Name: "lane", User: "svc", Password: "pw"}, nil
		}, map[string]string{"credential": "lane", "upstream_user": "svc"}},
		{"not resolved", func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{}, fmt.Errorf("no credential rule matches: %w", proxy.ErrLoginRefused)
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := newEchoUpstream(t, []byte(ok))
			sink := audit.NewMemorySink(64)
			srv := startServer(t, proxy.Config{
				Upstream:         up.addr(),
				Protocol:         inspect.HTTP,
				Connection:       "api",
				Audit:            sink,
				SelectCredential: tc.choose,
			})

			c, err := net.Dial("tcp", srv.Addr().String())
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer c.Close()
			if _, err := c.Write([]byte("GET / HTTP/1.1\r\nHost: api\r\n\r\n")); err != nil {
				t.Fatalf("write: %v", err)
			}
			c.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, len(ok))
			if _, err := io.ReadFull(c, buf); err != nil || string(buf) != ok {
				t.Fatalf("response %q, %v", buf, err)
			}
			c.Close()
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) && !hasKind(sink.Events(), audit.KindSessionEnd) {
				time.Sleep(10 * time.Millisecond)
			}

			starts := 0
			for _, ev := range sink.Events() {
				if ev.Kind != audit.KindSessionStart {
					continue
				}
				starts++
				if !maps.Equal(ev.Metadata, tc.want) {
					t.Errorf("session_start metadata = %v, want %v", ev.Metadata, tc.want)
				}
			}
			if starts != 1 {
				t.Errorf("session_start rows = %d, want 1", starts)
			}
		})
	}
}

// certUpstream is a TLS origin that requires a client certificate. It
// reports the common name each connection offered and answers 204.
// dropFirst closes the first connection before it reads a byte, as an
// idle timeout does, and closes dropped.
func certUpstream(t *testing.T, dropFirst bool) (addr string, names <-chan string, dropped <-chan struct{}) {
	t.Helper()
	const ok = "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n"

	cfg, _ := relayCert(t)
	cfg.ClientAuth = tls.RequireAnyClientCert

	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatalf("upstream listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	offered := make(chan string, 4)
	closed := make(chan struct{})

	serve := func(c *tls.Conn, drop bool) {
		defer c.Close()

		err := c.Handshake()
		if drop {
			close(closed)
			return
		}
		if err != nil {
			return
		}

		offered <- c.ConnectionState().PeerCertificates[0].Subject.CommonName

		if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
			return
		}
		_, _ = io.WriteString(c, ok)
	}

	go func() {
		for n := 0; ; n++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c.(*tls.Conn), dropFirst && n == 0)
		}
	}()

	return ln.Addr().String(), offered, closed
}

// holdPolicy allows every statement once release is closed and the relay
// has had time to read what the upstream did meanwhile.
type holdPolicy struct{ release <-chan struct{} }

func (p holdPolicy) Evaluate(inspect.Statement) policy.Verdict {
	<-p.release
	time.Sleep(200 * time.Millisecond)

	return policy.Verdict{}
}

// An http lane offers the certificate its credential carries on every
// upstream connection it dials: the one at accept and the one that
// replaces it. Without a certificate the origin serves nothing.
func TestHTTPLaneOffersTheCredentialCertificate(t *testing.T) {
	client, _ := relayCert(t)
	cert := &client.Certificates[0]

	for _, tc := range []struct {
		name      string
		cred      proxy.Credential
		dropFirst bool
		served    bool
	}{
		{"at accept", proxy.Credential{Name: "tls", Cert: cert}, false, true},
		{"on the redial", proxy.Credential{Name: "tls", Cert: cert}, true, true},
		{"no certificate", proxy.Credential{Name: "tls"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, names, dropped := certUpstream(t, tc.dropFirst)
			cfg := proxy.Config{
				Upstream:    addr,
				Protocol:    inspect.HTTP,
				Connection:  "api",
				UpstreamTLS: &tls.Config{InsecureSkipVerify: true},
				SelectCredential: func(context.Context) (proxy.Credential, error) {
					return tc.cred, nil
				},
			}
			if tc.dropFirst {
				// The request is held until the upstream closed the
				// connection dialed for it, so it leaves on a second one.
				cfg.Policy = holdPolicy{release: dropped}
			}
			srv := startServer(t, cfg)

			c, err := net.Dial("tcp", srv.Addr().String())
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))

			if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: api\r\n\r\n"); err != nil {
				t.Fatalf("write: %v", err)
			}

			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			served := err == nil && resp.StatusCode == http.StatusNoContent
			if served != tc.served {
				t.Fatalf("served = %v (%v), want %v", served, err, tc.served)
			}
			if !tc.served {
				return
			}

			select {
			case name := <-names:
				if name != "relay.test" {
					t.Errorf("the upstream saw certificate %q, want relay.test", name)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("the upstream saw no certificate")
			}
		})
	}
}

// A request with no identity header, or one that names nobody (blank,
// Unicode spaces, repeated blank lines joined as ", "), runs as the
// connection: anonymous here, the mTLS subject on a lane that verified
// one. The proxy in front vouched for no one, so the request is served
// under no name, and never under the caller a previous request on the same
// pooled connection named.
func TestHTTPRequestNamingNobodyRunsAsTheConnection(t *testing.T) {
	const ok = "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n"
	lane := func(t *testing.T) (*echoUpstream, *audit.MemorySink, net.Conn) {
		t.Helper()
		up := newEchoUpstream(t, []byte(ok))
		sink := audit.NewMemorySink(64)
		cfg := identityLane(up.addr(), sink)
		cfg.DenyWriter = proxy.ProtocolDenyWriter{}
		srv := startServer(t, cfg)
		c, err := net.Dial("tcp", srv.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { c.Close() })
		return up, sink, c
	}
	exchange := func(t *testing.T, c net.Conn, req string) string {
		t.Helper()
		if _, err := c.Write([]byte(req)); err != nil {
			t.Fatalf("write: %v", err)
		}
		if err := c.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatalf("set read deadline: %v", err)
		}
		buf := make([]byte, 512)
		n, _ := c.Read(buf)
		return string(buf[:n])
	}
	nobody := []struct{ name, header string }{
		{"absent", ""},
		{"spaces", "X-Forwarded-User:   \r\n"},
		{"no-break space", "X-Forwarded-User: \u00a0\r\n"},
		{"ideographic space", "X-Forwarded-User: \u3000\r\n"},
		{"repeated blank lines", "X-Forwarded-User: \r\nX-Forwarded-User: \r\n"},
	}
	for _, tc := range nobody {
		t.Run(tc.name, func(t *testing.T) {
			up, sink, c := lane(t)
			req := "GET / HTTP/1.1\r\nHost: api\r\n" + tc.header + "\r\n"
			if got := exchange(t, c, req); got != ok {
				t.Fatalf("response = %q, want the upstream's %q", got, ok)
			}
			if sent := viaLine.ReplaceAllString(string(up.got()), ""); sent != req {
				t.Errorf("upstream received %q, want the request as sent", sent)
			}
			for _, ev := range sink.Events() {
				if ev.Principal != session.AnonymousPrincipal {
					t.Errorf("event %s has principal %q, want anonymous", ev.Kind, ev.Principal)
				}
			}
		})
	}

	// A pooling proxy sends a headerless request after a named caller: it
	// closes alice's session and runs in an anonymous one.
	t.Run("after a named caller", func(t *testing.T) {
		up, sink, c := lane(t)
		const named = "GET / HTTP/1.1\r\nHost: api\r\nX-Forwarded-User: alice@example.com\r\n\r\n"
		const bare = "GET / HTTP/1.1\r\nHost: api\r\n\r\n"
		if got := exchange(t, c, named); got != ok {
			t.Fatalf("named request: response = %q", got)
		}
		if got := exchange(t, c, bare); got != ok {
			t.Fatalf("headerless request: response = %q, want %q", got, ok)
		}
		if sent := viaLine.ReplaceAllString(string(up.got()), ""); sent != named+bare {
			t.Errorf("upstream received %q, want both requests", sent)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && countKind(sink.Events(), audit.KindSessionEnd) < 2 {
			time.Sleep(10 * time.Millisecond)
		}
		// One row per request and one per response.
		var principals []string
		for _, ev := range sink.Events() {
			if ev.Kind == audit.KindStatement {
				principals = append(principals, ev.Principal)
			}
		}
		want := []string{"alice@example.com", "alice@example.com", session.AnonymousPrincipal, session.AnonymousPrincipal}
		if !slices.Equal(principals, want) {
			t.Errorf("statements filed under %v, want %v", principals, want)
		}
		if countKind(sink.Events(), audit.KindSessionEnd) != 2 {
			t.Errorf("want alice's session closed and the anonymous one opened on the same connection")
		}
	})
}

func countKind(events []audit.Event, k audit.Kind) int {
	n := 0
	for _, e := range events {
		if e.Kind == k {
			n++
		}
	}
	return n
}

// Turning identity_header on must refuse no request the lane accepted
// without it. The HTTP codec's head limit is 1 MiB (net/http's
// DefaultMaxHeaderBytes), and the peek reads to the same limit. A 200 KiB
// head, larger than any single read buffer, carries its principal through;
// a head past 1 MiB is refused.
//
// The codec applies its limit to a head it is still ASSEMBLING, so one that
// lands whole in a single read past 1 MiB slips through it; the peek is the
// stricter of the two on that one edge, by design, and this test does not
// pin the codec's leniency.
func TestHTTPIdentityPeekAcceptsWhatTheCodecAccepts(t *testing.T) {
	reply := []byte("HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n")
	padded := func(size int) string {
		head := "GET / HTTP/1.1\r\nHost: api\r\nx-forwarded-user: alice@example.com\r\n"
		const line = "X-Pad: "
		for len(head)+len(line)+2+4 < size {
			n := min(size-len(head)-len(line)-2-4, 4000)
			head += line + strings.Repeat("p", n) + "\r\n"
		}
		return head + "\r\n"
	}
	send := func(t *testing.T, addr, head string) (string, bool) {
		t.Helper()
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer c.Close()
		if _, err := c.Write([]byte(head)); err != nil {
			return "", false
		}
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 256)
		n, err := c.Read(buf)
		return string(buf[:n]), err == nil
	}

	t.Run("200 KiB head is accepted with its principal", func(t *testing.T) {
		up := newEchoUpstream(t, reply)
		sink := audit.NewMemorySink(64)
		srv := startServer(t, identityLane(up.addr(), sink))
		got, ok := send(t, srv.Addr().String(), padded(200<<10))
		if !ok || !strings.HasPrefix(got, "HTTP/1.1 204") {
			t.Fatalf("response = %q; a head the codec accepts was refused by the identity peek", got)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && !hasKind(sink.Events(), audit.KindStatement) {
			time.Sleep(10 * time.Millisecond)
		}
		for _, ev := range sink.Events() {
			if ev.Principal != "alice@example.com" {
				t.Errorf("event %s has principal %q", ev.Kind, ev.Principal)
			}
		}
	})

	t.Run("head past 1 MiB is refused", func(t *testing.T) {
		up := newEchoUpstream(t, reply)
		srv := startServer(t, identityLane(up.addr(), nil))
		got, ok := send(t, srv.Addr().String(), padded((1<<20)+4096))
		if ok && strings.HasPrefix(got, "HTTP/1.1 204") {
			t.Fatalf("an oversized head reached the upstream and was answered")
		}
		if len(up.got()) != 0 {
			t.Errorf("upstream received %d bytes of a refused head", len(up.got()))
		}
	})
}

// The header is the operator's word for who is calling. On a lane whose
// relay never reads it, accepting the key would leave every session
// anonymous with no hint why.
func TestCredentialHeaderRefusedOffHTTP(t *testing.T) {
	_, err := proxy.NewServer(proxy.Config{
		Listen:           "127.0.0.1:0",
		Upstream:         "127.0.0.1:1",
		Protocol:         inspect.Postgres,
		CredentialHeader: "x-user",
		RequestIdentity:  proxy.HeaderIdentity{},
	})
	if err == nil {
		t.Fatal("credential header accepted on a postgres lane")
	}
}

// If the codec lifted one header and the relay peeked another, the first
// request and every later one would resolve different callers, and each
// connection would rotate sessions on its second request.
func TestCredentialHeaderMustMatchTheCodec(t *testing.T) {
	cfg := identityLane("127.0.0.1:1", nil)
	cfg.Listen = "127.0.0.1:0"
	cfg.CredentialHeader = "Authorization"
	if _, err := proxy.NewServer(cfg); err == nil {
		t.Fatal("a relay peeking Authorization accepted a codec lifting X-Forwarded-User")
	}
}

// A lane that is the authentication needs a credential to check and a codec
// that checks it before forwarding. gate.New refuses both on every
// connection; the relay refuses them once, at startup.
func TestAuthenticatesCallerIsRefusedWithoutACheck(t *testing.T) {
	if _, err := proxy.NewServer(proxy.Config{
		Listen:              "127.0.0.1:0",
		Upstream:            "127.0.0.1:1",
		Protocol:            inspect.HTTP,
		AuthenticatesCaller: true,
	}); err == nil {
		t.Error("AuthenticatesCaller accepted on a lane that reads no credential")
	}

	cfg := identityLane("127.0.0.1:1", nil) // its codec lifts the header, and checks nothing
	cfg.Listen = "127.0.0.1:0"
	cfg.AuthenticatesCaller = true
	if _, err := proxy.NewServer(cfg); err == nil {
		t.Error("AuthenticatesCaller accepted with a codec that cannot check a caller")
	}
}

func hasKind(events []audit.Event, k audit.Kind) bool {
	for _, e := range events {
		if e.Kind == k {
			return true
		}
	}
	return false
}

// Response-side masking must rewrite bytes on the way back to the client.
type emailMasker struct{}

func (emailMasker) Mask(data []byte) ([]byte, []string, int) {
	const target = "ada@example.com"
	n := bytes.Count(data, []byte(target))
	if n == 0 {
		return data, nil, 0
	}
	return bytes.ReplaceAll(data, []byte(target), []byte("[REDACTED]")), []string{"email"}, n
}

func (m emailMasker) MaskCell(_ string, value []byte) ([]byte, []string, int) {
	return m.Mask(value)
}

// bufferingResponseCodec models a reframer that withholds a result row before
// a later response statement is denied. Flush with a nil masker is the
// discard/reset signal; a normal flush receives the configured masker.
type bufferingResponseCodec struct {
	held        []byte
	ready       chan struct{}
	readyOnce   *sync.Once
	discarded   chan struct{}
	discardOnce *sync.Once
}

func (*bufferingResponseCodec) Protocol() inspect.Protocol { return inspect.HTTP }

func (*bufferingResponseCodec) Decode(
	dir inspect.Direction,
	data []byte,
) ([]inspect.Statement, int, error) {
	if dir == inspect.FromServer && string(data) == "deny-response" {
		return []inspect.Statement{{
			Protocol:  inspect.HTTP,
			Direction: inspect.FromServer,
			Operation: inspect.OpDrop,
			Text:      "DROP TABLE protected",
		}}, len(data), nil
	}
	return nil, len(data), nil
}

func (c *bufferingResponseCodec) Rewrite(
	data []byte,
	_ func(string, []byte) []byte,
) ([]byte, inspect.ReframeResult, error) {
	c.held = append(c.held, data...)
	c.readyOnce.Do(func() { close(c.ready) })
	return nil, inspect.ReframeResult{}, nil
}

func (c *bufferingResponseCodec) Flush(mask func(string, []byte) []byte) []byte {
	if mask == nil {
		c.discardOnce.Do(func() { close(c.discarded) })
	}
	out := append([]byte(nil), c.held...)
	c.held = nil
	return out
}

// unsafeArrayCodec models the libhoop ClickHouse reframer contract for a
// string-bearing container it cannot safely rebuild while masking.
type unsafeArrayCodec struct{}

func (*unsafeArrayCodec) Protocol() inspect.Protocol { return inspect.ClickHouse }
func (*unsafeArrayCodec) Decode(
	_ inspect.Direction,
	data []byte,
) ([]inspect.Statement, int, error) {
	return nil, len(data), nil
}
func (*unsafeArrayCodec) Rewrite(
	_ []byte,
	_ func(string, []byte) []byte,
) ([]byte, inspect.ReframeResult, error) {
	return nil, inspect.ReframeResult{}, fmt.Errorf(
		"%w: masking cannot rebuild column \"emails\" with type Array(String)",
		inspect.ErrStreamUnsafe,
	)
}
func (*unsafeArrayCodec) Flush(func(string, []byte) []byte) []byte { return nil }

func stagedResponseUpstream(t *testing.T, ready <-chan struct{}) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("upstream listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()

		var request [1]byte
		if _, err := io.ReadFull(c, request[:]); err != nil {
			return
		}
		if _, err := c.Write([]byte("held-row")); err != nil {
			return
		}
		select {
		case <-ready:
		case <-time.After(3 * time.Second):
			return
		}
		_, _ = c.Write([]byte("deny-response"))
	}()
	return ln.Addr().String()
}

// Masking runs on HTTP, which carries body length in a header the relay
// forwards as a unit. The gate refuses it on the length-prefixed binary
// protocols, where substitution would desynchronize the client. See
// gate.TestMaskingIsRefusedOnLengthPrefixedProtocols.
func TestResponseMasking(t *testing.T) {
	body := "ada@example.com"
	resp := "HTTP/1.1 200 OK\r\nContent-Length: 15\r\n\r\n" + body
	up := newEchoUpstream(t, []byte(resp))
	sink := audit.NewMemorySink(64)

	srv := startServer(t, proxy.Config{
		Upstream: up.addr(),
		Protocol: inspect.HTTP,
		Audit:    sink,
		Masker:   emailMasker{},
	})

	c, _ := net.Dial("tcp", srv.Addr().String())
	defer c.Close()
	c.Write([]byte("GET /users HTTP/1.1\r\nHost: h\r\n\r\n"))

	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 256)
	n, _ := c.Read(buf)
	got := string(buf[:n])

	if strings.Contains(got, "ada@example.com") {
		t.Errorf("the sensitive value reached the client: %q", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Errorf("response was not masked: %q", got)
	}
}

func TestResponseDenialDiscardsBufferedReframedRows(t *testing.T) {
	ready := make(chan struct{})
	discarded := make(chan struct{})
	var readyOnce, discardOnce sync.Once

	srv := startServer(t, proxy.Config{
		Upstream:   stagedResponseUpstream(t, ready),
		Protocol:   inspect.HTTP,
		Policy:     denyDrops(t),
		Masker:     emailMasker{},
		DenyWriter: proxy.ProtocolDenyWriter{},
		CodecFactory: func() inspect.Codec {
			return &bufferingResponseCodec{
				ready:       ready,
				readyOnce:   &readyOnce,
				discarded:   discarded,
				discardOnce: &discardOnce,
			}
		},
	})

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	if _, err := c.Write([]byte{'q'}); err != nil {
		t.Fatalf("write request: %v", err)
	}

	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read denial: %v", err)
	}
	if !bytes.Contains(got, []byte("destructive statements are not permitted")) {
		t.Fatalf("response omitted the policy denial: %q", got)
	}
	if bytes.Contains(got, []byte("held-row")) {
		t.Fatalf("buffered result row followed the denial: %q", got)
	}
	select {
	case <-discarded:
	default:
		t.Fatal("response denial did not reset the reframer")
	}
}

func TestUnsafeClickHouseRewriteReturnsNativeDenial(t *testing.T) {
	const cleartext = "cleartext@example.com"
	up := newEchoUpstream(t, []byte(cleartext))
	srv := startServer(t, proxy.Config{
		Upstream:   up.addr(),
		Protocol:   inspect.ClickHouse,
		Masker:     emailMasker{},
		DenyWriter: proxy.ProtocolDenyWriter{},
		CodecFactory: func() inspect.Codec {
			return &unsafeArrayCodec{}
		},
	})

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	if _, err := c.Write([]byte{'q'}); err != nil {
		t.Fatalf("write request: %v", err)
	}

	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read denial: %v", err)
	}
	packetCode, n := binary.Uvarint(got)
	if n <= 0 || packetCode != 2 {
		t.Fatalf("response does not start with a ClickHouse Exception packet: %x", got)
	}
	if len(got) < n+4 || binary.LittleEndian.Uint32(got[n:n+4]) != 497 {
		t.Fatalf("response does not carry ClickHouse ACCESS_DENIED 497: %x", got)
	}
	if !bytes.Contains(got, []byte("Array(String)")) {
		t.Fatalf("native denial omitted the unsafe column reason: %q", got)
	}
	if bytes.Contains(got, []byte(cleartext)) {
		t.Fatalf("unsafe response reached the client after the denial: %q", got)
	}
}

func TestUpstreamUnreachableIsRecorded(t *testing.T) {
	sink := audit.NewMemorySink(16)
	srv := startServer(t, proxy.Config{
		// Port 1 on loopback refuses immediately.
		Upstream:    "127.0.0.1:1",
		Protocol:    inspect.Postgres,
		Audit:       sink,
		DialTimeout: 500 * time.Millisecond,
	})

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if hasKind(sink.Events(), audit.KindError) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("an unreachable upstream produced no error event")
}

func TestMaxConnsRefusesRatherThanQueues(t *testing.T) {
	up := newEchoUpstream(t, nil)
	srv := startServer(t, proxy.Config{
		Upstream: up.addr(),
		Protocol: inspect.Postgres,
		MaxConns: 1,
	})

	first, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("first dial: %v", err)
	}
	defer first.Close()
	first.Write(pgQuery("SELECT 1"))
	first.SetReadDeadline(time.Now().Add(2 * time.Second))
	io.ReadFull(first, make([]byte, 6))

	second, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		return // refused at connect is also acceptable
	}
	defer second.Close()

	// The server accepts then closes at once when at capacity, so a read
	// returns EOF rather than data.
	second.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, err := second.Read(make([]byte, 16)); err == nil && n > 0 {
		t.Error("a connection beyond MaxConns was served")
	}
}

func TestStatsCountConnectionsAndDenials(t *testing.T) {
	up := newEchoUpstream(t, nil)
	srv := startServer(t, proxy.Config{
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Policy:     denyDrops(t),
		DenyWriter: proxy.ProtocolDenyWriter{},
	})

	c, _ := net.Dial("tcp", srv.Addr().String())
	c.Write(pgQuery("DROP TABLE t"))
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	c.Read(make([]byte, 256))
	c.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, total, denied := srv.Stats(); total >= 1 && denied >= 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, total, denied := srv.Stats()
	t.Errorf("Stats = (total=%d, denied=%d), want at least (1, 1)", total, denied)
}

// A config error must surface at startup, not on the first connection.
func TestNewServerValidatesConfig(t *testing.T) {
	cases := map[string]proxy.Config{
		"no listen":   {Upstream: "h:1", Protocol: inspect.Postgres},
		"no upstream": {Listen: ":0", Protocol: inspect.Postgres},
		"no protocol": {Listen: ":0", Upstream: "h:1"},
		"bad protocol": {
			Listen: ":0", Upstream: "h:1", Protocol: "unsupported",
		},
	}
	for name, cfg := range cases {
		if _, err := proxy.NewServer(cfg); err == nil {
			t.Errorf("%s: NewServer accepted an invalid config", name)
		}
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	up := newEchoUpstream(t, nil)
	srv := startServer(t, proxy.Config{
		Upstream: up.addr(),
		Protocol: inspect.Postgres,
	})
	if err := srv.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// --- deny frames ---------------------------------------------------------

func TestPostgresErrorFrame(t *testing.T) {
	frame := proxy.PostgresError("nope")

	if frame[0] != 'E' {
		t.Fatalf("tag = %q, want 'E'", frame[0])
	}
	declared := binary.BigEndian.Uint32(frame[1:5])
	if int(declared) != len(frame)-1 {
		t.Errorf("declared length %d does not match frame length %d", declared, len(frame)-1)
	}
	if !bytes.Contains(frame, []byte("nope")) {
		t.Error("message missing from the frame")
	}
	// FATAL, not ERROR: the connection is closing, and ERROR would leave
	// psql waiting for a ReadyForQuery that never arrives.
	if !bytes.Contains(frame, []byte("FATAL")) {
		t.Error("severity is not FATAL")
	}
	if frame[len(frame)-1] != 0 {
		t.Error("field list is not NUL terminated")
	}
}

// The byte layout is asserted field by field rather than against a golden
// blob: a driver rejects the packet outright if the declared length is off by
// one, and a golden comparison would report "bytes differ" instead of naming
// which field drifted.
func TestMySQLErrorFrame(t *testing.T) {
	frame := proxy.MySQLError("nope")

	// Header: 3-byte little-endian payload length, then the sequence id.
	declared := int(frame[0]) | int(frame[1])<<8 | int(frame[2])<<16
	if declared != len(frame)-4 {
		t.Errorf("declared payload length %d does not match %d bytes of payload", declared, len(frame)-4)
	}
	// Sequence 1: the client's command was 0, and a reply numbered anything
	// else makes the driver report "commands out of sync" and drop the
	// message unread.
	if frame[3] != 1 {
		t.Errorf("sequence id = %d, want 1", frame[3])
	}
	if frame[4] != 0xFF {
		t.Errorf("payload marker = %#x, want 0xFF", frame[4])
	}
	// 1142 ER_TABLEACCESS_DENIED_ERROR, not 1045: 1045 is the handshake
	// failure and pools treat it as bad credentials.
	if code := binary.LittleEndian.Uint16(frame[5:7]); code != 1142 {
		t.Errorf("error code = %d, want 1142", code)
	}
	// The '#' marker and the SQLSTATE behind it exist only under
	// CLIENT_PROTOCOL_41, which every driver since MySQL 4.1 negotiates.
	if frame[7] != '#' {
		t.Errorf("sqlstate marker = %q, want '#'", frame[7])
	}
	if got := string(frame[8:13]); got != "42000" {
		t.Errorf("sqlstate = %q, want %q", got, "42000")
	}
	// The message runs to the end of the packet with no terminator.
	if got := string(frame[13:]); got != "nope" {
		t.Errorf("message = %q, want %q", got, "nope")
	}
}

// A message long enough to be cut must still be valid UTF-8. Cutting mid-rune
// puts a broken byte sequence on the wire and the CLI prints a replacement
// character where the operator's explanation should be.
func TestMySQLErrorTruncatesOnARuneBoundary(t *testing.T) {
	frame := proxy.MySQLError(strings.Repeat("é", 4000))

	msg := string(frame[13:])
	if utf8.RuneCountInString(msg) >= 4000 {
		t.Fatalf("message was not truncated: %d runes", utf8.RuneCountInString(msg))
	}
	if !utf8.ValidString(msg) {
		t.Error("truncation split a rune and produced invalid UTF-8")
	}
	declared := int(frame[0]) | int(frame[1])<<8 | int(frame[2])<<16
	if declared != len(frame)-4 {
		t.Errorf("declared payload length %d does not match %d bytes of payload", declared, len(frame)-4)
	}
}

func TestHTTPForbiddenFrame(t *testing.T) {
	frame := string(proxy.HTTPForbidden("nope"))

	if !strings.HasPrefix(frame, "HTTP/1.1 403 Forbidden\r\n") {
		t.Errorf("status line = %q", strings.SplitN(frame, "\r\n", 2)[0])
	}
	if !strings.Contains(frame, "Content-Length: 5\r\n") {
		t.Error("Content-Length is wrong or missing")
	}
	// Without Connection: close a keep-alive client waits for a second
	// response that never comes.
	if !strings.Contains(frame, "Connection: close") {
		t.Error("Connection: close missing")
	}
	if !strings.HasSuffix(frame, "nope\n") {
		t.Errorf("body = %q", frame)
	}
}

func TestDenyWriterDispatch(t *testing.T) {
	w := proxy.ProtocolDenyWriter{}
	for _, proto := range []inspect.Protocol{
		inspect.Postgres, inspect.MSSQL, inspect.MySQL, inspect.ClickHouse, inspect.HTTP,
	} {
		if len(w.Deny(proto, inspect.FromClient, "x")) == 0 {
			t.Errorf("%s produced no deny frame", proto)
		}
	}
	// gRPC is handled EXPLICITLY and still gets no frame: its denial is a
	// trailers-only response written by the lane that terminates HTTP/2
	// (ADR-0013), and injecting bytes into a multiplexed connection
	// mid-stream would corrupt it.
	if w.Deny(inspect.GRPC, inspect.FromClient, "x") != nil {
		t.Error("grpc produced a relay deny frame")
	}
	// A protocol with no shipped codec gets no frame: without a decoder
	// there is no statement to explain a denial about, and emitting bytes a
	// driver misparses is worse than closing.
	if w.Deny(inspect.Protocol("cassandra"), inspect.FromClient, "x") != nil {
		t.Error("an unsupported protocol produced a deny frame")
	}
}

func TestMongoDBDenyFrameUsesRequestID(t *testing.T) {
	frame := proxy.ProtocolDenyWriter{}.DenyStatement(inspect.Statement{
		Protocol:  inspect.MongoDB,
		Direction: inspect.FromClient,
		Metadata:  map[string]string{"mongodb.request_id": "-42"},
	}, "destructive commands are not permitted", "", nil)
	if len(frame) < 21 {
		t.Fatalf("MongoDB denial frame is %d bytes", len(frame))
	}
	if got := int32(binary.LittleEndian.Uint32(frame[8:12])); got != -42 {
		t.Errorf("responseTo = %d, want -42", got)
	}
	if got := int32(binary.LittleEndian.Uint32(frame[12:16])); got != 2013 {
		t.Errorf("opcode = %d, want OP_MSG (2013)", got)
	}
	if !bytes.Contains(frame, []byte("destructive commands are not permitted")) ||
		!bytes.Contains(frame, []byte("Unauthorized")) {
		t.Error("MongoDB denial omitted the operator message or command error name")
	}
}

func TestDenyFrameFallsBackToAGenericMessage(t *testing.T) {
	frame := proxy.ProtocolDenyWriter{}.Deny(inspect.Postgres, inspect.FromClient, "")
	if !bytes.Contains(frame, []byte("denied by policy")) {
		t.Error("an empty message produced no fallback text")
	}
}

// --- unix sockets ---------------------------------------------------------

// udsPath returns a socket path short enough for the platform's sun_path
// limit (104 bytes on darwin, 108 on linux). t.TempDir() under the default
// TMPDIR can exceed it on macOS, and the failure reads as "invalid argument".
func udsPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "uds")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "s.sock")
}

// startUnixServer is startServer for a listener whose address the caller
// chose. startServer overwrites Listen with 127.0.0.1:0, which is right for
// an ephemeral TCP port and wrong for a socket path.
func startUnixServer(t *testing.T, cfg proxy.Config) *proxy.Server {
	t.Helper()
	if cfg.Logger == nil {
		cfg.Logger = quietLogger()
	}
	s, err := proxy.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = s.Serve(ctx) }()

	// Serve binds asynchronously; wait for the socket to answer.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c, derr := net.Dial("unix", cfg.Listen); derr == nil {
			c.Close()
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	t.Cleanup(func() { cancel(); s.Close() })
	return s
}

// A unix socket is the tightest way to put Envoy in front of the relay:
// filesystem permissions decide who connects, and nothing on the network can
// reach it at all.
func TestUnixSocketRelaysTraffic(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sock := udsPath(t)

	startUnixServer(t, proxy.Config{
		Network:    "unix",
		Listen:     sock,
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Policy:     denyDrops(t),
		Audit:      audit.NewMemorySink(64),
		DenyWriter: proxy.ProtocolDenyWriter{},
	})

	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}
	defer c.Close()

	if _, err := c.Write(pgQuery("SELECT 1")); err != nil {
		t.Fatalf("write: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !bytes.Contains(up.got(), []byte("SELECT 1")) {
		time.Sleep(2 * time.Millisecond)
	}
	if got := up.got(); !bytes.Contains(got, []byte("SELECT 1")) {
		t.Errorf("upstream received %q, want it to contain SELECT 1", got)
	}
}

// Policy must not weaken because the transport changed. A denial over a unix
// socket has to stop the statement exactly as it does over TCP.
func TestUnixSocketStillDenies(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sock := udsPath(t)

	startUnixServer(t, proxy.Config{
		Network:    "unix",
		Listen:     sock,
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Policy:     denyDrops(t),
		Audit:      audit.NewMemorySink(64),
		DenyWriter: proxy.ProtocolDenyWriter{},
	})

	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}
	defer c.Close()

	if _, err := c.Write(pgQuery("DROP TABLE customers")); err != nil {
		t.Fatalf("write: %v", err)
	}

	reply := make([]byte, 256)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _ := c.Read(reply)
	if n == 0 || reply[0] != 'E' {
		t.Errorf("expected a pgwire ErrorResponse, got %q", reply[:n])
	}
	if len(up.got()) > 0 {
		t.Errorf("the denied statement reached the upstream: %q", up.got())
	}
}

// Go unlinks the socket on an orderly close, so only a SIGKILL, an OOM kill
// or `docker kill` leaves the file behind. Without this reclaim every restart
// after one of those fails with "bind: address already in use" until a human
// deletes a file, which is a bad way to spend an outage.
func TestUnixSocketReclaimsAStaleFile(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sock := udsPath(t)

	// A leftover socket file with nothing listening on it.
	stale, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if uln, ok := stale.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false) // reproduce the unclean exit
	}
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("test setup left no stale socket: %v", err)
	}

	startUnixServer(t, proxy.Config{
		Network:    "unix",
		Listen:     sock,
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Policy:     denyDrops(t),
		Audit:      audit.NewMemorySink(64),
	})

	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("dial after reclaim: %v", err)
	}
	c.Close()
}

// The reclaim must not steal a socket someone is answering on. Two relays
// sharing one path would split a client's connections between them at random,
// which is worse than refusing to start.
func TestUnixSocketRefusesToStealALiveSocket(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sock := udsPath(t)

	startUnixServer(t, proxy.Config{
		Network:    "unix",
		Listen:     sock,
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Policy:     denyDrops(t),
		Audit:      audit.NewMemorySink(64),
	})

	second, err := proxy.NewServer(proxy.Config{
		Network:    "unix",
		Listen:     sock,
		Upstream:   up.addr(),
		Protocol:   inspect.Postgres,
		Connection: "appdb",
		Policy:     denyDrops(t),
		Audit:      audit.NewMemorySink(64),
		Logger:     quietLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	err = second.Serve(context.Background())
	if err == nil {
		t.Fatal("the second server bound a socket another process owns")
	}
	if !strings.Contains(err.Error(), "live socket") {
		t.Errorf("error %q does not name the conflict", err)
	}

	// The original must still be serving.
	c, derr := net.Dial("unix", sock)
	if derr != nil {
		t.Fatalf("the first server stopped serving: %v", derr)
	}
	c.Close()
}
