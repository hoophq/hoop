package sds

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	tlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	"github.com/hoophq/hoop/sidecar/daemon"
	"google.golang.org/protobuf/types/known/anypb"
)

// maxBytes caps a file or a data source this package reads whole.
const maxBytes = 1 << 20

// material is an Envoy Secret read into what a lane presents.
type material struct {
	cert *tls.Certificate
	// value is generic_secret.secret; values is generic_secret.secrets.
	value  string
	values map[string]string
}

// find returns the secret called name among the resources of a response, nil
// when it holds none. A resource that is not a Secret is an error.
func find(resources []*anypb.Any, name string) (*tlsv3.Secret, error) {
	var found *tlsv3.Secret

	for i, res := range resources {
		sec := &tlsv3.Secret{}
		if err := res.UnmarshalTo(sec); err != nil {
			return nil, fmt.Errorf("resource %d is not a Secret: %w", i, err)
		}

		if sec.GetName() == name && found == nil {
			found = sec
		}
	}

	return found, nil
}

// resolve reads every data source of a secret. inline, when set, runs before
// an inline private value is accepted: file-based SDS uses it to refuse a
// file that holds one and is open wider than owner and group read.
func resolve(sec *tlsv3.Secret, inline func() error) (material, error) {
	switch {
	case sec.GetTlsCertificate() != nil:
		return resolveCertificate(sec, inline)
	case sec.GetGenericSecret() != nil:
		return resolveGeneric(sec, inline)
	}

	return material{}, fmt.Errorf("secret %q is not a tls_certificate or a generic_secret", sec.GetName())
}

func resolveCertificate(sec *tlsv3.Secret, inline func() error) (material, error) {
	tc := sec.GetTlsCertificate()
	if tc.GetPkcs12() != nil || tc.GetPassword() != nil || tc.GetPrivateKeyProvider() != nil {
		return material{}, fmt.Errorf("secret %q: pkcs12, an encrypted key and a private key provider are not read; "+
			"send certificate_chain and private_key", sec.GetName())
	}

	chain, err := readData(tc.GetCertificateChain(), false, inline)
	if err != nil {
		return material{}, fmt.Errorf("secret %q: certificate_chain: %w", sec.GetName(), err)
	}

	key, err := readData(tc.GetPrivateKey(), true, inline)
	if err != nil {
		return material{}, fmt.Errorf("secret %q: private_key: %w", sec.GetName(), err)
	}

	cert, err := tls.X509KeyPair(chain, key)
	if err != nil {
		return material{}, fmt.Errorf("secret %q: %w", sec.GetName(), err)
	}

	if cert.Leaf == nil && len(cert.Certificate) > 0 {
		if leaf, err := x509.ParseCertificate(cert.Certificate[0]); err == nil {
			cert.Leaf = leaf
		}
	}

	return material{cert: &cert}, nil
}

func resolveGeneric(sec *tlsv3.Secret, inline func() error) (material, error) {
	gs := sec.GetGenericSecret()
	if gs.GetSecret() == nil && len(gs.GetSecrets()) == 0 {
		return material{}, fmt.Errorf("secret %q: generic_secret holds no secret", sec.GetName())
	}

	var m material

	if ds := gs.GetSecret(); ds != nil {
		v, err := readData(ds, true, inline)
		if err != nil {
			return material{}, fmt.Errorf("secret %q: secret: %w", sec.GetName(), err)
		}

		m.value = strings.TrimSpace(string(v))
	}

	if len(gs.GetSecrets()) > 0 {
		m.values = make(map[string]string, len(gs.GetSecrets()))
	}

	for k, ds := range gs.GetSecrets() {
		v, err := readData(ds, true, inline)
		if err != nil {
			return material{}, fmt.Errorf("secret %q: secrets[%q]: %w", sec.GetName(), k, err)
		}

		m.values[k] = strings.TrimSpace(string(v))
	}

	return m, nil
}

// static reports a secret whose every data source is inline: nothing it
// holds changes outside a push, so it is read once.
func static(sec *tlsv3.Secret) bool {
	for _, ds := range dataSources(sec) {
		switch ds.GetSpecifier().(type) {
		case *corev3.DataSource_InlineBytes, *corev3.DataSource_InlineString:
		default:
			return false
		}
	}

	return true
}

// dataSources lists the data sources resolve reads.
func dataSources(sec *tlsv3.Secret) []*corev3.DataSource {
	if tc := sec.GetTlsCertificate(); tc != nil {
		return []*corev3.DataSource{tc.GetCertificateChain(), tc.GetPrivateKey()}
	}

	gs := sec.GetGenericSecret()

	var out []*corev3.DataSource
	if ds := gs.GetSecret(); ds != nil {
		out = append(out, ds)
	}

	for _, ds := range gs.GetSecrets() {
		out = append(out, ds)
	}

	return out
}

