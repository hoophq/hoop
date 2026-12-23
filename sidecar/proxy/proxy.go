// Package proxy is a TCP relay that inspects both directions through a Gate.
//
// It is the thin transport shell around the library: accept a connection,
// dial the upstream, and pump bytes through a Gate in each direction. The
// interesting behavior lives in gate/, codec/ and policy/. This file exists
// so a deployment gets a process instead of an integration project.
//
// # Scope
//
// One listener, one upstream, one protocol. It balances no load, routes
// nothing, and terminates downstream TLS only on a lane whose
// Config.DownstreamTLS asks for it. A deployment that needs routing puts
// Envoy in front, the topology this library assumes throughout: Envoy
// owns the network path and hoop-inspect owns the payload.
//
// An http lane also accepts HTTP/2 and relays it as HTTP/1.1; see h2.go.
//
// Upstream TLS IS supported, because a proxy that can only talk plaintext to
// the database is unusable in the environments that care about any of this.
package proxy

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/session"
	"github.com/hoophq/hoop/sidecar/telemetry"
)

// DenyWriter renders a policy denial in the wire protocol's own error frame.
//
// Without one, a denial drops the connection and the user files a support
// ticket. With one they read "destructive statements are not permitted on
// appdb" in their psql session and fix it themselves. That is why the hook is
// first-class.
//
// Deny returns the bytes to send to the client before closing. Returning nil
// closes without explanation.
type DenyWriter interface {
	// Deny renders message for the given protocol and direction.
	Deny(proto inspect.Protocol, dir inspect.Direction, message string) []byte
}

// statementDenyWriter renders protocols whose native error must be correlated
// with the denied request, or that carry the review a denial waits on. Kept
// optional so existing DenyWriter implementations remain source-compatible.
// detail is empty and review is nil unless the denial carries one.
type statementDenyWriter interface {
	DenyStatement(statement inspect.Statement, message, detail string, review *policy.Review) []byte
}

// Config configures a Server.
type Config struct {
	// Listen is the address to accept on ("0.0.0.0:15432", or a path when
	// Network is "unix").
	Listen string

	// Network is "tcp" (default) or "unix". Pick a unix socket for a sandbox
	// with no network egress, where filesystem permissions gate who can reach
	// the proxy at all.
	Network string

	// Upstream is the address to forward to.
	Upstream string

	// UpstreamTLS, when non-nil, wraps the upstream connection.
	UpstreamTLS *tls.Config
	// MySQLAuthPrivateKey is the stable relay key that MySQL clients pin when
	// they send an RSA-encrypted password without first requesting a key.
	// It is used only on a MySQL lane with UpstreamTLS or SelectCredential.
	MySQLAuthPrivateKey *rsa.PrivateKey

	// DownstreamTLS, when non-nil, lets the relay terminate the CLIENT's TLS.
	//
	// Three lanes use it, each because nothing in front can do the job as
	// well. pgwire negotiates TLS in-band with an 8-byte SSLRequest, so a
	// plain TLS listener in front cannot terminate it, and Envoy's own
	// postgres filter is contrib-only, marked work-in-progress, and gives up
	// permanently the moment a client asks for GSS encryption. ClickHouse
	// starts TLS on the first byte. HTTP negotiates the application
	// protocol inside the handshake (ALPN), and a client that picks h2 there
	// must be answered by whoever holds the key; see serveHTTPLane. Any other
	// protocol refuses it at NewServer, because a certificate nothing ever
	// offers would report the lane healthy.
	//
	// Leaving it nil keeps the documented posture — the relay terminates no
	// downstream TLS and something in front owns that leg. Setting it moves
	// that boundary here for one lane.
	DownstreamTLS *tls.Config

	// Protocol selects the codec.
	Protocol inspect.Protocol

	// Connection is the operator-facing resource name recorded in audit.
	Connection string

	// Policy, Audit, Masker are passed through to each connection's Gate.
	Policy policy.Evaluator
	Audit  audit.Sink
	Masker gate.Masker

	// MaskScope is handed to each connection's Gate; see gate.MaskScope.
	// SwapLane replaces it.
	MaskScope gate.MaskScope

	// FailOnAuditError makes a failed audit write deny the statement.
	FailOnAuditError bool

	// DenyWriter renders denials in-protocol. Optional.
	DenyWriter DenyWriter

	// Answer replies to a request on a route the sidecar reserves; see
	// gate.Config.Answer. Optional, and read on http lanes only.
	Answer func(stmt inspect.Statement) func(ctx context.Context) []byte

	// Settle reports the upstream's answer to a statement a reserved
	// approval released; see gate.Config.Settle. Optional.
	Settle gate.SettleFunc

	// IdentityFn derives the caller's identity from the accepted connection.
	// Optional; the default records only the peer address, producing an
	// anonymous session.
	//
	// Per-user deployments hook in here: an Envoy sidecar that has already
	// authenticated the user passes the subject through an mTLS peer cert
	// or a credential token, and this function extracts it. It runs at
	// accept, before a byte is read, so it cannot see the payload; a
	// subject carried in an HTTP request is CredentialHeader's job.
	IdentityFn func(net.Conn) session.Identity

	// CredentialHeader names the request header that carries the caller's
	// credential on an http lane: an identity header a fronting proxy set
	// from a verified login, or Authorization for a lane that verifies the
	// bearer itself. RequestIdentity turns its value into the identity.
	//
	// The relay reads it from the FIRST request before the session is
	// created, so the policy context and the session_start row name the
	// principal (see peekHTTPIdentity), and the gate reads it again on
	// every later request, opening a new session when the caller changes.
	// A resolved identity overrides what IdentityFn returned; an anonymous
	// one keeps it. Both fields or neither; refused on any other protocol.
	// The codec CodecFactory builds MUST lift the same header (see
	// NewServer), so CodecFactory is required with it.
	CredentialHeader string
	RequestIdentity  gate.RequestIdentity

	// AuthenticatesCaller marks a lane that is the authentication; see
	// gate.Config.AuthenticatesCaller. It needs CredentialHeader and a
	// codec that implements gate.CallerAuthenticator.
	AuthenticatesCaller bool

	// CodecFactory overrides how each connection's Gate builds its codecs.
	// Nil uses the registry. See gate.Config.CodecFactory: it exists so a
	// lane can turn on HTTP body capture, which the argument-free registry
	// factory cannot express. SwapLane replaces it.
	CodecFactory func() inspect.Codec

	// StartupMetadata lifts values the client sent in its pgwire
	// StartupMessage into the session's metadata. Postgres lanes only; see
	// StartupMetadata.
	StartupMetadata []StartupMetadata

	// AllStartupOptions records every setting the StartupMessage's `options`
	// parameter assigns, each under postgres.option.<name>. Exclusive with
	// StartupMetadata, which names the few a lane wants instead. Postgres
	// lanes only.
	//
	// Off in the zero Config: a library caller opts in. The daemon turns it on
	// for a postgres lane that configures no startup_metadata list, because
	// that default is the product's decision, not this package's.
	AllStartupOptions bool

	// SelectCredential terminates the client login on this lane: it
	// selects the credential the relay logs in upstream with and reads it
	// from its source. The client is asked for nothing. Nil keeps the
	// login pass-through, byte for byte. A refusal wraps ErrLoginRefused.
	// It needs a login driver for the protocol (see LoginFunc), except on
	// http, grpc and clickhouse, whose codecs swap the credential
	// themselves, and on a lane whose codec presents it (see
	// CredentialPresenter and GSSPresenter) or that sets
	// PresentsCertificate.
	SelectCredential func(ctx context.Context) (Credential, error)

	// PresentsCertificate says SelectCredential can give a client
	// certificate on a lane whose codec is told no credential: the relay
	// offers it in the upstream TLS handshake, and the codec relays the
	// client's bytes. It is for a protocol with no login driver that opens
	// TLS on connect.
	PresentsCertificate bool

	// Owner is the person this lane acts for. A connection that names no
	// caller is recorded under it, and its credential is selected for it
	// (session.PersonFrom in SelectCredential). A caller IdentityFn or
	// RequestIdentity verified outranks it; the login user a client typed
	// never does, and never names the person a credential is selected
	// for. The daemon sets it on a lane with SelectCredential only.
	Owner string

	// PassthroughUsers are the login users a lane with SelectCredential
	// still relays unchanged, with their own password. Empty means none.
	PassthroughUsers []string

	// Metrics is handed to every connection's Gate. Optional. See
	// gate.Config.Metrics for the contract it must meet.
	Metrics gate.Metrics

	// Telemetry is the lane's OpenTelemetry recorder: a span per
	// connection, one per statement, and the upstream round trip the pumps
	// measure. Optional; nil records nothing. See gate.Config.Telemetry.
	Telemetry telemetry.LaneRecorder

	// DialTimeout bounds the upstream connect. Default 10s.
	DialTimeout time.Duration

	// IdleTimeout closes a connection with no traffic in either direction.
	// Zero disables it. Interactive sessions idle between keystrokes, so a
	// short value here breaks psql; that is why the default is off.
	IdleTimeout time.Duration

	// MaxConns bounds concurrent connections. Zero means unlimited.
	MaxConns int

	// Logger receives operational events. Defaults to slog.Default().
	Logger *slog.Logger
}

