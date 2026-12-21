package sds

import (
	"context"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	tlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	"github.com/hoophq/hoop/sidecar/daemon"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/anypb"
)

func newSource(t *testing.T, block daemon.EnvoySDSSourceConfig) *source {
	t.Helper()

	built, err := buildSource(&daemon.CredentialSourcesConfig{EnvoySDS: &block})
	if err != nil {
		t.Fatal(err)
	}

	s := built.(*source)
	t.Cleanup(s.stop)

	return s
}

func inline(v string) *corev3.DataSource {
	return &corev3.DataSource{Specifier: &corev3.DataSource_InlineString{InlineString: v}}
}

func filename(path string) *corev3.DataSource {
	return &corev3.DataSource{Specifier: &corev3.DataSource_Filename{Filename: path}}
}

func generic(name string, value *corev3.DataSource, values map[string]*corev3.DataSource) *tlsv3.Secret {
	return &tlsv3.Secret{Name: name, Type: &tlsv3.Secret_GenericSecret{
		GenericSecret: &tlsv3.GenericSecret{Secret: value, Secrets: values},
	}}
}

func certificate(name string, chain, key *corev3.DataSource) *tlsv3.Secret {
	return &tlsv3.Secret{Name: name, Type: &tlsv3.Secret_TlsCertificate{
		TlsCertificate: &tlsv3.TlsCertificate{CertificateChain: chain, PrivateKey: key},
	}}
}

func entry(name, secret string) daemon.CredentialEntry {
	return daemon.CredentialEntry{Name: name, Source: daemon.SourceEnvoySDS, Secret: secret}
}

// eventually polls for a state a push reaches on another goroutine.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 2s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// writeFile writes a file with exactly this mode, whatever the umask.
func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestTheSourceIsInTheHeader(t *testing.T) {
	if caps := daemon.SidecarCapabilities(); !slices.Contains(caps, "credentials.envoy_sds") {
		t.Fatalf("the header lacks credentials.envoy_sds: %v", caps)
	}
}

// The plane builds the source to validate a config, with no SDS server in
// reach: building must not dial.
func TestBuildSourceDoesNotDial(t *testing.T) {
	newSource(t, daemon.EnvoySDSSourceConfig{Address: "unix:///nonexistent.sock"})

	if _, err := buildSource(nil); err == nil {
		t.Error("nil config: want error")
	}
	if _, err := buildSource(&daemon.CredentialSourcesConfig{}); err == nil {
		t.Error("no envoy_sds block: want error")
	}
}

// A generic_secret is the password of the entry's user, trimmed. The server
// sees the node, the secret name and an acknowledgement of what it pushed.
func TestAGenericSecretIsThePassword(t *testing.T) {
	f := startFake(t)
	f.set(generic("db-password", inline("s3cret\n"), nil))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})

	e := entry("db", "db-password")
	e.User = "app"

	cred, err := s.Credential(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if cred.User != "app" || cred.Password != "s3cret" || cred.Cert != nil {
		t.Fatalf("credential = %+v", cred)
	}

	first := f.received(func(*discoveryv3.DiscoveryRequest) bool { return true })
	if first.GetNode().GetId() != defaultNodeID || first.GetTypeUrl() != secretTypeURL || !slices.Equal(first.GetResourceNames(), []string{"db-password"}) {
		t.Errorf("subscription request = %v", first)
	}

	eventually(t, "the acknowledgement", func() bool {
		return f.received(func(r *discoveryv3.DiscoveryRequest) bool {
			return r.GetResponseNonce() == "n1" && r.GetVersionInfo() == "1" && r.GetErrorDetail() == nil
		}) != nil
	})
}

func TestTheBlockNamesTheNode(t *testing.T) {
	f := startFake(t)
	f.set(generic("s", inline("v"), nil))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr, NodeID: "edge-1"})
	if _, err := s.Credential(context.Background(), entry("a", "s")); err != nil {
		t.Fatal(err)
	}

	if first := f.received(func(*discoveryv3.DiscoveryRequest) bool { return true }); first.GetNode().GetId() != "edge-1" {
		t.Errorf("node = %q", first.GetNode().GetId())
	}
}

