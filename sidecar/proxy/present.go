package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"

	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
)

// CredentialPresenter is a codec that presents the lane's upstream
// credential itself, in the bytes its filter returns: a codec plug-in with
// the upstream_credential capability. No login driver knows its protocol,
// so the relay selects the credential with SelectCredential and hands it to
// the codec one time per connection, before a byte is decoded or filtered.
type CredentialPresenter interface {
	// PresentsUpstreamCredential reports whether this codec takes one.
	PresentsUpstreamCredential() bool
	// UpstreamCredential hands over the user and the password. An error
	// refuses the connection. The codec puts the password on no statement,
	// in no log line and in no error.
	UpstreamCredential(user, password string) error
}

// GSSPresenter is a codec that carries the tokens of a Kerberos login: a
// codec plug-in with the upstream_gss capability. The relay runs the
// exchange and the codec frames its tokens. Every codec of a connection
// that takes one gets the same exchange.
type GSSPresenter interface {
	// PresentsUpstreamGSS reports whether this codec takes one.
	PresentsUpstreamGSS() bool
	// GSSService is the service part of the upstream's principal name.
	GSSService() string
	// UpstreamGSS hands over the user, the first token and the function
	// that takes the server's tokens. An error refuses the connection. The
	// codec holds the client's bytes until step reports done, and fails the
	// connection when step fails. It puts a token on no statement, in no
	// log line and in no error.
	UpstreamGSS(user string, token []byte, step func([]byte) ([]byte, bool, error)) error
}

// presentsPassword and presentsGSS report what a codec takes.
func presentsPassword(c inspect.Codec) bool {
	p, ok := c.(CredentialPresenter)

	return ok && p.PresentsUpstreamCredential()
}

func presentsGSS(c inspect.Codec) bool {
	p, ok := c.(GSSPresenter)

	return ok && p.PresentsUpstreamGSS()
}

// codecPresents reports a lane that presents the credential
// SelectCredential gives through its codec or its upstream TLS: its
// protocol has no login driver and no codec of the relay's own that swaps.
// probe is a codec the lane's factory built.
func codecPresents(cfg *Config, probe inspect.Codec) bool {
	if cfg.SelectCredential == nil {
		return false
	}

	switch cfg.Protocol {
	case inspect.HTTP, inspect.GRPC, inspect.ClickHouse:
		return false
	}

	if _, ok := loginFor(cfg.Protocol); ok {
		return false
	}

	return cfg.PresentsCertificate || presentsPassword(probe) || presentsGSS(probe)
}

// capturePresenters wraps a lane's codec factory. It keeps, in into, every
// codec the gate builds for one connection that takes an upstream
// credential of either kind.
func capturePresenters(factory func() inspect.Codec, into *[]inspect.Codec) func() inspect.Codec {
	return func() inspect.Codec {
		c := factory()
		if presentsPassword(c) || presentsGSS(c) {
			*into = append(*into, c)
		}

		return c
	}
}

// presentCredential selects the credential of one connection for person,
// hands it to the codecs that present it and records it on the session. It
// runs after the gate built the codecs and before the upstream is dialed.
// A certificate goes to no codec: the caller offers it when it dials.
//
// false means the connection is refused and recorded, and the caller
// returns: nothing was sent upstream. On true the caller releases the
// credential at session end. The channel is for the client pump: see
// present.
func (s *Server) presentCredential(ctx context.Context, g *gate.Gate, sess *session.Session, span *sessionSpan,
	log *slog.Logger, client net.Conn, person string, codecs []inspect.Codec) (Credential, <-chan struct{}, bool) {
	cred, err := s.selectFor(person)(ctx)
	if err == nil {
		err = s.presentable(cred, codecs)
		if err != nil {
			log.Warn("this listener cannot present the credential", "credential", cred.Name, "error", err)
			releaseCredential(ctx, cred, log)
		}
	}

	if err != nil {
		if !errors.Is(err, ErrLoginRefused) {
			log.Debug("the upstream credential was not selected", "error", err)
			s.failSession(ctx, g, sess, span, log, err)

			return Credential{}, nil, false
		}

		// The refusal is the whole session: start, one violation under
		// rule "credential", end.
		if serr := g.Start(ctx); serr != nil {
			log.Warn("session start not recorded", "error", serr)
		}

		s.denied.Add(1)

		d := g.RefuseLogin(ctx, "", err.Error())
		if d.Err != nil {
			log.Warn("login refusal not recorded", "error", d.Err)
		}

		log.Info("login refused", "message", err.Error())
		s.writeDenyFrame(g, client, inspect.FromClient, d, log)

		return Credential{}, nil, false
	}

	wake, err := s.present(ctx, cred, codecs)

	// The session names the credential whether or not the codec took it.
	if aerr := g.Adopt("", cred.Metadata()); aerr != nil {
		releaseCredential(ctx, cred, log)
		log.Error("credential facts not adopted", "error", aerr)

		return Credential{}, nil, false
	}

	if err != nil {
		releaseCredential(ctx, cred, log)
		log.Warn("the codec did not take the upstream credential", "credential", cred.Name, "error", err)
		s.failSession(ctx, g, sess, span, log, err)
		s.writeDenyFrame(g, client, inspect.FromClient,
			gate.Decision{Rule: "credential", Message: "this listener could not present its upstream credential"}, log)

		return Credential{}, nil, false
	}

	return cred, wake, true
}

