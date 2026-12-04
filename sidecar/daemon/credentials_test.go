package daemon

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A pooled lane is a login the sidecar terminates. Each refusal below is a
// combination that would load and do nothing, or a key this build does not
// decode.
func TestLaneCredentialsAreRefusedWhereTheyCannotWork(t *testing.T) {
	const pool = `"credentials":{"pool":[{"name":"ro","source":"secret_files","user":"app","password_file":"ro/password"}],"select":{"rules":[{"credential":"ro"}]}}`
	const sources = `"credentials":{"secret_files":{"dir":"/run/creds"}},`
	const vault = `"credentials":{"vault":{"addr":"https://vault","auth":{"type":"kubernetes","role":"r"}}},`
	for _, tc := range []struct{ name, top, listener, want string }{
		{"identity key", sources, `"protocol":"postgres","identity":{"type":"none"},` + pool,
			`unknown field "identity"`},
		{"credentials on ssh", sources, `"protocol":"ssh",` + pool,
			"credentials is not valid on an ssh listener"},
		{"credentials on mcp", sources, `"protocol":"mcp",` + pool,
			"credentials is not valid on an mcp listener"},
		{"credentials on oracle", sources, `"protocol":"oracle",` + pool,
			"oracle: credential swap is not supported in this release"},
		{"empty pool", sources, `"protocol":"postgres","credentials":{"pool":[],"select":{"opa":true}}`,
			"credentials.pool is empty"},
		{"unknown source", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"consul"}],"select":{"rules":[{"credential":"a"}]}}`,
			`source "consul" is not secret_files, gcp_impersonation, x509, vault, gcp_secret_manager, spiffe or kerberos`},
		{"vault without addr", `"credentials":{"vault":{"auth":{"type":"kubernetes","role":"r"}}},`, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"vault","path":"secret/data/x"}],"select":{"rules":[{"credential":"a"}]}}`,
			"credentials.vault: addr is required"},
		{"vault dynamic path on http", vault, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"vault","path":"database/creds/x"}],"select":{"rules":[{"credential":"a"}]}}`,
			"a database engine path mints a user per session"},
		{"vault dynamic path on clickhouse", vault, `"protocol":"clickhouse","credentials":{"pool":[{"name":"a","source":"vault","path":"database/creds/x"}],"select":{"rules":[{"credential":"a"}]}}`,
			"a clickhouse listener terminates the login in its codec, which cannot revoke the lease"},
		{"secret manager without a secret", `"credentials":{"gcp_secret_manager":{}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"gcp_secret_manager"}],"select":{"rules":[{"credential":"a"}]}}`,
			"secret is required"},
		{"source not configured", "", `"protocol":"postgres",` + pool,
			"names source secret_files, and the configuration has no credentials.secret_files block"},
		{"duplicate name", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"},{"name":"a","source":"secret_files","user":"u","password_file":"p"}],"select":{"rules":[{"credential":"a"}]}}`,
			`name "a" is used twice`},
		{"two credentials without opa", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"},{"name":"b","source":"secret_files","user":"u","password_file":"p"}],"select":{"rules":[{"credential":"a"}]}}`,
			"credentials.pool holds 2 credentials; without select.opa a lane presents one"},
		{"rules and opa", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"}],"select":{"rules":[{"credential":"a"}],"opa":true}}`,
			"credentials.select names rules and opa; keep one"},
		{"neither rules nor opa", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"}]}`,
			"credentials.select needs rules, or opa: true"},
		{"opa without an endpoint", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"}],"select":{"opa":true}}`,
			"credentials.select.opa needs an opa.url"},
		{"rule names a stranger", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"}],"select":{"rules":[{"credential":"b"}]}}`,
			`names credential "b", which is not in the pool`},
		{"rule with a bad key", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"}],"select":{"rules":[{"when":{"identity.subject":"x"},"credential":"a"}]}}`,
			`when key "identity.subject" is not context.<k>`},
		{"rule with an empty context key", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"}],"select":{"rules":[{"when":{"context.":"x"},"credential":"a"}]}}`,
			`when key "context." is not context.<k>`},
		{"secret_files without a user on postgres", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","password_file":"p"}],"select":{"rules":[{"credential":"a"}]}}`,
			"user or user_file is required on a postgres listener"},
		{"secret_files outside the dir", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"/etc/shadow"}],"select":{"rules":[{"credential":"a"}]}}`,
			"is outside credentials.secret_files.dir"},
		{"gcp without an account", `"credentials":{"gcp_impersonation":{}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"gcp_impersonation"}],"select":{"rules":[{"credential":"a"}]}}`,
			"service_account is required"},
		{"x509 on http", `"credentials":{"x509":{}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"x509","cert_file":"c","key_file":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			"a certificate is offered per connection"},
		{"passthrough on http", sources, `"protocol":"http","passthrough_users":["admin"],` + pool,
			"passthrough_users is only supported on a database listener"},
		{"passthrough on oracle", sources, `"protocol":"oracle","passthrough_users":["system"]`,
			"passthrough_users is only supported on a database listener"},
		{"passthrough without a pool", sources, `"protocol":"postgres","passthrough_users":["admin"]`,
			"passthrough_users needs a credentials pool"},
		{"mysql downstream_tls without a pool", sources, `"protocol":"mysql","downstream_tls":{}`,
			"and on mysql with a credentials pool"},
		{"mysql auth key without a pool", sources, `"protocol":"mysql","mysql_auth_key_file":"/k.pem"`,
			"mysql_auth_key_file requires a mysql listener with upstream_tls or a credentials pool"},
		{"reserved context key", sources, `"protocol":"postgres","context":{"principal":"x"}`,
			`context key "principal" is one the policy context reserves`},
		{"secret_files without a dir", `"credentials":{"secret_files":{}},`, `"protocol":"postgres"`,
			"credentials.secret_files.dir is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, `{`+tc.top+`"listeners": [{"listen":":1","upstream":"h:1",`+tc.listener+`}]}`)
			if got := loadErr(t, p); !strings.Contains(got, tc.want) {
				t.Errorf("error %q does not say %q", got, tc.want)
			}
		})
	}
}