// header alone writes generic_secret.secret as it is; value_key names a key
// of generic_secret.secrets. Neither carries a user.
func TestAHeaderValueIsWrittenAsItIs(t *testing.T) {
	f := startFake(t)
	f.set(generic("api", inline("k-123"), map[string]*corev3.DataSource{"token": inline("Bearer t\n")}))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})
	ctx := context.Background()

	header := entry("key", "api")
	header.Header = "X-API-Key"

	cred, err := s.Credential(ctx, header)
	if err != nil || cred.Password != "k-123" || cred.User != "" {
		t.Fatalf("header alone: %+v, %v", cred, err)
	}

	key := entry("tok", "api")
	key.ValueKey = "token"

	cred, err = s.Credential(ctx, key)
	if err != nil || cred.Password != "Bearer t" || cred.User != "" {
		t.Fatalf("value_key: %+v, %v", cred, err)
	}

	key.ValueKey = "missing"
	if _, err := s.Credential(ctx, key); err == nil || !strings.Contains(err.Error(), `has no "missing" key in generic_secret.secrets`) {
		t.Fatalf("a missing key: %v", err)
	}

	// A secret with keys only has no value for an entry that names none.
	f.set(generic("keys-only", nil, map[string]*corev3.DataSource{"token": inline("t")}))
	if _, err := s.Credential(ctx, entry("pw", "keys-only")); err == nil || !strings.Contains(err.Error(), "has no generic_secret.secret") {
		t.Fatalf("keys only: %v", err)
	}
}

// user_key and password_key name keys of generic_secret.secrets, so one
// secret holds the login. Each key stands alone.
func TestUserAndPasswordComeFromKeys(t *testing.T) {
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "app_writer")

	f := startFake(t)
	f.set(generic("db", inline("single\n"), map[string]*corev3.DataSource{
		"username": inline("app\n"),
		"pw":       inline("s3cret\n"),
		"blank":    inline(" \n"),
	}))
	f.set(certificate("client-cert", inline(string(certPEM)), inline(string(keyPEM))))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})

	for _, tc := range []struct {
		name           string
		entry          daemon.CredentialEntry
		user, password string
		err            string
	}{
		{"both keys", daemon.CredentialEntry{Secret: "db", UserKey: "username", PasswordKey: "pw"}, "app", "s3cret", ""},
		{"password_key beside a literal user", daemon.CredentialEntry{Secret: "db", User: "literal", PasswordKey: "pw"}, "literal", "s3cret", ""},
		{"user_key beside generic_secret.secret", daemon.CredentialEntry{Secret: "db", UserKey: "username"}, "app", "single", ""},
		{"a missing user key", daemon.CredentialEntry{Secret: "db", UserKey: "nobody", PasswordKey: "pw"}, "", "", `secret "db" has no "nobody" key in generic_secret.secrets`},
		{"a missing password key", daemon.CredentialEntry{Secret: "db", UserKey: "username", PasswordKey: "nothing"}, "", "", `secret "db" has no "nothing" key in generic_secret.secrets`},
		{"an empty user", daemon.CredentialEntry{Secret: "db", UserKey: "blank", PasswordKey: "pw"}, "", "", `secret "db" has no "blank" key in generic_secret.secrets`},
		{"a certificate", daemon.CredentialEntry{Secret: "client-cert", UserKey: "username"}, "", "", "is a tls_certificate; user_key and password_key apply to a generic_secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.entry.Name = "db"
			tc.entry.Source = daemon.SourceEnvoySDS

			cred, err := s.Credential(context.Background(), tc.entry)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				if strings.Contains(err.Error(), "s3cret") {
					t.Fatalf("the error holds the secret: %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}
			if cred.User != tc.user || cred.Password != tc.password || cred.Cert != nil {
				t.Fatalf("credential = %+v", cred)
			}
		})
	}
}

