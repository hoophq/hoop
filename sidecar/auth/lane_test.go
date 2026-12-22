package auth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// With the engine linked the built-in sources are in the header, and
// Validate accepts a pooled lane on tcp.
func TestTheEngineLinksTheBuiltIns(t *testing.T) {
	caps := daemon.SidecarCapabilities()
	for _, want := range []string{"credentials.secret_files", "credentials.gcp_impersonation", "credentials.x509",
		"credentials.vault", "credentials.gcp_secret_manager", "credentials.opa_decision"} {
		if !slices.Contains(caps, want) {
			t.Errorf("the header lacks %q: %v", want, caps)
		}
	}

	cfg, err := daemon.LoadConfigBytes([]byte(`{"credentials":{"secret_files":{"dir":"/run/creds"}},"listeners":[{"protocol":"postgres","listen":"127.0.0.1:15432","upstream":"h:1",
	  "credentials":{"pool":[{"name":"ro","source":"secret_files","user":"app","password_file":"ro/password"}],"select":{"rules":[{"credential":"ro"}]}},"passthrough_users":["postgres"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	lanes, err := daemon.Validate(cfg, nil)
	if err != nil || len(lanes) != 1 {
		t.Fatalf("Validate = %v, %v; want the pooled lane accepted", lanes, err)
	}
}

// Rules are first match wins over the lane context; no match is a refusal,
// and an OPA lane reads the credential the policy named.
func TestCredentialSelection(t *testing.T) {
	pool := []daemon.CredentialEntry{{Name: "rw"}, {Name: "ro"}}
	rules := []daemon.CredentialRule{
		{When: map[string]string{"context.env": "prod", "context.access": "rw"}, Credential: "rw"},
		{When: map[string]string{"context.env": "prod"}, Credential: "ro"},
		{When: map[string]string{"context.env": "ghost"}, Credential: "missing"},
		{When: map[string]string{"user": "alice"}, Credential: "rw"},
	}
	ctx := context.Background()
	for name, tc := range map[string]struct {
		laneCtx map[string]string
		want    string
		err     string
	}{
		"every condition holds": {map[string]string{"env": "prod", "access": "rw"}, "rw", ""},
		"first match wins":      {map[string]string{"env": "prod", "access": "ro"}, "ro", ""},
		"no match":              {map[string]string{"env": "dev"}, "", "no credential rule matches this listener"},
		"no context":            {nil, "", "no credential rule matches this listener"},
		"rule names a ghost":    {map[string]string{"env": "ghost"}, "", `credential "missing" is not in the pool`},
	} {
		t.Run(name, func(t *testing.T) {
			a := &laneAuth{lane: "appdb", pool: pool, rules: rules, context: tc.laneCtx}
			e, _, err := a.selectEntry(ctx)
			if tc.err != "" {
				if !errors.Is(err, codectypes.ErrLoginRefused) || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want refusal %q", err, tc.err)
				}
				return
			}
			if err != nil || e.Name != tc.want {
				t.Fatalf("picked %q, %v; want %q", e.Name, err, tc.want)
			}
		})
	}

	// A rule with no condition serves a lane with no context.
	b := &laneAuth{pool: []daemon.CredentialEntry{{Name: "pod"}}, rules: []daemon.CredentialRule{{Credential: "pod"}}}
	if e, _, err := b.selectEntry(ctx); err != nil || e.Name != "pod" {
		t.Fatalf("an unconditional rule: %q %v", e.Name, err)
	}

	// OPA: the login document carries the lane context, and the answer
	// names the credential.
	var seen map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Input map[string]any `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		seen = in.Input
		ctxMap, _ := in.Input["context"].(map[string]any)
		switch ctxMap["access"] {
		case "rw":
			_, _ = w.Write([]byte(`{"result":{"allow":true,"credential":"rw"}}`))
		case "unnamed":
			_, _ = w.Write([]byte(`{"result":{"allow":true}}`))
		case "ghost":
			_, _ = w.Write([]byte(`{"result":{"allow":true,"credential":"ghost"}}`))
		default:
			_, _ = w.Write([]byte(`{"result":{"allow":false,"message":"not today"}}`))
		}
	}))
	defer srv.Close()
	opaLane := func(access string) *laneAuth {
		return &laneAuth{lane: "appdb", proto: inspect.Postgres, pool: []daemon.CredentialEntry{{Name: "rw"}},
			opa: &policy.OPAClient{URL: srv.URL}, context: map[string]string{"env": "prod", "access": access}}
	}

	e, _, err := opaLane("rw").selectEntry(ctx)
	if err != nil || e.Name != "rw" {
		t.Fatalf("opa picked %q, %v", e.Name, err)
	}
	if seen["statement"] != "login" || seen["protocol"] != "postgres" {
		t.Errorf("login document = %v", seen)
	}
	ctxMap, _ := seen["context"].(map[string]any)
	if len(ctxMap) != 3 || ctxMap["env"] != "prod" || ctxMap["access"] != "rw" || ctxMap["connection"] != "appdb" {
		t.Errorf("login context = %v; want the lane context and the connection only", seen["context"])
	}
	if md, _ := seen["metadata"].(map[string]any); md["pool"] != "rw" {
		t.Errorf("login metadata = %v", seen["metadata"])
	}

	if _, _, err := opaLane("unnamed").selectEntry(ctx); !errors.Is(err, codectypes.ErrLoginRefused) || !strings.Contains(err.Error(), "named no credential") {
		t.Fatalf("an allow naming nothing: %v", err)
	}
	if _, _, err := opaLane("ghost").selectEntry(ctx); !errors.Is(err, codectypes.ErrLoginRefused) || !strings.Contains(err.Error(), `credential "ghost" is not in the pool`) {
		t.Fatalf("a credential outside the pool: %v", err)
	}
	if _, _, err := opaLane("none").selectEntry(ctx); !errors.Is(err, codectypes.ErrLoginRefused) || !strings.Contains(err.Error(), "not today") {
		t.Fatalf("a denial: %v", err)
	}
}