// laneRules bundles the enforcement facts a connection captures at accept
// time, so a swap replaces them as one unit: a policy from one config
// generation must never run beside a masker from another.
//
// The codec factory rides here so it swaps with the policy.
type laneRules struct {
	policy       policy.Evaluator
	masker       gate.Masker
	codecFactory func() inspect.Codec
	maskScope    gate.MaskScope
}

// Server accepts connections and relays them through a Gate.
type Server struct {
	cfg      Config
	log      *slog.Logger
	listener net.Listener

	// rules is what handle reads instead of cfg.Policy/cfg.Masker, so a
	// config reload can replace both without a restart. Loaded once per
	// accepted connection: the Gate keeps what it captured, which is what
	// makes a swap safe under live traffic.
	rules               atomic.Pointer[laneRules]
	mysqlAuth           *mysqlAuthBridge
	mysqlHandshakeSlots chan struct{}

	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	closing bool
	// serving is true from the bind until Serve returns. With closing, it
	// is what Serving reports; the listener stays set after both.
	serving bool

	active atomic.Int64
	total  atomic.Int64
	denied atomic.Int64

	// bridged counts the relay sessions an h2 connection opened for its
	// streams. They are inside active, because they are sessions this
	// relay runs, and outside the MaxConns check, because the client
	// connection that carries them was already admitted; see h2Bridge.
	bridged atomic.Int64

	// refusals writes the at-capacity line, at most once per interval.
	refusals refusalLog

	// h2 terminates HTTP/2 on an http lane and feeds it to handle as
	// HTTP/1.1. Nil on every other protocol.
	h2 *h2Lane

	// callerNamesPerson is set on a lane whose CredentialHeader holds the
	// name of the person each request's credential is selected for; see
	// callerNamesPerson.
	callerNamesPerson bool

	// presents is set on a lane that presents the upstream credential with
	// no login driver; see codecPresents.
	presents bool
}

// NewServer validates the config and returns a Server. It does not listen
// until Serve is called.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Listen == "" {
		return nil, errors.New("sidecar/proxy: no listen address")
	}
	if cfg.Upstream == "" {
		return nil, errors.New("sidecar/proxy: no upstream address")
	}
	if cfg.Protocol == "" {
		return nil, errors.New("sidecar/proxy: no protocol")
	}
	// Fail at construction rather than on the first connection: an
	// unsupported protocol is a config error and must surface at startup.
	// A lane with a CodecFactory speaks whatever the factory builds (a
	// plug-in protocol the registry never saw), so NewServer probes the
	// factory, and the gate refuses on every connection a codec whose
	// protocol is not the lane's.
	presents := false
	if cfg.CodecFactory != nil {
		c := cfg.CodecFactory()
		if c == nil {
			return nil, errors.New("sidecar/proxy: CodecFactory returned nil")
		}
		if got := c.Protocol(); got != cfg.Protocol {
			return nil, fmt.Errorf("sidecar/proxy: CodecFactory builds a %q codec for a %q lane", got, cfg.Protocol)
		}
		presents = codecPresents(&cfg, c)
		if closer, ok := c.(io.Closer); ok {
			_ = closer.Close()
		}
	} else if _, err := inspect.New(cfg.Protocol); err != nil {
		return nil, fmt.Errorf("sidecar/proxy: %w", err)
	}
	if cfg.Network == "" {
		cfg.Network = "tcp"
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 10 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if err := checkLoginConfig(&cfg, presents); err != nil {
		return nil, err
	}
	// The MySQL client leg is the relay's own whenever it terminates the
	// upstream TLS or the login; both need the RSA key pair.
	mysqlBridged := cfg.Protocol == inspect.MySQL &&
		(cfg.UpstreamTLS != nil || cfg.SelectCredential != nil)
	if cfg.MySQLAuthPrivateKey != nil && !mysqlBridged {
		return nil, errors.New(
			"sidecar/proxy: MySQL authentication key requires a MySQL lane with upstream TLS or SelectCredential",
		)
	}
	if err := checkCredentialConfig(cfg); err != nil {
		return nil, err
	}
	if cfg.DownstreamTLS != nil && cfg.Protocol != inspect.Postgres &&
		cfg.Protocol != inspect.ClickHouse && cfg.Protocol != inspect.HTTP &&
		!(cfg.Protocol == inspect.MySQL && cfg.SelectCredential != nil) {
		return nil, fmt.Errorf(
			"sidecar/proxy: downstream TLS is terminated on postgres, clickhouse, http and credential-swapping mysql lanes, not %s",
			cfg.Protocol,
		)
	}
	if len(cfg.StartupMetadata) > 0 || cfg.AllStartupOptions {
		if cfg.Protocol != inspect.Postgres {
			return nil, fmt.Errorf(
				"sidecar/proxy: startup metadata is read from a pgwire StartupMessage, not a %s lane",
				cfg.Protocol)
		}
		if cfg.AllStartupOptions && len(cfg.StartupMetadata) > 0 {
			// Both would leave one of them deciding what the other
			// recorded; a lane that wants every option names none.
			return nil, errors.New(
				"sidecar/proxy: AllStartupOptions and StartupMetadata both select what is recorded; keep one")
		}
		if err := validateStartupMetadata(cfg.StartupMetadata); err != nil {
			return nil, fmt.Errorf("sidecar/proxy: %w", err)
		}
	}
	var (
		mysqlAuth           *mysqlAuthBridge
		mysqlHandshakeSlots chan struct{}
	)
	if mysqlBridged {
		var err error
		mysqlAuth, err = newMySQLAuthBridge(cfg.MySQLAuthPrivateKey)
		if err != nil {
			return nil, fmt.Errorf("sidecar/proxy: %w", err)
		}
		mysqlHandshakeSlots = make(chan struct{}, mysqlMaxConcurrentHandshakes)
	}
	cfg.MySQLAuthPrivateKey = nil
	s := &Server{
		cfg:                 cfg,
		log:                 cfg.Logger,
		conns:               map[net.Conn]struct{}{},
		mysqlAuth:           mysqlAuth,
		mysqlHandshakeSlots: mysqlHandshakeSlots,
		refusals:            refusalLog{log: cfg.Logger, maxConns: cfg.MaxConns, every: refusalLogEvery},
		callerNamesPerson:   callerNamesPerson(cfg),
		presents:            presents,
	}
	s.rules.Store(&laneRules{policy: cfg.Policy, masker: cfg.Masker, codecFactory: cfg.CodecFactory,
		maskScope: cfg.MaskScope})
	if cfg.Protocol == inspect.HTTP {
		s.h2 = newH2Lane(s)
	}
	return s, nil
}

