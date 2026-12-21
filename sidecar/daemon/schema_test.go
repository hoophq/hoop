package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var updateSchema = flag.Bool("update", false, "rewrite schema.json")

// The control plane UI renders the listener form from schema.json, so a
// struct change that is not regenerated would not reach it.
func TestListenerSchemaIsCurrent(t *testing.T) {
	got, err := ListenerSchema()
	if err != nil {
		t.Fatalf("ListenerSchema: %v", err)
	}
	if *updateSchema {
		if err := os.WriteFile("schema.json", got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("schema.json is stale; run: go test ./daemon -run TestListenerSchemaIsCurrent -update")
	}
}

func TestListenerSchemaRefusesAnUntaggedField(t *testing.T) {
	type block struct {
		Tagged   string `json:"tagged" label:"Tagged"`
		Untagged string `json:"untagged"`
	}
	_, err := schemaFields(reflect.TypeFor[block](), "listeners.x", Protocols(), nil)
	if err == nil || !strings.Contains(err.Error(), "listeners.x.untagged") {
		t.Fatalf("an untagged field must be refused by name, got %v", err)
	}
}

// min reaches the form, so it lets -1 through on max_conns and nowhere it
// is not written; on a field that is not an integer it is a mistake.
func TestListenerSchemaCarriesMin(t *testing.T) {
	type block struct {
		Limit int    `json:"limit" label:"Limit" min:"-1"`
		Plain int    `json:"plain" label:"Plain"`
		Name  string `json:"name" label:"Name" min:"-1"`
	}
	_, err := schemaFields(reflect.TypeFor[block](), "listeners.x", Protocols(), nil)
	if err == nil || !strings.Contains(err.Error(), "listeners.x.name: min applies to an integer field only") {
		t.Fatalf("min on a string field: %v", err)
	}
	fields, err := schemaFields(reflect.TypeFor[block](), "listeners.x", Protocols(), []string{"limit", "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if fields[0].Min == nil || *fields[0].Min != -1 || fields[1].Min != nil {
		t.Errorf("min = %v, %v; want -1 and absent", fields[0].Min, fields[1].Min)
	}
	all, err := schemaFields(reflect.TypeFor[ListenerConfig](), "listeners", Protocols(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range all {
		if f.Key == "max_conns" && (f.Min == nil || *f.Min != MaxConnsUnlimited) {
			t.Errorf("max_conns min = %v, want -1", f.Min)
		}
	}
}

// Each listener field the form renders is set on a minimal lane of every
// protocol, and Validate must accept it exactly where its protocols tag says.
// A tag that drifts from Validate would offer a field the sidecar refuses.
func TestProtocolsTagsMatchValidate(t *testing.T) {
	cert, key := tlsKeypairFiles(t)
	mysqlKey := rsaKeyFile(t)
	hostKey, trustedCA := sshKeys(t)
	sshBlock := map[string]any{"host_key": hostKey, "trusted_ca": trustedCA}
	icaBlock := map[string]any{"tenant_id": "t"}

	fixtures := map[string]func(l map[string]any){
		"network": func(l map[string]any) {
			l["network"] = "unix"
			l["listen"] = filepath.Join(t.TempDir(), "l.sock")
		},
		"upstream": func(l map[string]any) {
			l["upstream"] = "h:1"
			if l["protocol"] == "mcp" {
				l["upstream"] = "https://h:1/mcp"
			}
		},
		"upstream_tls":    func(l map[string]any) { l["upstream_tls"] = map[string]any{} },
		"downstream_tls":  func(l map[string]any) { l["downstream_tls"] = map[string]any{"cert_file": cert, "key_file": key} },
		"identity_header": func(l map[string]any) { l["identity_header"] = "x-user" },
		// Validate never reads the file, so a path that does not exist
		// checks the protocols tag alone.
		"caller_token": func(l map[string]any) {
			l["caller_token"] = map[string]any{"file": "/nonexistent/tokens", "name": "ci"}
		},
		"credentials": func(l map[string]any) {
			l["credentials"] = map[string]any{
				"pool": []any{
					map[string]any{"name": "a", "source": "secret_files", "user": "u", "password_file": "pw"},
				},
				"select": map[string]any{"rules": []any{map[string]any{"credential": "a"}}},
			}
		},
		"context": func(l map[string]any) { l["context"] = map[string]any{"env": "demo"} },
		"idle_timeout_sec": func(l map[string]any) {
			l["idle_timeout_sec"] = 30
		},
		"max_conns": func(l map[string]any) { l["max_conns"] = 5 },
		"mysql_auth_key_file": func(l map[string]any) {
			l["upstream_tls"] = map[string]any{}
			l["mysql_auth_key_file"] = mysqlKey
		},
		"http":       func(l map[string]any) { l["http"] = map[string]any{} },
		"clickhouse": func(l map[string]any) { l["clickhouse"] = map[string]any{} },
		"grpc":       func(l map[string]any) { l["grpc"] = map[string]any{} },
		"spanner":    func(l map[string]any) { l["spanner"] = map[string]any{} },
		"ssh":        func(l map[string]any) { l["ssh"] = sshBlock },
		"ica":        func(l map[string]any) { l["ica"] = icaBlock },
		"mcp_gateway": func(l map[string]any) {
			l["mcp_gateway"] = map[string]any{"transport": "sse"}
		},
	}
	baseline := func(protocol string) map[string]any {
		l := map[string]any{"name": "l", "protocol": protocol, "listen": "127.0.0.1:1"}
		switch protocol {
		case "ssh":
			l["ssh"] = sshBlock
		case "ica":
			// Single-VDA mode: upstream names the VDA and the block names
			// the tenant. TestICAListenerValidation covers CIDR mode.
			l["upstream"] = "h:1"
			l["ica"] = icaBlock
		case "mcp":
			l["upstream"] = "https://h:1/mcp"
		default:
			l["upstream"] = "h:1"
		}
		return l
	}
	load := func(l map[string]any) error {
		raw, err := json.Marshal(map[string]any{
			"credentials": map[string]any{"secret_files": map[string]any{"dir": "/run/creds"}},
			"listeners":   []any{l},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = LoadConfigBytes(raw)
		return err
	}

	for _, p := range Protocols() {
		if err := load(baseline(p)); err != nil {
			t.Fatalf("the %s baseline must load: %v", p, err)
		}
	}
	for _, f := range jsonFields(reflect.TypeFor[ListenerConfig]()) {
		if slices.Contains(tagList(f.tag, "ui"), "-") || slices.Contains([]string{"name", "protocol", "listen"}, f.name) {
			continue
		}
		set, ok := fixtures[f.name]
		if !ok {
			t.Errorf("listeners.%s has no fixture here, so its protocols tag is unchecked", f.name)
			continue
		}
		for _, p := range Protocols() {
			l := baseline(p)
			set(l)
			err := load(l)
			if want := tagAllows(f.tag, p); want != (err == nil) {
				t.Errorf("listeners.%s on %s: tag allows=%v, Validate error=%v", f.name, p, want, err)
			}
		}
	}
}

// A list of objects is its own type with the fields of one item, and a
// sources tag names the credential sources that read the field.
func TestListenerSchemaListsObjectsAndSources(t *testing.T) {
	type item struct {
		Name string `json:"name" label:"Name"`
		Path string `json:"path" label:"Path" sources:"vault"`
	}
	type block struct {
		Items []item `json:"items" label:"Items"`
	}

	fields, err := schemaFields(reflect.TypeFor[block](), "listeners.x", Protocols(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || fields[0].Type != "items" || len(fields[0].Fields) != 2 {
		t.Fatalf("fields = %+v, want one items field with two children", fields)
	}

	name, path := fields[0].Fields[0], fields[0].Fields[1]
	if name.Key != "name" || name.Type != "string" || name.Sources != nil {
		t.Errorf("name = %+v, want a string with no sources", name)
	}
	if path.Key != "path" || !slices.Equal(path.Sources, []string{"vault"}) {
		t.Errorf("path = %+v, want sources [vault]", path)
	}

	type unknown struct {
		Path string `json:"path" label:"Path" sources:"consul"`
	}
	_, err = schemaFields(reflect.TypeFor[unknown](), "listeners.x", Protocols(), nil)
	want := `listeners.x.path: sources names "consul", which is not a credential source`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("an unknown source must be refused by name, got %v", err)
	}
}

func tagAllows(tag reflect.StructTag, protocol string) bool {
	ps := tagList(tag, "protocols")
	if len(ps) == 0 {
		return true
	}
	if strings.HasPrefix(ps[0], "!") {
		ps[0] = ps[0][1:]
		return !slices.Contains(ps, protocol)
	}
	return slices.Contains(ps, protocol)
}

func tlsKeypairFiles(t *testing.T) (cert, key string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "sidecar"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, key = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	writePEM(t, cert, "CERTIFICATE", der)
	writePEM(t, key, "PRIVATE KEY", keyDER)
	return cert, key
}

func rsaKeyFile(t *testing.T) string {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mysql-auth.pem")
	writePEM(t, path, "PRIVATE KEY", der)
	return path
}

func writePEM(t *testing.T, path, kind string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}
