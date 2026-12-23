// Package gate wires inspection, policy, audit and masking into the single
// decision a proxy has to make: may these bytes proceed, and in what form.
//
// # The ordering this package enforces
//
// The four capabilities are independently useful and decoupled: a codec
// knows nothing about identity, a policy knows nothing about storage. Every
// caller needs the same ordering, and getting that ordering wrong is a
// security bug:
//
//  1. Inspect the bytes.
//  2. Evaluate policy on each statement.
//  3. Audit the verdict, BEFORE the statement reaches the upstream.
//  4. On the way back, mask, then audit what was masked.
//
// Step 3 is the one to get right. Auditing after forwarding means a crash
// between the two loses the record of the statement that crashed you.
// Auditing first costs a write on the hot path and buys that record.
//
// # Scope
//
// A Gate is a function over bytes that returns a Decision. Sockets, TLS and
// routing stay with the caller, which owns the connection and enforces the
// answer. That boundary keeps a single implementation embeddable in libhoop's
// ReverseProxy, an Envoy ext_proc server, and a standalone sidecar.
package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"sync"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/session"
	"github.com/hoophq/hoop/sidecar/telemetry"
)

// Masker rewrites sensitive values out of a payload.
//
// Declared here as a narrow interface instead of imported from a masking
// package, so you can supply your own engine: a shop with an existing DLP
// service plugs it in without forking the gate.
type Masker interface {
	// Mask returns the rewritten payload, the entity names that were
	// rewritten, and how many values changed. It must never return the
	// masked VALUES: an audit record of what you masked, in the clear, has
	// un-masked it.
	Mask(data []byte) (out []byte, entities []string, count int)

	// MaskCell rewrites one already-delimited value, such as a database
	// result-set cell, and is told the column it came from.
	//
	// It exists because Mask scans for values inside an opaque blob. Once
	// the protocol has named the columns, a rule can say "mask the ssn
	// column": deterministic, and the only way to protect a column whose
	// contents no pattern detector recognizes.
	//
	// column is empty when the protocol did not name it.
	MaskCell(column string, value []byte) (out []byte, entities []string, count int)
}

// Reframer masks a length-prefixed response stream by rebuilding its frames.
//
// A codec implements it when byte substitution would corrupt the protocol:
// every Postgres DataRow declares its own size and the size of each column, so
// replacing a value without recomputing both desynchronizes the client. The
// codec decodes the frames, hands each cell to the masker, and re-encodes.
//
// Rewrite MAY return fewer bytes than it received: rows are held until their
// result set ends, because a row cannot be rebuilt once forwarded. Flush
// releases whatever is held and MUST be called when the connection closes, or
// the client's last rows are silently dropped.
type Reframer interface {
	Rewrite(data []byte, mask func(column string, value []byte) []byte) ([]byte, inspect.ReframeResult, error)
	Flush(mask func(column string, value []byte) []byte) []byte
}

// checkedFlusher is a Reframer that reports a response it refused at
// connection end (libhoop codec/http FlushChecked): a close-delimited body
// too large to mask ends only there, with its head still held. Optional; a
// Reframer without it drops such a response silently through Flush.
//
// Its flush with a nil callback discards what it holds and returns nothing;
// a non-nil callback returns it. A plain Reframer's Flush(nil) returns what
// it holds (FlushResponseChecked relies on both).
type checkedFlusher interface {
	FlushChecked(mask func(column string, value []byte) []byte) ([]byte, error)
}

// streamEnder is a codec that completes a statement only when the server
// stream ends (libhoop codec/http EndOfStream): a close-delimited HTTP
// body has no length and no terminator, so its response statement exists
// only once the upstream closes. Optional; the gate asks in EndOfStream.
type streamEnder interface {
	EndOfStream(dir inspect.Direction) []inspect.Statement
}

// responseStarter is a Reframer that knows whether the response in progress
// already went out in part (libhoop codec/http ResponseStarted).
type responseStarter interface {
	ResponseStarted() bool
}

// responseStarted reports whether a response refused with err already
// reached the client in part, so a deny frame would land inside it and the
// relay must cut the response instead (Decision.NoFrame).
//
// The codec decides, not the gate: only it knows where its protocol's
// responses begin and end. A codec that does not implement responseStarter
// keeps the deny frame, which a protocol with an in-band error (a Postgres
// ErrorResponse mid-result) can read.
func (g *Gate) responseStarted(err error) bool {
	if errors.Is(err, inspect.ErrResponseStarted) {
		return true
	}
	rs, ok := g.reframer.(responseStarter)
	return ok && rs.ResponseStarted()
}

// rewriteActivator lets a stateful codec retain request correlation before
// any server bytes arrive. Stateless reframers do not need it.
type rewriteActivator interface {
	EnableRewrite()
}

// Duplex marks a codec whose two directions decode against ONE shared state.
//
// Most codecs are per-direction: a Postgres request decoder needs nothing the
// response decoder knows, so giving each direction its own instance keeps
// their reassembly buffers apart and costs nothing.
//
// MySQL is not like that, and the difference is not cosmetic. What a server
// packet MEANS depends on state that only ever appears on the client side:
// the capability flags latched from the handshake response decide whether a
// result set ends with EOF or OK, the command in flight decides whether a
// leading 0x00 opens an OK packet or a column count, and a COM_STMT_EXECUTE
// carries an id whose SQL text arrived in an earlier COM_STMT_PREPARE.
//
// Split across two instances, each one sees half a conversation: the server
// decoder reports every reply against command 0x00, never learns the
// negotiated capabilities, and cannot name the columns a masking rule
// matches — so masking silently does nothing. That failure is invisible from
// the outside, which is why this is an interface the gate honours rather
// than a convention a codec is trusted to document.
type Duplex interface {
	// Duplex reports that both directions must share one codec instance.
	Duplex()
}

type ResourceChecker interface {
	NewResourceCheck() inspect.ResourceCheck
}

// SidePath gives the response to resp, never to the client. cancel goes on a
// new upstream connection after ctx ends.
type SidePath interface {
	Exchange(ctx context.Context, req []byte, resp inspect.CheckResponse, cancel []byte) error
}

// StreamFilter transforms connection bytes before either inspection or
// forwarding. It is for negotiation fields that decide every later packet's
// layout: ClickHouse clamps both advertised revisions here so the peers and
// decoder all speak the same bounded vocabulary.
//
// A filter may hold an incomplete prefix and return no bytes. Any error is
// fatal: once a filter has retained or changed bytes, forwarding the original
// chunk cannot reconstruct the stream.
//
// A call with no bytes asks for the bytes the filter held and can release
// now. The relay makes it on a lane whose codec runs a GSSAPI exchange: the
// server's answer releases client bytes, and no client read is due.
type StreamFilter interface {
	Filter(dir inspect.Direction, data []byte) ([]byte, error)
}

// RequestHolder marks a codec whose client bytes leave only once the gate
// has judged the request they belong to. Without it the gate forwards each
// read as it arrives, and a request split across reads reaches the upstream
// in part before its verdict: a denial then cannot recall a head the
// upstream may already act on.
//
// A codec opts in rather than every lane holding, because holding changes
// when an upstream sees a request's first byte, and the hold has been
// proven against the HTTP codec only. The bound is the inspector buffer: a
// request or message that outgrows it is refused with nothing of it
// forwarded. The unit held is what the codec reports consumed: an HTTP
// request, or a client WebSocket message with the control frames between
// its fragments.
type RequestHolder interface {
	HoldsRequests()
}

// reassemblySizer lets a codec raise the default inspector buffer to the
// largest packet its own parser admits. The codec remains the authority on
// the packet-specific cap; this only prevents the generic 8 MiB guard from
// rejecting a valid larger frame first.
type reassemblySizer interface {
	MaxReassemblyBytes() int
}

// DenyFramer renders a policy denial in the codec's native error frame.
//
// proxy.ProtocolDenyWriter knows the frames of the shipped protocols by
// name. A codec the registry did not ship (a plug-in, or a codec a custom
// binary links) is the only thing that knows its own error frame, so the
// gate asks it first and the relay falls back to the writer. Without it a
// denial on such a protocol is a bare socket close, the outcome the writer
// exists to prevent.
//
// message is never empty: the gate substitutes the generic text first.
type DenyFramer interface {
	DenyFrame(dir inspect.Direction, message string) []byte
}

// LoginTerminator is a client codec whose Filter terminated the login
// itself (ClickHouse: the single cleartext Hello). Once the first client
// Filter call returns bytes, the gate reads it one time and adopts the
// login user and metadata before any statement is judged. ok is false
// while the login is still pending or when the lane passes it through.
type LoginTerminator interface {
	Login() (user string, metadata map[string]string, ok bool)
}

// CertificateBinder is a client codec that swaps the credential of every
// request on a connection whose upstream leg offered one client
// certificate (the HTTP codec). The relay names the certificate it offered
// when it dialed, the leaf in DER, nil for none; the codec refuses a
// request whose credential is another one.
type CertificateBinder interface {
	BindUpstreamCertificate(leaf []byte)
}

// MetadataLoginUser is the session metadata key AdoptLogin files the typed
// login user under.
const MetadataLoginUser = "login_user"

// Labeled names the protocol for a human. The control-plane listener form
// reads it for a registered protocol daemon.protocolLabels does not list.
type Labeled interface {
	Label() string
}

// Close closes a codec that implements io.Closer once, even when one
// instance serves both directions. A codec backed by a resource the garbage
// collector does not reclaim (a WASM instance, a subprocess) needs it; the
// shipped codecs are plain memory and do not.

