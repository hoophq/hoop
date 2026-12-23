package proxy_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
	"github.com/hoophq/hoop/sidecar/session"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// presentProto is a line protocol with no login driver, as a codec plug-in's
// is: the client sends one statement per line and no login. The upstream
// wants "auth <user> <password>\n" first.
const presentProto inspect.Protocol = "x-present"

// presentCodec presents the upstream credential itself: its filter writes
// the auth line ahead of the first client bytes, and its decode never
// reports that line.
type presentCodec struct {
	off    bool
	refuse error

	mu             sync.Mutex
	user, password string
	have, sent     bool
}

func (*presentCodec) Protocol() inspect.Protocol { return presentProto }
func (*presentCodec) Duplex()                    {}

func (c *presentCodec) PresentsUpstreamCredential() bool { return !c.off }

func (c *presentCodec) UpstreamCredential(user, password string) error {
	if c.refuse != nil {
		return c.refuse
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.user, c.password, c.have = user, password, true

	return nil
}

func (c *presentCodec) Filter(dir inspect.Direction, data []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if dir != inspect.FromClient || !c.have || c.sent {
		return data, nil
	}
	c.sent = true

	return append([]byte("auth "+c.user+" "+c.password+"\n"), data...), nil
}

func (*presentCodec) Decode(dir inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	var stmts []inspect.Statement

	consumed := 0

	for {
		i := bytes.IndexByte(data[consumed:], '\n')
		if i < 0 {
			return stmts, consumed, nil
		}

		line := string(data[consumed : consumed+i])
		consumed += i + 1

		// The auth line is the lane's own login: never a statement.
		if strings.HasPrefix(line, "auth ") {
			continue
		}

		stmts = append(stmts, inspect.Statement{
			Protocol: presentProto, Direction: dir, Operation: inspect.OpSelect, Text: line,
		})
	}
}

func presentFactory() inspect.Codec { return &presentCodec{} }

// ask opens a connection, sends one statement and returns the answer, ""
// when the lane closed the connection with none.
func ask(t *testing.T, srv *proxy.Server, statement string) string {
	t.Helper()

	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte(statement))

	buf := make([]byte, 64)

	n, err := c.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		// The lane may reset a connection it refused before it read.
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatalf("the lane neither answered nor closed: %v", err)
		}
	}

	return string(buf[:n])
}

func waitReleased(t *testing.T, released *atomic.Int32) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for released.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	if got := released.Load(); got != 1 {
		t.Errorf("credential released %d times, want 1", got)
	}
}

// A codec that presents the credential gets the user and the password
// before the first client byte, and the upstream sees the bytes the codec
// built. The session names the credential; the trail and the log never hold
// the password.
func TestAPresentingCodecLogsInUpstreamWithTheLanesCredential(t *testing.T) {
	const secret = "pw-9f3c-s3cret"

	up := newEchoUpstream(t, []byte("ok\n"))
	sink := audit.NewMemorySink(64)
	logs := &syncBuffer{}

	var released atomic.Int32

	srv := startServer(t, proxy.Config{
		Upstream:     up.addr(),
		Protocol:     presentProto,
		Connection:   "cache",
		Audit:        sink,
		CodecFactory: presentFactory,
		Owner:        "alice@acme.com",
		Logger:       slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		SelectCredential: func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{
				Name: "cache-rw", User: "app_rw", Password: secret,
				Release: func(context.Context) error { released.Add(1); return nil },
			}, nil
		},
	})

	if got := ask(t, srv, "GET k\n"); got != "ok\n" {
		t.Fatalf("answer = %q", got)
	}

	if got, want := string(up.got()), "auth app_rw "+secret+"\nGET k\n"; got != want {
		t.Fatalf("upstream received %q, want %q", got, want)
	}

	events := waitKind(t, sink, audit.KindSessionEnd)

	var statements []string

	for _, e := range events {
		if e.Principal != "alice@acme.com" {
			t.Errorf("%s principal = %q, want the owner", e.Kind, e.Principal)
		}

		switch e.Kind {
		case audit.KindSessionStart:
			want := map[string]string{"credential": "cache-rw", "upstream_user": "app_rw"}
			if !maps.Equal(e.Metadata, want) {
				t.Errorf("session_start metadata = %v, want %v", e.Metadata, want)
			}
		case audit.KindStatement:
			statements = append(statements, e.Statement)
		}

		if strings.Contains(fmt.Sprintf("%+v", e), secret) {
			t.Errorf("the %s event holds the password: %+v", e.Kind, e)
		}
	}

	if len(statements) == 0 || statements[0] != "GET k" {
		t.Errorf("statements = %q, want the client's statement first and no login line", statements)
	}

	if strings.Contains(logs.String(), secret) {
		t.Errorf("the log holds the password:\n%s", logs.String())
	}

	waitReleased(t, &released)
}

