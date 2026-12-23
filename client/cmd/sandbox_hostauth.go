package cmd

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"golang.org/x/oauth2"
)

// The host keeps the OpenShell gateway on loopback in OIDC mode, because
// OpenShell 0.1.11 enforces workspace membership for OIDC callers only; an
// mTLS caller reaches every workspace. Developers reach the gateway through
// the front door: it checks their client certificate against the enrolled
// developers and calls the gateway with a short-lived token for that name.
const (
	sandboxHostGatewayPort  = 17670
	sandboxHostIssuerPort   = 17674
	sandboxHostAdminSubject = "hoop-host-admin"
	sandboxHostAudience     = "openshell-cli"
	sandboxHostUserRole     = "openshell-user"
	sandboxHostAdminRole    = "openshell-admin"
	sandboxHostTokenTTL     = 15 * time.Minute
	sandboxDeveloperWSPref  = "dev-"
	sandboxHostDevelopers   = "developers.json"
	sandboxGatewayAPIPrefix = "/openshell.v1.OpenShell/"
)

func sandboxHostIssuerURL() string {
	return fmt.Sprintf("https://127.0.0.1:%d", sandboxHostIssuerPort)
}

func sandboxDeveloperWorkspace(user string) string { return sandboxDeveloperWSPref + user }

func sandboxHostOIDCKeyPath(paths localSandboxPaths) string {
	return filepath.Join(paths.PKIDir, "oidc", "signing.pem")
}

