package auth

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/session"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// laneAuth is one lane's upstream login: the pool, the rule that picks an
// entry, and the sources that materialize it. buildLanes builds it for every
// lane with a pool; buildServer and the endpoint lanes compose the relay's
// hooks from it.
type laneAuth struct {
	lane    string
	proto   inspect.Protocol
	pool    []daemon.CredentialEntry
	sources map[string]daemon.CredentialSource
	rules   []daemon.CredentialRule
	// opa is the lane's decision endpoint when select.opa names the
	// credential; nil under rules.
	opa     *policy.OPAClient
	context map[string]string
	// certProblem is why a certificate credential cannot be offered on this
	// lane; empty when it can.
	certProblem string
	// needsUser is set on a lane that logs in once, with a user.
	needsUser bool
	// owner is the person a credential is selected for when the context
	// names none; "" when the sidecar has no owner.
	owner string
	log   *slog.Logger
}

// buildLaneAuth builds a lane's upstream login. Every error is a config
// fact: a source the pool names and the block does not configure, a selector
// with no endpoint. It logs through deps.Log, the lane's logger under the
// process logger Run installed.
func buildLaneAuth(lc daemon.ListenerConfig, name string, deps daemon.AuthDeps,
	sources map[string]daemon.CredentialSource) (daemon.LaneAuth, error) {
	if !lc.HasPool() {
		return nil, errors.New("the lane has no credentials pool")
	}
	laneLog := deps.Log
	if laneLog == nil {
		laneLog = slog.Default().With("listener", name)
	}
	a := &laneAuth{
		lane:        name,
		proto:       inspect.Protocol(lc.Protocol),
		pool:        lc.Credentials.Pool,
		sources:     map[string]daemon.CredentialSource{},
		rules:       lc.Credentials.Select.Rules,
		context:     lc.Context,
		certProblem: lc.CertificateProblem(),
		needsUser:   !lc.SwapsPerRequest(),
		owner:       deps.Owner,
		log:         laneLog,
	}
	for _, e := range lc.Credentials.Pool {
		src, ok := sources[e.Source]
		if !ok {
			return nil, fmt.Errorf("credential %q names source %q, which has no credentials.%s block", e.Name, e.Source, e.Source)
		}
		a.sources[e.Source] = src
	}
	if lc.Credentials.Select.OPA {
		if deps.OPA == nil {
			return nil, errors.New("credentials.select.opa needs an opa.url on this lane")
		}
		a.opa = deps.OPA
	}
	return a, nil
}

// person is who a credential is selected for: the caller the lane verified
// for this login or request, which the relay put in ctx, else the sidecar's
// owner, else nobody. Never the login user a database client typed.
func (a *laneAuth) person(ctx context.Context) string {
	if person := session.PersonFrom(ctx); person != "" {
		return person
	}

	return a.owner
}

// Credential is the relay's SelectCredential: select for the person, write
// the person into the entry, then read from the source. A refusal wraps
// codectypes.ErrLoginRefused; a source failure is wrapped too, since the
// client is refused either way, and logged with its cause, which never
// reaches the client.
func (a *laneAuth) Credential(ctx context.Context) (daemon.Credential, error) {
	person := a.person(ctx)
	ctx = session.WithPerson(ctx, person)

	picked, value, err := a.selectEntry(ctx)
	if err != nil {
		return a.refuse("select", err)
	}

	// A per-person entry with no person is refused here: a shared
	// credential is never the fallback.
	entry, err := picked.ForPerson(person)
	if err != nil {
		return a.refuse("credential", err)
	}

	if !value.IsZero() && entry.Source != daemon.SourceOPADecision {
		return a.refuse("credential", daemon.Refused(
			"the policy gave a credential_value, and credential %q takes its value from %s", entry.Name, entry.Source))
	}

	cred, err := a.sources[entry.Source].Credential(withDecisionValue(ctx, value), entry)
	if err != nil {
		return a.refuse("credential", err)
	}

	if cred.Cert != nil && a.certProblem != "" {
		return a.refuse("credential", fmt.Errorf("credential %q: %s", entry.Name, a.certProblem))
	}

	// An http lane offers the certificate when it dials and selects again
	// per request: a second entry would ride this one's TLS identity.
	if cred.Cert != nil && a.proto == inspect.HTTP && len(a.pool) > 1 {
		return a.refuse("credential", fmt.Errorf("credential %q: a certificate credential must be the only entry of an http pool, which holds %d", entry.Name, len(a.pool)))
	}

	if a.needsUser && cred.User == "" && cred.Cert == nil && cred.GSS == nil {
		return a.refuse("credential", fmt.Errorf("credential %q: the credential holds no user (user or user_key), and a %s listener logs in with one", entry.Name, a.proto))
	}

	cred.Name = entry.Name

	return cred, nil
}

func (a *laneAuth) refuse(stage string, err error) (daemon.Credential, error) {
	if !errors.Is(err, codectypes.ErrLoginRefused) {
		// Not a refusal by rule: something this process owns failed. Say
		// why here, and give the client only that the login was refused.
		a.log.Warn("login refused by a failure, not a rule", "stage", stage, "error", err)
		return daemon.Credential{}, fmt.Errorf("%w: %s failed", codectypes.ErrLoginRefused, stage)
	}
	return daemon.Credential{}, err
}