// The credential is selected for the person of the connection: the caller
// the lane verified, else the owner. A lane with neither names no person.
func TestAPresentingCodecGetsTheCredentialOfThePerson(t *testing.T) {
	for _, tc := range []struct {
		name, owner, caller string
		wantPerson          string
		wantUpstream        string
	}{
		{"the owner", "alice@acme.com", "", "alice@acme.com", "auth db_alice@acme.com pw\nGET k\n"},
		{"a verified caller", "alice@acme.com", "bob@acme.com", "bob@acme.com", "auth db_bob@acme.com pw\nGET k\n"},
		{"nobody", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newEchoUpstream(t, []byte("ok\n"))

			var person atomic.Value

			cfg := proxy.Config{
				Upstream:         up.addr(),
				Protocol:         presentProto,
				Audit:            audit.NewMemorySink(64),
				CodecFactory:     presentFactory,
				Owner:            tc.owner,
				SelectCredential: personCredential(&person),
			}
			if tc.caller != "" {
				cfg.IdentityFn = func(net.Conn) session.Identity { return session.Identity{Subject: tc.caller} }
			}

			ask(t, startServer(t, cfg), "GET k\n")

			if got := person.Load(); got != tc.wantPerson {
				t.Errorf("the credential was selected for %q, want %q", got, tc.wantPerson)
			}

			if got := string(up.got()); got != tc.wantUpstream {
				t.Errorf("upstream received %q, want %q", got, tc.wantUpstream)
			}
		})
	}
}

// A refused selection is the whole session: start, one violation under
// rule "credential", end. Nothing reaches the upstream.
func TestARefusedCredentialSelectionOnAPresentingLaneIsOneViolation(t *testing.T) {
	up := newEchoUpstream(t, []byte("ok\n"))
	sink := audit.NewMemorySink(64)
	srv := startServer(t, proxy.Config{
		Upstream:         up.addr(),
		Protocol:         presentProto,
		Connection:       "cache",
		Audit:            sink,
		CodecFactory:     presentFactory,
		SelectCredential: lineNoCredential,
	})

	if got := ask(t, srv, "GET k\n"); got != "" {
		t.Fatalf("a refused connection was answered %q", got)
	}

	events := waitKind(t, sink, audit.KindSessionEnd)

	var kinds []audit.Kind

	for _, e := range events {
		kinds = append(kinds, e.Kind)

		switch e.Kind {
		case audit.KindSessionStart:
			if len(e.Metadata) != 0 {
				t.Errorf("session_start metadata = %v, want none: no credential was selected", e.Metadata)
			}
		case audit.KindViolation:
			if e.Rule != "credential" || !strings.Contains(e.Message, "no credential rule matches") {
				t.Errorf("violation = rule %q message %q", e.Rule, e.Message)
			}
		}
	}

	if len(kinds) != 3 || kinds[0] != audit.KindSessionStart || kinds[1] != audit.KindViolation || kinds[2] != audit.KindSessionEnd {
		t.Fatalf("events = %v, want start, violation, end", kinds)
	}

	if got := up.got(); len(got) > 0 {
		t.Fatalf("upstream received %q on a refused connection", got)
	}

	if _, _, denied := srv.Stats(); denied != 1 {
		t.Errorf("denied = %d, want 1", denied)
	}
}

type neverInitiates struct{}

func (neverInitiates) Initiate(context.Context, string) (codectypes.GSSContext, error) {
	return nil, errors.New("not used")
}