// Credential composes select and the source and names the credential after
// the pool entry; a source failure refuses without leaking its cause to the
// client. The codec forms carry the same credential.
func TestCredentialComposesSelectAndSource(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "password"), []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &daemon.Config{
		Credentials: &daemon.CredentialSourcesConfig{SecretFiles: &daemon.SecretFilesSourceConfig{Dir: dir}},
		Listeners: []daemon.ListenerConfig{{Name: "l", Protocol: "postgres", Listen: ":1", Upstream: "h:1",
			Context: map[string]string{"env": "prod"},
			Credentials: &daemon.CredentialsConfig{
				Pool:   []daemon.CredentialEntry{{Name: "rw", Source: daemon.SourceSecretFiles, User: "app", PasswordFile: "password"}, {Name: "broken", Source: daemon.SourceSecretFiles, User: "x", PasswordFile: "absent"}},
				Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{When: map[string]string{"context.env": "prod"}, Credential: "rw"}}},
			}}},
	}
	sources, err := daemon.BuildCredentialSources(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	built, err := buildLaneAuth(cfg.Listeners[0], "l", daemon.AuthDeps{}, sources)
	if err != nil {
		t.Fatal(err)
	}
	a := built.(*laneAuth)
	ctx := context.Background()

	cred, err := a.Credential(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cred.Name != "rw" || cred.User != "app" || cred.Password != "s3cret" {
		t.Errorf("credential = %+v", cred)
	}

	// The libhoop form: the login user is the subject, its password unread.
	cid, ucred, err := a.Authenticator()(ctx, "alice", "anything")
	if err != nil || cid.Subject != "alice" || ucred.User != "app" || ucred.Password != "s3cret" {
		t.Fatalf("authenticator: %+v %+v %v", cid, ucred, err)
	}
	// The http and grpc forms: basic for a user and password.
	res, err := a.Swap(ctx)
	if err != nil || res.Header != "" || res.Value != "Basic YXBwOnMzY3JldA==" {
		t.Fatalf("swap: %+v %v", res, err)
	}
	if got := a.UpstreamHeader(cred); got != res {
		t.Errorf("upstream header = %+v, want %+v", got, res)
	}

	a.rules = []daemon.CredentialRule{{Credential: "broken"}}
	_, err = a.Credential(ctx)
	if !errors.Is(err, codectypes.ErrLoginRefused) || strings.Contains(err.Error(), "absent") {
		t.Fatalf("a source failure = %v; want a refusal that names no file", err)
	}
	cid, _, err = a.Authenticator()(ctx, "alice", "")
	if !errors.Is(err, codectypes.ErrLoginRefused) || cid.Subject != "alice" {
		t.Fatalf("a refused authenticator: %+v %v", cid, err)
	}
	if _, err := a.Swap(ctx); !errors.Is(err, codectypes.ErrLoginRefused) {
		t.Fatalf("a refused swap: %v", err)
	}

	a.rules = nil
	if _, err := a.Credential(ctx); !errors.Is(err, codectypes.ErrLoginRefused) || !strings.Contains(err.Error(), "no credential rule matches this listener") {
		t.Fatalf("no rule: %v", err)
	}
}

// certSource is a source whose credential is a client certificate.
type certSource struct{}

func (certSource) Credential(context.Context, daemon.CredentialEntry) (daemon.Credential, error) {
	return daemon.Credential{Cert: &tls.Certificate{}}, nil
}

// headerSource is a source whose credential is a header value.
type headerSource struct{}

func (headerSource) Credential(context.Context, daemon.CredentialEntry) (daemon.Credential, error) {
	return daemon.Credential{Password: "Bearer t"}, nil
}

// On an http lane a value_file entry goes into the header it names, as it
// is read, and into Authorization when it names none; an envoy_sds entry
// with a header does the same; a certificate writes no header.
func TestSwapWritesTheEntryHeader(t *testing.T) {
	dir := t.TempDir()
	writeMode(t, filepath.Join(dir, "api", "key"), "k-123\n", 0o400)

	files, err := buildSecretFilesSource(&daemon.CredentialSourcesConfig{SecretFiles: &daemon.SecretFilesSourceConfig{Dir: dir}})
	if err != nil {
		t.Fatal(err)
	}

	sources := map[string]daemon.CredentialSource{
		daemon.SourceSecretFiles: files,
		daemon.SourceX509:        certSource{},
		daemon.SourceEnvoySDS:    headerSource{},
	}

	for _, tc := range []struct {
		name          string
		entry         daemon.CredentialEntry
		upstreamTLS   *daemon.TLSConfig
		header, value string
	}{
		{"a named header", daemon.CredentialEntry{Name: "key", Source: daemon.SourceSecretFiles, ValueFile: "api/key", Header: "X-API-Key"}, nil, "X-API-Key", "k-123"},
		{"no header name", daemon.CredentialEntry{Name: "key", Source: daemon.SourceSecretFiles, ValueFile: "api/key"}, nil, "", "k-123"},
		{"a certificate", daemon.CredentialEntry{Name: "tls", Source: daemon.SourceX509, CertFile: "c", KeyFile: "k"}, &daemon.TLSConfig{}, "", ""},
		{"an envoy_sds header", daemon.CredentialEntry{Name: "sds", Source: daemon.SourceEnvoySDS, Secret: "s", Header: "X-Auth"}, nil, "X-Auth", "Bearer t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lc := daemon.ListenerConfig{Protocol: "http", UpstreamTLS: tc.upstreamTLS, Credentials: &daemon.CredentialsConfig{
				Pool:   []daemon.CredentialEntry{tc.entry},
				Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: tc.entry.Name}}},
			}}

			a, err := buildLaneAuth(lc, "api", daemon.AuthDeps{}, sources)
			if err != nil {
				t.Fatal(err)
			}

			res, err := a.Swap(context.Background())
			if err != nil || res.Header != tc.header || res.Value != tc.value {
				t.Fatalf("swap = %+v, %v; want header %q, value %q", res, err, tc.header, tc.value)
			}
		})
	}
}