// Config assembles a Gate.
type Config struct {
	// Protocol selects the codec. Required.
	Protocol inspect.Protocol

	// Policy evaluates statements. Optional: a nil Policy inspects and
	// audits without ever denying, the observe-only mode you run for a week
	// before turning enforcement on.
	Policy policy.Evaluator

	// Audit persists events. Optional but strongly recommended; nil means
	// nothing is recorded.
	Audit audit.Sink

	// Masker rewrites response payloads. Optional; nil disables masking.
	Masker Masker

	// MaskScope says how a mask an evaluator applies to one statement
	// reaches that statement's response. Zero refuses such a statement.
	// A byte-path scope needs a codec that re-frames responses, and turns
	// its rewrite on even with no Masker. See MaskScope.
	MaskScope MaskScope

	// FailOnAuditError makes a failed audit write deny the statement.
	//
	// Default false, and the default is the uncomfortable one: a broken
	// audit sink lets statements through unrecorded. Set this true where the
	// audit trail is a compliance requirement. A sink outage then stops
	// traffic, the correct behavior for a system that exists to prove who
	// did what.
	FailOnAuditError bool

	// MaxBuffer bounds per-connection reassembly. Zero uses the inspector
	// default.
	MaxBuffer int

	// CodecFactory overrides how this Gate builds its two codecs, one per
	// direction. Nil uses the registry, which is what every lane did before
	// this field existed.
	//
	// It exists because a codec's capture options are a per-lane decision
	// the registry cannot express: Register takes a factory with no
	// arguments, so codec/http registers New(Options{}) and every lane in
	// the process shares those defaults. An HTTP lane that must expose
	// request bodies to policy has to supply its own factory.
	//
	// It MUST return a fresh codec per call. Two connections sharing one
	// stateful codec corrupt each other's reassembly buffer, which is the
	// same reason Register takes a factory rather than an instance.
	CodecFactory func() inspect.Codec

	// Metrics receives per-statement outcomes for a process-wide counter.
	// Optional; nil records nothing. Every connection's gate shares one
	// implementation, so it MUST be safe for concurrent use and MUST cost
	// no more than an atomic increment: it runs on the data path.
	Metrics Metrics

	// Telemetry receives per-statement spans, stage durations and counts
	// for the lane's OpenTelemetry export. Optional; nil records nothing,
	// which is every lane without a telemetry block. Shared by every
	// connection on the lane, so it MUST be safe for concurrent use, and
	// it runs on the data path, so it costs one instrument record.
	Telemetry telemetry.LaneRecorder

	// RequestIdentity re-derives the caller from every HTTP request instead
	// of trusting the identity the connection opened with. Optional; nil
	// keeps one identity per connection, which is every lane but http.
	//
	// It exists because a fronting proxy pools upstream connections: Envoy
	// sends alice's request and then bob's down one keep-alive socket, and a
	// connection-scoped identity files bob's request under alice. With this
	// set, a request naming a different principal ends the running session
	// and opens one for the new caller, so the trail and the policy context
	// always name who sent the request being judged.
	//
	// The codec supplies the credential: it MUST implement
	// CredentialSource, and New refuses a codec that does not, because a
	// resolver handed nothing would resolve every request to anonymous.
	RequestIdentity RequestIdentity

	// Answer lets the lane reply to a request itself, for a route the
	// sidecar reserves (the review status path). It sees each decoded http
	// request before identity and policy. It returns nil for a route it
	// does not own, or the function that renders the reply, which the gate
	// calls only when the reply can be sent (see Decision.Hangup). Nil
	// answers nothing, which is every lane but http.
	Answer func(stmt inspect.Statement) func(ctx context.Context) []byte

	// AuthenticatesCaller marks a lane that IS the authentication (a
	// caller token on a public URL), where nothing in front vouched for
	// the caller. False is every lane behind an authenticating proxy.
	// Three things follow, each closing a way past RequestIdentity:
	//
	//   - The client codec checks each request's credential on its head
	//     (CallerAuthenticator), so a stranger is refused before the gate
	//     holds its body, and a body that never comes is refused too.
	//   - Answer replies only to a caller RequestIdentity accepts: the
	//     reserved route is as public as the listener.
	//   - Client bytes the codec cannot decode are refused, not forwarded
	//     as the honest default: nothing checked them.
	//
	// New refuses it without RequestIdentity, or with a client codec that
	// cannot take the check.
	AuthenticatesCaller bool

	// Settle reports the upstream's answer to every statement a reserved
	// approval released (policy.Review.Reserved). Nil settles nothing, and
	// no backend reserves without one. See SettleFunc.
	Settle SettleFunc
}

// CallerAuthenticator is implemented by a codec that can refuse a request's
// credential before forwarding any of it: the HTTP codec on a lane that
// authenticates its caller. New installs the gate's own check, so the codec
// and the gate admit the same callers; an error means the codec was not
// built to run it.
type CallerAuthenticator interface {
	AuthenticateCallers(check func(credential string) error) error
}

// CredentialSource is implemented by a codec that lifts a caller credential
// out of every request it decodes, the HTTP codec for the lane's identity
// header or Authorization.
//
// The codec keeps the value and puts only a handle on the statement, so the
// credential never reaches a policy input, an audit row or a model prompt
// even if something reads the statement before the gate does.
type CredentialSource interface {
	// TakeCredential returns the credential the codec lifted from this
	// request statement and removes every trace of it from stmt. ok is
	// false when stmt carries none.
	TakeCredential(stmt *inspect.Statement) (credential string, ok bool)
}

// RequestIdentity turns one request's credential into the identity behind
// it. credential is "" when the request did not carry one, and the resolver
// decides what that means: a proxy-trust header names nobody and the
// request runs as the connection; a token lane refuses it. An error refuses
// the request: a credential that cannot be verified must not be served
// under whichever identity the connection had before.
//
// Implementations are shared across connections and MUST be safe for
// concurrent use.
type RequestIdentity interface {
	Resolve(ctx context.Context, credential string) (session.Identity, error)
}

// RequestIdentityFunc adapts a function to RequestIdentity.
type RequestIdentityFunc func(ctx context.Context, credential string) (session.Identity, error)

// Resolve calls f.
func (f RequestIdentityFunc) Resolve(ctx context.Context, credential string) (session.Identity, error) {
	return f(ctx, credential)
}

// Metrics is the counting hook a Gate reports into. Declared here as a
// narrow interface rather than imported, so the package that aggregates
// (analytics) depends on nothing and the gate depends on no aggregator.
type Metrics interface {
	// Statement records one judged statement. source is the kind of
	// evaluator that denied it — a policy.Verdict.Source, or one of the
	// gate's own Source* values — and empty when it was allowed.
	Statement(denied bool, source string)
	// Masked records values rewritten out of one response.
	Masked(values int)
	// AuditError records one audit event the sink could not write.
	AuditError()
}

// Denial sources the gate reports that no evaluator produced.
const (
	// SourceAudit is the fail-closed refusal when the audit sink is down.
	SourceAudit = "audit"
	// SourceStream is a codec refusing bytes it cannot safely forward.
	SourceStream = "stream"
	// SourceIdentity is a request refused because its credential did not
	// resolve, or because its caller changed with a response outstanding.
	SourceIdentity = "identity"
	// SourcePlacement is a request refused because it carried a credential
	// outside the header that credential belongs in.
	SourcePlacement = "placement"
	// SourceCredential is a login or a request refused because the lane
	// presented no upstream credential for it.
	SourceCredential = "credential"
)

// Decision is the answer for one chunk of bytes.
type Decision struct {
	// Allowed reports whether the bytes may proceed. False means the caller
	// MUST NOT forward them.
	Allowed bool

	// Message is the operator-authored denial reason, meant to be surfaced
	// to the end user in the protocol's own error frame (a Postgres
	// ErrorResponse, an HTTP 403 body). A denial the user cannot read turns
	// into a support ticket.
	Message string

	// Detail reaches the end user after Message. The audit trail and the
	// log never carry it.
	Detail string

	// Rule identifies the policy rule that denied.
	Rule string

	// Statements are the statements decoded from this chunk, in order.
	// Present whether allowed or denied, so a caller can log them.
	Statements []inspect.Statement

	// DeniedStatement is the exact statement whose verdict stopped the
	// payload. Protocol denial writers use its wire metadata to correlate a
	// native error with the request. Nil for stream-level refusals that did
	// not decode a statement.
	DeniedStatement *inspect.Statement

	// Review names the human review a denial waits on, so a transport
	// with structured fields can carry it beside Message. Nil unless the
	// denying verdict named one.
	Review *policy.Review

	// Reply is a response the lane wrote itself, through Config.Answer.
	// The caller sends it to the client and forwards nothing. It is not a
	// denial: the request named a route the sidecar owns. Allowed is false
	// alongside it, so a caller that ignores Reply still forwards nothing.
	Reply []byte

	// Hangup ends the connection with nothing written. It is set when a
	// reserved route follows another request on the connection: HTTP/1.1
	// pairs responses with requests by order, so a reply sent now could
	// overtake the earlier response. The client resends on a fresh
	// connection, where the request comes first.
	Hangup bool

	// NoFrame marks a denial that must not write a deny frame: the denied
	// response already reached the client in part (inspect.ErrResponseStarted).
	// The caller sends Payload, what the codec masked before it refused,
	// then closes; Allowed is false alongside it.
	NoFrame bool

	// Preceding is what the caller sends ahead of the deny frame: responses
	// the codec finished, in the same read, before the one it refused. Only
	// a codec that reports the refused response had not started sets it, so
	// nothing of that response is in it.
	Preceding []byte

	// Payload is the bytes to forward. It differs from the input only when
	// masking rewrote something; otherwise it aliases the input.
	Payload []byte

	// Masked names the entity classes rewritten in Payload, and MaskedCount
	// how many values changed. Empty when nothing was masked.
	Masked      []string
	MaskedCount int

	// Err records an infrastructure failure (audit write, policy engine).
	// Allowed already reflects the configured fail-open/closed choice; this
	// is for logging.
	Err error
}