// writeDenyFrame writes the protocol's refusal for d to target, the client.
// The codec goes first: a plug-in or custom codec is the only thing that
// knows its own error frame, and the writer knows only the shipped
// protocols by name.
func (s *Server) writeDenyFrame(g *gate.Gate, target net.Conn, dir inspect.Direction, d gate.Decision, log *slog.Logger) {
	text := policy.DenialText(d.Message, d.Detail)
	frame, framer := g.DenyFrame(dir, text)
	if len(frame) == 0 && framer && d.Detail != "" {
		frame, _ = g.DenyFrame(dir, d.Message)
	}
	if len(frame) == 0 && s.cfg.DenyWriter != nil {
		if d.DeniedStatement != nil {
			if writer, ok := s.cfg.DenyWriter.(statementDenyWriter); ok {
				frame = writer.DenyStatement(*d.DeniedStatement, d.Message, d.Detail, d.Review)
			}
		}
		if len(frame) == 0 {
			frame = s.cfg.DenyWriter.Deny(s.cfg.Protocol, dir, text)
		}
	}
	writeBeforeClose(target, frame, "deny frame", dir, log)
}

// writeBeforeClose writes b to target on a connection about to close and
// reports whether all of it went out. The connection closes either way; the
// log is the only place a client left without what it was owed shows.
func writeBeforeClose(target net.Conn, b []byte, what string, dir inspect.Direction, log *slog.Logger) bool {
	if len(b) == 0 {
		return true
	}
	err := target.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err == nil {
		_, err = target.Write(b)
	}
	if err != nil {
		log.Warn(what+" not delivered", "direction", string(dir), "error", err)
		return false
	}
	return true
}

func (s *Server) reserveMySQLHandshake() bool {
	if s.mysqlHandshakeSlots == nil {
		return true
	}
	select {
	case s.mysqlHandshakeSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Server) releaseMySQLHandshake() {
	if s.mysqlHandshakeSlots != nil {
		<-s.mysqlHandshakeSlots
	}
}

// SwapLane replaces the policy evaluator, masker and codec factory for every
// connection accepted from now on. Connections already open keep the Gate
// they captured at accept time and drain under the rules they started with;
// nothing rebinds and nothing closes.
//
// This is the seam a control-plane config reload swaps through. The three
// travel together on purpose: they come from one config document, and mixing
// generations would enforce a config nobody wrote. A holding policy beside a
// codec that drops the body would file reviews without it.
//
// The factory must lift the header NewServer checked. The daemon keeps that
// true: a change to a listener's credential header or http block is
// restart-bound, so a reload never reaches here with one.
//
// maskScope ties a mask the policy applies to one statement to its response;
// it swaps with the policy that applies such masks.
func (s *Server) SwapLane(pol policy.Evaluator, masker gate.Masker, codecFactory func() inspect.Codec,
	maskScope gate.MaskScope) {
	s.rules.Store(&laneRules{policy: pol, masker: masker, codecFactory: codecFactory, maskScope: maskScope})
}

// reclaimStaleSocket removes a leftover unix socket file so a restart can
// bind.
//
// Go unlinks the socket when the listener closes, so an orderly shutdown
// leaves nothing behind. A SIGKILL, an OOM kill or `docker kill` skips that,
// and the file outlives the process: every later start then fails with
// "bind: address already in use" and the relay never comes back without
// someone deleting a file by hand. That is a bad way to spend an outage.
//
// It only unlinks a socket nothing answers on. A successful dial means a live
// process owns this path, so the file stays and net.Listen reports the
// conflict, which is the correct outcome: two relays sharing one socket would
// split a client's connections between them at random.
func (s *Server) reclaimStaleSocket() error {
	if s.cfg.Network != "unix" {
		return nil
	}
	if _, err := os.Stat(s.cfg.Listen); err != nil {
		return nil // nothing there, or unreadable; let net.Listen report it
	}

	// A short timeout, because this runs on the startup path against a local
	// filesystem socket: it either answers immediately or it is dead.
	if c, err := net.DialTimeout("unix", s.cfg.Listen, 100*time.Millisecond); err == nil {
		c.Close()
		return fmt.Errorf("sidecar/proxy: %s is a live socket; another relay is already listening on it",
			s.cfg.Listen)
	}

	if err := os.Remove(s.cfg.Listen); err != nil {
		return fmt.Errorf("sidecar/proxy: removing stale socket %s: %w", s.cfg.Listen, err)
	}
	s.log.Warn("removed a stale socket file left by an unclean shutdown",
		"listen", s.cfg.Listen)
	return nil
}

// Listen binds the configured address without accepting. Serve binds on its
// own when Listen was not called; a caller that has to know the bind outcome
// before it commits to the lane (a reload adding a listener) calls Listen
// first and Serve after. A second call on a bound server is a no-op, and a
// server that Close ended refuses to bind again.
func (s *Server) Listen() error {
	s.mu.Lock()
	bound, closing := s.listener != nil, s.closing
	s.mu.Unlock()
	if bound {
		return nil
	}
	if closing {
		return net.ErrClosed
	}
	if err := s.reclaimStaleSocket(); err != nil {
		return err
	}

	ln, err := net.Listen(s.cfg.Network, s.cfg.Listen)
	if err != nil {
		// net.OpError already reads "listen tcp 0.0.0.0:15432: bind: ...".
		return fmt.Errorf("sidecar/proxy: %w", err)
	}

	s.mu.Lock()
	if s.closing {
		// Close ran between the check above and the bind: honour it.
		s.mu.Unlock()
		_ = ln.Close()
		return net.ErrClosed
	}
	s.listener = ln
	s.serving = true
	s.mu.Unlock()

	s.log.Info("hoop-inspect listening",
		"network", s.cfg.Network,
		"listen", s.cfg.Listen,
		"upstream", s.cfg.Upstream,
		"protocol", string(s.cfg.Protocol),
		"connection", s.cfg.Connection)
	return nil
}

// Serve listens (unless Listen already did) and accepts until ctx is
// cancelled or Close is called.
func (s *Server) Serve(ctx context.Context) error {
	if err := s.Listen(); err != nil {
		return err
	}
	defer func() {
		s.mu.Lock()
		s.serving = false
		s.mu.Unlock()
	}()
	s.mu.Lock()
	ln := s.listener
	s.mu.Unlock()

	// Close the listener on context cancellation so Accept unblocks.
	go func() {
		<-ctx.Done()
		_ = s.Close()
	}()

	if s.h2 != nil {
		go s.h2.serve()
	}

	// The accept loop is the only source of refusals, so its exit is when
	// the last count is written: none can come after it.
	defer s.refusals.finish()
	for {
		conn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closing := s.closing
			s.mu.Unlock()
			if closing || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("sidecar/proxy: accept: %w", err)
		}

		// Bridged h2 streams are subtracted: they belong to a connection
		// this check already admitted, and counting them would let one
		// busy kubectl turn every other client away.
		if s.cfg.MaxConns > 0 && int(s.active.Load()-s.bridged.Load()) >= s.cfg.MaxConns {
			// Refuse rather than queue: an unbounded accept queue turns a
			// connection flood into memory exhaustion, and a closed connection
			// gives the client a faster, clearer failure.
			s.refusals.refused()
			_ = conn.Close()
			continue
		}

		if !s.reserveMySQLHandshake() {
			s.log.Warn("MySQL TLS handshake refused, at capacity",
				"max_handshakes", mysqlMaxConcurrentHandshakes)
			_ = conn.Close()
			continue
		}

		s.track(conn)
		// The rule generation is pinned HERE, at the accept boundary, not
		// in the asynchronously scheduled handler: a swap landing between
		// accept and the goroutine running must not blur which side of it
		// this connection is on.
		rules := s.rules.Load()
		go func() {
			defer s.untrack(conn)
			if s.h2 != nil {
				s.serveHTTPLane(ctx, conn, rules)
				return
			}
			s.handle(ctx, conn, rules)
		}()
	}
}

