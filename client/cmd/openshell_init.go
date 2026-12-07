package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/hoophq/hoop-openshell/server"
	"github.com/spf13/cobra"
)

var (
	osInitGatewayConfig string
	osInitEndpoint      string
	osInitName          string
	osInitProfile       string
	osInitPolicyOut     string
	osInitAllowInsecure bool
	osInitTLSCAPath     string
	osInitAudience      string
	osInitComputeDriver string
	osInitForce         bool
	osInitDryRun        bool
)

var openshellCmd = &cobra.Command{
	Use:   "openshell",
	Short: "Configure NVIDIA OpenShell integration with Hoop",
}

var openshellInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Configure Hoop in OpenShell gateway.toml and write a starter policy",
	Long: `Detects your OpenShell gateway.toml, upserts the supervisor middleware
registration for Hoop (schema v2), and writes a starter sandbox-policy.yaml.`,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		gwPath := strings.TrimSpace(osInitGatewayConfig)
		if gwPath == "" {
			gwPath = detectOpenShellGatewayTOML()
		}

		endpoint := strings.TrimSpace(osInitEndpoint)
		if endpoint == "" {
			scheme := "https"
			if osInitAllowInsecure {
				scheme = "http"
			}
			endpoint = fmt.Sprintf("%s://%s:50051", scheme, server.DetectDockerIP())
		}

		var existing []byte
		if raw, err := os.ReadFile(gwPath); err == nil {
			existing = raw
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("read %s: %w", gwPath, err)
		}

		updatedTOML, err := upsertGatewayTOML(existing, openShellInitSpec{
			Name:          osInitName,
			Endpoint:      endpoint,
			AllowInsecure: osInitAllowInsecure,
			TLSCAPath:     osInitTLSCAPath,
			Audience:      osInitAudience,
			ComputeDriver: osInitComputeDriver,
		})
		if err != nil {
			return err
		}

		policyYAML := renderStarterSandboxPolicy(osInitName, osInitProfile)

		if osInitDryRun {
			fmt.Fprintf(cmd.OutOrStdout(), "# %s\n%s\n", gwPath, updatedTOML)
			if osInitPolicyOut != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "# %s\n%s", osInitPolicyOut, policyYAML)
			}
			return nil
		}

		if err := os.MkdirAll(filepath.Dir(gwPath), 0o700); err != nil {
			return fmt.Errorf("create directory for %s: %w", gwPath, err)
		}
		if err := os.WriteFile(gwPath, updatedTOML, 0o600); err != nil {
			return fmt.Errorf("write %s: %w", gwPath, err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Updated OpenShell gateway config: %s (middleware %q -> %s)\n", gwPath, osInitName, endpoint)

		if osInitPolicyOut != "" {
			if _, err := os.Stat(osInitPolicyOut); err == nil && !osInitForce {
				fmt.Fprintf(cmd.OutOrStdout(), "Kept existing sandbox policy: %s (pass --force to overwrite)\n", osInitPolicyOut)
			} else {
				if dir := filepath.Dir(osInitPolicyOut); dir != "." && dir != "" {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						return fmt.Errorf("create directory for %s: %w", osInitPolicyOut, err)
					}
				}
				if err := os.WriteFile(osInitPolicyOut, []byte(policyYAML), 0o644); err != nil {
					return fmt.Errorf("write %s: %w", osInitPolicyOut, err)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Wrote starter sandbox policy: %s\n", osInitPolicyOut)
			}
		}

		fmt.Fprintf(cmd.OutOrStdout(), "\nNext steps:\n")
		if osInitAllowInsecure {
			fmt.Fprintf(cmd.OutOrStdout(), "  1. Start Hoop middleware:  hoop start openshell --listen 0.0.0.0:50051 --allow-insecure\n")
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "  1. Start Hoop middleware:  hoop start openshell --listen 0.0.0.0:50051 --tls-cert <cert> --tls-key <key> --gateway-id <id> --discovery-url <url>\n")
		}
		if runtime.GOOS == "darwin" {
			fmt.Fprintf(cmd.OutOrStdout(), "  2. Restart OpenShell:      brew services restart openshell\n")
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "  2. Restart OpenShell:      systemctl --user restart openshell-gateway\n")
		}
		fmt.Fprintf(cmd.OutOrStdout(), "  3. Verify discovery:       openshell gateway info\n")
		if osInitPolicyOut != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "  4. Attach to a sandbox:    openshell policy set <sandbox> --policy %s --wait\n", osInitPolicyOut)
		}
		return nil
	},
}

type openShellInitSpec struct {
	Name          string
	Endpoint      string
	AllowInsecure bool
	TLSCAPath     string
	Audience      string
	ComputeDriver string
}

func detectOpenShellGatewayTOML() string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return "gateway.toml"
	}
	snapPath := filepath.Join(home, "snap", "openshell", "common", ".config", "openshell", "gateway.toml")
	if _, err := os.Stat(filepath.Dir(snapPath)); err == nil {
		return snapPath
	}
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}
	return filepath.Join(xdg, "openshell", "gateway.toml")
}