// Gate inspects one connection.
//
// Request and Response feed codecs that reassemble messages across reads, so
// each takes one caller at a time. Use one Gate per connection.
//
// On a gate from NewStatementGate, EvaluateStatement, RecordActivity,
// RecordMasked, Start, Session, Stats and Close are safe for concurrent use:
// mu guards the state they share. Adopt is not: audit reads the session it
// writes without the lock, so it runs before the first statement. A statement
// judged after Close is recorded after session_end, so a caller ends its
// calls first.
//
// The Policy, Audit, Masker, Metrics, Telemetry and Settle it holds are
// shared and must themselves be concurrency-safe.
type Gate struct {
	cfg     Config
	sess    *session.Session
	client  *inspect.Inspector
	server  *inspect.Inspector
	policy  policy.Evaluator
	audit   audit.Sink
	masker  Masker
	polCtx  map[string]string
	started bool

	// reframer is the server-side codec when it can rebuild its own frames,
	// nil otherwise. Set from the server Inspector's codec at construction,
	// so the data path does not type-assert per packet.
	reframer Reframer

	// clientFilter and serverFilter are optional pre-decode wire filters
	// discovered from their codecs. Duplex codecs may put the same filter in
	// both fields; each direction still owns its independent stream cursor.
	clientFilter StreamFilter
	serverFilter StreamFilter

	// holdRequests is set when the client codec is a RequestHolder.
	holdRequests bool

	// login is the client codec when it terminates the login in its
	// Filter; cleared once its login user has been adopted.
	login LoginTerminator

	// inLogin is set from BeginLogin to AdoptLogin: the statements judged
	// meanwhile are the lane's own login packets.
	inLogin bool

	// mu guards the counters, which Close reads while a data-path goroutine
	// may still be incrementing them, and the exchange state below, which
	// the two pump goroutines of a byte-path gate write from opposite
	// directions. The inspectors are not guarded: they are per-direction
	// and each direction has one reader.
	mu         sync.Mutex
	statements int
	denied     int
	closed     bool

	// sess and polCtx are guarded by mu too, because RequestIdentity can
	// replace both mid-connection while the other pump is judging a
	// response. Read them through session() and policyContext().
	//
	// sessionStatements and sessionDenied are the totals at the moment the
	// running session began, so its session_end row counts its own
	// statements and not the whole connection's.
	sessionStatements int
	sessionDenied     int

	// creds is the client codec's credential seam, set only when
	// Config.RequestIdentity is. outstanding counts the requests judged
	// on this connection that have no final response yet: an identity
	// change is refused while it is non-zero, because a response still
	// in flight belongs to the session that sent its request, and
	// rotating under it would file that response under the next caller.
	creds       CredentialSource
	outstanding int

	// requests counts the http requests this connection has judged. Only
	// the client direction touches it, so it needs no lock.
	requests int

	// settleQueue and settleOpen pair reserved approvals with the
	// upstream's answer, when Config.Settle is set. See settle.go.
	settleQueue []string
	settleOpen  []string

	// oneExchange says this gate lives exactly as long as one request and
	// the responses that answer it, which is true of a gate from
	// NewStatementGate (the gRPC lane builds one per RPC) and false of a
	// byte-path gate, which serves a whole connection.
	//
	// It gates skipResponses: the set of policy sources that, deciding a
	// request, declined its response side. On a one-exchange gate the set
	// simply lives as long as the gate. On a connection gate there is no
	// sound way to scope it: the codecs correlate responses to requests
	// (pgwire's extended protocol pipelines, MongoDB answers out of order
	// by requestID) but do not expose the pairing on the Statement, and a
	// direction flip is not a boundary once two requests are in flight —
	// request A's opt-out would silence OPA on request B's response. So a
	// connection gate records nothing and annotates the request instead.
	oneExchange   bool
	skipResponses map[string]bool

	// sharedCodec says both inspectors drive one codec instance (the
	// Duplex branch of New), so Close releases it once. Recorded here
	// because comparing the two codec interfaces panics on a value type
	// holding a slice or a map.
	sharedCodec bool

	// maskScope is cfg.MaskScope. The plan fields below are guarded by
	// mu: the client pump installs a plan and the server pump reads it.
	// See exchangemask.go.
	maskScope  MaskScope
	plan       []policy.ResponseMask
	planActive bool
	// planAnswered: on an HTTP lane, the plan's final response arrived.
	planAnswered bool
	// planSticky: the plan's end cannot be known; it lasts for the
	// connection. planDue counts a serial lane's markers until it ends.
	planSticky bool
	planDue    int
	// endScan and reqScan follow a serial lane's framing; nil for a
	// protocol the gate does not follow. maskOutstanding counts responses the
	// client asked for and the server has not ended; countLost says that
	// count is no longer known (a serial lane's, or httpOpen on an HTTP lane).
	endScan         ResponseEnd
	reqScan         requestCounter
	maskOutstanding int
	countLost       bool
	// respChecked and respBytes check a masked HTTP response before it is
	// forwarded; see responseRefusal.
	respChecked bool
	respBytes   int
	// httpOpen counts forwarded http requests with no final response.
	httpOpen int

	// Both are set before the pumps start.
	check inspect.ResourceCheck
	side  SidePath

	// replayer is nil when the client codec repeats no request.
	replayer policy.Replayer

	conn policy.ConnState
}

// New builds a Gate for a session.
//
// New creates two inspectors, one per direction: a codec reassembles messages
// across reads, and interleaving both halves of a duplex stream into one
// reassembly buffer would corrupt both.
//
// A codec implementing Duplex is the exception. It gets ONE instance driving
// both inspectors, because its two directions are not independent — see
// Duplex. The reassembly buffers still do not mix: those live on the
// Inspector, one per direction, and only the codec's protocol state is
// shared.
func New(sess *session.Session, cfg Config) (*Gate, error) {
	if sess == nil {
		return nil, errors.New("sidecar/gate: nil session")
	}
	if cfg.Protocol == "" {
		cfg.Protocol = sess.Protocol
	}
	if cfg.Protocol == "" {
		return nil, errors.New("sidecar/gate: no protocol configured")
	}

	newCodec := func() (inspect.Codec, error) {
		if cfg.CodecFactory == nil {
			insp, err := inspect.New(cfg.Protocol)
			if err != nil {
				return nil, err
			}
			return insp.Codec(), nil
		}
		c := cfg.CodecFactory()
		if c == nil {
			return nil, errors.New("sidecar/gate: CodecFactory returned nil")
		}
		if got := c.Protocol(); got != cfg.Protocol {
			return nil, fmt.Errorf("sidecar/gate: CodecFactory returned a %q codec for a %q lane",
				got, cfg.Protocol)
		}
		return c, nil
	}

	clientCodec, err := newCodec()
	if err != nil {
		return nil, fmt.Errorf("sidecar/gate: %w", err)
	}
	serverCodec := clientCodec
	_, sharedCodec := clientCodec.(Duplex)
	if !sharedCodec {
		if serverCodec, err = newCodec(); err != nil {
			return nil, fmt.Errorf("sidecar/gate: %w", err)
		}
	}

	client := inspect.NewWithCodec(clientCodec)
	server := inspect.NewWithCodec(serverCodec)
	maxBuffer := cfg.MaxBuffer
	if maxBuffer <= 0 {
		for _, codec := range []inspect.Codec{clientCodec, serverCodec} {
			if sized, ok := codec.(reassemblySizer); ok && sized.MaxReassemblyBytes() > maxBuffer {
				maxBuffer = sized.MaxReassemblyBytes()
			}
		}
	}
	if maxBuffer > 0 {
		client.SetMaxBuffer(maxBuffer)
		server.SetMaxBuffer(maxBuffer)
	}

	sess.Protocol = cfg.Protocol
	g := &Gate{
		cfg:    cfg,
		sess:   sess,
		client: client,
		server: server,
		policy: cfg.Policy,
		audit:  cfg.Audit,
		masker: cfg.Masker,
		polCtx: sess.PolicyContext(),

		sharedCodec: sharedCodec,
	}
	if filter, ok := clientCodec.(StreamFilter); ok {
		g.clientFilter = filter
	}
	if filter, ok := serverCodec.(StreamFilter); ok {
		g.serverFilter = filter
	}
	_, g.holdRequests = clientCodec.(RequestHolder)
	if rc, ok := clientCodec.(ResourceChecker); ok && policy.UsesResourceCheck(cfg.Policy) {
		g.check = rc.NewResourceCheck()
	}
	g.replayer, _ = clientCodec.(policy.Replayer)
	if lt, ok := clientCodec.(LoginTerminator); ok {
		g.login = lt
	}
	// Discover the re-framing capability once, so the data path does not
	// type-assert per packet. MaskSupported asks the registry's codec for
	// it at load; this asks the codec actually built, because a
	// CodecFactory can hand over anything. A masker on a codec that cannot
	// rebuild its own frames would be forwarded around silently, which is
	// the failure the load-time check exists to refuse.
	if cfg.MaskScope == MaskScopeExchange {
		return nil, errors.New("sidecar/gate: MaskScopeExchange is for a gate that serves one exchange; use NewStatementGate")
	}
	g.maskScope = cfg.MaskScope
	if cfg.MaskScope == MaskScopeSerial {
		g.endScan, g.reqScan = responseEndFor(cfg.Protocol)
	}
	if rf, ok := server.Codec().(Reframer); ok {
		g.reframer = rf
		if activator, ok := rf.(rewriteActivator); ok && (cfg.Masker != nil || cfg.MaskScope.bytePath()) {
			activator.EnableRewrite()
		}
	} else if cfg.Masker != nil {
		return nil, fmt.Errorf("sidecar/gate: a masker is configured but the %s codec (%T) cannot re-frame responses, so it could never mask them",
			cfg.Protocol, serverCodec)
	} else if cfg.MaskScope.bytePath() {
		return nil, fmt.Errorf("sidecar/gate: a mask scope is configured but the %s codec (%T) cannot re-frame responses, so it could never mask one",
			cfg.Protocol, serverCodec)
	}
	if cfg.RequestIdentity != nil {
		cs, ok := clientCodec.(CredentialSource)
		if !ok {
			return nil, fmt.Errorf("sidecar/gate: RequestIdentity is set but the %s codec (%T) lifts no credential, so every request would resolve to anonymous",
				cfg.Protocol, clientCodec)
		}
		g.creds = cs
	}
	if cfg.AuthenticatesCaller {
		if cfg.RequestIdentity == nil {
			return nil, errors.New("sidecar/gate: AuthenticatesCaller is set without RequestIdentity, so nothing would check the caller")
		}
		ca, ok := clientCodec.(CallerAuthenticator)
		if !ok {
			return nil, fmt.Errorf("sidecar/gate: AuthenticatesCaller is set but the %s codec (%T) cannot check a caller before forwarding a request",
				cfg.Protocol, clientCodec)
		}
		// The filter has no request context; the resolver behind a
		// caller check is local and ignores it.
		check := func(credential string) error {
			_, err := g.callerFor(context.Background(), credential, true)
			return err
		}
		if err := ca.AuthenticateCallers(check); err != nil {
			return nil, fmt.Errorf("sidecar/gate: %w", err)
		}
	}
	return g, nil
}

// Session returns the session this gate is inspecting now. With
// RequestIdentity set it can change between requests; see rotate.
func (g *Gate) Session() *session.Session { return g.session() }

func (g *Gate) session() *session.Session {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sess
}

func (g *Gate) policyContext() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.polCtx
}

// ErrSessionStarted is returned by Adopt once the gate has judged a
// statement.
var ErrSessionStarted = errors.New("sidecar/gate: session facts are fixed once a statement has been judged")

// Adopt records what a lane learned about the session between New and the
// first statement: the subject a pgwire StartupMessage claimed, and the
// metadata the lane lifted from it. The policy context is rebuilt so OPA
// reads the same facts the audit trail records.
//
// subject fills Identity.Subject only when nothing else has; an identity the
// operator's IdentityFn resolved saw a verified subject and outranks a claim.
// metadata is merged over the session's own, copied rather than aliased.
//
// It refuses once a statement has been judged: a policy context that changed
// mid-session would evaluate two statements of one session against two
// different actors, and the first one's verdict could not be explained.
func (g *Gate) Adopt(subject string, metadata map[string]string) error {
	return g.adopt(subject, metadata, false)
}

// AdoptLogin is Adopt for a login the lane terminated. The session of such
// a lane may already name its person (the lane's owner, or a caller the
// lane verified); the login user the client typed does not replace it, and
// is kept as metadata login_user so the trail still holds it.
//
// After BeginLogin it also ends the login phase: it succeeds once whatever
// the driver fed through the gate meanwhile, and every statement after it
// fixes the session facts as Adopt says.
func (g *Gate) AdoptLogin(user string, metadata map[string]string) error {
	return g.adopt(user, metadata, true)
}

// BeginLogin opens the login phase of a lane that terminates the login in
// the relay. The driver feeds the login packets it builds through the gate
// so the codec keeps its phase, and a codec may report one as a statement
// (an mssql LOGIN7). That statement is the lane's own handshake, judged
// before the lane knows the login user: it does not fix the session facts.
// The phase ends at AdoptLogin.
func (g *Gate) BeginLogin() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inLogin = true
}

