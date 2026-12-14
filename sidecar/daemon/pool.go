package daemon

import (
	"fmt"
	"slices"
	"strings"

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
// header as it is read.
func (e CredentialEntry) WritesHeaderValue() bool { return e.ValueFile != "" || e.ValueKey != "" }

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
	case e.ValueKey != "" && e.Source != SourceVault && e.Source != SourceGCPSecretManager:
		pf("value_key is a vault or gcp_secret_manager setting, not a %s one", e.Source)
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
	case h == l.credentialHeader():
		// An identity_header lane would record the secret as the principal.
		pf("header %q is the header this listener reads its caller from; pick another", e.Header)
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
	if inspect.Protocol(l.Protocol) != inspect.HTTP {
		return nil
	}

	t := l.upstreamTLS()

	switch {
	case t == nil:
		return []string{where + ": a certificate is offered in the upstream TLS handshake; set upstream_tls, or an https upstream URL"}
	case t.CertFile != "" || t.KeyFile != "":
		return []string{where + ": upstream_tls.cert_file and this credential both name the client certificate; keep one"}
	}

	return nil
}
