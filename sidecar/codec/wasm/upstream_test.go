package wasm

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// The capability as the relay reads it. *codec must satisfy it, or a lane
// with a credentials pool does not start.
var _ proxy.CredentialPresenter = (*codec)(nil)

func presenter(t *testing.T, c inspect.Codec) proxy.CredentialPresenter {
	t.Helper()

	p, ok := c.(proxy.CredentialPresenter)
	if !ok {
		t.Fatalf("%T is not a proxy.CredentialPresenter", c)
	}

	return p
}

// The guest gets the user and the password as they are, whatever JSON does
// to their characters, and writes its login ahead of the first client
// bytes. The login is the lane's own: decode reports no statement for it.
func TestTheGuestPresentsTheUpstreamCredential(t *testing.T) {
	const password = "p\"a\\s\x01\n\u00e9\U0001F600 w0rd"

	p := load(t, "cfixture_upstream.wasm")
	c := p.NewCodec(nil)
	defer c.(io.Closer).Close()

	cred := presenter(t, c)
	if !cred.PresentsUpstreamCredential() {
		t.Fatal("the module announces upstream_credential and the codec says it presents none")
	}

	if err := cred.UpstreamCredential("app", password); err != nil {
		t.Fatalf("UpstreamCredential: %v", err)
	}

	filter := c.(interface {
		Filter(inspect.Direction, []byte) ([]byte, error)
	})

	out, err := filter.Filter(inspect.FromClient, frame("GET k"))
	if err != nil {
		t.Fatal(err)
	}

	want := append(frame("LOGIN app "+password), frame("GET k")...)
	if !bytes.Equal(out, want) {
		t.Fatalf("filter built %q, want %q", out, want)
	}

	stmts, n, err := c.Decode(inspect.FromClient, out)
	if err != nil || n != len(out) {
		t.Fatalf("decode consumed %d of %d: %v", n, len(out), err)
	}

	if len(stmts) != 1 || stmts[0].Text != "GET k" {
		t.Fatalf("statements = %+v, want the client's frame alone", stmts)
	}

	// The login goes out once.
	again, err := filter.Filter(inspect.FromClient, frame("GET j"))
	if err != nil || !bytes.Equal(again, frame("GET j")) {
		t.Fatalf("second filter = %q, %v", again, err)
	}

	if err := cred.UpstreamCredential("app", password); err == nil {
		t.Fatal("a connection took a second upstream credential")
	}
}

// A non-zero answer refuses the connection: no byte is filtered or decoded
// after it, and the error holds no part of the credential.
func TestAGuestThatRefusesTheCredentialFailsTheConnection(t *testing.T) {
	const password = "s3cret-7c1e"

	p := load(t, "cfixture_upstream.wasm")
	c := p.NewCodec(nil)
	defer c.(io.Closer).Close()

	err := presenter(t, c).UpstreamCredential("refuse", password)
	if err == nil || !strings.Contains(err.Error(), "refused the connection (code 2)") {
		t.Fatalf("UpstreamCredential = %v, want the guest's refusal", err)
	}

	if strings.Contains(err.Error(), password) {
		t.Fatalf("the error holds the password: %v", err)
	}

	if _, _, err := c.Decode(inspect.FromClient, frame("GET k")); !errors.Is(err, inspect.ErrStreamUnsafe) {
		t.Fatalf("decode after a refused credential = %v, want a stream failure", err)
	}

	filter := c.(interface {
		Filter(inspect.Direction, []byte) ([]byte, error)
	})
	if out, err := filter.Filter(inspect.FromClient, frame("GET k")); err == nil {
		t.Fatalf("filter after a refused credential forwarded %q", out)
	}
}

// A module built before the capability announces none: its codec takes no
// credential, and says so.
func TestAModuleWithoutTheCapabilityTakesNoCredential(t *testing.T) {
	p := load(t, "cfixture.wasm")
	c := p.NewCodec(nil)
	defer c.(io.Closer).Close()

	cred := presenter(t, c)
	if cred.PresentsUpstreamCredential() {
		t.Fatal("a module without upstream_credential says it presents one")
	}

	if err := cred.UpstreamCredential("app", "pw"); err == nil {
		t.Fatal("a module without upstream_credential took a credential")
	}
}