// Addr returns the bound address, or nil before Serve has listened. It stays
// set after Close; Serving says whether the lane still accepts.
func (s *Server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// Serving reports that the lane is bound (by Listen or Serve) and still
// accepts: false before the bind, once Close ran, and after Serve returned.
// Between Listen and Serve the kernel queues connections, so it counts. A
// health endpoint reads it.
func (s *Server) Serving() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serving && !s.closing
}

// Stats reports counters for a health or metrics endpoint.
func (s *Server) Stats() (active, total, denied int64) {
	return s.active.Load(), s.total.Load(), s.denied.Load()
}

// Close stops accepting and closes every live connection. Idempotent.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return nil
	}
	s.closing = true
	ln := s.listener
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if s.h2 != nil {
		s.h2.close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	return nil
}

func (s *Server) track(c net.Conn) {
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	s.active.Add(1)
	s.total.Add(1)
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	s.active.Add(-1)
	_ = c.Close()
}

// handle relays one connection under rules, the immutable generation Serve
// pinned at the accept boundary.
func (s *Server) handle(ctx context.Context, client net.Conn, rules *laneRules) {
	releaseMySQLHandshake := s.mysqlHandshakeSlots != nil
	if releaseMySQLHandshake {
		defer func() {
			if releaseMySQLHandshake {
				s.releaseMySQLHandshake()
			}
		}()
	}

	// A bridged h2 stream arrives on a pipe; its connection identity was
	// taken once, from the client's own connection, when the h2 connection
	// was accepted (see h2Bridge.identity).
	var base session.Identity
	if bc, ok := client.(*bridgedConn); ok {
		base = bc.identity
	} else {
		base = s.connIdentity(client)
	}

	identity := base

	// person is who this connection's credential is selected for: the
	// caller the connection names, the owner when it names none. On a lane
	// whose credential header is the caller's name, the first request's
	// caller replaces it. It is never the login user a client types.
	person := base.Subject

	// A lane with SelectCredential and a driver for its protocol
	// terminates the login, and the driver dials the upstream itself, so
	// the credential it selects can shape the dial (a client certificate).
	login, terminates := loginFor(s.cfg.Protocol)
	terminates = terminates && s.cfg.SelectCredential != nil

	var requestIdentity gate.RequestIdentity
	switch {
	case s.cfg.CredentialHeader != "":
		requestIdentity = s.requestIdentity(base)
		// Before session.New on purpose: the gate writes session_start
		// from the identity it is handed, so a first caller learned later
		// would leave an anonymous session in front of every connection.
		// Also before the upstream dial, unlike the pgwire startup peek, for
		// the same reason. A client that connects and never speaks closes at
		// the deadline with no session, as a client abandoning a handshake
		// does.
		var (
			credential string
			err        error
		)
		client, credential, err = peekHTTPIdentity(client, s.cfg.CredentialHeader, s.cfg.DialTimeout)
		if err != nil {
			s.log.Debug("first request not read", "peer", base.PeerAddr, "error", err)
			return
		}
		// A credential that does not resolve leaves the session with the
		// connection's own identity; the gate resolves the same request
		// again, fails the same way, and refuses it in-protocol, which a
		// closed socket here could not.
		if id, rerr := requestIdentity.Resolve(ctx, credential); rerr == nil {
			identity = id
			if s.callerNamesPerson {
				person = id.Subject
			}
		} else {
			s.log.Debug("first request's credential did not resolve", "peer", base.PeerAddr, "error", rerr)
		}
	case s.cfg.RequestIdentity != nil && !terminates:
		// A frame lane: the codec lifts the credential from the frame that
		// carries it (an mssql LOGIN7), which comes after a handshake the
		// relay has to forward first, so there is nothing to peek here. The
		// session opens as the connection and the gate rotates it to the
		// named caller when the login frame is decoded.
		//
		// Not on a lane that terminates the login: the frame the codec
		// decodes there is the driver's own, and names the upstream user of
		// the credential, never the caller. The driver reports the login
		// user, and the relay adopts it after the login.
		requestIdentity = s.requestIdentity(base)
	}

	sess := session.New(s.cfg.Protocol, identity)
	sess.Connection = s.cfg.Connection
	sess.Upstream = s.cfg.Upstream

	// An http lane swaps per request in its codec; the session names the
	// credential, and the certificate the credential carries is offered
	// when the lane dials. A failure here is refused per request by the
	// codec. The codec also refuses a request whose credential is not the
	// certificate offered here: the handshake is made once.
	upstreamTLS := s.cfg.UpstreamTLS

	var offered []byte

	if s.cfg.Protocol == inspect.HTTP && s.cfg.SelectCredential != nil {
		cred, err := s.selectFor(person)(ctx)
		if err != nil {
			s.log.Warn("the lane's credential was not resolved for the session record", "error", err)
		} else {
			sess.Metadata = cred.Metadata()
			offered = offeredLeaf(upstreamTLS, cred.Cert)
			upstreamTLS = tlsClientConfig(upstreamTLS, cred.Cert)

			if cred.Release != nil {
				if err := cred.Release(ctx); err != nil {
					s.log.Warn("credential not released", "credential", cred.Name, "error", err)
				}
			}
		}
	}

	// Rebuilt, not extended, when the principal changes. slog.With APPENDS,
	// so extending it with a second "principal" leaves both on every record
	// and the JSON handler writes the key twice.
	//
	// Session metadata rides as one "metadata" group rather than as top-level
	// attributes. Its keys come from config (`as`) and from client-chosen
	// setting names, so a top-level `msg` or `session` would repeat a key the
	// line already has, the same defect the rebuild above avoids. Sorted, so
	// two lines of one session list the keys in one order.
	sessionLog := func() *slog.Logger {
		attrs := []any{"session", string(sess.ID), "principal", sess.Identity.Principal()}
		if len(sess.Metadata) > 0 {
			md := make([]any, 0, len(sess.Metadata))
			for _, k := range slices.Sorted(maps.Keys(sess.Metadata)) {
				md = append(md, slog.String(k, sess.Metadata[k]))
			}
			attrs = append(attrs, slog.Group("metadata", md...))
		}
		return s.log.With(attrs...)
	}
	log := sessionLog()

	// The session span encloses every statement of this connection, and the
	// trace is sampled here, once per connection. It ends with the failure
	// that ended the session, when one did. No-op without telemetry.
	ctx, span := s.beginSession(ctx, sess)
	defer span.end()

	// On a lane whose codec presents the upstream credential, the codecs
	// the gate builds for this connection are kept to hand it over.
	factory := rules.codecFactory

	var presenters []inspect.Codec

	if s.presents && factory != nil {
		factory = capturePresenters(factory, &presenters)
	}

	g, err := gate.New(sess, gate.Config{
		Protocol:         s.cfg.Protocol,
		Policy:           rules.policy,
		Audit:            s.cfg.Audit,
		Masker:           rules.masker,
		MaskScope:        rules.maskScope,
		FailOnAuditError: s.cfg.FailOnAuditError,
		CodecFactory:     factory,
		Metrics:          s.cfg.Metrics,
		Telemetry:        s.cfg.Telemetry,
		RequestIdentity:  requestIdentity,
		Answer:           s.cfg.Answer,
		Settle:           s.cfg.Settle,

		AuthenticatesCaller: s.cfg.AuthenticatesCaller,
	})
	if err != nil {
		log.Error("gate setup failed", "error", err)
		return
	}
	g.BindUpstreamCertificate(offered)

	// A terminated login writes session_start after it, so the row names
	// the login user and the credential. So does a lane whose codec
	// presents the credential. The teardown starts it too, idempotently: a
	// login that never got that far still leaves a start before its end.
	if !terminates && !s.presents {
		if err := g.Start(ctx); err != nil {
			log.Warn("session start not recorded", "error", err)
		}
	}
	defer func() {
		if err := g.Start(ctx); err != nil {
			log.Warn("session start not recorded", "error", err)
		}
		if err := g.Close(ctx); err != nil {
			log.Warn("session close reported an error", "error", err)
		}
		stmts, denied := g.Stats()
		log.Info("session closed",
			"statements", stmts, "denied", denied,
			"duration", time.Since(sess.StartedAt).String())
	}()

	// The codec gets the credential after it opened, before the upstream
	// is dialed and before a byte is decoded. A refusal ends the
	// connection with nothing sent upstream. A certificate is offered in
	// the dial below.
	var gssWake <-chan struct{}

	if s.presents {
		cred, wake, ok := s.presentCredential(ctx, g, sess, span, log, client, person, presenters)
		if !ok {
			return
		}

		defer func() { releaseCredential(ctx, cred, log) }()

		gssWake = wake
		upstreamTLS = tlsClientConfig(upstreamTLS, cred.Cert)

		log = sessionLog()
	}

	var upstream net.Conn
	if !terminates {
		upstream, err = s.dialUpstreamTLS(ctx, upstreamTLS)
		if err != nil {
			s.dialFailed(ctx, g, sess, span, log, err)
			return
		}
		defer upstream.Close()
		if s.cfg.Protocol == inspect.MySQL && s.cfg.UpstreamTLS != nil {
			inspectPacket := func(dir inspect.Direction, data []byte) ([]byte, error) {
				var d gate.Decision
				if dir == inspect.FromClient {
					d = g.Request(ctx, data)
				} else {
					d = g.Response(ctx, data)
				}
				if d.Err != nil {
					log.Warn("inspection reported an error during MySQL authentication",
						"direction", string(dir), "error", d.Err)
				}
				if !d.Allowed {
					s.denied.Add(1)
					return nil, fmt.Errorf("MySQL authentication denied: %s", d.Message)
				}
				return d.Payload, nil
			}
			client, upstream, err = negotiateMySQLUpstreamTLS(
				client,
				upstream,
				s.cfg.Upstream,
				s.cfg.UpstreamTLS,
				s.cfg.DialTimeout,
				s.mysqlAuth,
				inspectPacket,
			)
			if err != nil {
				log.Debug("MySQL upstream TLS negotiation failed", "error", err)
				return
			}
			s.releaseMySQLHandshake()
			releaseMySQLHandshake = false
		}
	}

	// Answer the pgwire pre-startup exchange before the gate sees a byte. It
	// decides whether this session is inspectable at all: a client asking for
	// GSS encryption is refused here, or the gate would spend the connection
	// reading ciphertext and reporting no statements.
	//
	// AFTER the upstream dial, deliberately. pgwire has no server greeting, so
	// this blocks until the client speaks — and an upstream that is down
	// should be discovered and recorded even when the client never does.
	//
	// A negotiation failure is neither a policy denial nor a protocol error
	// worth an audit event: it is a connection that never became a session.
	// It closes quietly, the same as a client hanging up mid-handshake.
	client, startup, negErr := negotiateDownstream(
		client, s.cfg.Protocol, s.cfg.DownstreamTLS, s.cfg.DialTimeout, terminates)
	if negErr != nil {
		if !errors.Is(negErr, errCancelHandled) {
			log.Debug("downstream negotiation failed", "error", negErr)
		}
		return
	}

	// pgwire names its user in cleartext in the StartupMessage, so this lane
	// can fill the actor column that every other one leaves anonymous. MSSQL
	// cannot: under integrated auth the name lives inside the encrypted
	// ticket, and reading it would mean implementing Kerberos.
	//
	// Adopted here, before the pumps start, so no statement is judged under
	// a policy context that lacks it. An IdentityFn the operator supplied
	// wins, because it saw a verified subject from the fronting proxy and
	// this is a client claim.
	md := startupMetadata(startup, s.cfg.StartupMetadata, s.cfg.AllStartupOptions)
	if terminates {
		// The driver feeds its login packets through the gate. A codec may
		// report one as a statement, which must not fix the session facts
		// before the login user is adopted below.
		g.BeginLogin()
		lc := s.newLoginConn(ctx, client, g, log, person)
		result, lerr := s.runLogin(ctx, login, lc)
		if releaseMySQLHandshake {
			s.releaseMySQLHandshake()
			releaseMySQLHandshake = false
		}
		if lerr != nil {
			if lc.Upstream != nil {
				lc.Upstream.Close()
			}
			// The driver selected a credential and then failed: it goes
			// back to its source now, not at the end of a session that
			// never starts.
			if result.Credential.Release != nil {
				if err := result.Credential.Release(ctx); err != nil {
					log.Warn("credential not released", "credential", result.Credential.Name, "error", err)
				}
			}
			if !errors.Is(lerr, ErrLoginRefused) {
				log.Debug("login failed", "error", lerr)
				if result.User == "" && result.Credential.Name == "" {
					// Never became a session: the client hung up, or
					// spoke no login. Closes quietly.
					return
				}
				// The driver read the login and then failed on the
				// relay's side (dial, upstream login). The trail names
				// the login user, the credential and the failure.
				if err := g.AdoptLogin(result.User, result.Credential.Metadata()); err != nil {
					log.Error("login facts not adopted", "error", err)
					return
				}
				log = sessionLog()
				s.failSession(ctx, g, sess, span, log, lerr)
				return
			}
			// The refusal is the whole session: start, one violation
			// under rule "credential", end. The driver has already told
			// the client in its protocol's own frame.
			if err := g.AdoptLogin(result.User, nil); err != nil {
				log.Error("login user not adopted", "error", err)
				return
			}
			log = sessionLog()
			if err := g.Start(ctx); err != nil {
				log.Warn("session start not recorded", "error", err)
			}
			s.denied.Add(1)
			d := g.RefuseLogin(ctx, result.User, lerr.Error())
			if d.Err != nil {
				log.Warn("login refusal not recorded", "error", d.Err)
			}
			log.Info("login refused", "message", lerr.Error())
			return
		}
		client, upstream = lc.Client, lc.Upstream
		defer upstream.Close()
		if result.Credential.Release != nil {
			defer func() {
				if err := result.Credential.Release(ctx); err != nil {
					log.Warn("credential not released", "credential", result.Credential.Name, "error", err)
				}
			}()
		}
		if result.Cancel != nil {
			defer registerCancel(result.Cancel, s.dialUpstream)()
		}
		if md == nil {
			md = map[string]string{}
		}
		maps.Copy(md, result.Credential.Metadata())
		if err := g.AdoptLogin(result.User, md); err != nil {
			log.Error("login facts not adopted", "error", err)
			return
		}
		log = sessionLog()
	} else {
		claimedUser, _ := startup.get("user")
		if claimedUser != "" || len(md) > 0 {
			if err := g.Adopt(claimedUser, md); err != nil {
				log.Error("startup facts not adopted", "error", err)
				return
			}
			log = sessionLog()
		}
	}
	if err := g.Start(ctx); err != nil {
		log.Warn("session start not recorded", "error", err)
	}

	log.Info("session opened", "upstream", s.cfg.Upstream)

	// connCtx ends with the connection, and its cause says which side ended
	// it. ctx is the listener's and outlives every connection, so a hold
	// waiting on a human under it would outlive the client too, and spend an
	// approval on a statement nobody is left to run.
	//
	// It also carries the review mode a pgwire client asked for in its
	// application_name, the SQL form of the http header (ADR-0021).
	appName, _ := startup.get("application_name")
	connCtx, endConn := context.WithCancelCause(analyzer.WithClientReviewMode(
		ctx, analyzer.ApplicationNameReviewMode(appName)))
	defer endConn(nil)

	// Both directions run concurrently; the first to finish tears down the
	// other by closing its peer, which unblocks the pending Read. They
	// share one upstream clock: the client pump stamps what it forwards,
	// the server pump reads the stamp when the answer arrives.
	clock := newUpstreamClock(s.cfg.Protocol, s.cfg.Telemetry)
	if s.cfg.Protocol == inspect.HTTP {
		upstream = newRedialConn(upstream, func() (net.Conn, error) {
			log.Debug("the upstream closed the connection before the first request; dialing again")
			c, err := s.dialUpstreamTLS(connCtx, upstreamTLS)
			if err != nil {
				s.dialFailed(connCtx, g, sess, span, log, err)
			}
			return c, err
		})
	}
	var side *sidePath
	if g.HasResourceCheck() {
		side = newSidePath(s, upstream, connCtx, endConn, log)
		g.AttachSidePath(side)
	}
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		defer upstream.Close()
		s.pump(connCtx, endConn, g, client, upstream, inspect.FromClient, clock, span, nil, gssWake, log)
	}()
	go func() {
		defer wg.Done()
		defer client.Close()
		s.pump(connCtx, endConn, g, upstream, client, inspect.FromServer, clock, span, side, nil, log)
	}()

	wg.Wait()
}