// A certificate the lane cannot offer refuses the login: an http lane with
// no upstream TLS has no handshake for it, and a grpc lane swaps per request.
func TestACertificateTheLaneCannotOfferIsRefused(t *testing.T) {
	sources := map[string]daemon.CredentialSource{daemon.SourceX509: certSource{}}

	for _, protocol := range []string{"http", "grpc"} {
		t.Run(protocol, func(t *testing.T) {
			lc := daemon.ListenerConfig{Protocol: protocol, Upstream: "h:1", Credentials: &daemon.CredentialsConfig{
				Pool:   []daemon.CredentialEntry{{Name: "tls", Source: daemon.SourceX509, CertFile: "c", KeyFile: "k"}},
				Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: "tls"}}},
			}}

			a, err := buildLaneAuth(lc, "api", daemon.AuthDeps{}, sources)
			if err != nil {
				t.Fatal(err)
			}

			ctx := context.Background()

			if cred, err := a.Credential(ctx); !errors.Is(err, codectypes.ErrLoginRefused) || cred.Cert != nil {
				t.Errorf("credential = %+v, %v; want a refusal with no certificate", cred, err)
			}

			if res, err := a.Swap(ctx); !errors.Is(err, codectypes.ErrLoginRefused) {
				t.Errorf("swap = %+v, %v; want a refusal", res, err)
			}
		})
	}
}

