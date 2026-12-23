package daemon

import (
	"path/filepath"
	"reflect"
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
	const sds = `"credentials":{"envoy_sds":{"address":"unix:///run/sds.sock"}},`
	const sdsFiles = `"credentials":{"envoy_sds":{}},`
	const mixed = `"credentials":{"secret_files":{"dir":"/run/creds"},"x509":{}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`
	const command = `"credentials":{"command":{}},`
	const adc = `"credentials":{"gcp_adc":{"file":"/run/gcp/adc.json"}},`
	const rule = `"select":{"rules":[{"credential":"a"}]}`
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
			`source "consul" is not secret_files, gcp_impersonation, x509, vault, gcp_secret_manager, spiffe, kerberos, envoy_sds, opa_decision, command or gcp_adc`},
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
			`when key "identity.subject" is not person or context.<k>`},
		{"rule with an empty context key", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"p"}],"select":{"rules":[{"when":{"context.":"x"},"credential":"a"}]}}`,
			`when key "context." is not person or context.<k>`},
		{"placeholder in a field that is not replaced", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"{person}","password_file":"{person}/password"}],"select":{"rules":[{"credential":"a"}]}}`,
			`credentials.pool[0]: password_file holds {person}, which is replaced in user, path, secret, principal, cert_file, key_file, spiffe_id or command only`},
		{"placeholder in a header", vault, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"vault","path":"secret/data/{person}","value_key":"token","header":"X-{person}"}],"select":{"rules":[{"credential":"a"}]}}`,
			`credentials.pool[0]: header holds {person}`},
		{"placeholder in a scope", `"credentials":{"gcp_impersonation":{}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"gcp_impersonation","service_account":"sa@p.iam.gserviceaccount.com","scopes":["https://scope/{person}"]}],"select":{"rules":[{"credential":"a"}]}}`,
			`credentials.pool[0]: scopes holds {person}`},
		{"opa_decision on a database listener", `"credentials":{"opa_decision":{}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"opa_decision"}],"select":{"opa":true}}`,
			"opa_decision is valid on an http or grpc listener"},
		{"opa_decision under rules", `"credentials":{"opa_decision":{}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"opa_decision","header":"X-API-Key"}],"select":{"rules":[{"credential":"a"}]}}`,
			"the value comes from the policy decision that names the credential; set credentials.select.opa: true"},
		{"opa_decision with a value_key", `"credentials":{"opa_decision":{}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"opa_decision","value_key":"token"}],"select":{"opa":true}}`,
			"value_key is a vault, gcp_secret_manager or envoy_sds setting, not a opa_decision one"},
		{"opa_decision without its block", `"opa":{"url":"http://opa:8181/v1/data/hoop"},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"opa_decision"}],"select":{"opa":true}}`,
			"names source opa_decision, and the configuration has no credentials.opa_decision block"},
		{"secret_files without a user on postgres", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","password_file":"p"}],"select":{"rules":[{"credential":"a"}]}}`,
			"user or user_file is required on a postgres listener"},
		{"secret_files outside the dir", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","user":"u","password_file":"/etc/shadow"}],"select":{"rules":[{"credential":"a"}]}}`,
			"is outside credentials.secret_files.dir"},
		{"gcp without an account", `"credentials":{"gcp_impersonation":{}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"gcp_impersonation"}],"select":{"rules":[{"credential":"a"}]}}`,
			"service_account is required"},
		{"x509 on http without upstream tls", `"credentials":{"x509":{}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"x509","cert_file":"c","key_file":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			"a certificate is offered in the upstream TLS handshake"},
		{"x509 on http beside upstream_tls.cert_file", `"credentials":{"x509":{}},`, `"protocol":"http","upstream_tls":{"cert_file":"c","key_file":"k"},"credentials":{"pool":[{"name":"a","source":"x509","cert_file":"c","key_file":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			"upstream_tls.cert_file and this credential both name the client certificate"},
		{"x509 on grpc", `"credentials":{"x509":{}},`, `"protocol":"grpc","credentials":{"pool":[{"name":"a","source":"x509","cert_file":"c","key_file":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			"a certificate is offered per connection"},
		{"value_file on postgres", sources, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"secret_files","value_file":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			`header, value_file and value_key write a header on an http or grpc listener, not "postgres"`},
		{"value_file on spanner", sources, `"protocol":"spanner","credentials":{"pool":[{"name":"a","source":"secret_files","value_file":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			`header, value_file and value_key write a header on an http or grpc listener, not "spanner"`},
		{"header without a value", sources, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"secret_files","password_file":"p","header":"X-API-Key"}],"select":{"rules":[{"credential":"a"}]}}`,
			"header names where a value is written; set value_file or value_key"},
		{"value_file with password_file", sources, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"secret_files","password_file":"p","value_file":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			"password_file and value_file both name the secret; keep one"},
		{"value_key on secret_files", sources, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"secret_files","password_file":"p","value_key":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			"value_key is a vault, gcp_secret_manager or envoy_sds setting, not a secret_files one"},
		{"header that is not a name", sources, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"secret_files","value_file":"k","header":"X Key"}],"select":{"rules":[{"credential":"a"}]}}`,
			`header "X Key" is not a header name`},
		{"header the lane reads its caller from", sources, `"protocol":"http","identity_header":"X-User","credentials":{"pool":[{"name":"a","source":"secret_files","value_file":"k","header":"X-User"}],"select":{"rules":[{"credential":"a"}]}}`,
			`header "X-User" is the header this listener reads its caller from`},
		{"header listed in http.headers", sources, `"protocol":"http","http":{"headers":["X-API-Key"]},"credentials":{"pool":[{"name":"a","source":"secret_files","value_file":"k","header":"X-API-Key"}],"select":{"rules":[{"credential":"a"}]}}`,
			`http.headers lists "x-api-key", the header this credential is written into`},
		{"google_identity under a pool", sources, `"protocol":"http","google_identity":{},` + pool,
			`google_identity reads the caller from header "Authorization", which the credentials pool removes`},
		{"identity_header Authorization under a pool", sources, `"protocol":"http","identity_header":"Authorization",` + pool,
			`identity_header reads the caller from header "Authorization", which the credentials pool removes`},
		{"identity_header Authorization under a raw value", sources, `"protocol":"http","identity_header":"authorization","credentials":{"pool":[{"name":"a","source":"secret_files","value_file":"k"}],"select":{"rules":[{"credential":"a"}]}}`,
			`identity_header reads the caller from header "authorization", which the credentials pool removes`},
		{"identity_header the swap removes", sources, `"protocol":"http","identity_header":"Impersonate-User","credentials":{"pool":[{"name":"a","source":"secret_files","value_file":"k","header":"X-API-Key"}],"select":{"rules":[{"credential":"a"}]}}`,
			`identity_header reads the caller from header "Impersonate-User", which the credentials pool removes`},
		{"http certificate beside another credential", mixed, `"protocol":"http","upstream_tls":{},"credentials":{"pool":[{"name":"tls","source":"x509","cert_file":"c","key_file":"k"},{"name":"ro","source":"secret_files","user":"app","password_file":"ro/password"}],"select":{"opa":true}}`,
			`credentials.pool holds 2 credentials, and "tls" is a certificate (source x509)`},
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
		{"envoy_sds without a secret", sds, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"envoy_sds","user":"u"}],"select":{"rules":[{"credential":"a"}]}}`,
			"secret is required"},
		{"envoy_sds without a path or an address", sdsFiles, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"envoy_sds","secret":"s","user":"u"}],"select":{"rules":[{"credential":"a"}]}}`,
			"path is required, or credentials.envoy_sds.address"},
		{"envoy_sds address without a scheme", `"credentials":{"envoy_sds":{"address":"sds:8234"}},`, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"envoy_sds","secret":"s","user":"u"}],"select":{"rules":[{"credential":"a"}]}}`,
			`credentials.envoy_sds: address "sds:8234" is not unix:///<path> or tcp://<host>:<port>`},
		{"envoy_sds path that is not yaml or json", sdsFiles, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"envoy_sds","secret":"s","path":"/etc/sds/s.pb"}],"select":{"rules":[{"credential":"a"}]}}`,
			"is not a .yaml, .yml or .json file"},
		{"envoy_sds header with a user", sds, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"envoy_sds","secret":"s","header":"X-API-Key","user":"u"}],"select":{"rules":[{"credential":"a"}]}}`,
			"user, user_key and password_key do not apply"},
		{"envoy_sds header with a password_key", sds, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"envoy_sds","secret":"s","header":"X-API-Key","password_key":"pw"}],"select":{"rules":[{"credential":"a"}]}}`,
			"user, user_key and password_key do not apply"},
		{"envoy_sds value_key with a user_key", sds, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"envoy_sds","secret":"s","value_key":"token","user_key":"user"}],"select":{"rules":[{"credential":"a"}]}}`,
			"user, user_key and password_key do not apply"},
		{"envoy_sds user beside a user_key", sds, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"envoy_sds","secret":"s","user":"u","user_key":"user","password_key":"pw"}],"select":{"rules":[{"credential":"a"}]}}`,
			"user and user_key both name the user; keep one"},
		{"envoy_sds header on postgres", sds, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"envoy_sds","secret":"s","header":"X-API-Key"}],"select":{"rules":[{"credential":"a"}]}}`,
			`header, value_file and value_key write a header on an http or grpc listener, not "postgres"`},
		{"command without a program", command, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"command"}],` + rule + `}`,
			"command is required: the program, then its arguments"},
		{"command with a path", command, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"command","command":["/usr/bin/vault","read"]}],` + rule + `}`,
			`command names the program "/usr/bin/vault"; write a file name with no directory: the sidecar host names the directory in HOOP_SIDECAR_COMMAND_DIR`},
		{"command that climbs out", command, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"command","command":[".."]}],` + rule + `}`,
			"write a file name with no directory"},
		{"command with a program per person", command, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"command","command":["token-{person}"]}],` + rule + `}`,
			`command names the program "token-{person}"; {person} is replaced in the arguments only`},
		{"command without a user on postgres", command, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"command","command":["token"]}],` + rule + `}`,
			"user is required on a postgres listener: the output of the program is its password"},
		{"command header with a user", command, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"command","command":["token"],"header":"X-API-Key","user":"u"}],` + rule + `}`,
			"the output of the program is written into a header as it is; user does not apply"},
		{"command header on postgres", command, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"command","command":["token"],"user":"u","header":"X-API-Key"}],` + rule + `}`,
			`header, value_file and value_key write a header on an http or grpc listener, not "postgres"`},
		{"command with a value_key", command, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"command","command":["token"],"value_key":"token"}],` + rule + `}`,
			"value_key is a vault, gcp_secret_manager or envoy_sds setting, not a command one"},
		{"command without its block", "", `"protocol":"http","credentials":{"pool":[{"name":"a","source":"command","command":["token"]}],` + rule + `}`,
			"names source command, and the configuration has no credentials.command block"},
		{"gcp_adc without a file", `"credentials":{"gcp_adc":{}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"gcp_adc"}],` + rule + `}`,
			"credentials.gcp_adc.file is required"},
		{"gcp_adc file per person", `"credentials":{"gcp_adc":{"file":"/run/gcp/{person}.json"}},`, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"gcp_adc"}],` + rule + `}`,
			"credentials.gcp_adc.file holds {person}, which is not replaced there"},
		{"gcp_adc without a user on postgres", adc, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"gcp_adc"}],` + rule + `}`,
			"user is required on a postgres listener: the access token is its password"},
		{"gcp_adc with a user on http", adc, `"protocol":"http","credentials":{"pool":[{"name":"a","source":"gcp_adc","user":"u"}],` + rule + `}`,
			"user does not apply on a http listener, which sends the access token as a bearer"},
		{"kerberos keytab per person", `"credentials":{"kerberos":{"keytab":"/etc/krb5/{person}.keytab"}},`, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"kerberos","principal":"{person}"}],` + rule + `}`,
			"credentials.kerberos.keytab holds {person}, which is replaced in credentials.kerberos.cache only"},
		{"kerberos config per person", `"credentials":{"kerberos":{"cache":"/run/krb5/{person}","config":"/etc/krb5/{person}.conf"}},`, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"kerberos"}],` + rule + `}`,
			"credentials.kerberos.config holds {person}, which is replaced in credentials.kerberos.cache only"},
		{"kerberos service per person", `"credentials":{"kerberos":{"keytab":"/etc/krb5.keytab","service":"{person}@EXAMPLE.COM"}},`, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"kerberos","principal":"{person}"}],` + rule + `}`,
			"credentials.kerberos.service holds {person}, which is replaced in credentials.kerberos.cache only"},
		{"kerberos service without a keytab", `"credentials":{"kerberos":{"cache":"/run/krb5/cc","service":"hoop@EXAMPLE.COM"}},`, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"kerberos","principal":"{person}"}],` + rule + `}`,
			"credentials.kerberos.service needs credentials.kerberos.keytab, which holds the key of the service account"},
		{"kerberos service without a person", `"credentials":{"kerberos":{"keytab":"/etc/krb5.keytab","service":"hoop@EXAMPLE.COM"}},`, `"protocol":"postgres","credentials":{"pool":[{"name":"a","source":"kerberos"}],` + rule + `}`,
			"principal is required with credentials.kerberos.service: the person to log in as, such as {person}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, `{`+tc.top+`"listeners": [{"listen":":1","upstream":"h:1",`+tc.listener+`}]}`)
			if got := loadErr(t, p); !strings.Contains(got, tc.want) {
				t.Errorf("error %q does not say %q", got, tc.want)
			}
		})
	}
}