// ensureSandboxHostOIDCKey creates the RSA key that signs gateway tokens.
func ensureSandboxHostOIDCKey(paths localSandboxPaths) (bool, error) {
	path := sandboxHostOIDCKeyPath(paths)
	if _, err := loadSandboxHostOIDCKey(path); err == nil {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return false, fmt.Errorf("generate the token signing key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return false, err
	}
	return writeFileAtomicIfChanged(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
}

func loadSandboxHostOIDCKey(path string) (*rsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("%s holds no PEM key", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s is not an RSA key", path)
	}
	return rk, nil
}

func sandboxTokenKID(pub *rsa.PublicKey) string {
	sum := sha256.Sum256(x509.MarshalPKCS1PublicKey(pub))
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

// mintSandboxHostToken signs an RS256 token the gateway accepts as an OIDC
// identity. Keycloak's claim layout is the gateway default.
func mintSandboxHostToken(key *rsa.PrivateKey, subject, role string, ttl time.Duration) (string, time.Time, error) {
	now := time.Now()
	exp := now.Add(ttl)
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": sandboxTokenKID(&key.PublicKey)})
	if err != nil {
		return "", exp, err
	}
	claims, err := json.Marshal(map[string]any{
		"iss": sandboxHostIssuerURL(), "aud": sandboxHostAudience, "sub": subject,
		"preferred_username": subject, "iat": now.Add(-time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix(), "exp": exp.Unix(),
		"realm_access": map[string]any{"roles": []string{role}},
	})
	if err != nil {
		return "", exp, err
	}
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", exp, err
	}
	return signing + "." + enc.EncodeToString(sig), exp, nil
}

// sandboxHostAdminTokens mints the tokens host commands use on the loopback
// gateway. Only the account that owns the host PKI can read the key.
type sandboxHostAdminTokens struct{ ttl time.Duration }

func (s sandboxHostAdminTokens) Token() (*oauth2.Token, error) {
	paths, err := resolveSandboxStackPaths(hostSandboxStack(sandboxHostConfig{}))
	if err != nil {
		return nil, err
	}
	key, err := loadSandboxHostOIDCKey(sandboxHostOIDCKeyPath(paths))
	if err != nil {
		return nil, fmt.Errorf("read the host token key: %w. Run host commands as the account that ran `hoop sandbox host init`", err)
	}
	tok, exp, err := mintSandboxHostToken(key, sandboxHostAdminSubject, sandboxHostAdminRole, s.ttl)
	if err != nil {
		return nil, err
	}
	return &oauth2.Token{AccessToken: tok, TokenType: "Bearer", Expiry: exp}, nil
}

// newSandboxHostAdminAuth renews the admin token before it expires: a recovery
// after a reboot can outlive one token.
func newSandboxHostAdminAuth(ttl time.Duration) (types.AuthProvider, error) {
	src := sandboxHostAdminTokens{ttl}
	if _, err := src.Token(); err != nil {
		return nil, err // an unreadable key fails here, not in each call
	}
	return openshell.RefreshableToken(src)
}

// sandboxHostDeveloper is one enrolled developer. Serial pins the one
// certificate the front door accepts for the name.
type sandboxHostDeveloper struct {
	Serial     string    `json:"serial"`
	EnrolledAt time.Time `json:"enrolled_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func sandboxHostDevelopersPath(paths localSandboxPaths) string {
	return filepath.Join(paths.LocalDir, sandboxHostDevelopers)
}

func loadSandboxHostDevelopers(path string) (map[string]sandboxHostDeveloper, error) {
	out := map[string]sandboxHostDeveloper{}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", path, err)
	}
	return out, nil
}

func saveSandboxHostDevelopers(path string, devs map[string]sandboxHostDeveloper) error {
	raw, err := json.MarshalIndent(devs, "", "  ")
	if err != nil {
		return err
	}
	_, err = writeFileAtomicIfChanged(path, append(raw, '\n'), 0o600)
	return err
}

func sortedSandboxDevelopers(devs map[string]sandboxHostDeveloper) []string {
	names := make([]string, 0, len(devs))
	for n := range devs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// sandboxFrontDoor admits enrolled developers and forwards their calls to
// the loopback gateway as their own OIDC identity.
type sandboxFrontDoor struct {
	key     *rsa.PrivateKey
	devPath string
	// providers a developer may write, by name.
	providers map[string]types.ProviderProfile
	// logCredentialCall gets every credential call, and why one is refused.
	logCredentialCall func(user, method, provider string, refused error)
	attachments       *sandboxAttachments
	// limits of a sandbox made now.
	limits func() (sandboxLimits, error)

	mu      sync.Mutex
	devs    map[string]sandboxHostDeveloper
	devsMod time.Time
	tokens  map[string]sandboxCachedToken
}

type sandboxCachedToken struct {
	token string
	exp   time.Time
}

// developer returns the enrolled developer a verified certificate names,
// reading the registry again when it changed, so a removal applies to the
// next call.
func (f *sandboxFrontDoor) developer(cert *x509.Certificate) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := os.Stat(f.devPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		f.devs, f.devsMod = map[string]sandboxHostDeveloper{}, time.Time{}
	case err != nil:
		return "", err
	case !st.ModTime().Equal(f.devsMod) || f.devs == nil:
		devs, err := loadSandboxHostDevelopers(f.devPath)
		if err != nil {
			return "", err
		}
		f.devs, f.devsMod = devs, st.ModTime()
	}
	name := cert.Subject.CommonName
	dev, ok := f.devs[name]
	if !ok || dev.Serial != cert.SerialNumber.Text(16) {
		return "", fmt.Errorf("certificate %q (serial %s) is not enrolled", name, cert.SerialNumber.Text(16))
	}
	return name, nil
}

func (f *sandboxFrontDoor) token(subject string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tokens[subject]; ok && time.Until(t.exp) > 5*time.Minute {
		return t.token, nil
	}
	tok, exp, err := mintSandboxHostToken(f.key, subject, sandboxHostUserRole, sandboxHostTokenTTL)
	if err != nil {
		return "", err
	}
	f.tokens[subject] = sandboxCachedToken{tok, exp}
	return tok, nil
}

type sandboxFrontDoorUserKey struct{}

func (f *sandboxFrontDoor) handler(upstream *url.URL, transport http.RoundTripper) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			// SetURL also replaces the Host header: the gateway routes exposed
			// sandbox services by it, without a workspace check.
			r.SetURL(upstream)
			r.Out.Header.Del("Authorization")
			if tok, ok := r.In.Context().Value(sandboxFrontDoorUserKey{}).(string); ok {
				r.Out.Header.Set("Authorization", "Bearer "+tok)
			}
		},
		Transport:      transport,
		FlushInterval:  -1,
		ModifyResponse: moveSandboxGRPCStatusToTrailers,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "client certificate required", http.StatusUnauthorized)
			return
		}
		user, err := f.developer(r.TLS.PeerCertificates[0])
		if err != nil {
			writeSandboxGRPCDenied(w, "hoop sandbox host: "+err.Error()+". Ask the host admin to enroll you again")
			return
		}
		if !strings.HasPrefix(r.URL.Path, sandboxGatewayAPIPrefix) {
			http.NotFound(w, r)
			return
		}
		subject := user
		// The raw request line must match, so an encoded path stays a User call.
		if r.RequestURI == sandboxCreateProviderPath || r.RequestURI == sandboxUpdateProviderPath {
			provider, err := f.readSandboxCredentialRequest(w, r, user)
			f.logCredentialCall(user, strings.TrimPrefix(r.RequestURI, sandboxGatewayAPIPrefix), provider, err)
			if err != nil {
				writeSandboxGRPCDenied(w, "hoop sandbox host: "+err.Error())
				return
			}
			subject = sandboxCredentialSubject(user)
		}
		if r.URL.Path == sandboxCreateSandboxPath {
			if err := f.limitSandboxCreate(w, r); err != nil {
				writeSandboxGRPCDenied(w, "hoop sandbox host: "+err.Error())
				return
			}
		}
		if r.URL.Path == sandboxForwardTCPPath {
			body, done := f.attachments.track(sandboxDeveloperWorkspace(user), r.Body)
			defer done()
			r.Body = body
		}
		tok, err := f.token(subject)
		if err != nil {
			http.Error(w, "token error", http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sandboxFrontDoorUserKey{}, tok)))
	})
}

// moveSandboxGRPCStatusToTrailers turns a trailers-only gRPC response, which
// every error without a body is, into headers plus trailers. ReverseProxy
// flushes headers from another goroutine, and when that flush wins over the
// end of the handler, a status left in the headers no longer ends the stream:
// the client reports "server closed the stream without sending trailers" in
// place of the real error.
func moveSandboxGRPCStatusToTrailers(r *http.Response) error {
	if r.Header.Get("Grpc-Status") == "" {
		return nil
	}
	if r.Trailer == nil {
		r.Trailer = http.Header{}
	}
	for _, k := range []string{"Grpc-Status", "Grpc-Message", "Grpc-Status-Details-Bin"} {
		if v := r.Header.Values(k); len(v) > 0 {
			r.Trailer[k] = v
			r.Header.Del(k)
		}
	}
	return nil
}

// writeSandboxGRPCDenied answers a gRPC call with PERMISSION_DENIED, so the
// client prints the reason instead of a transport error.
func writeSandboxGRPCDenied(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/grpc")
	w.Header().Set("Grpc-Status", "7")
	w.Header().Set("Grpc-Message", url.PathEscape(msg))
	w.WriteHeader(http.StatusOK)
}

// runSandboxFrontDoor serves the developer endpoint on listenAddr and the
// OIDC discovery document and keys for the gateway on loopback. It returns
// when ctx ends or a listener fails.
func runSandboxFrontDoor(ctx context.Context, paths localSandboxPaths, listenAddr string) error {
	key, err := loadSandboxHostOIDCKey(sandboxHostOIDCKeyPath(paths))
	if err != nil {
		return fmt.Errorf("read the host token key: %w. Run `hoop sandbox host init` first", err)
	}
	serverPair, err := tls.LoadX509KeyPair(paths.ServerCert, paths.ServerKey)
	if err != nil {
		return fmt.Errorf("read the server certificate: %w", err)
	}
	caPEM, err := os.ReadFile(paths.CACert)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return fmt.Errorf("no certificate in %s", paths.CACert)
	}
	adminPair, err := tls.LoadX509KeyPair(paths.ClientCert, paths.ClientKey)
	if err != nil {
		return fmt.Errorf("read the host client certificate: %w", err)
	}

	providers, err := sandboxDeveloperProviders()
	if err != nil {
		return err
	}
	f := &sandboxFrontDoor{key: key, devPath: sandboxHostDevelopersPath(paths), providers: providers, logCredentialCall: logSandboxCredentialCall, attachments: newSandboxAttachments(), limits: loadSandboxLimits, tokens: map[string]sandboxCachedToken{}}
	upstream := &url.URL{Scheme: "https", Host: fmt.Sprintf("127.0.0.1:%d", sandboxHostGatewayPort)}
	transport := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{adminPair}, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
		DialContext:       (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}
	public := &http.Server{
		Addr:    listenAddr,
		Handler: f.handler(upstream, transport),
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{serverPair},
			ClientCAs:    pool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			MinVersion:   tls.VersionTLS12,
		},
		ReadHeaderTimeout: 15 * time.Second,
	}

	jwks, err := sandboxHostJWKS(&key.PublicKey)
	if err != nil {
		return err
	}
	discovery, err := json.Marshal(map[string]any{
		"issuer": sandboxHostIssuerURL(), "jwks_uri": sandboxHostIssuerURL() + "/jwks",
		"authorization_endpoint": sandboxHostIssuerURL() + "/authorize", "token_endpoint": sandboxHostIssuerURL() + "/token",
		"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	serveJSON := func(body []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		}
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", serveJSON(discovery))
	mux.HandleFunc("GET /jwks", serveJSON(jwks))
	issuer := &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", sandboxHostIssuerPort),
		Handler:           mux,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{serverPair}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 15 * time.Second,
	}

	errs := make(chan error, 2)
	go func() { errs <- issuer.ListenAndServeTLS("", "") }()
	go func() { errs <- public.ListenAndServeTLS("", "") }()
	go runSandboxIdleWatch(ctx, paths, f.attachments)
	select {
	case <-ctx.Done():
	case err = <-errs:
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = public.Shutdown(shutdownCtx)
	_ = issuer.Shutdown(shutdownCtx)
	return err
}

func sandboxHostJWKS(pub *rsa.PublicKey) ([]byte, error) {
	enc := base64.RawURLEncoding
	return json.Marshal(map[string]any{"keys": []any{map[string]string{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": sandboxTokenKID(pub),
		"n": enc.EncodeToString(pub.N.Bytes()), "e": enc.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}}})
}

// sandboxHostOIDCGatewayArgs are the gateway flags that trust the front
// door's tokens and drop mTLS identities.
func sandboxHostOIDCGatewayArgs(paths localSandboxPaths) []string {
	return []string{
		"--oidc-issuer", sandboxHostIssuerURL(),
		"--oidc-ca-bundle", paths.CACert,
		"--oidc-audience", sandboxHostAudience,
		"--oidc-admin-role", sandboxHostAdminRole,
		"--oidc-user-role", sandboxHostUserRole,
		"--enable-mtls-auth", "false",
		// Any sandbox that may reach the host could open these URLs.
		"--enable-loopback-service-http", "false",
	}
}