// Authenticator is the libhoop form of Credential, for a codec that
// terminates the login itself (ClickHouse). The client's password is not
// read.
func (a *laneAuth) Authenticator() codectypes.Authenticator {
	return func(ctx context.Context, user, _ string) (codectypes.ClientIdentity, codectypes.UpstreamCredential, error) {
		client := codectypes.ClientIdentity{Subject: user}
		cred, err := a.Credential(ctx)
		if err != nil {
			return client, codectypes.UpstreamCredential{}, err
		}
		return client, codectypes.UpstreamCredential{User: cred.User, Password: cred.Password, Cert: cred.Cert, GSS: cred.GSS}, nil
	}
}

func (a *laneAuth) PoolSize() int { return len(a.pool) }

// selectEntry picks the lane's pool entry for the person of ctx: the first
// rule whose every condition holds, or the credential the lane's OPA names,
// with the value the decision gave beside it. No match is a refusal, not a
// default: a lane that fell back to its first entry would hand out a
// credential nobody mapped.
func (a *laneAuth) selectEntry(ctx context.Context) (daemon.CredentialEntry, policy.Secret, error) {
	var (
		name  string
		value policy.Secret
	)
	switch {
	case a.opa != nil:
		v, err := a.selectWithOPA(ctx)
		if err != nil {
			return daemon.CredentialEntry{}, policy.Secret{}, err
		}
		name, value = v.Credential, v.CredentialValue
	default:
		person := a.person(ctx)
		for _, r := range a.rules {
			if r.Matches(a.context, person) {
				name = r.Credential
				break
			}
		}
		if name == "" {
			return daemon.CredentialEntry{}, policy.Secret{}, daemon.Refused("no credential rule matches this listener")
		}
	}
	for _, e := range a.pool {
		if e.Name == name {
			return e, value, nil
		}
	}
	return daemon.CredentialEntry{}, policy.Secret{}, daemon.Refused("credential %q is not in the pool", name)
}

// selectWithOPA asks the lane's endpoint for the credential: a login
// statement with the lane context in input.context, and the person as
// input.context.principal, answered with `credential` beside `allow`. A
// denial refuses the login; an allow naming no credential refuses it too,
// since the policy was asked exactly that. The verdict may carry the
// credential's value, for an opa_decision entry.
func (a *laneAuth) selectWithOPA(ctx context.Context) (policy.Verdict, error) {
	names := make([]string, 0, len(a.pool))
	for _, e := range a.pool {
		names = append(names, e.Name)
	}
	pctx := map[string]string{"connection": a.lane}
	for k, v := range a.context {
		pctx[k] = v
	}
	// After the lane context, which holds no reserved key: the principal
	// is the lane's to name. With no person the key is absent, as it was
	// before a lane named one.
	if person := a.person(ctx); person != "" {
		pctx["principal"] = person
	}
	stmt := inspect.Statement{
		Protocol:  a.proto,
		Direction: inspect.FromClient,
		Operation: inspect.OpOther,
		Text:      "login",
		Metadata:  map[string]string{"phase": "login", "pool": strings.Join(names, ",")},
	}
	v := a.opa.EvaluateWith(stmt, &policy.EvalContext{Context: pctx, ConnCtx: ctx})
	switch {
	case v.Err != nil && v.Denied:
		return policy.Verdict{}, fmt.Errorf("credential selection: %w", v.Err)
	case v.Denied:
		return policy.Verdict{}, daemon.Refused("%s", messageOr(v.Message, "denied by policy"))
	case v.Credential == "":
		return policy.Verdict{}, daemon.Refused("the policy allowed the login and named no credential")
	}
	return v, nil
}

func messageOr(msg, fallback string) string {
	if msg == "" {
		return fallback
	}
	return msg
}

// The parts of the boundary pattern, each a regexp fragment under (?is).
const (
	// blank holds the control characters too: T-SQL reads them as white space.
	blank       = `[\x00-\x20]`
	dashComment = `--[^\r\n]*[\r\n]`
	hashComment = `#[^\r\n]*[\r\n]`
	// blockComment is loose on purpose: it also spans a nested comment.
	blockComment = `/\*.*?\*/`
	// execComment is either end of a MySQL executable comment: the server
	// runs what is between them.
	execComment = `/\*m?!\d*|\*/`
)

// oneOf is the regexp that matches any one of the parts.
func oneOf(parts []string) string {
	return `(?:` + strings.Join(parts, `|`) + `)`
}