// BindUpstreamCertificate hands the client codec the certificate the relay
// offered upstream, when the codec checks one; see CertificateBinder. Call
// it before the first Request.
func (g *Gate) BindUpstreamCertificate(leaf []byte) {
	if b, ok := g.client.Codec().(CertificateBinder); ok {
		b.BindUpstreamCertificate(leaf)
	}
}

func (g *Gate) adopt(subject string, metadata map[string]string, keepLogin bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	inLogin := keepLogin && g.inLogin
	if keepLogin {
		g.inLogin = false
	}
	if g.statements > 0 && !inLogin {
		return ErrSessionStarted
	}
	switch {
	case subject == "":
	case g.sess.Identity.Subject == "":
		g.sess.Identity.Subject = subject
	case keepLogin && g.sess.Identity.Subject != subject:
		metadata = maps.Clone(metadata)
		if metadata == nil {
			metadata = make(map[string]string, 1)
		}
		metadata[MetadataLoginUser] = subject
	}
	if len(metadata) > 0 {
		md := maps.Clone(g.sess.Metadata)
		if md == nil {
			md = make(map[string]string, len(metadata))
		}
		maps.Copy(md, metadata)
		g.sess.Metadata = md
	}
	g.polCtx = g.sess.PolicyContext()
	return nil
}

// RefuseLogin records a login the lane refused before any statement: one
// violation under rule "credential" for the running session, which the
// caller has started and closes afterwards. user is the login user the
// client named; it rides as statement metadata.
func (g *Gate) RefuseLogin(ctx context.Context, user, message string) Decision {
	stmt := inspect.Statement{
		Protocol:  g.cfg.Protocol,
		Direction: inspect.FromClient,
		Operation: inspect.OpOther,
		Text:      "login",
	}
	if user != "" {
		stmt.Metadata = map[string]string{"login.user": user}
	}

	return *g.refuse(ctx, stmt, g.session().Identity, "credential", SourceCredential, message)
}

// Start records the session-start event. Calling it is optional but makes an
// abandoned connection visible in the audit trail; without it a session that
// never issues a statement leaves no record.
//
// Idempotent.
func (g *Gate) Start(ctx context.Context) error {
	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return nil
	}
	g.started = true
	g.mu.Unlock()

	if g.audit == nil {
		return nil
	}
	return g.writeAudit(ctx, audit.SessionStartEvent(g.session()))
}

// Request inspects bytes travelling client -> upstream and decides whether
// they may proceed.
//
// The returned Decision.Payload is what the caller should forward. On a
// denial the caller MUST NOT forward anything and should surface
// Decision.Message in the protocol's error frame.
//
// Bytes that do not complete a statement are buffered and produce an allowed
// Decision with no statements. A partial message cannot be judged. On a
// RequestHolder codec the Payload then carries none of it, and the whole
// message leaves with the call that completes it; on any other codec the
// Payload is the bytes as they arrived.
func (g *Gate) Request(ctx context.Context, data []byte) Decision {
	d := g.inspect(ctx, inspect.FromClient, data)
	if g.check != nil && d.Allowed && len(d.Reply) == 0 {
		g.check.Observe(inspect.FromClient, d.Payload)
	}
	return d
}

// AttachSidePath must be called before the first Request.
func (g *Gate) AttachSidePath(sp SidePath) { g.side = sp }

func (g *Gate) HasResourceCheck() bool { return g.check != nil }

// Response inspects bytes travelling upstream -> client.
//
// Masking applies here: Decision.Payload may differ from the input. A policy
// denial on a response is meaningful too. A rule can forbid a 5xx body or a
// result set touching a protected column, and the caller must honor the
// denial instead of forwarding what it already has in hand.
func (g *Gate) Response(ctx context.Context, data []byte) Decision {
	if g.check != nil {
		g.check.Observe(inspect.FromServer, data)
	}
	return g.inspect(ctx, inspect.FromServer, data)
}

// FlushResponse returns any response bytes the codec is still holding after a
// normal response-stream completion.
//
// A re-framing codec buffers rows until their result set ends, because a row
// cannot be rebuilt once forwarded. If the connection closes mid-result-set
// those rows would be dropped, silently truncating the client's output, a
// worse failure than masking late. The relay MUST call this before a normal
// server pump stops. A denied or unsafe response must call DiscardResponse
// instead so held rows cannot follow the protocol error.
//
// Returns nil when nothing is held or the codec does not re-frame.
func (g *Gate) FlushResponse() []byte {
	out, _ := g.FlushResponseChecked()
	return out
}

// ErrMaskedTailDropped is FlushResponseChecked's error when the connection
// ended while an AI mask owned the response in flight.
var ErrMaskedTailDropped = errors.New("sidecar/gate: the connection ended inside a response an AI data masking " +
	"rule applies to; the bytes the codec still held were dropped, not forwarded")

// FlushResponseChecked is FlushResponse, and says when it dropped bytes.
//
// While an AI mask (a plan) owns the response in flight, nothing held is
// released: a codec's flush forwards a partial frame as it came, unmasked,
// whatever the masker. The held bytes are dropped, the refusal is recorded
// on the trail, and the error is ErrMaskedTailDropped. The client gets a
// truncated response, which an upstream that closed mid-response sends it
// anyway.
//
// Otherwise it reports a held response the codec refused
// (inspect.ErrStreamUnsafe) with no bytes. The codec still held its head, so
// nothing of it reached the client: the relay answers with its deny frame.
// That refusal is audited and counted here when the lane masks.
func (g *Gate) FlushResponseChecked() ([]byte, error) {
	if g.reframer == nil {
		return nil, nil
	}
	flush := func(mask func(column string, value []byte) []byte) ([]byte, error) {
		if cf, ok := g.reframer.(checkedFlusher); ok {
			return cf.FlushChecked(mask)
		}
		return g.reframer.Flush(mask), nil
	}
	if !g.masksResponses() {
		return flush(nil)
	}
	if plan := g.flushPlan(); len(plan) > 0 {
		// What the codec held is read, never forwarded, to say whether
		// there was any. A plain Flush(nil) returns it (postgres, mysql,
		// oracle, mongodb, mssql); a checkedFlusher discards it there, so
		// it is asked with a callback that changes nothing, and a refusal
		// also says bytes were held.
		var (
			held []byte
			err  error
		)
		if cf, ok := g.reframer.(checkedFlusher); ok {
			held, err = cf.FlushChecked(func(_ string, value []byte) []byte { return value })
		} else {
			held = g.reframer.Flush(nil)
		}
		if len(held) == 0 && err == nil {
			return nil, nil
		}
		g.writeAudit(context.Background(), audit.ErrorEvent(g.session(), ErrMaskedTailDropped))
		g.mu.Lock()
		g.denied++
		g.mu.Unlock()
		g.countStatement(true, SourceMaskScope)
		return nil, ErrMaskedTailDropped
	}
	// Rows masked here were held back by the codec and never passed through
	// maskByReframing, so this is their only chance to be counted. No plan
	// owns them: only the lane's masker applies.
	mask := g.cellMasker(nil)
	masked := 0
	out, err := flush(func(column string, value []byte) []byte {
		res, _, n := mask(column, value)
		if n == 0 {
			return value
		}
		masked += n
		return res
	})
	g.countMasked(masked)
	if err != nil {
		g.writeAudit(context.Background(), audit.ErrorEvent(g.session(), err))
		g.mu.Lock()
		g.denied++
		g.mu.Unlock()
		g.countStatement(true, SourceStream)
		return nil, err
	}
	return out, nil
}

// DiscardResponse clears response bytes held by a re-framing codec without
// returning them. A response denial has already replaced the upstream result
// with a protocol error; releasing earlier rows after that error would leak
// denied data and corrupt the response stream.
func (g *Gate) DiscardResponse() {
	if g.reframer != nil {
		g.reframer.Flush(nil)
	}
}

// EndOfStream judges the server statements a codec completes only when the
// server stream ends (libhoop codec/http EndOfStream: a close-delimited
// body). Each takes the path a decoded response takes in inspect: the
// exchange it answers, the request it releases once judged, then policy,
// audit and the counters through judge. The Decision carries the
// statements, for the relay's clock, and a denial. Most such bodies have
// reached the client by then, so the relay cannot withhold them: it
// discards what the reframer still holds and cuts the response, as for a
// denial inside one (NoFrame). A body the reframer still holds whole, head
// included (a short text body with no newline), has not: the relay
// discards it and answers with its deny frame. No bytes travel in the
// Decision.
//
// The relay calls it on a normal server EOF only, before FlushResponse, so
// the audit row precedes the last bytes out. After a read error or a reset
// the body is not whole, and a statement for it would record a reply the
// client never got; the codec's state goes with the connection.
func (g *Gate) EndOfStream() Decision {
	ctx := context.Background()
	d := Decision{Allowed: true}
	if g.server == nil {
		return d
	}
	ender, ok := g.server.Codec().(streamEnder)
	if !ok {
		return d
	}
	// Read before the codec lets go of the response: afterwards it reports
	// nothing in progress.
	started := g.responseStarted(nil)
	stmts := ender.EndOfStream(inspect.FromServer)
	d.Statements = stmts
	if len(stmts) == 0 {
		return d
	}
	var finals int
	if g.creds != nil {
		defer func() { g.releaseResponses(finals) }()
	}
	for _, stmt := range stmts {
		if isFinalHTTPResponse(stmt) {
			g.answerExchange(ctx, stmt)
			if g.creds != nil {
				finals++
			}
		}
		j := g.judge(ctx, stmt, 0)
		if j.refusal != nil {
			r := *j.refusal
			r.Statements = stmts
			r.Payload, r.NoFrame = nil, started
			return r
		}
		if j.err != nil {
			d.Err = errors.Join(d.Err, j.err)
		}
		if j.denied {
			d.Allowed = false
			d.Message = j.message
			d.Detail = j.detail
			d.Rule = j.rule
			d.Review = j.review
			denied := stmt
			d.DeniedStatement = &denied
			d.NoFrame = started
			return d
		}
	}
	return d
}