// presentable refuses a credential of a kind this connection cannot
// present.
func (s *Server) presentable(cred Credential, codecs []inspect.Codec) error {
	refuse := func(why string) error {
		return fmt.Errorf("%w: credential %q is %s", ErrLoginRefused, cred.Name, why)
	}

	all := func(takes func(inspect.Codec) bool) bool {
		return len(codecs) > 0 && !slices.ContainsFunc(codecs, func(c inspect.Codec) bool { return !takes(c) })
	}

	switch {
	case cred.Cert != nil:
		if s.cfg.UpstreamTLS == nil {
			return refuse("a certificate, and this listener opens no upstream TLS to offer it in")
		}
	case cred.GSS != nil:
		if !all(presentsGSS) {
			return refuse("a Kerberos initiator, and this listener's module does not announce upstream_gss")
		}
	case !all(presentsPassword):
		return refuse("a user and a password, and this listener's module does not announce upstream_credential")
	}

	return nil
}

// present hands cred to every codec of the connection; presentable accepted
// its kind. For a Kerberos credential the channel gets a value each time a
// codec took a token of the server: the codec then has client bytes to
// release, and the client pump asks for them. It is nil otherwise.
func (s *Server) present(ctx context.Context, cred Credential, codecs []inspect.Codec) (<-chan struct{}, error) {
	switch {
	case cred.Cert != nil:
		return nil, nil
	case cred.GSS != nil:
		return s.presentGSS(ctx, cred, codecs)
	}

	for _, c := range codecs {
		if err := c.(CredentialPresenter).UpstreamCredential(cred.User, cred.Password); err != nil {
			return nil, err
		}
	}

	return nil, nil
}

func (s *Server) presentGSS(ctx context.Context, cred Credential, codecs []inspect.Codec) (<-chan struct{}, error) {
	host, _, err := net.SplitHostPort(s.cfg.Upstream)
	if err != nil {
		return nil, fmt.Errorf("the upstream has no host to name in a service principal: %w", err)
	}

	// One module built every codec of the lane, so they name one service.
	spn := codecs[0].(GSSPresenter).GSSService() + "/" + host

	ctx, cancel := context.WithTimeout(ctx, s.cfg.DialTimeout)
	defer cancel()

	gss, err := cred.GSS.Initiate(ctx, spn)
	if err != nil {
		return nil, fmt.Errorf("gss: %w", err)
	}

	token, _, err := gss.Step(nil)
	if err != nil {
		return nil, fmt.Errorf("gss: %w", err)
	}

	wake := make(chan struct{}, 1)

	step := func(in []byte) ([]byte, bool, error) {
		out, done, err := gss.Step(in)
		if err != nil {
			return nil, false, err
		}

		select {
		case wake <- struct{}{}:
		default:
		}

		return out, done, nil
	}

	for _, c := range codecs {
		if err := c.(GSSPresenter).UpstreamGSS(cred.User, token, step); err != nil {
			return nil, err
		}
	}

	return wake, nil
}

// releaseCredential returns cred to its source.
func releaseCredential(ctx context.Context, cred Credential, log *slog.Logger) {
	if cred.Release == nil {
		return
	}

	if err := cred.Release(ctx); err != nil {
		log.Warn("credential not released", "credential", cred.Name, "error", err)
	}
}