func (s *Server) dialFailed(ctx context.Context, g *gate.Gate, sess *session.Session, span *sessionSpan, log *slog.Logger, err error) {
	log.Error("upstream dial failed", "upstream", s.cfg.Upstream, "error", err)
	s.failSession(ctx, g, sess, span, log, err)
}

// connIdentity is the identity an accepted connection carries before any
// byte is read: IdentityFn's answer, with the peer address always set. A
// connection that names nobody is the lane's owner's.
func (s *Server) connIdentity(c net.Conn) session.Identity {
	var id session.Identity
	if s.cfg.IdentityFn != nil {
		id = s.cfg.IdentityFn(c)
	}
	if id.PeerAddr == "" {
		id.PeerAddr = c.RemoteAddr().String()
	}
	if id.IsAnonymous() {
		id.Subject = s.cfg.Owner
	}
	return id
}

// failSession records a session that ended before its pumps started: a
// start under whatever identity the gate holds, then the failure. The
// teardown closes it.
func (s *Server) failSession(ctx context.Context, g *gate.Gate, sess *session.Session, span *sessionSpan, log *slog.Logger, err error) {
	span.fail(err)
	if serr := g.Start(ctx); serr != nil {
		log.Warn("session start not recorded", "error", serr)
	}
	if s.cfg.Audit == nil {
		return
	}
	if aerr := s.cfg.Audit.Write(ctx, audit.ErrorEvent(sess, err)); aerr != nil {
		// The one audit write that happens outside a Gate, so it
		// reports its own failure into the same counters.
		if s.cfg.Metrics != nil {
			s.cfg.Metrics.AuditError()
		}
		if s.cfg.Telemetry != nil {
			s.cfg.Telemetry.AuditError()
		}
	}
}