func (g *Gate) inspect(ctx context.Context, dir inspect.Direction, data []byte) (out Decision) {
	// Requests this chunk queued for a settle are not forwarded when the
	// chunk is refused, so their approvals go back.
	var queued int
	defer func() {
		if queued > 0 && !out.Allowed {
			g.dropQueued(ctx, queued)
		}
	}()
	d := Decision{Allowed: true}

	filter := g.clientFilter
	if dir == inspect.FromServer {
		filter = g.serverFilter
	}
	if filter != nil {
		filtered, err := filter.Filter(dir, data)
		var refusal *inspect.CredentialRefusal
		if errors.As(err, &refusal) {
			// The codec refused a caller before forwarding its request,
			// with the gate's own check: record it as the identity
			// refusal identify would have made, under the caller it
			// claimed. The request was never decoded, so its request line
			// stands in for the statement.
			stmt := inspect.Statement{Protocol: g.cfg.Protocol, Direction: dir, Text: refusal.Request}
			r := g.refuseAs(ctx, stmt, session.Identity{PeerAddr: g.session().Identity.PeerAddr}, refusal.Error())
			return *r
		}
		var swap *inspect.SwapRefusal
		if errors.As(err, &swap) {
			// The lane presented no upstream credential, so nothing was
			// forwarded. Filed under the running session, rule "credential".
			stmt := inspect.Statement{Protocol: g.cfg.Protocol, Direction: dir, Text: swap.Request}
			if swap.User != "" {
				stmt.Metadata = map[string]string{"login.user": swap.User}
			}

			return *g.refuse(ctx, stmt, g.session().Identity, "credential", SourceCredential, swap.Error())
		}
		var placed *inspect.PlacementRefusal
		if errors.As(err, &placed) {
			// Recorded as a caller refusal is, with its redacted request
			// line. Filed under the peer alone: the filter has checked the
			// caller's token but not resolved whom it names. Its own rule,
			// not "identity": the caller may well be one the lane admits.
			stmt := inspect.Statement{Protocol: g.cfg.Protocol, Direction: dir, Text: placed.Request}
			r := g.refuse(ctx, stmt, session.Identity{PeerAddr: g.session().Identity.PeerAddr},
				"credential-placement", SourcePlacement, placed.Error())
			return *r
		}
		if err != nil {
			d.Allowed = false
			d.Rule = "stream-filter"
			d.Message = err.Error()
			d.Err = fmt.Errorf("filter: %w", err)
			g.writeAudit(ctx, audit.ErrorEvent(g.session(), d.Err))
			g.mu.Lock()
			g.denied++
			g.mu.Unlock()
			g.countStatement(true, SourceStream)
			return d
		}
		data = filtered
		if g.login != nil && dir == inspect.FromClient && len(data) > 0 {
			if user, md, ok := g.login.Login(); ok {
				g.login = nil
				if err := g.AdoptLogin(user, md); err != nil {
					d.Allowed = false
					d.Rule = "login"
					d.Message = err.Error()
					d.Err = err
					return d
				}
			}
		}
	}
	d.Payload = data

	// A statement gate has no inspectors: its caller builds statements and
	// enters at EvaluateStatement. Refusing here beats a nil dereference,
	// and forwarding uninspected bytes is not an option this package offers.
	if g.client == nil {
		d.Allowed = false
		d.Rule = "gate"
		d.Message = "this gate evaluates statements, not bytes; use EvaluateStatement"
		d.Payload = nil
		return d
	}
	if len(data) == 0 {
		return d
	}

	insp := g.client
	var plan []policy.ResponseMask
	var ended int
	if dir == inspect.FromServer {
		insp = g.server
		plan, ended = g.serverRead(data)
		if why := g.responseRefusal(data); why != "" {
			// A masked response the codec could forward unmasked: refuse
			// it before any of its bytes leave.
			d = Decision{Allowed: false, Rule: maskScopeRule, Message: why}
			g.writeAudit(ctx, audit.ErrorEvent(g.session(), errors.New(why)))
			g.mu.Lock()
			g.denied++
			g.mu.Unlock()
			g.countStatement(true, SourceMaskScope)
			return d
		}
	}

	stmts, ready, err := insp.InspectReady(dir, data)
	if g.holdRequests && dir == inspect.FromClient {
		d.Payload = ready
	}
	d.Statements = stmts
	if r, ok := g.check.(inspect.ChunkStopper); ok && dir == inspect.FromClient && len(stmts) > 1 && slices.ContainsFunc(stmts, r.StopsChunkCheck) {
		ctx = context.WithValue(ctx, chunkSkipsKey{}, true)
	}

	// Lift every request's credential off its statement before anything
	// else can read it, including the error path below and a denial that
	// stops the loop early: the codec holds each value until it is taken.
	var (
		credentials []string
		lifted      []bool
	)
	if g.creds != nil && dir == inspect.FromClient {
		credentials = make([]string, len(stmts))
		lifted = make([]bool, len(stmts))
		for i := range stmts {
			if isHTTPRequest(stmts[i]) || isFrameRequest(stmts[i]) {
				credentials[i], lifted[i] = g.creds.TakeCredential(&stmts[i])
			}
		}
	}

	// unparsed stands for client bytes the codec could not decode. It is
	// judged after the statements the codec did decode, in stream order.
	var unparsed *inspect.Statement
	// lostCount: forwarded client bytes the codec could not decode may hold
	// requests the upstream answers and the gate never counted.
	lostCount := err != nil && dir == inspect.FromClient
	if err != nil {
		// A malformed stream is reported, and policy decides whether its
		// bytes proceed: the gate turns them into an `unknown` statement
		// with the reason in parse_error, so an OPA policy or a rule naming
		// `unknown` can refuse them. A lane with no policy forwards them,
		// because the upstream's own parser is the authority on its
		// protocol. A denial ends the connection, which is also the only
		// safe end: after a decode error the codec no longer tracks the
		// stream. Response bytes keep that forwarding default, since the
		// response may already be partly sent.
		d.Err = fmt.Errorf("inspect: %w", err)
		g.writeAudit(ctx, audit.ErrorEvent(g.session(), d.Err))

		// ErrStreamUnsafe is the exception to that default, and it inverts
		// it. The codec parsed these bytes and is reporting that forwarding
		// them ends its ability to see anything further. Honest-default
		// forwarding would hand the client a redirect and lose the session,
		// so this denies REGARDLESS of policy: no rule configured it, and
		// none can switch it off.
		//
		// ErrBufferOverflow denies for the same reason. It means one
		// message exceeded the reassembly budget without ever completing,
		// so the codec never produced a statement for it — forwarding the
		// chunks would run that statement with policy having seen nothing.
		// MySQL is what makes it reachable: a single logical message is
		// legal up to 16 MiB there against a default 8 MiB budget, so a
		// destructive statement padded past the limit would otherwise pass
		// a lane configured to refuse it.
		//
		// A lane that authenticates its caller refuses any client bytes
		// it could not decode, for the same reason: the honest default
		// would forward a request nothing judged.
		if errors.Is(err, inspect.ErrStreamUnsafe) ||
			errors.Is(err, inspect.ErrBufferOverflow) ||
			(g.cfg.AuthenticatesCaller && dir == inspect.FromClient) {
			d.Allowed = false
			d.Rule = "stream-unsafe"
			d.Message = err.Error()
			if dir == inspect.FromServer && g.responseStarted(err) {
				// These bytes were never masked: nothing more goes out.
				d.Payload = nil
				d.NoFrame = true
			}
			g.mu.Lock()
			g.denied++
			g.mu.Unlock()
			g.countStatement(true, SourceStream)
			return d
		}
		if dir == inspect.FromClient && g.policy != nil {
			unparsed = &inspect.Statement{
				Protocol:  g.cfg.Protocol,
				Direction: dir,
				Operation: inspect.OpUnknown,
				Metadata:  map[string]string{inspect.MetadataParseError: err.Error()},
			}
		}
	}

	// A final response keeps its request outstanding until this whole call
	// is done with it: judged, audited, masked. Releasing it before its
	// judge would let a request racing in on the other pump see nothing
	// outstanding, rotate the session, and have this response evaluated and
	// recorded under the next caller.
	var finals int
	if g.creds != nil && dir == inspect.FromServer {
		defer func() { g.releaseResponses(finals) }()
	}
	// Before any request in the chunk is judged: the reply closes the
	// connection, so a pipelined request judged first would be audited as
	// run and never forwarded.
	if g.cfg.Answer != nil {
		earlier := g.requests
		for i, stmt := range stmts {
			if !isHTTPRequest(stmt) {
				continue
			}
			if reply := g.cfg.Answer(stmt); reply != nil {
				// Resolve only: a reply is not a statement the session
				// runs, so it neither rotates the caller nor counts as
				// outstanding, the same as on a lane that answers first.
				if g.cfg.AuthenticatesCaller {
					if _, r := g.resolveCaller(ctx, stmt, credentials[i], lifted[i]); r != nil {
						r.Statements = stmts
						return *r
					}
				}
				if earlier > 0 {
					return Decision{Statements: stmts, Hangup: true}
				}
				return Decision{Statements: stmts, Reply: reply(ctx)}
			}
			earlier++
		}
	}
	// A plan is installed only once the whole read is allowed, and the
	// server read masks with the plan it found when it started.
	var install []policy.ResponseMask
	requests := 0
	if dir == inspect.FromClient {
		requests = g.countRequests(stmts)
	}
	for i, stmt := range stmts {
		if isHTTPRequest(stmt) {
			g.requests++
		}
		// Before the response is judged, so the settle stands whatever the
		// response policy does: the upstream already answered.
		if isFinalHTTPResponse(stmt) {
			g.answerExchange(ctx, stmt)
		}
		if g.creds != nil {
			switch {
			case isHTTPRequest(stmt):
				if r := g.identify(ctx, stmt, credentials[i], lifted[i]); r != nil {
					r.Statements = stmts
					return *r
				}
				g.mu.Lock()
				g.outstanding++
				g.mu.Unlock()
			case isFinalHTTPResponse(stmt):
				finals++
			case isFrameRequest(stmt) && lifted[i]:
				// A frame protocol names its caller on the frames that
				// carry a credential (a handshake, a re-auth) and on no
				// other, so a frame that lifted nothing belongs to the
				// running session. Nothing is outstanding on such a
				// lane: the codec does not pair responses to requests,
				// so a caller change applies from this frame on.
				//
				// A frame with no credential is not lifted at all, so
				// an empty lifted one is the WASM host answering ("",
				// true) when the guest's credential export failed: it
				// names nobody, and no resolver sees it.
				if credentials[i] == "" {
					r := g.refuseAs(ctx, stmt, session.Identity{PeerAddr: g.session().Identity.PeerAddr},
						"request refused: the codec lifted an empty credential")
					r.Statements = stmts
					return *r
				}
				if r := g.identify(ctx, stmt, credentials[i], true); r != nil {
					r.Statements = stmts
					return *r
				}
			}
		}
		j, stop := g.joinJudgment(ctx, &d, stmt, stmts, requests)
		if stop {
			return d
		}
		install = append(install, j.masks...)
		if isHTTPRequest(stmt) && g.queueExchange(reservedReview(j)) {
			queued++
		}
	}
	if unparsed != nil {
		// maskRefusal denies a mask on it: the codec lost the stream.
		if _, stop := g.joinJudgment(ctx, &d, *unparsed, stmts, requests); stop {
			return d
		}
	}

	// Masking is response-side only: rewriting a client's request would
	// change the statement the upstream executes, which breaks correctness
	// instead of protecting privacy.
	//
	// The codec does the rewriting, because only it knows the framing: a
	// Postgres DataRow carries its own lengths, an HTTP response its
	// Content-Length or chunk sizes, a WebSocket message its frames.
	// Substituting bytes in any of them desynchronizes the client. A codec
	// with no Reframer masks nothing here, and MaskSupported refuses the
	// config for it at load.
	if dir == inspect.FromServer && g.masksResponses() && len(data) > 0 {
		g.maskByReframing(ctx, &d, data, plan)
	}
	if dir == inspect.FromServer {
		g.answered(stmts, ended)
	} else {
		if lostCount {
			g.loseRequestCount()
		}
		g.installPlan(install, g.sent(stmts, d.Payload))
	}

	return d
}

