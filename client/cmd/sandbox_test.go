package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/sidecar/daemon"
)

func TestLoadSandboxPolicy(t *testing.T) {
	for _, agentID := range []string{"claude", "omp"} {
		agent := sandboxAgents[agentID]
		t.Run(agentID+"/missing override uses default", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), agent.PolicyFile)
			policy, err := loadSandboxPolicy(agent, path)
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
			{"valid override", strings.Replace(agent.DefaultPolicy, "    config:", "    order: 10\n    config:", 1), false},
			{"malformed override", "version: [", true},
			{"unsafe override", strings.Replace(agent.DefaultPolicy, "fail_closed", "fail_open", 1), true},
		} {
			t.Run(agentID+"/"+tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), agent.PolicyFile)
				if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
					t.Fatal(err)
				}
				policy, err := loadSandboxPolicy(agent, path)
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
}

func TestCheckClaudeSandboxPolicy(t *testing.T) {
	const version = 1
	claude := sandboxAgents["claude"]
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
	if err := checkSandboxPolicy(claude, newConfig(), version, 1, nil); err != nil {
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
			if err := checkSandboxPolicy(claude, cfg, version, 1, nil); err == nil {
				t.Fatal("launcher would start Claude with this policy")
			}
		})
	}

	t.Run("sidecar listener routes verified exactly", func(t *testing.T) {
		routes, err := buildSandboxListenerRoutes([]daemon.ListenerConfig{
			{Name: "appdb", Protocol: "postgres", Listen: "127.0.0.1:15432", Upstream: "127.0.0.1:5432"},
			{Name: "internal-api", Protocol: "http", Listen: "http://127.0.0.1:18080", Upstream: "http://127.0.0.1:8080"},
			{Name: "local-sock", Protocol: "postgres", Network: "unix", Listen: "/tmp/pg.sock", Upstream: "127.0.0.1:5432"},
		}, defaultSandboxSidecarHost, claude.AgentBinaries)
		if err != nil {
			t.Fatal(err)
		}
		if len(routes) != 2 {
			t.Fatalf("got %d routes, want 2 (unix skipped)", len(routes))
		}
		cfg := newConfig()
		applySandboxListenerRoutes(cfg.Policy, routes)
		if err := checkSandboxPolicy(claude, cfg, version, 1, routes); err != nil {
			t.Fatalf("rejects valid sidecar listener routes: %v", err)
		}
		env := sandboxListenerEnv(routes)
		if env["HOOP_LISTENER_APPDB_HOST"] != defaultSandboxSidecarHost || env["HOOP_LISTENER_APPDB_PORT"] != "15432" || env["HOOP_LISTENER_APPDB_PROTOCOL"] != "postgres" {
			t.Fatalf("unexpected listener env: %v", env)
		}

		for _, tc := range []struct {
			name   string
			mutate func(*openshell.SandboxConfig)
		}{
			{"wrong listener port", func(c *openshell.SandboxConfig) {
				r := c.Policy.NetworkPolicies["hoop_listener_appdb"]
				r.Endpoints[0].Port = 5432
				c.Policy.NetworkPolicies["hoop_listener_appdb"] = r
			}},
			{"wider allowed_ips", func(c *openshell.SandboxConfig) {
				r := c.Policy.NetworkPolicies["hoop_listener_appdb"]
				r.Endpoints[0].AllowedIPs = []string{"0.0.0.0/0"}
				c.Policy.NetworkPolicies["hoop_listener_appdb"] = r
			}},
			{"unexpected extra rule", func(c *openshell.SandboxConfig) {
				c.Policy.NetworkPolicies["hoop_listener_rogue"] = c.Policy.NetworkPolicies["hoop_listener_appdb"]
			}},
			{"missing expected listener", func(c *openshell.SandboxConfig) {
				delete(c.Policy.NetworkPolicies, "hoop_listener_internal_api")
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bad := newConfig()
				applySandboxListenerRoutes(bad.Policy, routes)
				tc.mutate(bad)
				if err := checkSandboxPolicy(claude, bad, version, 1, routes); err == nil {
					t.Fatal("launcher would start Claude with mismatched sidecar policy")
				}
			})
		}
	})
}