// A tls_certificate is a client certificate; the user defaults to the leaf's
// common name. It cannot be written into a header.
func TestATLSCertificateIsAClientCertificate(t *testing.T) {
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "app_writer")

	f := startFake(t)
	f.set(certificate("client-cert", inline(string(certPEM)), inline(string(keyPEM))))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})
	ctx := context.Background()

	cred, err := s.Credential(ctx, entry("mtls", "client-cert"))
	if err != nil {
		t.Fatal(err)
	}
	if cred.Cert == nil || cred.Cert.PrivateKey == nil || cred.User != "app_writer" || cred.Password != "" {
		t.Fatalf("credential = %+v", cred)
	}

	named := entry("mtls", "client-cert")
	named.User = "other"
	if cred, err := s.Credential(ctx, named); err != nil || cred.User != "other" {
		t.Fatalf("user override: %+v, %v", cred, err)
	}

	header := entry("mtls", "client-cert")
	header.Header = "X-API-Key"
	if _, err := s.Credential(ctx, header); err == nil || !strings.Contains(err.Error(), "is a tls_certificate; header and value_key apply to a generic_secret") {
		t.Fatalf("a certificate into a header: %v", err)
	}
}

// A certificate past its NotAfter is refused, the one the source kept too.
func TestAnExpiredCertificateIsRefused(t *testing.T) {
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "app_writer")

	// The test leaves expire in one hour.
	later := func() time.Time { return time.Now().Add(2 * time.Hour) }
	ctx := context.Background()

	t.Run("from the server", func(t *testing.T) {
		f := startFake(t)
		f.set(certificate("client-cert", inline(string(certPEM)), inline(string(keyPEM))))

		s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})

		if cred, err := s.Credential(ctx, entry("mtls", "client-cert")); err != nil || cred.Cert == nil {
			t.Fatalf("before it expires: %+v, %v", cred, err)
		}

		f.srv.Stop()
		s.now = later

		if _, err := s.Credential(ctx, entry("mtls", "client-cert")); err == nil || !strings.Contains(err.Error(), "its certificate expired at") {
			t.Fatalf("after it expired: %v", err)
		}
	})

	t.Run("from a file", func(t *testing.T) {
		dir := t.TempDir()

		certFile := filepath.Join(dir, "cert.pem")
		writeFile(t, certFile, string(certPEM), 0o644)

		privateKey := filepath.Join(dir, "key.pem")
		writeFile(t, privateKey, string(keyPEM), 0o600)

		path := filepath.Join(dir, "cert.yaml")
		writeFile(t, path, certificateYAML(certFile, privateKey), 0o644)

		s := newSource(t, daemon.EnvoySDSSourceConfig{})

		e := entry("file", "client")
		e.Path = path

		if cred, err := s.Credential(ctx, e); err != nil || cred.Cert == nil {
			t.Fatalf("before it expires: %+v, %v", cred, err)
		}

		s.now = later

		if _, err := s.Credential(ctx, e); err == nil || !strings.Contains(err.Error(), "its certificate expired at") {
			t.Fatalf("after it expired: %v", err)
		}
	})
}

func TestAPushReplacesTheSecret(t *testing.T) {
	f := startFake(t)
	f.set(generic("s", inline("first"), nil))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})
	ctx := context.Background()

	if cred, err := s.Credential(ctx, entry("a", "s")); err != nil || cred.Password != "first" {
		t.Fatalf("first: %+v, %v", cred, err)
	}

	f.set(generic("s", inline("second"), nil))

	eventually(t, "the pushed secret", func() bool {
		cred, err := s.Credential(ctx, entry("a", "s"))
		return err == nil && cred.Password == "second"
	})
}

// A push the client cannot read is refused back to the server, and the
// previous secret stays.
func TestABadPushKeepsThePreviousSecret(t *testing.T) {
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "app")

	f := startFake(t)
	f.set(certificate("c", inline(string(certPEM)), inline(string(keyPEM))))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})
	ctx := context.Background()

	if _, err := s.Credential(ctx, entry("a", "c")); err != nil {
		t.Fatal(err)
	}

	f.set(certificate("c", inline("not a certificate"), inline(string(keyPEM))))

	var nack *discoveryv3.DiscoveryRequest
	eventually(t, "the refusal", func() bool {
		nack = f.received(func(r *discoveryv3.DiscoveryRequest) bool { return r.GetErrorDetail() != nil })
		return nack != nil
	})

	if nack.GetVersionInfo() != "1" || nack.GetResponseNonce() != "n2" {
		t.Errorf("refusal = version %q, nonce %q; want the accepted version and the refused nonce", nack.GetVersionInfo(), nack.GetResponseNonce())
	}
	if strings.Contains(nack.GetErrorDetail().GetMessage(), "PRIVATE KEY") {
		t.Errorf("the refusal holds the key: %s", nack.GetErrorDetail().GetMessage())
	}

	cred, err := s.Credential(ctx, entry("a", "c"))
	if err != nil || cred.Cert == nil || cred.User != "app" {
		t.Fatalf("after a bad push: %+v, %v", cred, err)
	}
}

