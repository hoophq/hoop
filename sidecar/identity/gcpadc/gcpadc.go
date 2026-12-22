// Package gcpadc links Google Application Default Credentials into a
// sidecar binary. It registers the `gcp_adc` credential source with the
// daemon from init: the source mints an access token from a credentials
// file on the sidecar host and presents it on the upstream leg, as
// gcp_impersonation presents the token of a service account.
//
// The constructor does not read the file. Validate builds the source where
// the file does not exist, so the first Credential reads it.
package gcpadc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// SourceName is the pool `source` value this package registers.
const SourceName = daemon.SourceGCPADC

const (
	// defaultScope is what an entry with no scopes asks for, as
	// gcp_impersonation does.
	defaultScope = "https://www.googleapis.com/auth/cloud-platform"

	// refreshBefore is how long before its expiry a kept token is replaced,
	// wide enough that a login never presents one the upstream sees expired.
	refreshBefore = 5 * time.Minute

	// callTimeout bounds one mint. A login waits for it; a token endpoint
	// that does not answer must fail the login, not hold the client.
	callTimeout = 10 * time.Second

	// maxFileBytes bounds the credentials file. A service account key is
	// about 2 KiB; anything near this is the wrong file.
	maxFileBytes = 64 << 10
)

// fileTypes are the credentials files the source reads. The library reads
// each one as it is.
var fileTypes = []google.CredentialsType{
	google.ServiceAccount,
	google.AuthorizedUser,
	google.ExternalAccount,
	google.ExternalAccountAuthorizedUser,
	google.ImpersonatedServiceAccount,
}

// grantErrors are the error codes of RFC 6749, section 5.2. A refusal
// prints a code of this list and nothing else of the answer: an endpoint
// is not trusted to keep the grant out of its text.
var grantErrors = []string{
	"invalid_request", "invalid_client", "invalid_grant",
	"unauthorized_client", "unsupported_grant_type", "invalid_scope",
}

func init() {
	daemon.RegisterCredentialSource(SourceName, buildSource)
}

// source is the `gcp_adc` credential source.
type source struct {
	file      string
	transport *http.Transport
	now       func() time.Time

	mu sync.Mutex
	// kept is keyed by the scope set, sorted: the token is a function of
	// the file and the scopes, never of the entry name.
	kept map[string]minted
}

type minted struct {
	token string
	exp   time.Time
}

func buildSource(cfg *daemon.CredentialSourcesConfig) (daemon.CredentialSource, error) {
	if cfg == nil || cfg.GCPADC == nil || cfg.GCPADC.File == "" {
		return nil, errors.New("credentials.gcp_adc.file is not configured")
	}

	return &source{
		file: cfg.GCPADC.File,
		transport: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
		now:  time.Now,
		kept: map[string]minted{},
	}, nil
}

// UseRoots installs the process trust pool; BuildCredentialSources calls it
// before any login. The token endpoint is verified against it.
func (s *source) UseRoots(roots *x509.CertPool) {
	s.transport.TLSClientConfig.RootCAs = roots
}

// Credential returns the access token as the password. The lane presents
// it as a bearer token, or with the entry's user on a database login. No
// error holds a secret of the file or the answer of the token endpoint.
func (s *source) Credential(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	token, err := s.token(ctx, scopesOf(e))
	if err != nil {
		return daemon.Credential{}, fmt.Errorf("credential %q: %w", e.Name, err)
	}

	return daemon.Credential{User: e.User, Password: token}, nil
}

// scopesOf is the entry's scope list, sorted and with no duplicate, or the
// default.
func scopesOf(e daemon.CredentialEntry) []string {
	if len(e.Scopes) == 0 {
		return []string{defaultScope}
	}

	scopes := slices.Clone(e.Scopes)
	slices.Sort(scopes)

	return slices.Compact(scopes)
}

