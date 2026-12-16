package sshcertproxy

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/log"
	"golang.org/x/crypto/ssh"
)

func TestAuthenticateCertPrincipals(t *testing.T) {
	ca := newSigner(t)
	rsaCA := newRSASigner(t)
	checker, err := buildCertChecker([]string{
		string(ssh.MarshalAuthorizedKey(ca.PublicKey())),
		string(ssh.MarshalAuthorizedKey(rsaCA.PublicKey())),
	})
	if err != nil {
		t.Fatalf("build cert checker: %v", err)
	}

	for _, mode := range []string{"principal", "key_id"} {
		s := &Server{certChecker: checker, userMapping: UserMapping{CertAttr: mode, UserAttr: "email"}}

		t.Run(mode+"/no principals is refused", func(t *testing.T) {
			cert := issueCert(t, ca, nil)
			_, err := s.authenticateCert("sid", connMeta{user: "alice"}, cert)
			if !errors.Is(err, errNoPrincipals) {
				t.Fatalf("got error %v, want errNoPrincipals", err)
			}
		})

		// The principals hint is for a certificate from a trusted CA. One
		// from another CA gets the CA error.
		t.Run(mode+"/no principals from an untrusted CA gets the CA error", func(t *testing.T) {
			cert := issueCert(t, newSigner(t), nil)
			_, err := s.authenticateCert("sid", connMeta{user: "alice"}, cert)
			if !errors.Is(err, errUntrustedCA) {
				t.Fatalf("got error %v, want errUntrustedCA", err)
			}
		})

		// A forged signature that names a trusted CA reaches the principals
		// check unverified. It gets the hint, which does no harm, but none of
		// its fields may be logged.
		t.Run(mode+"/no principals with a forged signature logs no certificate field", func(t *testing.T) {
			cert := issueCert(t, ca, nil)
			cert.KeyId = "forged-" + uuid.NewString()
			cert.Serial = 424242
			sid := uuid.NewString()
			_, err := s.authenticateCert(sid, connMeta{user: "alice"}, cert)
			if !errors.Is(err, errNoPrincipals) {
				t.Fatalf("got error %v, want errNoPrincipals", err)
			}
			lines := captured(sid)
			if len(lines) == 0 {
				t.Fatal("the refusal was not logged")
			}
			for _, line := range lines {
				if strings.Contains(line, cert.KeyId) || strings.Contains(line, "424242") {
					t.Fatalf("an unverified certificate field was logged: %s", line)
				}
			}
		})

		t.Run(mode+"/forged signature with principals is refused", func(t *testing.T) {
			cert := issueCert(t, ca, []string{"alice"})
			cert.KeyId = "forged"
			_, err := s.authenticateCert("sid", connMeta{user: "alice"}, cert)
			if err == nil || errors.Is(err, errNoPrincipals) || errors.Is(err, errUntrustedCA) {
				t.Fatalf("got error %v, want CertChecker.Authenticate's refusal", err)
			}
		})

		for name, signer := range map[string]ssh.Signer{"ed25519": ca, "rsa": rsaCA} {
			t.Run(mode+"/login name as principal is accepted, "+name+" CA", func(t *testing.T) {
				cert := issueCert(t, signer, []string{"alice"})
				got, err := s.authenticateCert("sid", connMeta{user: "alice"}, cert)
				if err != nil {
					t.Fatalf("certificate refused: %v", err)
				}
				if got != cert {
					t.Fatal("authenticateCert did not return the presented certificate")
				}
			})
		}
	}
}

// captured returns the log lines written for sid, message and fields.
func captured(sid string) []string {
	logMu.Lock()
	defer logMu.Unlock()
	return append([]string(nil), logLines[sid]...)
}

var (
	logMu    sync.Mutex
	logLines = map[string][]string{}
)

func init() {
	log.TailObserve(func(e log.TailEntry) {
		sid, _ := e.Fields["sid"].(string)
		if sid == "" {
			return
		}
		logMu.Lock()
		logLines[sid] = append(logLines[sid], fmt.Sprintf("%s %v", e.Message, e.Fields))
		logMu.Unlock()
	})
}

func newRSASigner(t *testing.T) ssh.Signer {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("rsa signer: %v", err)
	}
	return signer
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	return signer
}

// issueCert signs a user certificate with ca. golang.org/x/crypto/ssh
// v0.59.0 SignCert refuses a certificate with no principals, but a client can
// still present one, so that case is signed here as SignCert does, without
// the check: over the wire form without its trailing signature field.
func issueCert(t *testing.T, ca ssh.Signer, principals []string) *ssh.Certificate {
	t.Helper()
	cert := &ssh.Certificate{
		Key:             newSigner(t).PublicKey(),
		Serial:          1,
		CertType:        ssh.UserCert,
		KeyId:           "alice@example.com",
		ValidPrincipals: principals,
		ValidAfter:      uint64(time.Now().Add(-time.Minute).Unix()),
		ValidBefore:     uint64(time.Now().Add(time.Hour).Unix()),
		Permissions:     ssh.Permissions{Extensions: map[string]string{"permit-pty": ""}},
	}
	if len(principals) > 0 {
		if err := cert.SignCert(rand.Reader, ca); err != nil {
			t.Fatalf("sign cert: %v", err)
		}
		return cert
	}
	cert.Nonce = make([]byte, 32)
	if _, err := rand.Read(cert.Nonce); err != nil {
		t.Fatalf("nonce: %v", err)
	}
	cert.SignatureKey = ca.PublicKey()
	unsigned := *cert
	unsigned.Signature = nil
	data := unsigned.Marshal()
	sig, err := ca.Sign(rand.Reader, data[:len(data)-4])
	if err != nil {
		t.Fatalf("sign cert: %v", err)
	}
	cert.Signature = sig
	return cert
}

// connMeta is the ssh.ConnMetadata authenticateCert reads: the login name
// and, for CertChecker's source-address check, the remote address.
type connMeta struct{ user string }

func (m connMeta) User() string        { return m.user }
func (connMeta) SessionID() []byte     { return nil }
func (connMeta) ClientVersion() []byte { return nil }
func (connMeta) ServerVersion() []byte { return nil }
func (connMeta) RemoteAddr() net.Addr  { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (connMeta) LocalAddr() net.Addr   { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
