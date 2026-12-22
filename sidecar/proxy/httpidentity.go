package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
)

// maxRequestHead bounds how much of the first request is read while looking
// for the identity header. It is the HTTP codec's own head limit
// (libhoop/v2/codec/http, maxHeaderBytes, 1 MiB; the same as net/http's
// DefaultMaxHeaderBytes), so turning identity_header on refuses no request
// the lane would have refused anyway. The codec does not export the
// constant; TestHTTPIdentityPeekAcceptsWhatTheCodecAccepts pins the peek to
// it. The codec applies its limit to a head it is still assembling, so a
// head that lands whole in one read past 1 MiB slips through it and not
// through this; that edge is accepted rather than matched.
const maxRequestHead = 1 << 20

// initialHeadBuffer is where the look-ahead starts. Most heads fit in one
// segment; the buffer doubles up to maxRequestHead only for the ones that
// do not, so the common connection never pays for the limit.
const initialHeadBuffer = 4 << 10

// peekHTTPIdentity reads the head of the first HTTP/1 request on conn
// WITHOUT consuming it and returns the value of header, or "" when the
// request does not carry one. Repeated header lines come back joined with
// ", ", the way the HTTP codec renders them, so the peek and the per-request
// identity check resolve the same string.
//
// # Why the relay reads ahead of the gate
//
// The gate snapshots the session's identity when it is built: the policy
// context every rule sees and the session_start audit row are both written
// before the first request byte is inspected. An identity learned from the
// request AFTER that point would leave the trail saying "anonymous" while
// the statements say otherwise. Reading the head here, before the session
// exists, is the same ordering pgwire gets from negotiateDownstream, where
// the StartupMessage names the user ahead of the gate.
//
// HTTP has no server greeting: the client always speaks first, so blocking
// on its first bytes is the protocol's own ordering. The deadline bounds a
// client that connects and never sends; it closes with no session, the same
// as a pgwire client that abandons its handshake.
//
// # What the value is worth
//
// For an identity header, everything. The header is trusted exactly as far
// as the network is: an authenticating proxy that is the only thing able to
// reach this listener set it from a verified credential, and nothing here
// can tell that from a caller who typed it. The lane documents that
// condition; this function does not check it, because it cannot. For
// Authorization the value is a bearer the lane's resolver verifies.
//
// The first request names the SESSION, not the connection. The gate reads
// every later request's credential too (gate.Config.RequestIdentity) and
// opens a new session when the caller changes, because a fronting proxy
// pools upstream connections and sends several users down one of them.
//
// A head that is not HTTP/1 is handed through unread with no identity. The
// codec refuses it with the protocol's own error, which tells the user more
// than a closed socket would.
func peekHTTPIdentity(
	conn net.Conn, header string, timeout time.Duration,
) (net.Conn, string, error) {
	if timeout > 0 {
		if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
			return nil, "", err
		}
	}

	// The head is read into a buffer that grows with it rather than into a
	// bufio.Reader sized for the limit: Peek can only look as far as its
	// buffer, and a 1 MiB buffer per accepted connection would be the price
	// of a limit almost no head reaches. Everything read, head and whatever
	// followed it in the same segment, is handed back in front of the
	// connection, so the gate's first Read sees exactly the bytes it would
	// have seen without the peek.
	buf := make([]byte, 0, initialHeadBuffer)
	head := -1 // end of the head, once found
	scanned := 0
	for head < 0 {
		if len(buf) == cap(buf) {
			if len(buf) >= maxRequestHead {
				return nil, "", fmt.Errorf("request head exceeds %d bytes", maxRequestHead)
			}
			grown := make([]byte, len(buf), min(2*cap(buf), maxRequestHead))
			copy(grown, buf)
			buf = grown
		}
		n, err := conn.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		// The separator search restarts three bytes before the previous
		// end, so a head that trickles in byte by byte is scanned once.
		if i := bytes.Index(buf[scanned:], []byte("\r\n\r\n")); i >= 0 {
			head = scanned + i + 4
			break
		}
		scanned = max(0, len(buf)-3)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, "", fmt.Errorf("client closed before sending a request: %w", err)
			}
			return nil, "", fmt.Errorf("reading the client's first request: %w", err)
		}
	}

	var value string
	// The slice ends at the blank line, so ReadRequest sees every header
	// and no body; a body it would otherwise wait for is still in buf.
	if req, perr := http.ReadRequest(bufio.NewReader(bytes.NewReader(buf[:head]))); perr == nil {
		value = strings.Join(req.Header.Values(header), ", ")
	}
	if timeout > 0 {
		// The relay's own IdleTimeout governs from here.
		if err := conn.SetDeadline(time.Time{}); err != nil {
			return nil, "", err
		}
	}
	return &prefixConn{Conn: conn, prefix: buf}, value, nil
}