// A pool entry's header is refused when the sidecar captures it or HTTP
// reads it; a header an upstream reads its credential from stays valid.
func TestPoolEntryHeaderDestination(t *testing.T) {
	const top = `"credentials":{"secret_files":{"dir":"/run/creds"}},`
	const captured = "is one the sidecar captures to read the review mode"
	const reserved = "is a header HTTP framing or the sidecar already uses"
	for _, tc := range []struct{ header, want string }{
		{"X-Hoop-Approval-Mode", captured},
		{"X-Hoop-Review-Mode", captured},
		{"Content-Length", reserved},
		{"transfer-ENCODING", reserved},
		{"Host", reserved},
		{"Via", reserved},
		{"X-Api-Key", ""},
		{"Cookie", ""},
		{"Authorization", ""},
		{"Proxy-Authorization", ""},
	} {
		t.Run(tc.header, func(t *testing.T) {
			p := writeConfig(t, `{`+top+`"listeners": [{"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"a","source":"secret_files","value_file":"k","header":"`+tc.header+`"}],"select":{"rules":[{"credential":"a"}]}}}]}`)
			_, err := LoadConfig(p)

			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.want != "" && err == nil:
				t.Fatal("an invalid config was accepted")
			case tc.want != "" && !strings.Contains(err.Error(), `header "`+tc.header+`" `+tc.want):
				t.Errorf("error %q does not say %q", err, tc.want)
			}
		})
	}
}