// token returns the kept token of a scope set, or reads the file and mints
// one. The lock is held across the mint, so logins that start together
// share one exchange.
func (s *source) token(ctx context.Context, scopes []string) (string, error) {
	key := strings.Join(scopes, "\x00")

	s.mu.Lock()
	defer s.mu.Unlock()

	if m, ok := s.kept[key]; ok && s.now().Before(m.exp.Add(-refreshBefore)) {
		return m.token, nil
	}

	data, err := readFile(s.file)
	if err != nil {
		return "", err
	}

	tok, err := s.mint(ctx, data, scopes)
	if err != nil {
		return "", err
	}

	// A token with no expiry is not kept: nothing says when the file must
	// be read again.
	if !tok.Expiry.IsZero() {
		s.kept[key] = minted{token: tok.AccessToken, exp: tok.Expiry}
	}

	return tok.AccessToken, nil
}

// mint exchanges the credentials of the file for an access token. The
// token source is built for this call alone: the library binds it to the
// context it was built with.
func (s *source) mint(ctx context.Context, data []byte, scopes []string) (*oauth2.Token, error) {
	kind, err := s.fileType(data)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	calls := &mintTransport{base: s.transport, ctx: ctx}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Transport: calls})

	// The library's errors can quote the file or the answer of the
	// endpoint, so none is returned.
	creds, err := google.CredentialsFromJSONWithType(ctx, data, kind, scopes...)
	if err != nil {
		return nil, fmt.Errorf("%s is not a complete %s credentials file", s.file, kind)
	}

	tok, err := creds.TokenSource.Token()

	var refused *oauth2.RetrieveError

	switch {
	case err == nil && tok.AccessToken != "":
		return tok, nil
	case calls.err != nil:
		return nil, fmt.Errorf("%s: its token endpoint did not answer: %w", s.file, calls.err)
	case errors.As(err, &refused):
		return nil, fmt.Errorf("%s: its token endpoint refused the grant: %s", s.file, refusal(refused))
	}

	return nil, fmt.Errorf("%s gave no access token; check its key and the answer of its token endpoint", s.file)
}

// fileType reads the type of a credentials file and refuses one the source
// does not read.
func (s *source) fileType(data []byte) (google.CredentialsType, error) {
	var f struct {
		Type google.CredentialsType `json:"type"`
	}

	if err := json.Unmarshal(data, &f); err != nil {
		return "", fmt.Errorf("%s is not a JSON document", s.file)
	}

	if !slices.Contains(fileTypes, f.Type) {
		names := make([]string, len(fileTypes))
		for i, t := range fileTypes {
			names[i] = string(t)
		}

		return "", fmt.Errorf("%s is not a Google credentials file: its type is not one of %s", s.file, strings.Join(names, ", "))
	}

	return f.Type, nil
}

// refusal renders a refused grant: the status, and the error code when it
// is one the protocol defines.
func refusal(re *oauth2.RetrieveError) string {
	status := "no status"
	if re.Response != nil {
		status = fmt.Sprintf("%d %s", re.Response.StatusCode, http.StatusText(re.Response.StatusCode))
	}

	code := re.ErrorCode
	if code == "" {
		var body struct {
			Error string `json:"error"`
		}

		if err := json.Unmarshal(re.Body, &body); err == nil {
			code = body.Error
		}
	}

	if !slices.Contains(grantErrors, code) {
		return status
	}

	return status + " (" + code + ")"
}

// mintTransport carries the requests of one mint. It puts each one under
// the context of the mint, since the library posts a service account's
// assertion with none. It keeps the failure of a request that got no
// answer: the library flattens that failure into its own text, which is
// not returned.
type mintTransport struct {
	base http.RoundTripper
	ctx  context.Context
	err  error
}

func (m *mintTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := m.base.RoundTrip(req.WithContext(m.ctx))
	if err != nil {
		m.err = err
	}

	return resp, err
}

// readFile reads the credentials file, bounded and mode-checked. Errors
// name the path and never the content.
func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if info.IsDir() {
		return nil, fmt.Errorf("%s is a directory", path)
	}

	if err := privateMode(path, info.Mode()); err != nil {
		return nil, err
	}

	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxFileBytes)
	}

	return data, nil
}

// privateMode refuses a file group can write or run, or other can reach;
// a Kubernetes fsGroup adds group read. The check and text are sidecar/auth's.
func privateMode(path string, mode os.FileMode) error {
	if perm := mode.Perm(); perm&0o037 != 0 {
		return fmt.Errorf("%s is writable or executable by group, or open to other (mode %04o); mount it 0400 or 0440", path, perm)
	}

	return nil
}
