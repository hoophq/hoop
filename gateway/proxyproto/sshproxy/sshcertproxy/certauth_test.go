package sshcertproxy

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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
			_, _, err := s.authenticateCert(connMeta{user: "alice"}, cert)
			if !errors.Is(err, errNoPrincipals) {
				t.Fatalf("got error %v, want errNoPrincipals", err)
			}
		})

		// The principals hint is for a certificate from a trusted CA. One
		// from another CA gets the CA error.
		t.Run(mode+"/no principals from an untrusted CA gets the CA error", func(t *testing.T) {
			cert := issueCert(t, newSigner(t), nil)
			_, _, err := s.authenticateCert(connMeta{user: "alice"}, cert)
			if !errors.Is(err, errUntrustedCA) {
				t.Fatalf("got error %v, want errUntrustedCA", err)
			}
		})

		// A forged signature that names a trusted CA reaches the principals
		// check unverified. It gets the hint, which does no harm, but the
		// error, which the accept loop logs, holds none of its fields.
		t.Run(mode+"/no principals with a forged signature gets no certificate field", func(t *testing.T) {
			cert := issueCert(t, ca, nil)
			cert.KeyId = "forged-" + uuid.NewString()
			cert.Serial = 424242
			_, _, err := s.authenticateCert(connMeta{user: "alice"}, cert)
			if !errors.Is(err, errNoPrincipals) {
				t.Fatalf("got error %v, want errNoPrincipals", err)
			}
			if strings.Contains(err.Error(), cert.KeyId) || strings.Contains(err.Error(), "424242") {
				t.Fatalf("the error holds an unverified certificate field: %v", err)
			}
		})

		t.Run(mode+"/forged signature with principals is refused", func(t *testing.T) {
			cert := issueCert(t, ca, []string{"alice"})
			cert.KeyId = "forged"
			_, _, err := s.authenticateCert(connMeta{user: "alice"}, cert)
			if err == nil || errors.Is(err, errNoPrincipals) || errors.Is(err, errUntrustedCA) {
				t.Fatalf("got error %v, want CertChecker.Authenticate's refusal", err)
			}
		})

		for name, signer := range map[string]ssh.Signer{"ed25519": ca, "rsa": rsaCA} {
			t.Run(mode+"/login name as principal is accepted, "+name+" CA", func(t *testing.T) {
				cert := issueCert(t, signer, []string{"alice"})
				got, perms, err := s.authenticateCert(connMeta{user: "alice"}, cert)
				if err != nil {
					t.Fatalf("certificate refused: %v", err)
				}
				if got != cert {
					t.Fatal("authenticateCert did not return the presented certificate")
				}
				if perms == nil {
					t.Fatal("authenticateCert returned no Permissions; source-address is not enforced without them")
				}
			})
		}
	}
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

func TestCheckSourceAddressList(t *testing.T) {
	for _, tc := range []struct {
		list    string
		wantErr bool
	}{
		{"10.0.0.0/24", false},
		{"10.0.0.1", false},
		{"2001:db8::/64", false},
		{"2001:db8::1", false},
		{"10.0.0.0/24,2001:db8::/64", false},
		{"10.0.0.1/24", true},
		{"2001:db8::1/64", true},
		{"10.0.0.0/24,10.0.0.1/24", true},
		{"10.0.0.0/24,garbage", true},
		{"", true},
	} {
		cert := &ssh.Certificate{Permissions: ssh.Permissions{
			CriticalOptions: map[string]string{"source-address": tc.list},
		}}
		err := checkSourceAddressList(cert)
		if (err != nil) != tc.wantErr {
			t.Errorf("source-address=%q: got error %v, want error %v", tc.list, err, tc.wantErr)
		}
	}
}
