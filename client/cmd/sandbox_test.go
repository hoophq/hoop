package cmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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

	registries := sandboxPolicyExpectation{ModelProviders: 1, Registries: true}
	withRegistries := newConfig()
	applySandboxRegistryRule(withRegistries.Policy)
	if err := checkSandboxPolicyWith(claude, withRegistries, version, registries); err != nil {
		t.Fatalf("rejects the package registry rule: %v", err)
	}
	if err := checkSandboxPolicy(claude, withRegistries, version, 1, nil); err == nil {
		t.Error("accepts a package registry rule that was not asked for")
	}
	if err := checkSandboxPolicyWith(claude, newConfig(), version, registries); err == nil {
		t.Error("accepts a policy without the package registry rule")
	}
	wider := newConfig()
	applySandboxRegistryRule(wider.Policy)
	rule := wider.Policy.NetworkPolicies[sandboxRegistryRule]
	rule.Endpoints[0].Rules = append(rule.Endpoints[0].Rules, types.L7Rule{Allow: &types.L7Allow{Method: "PUT", Path: "**"}})
	if err := checkSandboxPolicyWith(claude, wider, version, registries); err == nil {
		t.Error("accepts a registry rule that allows writes")
	}

	db, err := sandboxResourceProfile(daemon.ListenerConfig{Name: "db", Listen: "127.0.0.1:15432", Protocol: "postgres"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	withResource := func(port uint32, extra ...string) *openshell.SandboxConfig {
		c := newConfig()
		rule := types.NetworkPolicyRule{Endpoints: []types.PolicyNetworkEndpoint{{Host: sandboxResourceHost, Port: port, Protocol: "tcp", AllowedIPs: []string{"127.0.0.1/32"}}}}
		for _, b := range db.Binaries {
			rule.Binaries = append(rule.Binaries, types.PolicyNetworkBinary{Path: b.Path})
		}
		for _, b := range extra {
			rule.Binaries = append(rule.Binaries, types.PolicyNetworkBinary{Path: b})
		}
		c.Policy.NetworkPolicies["_provider_hoop_resource_db"] = rule
		return c
	}
	resources := sandboxPolicyExpectation{ModelProviders: 1, Resources: []types.ProviderProfile{db}}
	if err := checkSandboxPolicyWith(claude, withResource(15432), version, resources); err != nil {
		t.Fatalf("rejects the published resource rule: %v", err)
	}
	if err := checkSandboxPolicyWith(claude, withResource(15433), version, resources); err == nil {
		t.Error("accepts a resource rule on another port")
	}
	if err := checkSandboxPolicyWith(claude, withResource(15432, "/usr/bin/curl"), version, resources); err == nil {
		t.Error("accepts a resource rule with a wider binary set")
	}

	repo := &sandboxRepo{Owner: "octocat", Name: "hello"}
	readOnly := sandboxPolicyExpectation{ModelProviders: 1, RepoRead: true, Repo: repo}
	withRead := newConfig()
	applySandboxRepoReadRule(withRead.Policy, repo)
	if err := checkSandboxPolicyWith(claude, withRead, version, readOnly); err != nil {
		t.Fatalf("rejects the clone rule: %v", err)
	}
	if err := checkSandboxPolicyWith(claude, newConfig(), version, readOnly); err == nil {
		t.Error("accepts a policy without the clone rule")
	}
	other := newConfig()
	applySandboxRepoReadRule(other.Policy, &sandboxRepo{Owner: "octocat", Name: "other"})
	if err := checkSandboxPolicyWith(claude, other, version, readOnly); err == nil {
		t.Error("accepts a clone rule for another repository")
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

func TestDecodeEmbeddedProviderProfiles(t *testing.T) {
	for agentID, agent := range sandboxAgents {
		for _, preset := range agent.ProviderPresets {
			t.Run(agentID+"/"+preset.Key, func(t *testing.T) {
				prof, err := decodeEmbeddedProviderProfile(preset.ProfileYAML)
				if err != nil {
					t.Fatalf("failed decoding embedded profile: %v", err)
				}
				if prof.ID == "" || len(prof.Endpoints) == 0 || len(prof.Binaries) == 0 {
					t.Fatalf("embedded profile %q is incomplete", prof.ID)
				}
				for _, ep := range prof.Endpoints {
					if !strings.Contains(strings.Join(agent.AllowedHosts, ","), ep.Host) {
						t.Errorf("endpoint host %q not in agent %s AllowedHosts", ep.Host, agentID)
					}
				}
			})
		}
	}
}

func TestSelectSandboxProviderPresets(t *testing.T) {
	omp := sandboxAgents["omp"]
	got, err := selectSandboxProviderPresets(omp, nil)
	if err != nil || len(got) != 1 || got[0].Key != "anthropic" {
		t.Fatalf("default OMP preset = %v, err = %v", got, err)
	}
	got, err = selectSandboxProviderPresets(omp, []string{"anthropic", "openai", "vertex", "openai"})
	if err != nil || len(got) != 3 {
		t.Fatalf("multi-provider OMP presets = %v, err = %v", got, err)
	}
	if _, err := selectSandboxProviderPresets(omp, []string{"unknown"}); err == nil {
		t.Fatal("expected unsupported provider error")
	}
}

func TestWriteSandboxLaunchProfileIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "omp.json")
	prof := sandboxLaunchProfile{
		Gateway:   "dev",
		Workspace: "default",
		Image:     "hoophq/sandbox-omp:19.4.4",
		Providers: []string{"omp-anthropic", "omp-openai"},
	}
	changed, err := writeSandboxLaunchProfile(path, prof)
	if err != nil || !changed {
		t.Fatalf("first write: changed=%v err=%v", changed, err)
	}
	changed, err = writeSandboxLaunchProfile(path, prof)
	if err != nil || changed {
		t.Fatalf("second identical write: changed=%v err=%v", changed, err)
	}
	prof.Providers = append(prof.Providers, "omp-vertex")
	changed, err = writeSandboxLaunchProfile(path, prof)
	if err != nil || !changed {
		t.Fatalf("updated write: changed=%v err=%v", changed, err)
	}
}

func TestProviderProfilesEqualIgnoresServerMetadata(t *testing.T) {
	desired, err := decodeEmbeddedProviderProfile(embeddedOMPVertexProviderProfile)
	if err != nil {
		t.Fatal(err)
	}
	serverCopy := desired
	serverCopy.ResourceVersion = 7
	serverCopy.Scope = "workspace"
	serverCopy.Source = "embedded:omp-vertex.yaml"
	serverCopy.Annotations = map[string]string{"managed": "true"}
	serverCopy.Endpoints = append([]types.NetworkEndpoint(nil), desired.Endpoints...)
	for i := range serverCopy.Endpoints {
		serverCopy.Endpoints[i].Ports = []uint32{443}
	}
	if !providerProfilesEqual(&serverCopy, &desired) {
		t.Fatal("expected server-normalized profile to equal desired profile")
	}
	serverCopy.Endpoints[0].Host = "evil.example.com"
	if providerProfilesEqual(&serverCopy, &desired) {
		t.Fatal("expected host drift to be detected")
	}
}

func TestDownloadAndInstallOpenShellGateway(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	payload := []byte("#!/bin/sh\necho openshell-gateway\n")
	if err := tw.WriteHeader(&tar.Header{
		Name: "openshell-gateway",
		Mode: 0o755,
		Size: int64(len(payload)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	validSHA := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive.Bytes())
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "bin", "openshell-gateway")
	if err := downloadAndInstallOpenShellBinary(context.Background(), srv.URL, strings.Repeat("0", 64), "openshell-gateway", dest); err == nil {
		t.Fatal("expected SHA-256 mismatch to fail")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("expected failed checksum not to leave binary at %s", dest)
	}
	if err := downloadAndInstallOpenShellBinary(context.Background(), srv.URL, validSHA, "openshell-gateway", dest); err != nil {
		t.Fatalf("valid download failed: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("unexpected extracted binary content")
	}
}

func TestEnsureLocalSandboxPKIIdempotent(t *testing.T) {
	root := t.TempDir()
	pki := filepath.Join(root, "pki")
	paths := localSandboxPaths{
		PKIDir:        pki,
		CACert:        filepath.Join(pki, "ca.crt"),
		CAKey:         filepath.Join(pki, "ca.key"),
		ServerCert:    filepath.Join(pki, "server", "tls.crt"),
		ServerKey:     filepath.Join(pki, "server", "tls.key"),
		ClientCert:    filepath.Join(pki, "client", "tls.crt"),
		ClientKey:     filepath.Join(pki, "client", "tls.key"),
		JWTSigningKey: filepath.Join(pki, "jwt", "signing.pem"),
		JWTPublicKey:  filepath.Join(pki, "jwt", "public.pem"),
		JWTKid:        filepath.Join(pki, "jwt", "kid"),
	}
	changed, err := ensureLocalSandboxPKI(paths)
	if err != nil || !changed {
		t.Fatalf("first PKI generation: changed=%v err=%v", changed, err)
	}
	changed, err = ensureLocalSandboxPKI(paths)
	if err != nil || changed {
		t.Fatalf("second PKI call should be no-op: changed=%v err=%v", changed, err)
	}
}

func TestRenderLocalGatewayTOML(t *testing.T) {
	paths := localSandboxPaths{
		CACert:        "/tmp/ca.crt",
		JWTSigningKey: "/tmp/signing.pem",
		JWTPublicKey:  "/tmp/public.pem",
		JWTKid:        "/tmp/kid",
	}
	hostTOML := renderLocalGatewayTOML(paths, localDockerEnv{SocketPath: "/var/run/docker.sock", DockerDesktop: false})
	if !strings.Contains(hostTOML, `supervisor_network_mode = "host"`) || !strings.Contains(hostTOML, `grpc_endpoint = "https://127.0.0.1:17672"`) {
		t.Fatalf("unexpected host-mode TOML:\n%s", hostTOML)
	}
	// OpenShell 0.1.11 cannot restart a sandbox whose token expired during an outage.
	if strings.Contains(hostTOML, "ttl_secs") {
		t.Fatalf("sandbox tokens must have no lifetime:\n%s", hostTOML)
	}
	desktopTOML := renderLocalGatewayTOML(paths, localDockerEnv{SocketPath: "/Users/dev/.docker/run/docker.sock", DockerDesktop: true})
	if !strings.Contains(desktopTOML, `supervisor_network_mode = "bridge"`) || !strings.Contains(desktopTOML, `grpc_endpoint = "https://host.docker.internal:17672"`) {
		t.Fatalf("unexpected Docker Desktop TOML:\n%s", desktopTOML)
	}
}

func TestLocalSandboxPKIRegeneratesOnCorruptedKeys(t *testing.T) {
	root := t.TempDir()
	pki := filepath.Join(root, "pki")
	paths := localSandboxPaths{
		PKIDir:        pki,
		CACert:        filepath.Join(pki, "ca.crt"),
		CAKey:         filepath.Join(pki, "ca.key"),
		ServerCert:    filepath.Join(pki, "server", "tls.crt"),
		ServerKey:     filepath.Join(pki, "server", "tls.key"),
		ClientCert:    filepath.Join(pki, "client", "tls.crt"),
		ClientKey:     filepath.Join(pki, "client", "tls.key"),
		JWTSigningKey: filepath.Join(pki, "jwt", "signing.pem"),
		JWTPublicKey:  filepath.Join(pki, "jwt", "public.pem"),
		JWTKid:        filepath.Join(pki, "jwt", "kid"),
	}
	if _, err := ensureLocalSandboxPKI(paths); err != nil {
		t.Fatal(err)
	}
	// Corrupt server private key (non-empty invalid PEM): must fail validation and regenerate.
	if err := os.WriteFile(paths.ServerKey, []byte("corrupted-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if localSandboxPKIValid(paths) {
		t.Fatal("expected corrupted server TLS key to fail PKI validation")
	}
	changed, err := ensureLocalSandboxPKI(paths)
	if err != nil || !changed {
		t.Fatalf("expected PKI repair after key corruption: changed=%v err=%v", changed, err)
	}
	// Corrupt JWT signing key: must also fail validation.
	if err := os.WriteFile(paths.JWTSigningKey, []byte("not-a-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if localSandboxPKIValid(paths) {
		t.Fatal("expected corrupted JWT key to fail PKI validation")
	}
}

func TestVerifyOwnedPrivateDirRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix ownership checks not applicable on windows")
	}
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verifyOwnedPrivateDir(realDir); err != nil {
		t.Fatalf("expected owned dir to pass: %v", err)
	}
	link := filepath.Join(tmp, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	if err := verifyOwnedPrivateDir(link); err == nil {
		t.Fatal("expected symlink to be rejected")
	}
}

func TestResolveSidecarAllowedIPsDockerDesktopBridge(t *testing.T) {
	got, err := resolveSidecarAllowedIPsWithBridge("", defaultSandboxSidecarHost, []string{"192.168.65.254/32"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "127.0.0.1/32" || got[1] != "192.168.65.254/32" {
		t.Fatalf("expected loopback + desktop bridge /32 CIDRs, got %v", got)
	}
	gotHost, err := resolveSidecarAllowedIPsWithBridge("127.0.0.1", defaultSandboxSidecarHost, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotHost) != 1 || gotHost[0] != "127.0.0.1/32" {
		t.Fatalf("expected only 127.0.0.1/32 outside Docker Desktop, got %v", gotHost)
	}
}

func TestSandboxSessionEnvForOMP(t *testing.T) {
	env := sandboxSessionEnv(sandboxAgents["omp"], nil)
	if env["PI_REQUEST_COMPRESSION"] != "0" {
		t.Fatalf("expected PI_REQUEST_COMPRESSION=0 for omp, got %q", env["PI_REQUEST_COMPRESSION"])
	}
	if env["OMP_SKIP_SETUP"] != "1" {
		t.Fatalf("expected OMP_SKIP_SETUP=1 for omp, got %q", env["OMP_SKIP_SETUP"])
	}
}