func TestTheLastSecretOutlivesTheServer(t *testing.T) {
	f := startFake(t)
	f.set(generic("s", inline("kept"), nil))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})
	ctx := context.Background()

	if _, err := s.Credential(ctx, entry("a", "s")); err != nil {
		t.Fatal(err)
	}

	f.srv.Stop()

	if cred, err := s.Credential(ctx, entry("a", "s")); err != nil || cred.Password != "kept" {
		t.Fatalf("with the server down: %+v, %v", cred, err)
	}
}

// A secret that names a file is read at every login: the file rotates
// without a push.
func TestASecretNamingAFileIsReadPerLogin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	writeFile(t, path, "first\n", 0o600)

	f := startFake(t)
	f.set(generic("s", filename(path), nil))

	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})
	ctx := context.Background()

	if cred, err := s.Credential(ctx, entry("a", "s")); err != nil || cred.Password != "first" {
		t.Fatalf("first: %+v, %v", cred, err)
	}

	writeFile(t, path, "second\n", 0o600)

	if cred, err := s.Credential(ctx, entry("a", "s")); err != nil || cred.Password != "second" {
		t.Fatalf("after the file changed: %+v, %v", cred, err)
	}
}

// A secret the server never sends refuses the login within the caller's
// deadline, naming the secret.
func TestASecretNeverSentRefuses(t *testing.T) {
	f := startFake(t)
	s := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := s.Credential(ctx, entry("a", "ghost"))

	if err == nil || !strings.Contains(err.Error(), `sent no secret "ghost"`) || !strings.Contains(err.Error(), `credential "a"`) {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the refusal took %s", took)
	}
}

// A tcp server is reached over TLS and verified with the process trust pool.
func TestATCPServerIsVerified(t *testing.T) {
	ca := newTestCA(t)
	f := startTLSFake(t, ca)
	f.set(generic("s", inline("over tls"), nil))

	trusted := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})
	trusted.UseRoots(ca.pool())

	if cred, err := trusted.Credential(context.Background(), entry("a", "s")); err != nil || cred.Password != "over tls" {
		t.Fatalf("with the CA in the pool: %+v, %v", cred, err)
	}

	stranger := newSource(t, daemon.EnvoySDSSourceConfig{Address: f.addr})
	stranger.UseRoots(x509.NewCertPool())

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := stranger.Credential(ctx, entry("a", "s")); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("with an empty pool: %v", err)
	}
}

const secretType = `"@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.Secret`

// certificateYAML is an SDS file whose tls_certificate names two files.
func certificateYAML(certFile, keyFile string) string {
	return "resources:\n  - " + secretType + "\n    name: client\n    tls_certificate:\n" +
		"      certificate_chain: {filename: " + certFile + "}\n      private_key: {filename: " + keyFile + "}\n"
}

