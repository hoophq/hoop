package cmd

import (
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

func TestUpsertGatewayTOMLIdempotentAndPreservesExisting(t *testing.T) {
	initial := `[openshell]
version = 2

[openshell.gateway]
compute_driver = "docker"

[[openshell.supervisor.middleware]]
name = "existing-mw"
grpc_endpoint = "https://other.internal:50051"
`

	// First upsert adds hoop-guard alongside existing-mw.
	out1, err := upsertGatewayTOML([]byte(initial), openShellInitSpec{
		Name:          "hoop-guard",
		Endpoint:      "https://hoop.internal:50051",
		TLSCAPath:     "/etc/openshell/hoop-ca.pem",
		Audience:      "urn:openshell:extension:middleware:hoop-guard",
		ComputeDriver: "podman", // must not overwrite existing docker
	})
	if err != nil {
		t.Fatalf("first upsert failed: %v", err)
	}
	s1 := string(out1)
	if !strings.Contains(s1, `name = "existing-mw"`) || !strings.Contains(s1, `name = "hoop-guard"`) {
		t.Fatalf("expected both middlewares preserved:\n%s", s1)
	}
	if !strings.Contains(s1, `compute_driver = "docker"`) {
		t.Fatalf("existing compute_driver must be preserved:\n%s", s1)
	}
	if strings.Contains(s1, "allow_insecure_transport") {
		t.Fatalf("secure mode must not set allow_insecure_transport:\n%s", s1)
	}

	// Second upsert updates hoop-guard in place without duplicating it.
	out2, err := upsertGatewayTOML(out1, openShellInitSpec{
		Name:          "hoop-guard",
		Endpoint:      "http://172.17.0.1:50051",
		AllowInsecure: true,
	})
	if err != nil {
		t.Fatalf("second upsert failed: %v", err)
	}

	var parsed struct {
		OpenShell struct {
			Version    int `toml:"version"`
			Supervisor struct {
				Middleware []map[string]any `toml:"middleware"`
			} `toml:"supervisor"`
		} `toml:"openshell"`
	}
	if err := toml.Unmarshal(out2, &parsed); err != nil {
		t.Fatalf("decode updated TOML: %v", err)
	}
	if parsed.OpenShell.Version != 2 {
		t.Fatalf("expected version 2, got %d", parsed.OpenShell.Version)
	}
	if len(parsed.OpenShell.Supervisor.Middleware) != 2 {
		t.Fatalf("expected exactly 2 middleware entries (idempotent update), got %d", len(parsed.OpenShell.Supervisor.Middleware))
	}
	if got := parsed.OpenShell.Supervisor.Middleware[1]["grpc_endpoint"]; got != "http://172.17.0.1:50051" {
		t.Fatalf("expected updated endpoint, got %v", got)
	}
	if got := parsed.OpenShell.Supervisor.Middleware[1]["allow_insecure_transport"]; got != true {
		t.Fatalf("expected allow_insecure_transport=true, got %v", got)
	}
}

func TestUpsertGatewayTOMLPreservesPrivateTLSCAOnRerun(t *testing.T) {
	out1, err := upsertGatewayTOML(nil, openShellInitSpec{
		Name:      "hoop-guard",
		Endpoint:  "https://hoop.internal:50051",
		TLSCAPath: "/etc/openshell/private-ca.pem",
		Audience:  "urn:openshell:extension:middleware:hoop-guard",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Rerunning in secure mode without --tls-ca must preserve existing tls_ca_cert_path.
	out2, err := upsertGatewayTOML(out1, openShellInitSpec{
		Name:     "hoop-guard",
		Endpoint: "https://hoop-v2.internal:50051",
		Audience: "urn:openshell:extension:middleware:hoop-guard",
	})
	if err != nil {
		t.Fatal(err)
	}
	s2 := string(out2)
	if !strings.Contains(s2, `tls_ca_cert_path = "/etc/openshell/private-ca.pem"`) {
		t.Fatalf("expected tls_ca_cert_path preserved across rerun:\n%s", s2)
	}
	if !strings.Contains(s2, `grpc_endpoint = "https://hoop-v2.internal:50051"`) {
		t.Fatalf("expected endpoint updated:\n%s", s2)
	}
}

func TestRenderStarterSandboxPolicyEscapesYAML(t *testing.T) {
	mwName := "hoop: guard \"v1\"\nnext"
	profName := "prod: strict #1"
	out := renderStarterSandboxPolicy(mwName, profName)

	var parsed struct {
		Version            int `yaml:"version"`
		NetworkMiddlewares map[string]struct {
			Middleware string            `yaml:"middleware"`
			OnError    string            `yaml:"on_error"`
			Config     map[string]string `yaml:"config"`
		} `yaml:"network_middlewares"`
	}
	if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("generated starter policy is not valid YAML: %v\n%s", err, out)
	}
	dlp := parsed.NetworkMiddlewares["hoop-dlp"]
	if dlp.Middleware != mwName || dlp.Config["profile"] != profName || dlp.OnError != "fail_closed" {
		t.Fatalf("unexpected parsed policy: %+v\n%s", dlp, out)
	}
}