// A problem of the lane is reported once, whatever the number of entries
// that show it.
func TestPoolLaneProblemsAreReportedOnce(t *testing.T) {
	const top = `"credentials":{"secret_files":{"dir":"/run/creds"},"x509":{}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`
	const key = `{"name":"a","source":"secret_files","value_file":"k","header":"Authorization"},{"name":"b","source":"secret_files","value_file":"k","header":"Authorization"}`
	const certs = `{"name":"a","source":"x509","cert_file":"c","key_file":"k"},{"name":"b","source":"x509","cert_file":"c","key_file":"k"}`
	for _, tc := range []struct {
		name, listener, says string
		times                int
	}{
		{"caller header, by the lane", `"identity_header":"Authorization","credentials":{"pool":[` + key + `],"select":{"opa":true}}`,
			"reads the caller from", 1},
		{"caller header, not by the entries", `"identity_header":"Authorization","credentials":{"pool":[` + key + `],"select":{"opa":true}}`,
			"reads its caller from", 0},
		{"certificates", `"upstream_tls":{},"credentials":{"pool":[` + certs + `],"select":{"opa":true}}`,
			"must be the only entry of the pool", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, `{`+top+`"listeners": [{"protocol":"http","listen":":1","upstream":"h:1",`+tc.listener+`}]}`)
			got := loadErr(t, p)

			if n := strings.Count(got, tc.says); n != tc.times {
				t.Errorf("error says %q %d times, want %d:\n%s", tc.says, n, tc.times, got)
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
	const sds = `"credentials":{"envoy_sds":{"address":"unix:///run/sds.sock"}},`
	const sdsFiles = `"credentials":{"envoy_sds":{}},`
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
		{"http header value from a file", files,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"key","source":"secret_files","value_file":"api/key","header":"X-API-Key"}],"select":{"rules":[{"credential":"key"}]}}`},
		{"grpc header value from a file", files,
			`"protocol":"grpc","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"key","source":"secret_files","value_file":"api/key","header":"x-api-key"}],"select":{"rules":[{"credential":"key"}]}}`},
		{"http header value from vault, into Authorization", `"credentials":{"vault":{"addr":"https://vault","auth":{"type":"kubernetes","role":"r"}}},`,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"kv","source":"vault","path":"secret/data/api","value_key":"token"}],"select":{"rules":[{"credential":"kv"}]}}`},
		{"http certificate under upstream_tls", `"credentials":{"x509":{}},`,
			`"protocol":"http","listen":":1","upstream":"h:1","upstream_tls":{},"credentials":{"pool":[{"name":"tls","source":"x509","cert_file":"c.pem","key_file":"k.pem"}],"select":{"rules":[{"credential":"tls"}]}}`},
		{"http certificate with an https upstream", `"credentials":{"x509":{}},`,
			`"protocol":"http","listen":":1","upstream":"https://h","credentials":{"pool":[{"name":"tls","source":"x509","cert_file":"c.pem","key_file":"k.pem"}],"select":{"rules":[{"credential":"tls"}]}}`},
		{"postgres password from an sds server", sds,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"db","source":"envoy_sds","secret":"db-password","user":"app"}],"select":{"rules":[{"credential":"db"}]}}`},
		{"postgres user and password from keys of an sds secret", sds,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"db","source":"envoy_sds","secret":"appdb","user_key":"user","password_key":"password"}],"select":{"rules":[{"credential":"db"}]}}`},
		{"http header value from an sds server", sds,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"key","source":"envoy_sds","secret":"api","header":"X-API-Key"}],"select":{"rules":[{"credential":"key"}]}}`},
		{"grpc header value from a key of an sds secret", sds,
			`"protocol":"grpc","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"tok","source":"envoy_sds","secret":"api","value_key":"token"}],"select":{"rules":[{"credential":"tok"}]}}`},
		{"http secret from an sds file", sdsFiles,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"file","source":"envoy_sds","secret":"api","path":"/etc/sds/api.yaml"}],"select":{"rules":[{"credential":"file"}]}}`},
		{"http identity_header the swap leaves alone", files,
			`"protocol":"http","listen":":1","upstream":"h:1","identity_header":"X-User","credentials":{"pool":[{"name":"ro","source":"secret_files","user":"app","password_file":"ro/password"}],"select":{"rules":[{"credential":"ro"}]}}`},
		{"http caller_token under a pool", files,
			`"protocol":"http","listen":":1","upstream":"h:1","caller_token":{"file":"/etc/tokens","name":"agents"},"credentials":{"pool":[{"name":"ro","source":"secret_files","user":"app","password_file":"ro/password"}],"select":{"rules":[{"credential":"ro"}]}}`},
		{"http opa picks among two credentials", `"credentials":{"secret_files":{"dir":"/run/creds"}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"ro","source":"secret_files","user":"app","password_file":"ro/password"},{"name":"rw","source":"secret_files","user":"app","password_file":"rw/password"}],"select":{"opa":true}}`},
		{"one entry for every person, picked by a person rule", `"credentials":{"vault":{"addr":"https://vault","auth":{"type":"kubernetes","role":"r"}}},"owner":"alice@acme.com",`,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"own","source":"vault","user":"{person}","path":"secret/data/{person}"}],"select":{"rules":[{"when":{"person":"alice@acme.com"},"credential":"own"}]}}`},
		{"a secret manager secret per person", `"credentials":{"gcp_secret_manager":{}},`,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"own","source":"gcp_secret_manager","user":"{person}","secret":"projects/p/secrets/db-{person}/versions/latest"}],"select":{"rules":[{"credential":"own"}]}}`},
		{"a certificate per person", `"credentials":{"x509":{}},`,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"own","source":"x509","cert_file":"/run/certs/{person}.crt","key_file":"/run/certs/{person}.key"}],"select":{"rules":[{"credential":"own"}]}}`},
		{"a kerberos principal and an svid per person", `"credentials":{"kerberos":{"keytab":"/etc/krb5.keytab"},"spiffe":{}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"krb","source":"kerberos","principal":"{person}"},{"name":"svid","source":"spiffe","spiffe_id":"spiffe://acme.com/person/{person}"}],"select":{"opa":true}}`},
		{"an sds file per person", sdsFiles,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"own","source":"envoy_sds","secret":"db-{person}","path":"/etc/sds/{person}.yaml","user_key":"user","password_key":"password"}],"select":{"rules":[{"credential":"own"}]}}`},
		{"http value from the policy decision", `"credentials":{"opa_decision":{}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"key","source":"opa_decision","header":"X-API-Key"}],"select":{"opa":true}}`},
		{"grpc value from the policy decision, into Authorization", `"credentials":{"opa_decision":{}},"opa":{"url":"http://opa:8181/v1/data/hoop"},`,
			`"protocol":"grpc","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"key","source":"opa_decision"}],"select":{"opa":true}}`},
		{"http bearer from a program, with the person as an argument", `"credentials":{"command":{}},`,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"tok","source":"command","command":["token","--for","{person}"]}],"select":{"rules":[{"credential":"tok"}]}}`},
		{"grpc header value from a program", `"credentials":{"command":{}},`,
			`"protocol":"grpc","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"key","source":"command","command":["api-key"],"header":"x-api-key"}],"select":{"rules":[{"credential":"key"}]}}`},
		{"postgres password from a program", `"credentials":{"command":{}},`,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"db","source":"command","user":"{person}","command":["db-password","{person}"]}],"select":{"rules":[{"credential":"db"}]}}`},
		{"http bearer from an adc file", `"credentials":{"gcp_adc":{"file":"/run/gcp/adc.json"}},`,
			`"protocol":"http","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"gcp","source":"gcp_adc","scopes":["https://www.googleapis.com/auth/bigquery"]}],"select":{"rules":[{"credential":"gcp"}]}}`},
		{"postgres password from an adc file", `"credentials":{"gcp_adc":{"file":"/run/gcp/adc.json"}},`,
			`"protocol":"postgres","listen":":1","upstream":"h:1","credentials":{"pool":[{"name":"gcp","source":"gcp_adc","user":"{person}"}],"select":{"rules":[{"credential":"gcp"}]}}`},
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