// joinJudgment judges stmt and folds the result into d. stop is true when d
// must be returned now: a refusal replaced it, or a denial emptied its
// Payload, so nothing may be forwarded. requests is judge's.
func (g *Gate) joinJudgment(ctx context.Context, d *Decision, stmt inspect.Statement, stmts []inspect.Statement, requests int) (j judgment, stop bool) {
	j = g.judge(ctx, stmt, requests)
	if j.refusal != nil {
		*d = *j.refusal
		d.Statements = stmts
		return j, true
	}
	if j.err != nil {
		d.Err = errors.Join(d.Err, j.err)
	}
	if !j.denied {
		return j, false
	}
	d.Allowed = false
	d.Message = j.message
	d.Detail = j.detail
	d.Rule = j.rule
	d.Review = j.review
	denied := stmt
	d.DeniedStatement = &denied
	d.Payload = nil // nothing may be forwarded
	return j, true
}

// judgment is the outcome of evaluating one statement: what the caller must
// join into its Decision, and whether it must stop.
type judgment struct {
	denied  bool
	rule    string
	message string
	detail  string
	review  *policy.Review

	// err carries the non-fatal failures (a failed audit write under
	// fail-open, an evaluator's infrastructure error) for logging.
	err error

	// refusal is non-nil when the audit trail is unavailable and the gate
	// is configured to fail closed. The caller returns it as-is after
	// filling Statements; nothing may be forwarded.
	refusal *Decision

	// masks is the response mask an allowed statement carries; see
	// MaskScope.
	masks []policy.ResponseMask
}

// judge evaluates one statement: policy, counters, audit. It is the shared
// core of the byte path (inspect) and the statement path (EvaluateStatement),
// so the two cannot drift on the order that matters — audit BEFORE the
// caller forwards, because a crash between the write and the forward must
// not lose the record of the statement that ran.
//
// requests counts the statements of the read stmt arrived in, which decides
// whether a response mask the verdict carries can be tied to stmt alone.
func (g *Gate) judge(ctx context.Context, stmt inspect.Statement, requests int) judgment {
	ctx, endStatement := g.beginStatement(ctx, stmt)
	var verdict policy.Verdict
	var masks []policy.ResponseMask
	if busy := g.exchangeBusy(stmt); busy != "" {
		verdict = policy.Deny(maskScopeRule, busy)
		verdict.Source = SourceMaskScope
	} else {
		verdict, masks = g.evaluate(ctx, stmt)
		if !verdict.Denied && len(masks) > 0 {
			if why := g.maskRefusal(stmt, requests); why != "" {
				// Nothing is forwarded, so an approval the policy
				// reserved for this statement goes back.
				if r := verdict.Review; r != nil && r.Reserved {
					g.settle(ctx, []string{r.ID}, false)
				}
				denied := policy.Deny(maskScopeRule, why)
				denied.Source = SourceMaskScope
				denied.Annotations = verdict.Annotations
				denied.Err = verdict.Err
				verdict, masks = denied, nil
			}
		}
	}

	ev := audit.StatementEvent(
		g.session(), stmt, !verdict.Denied, verdict.Rule, verdict.Message)
	ev.SetRedactedMessage(verdict.RedactedMessage)
	// An evaluator's annotations (the AI analyzer's risk level) ride
	// onto the event here rather than through StatementEvent, because
	// they belong to the VERDICT and not to the statement: the same
	// statement classified twice can carry different risk.
	if len(verdict.Annotations) > 0 {
		if ev.Metadata == nil {
			ev.Metadata = make(map[string]string, len(verdict.Annotations))
		}
		for k, v := range verdict.Annotations {
			ev.Metadata[k] = v
		}
	}
	auditErr := g.writeAudit(ctx, ev)
	refused := auditErr != nil && g.cfg.FailOnAuditError

	// Counted once, after the audit result is known: a statement the policy
	// allowed but the fail-closed audit refused is a denial to the client,
	// and the counters must say what the client saw.
	denied := verdict.Denied || refused
	source := verdict.Source
	if refused {
		source = SourceAudit
	}
	g.mu.Lock()
	g.statements++
	if denied {
		g.denied++
	}
	g.mu.Unlock()
	g.countStatement(denied, source)
	endStatement(telemetry.Verdict{
		Denied:    denied,
		Source:    source,
		Rule:      verdict.Rule,
		RiskLevel: verdict.Annotations[policy.AnnotationRiskLevel],
		Err:       verdict.Err,
	})

	if refused {
		// Nothing is forwarded, so an approval the policy just reserved for
		// this statement goes back.
		if r := verdict.Review; r != nil && r.Reserved {
			g.settle(ctx, []string{r.ID}, false)
		}
		denied := stmt
		return judgment{refusal: &Decision{
			Allowed:         false,
			Message:         "audit trail unavailable; statement refused",
			Rule:            "audit",
			DeniedStatement: &denied,
			Err:             auditErr,
		}}
	}

	j := judgment{
		denied:  verdict.Denied,
		rule:    verdict.Rule,
		message: verdict.Message,
		detail:  verdict.Detail,
		review:  verdict.Review,
		err:     errors.Join(auditErr, verdict.Err),
	}
	if !verdict.Denied {
		j.masks = masks
	}
	return j
}

// NewStatementGate builds a Gate for a caller that constructs statements
// itself instead of handing over raw bytes: the gRPC lane, which terminates
// HTTP/2 in-process and holds parsed requests (ADR-0013), and later an
// ext_proc front end entering at the same point.
//
// No codecs are built and the registry is never consulted, so this works for
// a protocol with no codec — which is the point. Request and Response return
// an error Decision on such a gate; EvaluateStatement is its data path.
// Masking is the caller's job too: it holds the decoded values, and masks
// them through MaskCell, which applies the Masker Config carries and the
// plan of this exchange.
func NewStatementGate(sess *session.Session, cfg Config) (*Gate, error) {
	if sess == nil {
		return nil, errors.New("sidecar/gate: nil session")
	}
	if cfg.Protocol == "" {
		cfg.Protocol = sess.Protocol
	}
	if cfg.Protocol == "" {
		return nil, errors.New("sidecar/gate: no protocol configured")
	}
	if cfg.MaskScope.bytePath() {
		return nil, errors.New("sidecar/gate: a statement gate serves one exchange; its mask scope is MaskScopeExchange or none")
	}
	sess.Protocol = cfg.Protocol
	return &Gate{
		cfg:         cfg,
		sess:        sess,
		policy:      cfg.Policy,
		audit:       cfg.Audit,
		masker:      cfg.Masker,
		polCtx:      sess.PolicyContext(),
		oneExchange: true,
		maskScope:   cfg.MaskScope,
	}, nil
}

// EvaluateStatement judges one caller-built statement: policy, then audit,
// in that order, exactly as the byte path does. The returned Decision has no
// Payload; the caller owns the bytes and MUST NOT forward the unit this
// statement describes when Allowed is false.
//
// Safe on any Gate, but built for one from NewStatementGate.
func (g *Gate) EvaluateStatement(ctx context.Context, stmt inspect.Statement) Decision {
	stmts := []inspect.Statement{stmt}
	g.answerStatement(ctx, stmt)
	j := g.judge(ctx, stmt, 1)
	if stmt.Direction == inspect.FromClient && (j.refusal != nil || j.denied) {
		// On the grpc lane this refusal ends the call with the sidecar's own
		// status, which says nothing about what the upstream did with the
		// requests already forwarded: spend them, never give them back.
		g.settleUnanswered(ctx)
	}
	if j.refusal != nil {
		r := *j.refusal
		r.Statements = stmts
		return r
	}
	g.openReservation(reservedReview(j))
	g.installPlan(j.masks, 1)
	d := Decision{Allowed: !j.denied, Statements: stmts, Err: j.err}
	if j.denied {
		d.Message = j.message
		d.Detail = j.detail
		d.Rule = j.rule
		d.Review = j.review
		denied := stmt
		d.DeniedStatement = &denied
	}
	return d
}

// Refuse denies stmt for a reason the caller decided before any policy
// could: a unit it cannot inspect whole, which no rule may release. The
// denial is recorded and counted under source in the running session, as
// a policy denial is.
//
// The refusal ends the call with the sidecar's own status, so it spends the
// approvals the call still holds, in either direction, and never gives them
// back. A request refusal says nothing of what the upstream did with the
// requests before it, as for a request EvaluateStatement denies; a response
// refusal comes after the upstream answered.
//
// Built for a statement gate. The caller MUST NOT forward the unit. The
// refusal stands when the audit write fails; Err then carries the failure.
func (g *Gate) Refuse(ctx context.Context, stmt inspect.Statement, rule, source, message string) Decision {
	d := g.refuse(ctx, stmt, g.session().Identity, rule, source, message)
	g.settleUnanswered(ctx)
	d.Statements = []inspect.Statement{stmt}
	return *d
}

// Masker returns the masker this gate was configured with, nil when masking
// is off. The statement path needs it: a caller that decodes its own frames
// masks its own values, and reaching back into the Config it already handed
// over is how two copies drift.
func (g *Gate) Masker() Masker { return g.masker }

// RecordMasked writes the audit event for values a statement-level transport
// rewrote. Byte transports reach the same event through maskByReframing; a
// gRPC lane owns decoding and re-encoding itself, so it reports the result
// here after a successful proto marshal.
func (g *Gate) RecordMasked(ctx context.Context, entities []string, count int) error {
	if count == 0 {
		return nil
	}
	sort.Strings(entities)
	unique := entities[:0]
	for _, entity := range entities {
		if len(unique) == 0 || unique[len(unique)-1] != entity {
			unique = append(unique, entity)
		}
	}
	g.countMasked(count)
	err := g.writeAudit(ctx, audit.MaskedEvent(g.session(), unique, count))
	if g.cfg.FailOnAuditError {
		return err
	}
	return nil
}

