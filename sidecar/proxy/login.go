package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	codectypes "github.com/hoophq/libhoop/v2/codec/types"

	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
)

// ErrLoginRefused is the sentinel a refused client login wraps. The relay
// tells it from an I/O error: a refusal is audited under rule
// "credential", an I/O error only closes.
var ErrLoginRefused = codectypes.ErrLoginRefused

// Credential is what the relay presents upstream for one session. A source
// fills everything but Name; the daemon sets Name from its pool entry. It
// is never logged.
type Credential struct {
	Name, User, Password string
	// Cert is offered in the upstream TLS handshake when non-nil.
	Cert *tls.Certificate
	// GSS produces the tokens of an integrated (Kerberos) upstream login.
	GSS codectypes.GSSInitiator
	// Release returns the credential to its source at session end.
	// Optional.
	Release func(context.Context) error
}

// Metadata is what a session records of the credential. Never the secret.
func (c Credential) Metadata() map[string]string {
	if c.Name == "" && c.User == "" {
		return nil
	}

	md := make(map[string]string, 2)
	if c.Name != "" {
		md["credential"] = c.Name
	}
	if c.User != "" {
		md["upstream_user"] = c.User
	}

	return md
}

// LaneInfo is what a login driver may know about its lane.
type LaneInfo struct {
	Protocol     inspect.Protocol
	Name         string
	UpstreamAddr string
}

// LoginConn is one connection in its login phase, handed to a LoginFunc.
type LoginConn struct {
	// Client is the client leg after negotiateDownstream: on postgres a
	// bufferedConn whose StartupMessage is still unread.
	Client net.Conn
	// Upstream is nil until the driver dials it. The relay pumps whatever
	// Client and Upstream hold when the driver returns, so a driver that
	// wrapped either in TLS leaves the wrapped conn here.
	Upstream net.Conn
	// Dial connects upstream. Where TLS precedes the login (postgres,
	// clickhouse, http) it is negotiated here, offering cred.Cert when
	// non-nil; MySQL and MSSQL start TLS inside their handshake, so Dial
	// returns the raw conn and the driver wraps it with UpstreamTLS.
	Dial func(ctx context.Context, cred *Credential) (net.Conn, error)
	// UpstreamTLS and DownstreamTLS are the lane's configs, nil when the
	// leg is plain. For a driver that negotiates TLS in-band; see
	// tlsClientConfig for offering cred.Cert.
	UpstreamTLS   *tls.Config
	DownstreamTLS *tls.Config
	// MySQLAuth is the relay's RSA key pair for a MySQL client leg; nil on
	// every other protocol.
	MySQLAuth *mysqlAuthBridge

	Lane LaneInfo
	// SelectCredential selects the credential of this login and reads it
	// from its source. A refusal wraps ErrLoginRefused.
	SelectCredential func(ctx context.Context) (Credential, error)
	// Passthrough reports a login user that keeps today's pass-through
	// login: unchanged bytes, its own password.
	Passthrough func(user string) bool
	// Inspect feeds a login packet to the gate so the codec sees the
	// phases advance. Rewrites the gate makes are not returned: a driver
	// forwards the bytes it built.
	Inspect func(dir inspect.Direction, pkt []byte) error
	Log     *slog.Logger
}

// LoginResult is what a successful login (or a refused one) reports.
type LoginResult struct {
	// User is the login user the client named; "" when it named none. The
	// session records it as its subject. A driver that fails after it
	// read the user returns it too, so the failure is audited under it;
	// empty with no Credential means the connection never became a
	// session.
	User string
	// Credential names what went upstream; Release runs at session end.
	// A driver that fails after selecting one returns it here too, and
	// the relay releases it at once. Zero for a pass-through user.
	Credential Credential
	// Cancel is the postgres CancelRequest mapping; nil elsewhere.
	Cancel *CancelMapping
}

// LoginFunc terminates a client login on the relay, between the client's
// pre-login negotiation and the pumps.
//
// It reads the login user from c.Client, asks c.SelectCredential for the
// credential (or lets the login through when c.Passthrough says so), calls
// c.Dial with it, logs in upstream with it, and leaves both legs
// positioned at the first post-login message. It stores the upstream it
// dialed in c.Upstream. It asks the client for no password and checks
// none.
// Every login packet it forwards or synthesizes goes through c.Inspect
// first so the codec keeps its phase.
//
// On success the relay adopts the login user, writes session_start and
// pumps. On a refusal it returns an error wrapping ErrLoginRefused with
// LoginResult.User set, AFTER writing the protocol's own login-failure
// frame to c.Client: the relay writes none, it only audits the refusal
// and closes. Any other error closes after releasing the credential the
// result carries; when the result names a user or a credential the relay
// audits the failure first.
//
// One driver per protocol, registered from init() with RegisterLogin.
type LoginFunc func(ctx context.Context, c *LoginConn) (LoginResult, error)