// Every text field of an entry either takes the placeholder or is refused
// by name: none reads it as it is written. A field added to the entry is
// covered by default.
func TestEveryEntryFieldTakesThePlaceholderOrRefusesIt(t *testing.T) {
	entry := reflect.TypeFor[CredentialEntry]()

	for i := range entry.NumField() {
		field := entry.Field(i)
		key, _, _ := strings.Cut(field.Tag.Get("json"), ",")

		t.Run(key, func(t *testing.T) {
			var e CredentialEntry

			switch v := reflect.ValueOf(&e).Elem().Field(i); v.Kind() {
			case reflect.String:
				v.SetString("a-" + PersonPlaceholder)
			case reflect.Slice:
				// After a first item with none: the program of a command
				// takes no placeholder, and ValidateCommandEntry refuses it.
				v.Set(reflect.ValueOf([]string{"a", "a-" + PersonPlaceholder}))
			default:
				t.Fatalf("field %s is a %s: say how it holds a placeholder", key, v.Kind())
			}

			expanded, err := e.ForPerson("alice@acme.com")
			if err != nil {
				t.Fatal(err)
			}

			replaced := !expanded.IsPerPerson()
			refused := slices.Contains(e.misplacedPlaceholders(), key)

			if replaced == refused {
				t.Errorf("replaced = %v and refused by name = %v; want exactly one", replaced, refused)
			}

			if replaced != slices.Contains(perPersonFields, key) {
				t.Errorf("replaced = %v, and the list a refusal prints says otherwise: %v", replaced, perPersonFields)
			}
		})
	}
}