// prefixConn replays bytes the peek already read before reading from the
// connection again. It keeps the connection's writes, deadlines and
// addresses, like bufferedConn; it differs in owning a plain slice, because
// the peek reads directly rather than through a bufio.Reader.
type prefixConn struct {
	net.Conn
	prefix []byte
}

func (c *prefixConn) Read(b []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(b, c.prefix)
		c.prefix = c.prefix[n:]
		if len(c.prefix) == 0 {
			c.prefix = nil // release the head once replayed
		}
		return n, nil
	}
	return c.Conn.Read(b)
}

// HeaderIdentity resolves an identity header's value to the subject it
// names, for a lane behind an authenticating proxy that sets the header
// from a login it verified.
type HeaderIdentity struct{}

// Resolve returns the trimmed value as the Subject; the value is trusted as
// far as the network is, see peekHTTPIdentity. A header that names nobody
// (absent, or only whitespace and commas, which is how repeated blank lines
// arrive) resolves to an anonymous identity, and Server.requestIdentity
// turns that into the connection's own: the proxy in front vouched for no
// one, so the request runs as whatever the connection is, never as the
// caller a previous request on it named.
func (HeaderIdentity) Resolve(_ context.Context, value string) (session.Identity, error) {
	if strings.TrimFunc(value, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) == "" {
		return session.Identity{}, nil
	}
	return session.Identity{Subject: strings.TrimSpace(value)}, nil
}

// credentialCodec is what NewServer asks of a lane's codec when the lane
// reads a credential: it must name the header it lifts.
type credentialCodec interface {
	CredentialHeader() string
}

// checkCredentialConfig refuses a credential lane whose parts disagree.
//
// An http lane names the header the relay peeks on the first request and
// the codec lifts on every request; if those differ, the first request and
// the rest resolve different values and the gate rotates sessions on every
// connection. A frame lane names no header: its codec lifts the credential
// from the frame that carries one (an mssql LOGIN7), and only the resolver
// is configured. Checking one codec at startup is enough because the
// factory builds them all from one option set.
func checkCredentialConfig(cfg Config) error {
	if cfg.CredentialHeader != "" && cfg.RequestIdentity == nil {
		return errors.New("sidecar/proxy: CredentialHeader is set without a RequestIdentity to resolve it")
	}
	if cfg.AuthenticatesCaller && cfg.CredentialHeader == "" {
		return errors.New("sidecar/proxy: AuthenticatesCaller needs a CredentialHeader, so nothing would check the caller")
	}
	if cfg.CredentialHeader == "" {
		if cfg.RequestIdentity == nil {
			return nil
		}
		// The gate refuses a RequestIdentity on a codec that lifts nothing
		// per connection; say it once at startup instead.
		if _, ok := laneCodec(cfg).(gate.CredentialSource); !ok {
			return fmt.Errorf("sidecar/proxy: RequestIdentity is set but the %s codec lifts no credential, so every session would stay anonymous", cfg.Protocol)
		}
		return nil
	}
	if cfg.Protocol != inspect.HTTP {
		return fmt.Errorf("sidecar/proxy: a credential header is only read on an http lane, not %s", cfg.Protocol)
	}
	if cfg.CodecFactory == nil {
		return errors.New("sidecar/proxy: a credential header needs a CodecFactory whose codec lifts it")
	}
	codec := cfg.CodecFactory()
	cc, ok := codec.(credentialCodec)
	if !ok || !strings.EqualFold(cc.CredentialHeader(), cfg.CredentialHeader) {
		return fmt.Errorf("sidecar/proxy: the lane's codec does not lift the %s header the relay reads", cfg.CredentialHeader)
	}
	if cfg.AuthenticatesCaller {
		// gate.New installs the real check on every connection's codec and
		// refuses one that cannot take it; asking this throwaway codec
		// stops the lane at startup instead of failing every client.
		ca, ok := codec.(gate.CallerAuthenticator)
		if !ok {
			return errors.New("sidecar/proxy: the lane authenticates its caller but its codec cannot check one")
		}
		if err := ca.AuthenticateCallers(func(string) error { return errors.New("probe") }); err != nil {
			return fmt.Errorf("sidecar/proxy: %w", err)
		}
	}
	return nil
}

