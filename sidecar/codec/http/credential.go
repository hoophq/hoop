package http

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
	codechttp "github.com/hoophq/libhoop/v2/codec/http"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// metadataCredential names the statement metadata key carrying a lifted
// credential's handle. The handle is a counter, never the value: metadata
// reaches policy input and the audit trail, and the value is a bearer token.
const metadataCredential = "hoop.credential"

// maxHeldCredentials bounds the credentials lifted and not yet taken.
//
// The gate takes each request's credential while it evaluates that request,
// so on a healthy connection the table holds a handful. A path that decodes
// requests and never takes them would otherwise grow it for the life of the
// connection, one bearer token per request; past the bound Decode refuses
// the stream instead.
const maxHeldCredentials = 1024

// credentials lifts one header out of request statements and holds its
// values until the gate trades each handle back.
//
// The codec is Duplex: the client pump decodes requests and the server pump
// decodes responses through the same instance, so the table has its own
// lock rather than leaning on the Inspector's, which is released by the time
// the statements come back.
type credentials struct {
	header string // lowercased; "" lifts nothing
	keep   bool   // the operator's own Options.Headers named header

	// authenticates is set on a lane that IS the authentication
	// (Options.AuthenticatesCaller). The request filter checks each head's
	// credential with check before forwarding any of it, then removes the
	// header; the gate decodes what the filter forwards, so the value is
	// handed over in request order (admit) and lift takes it in the same
	// order.
	authenticates bool

	mu     sync.Mutex
	check  func(credential string) error // installed by the gate; nil refuses every request
	next   uint64
	held   map[string]string
	handed []string // authenticates: values the filter admitted, oldest first
}

// admit checks the credential of one request head before the filter
// forwards it, and hands the value on for lift. The value is the header
// joined with ", " when it was sent more than once, as libhoop renders a
// repeated header, so the check sees what the gate's own check would.
func (c *credentials) admit(req *http.Request) error {
	value := c.presented(req)
	c.mu.Lock()
	check := c.check
	c.mu.Unlock()
	if check == nil {
		// The gate installs the check when it builds the codec; a codec
		// without one cannot tell a caller from a stranger.
		return errors.New("this listener authenticates its caller, and no caller check is installed; the connection is closed")
	}
	if err := check(value); err != nil {
		// This credential names no caller: it is not a token the lane
		// knows, and the caller may hold others the lane cannot name. So
		// the path loses the values the head presents as a credential,
		// then the segments shaped like one.
		path := codechttp.NormalizePath(refusedPath(req, defaultSwapHeader, c.header))
		return &inspect.CredentialRefusal{Request: strings.TrimSpace(req.Method + " " + path), Reason: err}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.handed) >= maxHeldCredentials {
		return fmt.Errorf("%w: %d request credentials were admitted and never decoded; refusing to hold more",
			inspect.ErrStreamUnsafe, maxHeldCredentials)
	}
	c.handed = append(c.handed, value)
	return nil
}

// refusedPath is the path a refusal records in the audit trail: the path
// of req without the values the request carries in headers, each value
// whole and without its auth scheme. A vault fills a token into the path
// as readily as into a header, and a client that holds a key writes it in
// both. Values under minSecretBytes stay, as the placement guard leaves
// them.
func refusedPath(req *http.Request, headers ...string) string {
	var needles [][]byte

	for _, header := range headers {
		values := req.Header.Values(header)

		for _, v := range append(authorizationCredentials(values), values...) {
			if v = strings.TrimSpace(v); len(v) >= minSecretBytes {
				needles = append(needles, []byte(v))
			}
		}
	}

	slices.SortStableFunc(needles, func(a, b []byte) int { return len(b) - len(a) })

	return redact(req.URL.Path, needles)
}

// presented is the credential one request head carries, as admit checks
// it.
func (c *credentials) presented(req *http.Request) string {
	return strings.Join(req.Header.Values(c.header), ", ")
}