// A released build reads {person} as text and refuses the person rule key,
// so the plane serves a per-person pool only to a build that selects per
// person.
func TestAPerPersonPoolNeedsTheCapability(t *testing.T) {
	lane := func(entry CredentialEntry, rule CredentialRule) Config {
		return Config{Listeners: []ListenerConfig{{Name: "appdb", Protocol: "postgres", Listen: ":1", Upstream: "h:1",
			Credentials: &CredentialsConfig{Pool: []CredentialEntry{entry}, Select: SelectConfig{Rules: []CredentialRule{rule}}}}}}
	}

	shared := CredentialEntry{Name: "rw", Source: SourceSecretFiles, User: "app", PasswordFile: "rw/password"}
	always := CredentialRule{Credential: "rw"}

	// A build that has the pool keys and the source, from before the placeholder.
	old := Handshake{Version: "1.300.0", Capabilities: []string{"protocol:postgres", "rule:operation",
		"credentials", "credentials.secret_files", "credentials.kerberos"}}
	current := Handshake{Capabilities: append(SidecarCapabilities(), "credentials.secret_files", "credentials.kerberos")}

	perPerson := shared
	perPerson.User = PersonPlaceholder

	kerberos := Config{Credentials: &CredentialSourcesConfig{Kerberos: &KerberosSourceConfig{Cache: "/run/krb5/" + PersonPlaceholder}}}

	for _, tc := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"a placeholder in an entry", lane(perPerson, always), `listener "appdb" selects a credential per person`},
		{"a rule on the person", lane(shared, CredentialRule{When: map[string]string{"person": "alice@acme.com"}, Credential: "rw"}),
			`listener "appdb" selects a credential per person`},
		{"a kerberos cache per person", kerberos, "the configuration names a Kerberos credential cache per person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckServable(tc.cfg, current); err != nil {
				t.Errorf("this build was refused: %v", err)
			}

			err := CheckServable(tc.cfg, old)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), CapabilityCredentialsPerson) {
				t.Errorf("an older build was served it: %v", err)
			}
		})
	}

	if err := CheckServable(lane(shared, always), old); err != nil {
		t.Errorf("a shared credential was refused to an older build: %v", err)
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