// personCodec is what NewServer asks of a lane's codec when the lane
// selects a credential: the header that names the person of each request.
type personCodec interface {
	PersonHeader() string
}

// callerNamesPerson reports a lane whose CredentialHeader holds the name of
// the person each request's credential is selected for. The codec is the
// authority: it reads the same header for its per-request swap, so the
// credential the relay selects when it dials and the one the codec swaps in
// are selected for one person. A caller token names the lane's caller, not
// a person, and its codec names no such header.
func callerNamesPerson(cfg Config) bool {
	if cfg.CredentialHeader == "" || cfg.SelectCredential == nil {
		return false
	}
	pc, ok := laneCodec(cfg).(personCodec)
	return ok && strings.EqualFold(pc.PersonHeader(), cfg.CredentialHeader)
}

// requestIdentity wraps the configured resolver so every identity it
// returns keeps the connection's facts: the peer address always, and the
// whole connection identity (an IdentityFn's mTLS subject) when the request
// named nobody.
func (s *Server) requestIdentity(base session.Identity) gate.RequestIdentity {
	return gate.RequestIdentityFunc(func(ctx context.Context, credential string) (session.Identity, error) {
		id, err := s.cfg.RequestIdentity.Resolve(ctx, credential)
		if err != nil {
			return session.Identity{}, err
		}
		if id.IsAnonymous() {
			return base, nil
		}
		id.PeerAddr = base.PeerAddr
		if len(base.Attributes) > 0 {
			attrs := maps.Clone(base.Attributes)
			maps.Copy(attrs, id.Attributes)
			id.Attributes = attrs
		}
		return id, nil
	})
}

// laneCodec builds one throwaway codec the way every connection will: from
// the factory, or the registry when the lane has none. Nil when neither
// can; NewServer has already refused that lane.
func laneCodec(cfg Config) inspect.Codec {
	if cfg.CodecFactory != nil {
		return cfg.CodecFactory()
	}
	insp, err := inspect.New(cfg.Protocol)
	if err != nil {
		return nil
	}
	return insp.Codec()
}

// LoginIdentity resolves the user name a database codec lifted from its
// login (an mssql LOGIN7) into the session's principal. The name is the
// client's claim and the server's verdict: the server refuses a wrong
// password, so a session that goes on to run statements ran them as this
// user. A login the codec could not read lifts nothing and never reaches
// this; an empty name resolves to anonymous, which Server.requestIdentity
// turns into the connection's own identity. Nothing is refused here: a
// lane that wants no anonymous sessions says so in policy.
type LoginIdentity struct{}

// Resolve implements gate.RequestIdentity.
func (LoginIdentity) Resolve(_ context.Context, user string) (session.Identity, error) {
	user = strings.TrimSpace(user)
	if user == "" {
		return session.Identity{}, nil
	}
	return session.Identity{Subject: user}, nil
}