// dialUpstream connects to the backend, negotiating TLS when configured.
//
// The TLS handshake is protocol-aware: see startTLS. On any TLS failure the
// raw connection is closed before returning, so a refused handshake does not
// leak a socket per attempt.
func (s *Server) dialUpstream(ctx context.Context) (net.Conn, error) {
	return s.dialUpstreamTLS(ctx, s.cfg.UpstreamTLS)
}

// dialUpstreamTLS is dialUpstream under tlsCfg, which a login driver may
// have given a client certificate; nil dials plain.
func (s *Server) dialUpstreamTLS(ctx context.Context, tlsCfg *tls.Config) (net.Conn, error) {
	d := &net.Dialer{Timeout: s.cfg.DialTimeout}
	conn, err := d.DialContext(ctx, "tcp", s.cfg.Upstream)
	if err != nil || tlsCfg == nil || s.cfg.Protocol == inspect.MySQL {
		return conn, err
	}

	// The dial timeout has to cover the negotiation too: without a deadline a
	// server that accepts the TCP connection and then says nothing would hang
	// this goroutine for as long as the client waits.
	if s.cfg.DialTimeout > 0 {
		if derr := conn.SetDeadline(time.Now().Add(s.cfg.DialTimeout)); derr != nil {
			conn.Close()
			return nil, derr
		}
	}

	tc, err := startTLS(conn, s.cfg.Upstream, s.cfg.Protocol, tlsCfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	// Clear the handshake deadline: the relay's own IdleTimeout governs the
	// session from here, and leaving this set would kill a long query.
	if err := tc.SetDeadline(time.Time{}); err != nil {
		tc.Close()
		return nil, err
	}
	return tc, nil
}

// pump copies src -> dst, running every chunk through the gate first.
//
// On a denial it writes the in-protocol error (when a DenyWriter is
// configured) and returns, which closes both halves via the deferred closes
// in handle. It forwards nothing.
//
// A read error ends the connection's context through end, naming the side
// that stopped, before anything is closed: whatever waits on the connection
// learns why before the teardown reaches it.
//
// wake is set on the client side of a connection with a GSSAPI exchange. A
// value makes the pump ask the gate, with no bytes, for client bytes the
// codec can release. This pump does it because it alone writes upstream, so
// released bytes keep their order.
func (s *Server) pump(
	ctx context.Context,
	end context.CancelCauseFunc,
	g *gate.Gate,
	src, dst net.Conn,
	dir inspect.Direction,
	clock *upstreamClock,
	span *sessionSpan,
	side *sidePath,
	wake <-chan struct{},
	log *slog.Logger,
) {
	// A re-framing codec holds rows back until its result set ends. Release
	// them when the server stream ends normally. A response denial writes a
	// protocol error instead, so held rows must be discarded: appending them
	// after the error leaks denied data and corrupts the client stream.
	//
	// A statement that completes only with the stream (a close-delimited
	// body) is judged on a normal EOF only: after a reset or a timeout the
	// body is not whole, and the trail must not record it as a reply.
	discardResponse := false
	serverEOF := false
	if dir == inspect.FromServer {
		defer func() {
			if discardResponse {
				g.DiscardResponse()
				return
			}
			if serverEOF {
				d := g.EndOfStream()
				clock.answered(ctx, finalAnswers(d.Statements))
				if d.Err != nil {
					log.Warn("inspection reported an error", "direction", string(dir), "error", d.Err)
				}
				if !d.Allowed {
					// What the reframer still holds is dropped. A body that
					// reached the client in part is cut, as for a denial
					// inside one; one held whole gets the deny frame.
					s.denied.Add(1)
					log.Info("statement denied", "direction", string(dir), "rule", d.Rule, "message", d.Message)
					g.DiscardResponse()
					if !d.NoFrame {
						s.writeDenyFrame(g, dst, dir, d, log)
					}
					return
				}
			}
			tail, err := g.FlushResponseChecked()
			if errors.Is(err, gate.ErrMaskedTailDropped) {
				// An AI mask owned the response in flight: the held bytes
				// were dropped, and the client gets a cut response.
				log.Warn("response tail dropped at connection end", "error", err)
				return
			}
			if err != nil {
				// A close-delimited body too large to mask ends only here,
				// and its head is still held: answer as for any refusal.
				s.denied.Add(1)
				log.Info("statement denied", "direction", string(dir), "rule", "stream-unsafe", "message", err.Error())
				s.writeDenyFrame(g, dst, dir, gate.Decision{Rule: "stream-unsafe", Message: err.Error()}, log)
				return
			}
			if len(tail) > 0 {
				_, _ = dst.Write(tail)
			}
		}()
	}
	// Reassembly of the server's SASL offer is needed only where the relay
	// terminated the upstream TLS the offer would have bound to. Every other
	// listener keeps the copy path untouched: nil here means pump never
	// looks at a frame boundary.
	var sasl *saslReassembler
	if dir == inspect.FromServer &&
		s.cfg.Protocol == inspect.Postgres &&
		s.cfg.UpstreamTLS != nil {
		sasl = &saslReassembler{}
	}

	// The client side reads ahead: see readAhead.
	var read func() ([]byte, error)
	if dir == inspect.FromClient {
		next, stop := readAhead(src, s.cfg.IdleTimeout, end, wake)
		defer stop()
		read = next
	} else {
		read = s.reader(src)
	}
	for {
		if side != nil {
			side.enterRead()
		}
		chunk, readErr := read()
		if side != nil {
			side.leaveRead()
			if len(chunk) > 0 {
				fwd, rest, err := side.divert(chunk)
				if len(fwd) > 0 {
					if _, werr := dst.Write(fwd); werr != nil {
						return
					}
				}
				if err != nil {
					log.Debug("resource check response unreadable", "error", err)
					end(errors.New("the upstream sent a resource check response the sidecar could not read"))
					return
				}
				chunk = rest
			}
			if readErr != nil {
				side.abort(endCause(dir, readErr))
			}
		}
		if len(chunk) > 0 || (wake != nil && readErr == nil) {
			// The server negotiated TLS with US, not with the client, so it
			// may offer channel binding the client cannot satisfy. Drop that
			// mechanism before anything else looks at the bytes; see
			// stripChannelBinding for why relaying it fails the connection.
			//
			// sasl holds a partial offer rather than forwarding it: the
			// rewrite needs a whole frame and a Read boundary can land
			// anywhere. It retires itself after the first complete
			// authentication message, so nothing past login is buffered.
			if sasl != nil {
				stripped, changed := sasl.feed(chunk)
				if changed {
					log.Debug("removed SCRAM channel binding from the server's SASL offer",
						"reason", "upstream TLS terminates here, so the client cannot bind to it")
				}
				if len(stripped) == 0 {
					if readErr != nil {
						// Held bytes go nowhere: an incomplete frame is not
						// safe to rewrite and not useful to forward.
						log.Debug("server ended mid-authentication",
							"error", readErr, "held", len(chunk))
						return
					}
					continue // a partial frame; wait for the rest
				}
				chunk = stripped
			}

			var d gate.Decision
			if dir == inspect.FromClient {
				d = g.Request(ctx, chunk)
			} else {
				d = g.Response(ctx, chunk)
				// The answer is in: stamped before the forward below so the
				// measurement ends when the sidecar saw the response, not
				// when the client read it.
				clock.answered(ctx, finalAnswers(d.Statements))
			}

			if d.Err != nil {
				log.Warn("inspection reported an error", "direction", string(dir), "error", d.Err)
			}

			// The lane answered a route it owns, or refused to answer it
			// out of order. Nothing was denied, so nothing is counted; the
			// connection ends the way it does after a deny frame.
			if d.Hangup {
				return
			}
			if len(d.Reply) > 0 {
				_ = src.SetWriteDeadline(time.Now().Add(5 * time.Second))
				_, _ = src.Write(d.Reply)
				return
			}

			if !d.Allowed {
				if dir == inspect.FromServer {
					discardResponse = true
				}
				s.denied.Add(1)
				log.Info("statement denied",
					"direction", string(dir), "rule", d.Rule, "message", d.Message)

				// Deliver the reason to the CLIENT, whichever direction the
				// denial came from: on a response denial the offending bytes
				// travel toward the client, so the client needs to know why
				// the connection ended.
				target := dst
				if dir == inspect.FromClient {
					target = src // the client is the source of a request
				}
				if d.NoFrame {
					// The response already reached the client in part. Send
					// what the codec masked before it refused and cut the
					// response: a deny frame now would sit inside it.
					writeBeforeClose(target, d.Payload, "masked part of a refused response", dir, log)
					return
				}
				// Responses the codec finished before the refused one go
				// first, or the client reads the deny frame as their answer.
				// After a write that may have stopped inside one of them, a
				// deny frame would garble it: close instead.
				if writeBeforeClose(target, d.Preceding, "responses before a refused one", dir, log) {
					s.writeDenyFrame(g, target, dir, d, log)
				}
				return
			}

			if len(d.Payload) > 0 {
				if dir == inspect.FromClient {
					// Stamped BEFORE the write, not after: a fast upstream
					// can answer, and the server pump record the answer,
					// before Write returns to this goroutine. A stamp that
					// came second would miss its answer and pair with the
					// next one. A failed write ends the connection, so its
					// stamp never meets an answer.
					clock.sent(len(d.Statements))
				}
				if _, err := dst.Write(d.Payload); err != nil {
					if !isClosed(err) {
						log.Debug("forward failed", "direction", string(dir), "error", err)
					}
					return
				}
			}
		}

		if readErr != nil {
			serverEOF = readErr == io.EOF
			end(endCause(dir, readErr))
			if readErr != io.EOF && !isClosed(readErr) {
				log.Debug("read ended", "direction", string(dir), "error", readErr)
				span.fail(endCause(dir, readErr))
			}
			return
		}
	}
}

// relayBufSize is one read's worth of bytes.
const relayBufSize = 32 * 1024

// reader returns a plain read of src, one buffer reused across calls. A chunk
// is valid until the next call.
func (s *Server) reader(src net.Conn) func() ([]byte, error) {
	buf := make([]byte, relayBufSize)
	return func() ([]byte, error) {
		if s.cfg.IdleTimeout > 0 {
			_ = src.SetReadDeadline(time.Now().Add(s.cfg.IdleTimeout))
		}
		n, err := src.Read(buf)
		return buf[:n], err
	}
}

// readAhead reads src on its own goroutine, so a client that hangs up is seen
// while the pump is busy inside the gate.
//
// The pump blocks there for as long as a held statement waits on a human, and
// nothing else reads the client socket. Without this the hangup would go
// unseen until the wait ran out, and an approval landing in between would be
// spent on a statement with nobody left to run it for. A read error ends the
// connection's context the moment it happens, not when the pump gets to it.
//
// Two buffers alternate over an unbuffered channel. The reader fills one while
// the pump works on the other, and it hands the next over only when the pump
// asks for it, which is when the pump is done with the previous one. So a
// chunk is valid until the next call, as with reader, and the client is read
// at most one chunk ahead: a client that pipelined past a held statement is
// not seen hanging up until the pump drains it.
//
// A value on wake makes next return no bytes and no error. nil never does.
//
// stop releases the goroutine once the pump is gone. It may still be blocked
// in Read; closing src, which handle does, releases that.
func readAhead(src net.Conn, idle time.Duration, end context.CancelCauseFunc,
	wake <-chan struct{}) (next func() ([]byte, error), stop func()) {
	type result struct {
		data []byte
		err  error
	}
	results := make(chan result)
	quit := make(chan struct{})
	go func() {
		bufs := [2][]byte{make([]byte, relayBufSize), make([]byte, relayBufSize)}
		for i := 0; ; i ^= 1 {
			if idle > 0 {
				_ = src.SetReadDeadline(time.Now().Add(idle))
			}
			n, err := src.Read(bufs[i])
			// A read that returned BYTES ends the connection through the
			// pump instead, once those bytes have been judged. A legal
			// final request arrives together with its io.EOF on a socket
			// the client half-closed, and ending the connection here would
			// deny that request before it was even filed. A read with
			// nothing to hand over ends it now: that is the hangup the pump
			// is waiting to hear about while it holds a statement.
			if err != nil && n == 0 {
				end(endCause(inspect.FromClient, err))
			}
			select {
			case results <- result{bufs[i][:n], err}:
			case <-quit:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	next = func() ([]byte, error) {
		select {
		case r := <-results:
			return r.data, r.err
		case <-wake:
			return nil, nil
		}
	}
	return next, func() { close(quit) }
}

// endCause names the side of a connection that stopped, for whatever was
// waiting on the connection when it did. It reaches the audit record of a
// held statement, so it says what happened rather than which error type.
func endCause(dir inspect.Direction, err error) error {
	side := "the client"
	if dir == inspect.FromServer {
		side = "the upstream"
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("%s sent nothing for longer than the idle timeout", side)
	}
	return fmt.Errorf("%s closed the connection", side)
}

// isClosed suppresses the routine teardown races between the two pump
// goroutines closing each other's peer.
func isClosed(err error) bool {
	if errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return false
}