// CancelMapping pairs the postgres BackendKeyData the client was shown with
// the one the upstream issued.
type CancelMapping struct{ ClientPID, ClientKey, UpstreamPID, UpstreamKey int32 }

var (
	loginMu    sync.RWMutex
	loginFuncs = map[inspect.Protocol]LoginFunc{}
)

// RegisterLogin installs the login driver for p. It panics on a second
// driver for one protocol, like inspect.Register: two drivers for one lane
// is a build defect, not a runtime condition.
func RegisterLogin(p inspect.Protocol, fn LoginFunc) {
	if fn == nil {
		panic("sidecar/proxy: RegisterLogin with a nil LoginFunc")
	}
	loginMu.Lock()
	defer loginMu.Unlock()
	if _, dup := loginFuncs[p]; dup {
		panic(fmt.Sprintf("sidecar/proxy: RegisterLogin called twice for %q", p))
	}
	loginFuncs[p] = fn
}

func loginFor(p inspect.Protocol) (LoginFunc, bool) {
	loginMu.RLock()
	defer loginMu.RUnlock()
	fn, ok := loginFuncs[p]
	return fn, ok
}

// checkLoginConfig refuses a SelectCredential on a lane nothing can
// terminate. http, grpc and clickhouse swap inside their codecs instead,
// and presents reports a codec that presents the credential itself (see
// CredentialPresenter).
func checkLoginConfig(cfg *Config, presents bool) error {
	if cfg.SelectCredential == nil {
		if len(cfg.PassthroughUsers) > 0 {
			return errors.New("sidecar/proxy: PassthroughUsers need SelectCredential")
		}
		return nil
	}
	if presents && len(cfg.PassthroughUsers) > 0 {
		return errors.New("sidecar/proxy: PassthroughUsers need a login driver; a codec that presents the credential reads no login user")
	}
	switch cfg.Protocol {
	case inspect.HTTP, inspect.GRPC, inspect.ClickHouse:
	default:
		if _, ok := loginFor(cfg.Protocol); !ok && !presents {
			return fmt.Errorf("sidecar/proxy: SelectCredential is set but no login driver terminates a %s login, "+
				"and its codec presents no upstream credential", cfg.Protocol)
		}
	}
	return nil
}

// tlsClientConfig returns cfg offering cert in the handshake, or cfg itself
// when there is no certificate to offer. cfg is never mutated: it is shared
// by every connection of the lane.
func tlsClientConfig(cfg *tls.Config, cert *tls.Certificate) *tls.Config {
	if cfg == nil || cert == nil {
		return cfg
	}
	c := cfg.Clone()
	c.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		return cert, nil
	}
	return c
}

// offeredLeaf is the leaf, DER, of the certificate tlsClientConfig offers
// for cert under cfg; nil when it offers none.
func offeredLeaf(cfg *tls.Config, cert *tls.Certificate) []byte {
	if cfg == nil || cert == nil || len(cert.Certificate) == 0 {
		return nil
	}
	return cert.Certificate[0]
}

// selectFor is SelectCredential for one person, which the source reads
// with session.PersonFrom. "" names none.
func (s *Server) selectFor(person string) func(context.Context) (Credential, error) {
	return func(ctx context.Context) (Credential, error) {
		return s.cfg.SelectCredential(session.WithPerson(ctx, person))
	}
}

// cancelKey is the BackendKeyData a client holds.
type cancelKey struct{ pid, key int32 }

// cancelTarget is where that client's CancelRequest must go.
type cancelTarget struct {
	dial     func(context.Context) (net.Conn, error)
	pid, key int32
}

// cancelRegistry maps the (pid, key) a login driver showed a client to the
// upstream's own, process-wide: a CancelRequest arrives on a NEW connection
// and names nothing but that pair.
var cancelRegistry sync.Map

