package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Validate refuses what the boot would refuse once it builds or binds the
// lanes: a TLS file it cannot use, and an address no listener can have.
func TestValidateRefusesWhatTheBootRefuses(t *testing.T) {
	dir := t.TempDir()
	missing, empty := filepath.Join(dir, "absent.pem"), filepath.Join(dir, "empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lane := func(l ListenerConfig) *Config {
		l.Name, l.Upstream = "api", "127.0.0.1:1"
		if l.Listen == "" {
			l.Listen = "127.0.0.1:0"
		}
		return &Config{Listeners: []ListenerConfig{l}}
	}
	for name, tc := range map[string]struct {
		cfg  *Config
		want string
	}{
		"a missing CA, http":     {lane(ListenerConfig{Protocol: "http", UpstreamTLS: &TLSConfig{CAFile: missing}}), "api: read ca_file: open " + missing},
		"a missing CA, postgres": {lane(ListenerConfig{Protocol: "postgres", UpstreamTLS: &TLSConfig{CAFile: missing}}), "api: read ca_file: open " + missing},
		"a CA file with no CA":   {lane(ListenerConfig{Protocol: "mysql", UpstreamTLS: &TLSConfig{CAFile: empty}}), "contains no usable certificate"},
		"half a key pair":        {lane(ListenerConfig{Protocol: "http", UpstreamTLS: &TLSConfig{CertFile: empty}}), "cert_file and key_file must be set together"},
		"a port over 65535":      {lane(ListenerConfig{Protocol: "http", Listen: "127.0.0.1:99999"}), `api: listen "127.0.0.1:99999"`},
		"no port":                {lane(ListenerConfig{Protocol: "http", Listen: "127.0.0.1"}), "missing port in address"},
		"admin with no port": {&Config{Admin: AdminConfig{Listen: "localhost"}, Listeners: lane(ListenerConfig{Protocol: "http"}).Listeners},
			`admin.listen "localhost"`},
		"a good lane":   {lane(ListenerConfig{Protocol: "http", UpstreamTLS: &TLSConfig{}}), ""},
		"a named port":  {lane(ListenerConfig{Protocol: "http", Listen: ":http"}), ""},
		"a URL":         {lane(ListenerConfig{Protocol: "http", Listen: "http://127.0.0.1:0"}), ""},
		"a unix socket": {lane(ListenerConfig{Protocol: "http", Network: "unix", Listen: filepath.Join(dir, "s")}), ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Validate(tc.cfg, nil)
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Validate = %v, want %q", err, tc.want)
			}
		})
	}
}
