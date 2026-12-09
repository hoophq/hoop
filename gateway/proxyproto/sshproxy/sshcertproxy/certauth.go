package sshcertproxy

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/models"
	"golang.org/x/crypto/ssh"
)

// UserMapping configures how a certificate attribute is resolved to a Hoop user.
// CertAttr is the certificate field inspected ("principal" or "key_id").
// UserAttr is the user table column matched against it ("email", "subject", or "user_id").
type UserMapping struct {
	CertAttr string
	UserAttr string
}

// certSession holds per-connection certificate state, established at handshake
// time and consulted on every channel-open and channel request.
//
// Extensions enforced at the gateway proxy layer:
//   - permit-pty               → pty-req channel request
//   - permit-port-forwarding   → direct-tcpip channel open
//
// Critical options enforced at the gateway proxy layer:
//   - force-command            → exec/shell/subsystem channel requests
//   - source-address           → enforced by ssh.CertChecker.Authenticate at handshake time
type certSession struct {
	cert         *ssh.Certificate
	matchedValue string // the cert attribute value (principal or key_id) that resolved the user
	userSubject  string // Hoop user subject resolved from the mapping at auth time
	orgID        string // org the user belongs to; used for connection existence checks
}

// allowPortForwarding reports whether TCP port forwarding (direct-tcpip) is
// permitted. The permit-port-forwarding extension must be present.
func (s *certSession) allowPortForwarding() bool {
	_, ok := s.cert.Extensions["permit-port-forwarding"]
	return ok
}

// allowPTY reports whether PTY and exec sessions are permitted.
// The permit-pty extension must be present.
func (s *certSession) allowPTY() bool {
	_, ok := s.cert.Extensions["permit-pty"]
	return ok
}

// lookupUserByCert finds the Hoop user that matches the certificate using the
// provided UserMapping. For CertAttr "principal", all ValidPrincipals are
// tried in order and the first match wins. For "key_id", the certificate's
// KeyId field is used directly. Returns the matched user, the cert attribute
// value that produced the match, and any error.
func lookupUserByCert(cert *ssh.Certificate, m UserMapping) (*models.User, string, error) {
	switch m.CertAttr {
	case "key_id":
		user, err := lookupUserByAttr(m.UserAttr, cert.KeyId)
		if err != nil {
			return nil, "", fmt.Errorf("user lookup by key_id=%q failed: %w", cert.KeyId, err)
		}
		if user == nil {
			return nil, "", fmt.Errorf("no user found matching key_id=%q, user-attr=%q", cert.KeyId, m.UserAttr)
		}
		return user, cert.KeyId, nil
	default: // "principal"
		for _, p := range cert.ValidPrincipals {
			user, err := lookupUserByAttr(m.UserAttr, p)
			if err != nil {
				return nil, "", fmt.Errorf("user lookup by principal=%q failed: %w", p, err)
			}
			if user == nil {
				continue
			}
			return user, p, nil
		}
		return nil, "", fmt.Errorf("no valid principal match, user-attr%q, valid-principals=%v",
			m.UserAttr, cert.ValidPrincipals)
	}
}

func lookupUserByAttr(userAttr, value string) (*models.User, error) {
	switch userAttr {
	case "email":
		return models.GetUserByEmail(value)
	case "subject":
		return models.GetUserBySubject(value)
	case "user_id":
		if _, err := uuid.Parse(value); err != nil {
			return nil, nil
		}
		return models.GetUserByID(value)
	default:
		return nil, fmt.Errorf("unknown user_attr %q", userAttr)
	}
}

// errNoPrincipals refuses a certificate that lists no principals, in every
// user mapping. golang.org/x/crypto/ssh v0.59.0 CertChecker refuses one too,
// but with an error that does not say how to fix the certificate.
var errNoPrincipals = errors.New("certificate has no principals; " +
	"sign it with the login name as a principal: ssh-keygen -s <ca-key> -n <login name>")

// errUntrustedCA refuses a certificate whose signing key is not a trusted CA.
var errUntrustedCA = errors.New("certificate signed by an unrecognized authority")

// authenticateCert checks the key a client presents and returns its
// certificate. It accepts only a certificate signed by a trusted CA that lists
// principals and passes CertChecker.Authenticate for the login name. The CA
// and its signature are checked first, so a certificate no trusted CA signed
// gets no hint and its fields are not logged.
func (s *Server) authenticateCert(sid string, c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Certificate, error) {
	cert, ok := key.(*ssh.Certificate)
	if !ok {
		return nil, fmt.Errorf("only certificate-based public key authentication is accepted")
	}
	if !s.certChecker.IsUserAuthority(cert.SignatureKey) || !signedBy(cert) {
		log.With("sid", sid).Infof("cert auth failed for user=%v: %v", c.User(), errUntrustedCA)
		return nil, fmt.Errorf("certificate verification failed: %w", errUntrustedCA)
	}
	if len(cert.ValidPrincipals) == 0 {
		log.With("sid", sid).Infof("cert auth failed for user=%v key-id=%q serial=%d: %v",
			c.User(), cert.KeyId, cert.Serial, errNoPrincipals)
		return nil, errNoPrincipals
	}
	if _, err := s.certChecker.Authenticate(c, cert); err != nil {
		log.With("sid", sid).Infof("cert auth failed for user=%v: %v", c.User(), err)
		return nil, fmt.Errorf("certificate verification failed: %w", err)
	}
	log.With("sid", sid).Infof("cert auth accepted: user=%v key-id=%q serial=%d principals=%v",
		c.User(), cert.KeyId, cert.Serial, cert.ValidPrincipals)
	return cert, nil
}

// signedBy reports whether cert.Signature is a valid signature by
// cert.SignatureKey over the certificate. CertChecker.Authenticate checks the
// same, but only after it refuses a certificate with no principals. The
// signed data is the wire form without its trailing signature field, as
// golang.org/x/crypto/ssh signs it.
func signedBy(cert *ssh.Certificate) bool {
	if cert.Signature == nil {
		return false
	}
	unsigned := *cert
	unsigned.Signature = nil
	data := unsigned.Marshal()
	return cert.SignatureKey.Verify(data[:len(data)-4], cert.Signature) == nil
}

// buildCertChecker constructs an ssh.CertChecker that trusts any of the
// provided CA public keys. Each entry must be in authorized_keys format
// (e.g. "ssh-ed25519 AAAA..."). Returns nil when trustedCAs is empty.
func buildCertChecker(trustedCAs []string) (*ssh.CertChecker, error) {
	if len(trustedCAs) == 0 {
		return nil, nil
	}
	caKeys := make([]ssh.PublicKey, 0, len(trustedCAs))
	for _, raw := range trustedCAs {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(raw))
		if err != nil {
			return nil, fmt.Errorf("failed parsing trusted CA %q: %w", raw, err)
		}
		caKeys = append(caKeys, key)
	}
	checker := &ssh.CertChecker{
		IsUserAuthority: func(auth ssh.PublicKey) bool {
			authBytes := auth.Marshal()
			for _, ca := range caKeys {
				if bytes.Equal(ca.Marshal(), authBytes) {
					return true
				}
			}
			return false
		},
	}
	return checker, nil
}