// boundaryPattern is the text a dialect refuses: a statement that starts
// with a role switch, through leading comments, or a switch the dialect
// accepts in any position.
func boundaryPattern(proto inspect.Protocol) string {
	comments := []string{dashComment, blockComment}

	switch proto {
	case inspect.MySQL:
		comments = append(comments, hashComment, execComment)
	case inspect.ClickHouse:
		comments = append(comments, hashComment)
	}

	// filler is what the dialect skips. gap parts two keywords, and skip
	// is a gap that may be empty.
	filler := oneOf(append(comments, blank))
	gap := filler + `+`
	skip := filler + `*`

	// SET [scope] setting, and RESET setting.
	scopes := []string{`local`, `session`}
	settings := []string{`role\b`, `session` + gap + `authorization\b`}

	starts := []string{`exec(?:ute)?` + gap + `as\b`, `revert\b`}

	var anywhere []string

	switch proto {
	case inspect.Postgres:
		// Both are also plain settings: SET "role" TO x, set_config('role', ...).
		names := `(?:role|session_authorization)`
		settings = append(settings, `session_authorization\b`, `"`+names+`"`)
		anywhere = append(anywhere, `\bset_config"?`+skip+`\(`+skip+`'`+names+`'`)
	case inspect.MySQL, inspect.ClickHouse:
		scopes = append(scopes, `default`)
	case inspect.MSSQL:
		// The codec passes a whole batch as one text, so a switch after
		// the first statement is matched too.
		starts = append(starts, `setuser\b`)
		anywhere = append(anywhere,
			`\bexec(?:ute)?`+gap+`as`+gap+`(?:login|user)`+skip+`=`,
			`[^\w.@#$]setuser`+skip+`n?'`)
	}

	scope := `(?:` + oneOf(scopes) + gap + `)?`
	starts = append(starts, `(?:set|reset)`+gap+scope+oneOf(settings))

	return `(?is)` + oneOf(append(anywhere, `^`+skip+oneOf(starts)))
}

// credentialBoundaryRule is the guardrail every pooled SQL lane runs ahead
// of its own: under a swapped credential the database role is the sidecar's
// choice, and a statement that switches it would hand the client a role
// nobody mapped. It matches text, best effort: dynamic SQL passes it.
func credentialBoundaryRule(proto inspect.Protocol) policy.Rule {
	return policy.Rule{
		Name:    "credential_boundary",
		Type:    policy.MatchPattern,
		Pattern: boundaryPattern(proto),
		Message: "this listener logs in with a credential of its own; changing the session's role or authorization is not permitted",
	}
}

// credentialBoundary prepends the boundary rule to a pooled lane's policy,
// outside any observe wrapper: the boundary enforces whatever the lane's
// mode. Only an SQL lane has a statement to match; the rest return pol.
func credentialBoundary(pol policy.Evaluator, proto inspect.Protocol) policy.Evaluator {
	switch proto {
	case inspect.Postgres, inspect.MySQL, inspect.MSSQL, inspect.ClickHouse:
	default:
		return pol
	}
	rules, err := policy.NewRules([]policy.Rule{credentialBoundaryRule(proto)})
	if err != nil {
		// The pattern is built from constants; a compile failure is a
		// programmer error, not a config one.
		panic("sidecar/auth: credential boundary rule: " + err.Error())
	}
	if pol == nil {
		return rules
	}
	return policy.Chain{rules, pol}
}

// Swap is the http codec's Swap: the header the upstream sees in place of
// the client's credential.
func (a *laneAuth) Swap(ctx context.Context) (codechttp.SwapResult, error) {
	cred, err := a.Credential(ctx)
	if err != nil {
		return codechttp.SwapResult{}, err
	}

	return a.UpstreamHeader(cred), nil
}

// bearer reports whether a credential travels as a bearer token: one with
// no user, or a token minted for a service account.
func (a *laneAuth) bearer(cred daemon.Credential) bool {
	return cred.User == "" || a.entry(cred.Name).Source == daemon.SourceGCPImpersonation
}

// UpstreamHeader is the gRPC server's per-RPC hook: the header the upstream
// sees for a credential already resolved.
func (a *laneAuth) UpstreamHeader(cred daemon.Credential) codechttp.SwapResult {
	entry := a.entry(cred.Name)

	switch {
	case cred.Cert != nil:
		// Offered when the lane dialed; no header carries it. The codec
		// refuses a request whose certificate the connection did not offer.
		return codechttp.SwapResult{Certificate: leaf(cred.Cert)}
	case entry.WritesHeaderValue():
		return codechttp.SwapResult{Header: entry.Header, Value: cred.Password}
	case a.bearer(cred):
		return codechttp.SwapResult{Value: "Bearer " + cred.Password}
	}

	basic := base64.StdEncoding.EncodeToString([]byte(cred.User + ":" + cred.Password))

	return codechttp.SwapResult{Value: "Basic " + basic}
}

// leaf is the certificate's leaf, DER, as the upstream handshake offers it.
func leaf(cert *tls.Certificate) string {
	if len(cert.Certificate) == 0 {
		return ""
	}

	return string(cert.Certificate[0])
}

// entry is the pool entry of a credential, the zero value when the pool
// holds none by that name.
func (a *laneAuth) entry(name string) daemon.CredentialEntry {
	for _, e := range a.pool {
		if e.Name == name {
			return e
		}
	}

	return daemon.CredentialEntry{}
}