// RecordActivity writes one non-statement record for this session: a
// capability admitted or refused, a terminal's geometry, a forward carried,
// a file transferred.
//
// It goes through the gate rather than straight to the sink so a lane has
// ONE place that knows about the session, the sink and the fail-closed
// policy. A lane that wrote to the sink itself would be a second audit path
// that could disagree with this one about whether an unrecorded event may
// still proceed.
//
// attrs is flat metadata and must never carry session content.
func (g *Gate) RecordActivity(ctx context.Context, activity string, attrs map[string]string) error {
	err := g.writeAudit(ctx, audit.ActivityEvent(g.session(), activity, attrs))
	if g.cfg.FailOnAuditError {
		return err
	}
	return nil
}

// maskByReframing hands the stream to the codec, which masks each cell and
// rebuilds the frames around the results.
//
// The codec may return FEWER bytes than it was given: rows are held back until
// their result set ends, because a row cannot be rebuilt once forwarded. That
// is safe for a relay, since the held bytes arrive on a later call or on
// Close, and it is why Gate.Close flushes.
//
// plan is the response mask of the exchange this read belongs to, applied
// after the lane's masker. A read nothing must mask (mustMask) goes to the
// codec with no callback.
func (g *Gate) maskByReframing(ctx context.Context, d *Decision, data []byte, plan []policy.ResponseMask) {
	var (
		entities []string
		seen     = map[string]bool{}
		mask     = g.cellMasker(plan)
	)
	rewrite := func(column string, value []byte) []byte {
		masked, names, n := mask(column, value)
		if n == 0 {
			return value
		}
		for _, e := range names {
			if !seen[e] {
				seen[e] = true
				entities = append(entities, e)
			}
		}
		return masked
	}
	if !g.mustMask(plan) {
		rewrite = nil
	}
	out, res, err := g.reframer.Rewrite(data, rewrite)
	if err != nil {
		d.Err = errors.Join(d.Err, err)
		g.writeAudit(ctx, audit.ErrorEvent(g.session(), err))

		// A reframer returning ErrStreamUnsafe has recognized a response it
		// cannot rebuild without leaking cleartext or losing packet
		// boundaries. Treat it like the same error from Decode: deny the
		// response so the proxy writes the protocol error and closes.
		if errors.Is(err, inspect.ErrStreamUnsafe) {
			d.Allowed = false
			d.Rule = "stream-unsafe"
			d.Message = err.Error()
			d.Payload = nil
			if g.responseStarted(err) {
				// The head and earlier masked units already left the codec,
				// on this call or a former one. A deny frame now would be a
				// second status line inside the first response: send what
				// the codec masked and cut the response instead.
				d.Payload = out
				d.NoFrame = true
				g.recordMasked(ctx, d, entities, res.Cells)
			} else if _, ok := g.reframer.(responseStarter); ok {
				// The refused response has not started, so out holds only
				// the responses before it, whole. Dropping them would make
				// the client read the deny frame as their answer.
				d.Preceding = out
				g.recordMasked(ctx, d, entities, res.Cells)
			}
			g.mu.Lock()
			g.denied++
			g.mu.Unlock()
			g.countStatement(true, SourceStream)
			return
		}

		// Other malformed responses retain the historical behavior: forward
		// what the codec produced and record the error. The upstream client
		// remains the authority on malformed protocol bytes.
	}

	d.Payload = out
	if auditErr := g.recordDeclined(ctx, res); auditErr != nil && g.cfg.FailOnAuditError {
		// The one record of a masking gap could not be written, on a
		// lane that refuses to run unrecorded. The values after it would
		// travel unmasked with nothing in the trail saying so. The
		// refusal takes the shape the ErrStreamUnsafe branch above gives
		// one: what the codec already sent or rebuilt whole stays with
		// the client, and a deny frame goes only where it can start a
		// response.
		d.Err = errors.Join(d.Err, auditErr)
		d.Allowed = false
		d.Rule = "audit"
		d.Message = "audit trail unavailable; response refused"
		d.Payload = nil
		if g.responseStarted(nil) {
			d.Payload = out
			d.NoFrame = true
		} else if _, ok := g.reframer.(responseStarter); ok {
			d.Preceding = out
		}
		g.recordMasked(ctx, d, entities, res.Cells)
		g.mu.Lock()
		g.denied++
		g.mu.Unlock()
		g.countStatement(true, SourceAudit)
		return
	}
	g.recordMasked(ctx, d, entities, res.Cells)
}

// recordDeclined writes the one record a codec produces when it stops
// rewriting for the rest of the connection. Values keep travelling after
// it, unmasked, and the client sees nothing different: this row is the only
// place the gap shows. It returns the sink's error; the caller decides
// whether the lane runs unrecorded.
func (g *Gate) recordDeclined(ctx context.Context, res inspect.ReframeResult) error {
	if res.Declined == "" {
		return nil
	}
	return g.writeAudit(ctx, audit.ActivityEvent(g.session(), "masking_declined",
		map[string]string{"reason": res.Declined}))
}

// recordMasked counts and audits the cells the codec masked in bytes that
// go out, on a refusal as on a forwarded response.
func (g *Gate) recordMasked(ctx context.Context, d *Decision, entities []string, cells int) {
	if cells == 0 {
		return
	}
	sort.Strings(entities)
	d.Masked = entities
	d.MaskedCount = cells
	g.countMasked(cells)
	g.writeAudit(ctx, audit.MaskedEvent(g.session(), entities, cells))
}

// MaskSupported reports whether a protocol's response payload can be masked.
//
// The codec rebuilds its own frames around the new values: a Postgres
// DataRow, a MySQL or TDS row, an HTTP response body (Content-Length
// retagged, chunks re-chunked) or a WebSocket message. MaskSupported asks
// the codec for the Reframer capability instead of listing protocols, so a
// new re-framing codec does not require also remembering to edit this.
//
// Exported so a configuration layer can REFUSE masking on a protocol that
// cannot re-frame, instead of accepting the setting and silently never
// masking. One predicate, so the config check and the data path cannot drift.
func MaskSupported(p inspect.Protocol) bool {
	// SSH has no codec to ask. It rewrites a byte stream IN PLACE, with no
	// length header to correct and no frame to rebuild, which is safe for
	// exactly one reason — the replacement is the same size as what it
	// replaced. The daemon refuses every other mask strategy on an ssh lane
	// at load, and the lane fails the stream closed if a rewrite comes back
	// a different length. Without this branch inspect.New would be asked
	// for a protocol that has no decoder and masking would be refused on
	// the lane whose whole content path is masking.
	if p == inspect.SSH {
		return true
	}
	insp, err := inspect.New(p)
	if err != nil {
		return false
	}
	_, ok := insp.Codec().(Reframer)
	return ok
}

// MaskSupportedBy is MaskSupported for a codec the registry does not hold:
// it asks the codec a factory builds. A lane with a CodecFactory checks the
// factory, because that is the codec the data path will run.
func MaskSupportedBy(factory func() inspect.Codec) bool {
	if factory == nil {
		return false
	}
	c := factory()
	if c == nil {
		return false
	}
	// A probe never saw a byte, so a failed release has nothing to report
	// beyond what the data path's own Close will.
	defer closeCodec(c)
	_, ok := c.(Reframer)
	return ok
}

// DenyFrame renders message in the client codec's native error frame when
// the codec implements DenyFramer. ok is false otherwise, and the caller
// falls back to its protocol-keyed writer. An empty message becomes the
// generic text, the same default proxy.ProtocolDenyWriter applies, so a
// codec does not have to invent one.
func (g *Gate) DenyFrame(dir inspect.Direction, message string) (frame []byte, ok bool) {
	if g.client == nil {
		return nil, false
	}
	framer, ok := g.client.Codec().(DenyFramer)
	if !ok {
		return nil, false
	}
	if message == "" {
		message = "denied by policy"
	}
	return framer.DenyFrame(dir, message), true
}