// A database lane logs in with a user: a credential that resolves to none
// is refused there. On a lane that swaps a header it is a bearer token.
func TestACredentialWithNoUserIsRefusedOnADatabaseLane(t *testing.T) {
	sources := map[string]daemon.CredentialSource{daemon.SourceEnvoySDS: headerSource{}}

	for _, tc := range []struct {
		protocol string
		refused  bool
	}{
		{"postgres", true},
		{"mongodb", true},
		{"http", false},
		{"grpc", false},
		{"spanner", false},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			lc := daemon.ListenerConfig{Protocol: tc.protocol, Upstream: "h:1", Credentials: &daemon.CredentialsConfig{
				Pool:   []daemon.CredentialEntry{{Name: "sds", Source: daemon.SourceEnvoySDS, Secret: "s"}},
				Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: "sds"}}},
			}}

			var logged bytes.Buffer
			deps := daemon.AuthDeps{Log: slog.New(slog.NewTextHandler(&logged, nil))}

			a, err := buildLaneAuth(lc, "l", deps, sources)
			if err != nil {
				t.Fatal(err)
			}

			cred, err := a.Credential(context.Background())
			if !tc.refused {
				if err != nil || cred.Password != "Bearer t" {
					t.Fatalf("credential = %+v, %v; want it read", cred, err)
				}

				return
			}

			if !errors.Is(err, codectypes.ErrLoginRefused) || cred.Password != "" {
				t.Fatalf("credential = %+v, %v; want a refusal that holds nothing", cred, err)
			}

			if got := logged.String(); !strings.Contains(got, `credential \"sds\"`) || !strings.Contains(got, "holds no user") {
				t.Errorf("the log does not name the entry and the missing user: %s", got)
			}
		})
	}
}

// An http lane offers a certificate when it dials and selects again per
// request, so a certificate credential shares its pool with no other entry.
func TestACertificateIsTheOnlyEntryOfAnHTTPPool(t *testing.T) {
	sources := map[string]daemon.CredentialSource{
		daemon.SourceEnvoySDS:    certSource{},
		daemon.SourceSecretFiles: headerSource{},
	}
	cert := daemon.CredentialEntry{Name: "tls", Source: daemon.SourceEnvoySDS, Secret: "s"}
	key := daemon.CredentialEntry{Name: "key", Source: daemon.SourceSecretFiles, ValueFile: "api/key"}

	for _, tc := range []struct {
		name    string
		pool    []daemon.CredentialEntry
		refused bool
	}{
		{"alone", []daemon.CredentialEntry{cert}, false},
		{"beside another entry", []daemon.CredentialEntry{cert, key}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lc := daemon.ListenerConfig{Protocol: "http", UpstreamTLS: &daemon.TLSConfig{}, Credentials: &daemon.CredentialsConfig{
				Pool:   tc.pool,
				Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: "tls"}}},
			}}

			var logged bytes.Buffer
			deps := daemon.AuthDeps{Log: slog.New(slog.NewTextHandler(&logged, nil))}

			a, err := buildLaneAuth(lc, "api", deps, sources)
			if err != nil {
				t.Fatal(err)
			}

			cred, err := a.Credential(context.Background())
			if !tc.refused {
				if err != nil || cred.Cert == nil {
					t.Fatalf("credential = %+v, %v; want the certificate", cred, err)
				}

				return
			}

			if !errors.Is(err, codectypes.ErrLoginRefused) || cred.Cert != nil {
				t.Fatalf("credential = %+v, %v; want a refusal with no certificate", cred, err)
			}

			if got := logged.String(); !strings.Contains(got, `credential \"tls\"`) || !strings.Contains(got, "only entry of an http pool") {
				t.Errorf("the log does not name the entry and the pool: %s", got)
			}
		})
	}
}