// File-based SDS: a DiscoveryResponse in YAML or JSON, read at every login.
func TestFileBasedSDS(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "from-file")

	certFile := filepath.Join(dir, "cert.pem")
	writeFile(t, certFile, string(certPEM), 0o644)

	privateKey := filepath.Join(dir, "key.pem")
	writeFile(t, privateKey, string(keyPEM), 0o600)

	openKey := filepath.Join(dir, "open-key.pem")
	writeFile(t, openKey, string(keyPEM), 0o644)

	t.Setenv("SDS_TEST_TOKEN", "from-env")

	inlineYAML := "resources:\n  - " + secretType + "\n    name: api\n    generic_secret:\n      secret: {inline_string: \"s3cret\"}\n"
	certYAML := func(key string) string { return certificateYAML(certFile, key) }

	res, err := anypb.New(generic("api", inline("from-json"), nil))
	if err != nil {
		t.Fatal(err)
	}
	inlineJSON, err := protojson.Marshal(&discoveryv3.DiscoveryResponse{Resources: []*anypb.Any{res}})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, file, content string
		mode                os.FileMode
		secret              string
		password, user      string
		err                 string
	}{
		{"yaml", "a.yaml", inlineYAML, 0o600, "api", "s3cret", "", ""},
		{"yml", "a.yml", inlineYAML, 0o400, "api", "s3cret", "", ""},
		{"json", "a.json", string(inlineJSON), 0o600, "api", "from-json", "", ""},
		{"an inline secret in an open file", "open.yaml", inlineYAML, 0o644, "api", "", "", "open.yaml is writable or executable by group, or open to other (mode 0644)"},
		{"an open file naming a private key", "cert.yaml", certYAML(privateKey), 0o644, "client", "", "from-file", ""},
		{"a key file readable by others", "open-key.yaml", certYAML(openKey), 0o644, "client", "", "", "open-key.pem is writable or executable by group, or open to other (mode 0644)"},
		{"an environment variable", "env.yaml", "resources:\n  - " + secretType + "\n    name: api\n    generic_secret:\n      secret: {environment_variable: SDS_TEST_TOKEN}\n", 0o644, "api", "from-env", "", ""},
		{"no secret of that name", "other.yaml", inlineYAML, 0o600, "ghost", "", "", `holds no secret named "ghost"`},
		{"a validation context", "ca.yaml", "resources:\n  - " + secretType + "\n    name: api\n    validation_context:\n      trusted_ca: {filename: " + certFile + "}\n", 0o600, "api", "", "", `secret "api" is not a tls_certificate or a generic_secret`},
		{"an unknown field", "typo.yaml", "resources:\n  - " + secretType + "\n    name: api\n    generic_secrets:\n      secret: {inline_string: \"s3cret\"}\n", 0o600, "api", "", "", "holds a field an Envoy DiscoveryResponse does not have"},
		{"a value of the wrong type", "number.yaml", "resources:\n  - " + secretType + "\n    name: api\n    generic_secret:\n      secret: {inline_string: 731264}\n", 0o600, "api", "", "", "is not an Envoy DiscoveryResponse"},
		{"an empty data source", "empty.yaml", "resources:\n  - " + secretType + "\n    name: api\n    generic_secret:\n      secret: {}\n", 0o600, "api", "", "", "a data source is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.file)
			writeFile(t, path, tc.content, tc.mode)

			s := newSource(t, daemon.EnvoySDSSourceConfig{})

			e := entry("file", tc.secret)
			e.Path = path

			cred, err := s.Credential(context.Background(), e)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "731264") {
					t.Fatalf("the error holds the secret: %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}
			if cred.Password != tc.password || cred.User != tc.user || (tc.user != "") != (cred.Cert != nil) {
				t.Fatalf("credential = %+v", cred)
			}
		})
	}

	// Group read passes: a Kubernetes fsGroup mounts a 0400 Secret file 0440.
	for mode, read := range map[os.FileMode]bool{
		0o400: true,
		0o440: true,
		0o640: true,
		0o444: false,
		0o460: false,
		0o644: false,
	} {
		t.Run(fmt.Sprintf("mode %04o", mode), func(t *testing.T) {
			inlineFile := filepath.Join(dir, fmt.Sprintf("inline-%04o.yaml", mode))
			writeFile(t, inlineFile, inlineYAML, mode)

			keyFile := filepath.Join(dir, fmt.Sprintf("key-%04o.pem", mode))
			writeFile(t, keyFile, string(keyPEM), mode)

			keyRef := filepath.Join(dir, fmt.Sprintf("key-%04o.yaml", mode))
			writeFile(t, keyRef, certYAML(keyFile), 0o644)

			s := newSource(t, daemon.EnvoySDSSourceConfig{})

			for _, f := range []struct{ path, secret, checked string }{
				{inlineFile, "api", inlineFile},
				{keyRef, "client", keyFile},
			} {
				e := entry("file", f.secret)
				e.Path = f.path

				_, err := s.Credential(context.Background(), e)
				if read && err != nil {
					t.Fatalf("%s: %v", f.path, err)
				}

				want := fmt.Sprintf("%s is writable or executable by group, or open to other (mode %04o); mount it 0400 or 0440", f.checked, mode)
				if !read && (err == nil || !strings.Contains(err.Error(), want)) {
					t.Fatalf("%s: err = %v, want %q", f.path, err, want)
				}
			}
		})
	}

	t.Run("a rewritten file is read at the next login", func(t *testing.T) {
		path := filepath.Join(dir, "rotate.yaml")
		writeFile(t, path, inlineYAML, 0o600)

		s := newSource(t, daemon.EnvoySDSSourceConfig{})

		e := entry("file", "api")
		e.Path = path

		if cred, err := s.Credential(context.Background(), e); err != nil || cred.Password != "s3cret" {
			t.Fatalf("first: %+v, %v", cred, err)
		}

		writeFile(t, path, strings.Replace(inlineYAML, "s3cret", "rotated", 1), 0o600)

		if cred, err := s.Credential(context.Background(), e); err != nil || cred.Password != "rotated" {
			t.Fatalf("after the rewrite: %+v, %v", cred, err)
		}
	})

	t.Run("a file that is not valid presents the last valid secret", func(t *testing.T) {
		path := filepath.Join(dir, "kept.yaml")
		writeFile(t, path, inlineYAML, 0o600)

		s := newSource(t, daemon.EnvoySDSSourceConfig{})

		e := entry("file", "api")
		e.Path = path

		login := func(step, want string) {
			t.Helper()

			if cred, err := s.Credential(context.Background(), e); err != nil || cred.Password != want {
				t.Fatalf("%s: %+v, %v; want %q", step, cred, err, want)
			}
		}

		login("a valid file", "s3cret")

		writeFile(t, path, "not: [yaml", 0o600)
		login("a broken file", "s3cret")

		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		login("a removed file", "s3cret")

		writeFile(t, path, strings.Replace(inlineYAML, "s3cret", "open", 1), 0o644)
		login("an inline secret in an open file", "s3cret")

		writeFile(t, path, strings.Replace(inlineYAML, "s3cret", "rotated", 1), 0o600)
		login("a valid file again", "rotated")
	})

	t.Run("a broken file with nothing read refuses", func(t *testing.T) {
		path := filepath.Join(dir, "broken.yaml")
		writeFile(t, path, "not: [yaml", 0o600)

		s := newSource(t, daemon.EnvoySDSSourceConfig{})

		e := entry("file", "api")
		e.Path = path

		if _, err := s.Credential(context.Background(), e); err == nil || !strings.Contains(err.Error(), "broken.yaml is not YAML") {
			t.Fatalf("err = %v", err)
		}
	})
}

// The source checks the entry again at login: an entry the plane would have
// refused never reaches a file or the server.
func TestAnEntryIsValidatedAtLogin(t *testing.T) {
	s := newSource(t, daemon.EnvoySDSSourceConfig{})

	for name, tc := range map[string]struct {
		entry daemon.CredentialEntry
		err   string
	}{
		"no secret":                {daemon.CredentialEntry{Name: "a", Source: daemon.SourceEnvoySDS}, "secret is required"},
		"no path, no address":      {entry("a", "s"), "path is required, or credentials.envoy_sds.address"},
		"a path of another kind":   {daemon.CredentialEntry{Name: "a", Source: daemon.SourceEnvoySDS, Secret: "s", Path: "/etc/sds/s.pb"}, "is not a .yaml, .yml or .json file"},
		"a user beside a user_key": {daemon.CredentialEntry{Name: "a", Source: daemon.SourceEnvoySDS, Secret: "s", Path: "/etc/sds/s.yaml", User: "u", UserKey: "user"}, "user and user_key both name the user; keep one"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := s.Credential(context.Background(), tc.entry); err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("err = %v, want %q", err, tc.err)
			}
		})
	}
}