// The JSON that carried the credential is zeroed when the call ends: the
// host's buffer, and the copy the host wrote into guest memory.
func TestTheCredentialPayloadIsZeroedAfterTheCall(t *testing.T) {
	p := load(t, "cfixture_upstream.wasm")
	c := p.NewCodec(nil).(*codec)
	defer c.Close()

	payload, err := encodeUpstreamCredential("app", "s3cret-7c1e")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.in.callSecret(c.conn, expUpstream, payload, uint64(c.conn)); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(payload, make([]byte, len(payload))) {
		t.Errorf("the host buffer still holds %q", payload)
	}

	// The guest keeps its own copy of the password until it presents it;
	// the JSON object is the host's, and is gone.
	memory, ok := c.in.mem.Read(0, c.in.mem.Size())
	if !ok {
		t.Fatal("guest memory not readable")
	}

	if bytes.Contains(memory, []byte(`"password":"s3cret-7c1e"`)) {
		t.Error("guest memory still holds the JSON the host wrote")
	}
}

// A credential that is not UTF-8 cannot travel as JSON. It is refused, not
// altered: an altered password fails upstream with nothing to say why.
func TestACredentialThatIsNotUTF8IsRefused(t *testing.T) {
	p := load(t, "cfixture_upstream.wasm")
	c := p.NewCodec(nil)
	defer c.(io.Closer).Close()

	err := presenter(t, c).UpstreamCredential("app", "pw\xff")
	if err == nil || !strings.Contains(err.Error(), "not UTF-8") {
		t.Fatalf("UpstreamCredential = %v", err)
	}
}

// recordingUpstream answers every read with one x-cfix frame and keeps
// what it received.
type recordingUpstream struct {
	ln net.Listener

	mu       sync.Mutex
	received []byte
}