// registerCancel records m until the returned func runs.
func registerCancel(m *CancelMapping, dial func(context.Context) (net.Conn, error)) func() {
	k := cancelKey{m.ClientPID, m.ClientKey}
	cancelRegistry.Store(k, cancelTarget{dial: dial, pid: m.UpstreamPID, key: m.UpstreamKey})
	return func() { cancelRegistry.Delete(k) }
}

func lookupCancel(pid, key int32) (cancelTarget, bool) {
	v, ok := cancelRegistry.Load(cancelKey{pid, key})
	if !ok {
		return cancelTarget{}, false
	}
	return v.(cancelTarget), true
}

// relayCancel opens a connection to the recorded upstream and sends the
// upstream's CancelRequest for (pid, key). false when the pair is unknown.
func relayCancel(ctx context.Context, pid, key int32) (bool, error) {
	t, ok := lookupCancel(pid, key)
	if !ok {
		return false, nil
	}
	conn, err := t.dial(ctx)
	if err != nil {
		return true, err
	}
	if _, err := conn.Write(pgCancelRequest(t.pid, t.key)); err != nil {
		_ = conn.Close()
		return true, err
	}
	return true, conn.Close()
}

// newLoginConn builds the LoginConn for one connection. client is the leg
// negotiateDownstream returned, and person is who the connection's
// credential is selected for, whatever context the driver passes.
func (s *Server) newLoginConn(ctx context.Context, client net.Conn, g *gate.Gate, log *slog.Logger, person string) *LoginConn {
	proto := s.cfg.Protocol
	return &LoginConn{
		Client: client,
		Dial: func(ctx context.Context, cred *Credential) (net.Conn, error) {
			tlsCfg := s.cfg.UpstreamTLS
			// TLS inside the handshake belongs to the driver.
			if proto == inspect.MySQL || proto == inspect.MSSQL {
				tlsCfg = nil
			} else if cred != nil {
				tlsCfg = tlsClientConfig(tlsCfg, cred.Cert)
			}
			up, err := s.dialUpstreamTLS(ctx, tlsCfg)
			if err != nil {
				return nil, err
			}
			// The login runs under the dial timeout on both legs; runLogin
			// clears it once the driver is done.
			if s.cfg.DialTimeout > 0 {
				if err := up.SetDeadline(time.Now().UTC().Add(s.cfg.DialTimeout)); err != nil {
					up.Close()
					return nil, err
				}
			}
			return up, nil
		},
		UpstreamTLS:   s.cfg.UpstreamTLS,
		DownstreamTLS: s.cfg.DownstreamTLS,
		MySQLAuth:     s.mysqlAuth,
		Lane: LaneInfo{
			Protocol:     proto,
			Name:         s.cfg.Connection,
			UpstreamAddr: s.cfg.Upstream,
		},
		SelectCredential: s.selectFor(person),
		Passthrough: func(user string) bool {
			return slices.Contains(s.cfg.PassthroughUsers, user)
		},
		Inspect: func(dir inspect.Direction, pkt []byte) error {
			var d gate.Decision
			if dir == inspect.FromClient {
				d = g.Request(ctx, pkt)
			} else {
				d = g.Response(ctx, pkt)
			}
			if d.Err != nil {
				log.Warn("inspection reported an error during login",
					"direction", string(dir), "error", d.Err)
			}
			if !d.Allowed {
				s.denied.Add(1)
				return fmt.Errorf("login packet denied: %s", d.Message)
			}
			return nil
		},
		Log: log,
	}
}

// runLogin drives fn under the dial timeout: a client or an upstream that
// stalls mid-login does not hold the goroutine. The deadline is cleared on
// the legs the driver left, which are what the pumps read.
func (s *Server) runLogin(ctx context.Context, fn LoginFunc, lc *LoginConn) (LoginResult, error) {
	if s.cfg.DialTimeout > 0 {
		if err := lc.Client.SetDeadline(time.Now().UTC().Add(s.cfg.DialTimeout)); err != nil {
			return LoginResult{}, err
		}
	}
	result, err := fn(ctx, lc)
	if err != nil {
		return result, err
	}
	if lc.Upstream == nil {
		return result, errors.New("login driver returned without an upstream")
	}
	if cerr := lc.Client.SetDeadline(time.Time{}); cerr != nil {
		return result, cerr
	}
	return result, lc.Upstream.SetDeadline(time.Time{})
}

// Unread returns conn with data ahead of its next read: a message a driver
// read and leaves for the pumps.
func Unread(conn net.Conn, data []byte) net.Conn {
	return &prefixConn{Conn: conn, prefix: data}
}
