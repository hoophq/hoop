package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
)

func TestLoadClaudeSandboxPolicy(t *testing.T) {
	t.Run("missing override uses default", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude-policy.yaml")
		policy, err := loadClaudeSandboxPolicy(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := policy.NetworkMiddlewares["hoop-dlp"].OnError; got != "fail_closed" {
			t.Errorf("default policy on_error = %q, want fail_closed", got)
		}
	})

	for _, tc := range []struct {
		name    string
		content string
		wantErr bool
	}{
		{"valid override", strings.Replace(defaultClaudeSandboxPolicy, "    config:", "    order: 10\n    config:", 1), false},
		{"malformed override", "version: [", true},
		{"unsafe override", strings.Replace(defaultClaudeSandboxPolicy, "fail_closed", "fail_open", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "claude-policy.yaml")
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			policy, err := loadClaudeSandboxPolicy(path)
			if tc.wantErr {
				if err == nil {
					t.Fatal("invalid override did not block launch")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := policy.NetworkMiddlewares["hoop-dlp"].Order; got != 10 {
				t.Errorf("override order = %d, want 10", got)
			}
		})
	}
}

func TestCheckClaudeSandboxPolicy(t *testing.T) {
	const version = 1
	newConfig := func() *openshell.SandboxConfig {
		endpoint := func(host string) types.PolicyNetworkEndpoint {
			return types.PolicyNetworkEndpoint{
				Host: host, Port: 443, Ports: []uint32{443}, Protocol: "rest",
				Access: types.NetworkAccessPresetReadWrite, Enforcement: types.NetworkEnforcementModeEnforce,
			}
		}
		return &openshell.SandboxConfig{
			PolicySource: openshell.PolicySourceSandbox, PolicyVersion: version,
			Policy: &openshell.SandboxPolicy{
				Version: version,
				Filesystem: &openshell.FilesystemPolicy{
					ReadOnly:  []string{"/usr", "/lib", "/lib64", "/bin", "/etc/ssl", "/etc/ca-certificates", "/etc", "/var/log", "/proc", "/dev/urandom"},
					ReadWrite: []string{"/workspace", "/tmp", "/dev/null"},
				},
				Landlock: &openshell.LandlockPolicy{Compatibility: "hard_requirement"},
				NetworkMiddlewares: map[string]types.NetworkMiddlewareConfig{
					"hoop-dlp": {
						Middleware: "hoop-guard", OnError: "fail_closed", Config: map[string]any{"profile": "llm-dlp"},
						Endpoints: &types.MiddlewareEndpointSelector{Include: []string{"platform.claude.com", "api.anthropic.com"}},
					},
				},
				NetworkPolicies: map[string]types.NetworkPolicyRule{
					"_provider_hoop_claude": {Endpoints: []types.PolicyNetworkEndpoint{endpoint("platform.claude.com"), endpoint("api.anthropic.com")}},
				},
			},
		}
	}
	if err := checkClaudeSandboxPolicy(newConfig(), version); err != nil {
		t.Fatalf("rejects policy for isolated Claude sandbox: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*openshell.SandboxConfig)
	}{
		{"global override", func(c *openshell.SandboxConfig) { c.PolicySource = openshell.PolicySourceGlobal }},
		{"unapplied policy", func(c *openshell.SandboxConfig) { c.PolicyVersion++ }},
		{"fail open", func(c *openshell.SandboxConfig) {
			mw := c.Policy.NetworkMiddlewares["hoop-dlp"]
			mw.OnError = "fail_open"
			c.Policy.NetworkMiddlewares["hoop-dlp"] = mw
		}},
		{"excluded endpoint", func(c *openshell.SandboxConfig) {
			c.Policy.NetworkMiddlewares["hoop-dlp"].Endpoints.Exclude = []string{"api.anthropic.com"}
		}},
		{"uninspected route", func(c *openshell.SandboxConfig) {
			c.Policy.NetworkPolicies["_provider_hoop_claude"].Endpoints[0].TLS = types.NetworkTLSModeSkip
		}},
		{"additional port", func(c *openshell.SandboxConfig) {
			c.Policy.NetworkPolicies["_provider_hoop_claude"].Endpoints[0].Ports = []uint32{443, 8443}
		}},
		{"uninspected credentials", func(c *openshell.SandboxConfig) {
			c.Policy.NetworkPolicies["_provider_hoop_claude"].Endpoints[0].AllowUninspectedCredentials = true
		}},
		{"additional provider", func(c *openshell.SandboxConfig) {
			c.Policy.NetworkPolicies["_provider_extra"] = types.NetworkPolicyRule{}
		}},
		{"added filesystem write access", func(c *openshell.SandboxConfig) {
			c.Policy.Filesystem.ReadWrite = append(c.Policy.Filesystem.ReadWrite, "/etc")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newConfig()
			tc.mutate(cfg)
			if err := checkClaudeSandboxPolicy(cfg, version); err == nil {
				t.Fatal("launcher would start Claude with this policy")
			}
		})
	}
}