func TestCheckOMPSandboxPolicyMultiProvider(t *testing.T) {
	const version = 1
	omp := sandboxAgents["omp"]
	endpoint := func(host string) types.PolicyNetworkEndpoint {
		return types.PolicyNetworkEndpoint{
			Host: host, Port: 443, Ports: []uint32{443}, Protocol: "rest",
			Access: types.NetworkAccessPresetReadWrite, Enforcement: types.NetworkEnforcementModeEnforce,
		}
	}
	newOMPConfig := func() *openshell.SandboxConfig {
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
						Endpoints: &types.MiddlewareEndpointSelector{Include: append([]string(nil), omp.AllowedHosts...)},
					},
				},
				NetworkPolicies: map[string]types.NetworkPolicyRule{
					"_provider_omp_anthropic": {Endpoints: []types.PolicyNetworkEndpoint{endpoint("api.anthropic.com")}},
					"_provider_omp_openai":    {Endpoints: []types.PolicyNetworkEndpoint{endpoint("api.openai.com")}},
					"_provider_omp_vertex": {Endpoints: []types.PolicyNetworkEndpoint{
						endpoint("*-aiplatform.googleapis.com"),
						endpoint("aiplatform.googleapis.com"),
						endpoint("aiplatform.us.rep.googleapis.com"),
						endpoint("aiplatform.eu.rep.googleapis.com"),
					}},
				},
			},
		}
	}

	if err := checkSandboxPolicy(omp, newOMPConfig(), version, 3, nil); err != nil {
		t.Fatalf("rejects valid Anthropic+OpenAI+Vertex OMP policy: %v", err)
	}

	// Single provider subset (OpenAI only) is also allowed.
	single := newOMPConfig()
	delete(single.Policy.NetworkPolicies, "_provider_omp_anthropic")
	delete(single.Policy.NetworkPolicies, "_provider_omp_vertex")
	if err := checkSandboxPolicy(omp, single, version, 1, nil); err != nil {
		t.Fatalf("rejects single-provider OpenAI OMP policy: %v", err)
	}

	// Unapproved host must fail closed.
	badHost := newOMPConfig()
	badHost.Policy.NetworkPolicies["_provider_omp_openai"] = types.NetworkPolicyRule{
		Endpoints: []types.PolicyNetworkEndpoint{endpoint("evil.example.com")},
	}
	if err := checkSandboxPolicy(omp, badHost, version, 3, nil); err == nil {
		t.Fatal("accepted unapproved provider host for OMP")
	}

	// Embedded Sidecar Postgres route works with OMP binaries (/usr/local/bin/bun, /usr/local/bin/omp).
	routes, err := buildSandboxListenerRoutes([]daemon.ListenerConfig{
		{Name: "appdb", Protocol: "postgres", Listen: "127.0.0.1:15432", Upstream: "127.0.0.1:5432"},
	}, defaultSandboxSidecarHost, omp.AgentBinaries)
	if err != nil {
		t.Fatal(err)
	}
	withDB := newOMPConfig()
	applySandboxListenerRoutes(withDB.Policy, routes)
	if err := checkSandboxPolicy(omp, withDB, version, 3, routes); err != nil {
		t.Fatalf("rejects OMP policy with Sidecar DB route: %v", err)
	}
}

func TestResolveSandboxProviders(t *testing.T) {
	omp := sandboxAgents["omp"]
	claude := sandboxAgents["claude"]
	if got, err := resolveSandboxProviders(omp, sandboxLaunchProfile{Providers: []string{"omp-anthropic", "omp-openai", "omp-vertex"}}, "omp.json"); err != nil || len(got) != 3 {
		t.Fatalf("expected 3 OMP providers, got %v err=%v", got, err)
	}
	if _, err := resolveSandboxProviders(omp, sandboxLaunchProfile{Provider: "a", Providers: []string{"b"}}, "omp.json"); err == nil {
		t.Fatal("expected error when both provider and providers are set")
	}
	if _, err := resolveSandboxProviders(omp, sandboxLaunchProfile{Providers: []string{"a", "a"}}, "omp.json"); err == nil {
		t.Fatal("expected error on duplicate providers")
	}
	if _, err := resolveSandboxProviders(claude, sandboxLaunchProfile{Providers: []string{"a", "b"}}, "claude.json"); err == nil {
		t.Fatal("expected error when exceeding claude MaxProviders")
	}
}

func TestBuildSandboxListenerRoutesRejectsIPLiteralHost(t *testing.T) {
	_, err := buildSandboxListenerRoutes([]daemon.ListenerConfig{
		{Name: "appdb", Protocol: "postgres", Listen: "127.0.0.1:15432", Upstream: "127.0.0.1:5432"},
	}, "127.0.0.1", sandboxAgents["claude"].AgentBinaries)
	if err == nil {
		t.Fatal("expected IP literal sidecar host to be rejected")
	}
}