// readData reads one data source. private marks a key or a secret value: its
// file must pass privateMode, and an inline one runs inline.
func readData(ds *corev3.DataSource, private bool, inline func() error) ([]byte, error) {
	var data []byte

	switch spec := ds.GetSpecifier().(type) {
	case *corev3.DataSource_Filename:
		return readDataFile(spec.Filename, private)
	case *corev3.DataSource_InlineBytes:
		data = spec.InlineBytes
	case *corev3.DataSource_InlineString:
		data = []byte(spec.InlineString)
	case *corev3.DataSource_EnvironmentVariable:
		v, ok := os.LookupEnv(spec.EnvironmentVariable)
		if !ok {
			return nil, fmt.Errorf("environment variable %s is not set", spec.EnvironmentVariable)
		}

		return capped([]byte(v))
	default:
		return nil, errors.New("a data source is empty")
	}

	if private && inline != nil {
		if err := inline(); err != nil {
			return nil, err
		}
	}

	return capped(data)
}

func capped(data []byte) ([]byte, error) {
	if len(data) > maxBytes {
		return nil, fmt.Errorf("a data source is larger than %d bytes", maxBytes)
	}

	return data, nil
}

func readDataFile(path string, private bool) ([]byte, error) {
	data, mode, err := readFile(path)
	if err != nil {
		return nil, err
	}

	if private {
		if err := privateMode(path, mode); err != nil {
			return nil, err
		}
	}

	return data, nil
}

// readFile reads a regular file whole, up to maxBytes, and reports its mode.
func readFile(path string) ([]byte, os.FileMode, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}

	if info.IsDir() {
		return nil, 0, fmt.Errorf("%s is a directory", path)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, 0, err
	}

	if len(data) > maxBytes {
		return nil, 0, fmt.Errorf("%s is larger than %d bytes", path, maxBytes)
	}

	return data, info.Mode(), nil
}

// privateMode refuses a file group can write or run, or other can reach;
// a Kubernetes fsGroup adds group read. The check and text are sidecar/auth's.
func privateMode(path string, mode os.FileMode) error {
	if perm := mode.Perm(); perm&0o037 != 0 {
		return fmt.Errorf("%s is writable or executable by group, or open to other (mode %04o); mount it 0400 or 0440", path, perm)
	}

	return nil
}

// notExpired refuses a certificate past its NotAfter.
func notExpired(m material, name string, now time.Time) error {
	if m.cert == nil {
		return nil
	}

	leaf := m.cert.Leaf
	if leaf == nil {
		return fmt.Errorf("secret %q: its certificate has no leaf to read NotAfter from", name)
	}

	if now.After(leaf.NotAfter) {
		return fmt.Errorf("secret %q: its certificate expired at %s", name, leaf.NotAfter.UTC().Format(time.RFC3339))
	}

	return nil
}

// credential shapes a secret for a pool entry: a certificate for the
// handshake, a value written into a header as it is, or a user and password.
func credential(m material, e daemon.CredentialEntry) (daemon.Credential, error) {
	if m.cert != nil {
		return certificateCredential(m.cert, e)
	}

	if e.ValueKey != "" {
		v, err := m.key(e.Secret, e.ValueKey)
		if err != nil {
			return daemon.Credential{}, err
		}

		return daemon.Credential{Password: v}, nil
	}

	password, err := m.password(e)
	if err != nil {
		return daemon.Credential{}, err
	}

	user := e.User
	if e.UserKey != "" {
		user, err = m.key(e.Secret, e.UserKey)
		if err != nil {
			return daemon.Credential{}, err
		}
	}

	return daemon.Credential{User: user, Password: password}, nil
}

func certificateCredential(cert *tls.Certificate, e daemon.CredentialEntry) (daemon.Credential, error) {
	if e.WritesHeaderValue() {
		return daemon.Credential{}, fmt.Errorf("secret %q is a tls_certificate; header and value_key apply to a generic_secret", e.Secret)
	}

	if e.UserKey != "" || e.PasswordKey != "" {
		return daemon.Credential{}, fmt.Errorf("secret %q is a tls_certificate; user_key and password_key apply to a generic_secret", e.Secret)
	}

	user := e.User
	if user == "" && cert.Leaf != nil {
		user = cert.Leaf.Subject.CommonName
	}

	return daemon.Credential{User: user, Cert: cert}, nil
}

// password is the key password_key names, else generic_secret.secret.
func (m material) password(e daemon.CredentialEntry) (string, error) {
	if e.PasswordKey != "" {
		return m.key(e.Secret, e.PasswordKey)
	}

	if m.value == "" {
		return "", fmt.Errorf("secret %q has no generic_secret.secret; name a key of generic_secret.secrets with password_key or value_key", e.Secret)
	}

	return m.value, nil
}

// key is a value of generic_secret.secrets. An absent key and an empty value
// are the same error.
func (m material) key(secret, key string) (string, error) {
	v := m.values[key]
	if v == "" {
		return "", fmt.Errorf("secret %q has no %q key in generic_secret.secrets", secret, key)
	}

	return v, nil
}