// closeCodec releases a codec that holds a resource and reports the
// failure. See the io.Closer note above Config.
func closeCodec(c inspect.Codec) error {
	if closer, ok := c.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

// evaluate runs the policy, defaulting to allow when none is configured,
// and returns the response masks the evaluators applied to the statement.
//
// ctx rides on the evaluation context so an evaluator that waits (the
// analyzer's hold) stops when the connection ends.
func (g *Gate) evaluate(ctx context.Context, stmt inspect.Statement) (policy.Verdict, []policy.ResponseMask) {
	if g.policy == nil {
		return policy.Allow(), nil
	}
	// Attach the session facts so a Rego policy can reference the actor.
	//
	// They ride on the evaluation context rather than on a copy of the
	// client. An OPAClient is shared across connections and must not carry
	// one session's context into another's decision, and a lane that
	// consults OPA on both sides of the analyzer holds TWO of them inside a
	// policy.Chain, which a type assertion for a bare client silently
	// misses, leaving input.context empty on exactly the lanes that need it.
	ce, ok := g.policy.(policy.ContextualEvaluator)
	if !ok {
		return g.policy.Evaluate(stmt), nil
	}
	ec := &policy.EvalContext{Context: g.policyContext(), ConnCtx: ctx, Telemetry: g.stageRecorder(), Conn: &g.conn}
	if g.check != nil && g.side != nil {
		ec.ResourceCheck = resourceCheck{check: g.check, side: g.side, skip: chunkSkips(ctx)}
	}
	ec.Replayer = g.replayer
	g.seedExchange(stmt, ec)
	v := ce.EvaluateWith(stmt, ec)
	g.recordExchange(stmt, ec, &v)
	return v, ec.ResponseMasks
}

// seedExchange turns every source that declined this exchange's responses
// into a Requested veto on a response statement, which the source reads like
// any other veto.
func (g *Gate) seedExchange(stmt inspect.Statement, ec *policy.EvalContext) {
	if stmt.Direction != inspect.FromServer {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.skipResponses) == 0 {
		return
	}
	ec.Requested = make(map[string]bool, len(g.skipResponses))
	for source := range g.skipResponses {
		ec.Requested[source] = false
	}
}

// recordExchange keeps what a request decision declined, for the responses
// that follow it. Sticky for the gate's life: a later request statement of
// the same exchange (a client-streaming message) that says nothing does not
// undo what the first one said.
//
// On a connection gate the opt-out is not kept, for the reason on
// oneExchange, and the verdict says so: the request's audit record carries
// AnnotationResponsesUnscoped, so a Rego author reading "why is OPA still
// called on every row" finds the answer in the trail rather than in this
// file.
func (g *Gate) recordExchange(stmt inspect.Statement, ec *policy.EvalContext, v *policy.Verdict) {
	if stmt.Direction != inspect.FromClient || len(ec.SkipResponses) == 0 {
		return
	}
	if !g.oneExchange {
		if v.Annotations == nil {
			v.Annotations = make(map[string]string, 1)
		}
		v.Annotations[policy.AnnotationResponsesUnscoped] = "connection"
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.skipResponses == nil {
		g.skipResponses = make(map[string]bool, len(ec.SkipResponses))
	}
	for source := range ec.SkipResponses {
		g.skipResponses[source] = true
	}
}

// writeAudit records ev even when ctx has ended.
//
// ctx is the connection's, and a statement's record is written after its
// verdict: a hold that ended because the client left still owes the trail its
// outcome. A sink that honors cancellation (SQLite does) would drop exactly
// that record.
func (g *Gate) writeAudit(ctx context.Context, ev audit.Event) error {
	if g.audit == nil {
		return nil
	}
	err := g.audit.Write(context.WithoutCancel(ctx), ev)
	if err != nil {
		if g.cfg.Metrics != nil {
			g.cfg.Metrics.AuditError()
		}
		if g.cfg.Telemetry != nil {
			g.cfg.Telemetry.AuditError()
		}
	}
	return err
}

// Close ends the session and records the closing event with the running
// session's totals. Idempotent. The error joins a codec that failed to
// release with a failed audit write, so a caller sees both.
func (g *Gate) Close(ctx context.Context) error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	sess := g.sess
	statements, denied := g.statements-g.sessionStatements, g.denied-g.sessionDenied
	g.mu.Unlock()

	g.settleUnanswered(ctx)

	sess.End()
	// Codecs go after sess.End and before the audit write: a codec that
	// is a WASM instance or a subprocess must not outlive the connection,
	// and the audit write may block.
	var err error
	if g.client != nil {
		if cerr := closeCodec(g.client.Codec()); cerr != nil {
			err = fmt.Errorf("client codec: %w", cerr)
		}
		if g.server != nil && !g.sharedCodec {
			if cerr := closeCodec(g.server.Codec()); cerr != nil {
				err = errors.Join(err, fmt.Errorf("server codec: %w", cerr))
			}
		}
	}
	if g.audit == nil {
		return err
	}
	return errors.Join(err, g.writeAudit(ctx, audit.SessionEndEvent(sess, statements, denied)))
}

// Stats reports the running totals for the whole connection, across every
// session RequestIdentity opened on it.
func (g *Gate) Stats() (statements, denied int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.statements, g.denied
}

// isHTTPRequest reports whether stmt is an HTTP request line, the unit a
// credential and an identity belong to. WebSocket messages the client sends
// after an upgrade are FromClient too, but carry no headers and belong to
// the request that opened the socket.
func isHTTPRequest(stmt inspect.Statement) bool {
	return stmt.Direction == inspect.FromClient && stmt.HTTP != nil &&
		stmt.HTTP.WebSocket == nil && stmt.HTTP.StatusCode == 0
}

// isFrameRequest reports a client statement with no HTTP shape: a database
// or plug-in frame. The credential path treats it as a request only when
// the codec lifted something from it; see inspect.
func isFrameRequest(stmt inspect.Statement) bool {
	return stmt.Direction == inspect.FromClient && stmt.HTTP == nil
}

// isFinalHTTPResponse reports whether stmt ends the exchange its request
// opened: any status of 200 and up, or the 101 after which nothing HTTP
// follows. A 1xx interim response leaves the request outstanding.
func isFinalHTTPResponse(stmt inspect.Statement) bool {
	return stmt.Direction == inspect.FromServer && stmt.HTTP != nil && stmt.HTTP.WebSocket == nil &&
		(stmt.HTTP.StatusCode >= 200 || stmt.HTTP.StatusCode == 101)
}

// identify resolves the credential one request carried and, when it names
// someone other than the running session, rotates to a session for them. A
// non-nil Decision refuses the request.
//
// A refused request is filed under the caller it claimed (anonymous when
// the credential did not resolve), never under the running session: that
// would put a stranger's attempt in the previous caller's trail.
func (g *Gate) identify(ctx context.Context, stmt inspect.Statement, credential string, lifted bool) *Decision {
	id, refused := g.resolveCaller(ctx, stmt, credential, lifted)
	if refused != nil {
		return refused
	}
	if sameIdentity(g.session().Identity, id) {
		return nil
	}
	g.mu.Lock()
	outstanding := g.outstanding
	g.mu.Unlock()
	if outstanding > 0 {
		return g.refuseAs(ctx, stmt, id,
			"request refused: the caller changed while an earlier response on this connection is still outstanding")
	}
	return g.rotate(ctx, id)
}

// resolveCaller is identify's first half: it names the caller one request's
// credential resolves to, or refuses the request. It changes no session, so
// the reserved route can ask it without the request becoming one the
// session ran.
func (g *Gate) resolveCaller(ctx context.Context, stmt inspect.Statement, credential string, lifted bool) (session.Identity, *Decision) {
	id, err := g.callerFor(ctx, credential, lifted)
	if err != nil {
		return session.Identity{}, g.refuseAs(ctx, stmt, session.Identity{PeerAddr: g.session().Identity.PeerAddr},
			"request refused: "+err.Error())
	}
	return id, nil
}

// callerFor resolves one request's credential, or says why it names nobody.
// The reason is the client's 403 body after "request refused: ", and the
// same text whether the gate refuses the request or a codec does before
// forwarding it (CallerAuthenticator).
//
// An empty credential reaches the resolver: the HTTP codec lifts one from
// every request, so "" is a request without the header, and only the
// resolver knows whether that names the connection or nobody.
func (g *Gate) callerFor(ctx context.Context, credential string, lifted bool) (session.Identity, error) {
	if !lifted {
		// New checked the codec implements the seam, so this is a codec
		// that stopped lifting mid-connection. Serving the request under
		// the old identity is the failure this whole path exists to stop.
		return session.Identity{}, errors.New("the codec lifted no credential from it")
	}
	return g.cfg.RequestIdentity.Resolve(ctx, credential)
}

// sameIdentity compares the fields that name a principal. PeerAddr and
// Attributes describe the connection or the claim, not who the caller is.
func sameIdentity(a, b session.Identity) bool {
	return a.Subject == b.Subject && a.Email == b.Email
}

// releaseResponses marks n requests answered, once their final responses
// have been judged, audited and masked.
func (g *Gate) releaseResponses(n int) {
	if n == 0 {
		return
	}
	g.mu.Lock()
	g.outstanding = max(0, g.outstanding-n)
	g.mu.Unlock()
}

// rotate ends the running session and opens one for id on the same
// connection: session_end for the old caller with its own totals, then
// session_start for the new one, then the policy context every later
// statement sees. Connection facts (name, upstream, correlation id,
// metadata) carry over; only the caller changes.
//
// A failed audit write under FailOnAuditError refuses the request, like
// any other statement the trail could not record.
func (g *Gate) rotate(ctx context.Context, id session.Identity) *Decision {
	g.mu.Lock()
	prev := g.sess
	next := g.sibling(id)
	statements, denied := g.statements-g.sessionStatements, g.denied-g.sessionDenied
	g.sess = next
	g.polCtx = next.PolicyContext()
	g.sessionStatements, g.sessionDenied = g.statements, g.denied
	started := g.started
	g.mu.Unlock()

	prev.End()
	if g.audit == nil {
		return nil
	}
	err := g.writeAudit(ctx, audit.SessionEndEvent(prev, statements, denied))
	if started {
		err = errors.Join(err, g.writeAudit(ctx, audit.SessionStartEvent(next)))
	}
	if err != nil && g.cfg.FailOnAuditError {
		g.mu.Lock()
		g.denied++
		g.mu.Unlock()
		g.countStatement(true, SourceAudit)
		return &Decision{
			Allowed: false,
			Message: "audit trail unavailable; statement refused",
			Rule:    "audit",
			Err:     err,
		}
	}
	return nil
}

// sibling returns a new session for id on this gate's connection, carrying
// the connection facts (name, upstream, correlation id, metadata) of the
// running one. Called with mu held.
func (g *Gate) sibling(id session.Identity) *session.Session {
	next := session.New(g.sess.Protocol, id)
	next.Connection = g.sess.Connection
	next.Upstream = g.sess.Upstream
	next.CorrelationID = g.sess.CorrelationID
	next.Metadata = maps.Clone(g.sess.Metadata)
	return next
}

// refuseAs denies stmt for a reason the gate itself decided and records it
// under id, so the trail and the counters say what the client saw and who
// asked. When id is not the running session's caller, the refusal gets a
// session of its own (start, the denied statement, end) and the running
// session's totals do not count it.
func (g *Gate) refuseAs(ctx context.Context, stmt inspect.Statement, id session.Identity, message string) *Decision {
	return g.refuse(ctx, stmt, id, "identity", SourceIdentity, message)
}

// refuse is refuseAs under a rule and a metrics source of the caller's
// choosing, for a refusal the gate decides on other grounds than identity.
func (g *Gate) refuse(ctx context.Context, stmt inspect.Statement, id session.Identity, rule, source, message string) *Decision {
	g.mu.Lock()
	sess := g.sess
	own := sameIdentity(sess.Identity, id)
	if !own {
		sess = g.sibling(id)
		g.sessionStatements++
		g.sessionDenied++
	}
	g.statements++
	g.denied++
	g.mu.Unlock()
	g.countStatement(true, source)

	var err error
	if !own {
		err = g.writeAudit(ctx, audit.SessionStartEvent(sess))
	}
	err = errors.Join(err, g.writeAudit(ctx, audit.StatementEvent(sess, stmt, false, rule, message)))
	if !own {
		sess.End()
		err = errors.Join(err, g.writeAudit(ctx, audit.SessionEndEvent(sess, 1, 1)))
	}
	denied := stmt
	return &Decision{
		Allowed:         false,
		Message:         message,
		Rule:            rule,
		DeniedStatement: &denied,
		Err:             err,
	}
}

// countStatement and countMasked forward to the configured Metrics. Two
// one-liners rather than a nil check at every site, so a new call site
// cannot forget the check.
func (g *Gate) countStatement(denied bool, source string) {
	if g.cfg.Metrics != nil {
		g.cfg.Metrics.Statement(denied, source)
	}
}

func (g *Gate) countMasked(values int) {
	if g.cfg.Metrics != nil {
		g.cfg.Metrics.Masked(values)
	}
	if g.cfg.Telemetry != nil {
		g.cfg.Telemetry.Masked(values)
	}
}

// beginStatement opens the statement's span, or returns ctx and a no-op
// when the lane exports nothing. The no-op is a package-level func so the
// off path allocates no closure per statement, and stmt travels by value
// so it never escapes to the heap on that path either.
func (g *Gate) beginStatement(ctx context.Context, stmt inspect.Statement) (context.Context, telemetry.EndStatement) {
	if g.cfg.Telemetry == nil {
		return ctx, endNothing
	}
	return g.cfg.Telemetry.BeginStatement(ctx, stmt)
}

func endNothing(telemetry.Verdict) {}

// stageRecorder is what the policy chain times its stages into: the lane's
// recorder, or a nil interface. The nil check matters: a nil LaneRecorder
// assigned to a StageRecorder field would be a non-nil interface holding
// nothing, and the chain would call through it.
func (g *Gate) stageRecorder() telemetry.StageRecorder {
	if g.cfg.Telemetry == nil {
		return nil
	}
	return g.cfg.Telemetry
}
