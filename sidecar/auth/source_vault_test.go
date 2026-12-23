package auth

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
)

// fakeVault answers the three calls the source makes: the kubernetes login,
// a read, and a lease revoke. It records what it saw.
type fakeVault struct {
	srv     *httptest.Server
	logins  atomic.Int64
	revoked atomic.Value // last lease id
	ttl     int

	// throttled makes the appdb secret answer 429.
	throttled atomic.Bool
}

func startVault(t *testing.T) *fakeVault {
	t.Helper()
	f := &fakeVault{ttl: 3600}
	f.revoked.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/auth/kubernetes/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Role, JWT string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Role != "hoop-sidecar" || body.JWT != "sa-token" {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string][]string{"errors": {"permission denied"}})
			return
		}
		f.logins.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": "hvs.test", "lease_duration": f.ttl}})
	})
	authed := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Vault-Token") != "hvs.test" && r.Header.Get("X-Vault-Token") != "hvs.file" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string][]string{"errors": {"permission denied"}})
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /v1/secret/data/appdb", authed(func(w http.ResponseWriter, r *http.Request) {
		if f.throttled.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"data":     map[string]string{"user": "app_rw", "password": "pw-v2"},
			"metadata": map[string]any{"version": 3},
		}})
	}))
	mux.HandleFunc("GET /v1/secret/data/sealed", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string][]string{"errors": {"Vault is sealed"}})
	})
	mux.HandleFunc("GET /v1/kv1/appdb", authed(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"username": "app_ro", "pw": "pw-v1"}})
	}))
	mixed := map[string]any{
		"user":     "app",
		"password": "pw-mixed",
		"api_key":  "sk_live_x",
		"port":     8443,
		"tls":      true,
		"labels":   map[string]string{"env": "prod"},
	}
	kv2Mixed := authed(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"data":     mixed,
			"metadata": map[string]any{"version": 1},
		}})
	})
	mux.HandleFunc("GET /v1/secret/data/mixed", kv2Mixed)
	mux.HandleFunc("GET /v1/secret/data/app/creds/api", kv2Mixed)
	mux.HandleFunc("GET /v1/kv1/mixed", authed(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": mixed})
	}))
	mux.HandleFunc("GET /v1/database/creds/appdb-rw", authed(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"lease_id": "database/creds/appdb-rw/abc", "lease_duration": 300,
			"data": map[string]string{"username": "v-k8s-appdb-rw-xyz", "password": "dyn-pw"}})
	}))
	mux.HandleFunc("GET /v1/database/creds/no-user", authed(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"lease_id": "database/creds/no-user/def", "lease_duration": 300,
			"data": map[string]string{"password": "dyn-pw"}})
	}))
	mux.HandleFunc("PUT /v1/sys/leases/revoke", authed(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			LeaseID string `json:"lease_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.revoked.Store(body.LeaseID)
		w.WriteHeader(http.StatusNoContent)
	}))
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func vaultSourceFor(t *testing.T, f *fakeVault, auth daemon.VaultAuthConfig) *vaultSource {
	t.Helper()
	src, err := buildVaultSource(&daemon.CredentialSourcesConfig{Vault: &daemon.VaultSourceConfig{Addr: f.srv.URL, Auth: auth}})
	if err != nil {
		t.Fatal(err)
	}
	v := src.(*vaultSource)
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	v.UseRoots(pool)
	return v
}

func writeToken(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(content+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The kubernetes method logs in once with the service account token and
// reuses the Vault token until 80% of its lifetime, then logs in again.
func TestVaultSourceKubernetesLoginIsCachedThenRenewed(t *testing.T) {
	f := startVault(t)
	v := vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthKubernetes, Role: "hoop-sidecar", TokenFile: writeToken(t, "sa-token")})
	now := time.Now()
	v.now = func() time.Time { return now }
	entry := daemon.CredentialEntry{Name: "rw", Source: daemon.SourceVault, Path: "secret/data/appdb"}
	for i := 0; i < 3; i++ {
		c, err := v.Credential(context.Background(), entry)
		if err != nil {
			t.Fatal(err)
		}
		if c.User != "app_rw" || c.Password != "pw-v2" || c.Release != nil {
			t.Errorf("credential %+v", c)
		}
	}
	if n := f.logins.Load(); n != 1 {
		t.Errorf("logged in %d times, want 1", n)
	}
	now = now.Add(time.Duration(float64(3600*time.Second) * 0.81))
	if _, err := v.Credential(context.Background(), entry); err != nil {
		t.Fatal(err)
	}
	if n := f.logins.Load(); n != 2 {
		t.Errorf("logged in %d times after the token aged, want 2", n)
	}
}

// A KV v1 path, custom keys, and a literal user that overrides the key.
func TestVaultSourceReadsKVv1WithCustomKeys(t *testing.T) {
	f := startVault(t)
	v := vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthTokenFile, TokenFile: writeToken(t, "hvs.file")})
	c, err := v.Credential(context.Background(), daemon.CredentialEntry{Name: "ro", Source: daemon.SourceVault, Path: "kv1/appdb", UserKey: "username", PasswordKey: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "app_ro" || c.Password != "pw-v1" {
		t.Errorf("credential %+v", c)
	}
	c, err = v.Credential(context.Background(), daemon.CredentialEntry{Name: "ro", Source: daemon.SourceVault, Path: "kv1/appdb", User: "literal", PasswordKey: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "literal" {
		t.Errorf("user %q, want the literal", c.User)
	}
	_, err = v.Credential(context.Background(), daemon.CredentialEntry{Name: "ro", Source: daemon.SourceVault, Path: "kv1/appdb"})
	if err == nil || !strings.Contains(err.Error(), `no "password" key`) {
		t.Errorf("default password key missing, got %v", err)
	}

	// value_key reads one key as a header value, with no user.
	c, err = v.Credential(context.Background(), daemon.CredentialEntry{Name: "kv", Source: daemon.SourceVault, Path: "kv1/appdb", ValueKey: "pw"})
	if err != nil || c.User != "" || c.Password != "pw-v1" {
		t.Errorf("value_key: %+v, %v", c, err)
	}
	_, err = v.Credential(context.Background(), daemon.CredentialEntry{Name: "kv", Source: daemon.SourceVault, Path: "kv1/appdb", ValueKey: "absent"})
	if err == nil || !strings.Contains(err.Error(), `no "absent" key`) {
		t.Errorf("value_key missing, got %v", err)
	}
}

// A KV secret holds more than the keys an entry reads: only the selected
// key has to be a string, and a refusal names the key, never its value.
func TestVaultSourceReadsOnlyTheSelectedKey(t *testing.T) {
	f := startVault(t)
	v := vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthTokenFile, TokenFile: writeToken(t, "hvs.file")})

	for _, tc := range []struct {
		name     string
		entry    daemon.CredentialEntry
		user     string
		password string
		wantErr  string
	}{
		{name: "kv2 value_key", entry: daemon.CredentialEntry{Path: "secret/data/mixed", ValueKey: "api_key"}, password: "sk_live_x"},
		{name: "kv1 value_key", entry: daemon.CredentialEntry{Path: "kv1/mixed", ValueKey: "api_key"}, password: "sk_live_x"},
		{name: "kv2 user and password", entry: daemon.CredentialEntry{Path: "secret/data/mixed"}, user: "app", password: "pw-mixed"},
		{name: "kv1 user and password", entry: daemon.CredentialEntry{Path: "kv1/mixed"}, user: "app", password: "pw-mixed"},
		{name: "kv2 under a creds folder", entry: daemon.CredentialEntry{Path: "secret/data/app/creds/api", ValueKey: "api_key"}, password: "sk_live_x"},
		{name: "kv2 value_key holds a number", entry: daemon.CredentialEntry{Path: "secret/data/mixed", ValueKey: "port"}, wantErr: `key "port" is not a string`},
		{name: "kv1 value_key holds a number", entry: daemon.CredentialEntry{Path: "kv1/mixed", ValueKey: "port"}, wantErr: `key "port" is not a string`},
		{name: "password_key holds an object", entry: daemon.CredentialEntry{Path: "secret/data/mixed", PasswordKey: "labels"}, wantErr: `key "labels" is not a string`},
		{name: "user_key holds a boolean", entry: daemon.CredentialEntry{Path: "kv1/mixed", UserKey: "tls"}, wantErr: `key "tls" is not a string`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.entry.Name = "mixed"
			tc.entry.Source = daemon.SourceVault

			c, err := v.Credential(context.Background(), tc.entry)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %s", err, tc.wantErr)
				}

				for _, value := range []string{"8443", "prod", "true"} {
					if strings.Contains(err.Error(), value) {
						t.Errorf("the error holds the value %q: %v", value, err)
					}
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if c.User != tc.user || c.Password != tc.password || c.Release != nil {
				t.Errorf("credential %+v", c)
			}
		})
	}
}

// A database engine path yields a leased user, and Release revokes the lease.
func TestVaultSourceDynamicCredentialIsRevokedOnRelease(t *testing.T) {
	f := startVault(t)
	v := vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthTokenFile, TokenFile: writeToken(t, "hvs.file")})
	c, err := v.Credential(context.Background(), daemon.CredentialEntry{Name: "tmp", Source: daemon.SourceVault, Path: "database/creds/appdb-rw"})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "v-k8s-appdb-rw-xyz" || c.Password != "dyn-pw" || c.Release == nil {
		t.Fatalf("credential %+v", c)
	}
	if err := c.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.revoked.Load().(string); got != "database/creds/appdb-rw/abc" {
		t.Errorf("revoked %q", got)
	}
}

// An answer without a user is no credential, but Vault issued its lease:
// the source revokes it, because no login will.
func TestVaultSourceRevokesTheLeaseOfAMalformedAnswer(t *testing.T) {
	f := startVault(t)
	v := vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthTokenFile, TokenFile: writeToken(t, "hvs.file")})

	_, err := v.Credential(context.Background(), daemon.CredentialEntry{Name: "tmp", Source: daemon.SourceVault, Path: "database/creds/no-user"})
	if err == nil || !strings.Contains(err.Error(), "no username and password") {
		t.Fatalf("err = %v", err)
	}

	if got := f.revoked.Load().(string); got != "database/creds/no-user/def" {
		t.Errorf("revoked %q, want the lease of the refused answer", got)
	}
}

// Vault's refusals and config mistakes name the problem, never the token.
func TestVaultSourceErrors(t *testing.T) {
	f := startVault(t)
	v := vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthKubernetes, Role: "wrong", TokenFile: writeToken(t, "sa-token")})
	_, err := v.Credential(context.Background(), daemon.CredentialEntry{Name: "rw", Source: daemon.SourceVault, Path: "secret/data/appdb"})
	if err == nil || !strings.Contains(err.Error(), "permission denied") || strings.Contains(err.Error(), "sa-token") {
		t.Errorf("got %v", err)
	}
	v = vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthTokenFile, TokenFile: writeToken(t, "hvs.file")})
	_, err = v.Credential(context.Background(), daemon.CredentialEntry{Name: "rw", Source: daemon.SourceVault, Path: "secret/data/missing"})
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("missing path: %v", err)
	}
	// A bad entry is refused before any call, with the plane's wording.
	if _, err := v.Credential(context.Background(), daemon.CredentialEntry{Name: "x", Source: daemon.SourceVault, Path: "/v1/secret/data/appdb"}); err == nil || !strings.Contains(err.Error(), `credential "x"`) {
		t.Errorf("an absolute path: %v", err)
	}
	if _, err := buildVaultSource(&daemon.CredentialSourcesConfig{Vault: &daemon.VaultSourceConfig{Addr: "http://vault"}}); err == nil {
		t.Error("a plain-http block built")
	}
}

// A failure of Vault itself is an outage: a 5xx answer, or no answer. An
// answer that refuses the read is not.
func TestVaultSourceMarksAnOutage(t *testing.T) {
	f := startVault(t)
	v := vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthTokenFile, TokenFile: writeToken(t, "hvs.file")})

	_, err := v.Credential(context.Background(), daemon.CredentialEntry{Name: "rw", Source: daemon.SourceVault, Path: "secret/data/sealed"})
	if err == nil || !strings.Contains(err.Error(), "Vault is sealed") || !isOutage(err) {
		t.Errorf("a sealed vault: err = %v, outage = %t, want an outage", err, isOutage(err))
	}

	_, err = v.Credential(context.Background(), daemon.CredentialEntry{Name: "rw", Source: daemon.SourceVault, Path: "secret/data/missing"})
	if err == nil || isOutage(err) {
		t.Errorf("a missing path: err = %v, outage = %t, want an error that is no outage", err, isOutage(err))
	}

	f.srv.Close()

	_, err = v.Credential(context.Background(), daemon.CredentialEntry{Name: "rw", Source: daemon.SourceVault, Path: "secret/data/appdb"})
	if err == nil || !strings.Contains(err.Error(), "is unreachable") || !isOutage(err) {
		t.Errorf("a closed vault: err = %v, outage = %t, want an outage", err, isOutage(err))
	}
}

// A Vault that throttles did not judge the secret: the last one stays.
func TestVaultThrottlingKeepsTheLastSecret(t *testing.T) {
	f := startVault(t)
	v := vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthTokenFile, TokenFile: writeToken(t, "hvs.file")})
	src := newLastGood(daemon.SourceVault, v)
	entry := daemon.CredentialEntry{Name: "rw", Source: daemon.SourceVault, Path: "secret/data/appdb"}

	if _, err := src.Credential(context.Background(), entry); err != nil {
		t.Fatal(err)
	}

	f.throttled.Store(true)

	if _, err := v.Credential(context.Background(), entry); !isOutage(err) {
		t.Errorf("a throttled read: err = %v, want an outage", err)
	}

	c, err := src.Credential(context.Background(), entry)
	if err != nil || c.User != "app_rw" || c.Password != "pw-v2" {
		t.Errorf("credential %+v, %v, want the last one read", c, err)
	}
}

// With Vault down, a login presents the KV secret the last login read. A
// database role has no last secret: Vault creates its user per session.
func TestVaultOutageKeepsTheLastSecret(t *testing.T) {
	f := startVault(t)
	src := newLastGood(daemon.SourceVault,
		vaultSourceFor(t, f, daemon.VaultAuthConfig{Type: daemon.VaultAuthTokenFile, TokenFile: writeToken(t, "hvs.file")}))
	static := daemon.CredentialEntry{Name: "rw", Source: daemon.SourceVault, Path: "secret/data/appdb"}
	dynamic := daemon.CredentialEntry{Name: "tmp", Source: daemon.SourceVault, Path: "database/creds/appdb-rw"}

	c, err := src.Credential(context.Background(), static)
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "app_rw" || c.Password != "pw-v2" {
		t.Fatalf("credential %+v", c)
	}

	if _, err := src.Credential(context.Background(), dynamic); err != nil {
		t.Fatal(err)
	}

	f.srv.Close()

	c, err = src.Credential(context.Background(), static)
	if err != nil {
		t.Fatalf("the static secret with vault down: %v", err)
	}
	if c.User != "app_rw" || c.Password != "pw-v2" {
		t.Errorf("credential %+v, want the last one read", c)
	}

	if c, err := src.Credential(context.Background(), dynamic); err == nil {
		t.Errorf("the dynamic secret with vault down: got user %q, want an error", c.User)
	}
}

// startSecretManager runs a fake metadata server and a fake Secret Manager,
// and returns a source that reads from them.
func startSecretManager(t *testing.T) (*gcpSecretManagerSource, *httptest.Server) {
	t.Helper()

	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.own", "expires_in": 3600})
	}))
	t.Cleanup(meta.Close)
	sm := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ya29.own" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var payload string
		switch r.URL.Path {
		case "/v1/projects/acme/secrets/appdb-ro/versions/latest:access":
			payload = "ro-pw\n"
		case "/v1/projects/acme/secrets/appdb-rw/versions/7:access":
			payload = `{"user":"app_rw","password":"rw-pw"}`
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]string{"data": base64.StdEncoding.EncodeToString([]byte(payload))}})
	}))
	t.Cleanup(sm.Close)
	old := secretManagerEndpoint
	secretManagerEndpoint = sm.URL
	t.Cleanup(func() { secretManagerEndpoint = old })

	src, err := buildGCPSecretManagerSource(&daemon.CredentialSourcesConfig{GCPSecretManager: &daemon.GCPSecretManagerSourceConfig{MetadataHost: strings.TrimPrefix(meta.URL, "http://")}})
	if err != nil {
		t.Fatal(err)
	}
	g := src.(*gcpSecretManagerSource)
	pool := x509.NewCertPool()
	pool.AddCert(sm.Certificate())
	g.UseRoots(pool)

	return g, sm
}

// With Secret Manager down, a login presents the secret the last login read.
func TestSecretManagerOutageKeepsTheLastSecret(t *testing.T) {
	g, sm := startSecretManager(t)
	src := newLastGood(daemon.SourceGCPSecretManager, g)
	entry := daemon.CredentialEntry{Name: "ro", Source: daemon.SourceGCPSecretManager, Secret: "projects/acme/secrets/appdb-ro/versions/latest", User: "app_ro"}

	c, err := src.Credential(context.Background(), entry)
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "app_ro" || c.Password != "ro-pw" {
		t.Fatalf("credential %+v", c)
	}

	sm.Close()

	c, err = src.Credential(context.Background(), entry)
	if err != nil {
		t.Fatalf("the secret with Secret Manager down: %v", err)
	}
	if c.User != "app_ro" || c.Password != "ro-pw" {
		t.Errorf("credential %+v, want the last one read", c)
	}
}

// The Secret Manager source reads the payload as the password with a
// literal user, or as a user/password document without one.
func TestGCPSecretManagerSource(t *testing.T) {
	g, _ := startSecretManager(t)

	c, err := g.Credential(context.Background(), daemon.CredentialEntry{Name: "ro", Source: daemon.SourceGCPSecretManager, Secret: "projects/acme/secrets/appdb-ro/versions/latest", User: "app_ro"})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "app_ro" || c.Password != "ro-pw" {
		t.Errorf("credential %+v", c)
	}
	c, err = g.Credential(context.Background(), daemon.CredentialEntry{Name: "rw", Source: daemon.SourceGCPSecretManager, Secret: "projects/acme/secrets/appdb-rw/versions/7"})
	if err != nil {
		t.Fatal(err)
	}
	if c.User != "app_rw" || c.Password != "rw-pw" {
		t.Errorf("credential %+v", c)
	}
	_, err = g.Credential(context.Background(), daemon.CredentialEntry{Name: "ro", Source: daemon.SourceGCPSecretManager, Secret: "projects/acme/secrets/appdb-ro/versions/latest"})
	if err == nil || !strings.Contains(err.Error(), "set user on the entry") {
		t.Errorf("plain payload without a user: %v", err)
	}

	// value_key reads one key of a JSON payload as a header value.
	c, err = g.Credential(context.Background(), daemon.CredentialEntry{Name: "key", Source: daemon.SourceGCPSecretManager, Secret: "projects/acme/secrets/appdb-rw/versions/7", ValueKey: "password"})
	if err != nil || c.User != "" || c.Password != "rw-pw" {
		t.Errorf("value_key: %+v, %v", c, err)
	}
	_, err = g.Credential(context.Background(), daemon.CredentialEntry{Name: "key", Source: daemon.SourceGCPSecretManager, Secret: "projects/acme/secrets/appdb-ro/versions/latest", ValueKey: "password"})
	if err == nil || !strings.Contains(err.Error(), `is not a JSON document with a string "password" key`) {
		t.Errorf("value_key on a plain payload: %v", err)
	}

	for _, bad := range []string{"", "appdb-ro", "projects/acme/secrets/appdb-ro", "projects//secrets/x/versions/1"} {
		if _, err := g.Credential(context.Background(), daemon.CredentialEntry{Name: "x", Secret: bad}); err == nil || !strings.Contains(err.Error(), `credential "x"`) {
			t.Errorf("secret %q was accepted", bad)
		}
	}
}
