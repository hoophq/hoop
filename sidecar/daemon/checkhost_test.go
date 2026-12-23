package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CheckHost refuses what the boot on this machine would refuse, and Validate,
// which also runs where the sidecar's files are not, does not.
func TestCheckHostRefusesWhatTheBootRefuses(t *testing.T) {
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
	with := func(set func(*Config)) *Config {
		cfg := lane(ListenerConfig{Protocol: "http"})
		set(cfg)
		return cfg
	}
	for name, tc := range map[string]struct {
		cfg  *Config
		want string
	}{
		"a missing CA, http":     {lane(ListenerConfig{Protocol: "http", UpstreamTLS: &TLSConfig{CAFile: missing}}), "api: read ca_file: open " + missing},
		"a missing CA, postgres": {lane(ListenerConfig{Protocol: "postgres", UpstreamTLS: &TLSConfig{CAFile: missing}}), "api: read ca_file: open " + missing},
		"a CA file with no CA":   {lane(ListenerConfig{Protocol: "mysql", UpstreamTLS: &TLSConfig{CAFile: empty}}), "contains no usable certificate"},
		"a missing client cert":  {lane(ListenerConfig{Protocol: "http", UpstreamTLS: &TLSConfig{CertFile: missing, KeyFile: missing}}), "api: load client certificate: open " + missing},
		"a port over 65535":      {lane(ListenerConfig{Protocol: "http", Listen: "127.0.0.1:99999"}), `api: listen "127.0.0.1:99999"`},
		"no port":                {lane(ListenerConfig{Protocol: "http", Listen: "127.0.0.1"}), "missing port in address"},
		"admin with no port":     {with(func(c *Config) { c.Admin.Listen = "localhost" }), `admin.listen "localhost"`},
		"audit in no folder":     {with(func(c *Config) { c.Audit.File = filepath.Join(dir, "no", "a.jsonl") }), "open audit file: stat " + filepath.Join(dir, "no")},
		"audit in a file":        {with(func(c *Config) { c.Audit.File = filepath.Join(empty, "a.jsonl") }), "open audit file: "},
		"audit is a folder":      {with(func(c *Config) { c.Audit.File = dir }), "open audit file: open " + dir},
		"a good lane":            {lane(ListenerConfig{Protocol: "http", UpstreamTLS: &TLSConfig{}}), ""},
		"a named port":           {lane(ListenerConfig{Protocol: "http", Listen: ":http"}), ""},
		"a URL":                  {lane(ListenerConfig{Protocol: "http", Listen: "http://127.0.0.1:0"}), ""},
		"a unix socket":          {lane(ListenerConfig{Protocol: "http", Network: "unix", Listen: filepath.Join(dir, "s")}), ""},
		"a new audit file":       {with(func(c *Config) { c.Audit.File = filepath.Join(dir, "new.jsonl") }), ""},
		"the audit file of now":  {with(func(c *Config) { c.Audit.File = empty }), ""},
		"a device":               {with(func(c *Config) { c.Audit.File = os.DevNull }), ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Validate(tc.cfg, nil); err != nil {
				t.Fatalf("Validate = %v", err)
			}
			err := CheckHost(tc.cfg)
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("CheckHost = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(dir, "new.jsonl")); !os.IsNotExist(err) {
		t.Errorf("the check made the audit file: %v", err)
	}
}

func TestCheckHostReadsWhatOpenShellReads(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.pem")
	for want, o := range map[string]OpenShellConfig{
		`openshell.listen "127.0.0.1:99999"`: {Listen: "127.0.0.1:99999"},
		"openshell.pubkey_file: open ":       {Listen: ":0", PubkeyFile: missing},
		"openshell.profiles_file: open ":     {Listen: ":0", ProfilesFile: missing},
		"openshell.tls_cert: open ":          {Listen: ":0", TLSCert: missing, TLSKey: missing},
		"openshell.jwks_ca_cert: read ":      {Listen: ":0", JWKSURL: "https://127.0.0.1:1/j", JWKSCA: missing},
	} {
		if err := CheckHost(&Config{OpenShell: &o}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckHost = %v, want %q", err, want)
		}
	}
	for name, o := range map[string]OpenShellConfig{
		"no file":           {Listen: "127.0.0.1:0"},
		"a CA nobody opens": {Listen: "127.0.0.1:0", JWKSCA: missing},
		"insecure":          {Listen: "127.0.0.1:0", AllowInsecure: true, JWKSURL: "https://127.0.0.1:1/j", JWKSCA: missing},
	} {
		if err := CheckHost(&Config{OpenShell: &o}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