// A credential of a kind the lane cannot present refuses the connection,
// with the cause in the log, and goes back to its source at once.
func TestAPresentingLaneRefusesAKindItCannotPresent(t *testing.T) {
	password := func() inspect.Codec { return &presentCodec{} }
	nothing := func() inspect.Codec { return &presentCodec{off: true} }

	for _, tc := range []struct {
		name    string
		factory func() inspect.Codec
		cred    proxy.Credential
		want    string
	}{
		{"a certificate with no upstream TLS", password, proxy.Credential{Name: "mtls", Cert: &tls.Certificate{}},
			`credential "mtls" is a certificate, and this listener opens no upstream TLS to offer it in`},
		{"kerberos on a password codec", password, proxy.Credential{Name: "krb", User: "app", GSS: neverInitiates{}},
			`credential "krb" is a Kerberos initiator, and this listener's module does not announce upstream_gss`},
		{"kerberos on a codec that takes nothing", nothing, proxy.Credential{Name: "krb", User: "app", GSS: neverInitiates{}},
			`credential "krb" is a Kerberos initiator, and this listener's module does not announce upstream_gss`},
		{"a password on a codec that takes nothing", nothing, proxy.Credential{Name: "pw", User: "app", Password: "s3cret-1f"},
			`credential "pw" is a user and a password, and this listener's module does not announce upstream_credential`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newEchoUpstream(t, []byte("ok\n"))
			sink := audit.NewMemorySink(64)
			logs := &syncBuffer{}

			var released atomic.Int32

			cred := tc.cred
			cred.Release = func(context.Context) error { released.Add(1); return nil }

			srv := startServer(t, proxy.Config{
				Upstream:         up.addr(),
				Protocol:         presentProto,
				Audit:            sink,
				CodecFactory:     tc.factory,
				Logger:           slog.New(slog.NewTextHandler(logs, nil)),
				SelectCredential: func(context.Context) (proxy.Credential, error) { return cred, nil },

				PresentsCertificate: true,
			})

			if got := ask(t, srv, "GET k\n"); got != "" {
				t.Fatalf("a refused connection was answered %q", got)
			}

			var violation *audit.Event

			for _, e := range waitKind(t, sink, audit.KindSessionEnd) {
				if e.Kind == audit.KindViolation {
					violation = &e
				}
			}

			if violation == nil || violation.Rule != "credential" || !strings.Contains(violation.Message, tc.want) {
				t.Errorf("violation = %+v, want rule credential naming %s", violation, tc.want)
			}

			if !strings.Contains(logs.String(), "this listener cannot present the credential") {
				t.Errorf("the log does not say why:\n%s", logs.String())
			}

			if got := up.got(); len(got) > 0 {
				t.Fatalf("upstream received %q", got)
			}

			waitReleased(t, &released)
		})
	}
}

// A codec that does not take the credential refuses the connection: the
// trail names the credential and the failure, the credential goes back to
// its source, and nothing reaches the upstream.
func TestACodecThatRefusesTheCredentialClosesTheConnection(t *testing.T) {
	up := newEchoUpstream(t, []byte("ok\n"))
	sink := audit.NewMemorySink(64)

	var released atomic.Int32

	srv := startServer(t, proxy.Config{
		Upstream: up.addr(),
		Protocol: presentProto,
		Audit:    sink,
		CodecFactory: func() inspect.Codec {
			return &presentCodec{refuse: errors.New("upstream_credential refused the connection (code 2)")}
		},
		SelectCredential: lineCredential(&released),
	})

	if got := ask(t, srv, "GET k\n"); got != "" {
		t.Fatalf("a refused connection was answered %q", got)
	}

	var kinds []audit.Kind

	for _, e := range waitKind(t, sink, audit.KindSessionEnd) {
		kinds = append(kinds, e.Kind)

		switch e.Kind {
		case audit.KindSessionStart:
			want := map[string]string{"credential": "app-rw", "upstream_user": "app_rw"}
			if !maps.Equal(e.Metadata, want) {
				t.Errorf("session_start metadata = %v, want %v", e.Metadata, want)
			}
		case audit.KindError:
			if !strings.Contains(e.Error, "refused the connection (code 2)") {
				t.Errorf("error event = %q, want the codec's refusal", e.Error)
			}
		}
	}

	if len(kinds) != 3 || kinds[0] != audit.KindSessionStart || kinds[1] != audit.KindError || kinds[2] != audit.KindSessionEnd {
		t.Fatalf("events = %v, want start, error, end", kinds)
	}

	if got := up.got(); len(got) > 0 {
		t.Fatalf("upstream received %q", got)
	}

	waitReleased(t, &released)
}

// A lane with SelectCredential whose codec presents none has nothing that
// logs in upstream: it does not start.
func TestSelectCredentialNeedsACodecThatPresents(t *testing.T) {
	_, err := proxy.NewServer(proxy.Config{
		Listen: "127.0.0.1:0", Upstream: "127.0.0.1:1", Protocol: presentProto,
		CodecFactory:     func() inspect.Codec { return &presentCodec{off: true} },
		SelectCredential: lineNoCredential,
	})
	if err == nil || !strings.Contains(err.Error(), "presents no upstream credential") {
		t.Fatalf("NewServer error = %v, want a refusal that names the codec", err)
	}
}