func newRecordingUpstream(t *testing.T) *recordingUpstream {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	u := &recordingUpstream{ln: ln}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go func() {
				defer conn.Close()

				buf := make([]byte, 4096)

				for {
					n, err := conn.Read(buf)
					if n > 0 {
						u.mu.Lock()
						u.received = append(u.received, buf[:n]...)
						u.mu.Unlock()

						if _, werr := conn.Write(frame("OK")); werr != nil {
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

	return u
}

func (u *recordingUpstream) got() []byte {
	u.mu.Lock()
	defer u.mu.Unlock()

	return bytes.Clone(u.received)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// startLane runs a real relay lane on the module, with one log for the
// relay and the plug-in.
func startLane(t *testing.T, module string, cfg proxy.Config) (*proxy.Server, *lockedBuffer) {
	t.Helper()

	logs := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p := load(t, module, WithLogger(logger))

	cfg.Listen = "127.0.0.1:0"
	cfg.Protocol = p.Protocol()
	cfg.CodecFactory = func() inspect.Codec { return p.NewCodec(nil) }
	cfg.Logger = logger

	srv, err := proxy.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.Close() })

	go func() { _ = srv.Serve(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for srv.Addr() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	if srv.Addr() == nil {
		t.Fatal("the lane did not bind")
	}

	return srv, logs
}

// exchange sends one frame, or none when text is empty, and returns what
// the lane answered before it closed or went quiet.
func exchange(t *testing.T, srv *proxy.Server, text string) []byte {
	t.Helper()

	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if text != "" {
		_, _ = conn.Write(frame(text))
	}

	buf := make([]byte, 256)
	n, _ := conn.Read(buf)

	return buf[:n]
}

func sessionEvents(t *testing.T, sink *audit.MemorySink) []audit.Event {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		events := sink.Events()
		for _, e := range events {
			if e.Kind == audit.KindSessionEnd {
				return events
			}
		}

		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("no session_end recorded: %+v", sink.Events())

	return nil
}

// A lane on a module that announces the capability logs in upstream with
// the lane's credential: the upstream sees the login the guest built before
// the client's first byte, the session names the credential, and the
// password is in no log line and in no audit event.
func TestAPluginLaneLogsInUpstreamWithTheLanesCredential(t *testing.T) {
	const password = "pw-41d8-s3cret"

	up := newRecordingUpstream(t)
	sink := audit.NewMemorySink(64)
	released := make(chan struct{}, 2)

	srv, logs := startLane(t, "cfixture_upstream.wasm", proxy.Config{
		Upstream:   up.ln.Addr().String(),
		Connection: "cfix",
		Audit:      sink,
		Owner:      "alice@acme.com",
		SelectCredential: func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{
				Name: "cfix-rw", User: "app_rw", Password: password,
				Release: func(context.Context) error { released <- struct{}{}; return nil },
			}, nil
		},
	})

	if got := exchange(t, srv, "GET k"); !bytes.Equal(got, frame("OK")) {
		t.Fatalf("answer = %q", got)
	}

	want := append(frame("LOGIN app_rw "+password), frame("GET k")...)
	if got := up.got(); !bytes.Equal(got, want) {
		t.Fatalf("upstream received %q, want %q", got, want)
	}

	var statements []string

	for _, e := range sessionEvents(t, sink) {
		if e.Principal != "alice@acme.com" {
			t.Errorf("%s principal = %q, want the owner", e.Kind, e.Principal)
		}

		switch e.Kind {
		case audit.KindSessionStart:
			want := map[string]string{"credential": "cfix-rw", "upstream_user": "app_rw"}
			if !maps.Equal(e.Metadata, want) {
				t.Errorf("session_start metadata = %v, want %v", e.Metadata, want)
			}
		case audit.KindStatement:
			statements = append(statements, e.Statement)
		}

		if strings.Contains(fmt.Sprintf("%+v", e), password) {
			t.Errorf("the %s event holds the password: %+v", e.Kind, e)
		}
	}

	if len(statements) == 0 || statements[0] != "GET k" {
		t.Errorf("statements = %q, want the client's frame first and no login", statements)
	}

	if strings.Contains(logs.String(), password) {
		t.Errorf("the log holds the password:\n%s", logs.String())
	}

	select {
	case <-released:
	case <-time.After(3 * time.Second):
		t.Error("the credential was not released at session end")
	}
}

// A refused selection reaches the client in the module's own deny frame,
// is one violation under rule "credential", and sends nothing upstream.
func TestAPluginLaneRefusesAConnectionWithNoCredential(t *testing.T) {
	up := newRecordingUpstream(t)
	sink := audit.NewMemorySink(64)

	srv, _ := startLane(t, "cfixture_upstream.wasm", proxy.Config{
		Upstream: up.ln.Addr().String(),
		Audit:    sink,
		SelectCredential: func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{}, fmt.Errorf("%w: no credential rule matches this listener", proxy.ErrLoginRefused)
		},
	})

	// The client sends nothing: the lane refuses before it reads a byte.
	got := exchange(t, srv, "")
	if !bytes.HasPrefix(got, []byte("CFIX:")) || !bytes.Contains(got, []byte("no credential rule matches")) {
		t.Errorf("the client received %q, want the refusal in the module's deny frame", got)
	}

	var violations []audit.Event

	for _, e := range sessionEvents(t, sink) {
		if e.Kind == audit.KindViolation {
			violations = append(violations, e)
		}
	}

	if len(violations) != 1 || violations[0].Rule != "credential" {
		t.Errorf("violations = %+v, want one under rule credential", violations)
	}

	if got := up.got(); len(got) > 0 {
		t.Errorf("upstream received %q on a refused connection", got)
	}
}

// A lane with a credential on a module that announces no capability has
// nothing that logs in upstream: the relay does not start it.
func TestAPooledLaneOnAModuleWithoutTheCapabilityDoesNotStart(t *testing.T) {
	p := load(t, "cfixture.wasm")

	_, err := proxy.NewServer(proxy.Config{
		Listen:       "127.0.0.1:0",
		Upstream:     "127.0.0.1:1",
		Protocol:     p.Protocol(),
		CodecFactory: func() inspect.Codec { return p.NewCodec(nil) },
		SelectCredential: func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{User: "app", Password: "pw"}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "presents no upstream credential") {
		t.Fatalf("NewServer = %v, want a refusal", err)
	}
}

var _ proxy.GSSPresenter = (*codec)(nil)

// fakeKerberos is an initiator whose exchange follows legs: what the server
// must say, and what the initiator answers.
type fakeKerberos struct {
	first string
	legs  []fakeLeg

	mu  sync.Mutex
	spn string
}

type fakeLeg struct {
	in, out string
	done    bool
	err     error
}

func (k *fakeKerberos) Initiate(_ context.Context, spn string) (codectypes.GSSContext, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.spn = spn

	return &fakeContext{first: k.first, legs: k.legs}, nil
}

func (k *fakeKerberos) asked() string {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.spn
}

type fakeContext struct {
	first string
	legs  []fakeLeg
	sent  bool
}

func (c *fakeContext) Step(in []byte) ([]byte, bool, error) {
	if !c.sent {
		c.sent = true

		return []byte(c.first), false, nil
	}

	if len(c.legs) == 0 {
		return nil, false, errors.New("the exchange is over")
	}

	leg := c.legs[0]
	c.legs = c.legs[1:]

	if string(in) != leg.in {
		return nil, false, fmt.Errorf("the server sent %d bytes that are not its token", len(in))
	}

	return []byte(leg.out), leg.done, leg.err
}

// kerberosUpstream answers each AUTH frame with the next of replies, and
// any other frame with OK. It records every frame, and one that came before
// it answered an AUTH.
type kerberosUpstream struct {
	ln net.Listener

	mu     sync.Mutex
	frames []string
	early  []byte
}

func newKerberosUpstream(t *testing.T, replies ...string) *kerberosUpstream {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	u := &kerberosUpstream{ln: ln}

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		for {
			text, err := readFrame(conn)
			if err != nil {
				return
			}

			u.mu.Lock()
			u.frames = append(u.frames, text)
			u.mu.Unlock()

			answer := "OK"

			if strings.HasPrefix(text, "AUTH ") {
				if len(replies) == 0 {
					return
				}

				u.watchForEarlyBytes(conn)
				answer, replies = replies[0], replies[1:]
			}

			if _, err := conn.Write(frame(answer)); err != nil {
				return
			}
		}
	}()

	return u
}

func (u *kerberosUpstream) watchForEarlyBytes(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	defer conn.SetReadDeadline(time.Time{})

	buf := make([]byte, 256)
	if n, _ := conn.Read(buf); n > 0 {
		u.mu.Lock()
		u.early = append(u.early, buf[:n]...)
		u.mu.Unlock()
	}
}

func (u *kerberosUpstream) got() (frames []string, early []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()

	return slices.Clone(u.frames), bytes.Clone(u.early)
}

func readFrame(r io.Reader) (string, error) {
	var n [1]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return "", err
	}

	text := make([]byte, n[0])
	_, err := io.ReadFull(r, text)

	return string(text), err
}

// withoutTokens fails when a token, or its base64, is in the trail or the
// log.
func withoutTokens(t *testing.T, events []audit.Event, logs string, tokens ...string) {
	t.Helper()

	for _, token := range tokens {
		for _, form := range []string{token, base64.StdEncoding.EncodeToString([]byte(token))} {
			for _, e := range events {
				if strings.Contains(fmt.Sprintf("%+v", e), form) {
					t.Errorf("the %s event holds the token %q: %+v", e.Kind, form, e)
				}
			}

			if strings.Contains(logs, form) {
				t.Errorf("the log holds the token %q:\n%s", form, logs)
			}
		}
	}
}

// A Kerberos credential logs in through the module: the ticket is for
// <gss_service>/<upstream host>, each token crosses in a frame of the
// protocol, and a frame the client sent at once reaches the upstream after
// the exchange is done. The client speaks one time, so nothing but the
// server's answer can release its frame.
func TestAPluginLaneLogsInUpstreamWithKerberos(t *testing.T) {
	up := newKerberosUpstream(t, "srv-token-1", "srv-token-2")
	sink := audit.NewMemorySink(64)
	krb := &fakeKerberos{first: "tok-first-7c1e", legs: []fakeLeg{
		{in: "srv-token-1", out: "tok-second-41d8"},
		{in: "srv-token-2", done: true},
	}}

	srv, logs := startLane(t, "cfixture_upstreamgss.wasm", proxy.Config{
		Upstream: up.ln.Addr().String(),
		Audit:    sink,
		SelectCredential: func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{Name: "krb", User: "alice@EXAMPLE.COM", GSS: krb}, nil
		},
	})

	if got := exchange(t, srv, "GET k"); !bytes.Equal(got, frame("OK")) {
		t.Fatalf("the client received %q, want the answer to its frame alone", got)
	}

	if got := krb.asked(); got != "cfix/127.0.0.1" {
		t.Errorf("the ticket was asked for %q, want cfix/127.0.0.1", got)
	}

	frames, early := up.got()
	if want := []string{"AUTH tok-first-7c1e", "AUTH tok-second-41d8", "GET k"}; !slices.Equal(frames, want) {
		t.Errorf("upstream received %q, want %q", frames, want)
	}
	if len(early) > 0 {
		t.Errorf("upstream received %q before the exchange was done", early)
	}

	events := sessionEvents(t, sink)

	var requests []string

	for _, e := range events {
		if e.Kind == audit.KindSessionStart && e.Metadata["upstream_user"] != "alice@EXAMPLE.COM" {
			t.Errorf("session_start metadata = %v, want the Kerberos user", e.Metadata)
		}
		if e.Kind == audit.KindStatement {
			requests = append(requests, e.Statement)
		}
	}

	if len(requests) == 0 || requests[0] != "GET k" {
		t.Errorf("statements = %q, want the client's frame first and no login", requests)
	}

	withoutTokens(t, events, logs.String(), "tok-first-7c1e", "tok-second-41d8", "srv-token-1", "srv-token-2")
}

// A server that does not prove itself ends the connection: the client's
// frame never leaves the sidecar, whatever the guest does.
func TestAFailedKerberosExchangeForwardsNothing(t *testing.T) {
	up := newKerberosUpstream(t, "srv-forged-1")
	sink := audit.NewMemorySink(64)
	krb := &fakeKerberos{first: "tok-first-7c1e", legs: []fakeLeg{
		{in: "srv-forged-1", err: errors.New("the server rejected the negotiation")},
	}}

	srv, logs := startLane(t, "cfixture_upstreamgss.wasm", proxy.Config{
		Upstream: up.ln.Addr().String(),
		Audit:    sink,
		SelectCredential: func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{Name: "krb", User: "alice@EXAMPLE.COM", GSS: krb}, nil
		},
	})

	if got := exchange(t, srv, "GET k"); !bytes.HasPrefix(got, []byte("CFIX:")) {
		t.Errorf("the client received %q, want the module's deny frame", got)
	}

	events := sessionEvents(t, sink)

	frames, early := up.got()
	if !slices.Equal(frames, []string{"AUTH tok-first-7c1e"}) || len(early) > 0 {
		t.Errorf("upstream received %q and %q early, want the first token alone", frames, early)
	}

	if !strings.Contains(logs.String(), "the Kerberos login failed: the server rejected the negotiation") {
		t.Errorf("the log does not say why:\n%s", logs.String())
	}

	withoutTokens(t, events, logs.String(), "tok-first-7c1e", "srv-forged-1")
}

