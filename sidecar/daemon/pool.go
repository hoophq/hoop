package daemon

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hoophq/hoop/sidecar/analyzer"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/inspect"
)

// HasPool reports whether a lane terminates its login.
func (l ListenerConfig) HasPool() bool {
	return l.Credentials != nil && len(l.Credentials.Pool) > 0
}

// passthrough is the relay's Passthrough: a startup user the lane relays
// unchanged.
func passthrough(users []string) func(user string) bool {
	if len(users) == 0 {
		return nil
	}
	return func(user string) bool { return slices.Contains(users, user) }
}

// validateRuleKey refuses a When key the selector would never read.
func validateRuleKey(key string) bool {
	return strings.HasPrefix(key, "context.") && len(key) > len("context.")
}

// WritesHeaderValue reports an entry an http or grpc lane writes into a
// header as it is read. On envoy_sds, header alone names the value:
// generic_secret.secret.
func (e CredentialEntry) WritesHeaderValue() bool {
	return e.ValueFile != "" || e.ValueKey != "" || (e.Source == SourceEnvoySDS && e.Header != "")
}

// SwapsPerRequest reports a lane that swaps a header per request: http and
// grpc. Every other lane logs in once, with a user.
func (l ListenerConfig) SwapsPerRequest() bool {
	return inspect.Protocol(l.Protocol) == inspect.HTTP || isGRPCTransport(l)
}

// poolHidesCaller reports a pooled lane whose caller header the swap
// removes before the codec reads it. A caller_token lane reads it first.
func poolHidesCaller(l ListenerConfig) bool {
	return l.HasPool() && !l.authenticatesCaller() && codechttp.SwapRemoves(l.credentialHeader())
}

// poolCallerProblem says why a pooled http lane cannot name its caller; ""
// when it can.
func poolCallerProblem(l ListenerConfig) string {
	if !poolHidesCaller(l) {
		return ""
	}

	reader, header := "identity_header", strings.TrimSpace(l.IdentityHeader)
	if l.GoogleIdentity != nil {
		reader, header = "google_identity", "Authorization"
	}

	return fmt.Sprintf("%s reads the caller from header %q, which the credentials pool removes before the caller is read; "+
		"use caller_token, or an identity_header the pool does not remove", reader, header)
}

// poolCertificateProblem says why an http lane's pool cannot hold a
// certificate credential beside another; "" when it can.
func poolCertificateProblem(l ListenerConfig) string {
	if inspect.Protocol(l.Protocol) != inspect.HTTP || !l.HasPool() {
		return ""
	}

	pool := l.Credentials.Pool
	if len(pool) < 2 {
		return ""
	}

	for _, e := range pool {
		if e.Source != SourceX509 && e.Source != SourceSPIFFE {
			continue
		}

		return fmt.Sprintf("credentials.pool holds %d credentials, and %q is a certificate (source %s): "+
			"an http listener offers its certificate once per upstream connection and selects a credential per request; "+
			"a certificate credential must be the only entry of the pool", len(pool), e.Name, e.Source)
	}

	return ""
}

// credentialDestinations are the reserved headers an upstream reads its
// credential from, so a pool entry can write them.
var credentialDestinations = []string{"authorization", "proxy-authorization", "cookie"}

// validateEntryHeader checks header, value_file and value_key of a pool
// entry against its source and its lane. where names the entry.
func validateEntryHeader(l ListenerConfig, e CredentialEntry, where string) []string {
	if e.Header == "" && !e.WritesHeaderValue() {
		return nil
	}

	var problems []string
	pf := func(format string, args ...any) {
		problems = append(problems, where+": "+fmt.Sprintf(format, args...))
	}

	if inspect.Protocol(l.Protocol) != inspect.HTTP && !isGRPC(l) {
		pf("header, value_file and value_key write a header on an http or grpc listener, not %q", l.Protocol)

		return problems
	}

	switch {
	case e.ValueFile != "" && e.ValueKey != "":
		pf("value_file and value_key both name the value; keep one")
	case e.ValueFile != "" && e.Source != SourceSecretFiles:
		pf("value_file is a secret_files setting, not a %s one", e.Source)
	case e.ValueKey != "" && e.Source != SourceVault && e.Source != SourceGCPSecretManager && e.Source != SourceEnvoySDS:
		pf("value_key is a vault, gcp_secret_manager or envoy_sds setting, not a %s one", e.Source)
	case !e.WritesHeaderValue():
		pf("header names where a value is written; set value_file or value_key")
	}

	if e.Header == "" {
		return problems
	}

	h := strings.ToLower(e.Header)

	switch {
	case !isHeaderName(e.Header):
		pf("header %q is not a header name", e.Header)
	case h == l.credentialHeader() && !poolHidesCaller(l):
		// An identity_header lane would record the secret as the principal.
		// poolCallerProblem reports a caller header the swap always removes.
		pf("header %q is the header this listener reads its caller from; pick another", e.Header)
	case analyzer.IsClientModeHeader(h):
		// newHTTPCodec captures it on every lane.
		pf("header %q is one the sidecar captures to read the review mode, so the secret would reach the audit trail, policy and the analyzer; pick another", e.Header)
	case slices.Contains(reservedCallerTokenHeaders, h) && !slices.Contains(credentialDestinations, h):
		pf("header %q is a header HTTP framing or the sidecar already uses; pick another", e.Header)
	case l.HTTP.captures(h):
		// The gate decodes the head after the swap.
		pf("http.headers lists %q, the header this credential is written into, so the secret would reach the audit trail, policy and the analyzer; remove it from http.headers", h)
	}

	return problems
}

// validateHTTPCertificate checks that an http lane can offer a certificate
// credential: the lane originates TLS, and names no client certificate of
// its own. where names the entry.
func validateHTTPCertificate(l ListenerConfig, where string) []string {
	if p := httpCertificateProblem(l); p != "" {
		return []string{where + ": " + p}
	}

	return nil
}

// httpCertificateProblem says why an http lane cannot offer a certificate
// credential; "" when it can, and on any other protocol.
func httpCertificateProblem(l ListenerConfig) string {
	if inspect.Protocol(l.Protocol) != inspect.HTTP {
		return ""
	}

	t := l.upstreamTLS()

	switch {
	case t == nil:
		return "a certificate is offered in the upstream TLS handshake; set upstream_tls, or an https upstream URL"
	case t.CertFile != "" || t.KeyFile != "":
		return "upstream_tls.cert_file and this credential both name the client certificate; keep one"
	}

	return ""
}

// CertificateProblem says why this lane cannot offer a certificate
// credential; "" when it can.
func (l ListenerConfig) CertificateProblem() string {
	if isGRPCTransport(l) {
		return fmt.Sprintf("a certificate is offered per connection, and a %s listener swaps the credential per request", l.Protocol)
	}

	return httpCertificateProblem(l)
}
