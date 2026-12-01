package daemon

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/hoophq/hoop/sidecar/gate"
	googleidentity "github.com/hoophq/hoop/sidecar/identity/google"
	"github.com/hoophq/hoop/sidecar/identity/token"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

// GoogleIdentityConfig is the google_identity block on an http listener.
type GoogleIdentityConfig struct {
	// TokenInfoURL overrides Google's tokeninfo endpoint. Empty uses
	// https://oauth2.googleapis.com/tokeninfo. It exists for a network that
	// reaches Google APIs through Private Service Connect or a
	// private.googleapis.com VIP under another name; it must be https,
	// because the request body is the caller's bearer.
	TokenInfoURL string `json:"tokeninfo_url,omitempty"`
}

// googleTokenInfoTimeout bounds one tokeninfo call. The call sits on the
// request path, in front of a user's kubectl, so a Google outage must turn
// into a refused request in seconds rather than a hung one.
const googleTokenInfoTimeout = 10 * time.Second

func (g *GoogleIdentityConfig) validate() error {
	if g.TokenInfoURL == "" {
		return nil
	}
	u, err := url.Parse(g.TokenInfoURL)
	if err != nil {
		return fmt.Errorf("tokeninfo_url: %w", err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("tokeninfo_url %q must be an absolute https URL: the request carries the caller's bearer", g.TokenInfoURL)
	}
	if u.User != nil || u.RawQuery != "" {
		return errors.New("tokeninfo_url must carry no userinfo and no query string")
	}
	return nil
}

// credentialHeader is the request header an http lane lifts the caller's
// credential from, "" when the lane names no caller per request. The relay's
// first-request peek and the codec both read this one value, which is how
// proxy.NewServer can prove they agree.
//
// grpc and spanner lanes read identity_header themselves, per RPC, and never
// reach this.
func (l ListenerConfig) credentialHeader() string {
	if inspect.Protocol(l.Protocol) != inspect.HTTP || isGRPCTransport(l) || isSSH(l) {
		return ""
	}
	switch {
	case l.GoogleIdentity != nil:
		return "authorization"
	case l.CallerToken != nil:
		return l.CallerToken.header()
	case l.IdentityHeader != "":
		return strings.ToLower(strings.TrimSpace(l.IdentityHeader))
	case l.HasPool() && l.IdentityType() != IdentityNone:
		// The client's hoop key or platform token rides as the bearer;
		// a none lane verifies nothing and lifts nothing.
		return "authorization"
	}
	return ""
}

// authenticatesCaller reports a lane that is itself the authentication: a
// caller_token lane, reachable from anywhere, or a pooled lane whose
// verifier reads the bearer. The codec factory and buildServer both read
// this one predicate, so the codec's check and the gate's cannot be
// configured apart; see gate.Config.AuthenticatesCaller.
func (l ListenerConfig) authenticatesCaller() bool {
	return l.CallerToken != nil || (l.HasPool() && l.credentialHeader() != "")
}

// buildRequestIdentity returns the resolver for the credential a lane's
// codec lifts, nil when the lane has none. roots is the process trust pool,
// so a Google API reached through an intercepting proxy verifies against its
// CA. tokens is the lane's caller token file, opened by openCallerTokens.
//
// An mssql lane always has one: its codec lifts the user name from a
// readable LOGIN7, and the session is named for it. A login the codec
// cannot read (encrypted, which every driver does by default; or
// integrated) lifts nothing and the session stays anonymous, as it was
// before this resolver existed. No option turns it on or off: the name is
// information the connection already carries, and a lane that wants no
// anonymous sessions refuses them in policy.
func buildRequestIdentity(l ListenerConfig, roots *x509.CertPool, tokens *token.File) (gate.RequestIdentity, error) {
	switch {
	case inspect.Protocol(l.Protocol) == inspect.MSSQL:
		return proxy.LoginIdentity{}, nil
	case l.credentialHeader() == "":
		return nil, nil
	case l.CallerToken != nil:
		if tokens == nil {
			// A lane built without openCallerTokens. Serving it with no
			// resolver would admit everyone, so it does not start.
			return nil, errors.New("caller_token: the token file was not opened")
		}
		r, err := token.NewResolver(l.CallerToken.Name, tokens)
		if err != nil {
			return nil, fmt.Errorf("caller_token: %w", err)
		}
		return r, nil
	case l.GoogleIdentity != nil:
		client := *outboundHTTPClient(roots, "identity/google")
		client.Timeout = googleTokenInfoTimeout
		r, err := googleidentity.New(googleidentity.Options{
			TokenInfoURL: l.GoogleIdentity.TokenInfoURL,
			Client:       &client,
		})
		if err != nil {
			return nil, fmt.Errorf("google_identity: %w", err)
		}
		return r, nil
	}
	return proxy.HeaderIdentity{}, nil
}
