package gcpadc

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
)

// The secrets of the test files. No error may hold either, nor the key of
// the service account.
const (
	refreshToken = "refresh-s3cr3t"
	clientSecret = "client-s3cr3t"
)

// grant is one request the fake token endpoint received.
type grant struct {
	kind         string
	refreshToken string
	scope        string
}

// tokenEndpoint is a fake OAuth 2.0 token endpoint. It answers every grant
// with a new token, or refuses when refuse is set.
type tokenEndpoint struct {
	srv *httptest.Server

	mu     sync.Mutex
	grants []grant
	refuse bool
}

func startTokenEndpoint(t *testing.T) *tokenEndpoint {
	t.Helper()

	e := &tokenEndpoint{}
	e.srv = httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.srv.Close)

	return e
}

func (e *tokenEndpoint) serve(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")

	if e.refuse {
		// An endpoint that repeats the grant in its answer.
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             "invalid_grant",
			"error_description": "the grant was " + r.Form.Encode(),
		})

		return
	}

	g := grant{kind: r.Form.Get("grant_type"), refreshToken: r.Form.Get("refresh_token")}
	if assertion := r.Form.Get("assertion"); assertion != "" {
		g.scope = assertionScope(assertion)
	}

	e.grants = append(e.grants, g)

	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": fmt.Sprintf("ya29.token-%d", len(e.grants)),
		"token_type":   "Bearer",
		"expires_in":   3600,
	})
}

func (e *tokenEndpoint) seen() []grant {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]grant(nil), e.grants...)
}

// assertionScope reads the scope claim of a signed JWT assertion.
func assertionScope(assertion string) string {
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		return "not a JWT"
	}

	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "not base64"
	}

	var claims struct {
		Scope string `json:"scope"`
	}

	if err := json.Unmarshal(raw, &claims); err != nil {
		return "not JSON"
	}

	return claims.Scope
}

var (
	keyOnce sync.Once
	keyPEM  string
)

// serviceAccountKey is one RSA key for every test, PEM.
func serviceAccountKey(t *testing.T) string {
	t.Helper()

	keyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}

		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}

		keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	})

	return keyPEM
}

// The two files gcloud and the console write.
func authorizedUser(tokenURL string) map[string]string {
	return map[string]string{
		"type":          "authorized_user",
		"client_id":     "client-id.apps.googleusercontent.com",
		"client_secret": clientSecret,
		"refresh_token": refreshToken,
		"token_uri":     tokenURL,
	}
}

func serviceAccount(t *testing.T, tokenURL string) map[string]string {
	return map[string]string{
		"type":           "service_account",
		"client_email":   "app@project.iam.gserviceaccount.com",
		"private_key_id": "key-1",
		"private_key":    serviceAccountKey(t),
		"token_uri":      tokenURL,
	}
}

func writeFile(t *testing.T, path string, content any, mode os.FileMode) {
	t.Helper()

	raw, ok := content.(string)
	if !ok {
		encoded, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}

		raw = string(encoded)
	}

	// A rotation replaces the file; a 0400 file cannot be written in place.
	_ = os.Remove(path)

	if err := os.WriteFile(path, []byte(raw), mode); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func sourceFor(t *testing.T, file string) *source {
	t.Helper()

	src, err := buildSource(&daemon.CredentialSourcesConfig{GCPADC: &daemon.GCPADCSourceConfig{File: file}})
	if err != nil {
		t.Fatal(err)
	}

	return src.(*source)
}

// A file of each type mints an access token, which is the password of the
// entry's user. A service account asks for the entry's scopes, sorted, or
// for the cloud-platform scope; a user file sends its refresh token, and
// Google gives the scopes the user consented to.
func TestAFileOfEachTypeMintsAToken(t *testing.T) {
	endpoint := startTokenEndpoint(t)
	dir := t.TempDir()

	user := filepath.Join(dir, "user.json")
	writeFile(t, user, authorizedUser(endpoint.srv.URL), 0o400)

	account := filepath.Join(dir, "account.json")
	writeFile(t, account, serviceAccount(t, endpoint.srv.URL), 0o440)

	const bigquery, sql = "https://www.googleapis.com/auth/bigquery", "https://www.googleapis.com/auth/sqlservice.login"
	const jwtBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer"

	for _, tc := range []struct {
		name  string
		file  string
		entry daemon.CredentialEntry
		want  grant
	}{
		{"authorized_user", user, daemon.CredentialEntry{Name: "me", User: "jane@example.com", Scopes: []string{sql}},
			grant{kind: "refresh_token", refreshToken: refreshToken}},
		{"service_account", account, daemon.CredentialEntry{Name: "app", Scopes: []string{sql, bigquery, sql}},
			grant{kind: jwtBearer, scope: bigquery + " " + sql}},
		{"service_account with no scopes", account, daemon.CredentialEntry{Name: "app"},
			grant{kind: jwtBearer, scope: defaultScope}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(endpoint.seen())

			cred, err := sourceFor(t, tc.file).Credential(t.Context(), tc.entry)
			if err != nil {
				t.Fatal(err)
			}

			grants := endpoint.seen()
			if len(grants) != before+1 || grants[before] != tc.want {
				t.Fatalf("the endpoint received %+v, want one more grant: %+v", grants[before:], tc.want)
			}

			if want := fmt.Sprintf("ya29.token-%d", len(grants)); cred.Password != want || cred.User != tc.entry.User {
				t.Errorf("credential = %q / %q, want %q / %q", cred.User, cred.Password, tc.entry.User, want)
			}
		})
	}
}

