package daemon

import (
	"fmt"
	"reflect"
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

// The When keys of a credential rule: person, and context.<k>.
const (
	ruleKeyPerson  = "person"
	ruleKeyContext = "context."
)

// validateRuleKey refuses a When key the selector would never read.
func validateRuleKey(key string) bool {
	return key == ruleKeyPerson || (strings.HasPrefix(key, ruleKeyContext) && len(key) > len(ruleKeyContext))
}

// Matches reports whether every condition of the rule holds for the lane
// context and the person of the login. An empty When always matches.
func (r CredentialRule) Matches(laneCtx map[string]string, person string) bool {
	for key, want := range r.When {
		if key == ruleKeyPerson {
			if person != want {
				return false
			}

			continue
		}

		k, ok := strings.CutPrefix(key, ruleKeyContext)
		if !ok || laneCtx[k] != want {
			return false
		}
	}

	return true
}

// perPersonFields names, by JSON key, the entry fields ForPerson replaces
// the placeholder in. In command, only the arguments: ValidateCommandEntry
// refuses the placeholder in the program.
var perPersonFields = []string{"user", "path", "secret", "principal", "cert_file", "key_file", "spiffe_id", "command"}

// ForPerson returns the entry a source reads for one person: every
// placeholder of a per-person field replaced. An entry with a placeholder
// and no person it can carry is a refusal; see ExpandPerson.
func (e CredentialEntry) ForPerson(person string) (CredentialEntry, error) {
	for _, field := range []*string{&e.User, &e.Path, &e.Secret, &e.Principal, &e.CertFile, &e.KeyFile, &e.SPIFFEID} {
		value, err := ExpandPerson(*field, person)
		if err != nil {
			return CredentialEntry{}, err
		}

		*field = value
	}

	if len(e.Command) < 2 {
		return e, nil
	}

	// A copy: the pool's own entry keeps the placeholder for the next person.
	e.Command = slices.Clone(e.Command)

	for i, arg := range e.Command[1:] {
		value, err := ExpandPerson(arg, person)
		if err != nil {
			return CredentialEntry{}, err
		}

		e.Command[i+1] = value
	}

	return e, nil
}

// entryValues calls fn with the JSON key and each text value of every
// entry field. It walks the struct, so a field added later is seen.
func (e CredentialEntry) entryValues(fn func(key, value string)) {
	v := reflect.ValueOf(e)

	for i := range v.NumField() {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")

		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			fn(key, f.String())
		case reflect.Slice:
			for j := range f.Len() {
				if item := f.Index(j); item.Kind() == reflect.String {
					fn(key, item.String())
				}
			}
		}
	}
}

// IsPerPerson reports an entry that holds the placeholder in any field.
func (e CredentialEntry) IsPerPerson() bool {
	found := false
	e.entryValues(func(_, value string) { found = found || IsPerPerson(value) })

	return found
}

// misplacedPlaceholders lists the fields that hold the placeholder and are
// not replaced, by JSON key: the source would read the text as it is.
func (e CredentialEntry) misplacedPlaceholders() []string {
	var out []string
	e.entryValues(func(key, value string) {
		if IsPerPerson(value) && !slices.Contains(perPersonFields, key) && !slices.Contains(out, key) {
			out = append(out, key)
		}
	})

	return out
}

// selectsPerPerson reports a pool that names the person: a placeholder in
// an entry, or a rule on the person. A build that predates both reads the
// placeholder as text and refuses the rule key.
func (c *CredentialsConfig) selectsPerPerson() bool {
	if c == nil {
		return false
	}

	for _, e := range c.Pool {
		if e.IsPerPerson() {
			return true
		}
	}

	for _, r := range c.Select.Rules {
		if _, ok := r.When[ruleKeyPerson]; ok {
			return true
		}
	}

	return false
}

// WritesHeaderValue reports an entry an http or grpc lane writes into a
// header as it is read. On envoy_sds, header alone names the value:
// generic_secret.secret; on command, the output of the program. An
// opa_decision entry is always one.
func (e CredentialEntry) WritesHeaderValue() bool {
	return e.ValueFile != "" || e.ValueKey != "" || e.Source == SourceOPADecision ||
		((e.Source == SourceEnvoySDS || e.Source == SourceCommand) && e.Header != "")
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
	if e.Header == "" && e.ValueFile == "" && e.ValueKey == "" {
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

// validateDialCertificate checks that an http or plug-in lane can offer a
// certificate credential when it dials: the lane originates TLS, and names
// no client certificate of its own. where names the entry.
func validateDialCertificate(l ListenerConfig, where string) []string {
	if p := dialCertificateProblem(l); p != "" {
		return []string{where + ": " + p}
	}

	return nil
}

// dialCertificateProblem says why an http or plug-in lane cannot offer a
// certificate credential; "" when it can, and on any other protocol, whose
// login driver offers it.
func dialCertificateProblem(l ListenerConfig) string {
	if inspect.Protocol(l.Protocol) != inspect.HTTP && !isPluginLane(l) {
		return ""
	}

	t := l.upstreamTLS()

	switch {
	case t == nil && isPluginLane(l):
		return "a certificate is offered in the upstream TLS handshake; set upstream_tls"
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

	return dialCertificateProblem(l)
}

// poolHoldsCertificate reports a pool with an entry that is a client
// certificate, or can be one: only the secret tells on envoy_sds.
func (l ListenerConfig) poolHoldsCertificate() bool {
	if !l.HasPool() {
		return false
	}

	return slices.ContainsFunc(l.Credentials.Pool, func(e CredentialEntry) bool {
		return e.Source == SourceX509 || e.Source == SourceSPIFFE || e.Source == SourceEnvoySDS
	})
}