// The boundary rule refuses the statements that change the session's role
// under a swapped credential, in each dialect's spelling, and nothing else.
func TestCredentialBoundaryRule(t *testing.T) {
	sqlLanes := []inspect.Protocol{inspect.Postgres, inspect.MySQL, inspect.MSSQL, inspect.ClickHouse}

	// Refused on every SQL lane.
	denied := []string{
		"SET ROLE admin", "  set role admin;", "SET LOCAL ROLE x", "SET SESSION ROLE x", "RESET ROLE",
		"SET SESSION AUTHORIZATION bob", "EXECUTE AS USER = 'dbo'", "EXECUTE AS LOGIN = 'sa'", "REVERT",
		"/* hi */ SET ROLE x", "-- c\nSET ROLE x", "-- c\r\nSET ROLE x", "/* a /* b */ c */ SET ROLE x",
		"SET/**/ROLE x", "SET /* c */ ROLE x", "SET -- c\nROLE x", "RESET/**/ROLE",
	}

	deniedIn := map[inspect.Protocol][]string{
		inspect.Postgres: {
			`SET "role" TO x`, `SET LOCAL "Role" = 'x'`, "SET session_authorization = 'x'",
			`SET "session_authorization" TO 'x'`, "SET LOCAL SESSION AUTHORIZATION x",
			"RESET SESSION AUTHORIZATION", "RESET session_authorization", `RESET "role"`,
			"SELECT set_config('role','x',false)", "SELECT set_config('session_authorization', 'x', false)",
			"select 1 where pg_catalog.SET_CONFIG ( 'Role' , 'x', true) <> ''",
			"-- c\rSET ROLE x",
		},
		inspect.MySQL: {
			"# c\nSET ROLE x", "#c\n  # d\nSET ROLE x", "/*! SET ROLE x */", "/*!50000 SET ROLE x */",
			"/*!50000SET ROLE x*/", "/*M!100100 SET ROLE x */", "/*! SET */ ROLE x", "SET /*!80000 ROLE */ x",
			"SET DEFAULT ROLE x TO u", "SET DEFAULT ROLE ALL TO u",
		},
		inspect.ClickHouse: {
			"# c\nSET ROLE x", "SET DEFAULT ROLE x TO u",
		},
		inspect.MSSQL: {
			"EXEC AS LOGIN = 'x'", "EXEC AS USER = 'x'", "exec\tas\nuser='x'", "EXEC AS CALLER",
			"SETUSER 'x'", "SETUSER", "setuser N'x' WITH NORESET",
			"SELECT 1; EXECUTE AS LOGIN='x'", "SELECT 1 EXECUTE AS USER='x'", "DECLARE @a int\nEXECUTE AS LOGIN='x'",
			"SELECT 1; EXEC AS USER = 'x'", "SELECT 1 EXECUTE /* c */ AS /* d */ LOGIN = 'x'",
			"SELECT 1; SETUSER 'x'", "SELECT 1\nSETUSER'x'",
		},
	}

	// Allowed on every SQL lane: none of these changes the role.
	allowed := []string{
		"SELECT revert FROM t", "SELECT role FROM users", "SELECT setuser FROM t", "EXEC dbo.setUser @id",
		"EXEC dbo.setUser 'x'", "SELECT [setuser] 'x' FROM t",
		"INSERT INTO notes VALUES ('please revert this')", "SELECT * FROM roles WHERE name = 'SET ROLE'",
		"CREATE PROCEDURE p WITH EXECUTE AS OWNER AS SELECT 1", "CREATE PROCEDURE p WITH EXECUTE AS 'dbo' AS SELECT 1",
		"SET search_path TO role_schema", "SET search_path TO x", "SET statement_timeout = 1", "RESET search_path",
		"SET role_timeout = 1", `SET "role_x" TO 1`, "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY",
		"CREATE ROLE x", "GRANT role_x TO y", "EXECUTE as_proc", "EXEC as_proc",
		"UPDATE users SET role = 'admin'", "UPDATE users /* c */ SET role = 'admin'",
		"SELECT set_config('search_path', 'role', false)", "SELECT a AS login, b AS [user] FROM t",
	}

	for _, proto := range sqlLanes {
		t.Run(string(proto), func(t *testing.T) {
			rules := credentialBoundary(nil, proto)

			for _, text := range append(slices.Clone(denied), deniedIn[proto]...) {
				if v := rules.Evaluate(inspect.Statement{Text: text, Protocol: proto}); !v.Denied {
					t.Errorf("%q was allowed", text)
				}
			}

			for _, text := range allowed {
				if v := rules.Evaluate(inspect.Statement{Text: text, Protocol: proto}); v.Denied {
					t.Errorf("%q was denied: %s", text, v.Message)
				}
			}
		})
	}

	// Prepended outside observe, so a dry-run lane still enforces it.
	obs := policy.Observe{Evaluator: policy.Chain{}}
	ev := credentialBoundary(obs, inspect.Postgres)
	if v := ev.Evaluate(inspect.Statement{Text: "SET ROLE x", Protocol: inspect.Postgres}); !v.Denied {
		t.Error("the boundary did not enforce on an observing lane")
	}
	if ev := credentialBoundary(nil, inspect.HTTP); ev != nil {
		t.Error("an http lane got a boundary rule")
	}
}