// lift moves the credential header of one request statement into the table
// and leaves only its handle in stmt.Metadata.
//
// Every request gets a handle, including one that sent no such header: that
// stores "", so the gate can tell "a request without a credential" from "a
// statement that is not a request". A header sent twice arrives as libhoop
// joins it, "a, b", and is passed on unchanged for the resolver to refuse.
// Statements that are not requests (responses, WebSocket messages) get no
// handle, only the scrub.
func (c *credentials) lift(stmt *inspect.Statement) error {
	if c.header == "" || stmt.HTTP == nil {
		return nil
	}
	value := stmt.HTTP.Headers[c.header]
	c.scrub(stmt)
	d := stmt.HTTP
	if stmt.Direction != inspect.FromClient || d.WebSocket != nil || d.StatusCode != 0 {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.authenticates {
		// One handed value per request head the filter admitted, and the
		// codec decodes exactly those heads. A request with none waiting
		// did not pass the filter, so nothing checked it before the
		// upstream saw it: refuse the stream rather than guess a value.
		if len(c.handed) == 0 {
			return fmt.Errorf("%w: a request reached the codec without passing the filter that removes its %s header",
				inspect.ErrStreamUnsafe, c.header)
		}
		value, c.handed = c.handed[0], c.handed[1:]
	}
	if len(c.held) >= maxHeldCredentials {
		return fmt.Errorf("%w: %d request credentials were lifted and never taken; refusing to hold more",
			inspect.ErrStreamUnsafe, maxHeldCredentials)
	}
	if c.held == nil {
		c.held = make(map[string]string)
	}
	c.next++
	handle := strconv.FormatUint(c.next, 10)
	c.held[handle] = value
	if stmt.Metadata == nil {
		stmt.Metadata = map[string]string{}
	}
	stmt.Metadata[metadataCredential] = handle
	return nil
}

// scrub removes the credential header from stmt's captured headers unless
// the operator allowlisted it: when only the lifting put it on libhoop's
// allowlist, nothing else may see it. An emptied map becomes nil, as libhoop
// reports no captured headers.
func (c *credentials) scrub(stmt *inspect.Statement) {
	d := stmt.HTTP
	if c.header == "" || c.keep || d == nil {
		return
	}
	delete(d.Headers, c.header)
	if len(d.Headers) == 0 {
		d.Headers = nil
	}
}

// take trades stmt's handle for the credential it stands for, removing both
// so the value is handed out once.
func (c *credentials) take(stmt *inspect.Statement) (string, bool) {
	if stmt == nil {
		return "", false
	}
	handle, ok := stmt.Metadata[metadataCredential]
	if !ok {
		return "", false
	}
	delete(stmt.Metadata, metadataCredential)

	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.held[handle]
	delete(c.held, handle)
	return value, ok
}

// SwapResult is what the upstream receives in place of the request's own
// credential.
type SwapResult struct {
	// Header names the field the credential is written into; "" is
	// Authorization.
	Header string

	// Value is the field's whole value, written as it is. "" writes no
	// field: the credential is the certificate of the upstream connection.
	Value string

	// Certificate is the leaf, DER, of the client certificate this
	// credential is; "" for a credential that is none. The relay offers a
	// certificate once, when it dials, so a request passes only when this
	// is the certificate its connection offered (BindUpstreamCertificate).
	// A string so that two results still compare with ==.
	Certificate string
}

const defaultSwapHeader = "Authorization"

func (r SwapResult) header() string {
	if r.Header == "" {
		return defaultSwapHeader
	}

	return r.Header
}

// drops reports a field the forwarded head must not carry: the field the
// swap writes, the Authorization it replaces, the Proxy-Authorization a
// client aimed at a proxy that is now the sidecar, and every Impersonate-*
// the client wrote (User, Group, Uid, Extra-*): riding a credential that
// holds the impersonate verb, it would let the client act as anyone.
func (r SwapResult) drops(name string) bool {
	return strings.EqualFold(name, r.header()) || SwapRemoves(name)
}

// SwapRemoves reports a field the swap removes from every head, whatever
// the credential writes. Validation refuses a caller read from one.
func SwapRemoves(name string) bool {
	const impersonate = "Impersonate-"

	return strings.EqualFold(name, defaultSwapHeader) ||
		strings.EqualFold(name, "Proxy-Authorization") ||
		(len(name) > len(impersonate) && strings.EqualFold(name[:len(impersonate)], impersonate))
}

// field is the line the forwarded head gets instead of the fields drops
// removes, ended by eol; nil when the result writes none.
func (r SwapResult) field(eol []byte) ([]byte, error) {
	if r.Value == "" {
		return nil, nil
	}

	return addField(nil, r.header(), r.Value, eol)
}

// swapper replaces each request's credential with the upstream's.
//
// It runs in the request filter, on the head: the one place the sidecar
// rewrites before the upstream reads it. Nothing is cached here: the
// resolver is called once per request, so a rotated credential takes
// effect on the next request even on a pooled connection.
type swapper struct {
	resolve func(ctx context.Context) (SwapResult, error)

	// personHeader, lowercased, is the header that names the person of
	// each request; "" when the lane reads none. See Codec.PersonHeader.
	personHeader string

	// callerHeader is the header the lane reads its caller from, "" when
	// it reads none. poolHeaders are the headers a credential of the
	// lane's pool is written into, beside Authorization
	// (Options.SwapHeaders). A refusal keeps their values out of the
	// request line it records; see refusedHeaders.
	callerHeader string
	poolHeaders  []string

	// offered is the leaf, DER, of the client certificate this
	// connection's upstream leg offered; "" when it offered none.
	offered string

	// wrote holds, lowercased, every header this connection's swap wrote
	// a credential into. The gate decodes a head after the swap, so the
	// codec keeps these out of the statements it reports; see scrub.
	wrote map[string]struct{}
}

// remember records the header a result wrote its credential into.
func (s *swapper) remember(res SwapResult) {
	if res.Value == "" {
		return
	}

	header := strings.ToLower(res.header())
	if _, ok := s.wrote[header]; ok {
		return
	}

	if s.wrote == nil {
		s.wrote = map[string]struct{}{}
	}

	s.wrote[header] = struct{}{}
}

// scrub removes from stmt's captured headers every header the swap wrote:
// what the head holds there is the upstream's credential, never a value the
// client sent, whoever allowlisted the name. An emptied map becomes nil, as
// libhoop reports no captured headers.
func (s *swapper) scrub(stmt *inspect.Statement) {
	d := stmt.HTTP
	if d == nil || len(d.Headers) == 0 {
		return
	}

	for header := range s.wrote {
		delete(d.Headers, header)
	}

	if len(d.Headers) == 0 {
		d.Headers = nil
	}
}

// refusedHeaders names every header whose value a refused request may hold
// as a credential: Authorization and Proxy-Authorization, the header the
// lane reads its caller from, and every header a pool entry writes, where
// a client that holds a key for the upstream sends its own.
func (s *swapper) refusedHeaders() []string {
	headers := make([]string, 0, 3+len(s.poolHeaders))
	headers = append(headers, defaultSwapHeader, "Proxy-Authorization", s.callerHeader)

	return append(headers, s.poolHeaders...)
}

// result resolves the lane's credential for one request, for the person
// the request names.
//
// A refusal is a SwapRefusal, which the gate records under rule
// "credential"; any other failure is the lane's, and ends the connection
// through the filter's deny path. The request line of a refusal holds no
// credential the request carried: the gate writes it into the audit trail.
func (s *swapper) result(req *http.Request) (SwapResult, error) {
	ctx := context.Background()
	if s.personHeader != "" {
		ctx = session.WithPerson(ctx, headerPerson(req.Header.Values(s.personHeader)))
	}

	res, err := s.resolve(ctx)
	if err == nil {
		err = s.checkCertificate(res)
	}

	if err != nil {
		if errors.Is(err, codectypes.ErrLoginRefused) {
			path := refusedPath(req, s.refusedHeaders()...)

			return SwapResult{}, &inspect.SwapRefusal{Request: strings.TrimSpace(req.Method + " " + path), Reason: err}
		}

		return SwapResult{}, fmt.Errorf("the upstream credential could not be resolved: %w", err)
	}

	s.remember(res)

	return res, nil
}

// checkCertificate refuses a credential whose TLS identity is not the one
// this connection has: the upstream reads the certificate of the handshake,
// which was made once, for the credential the lane resolved when it dialed.
func (s *swapper) checkCertificate(res SwapResult) error {
	switch {
	case res.Certificate == s.offered:
		return nil
	case s.offered == "":
		return fmt.Errorf("%w: this request's credential is a client certificate, and the upstream connection offered none", codectypes.ErrLoginRefused)
	case res.Certificate == "":
		return fmt.Errorf("%w: this request's credential is not the client certificate the upstream connection offered", codectypes.ErrLoginRefused)
	}

	return fmt.Errorf("%w: this request's credential is another client certificate than the one the upstream connection offered", codectypes.ErrLoginRefused)
}

// headerPerson is the person an identity header names: its trimmed value,
// with repeated lines joined by ", " as libhoop renders them; "" when it
// names nobody (absent, or only white space and commas). It is the subject
// proxy.HeaderIdentity resolves from the same value, so the person a
// credential is selected for is the person the session is recorded under.
func headerPerson(values []string) string {
	value := strings.Join(values, ", ")
	if strings.TrimFunc(value, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) == "" {
		return ""
	}

	return strings.TrimSpace(value)
}

// addField appends one header line. A name holding a separator or a value
// holding a line break would write a field of its own into the head, so
// both are refused: they come from the lane's config and the credential
// source, never from the client.
func addField(out []byte, name, value string, eol []byte) ([]byte, error) {
	if strings.ContainsAny(name, ": \t\r\n") {
		return nil, errors.New("the header name for the upstream credential holds a separator or a line break")
	}

	if strings.ContainsAny(value, "\r\n") {
		return nil, fmt.Errorf("the %s value for the upstream holds a line break", name)
	}

	out = append(out, name...)
	out = append(out, ": "...)
	out = append(out, value...)
	return append(out, eol...), nil
}
