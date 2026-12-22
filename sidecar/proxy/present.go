package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"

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

// codecPresents reports a lane whose codec presents the credential
// SelectCredential gives: its protocol has no login driver and no codec of
// the relay's own that swaps. probe is a codec the lane's factory built.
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

	p, ok := probe.(CredentialPresenter)

	return ok && p.PresentsUpstreamCredential()
}

// capturePresenters wraps a lane's codec factory. It keeps, in into, every
// codec the gate builds for one connection that takes the upstream
// credential.
func capturePresenters(factory func() inspect.Codec, into *[]CredentialPresenter) func() inspect.Codec {
	return func() inspect.Codec {
		c := factory()
		if p, ok := c.(CredentialPresenter); ok && p.PresentsUpstreamCredential() {
			*into = append(*into, p)
		}

		return c
	}
}

// presentCredential selects the credential of one connection for person,
// hands it to the codecs that present it and records it on the session. It
// runs after the gate built the codecs and before the upstream is dialed.
//
// false means the connection is refused and recorded, and the caller
// returns: nothing was sent upstream. On true the caller releases the
// credential at session end.
func (s *Server) presentCredential(ctx context.Context, g *gate.Gate, sess *session.Session, span *sessionSpan,
	log *slog.Logger, client net.Conn, person string, codecs []CredentialPresenter) (Credential, bool) {
	if len(codecs) == 0 {
		s.failSession(ctx, g, sess, span, log,
			errors.New("this listener presents its upstream credential, and the codec of this connection takes none"))

		return Credential{}, false
	}

	cred, err := s.selectFor(person)(ctx)
	if err == nil {
		err = presentable(cred)
		if err != nil {
			// The cause stays in the log: the client and the trail get
			// the refusal.
			log.Warn("the credential is not one a codec plug-in presents: it presents a user and a password only",
				"credential", cred.Name, "error", err)
			releaseCredential(ctx, cred, log)
		}
	}

	if err != nil {
		if !errors.Is(err, ErrLoginRefused) {
			log.Debug("the upstream credential was not selected", "error", err)
			s.failSession(ctx, g, sess, span, log, err)

			return Credential{}, false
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

		return Credential{}, false
	}

	for _, codec := range codecs {
		err = codec.UpstreamCredential(cred.User, cred.Password)
		if err != nil {
			break
		}
	}

	// The session names the credential whether or not the codec took it.
	if aerr := g.Adopt("", cred.Metadata()); aerr != nil {
		releaseCredential(ctx, cred, log)
		log.Error("credential facts not adopted", "error", aerr)

		return Credential{}, false
	}

	if err != nil {
		releaseCredential(ctx, cred, log)
		log.Warn("the codec did not take the upstream credential", "credential", cred.Name, "error", err)
		s.failSession(ctx, g, sess, span, log, err)
		s.writeDenyFrame(g, client, inspect.FromClient,
			gate.Decision{Rule: "credential", Message: "this listener could not present its upstream credential"}, log)

		return Credential{}, false
	}

	return cred, true
}

// presentable refuses a credential a codec cannot present: it takes a user
// and a password, and a certificate or a Kerberos initiator is neither.
func presentable(cred Credential) error {
	kind := ""

	switch {
	case cred.Cert != nil:
		kind = "a certificate"
	case cred.GSS != nil:
		kind = "a Kerberos initiator"
	default:
		return nil
	}

	return fmt.Errorf("%w: credential %q is %s, and this listener presents a user and a password only",
		ErrLoginRefused, cred.Name, kind)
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