// A guest that refuses the token closes the connection before the dial, and
// a second credential of either kind is refused.
func TestTheGuestTakesOneKerberosCredential(t *testing.T) {
	p := load(t, "cfixture_upstreamgss.wasm")
	step := func([]byte) ([]byte, bool, error) { return nil, true, nil }

	refused := p.NewCodec(nil).(*codec)
	defer refused.Close()

	err := refused.UpstreamGSS("refuse", []byte("tok-7c1e"), step)
	if err == nil || !strings.Contains(err.Error(), "upstream_gss refused the connection (code 2)") {
		t.Fatalf("UpstreamGSS = %v, want the guest's refusal", err)
	}
	if out, err := refused.Filter(inspect.FromClient, frame("GET k")); err == nil {
		t.Fatalf("filter after a refused credential forwarded %q", out)
	}

	taken := p.NewCodec(nil).(*codec)
	defer taken.Close()

	if err := taken.UpstreamGSS("alice@EXAMPLE.COM", []byte("tok-7c1e"), step); err != nil {
		t.Fatal(err)
	}
	if err := taken.UpstreamGSS("alice@EXAMPLE.COM", []byte("tok-7c1e"), step); err == nil {
		t.Fatal("a connection took a second Kerberos credential")
	}
}

// gss_step on a connection the host gave no exchange is a bug of the guest:
// it traps, and the connection drops.
func TestGSSStepWithNoExchangeTraps(t *testing.T) {
	p := load(t, "cfixture_upstreamgss.wasm")
	c := p.NewCodec(nil).(*codec)
	defer c.Close()

	_, err := c.Filter(inspect.FromServer, frame("STEPNOW"))
	if err == nil || !strings.Contains(err.Error(), "gss_step called on a connection with no Kerberos exchange") {
		t.Fatalf("Filter = %v, want a trap that names the rule", err)
	}
	if !c.in.isDead() {
		t.Error("the instance survived the trap")
	}
}