func upsertGatewayTOML(existing []byte, spec openShellInitSpec) ([]byte, error) {
	if strings.TrimSpace(spec.Name) == "" {
		return nil, fmt.Errorf("middleware name cannot be empty")
	}
	if strings.TrimSpace(spec.Endpoint) == "" {
		return nil, fmt.Errorf("endpoint cannot be empty")
	}

	root := make(map[string]any)
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := toml.Unmarshal(existing, &root); err != nil {
			return nil, fmt.Errorf("parse existing gateway.toml: %w", err)
		}
	}

	osTable := ensureTable(root, "openshell")
	osTable["version"] = int64(2)

	if spec.ComputeDriver != "" {
		gwTable := ensureTable(osTable, "gateway")
		if _, set := gwTable["compute_driver"]; !set {
			gwTable["compute_driver"] = spec.ComputeDriver
		}
	}

	supTable := ensureTable(osTable, "supervisor")

	var list []map[string]any
	if raw, ok := supTable["middleware"]; ok {
		switch typed := raw.(type) {
		case []map[string]any:
			list = typed
		case []any:
			for _, item := range typed {
				if m, ok := item.(map[string]any); ok {
					list = append(list, m)
				}
			}
		}
	}

	var target map[string]any
	for _, m := range list {
		if name, _ := m["name"].(string); name == spec.Name {
			target = m
			break
		}
	}
	if target == nil {
		target = make(map[string]any)
		list = append(list, target)
	}

	target["name"] = spec.Name
	target["grpc_endpoint"] = spec.Endpoint
	target["max_payload_bytes"] = int64(4194304)
	target["timeout"] = "2s"
	target["binding_policy"] = "exact"
	target["bindings"] = []string{
		"http_request_pre_credentials",
		"http_response_pre_return",
		"websocket_message_pre_credentials",
	}
	if spec.AllowInsecure {
		target["allow_insecure_transport"] = true
		delete(target, "tls_ca_cert_path")
		delete(target, "audience")
	} else {
		delete(target, "allow_insecure_transport")
		if spec.TLSCAPath != "" {
			target["tls_ca_cert_path"] = spec.TLSCAPath
		}
		if spec.Audience != "" {
			target["audience"] = spec.Audience
		}
	}
	supTable["middleware"] = list

	var out bytes.Buffer
	if err := toml.NewEncoder(&out).Encode(root); err != nil {
		return nil, fmt.Errorf("encode gateway.toml: %w", err)
	}
	return out.Bytes(), nil
}

func ensureTable(parent map[string]any, key string) map[string]any {
	if existing, ok := parent[key]; ok {
		if m, ok := existing.(map[string]any); ok {
			return m
		}
	}
	m := make(map[string]any)
	parent[key] = m
	return m
}

func yamlScalar(s string) string {
	return strconv.Quote(s)
}

func renderStarterSandboxPolicy(mwName, profileName string) string {
	if mwName == "" {
		mwName = "hoop-guard"
	}
	if profileName == "" {
		profileName = "llm-dlp"
	}
	return fmt.Sprintf(`version: 1

filesystem_policy:
  include_workdir: true
  read_only:
    - /usr
    - /lib
    - /lib64
    - /bin
    - /etc/ssl
    - /etc/ca-certificates
  read_write:
    - /workspace
    - /tmp

network_middlewares:
  hoop-dlp:
    middleware: %s
    order: 10
    on_error: fail_closed
    config:
      profile: %s
    endpoints:
      include:
        - "api.anthropic.com"
        - "api.openai.com"
        - "chatgpt.com"
        - "openrouter.ai"
        - "*-aiplatform.googleapis.com"
        - "generativelanguage.googleapis.com"
`, yamlScalar(mwName), yamlScalar(profileName))
}

func init() {
	f := openshellInitCmd.Flags()
	f.StringVar(&osInitGatewayConfig, "gateway-config", "", "path to OpenShell gateway.toml (auto-detected when empty)")
	f.StringVar(&osInitEndpoint, "endpoint", "", "Hoop middleware gRPC endpoint URL (auto-detected when empty)")
	f.StringVar(&osInitName, "name", "hoop-guard", "OpenShell middleware registration name")
	f.StringVar(&osInitProfile, "profile", "llm-dlp", "Hoop profile name to reference in starter sandbox-policy.yaml")
	f.StringVar(&osInitPolicyOut, "policy-out", "sandbox-policy.yaml", "path to write starter sandbox policy (empty skips)")
	f.BoolVar(&osInitAllowInsecure, "allow-insecure", false, "configure plaintext/unauthenticated middleware transport (local dev only)")
	f.StringVar(&osInitTLSCAPath, "tls-ca", "", "private CA PEM path for gateway TLS verification")
	f.StringVar(&osInitAudience, "audience", "urn:openshell:extension:middleware:hoop-guard", "expected JWT audience in secure mode")
	f.StringVar(&osInitComputeDriver, "compute-driver", "", "optional compute_driver to set under [openshell.gateway] when unset")
	f.BoolVar(&osInitForce, "force", false, "overwrite existing sandbox-policy.yaml")
	f.BoolVar(&osInitDryRun, "dry-run", false, "print generated configs to stdout without writing files")

	openshellCmd.AddCommand(openshellInitCmd)
	rootCmd.AddCommand(openshellCmd)
}