// The combinations the validator admits: a pool on tcp and on a unix
// socket, a pooled http lane, and OPA selection beside an endpoint.
func TestLaneCredentialsLoad(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "l.sock")
	cert, key := tlsKeypairFiles(t)
	const files = `"credentials":{"secret_files":{"dir":"/run/creds"}},`
	const certs = `"credentials":{"x509":{}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`
	for _, tc := range []struct{ name, top, listener string }{
		{"tcp postgres", files,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"rw","source":"secret_files","user":"app","password_file":"rw/password"}],"select":{"rules":[{"credential":"rw"}]}}`},
		{"unix postgres with context rules", files,
			`"protocol":"postgres","network":"unix","listen":"` + sock + `","upstream":"h:1","credentials":{"pool":[{"name":"ro","source":"secret_files","user_file":"ro/user","password_file":"ro/password"}],"select":{"rules":[{"when":{"context.env":"demo"},"credential":"ro"}]}},"passthrough_users":["postgres"],"context":{"env":"demo"}`},
		{"tcp mysql under downstream tls", files,
			`"protocol":"mysql","listen":":1","upstream":"h:1","downstream_tls":{"cert_file":"` + cert + `","key_file":"` + key + `"},"credentials":{"pool":[{"name":"rw","source":"secret_files","user":"app","password_file":"rw/password"}],"select":{"rules":[{"credential":"rw"}]}}`},
		{"http", `"credentials":{"gcp_impersonation":{"metadata_host":"meta:80"}},`,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"gw","source":"gcp_impersonation","service_account":"sa@p.iam.gserviceaccount.com"}],"select":{"rules":[{"credential":"gw"}]}}`},
		{"opa picks the one credential", certs,
			`"protocol":"mysql","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"svc","source":"x509","cert_file":"c.pem","key_file":"k.pem"}],"select":{"opa":true}}`},
		{"opa picks among two credentials", certs,
			`"protocol":"mysql","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"ro","source":"x509","cert_file":"c.pem","key_file":"k.pem"},{"name":"rw","source":"x509","cert_file":"c.pem","key_file":"k.pem"}],"select":{"opa":true}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, `{`+tc.top+`"listeners": [{`+tc.listener+`}]}`)
			if _, err := LoadConfig(p); err != nil {
				t.Fatalf("refused: %v", err)
			}
		})
	}
}

// The plane validates with the same decoder and links no nested module, so
// Config.Validate accepts a pooled lane; the host refuses it when the build
// did not link sidecar/auth, naming the module, and still accepts a
// document with none of the keys.
func TestLaneCredentialsAreRefusedWithoutTheAuthModule(t *testing.T) {
	if registeredAuthEngine() != nil {
		t.Skip("this test binary links the auth engine")
	}
	sock := filepath.Join(t.TempDir(), "l.sock")
	const top = `"credentials":{"secret_files":{"dir":"/run/creds"}},`
	const pool = `"credentials":{"pool":[{"name":"ro","source":"secret_files","user":"app","password_file":"ro/password"}],"select":{"rules":[{"credential":"ro"}]}}`
	for _, tc := range []struct{ name, listener string }{
		{"pool on tcp", `"protocol":"postgres","listen":":1","upstream":"h:1",` + pool},
		{"pool on a unix socket", `"protocol":"postgres","network":"unix","listen":"` + sock + `","upstream":"h:1",` + pool},
		{"pool and passthrough", `"protocol":"postgres","listen":":1","upstream":"h:1","passthrough_users":["postgres"],` + pool},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadConfig(writeConfig(t, `{`+top+`"listeners":[{`+tc.listener+`}]}`))
			if err != nil {
				t.Fatalf("the config decoder refused a pooled lane: %v", err)
			}
			_, err = Validate(cfg, nil)
			if err == nil || !strings.Contains(err.Error(), "credentials needs the credential-swap runtime") || !strings.Contains(err.Error(), authModule) {
				t.Fatalf("Validate = %v, want the auth module named", err)
			}
			if err := checkAuthEngine(cfg); err == nil {
				t.Fatal("checkAuthEngine accepted a pooled lane with no engine")
			}
		})
	}

	// The other key the check reads, on a listener the decoder refuses.
	users := Config{Listeners: []ListenerConfig{{PassthroughUsers: []string{"admin"}}}}
	if err := checkAuthEngine(&users); err == nil || !strings.Contains(err.Error(), "passthrough_users needs the credential-swap runtime") {
		t.Errorf("checkAuthEngine = %v, want passthrough_users refused", err)
	}

	plain := Config{Listeners: []ListenerConfig{{Name: "l", Protocol: "postgres", Listen: ":1", Upstream: "h:1", Context: map[string]string{"env": "demo"}}}}
	if err := checkAuthEngine(&plain); err != nil {
		t.Fatalf("a lane with no pool was refused: %v", err)
	}
	if _, err := Validate(&plain, nil); err != nil {
		t.Fatalf("Validate refused a plain lane: %v", err)
	}
}

// The header lists every source this build links, so the plane serves a
// lane only to a build that can run it, and CheckServable asks for the
// entry a lane needs. The built-in entries come and go with the auth
// engine; the field caps are in every build.
func TestTheHeaderListsSources(t *testing.T) {
	caps := SidecarCapabilities()
	for _, want := range []string{"credentials", "context", "passthrough_users"} {
		if !slices.Contains(caps, want) {
			t.Errorf("the header lacks %q: %v", want, caps)
		}
	}

	linked := registeredAuthEngine() != nil
	for _, entry := range []string{"credentials.secret_files", "credentials.gcp_impersonation", "credentials.x509",
		"credentials.vault", "credentials.gcp_secret_manager"} {
		if slices.Contains(caps, entry) != linked {
			t.Errorf("the header lists %q = %v, want %v (auth engine linked: %v)", entry, !linked, linked, linked)
		}
	}
	if _, ok := registeredCredentialSource(SourceKerberos); !ok && slices.Contains(caps, "credentials.kerberos") {
		t.Error("the header claims credentials.kerberos with no module linked")
	}

	cfg := Config{Listeners: []ListenerConfig{{
		Name: "l", Protocol: "postgres", Listen: ":1", Upstream: "h:1",
		Credentials: &CredentialsConfig{Pool: []CredentialEntry{{Name: "a", Source: SourceKerberos}}},
	}}}
	err := CheckServable(cfg, Handshake{Capabilities: caps})
	if _, ok := registeredCredentialSource(SourceKerberos); !ok {
		if err == nil || !strings.Contains(err.Error(), `"credentials.kerberos"`) {
			t.Fatalf("CheckServable = %v, want the kerberos entry required", err)
		}
	}

	// A build with no engine has none of the built-ins, so the plane holds
	// a pooled lane back from it.
	cfg.Listeners[0].Credentials.Pool[0].Source = SourceSecretFiles
	err = CheckServable(cfg, Handshake{Capabilities: caps})
	if (err == nil) != linked {
		t.Fatalf("CheckServable = %v with the engine linked = %v", err, linked)
	}
}