// issue makes a certificate for name, signed by itself.
func issue(t *testing.T, name string) (*tls.Certificate, *x509.Certificate) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true, BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, leaf
}

// A certificate needs nothing of the module: the relay offers it in the
// upstream handshake, and the module relays the client's bytes. The
// upstream here refuses a client with no certificate.
func TestAPluginLaneOffersACertificateWithNoCapability(t *testing.T) {
	server, serverLeaf := issue(t, "upstream")
	client, clientLeaf := issue(t, "svc-cfix")

	pool := x509.NewCertPool()
	pool.AddCert(clientLeaf)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{*server},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	type seen struct {
		leaf []byte
		text string
	}

	received := make(chan seen, 1)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		text, err := readFrame(conn)
		if err != nil {
			return
		}

		received <- seen{conn.(*tls.Conn).ConnectionState().PeerCertificates[0].Raw, text}
		_, _ = conn.Write(frame("OK"))
	}()

	roots := x509.NewCertPool()
	roots.AddCert(serverLeaf)

	sink := audit.NewMemorySink(64)
	srv, _ := startLane(t, "cfixture.wasm", proxy.Config{
		Upstream:            ln.Addr().String(),
		UpstreamTLS:         &tls.Config{RootCAs: roots},
		Audit:               sink,
		PresentsCertificate: true,
		SelectCredential: func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{Name: "mtls", Cert: client}, nil
		},
	})

	if got := exchange(t, srv, "GET k"); !bytes.Equal(got, frame("OK")) {
		t.Fatalf("answer = %q", got)
	}

	got := <-received
	if !bytes.Equal(got.leaf, clientLeaf.Raw) {
		t.Error("the upstream saw another certificate than the pool entry's")
	}
	if got.text != "GET k" {
		t.Errorf("upstream received %q, want the client's frame", got.text)
	}

	for _, e := range sessionEvents(t, sink) {
		if e.Kind == audit.KindSessionStart && e.Metadata["credential"] != "mtls" {
			t.Errorf("session_start metadata = %v, want the credential's name", e.Metadata)
		}
	}
}