// A token is kept per scope set until 5 minutes before it expires. The
// file is read again only when a token is needed, so a rotated file is
// what the next mint presents.
func TestATokenIsKeptUntilNearItsExpiry(t *testing.T) {
	endpoint := startTokenEndpoint(t)
	file := filepath.Join(t.TempDir(), "adc.json")
	writeFile(t, file, authorizedUser(endpoint.srv.URL), 0o400)

	src := sourceFor(t, file)
	clock := time.Now()
	src.now = func() time.Time { return clock }

	read := func(scopes ...string) string {
		t.Helper()

		cred, err := src.Credential(t.Context(), daemon.CredentialEntry{Name: "me", Scopes: scopes})
		if err != nil {
			t.Fatal(err)
		}

		return cred.Password
	}

	first := read("a", "b")

	// The file changes while the token is still good.
	rotated := authorizedUser(endpoint.srv.URL)
	rotated["refresh_token"] = "refresh-rotated"
	writeFile(t, file, rotated, 0o400)

	clock = clock.Add(54 * time.Minute)

	if again := read("b", "a"); again != first || len(endpoint.seen()) != 1 {
		t.Fatalf("a token with 6 minutes left was not reused: %q then %q, %d grants", first, again, len(endpoint.seen()))
	}

	if other := read("c"); other == first || len(endpoint.seen()) != 2 {
		t.Fatalf("another scope set got the token of the first: %q, %d grants", other, len(endpoint.seen()))
	}

	clock = clock.Add(2 * time.Minute)

	if next := read("a", "b"); next == first {
		t.Fatalf("a token with 4 minutes left was presented again: %q", next)
	}

	grants := endpoint.seen()
	if len(grants) != 3 || grants[2].refreshToken != "refresh-rotated" {
		t.Fatalf("grants = %+v, want a third one from the rotated file", grants)
	}
}

// Each failure names the file and what was wrong, and holds no secret of
// the file. The source is built before the file exists: the control plane
// builds it too.
func TestAFileThatGivesNoTokenFails(t *testing.T) {
	endpoint := startTokenEndpoint(t)
	dir := t.TempDir()

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()

	key := serviceAccountKey(t)
	keyBody := strings.Split(key, "\n")[1]

	for _, tc := range []struct {
		name    string
		content any
		mode    os.FileMode
		refuse  bool
		want    string
	}{
		{"a file other can read", authorizedUser(endpoint.srv.URL), 0o644, false, "open to other (mode 0644); mount it 0400 or 0440"},
		{"a file group can write", serviceAccount(t, endpoint.srv.URL), 0o460, false, "open to other (mode 0460); mount it 0400 or 0440"},
		{"a file that is not there", nil, 0, false, "no such file or directory"},
		{"a file that is not JSON", refreshToken + " " + key, 0o400, false, "is not a JSON document"},
		{"a file of another type", map[string]string{"type": "gdch_service_account", "private_key": key}, 0o400, false, "is not a Google credentials file"},
		{"a refused refresh token", authorizedUser(endpoint.srv.URL), 0o400, true, "refused the grant: 400 Bad Request (invalid_grant)"},
		{"a refused assertion", serviceAccount(t, endpoint.srv.URL), 0o400, true, "refused the grant: 400 Bad Request (invalid_grant)"},
		{"an endpoint that does not answer", authorizedUser(gone.URL), 0o400, false, "its token endpoint did not answer"},
		{"a key that is not one", map[string]string{"type": "service_account", "client_email": "app@p.iam.gserviceaccount.com",
			"private_key": refreshToken, "token_uri": endpoint.srv.URL}, 0o400, false, "gave no access token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(dir, url.PathEscape(tc.name)+".json")
			src := sourceFor(t, file)

			if tc.content != nil {
				writeFile(t, file, tc.content, tc.mode)
			}

			endpoint.mu.Lock()
			endpoint.refuse = tc.refuse
			endpoint.mu.Unlock()

			cred, err := src.Credential(t.Context(), daemon.CredentialEntry{Name: "gcp"})
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), file) {
				t.Fatalf("credential = %+v, %v; want a failure that names %s and says %q", cred, err, file, tc.want)
			}

			for _, secret := range []string{refreshToken, clientSecret, keyBody} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the failure holds a secret of the file: %v", err)
				}
			}
		})
	}
}
