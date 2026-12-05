package cmd

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"gopkg.in/yaml.v3"
)

//go:embed claude-policy.yaml
var defaultClaudeSandboxPolicy string

func loadClaudeSandboxPolicy(path string) (*openshell.SandboxPolicy, error) {
	const maxPolicySize = 64 << 10
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		// A dangling override link is an error, not a missing override.
		if _, linkErr := os.Lstat(path); errors.Is(linkErr, os.ErrNotExist) {
			return decodeClaudeSandboxPolicy(strings.NewReader(defaultClaudeSandboxPolicy))
		}
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxPolicySize {
		return nil, errors.New("expected a regular policy file of at most 64 KiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return decodeClaudeSandboxPolicy(io.LimitReader(file, maxPolicySize))
}

// Decode only the Claude pack's authored schema. Unsupported fields must not
// disappear when converting the policy to the SDK's wire types.
func decodeClaudeSandboxPolicy(r io.Reader) (*openshell.SandboxPolicy, error) {
	var doc struct {
		Version    uint32 `yaml:"version"`
		Filesystem struct {
			IncludeWorkdir bool     `yaml:"include_workdir"`
			ReadOnly       []string `yaml:"read_only"`
			ReadWrite      []string `yaml:"read_write"`
		} `yaml:"filesystem_policy"`
		Landlock struct {
			Compatibility string `yaml:"compatibility"`
		} `yaml:"landlock"`
		Middleware map[string]struct {
			Service   string            `yaml:"middleware"`
			OnError   string            `yaml:"on_error"`
			Order     int32             `yaml:"order"`
			Config    map[string]string `yaml:"config"`
			Endpoints struct {
				Include []string `yaml:"include"`
				Exclude []string `yaml:"exclude"`
			} `yaml:"endpoints"`
		} `yaml:"network_middlewares"`
	}
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil || dec.Decode(new(yaml.Node)) != io.EOF {
		return nil, errors.New("expected one Claude sandbox policy from the hoop-openshell pack")
	}
	policy := &openshell.SandboxPolicy{
		Version: doc.Version,
		Filesystem: &openshell.FilesystemPolicy{
			IncludeWorkdir: doc.Filesystem.IncludeWorkdir,
			ReadOnly:       doc.Filesystem.ReadOnly,
			ReadWrite:      doc.Filesystem.ReadWrite,
		},
		Landlock:           &openshell.LandlockPolicy{Compatibility: doc.Landlock.Compatibility},
		NetworkMiddlewares: make(map[string]types.NetworkMiddlewareConfig, len(doc.Middleware)),
	}
	for name, mw := range doc.Middleware {
		config := make(map[string]any, len(mw.Config))
		for key, value := range mw.Config {
			config[key] = value
		}
		policy.NetworkMiddlewares[name] = types.NetworkMiddlewareConfig{
			Name: name, Middleware: mw.Service, Config: config, OnError: mw.OnError, Order: mw.Order,
			Endpoints: &types.MiddlewareEndpointSelector{Include: mw.Endpoints.Include, Exclude: mw.Endpoints.Exclude},
		}
	}
	if err := checkClaudePolicyBase(policy, false); err != nil {
		return nil, err
	}
	return policy, nil
}

var claudeProviderHosts = [...]string{"api.anthropic.com", "platform.claude.com"}

func checkClaudePolicyBase(policy *openshell.SandboxPolicy, effective bool) error {
	if policy == nil || policy.Version != 1 || policy.Process != nil || policy.CedarPolicy != nil ||
		len(policy.EndpointSettings) != 0 || len(policy.ProviderCredentialRules) != 0 {
		return errors.New("unexpected fields in the Claude policy")
	}
	readOnly := []string{"/bin", "/etc/ca-certificates", "/etc/ssl", "/lib", "/lib64", "/usr"}
	readWrite := []string{"/tmp", "/workspace"}
	if effective {
		// OpenShell adds these isolated Linux paths to the authored policy.
		readOnly = []string{"/bin", "/dev/urandom", "/etc", "/etc/ca-certificates", "/etc/ssl", "/lib", "/lib64", "/proc", "/usr", "/var/log"}
		readWrite = []string{"/dev/null", "/tmp", "/workspace"}
	}
	fs := policy.Filesystem
	if fs == nil || fs.IncludeWorkdir || policy.Landlock == nil || policy.Landlock.Compatibility != "hard_requirement" ||
		!sandboxPolicyPathsEqual(fs.ReadOnly, readOnly) || !sandboxPolicyPathsEqual(fs.ReadWrite, readWrite) {
		return errors.New("filesystem policy does not match the isolated Claude workspace")
	}
	mw := policy.NetworkMiddlewares["hoop-dlp"]
	if len(policy.NetworkMiddlewares) != 1 || mw.Middleware != "hoop-guard" || mw.OnError != "fail_closed" ||
		len(mw.Config) != 1 || mw.Config["profile"] != "llm-dlp" || mw.Endpoints == nil || len(mw.Endpoints.Exclude) != 0 ||
		!sandboxPolicyPathsEqual(mw.Endpoints.Include, claudeProviderHosts[:]) {
		return errors.New("policy does not require Hoop inspection for Anthropic")
	}
	return nil
}

func sandboxPolicyPathsEqual(got, sorted []string) bool {
	slices.Sort(got)
	return slices.Equal(got, sorted)
}

func checkClaudeSandboxPolicy(config *openshell.SandboxConfig, applied uint32, routes []sandboxListenerRoute) error {
	if config == nil || config.PolicySource != openshell.PolicySourceSandbox || applied == 0 || config.PolicyVersion != applied {
		return errors.New("OpenShell did not report the applied sandbox policy")
	}
	if err := checkClaudePolicyBase(config.Policy, true); err != nil {
		return err
	}
	if len(config.Policy.NetworkPolicies) != 1+len(routes) {
		return errors.New("unexpected network policy rules in the effective Claude policy")
	}
	expectedRoutes := make(map[string]sandboxListenerRoute, len(routes))
	for _, r := range routes {
		expectedRoutes[r.RuleName] = r
	}
	providerCount := 0
	matchedRoutes := 0
	for key, rule := range config.Policy.NetworkPolicies {
		if strings.HasPrefix(key, "_provider_") {
			providerCount++
			if len(rule.Endpoints) != len(claudeProviderHosts) {
				return errors.New("expected only Anthropic provider endpoints")
			}
			seen := 0
			for _, ep := range rule.Endpoints {
				host := slices.Index(claudeProviderHosts[:], ep.Host)
				if host < 0 || seen&(1<<host) != 0 || !isInspectedClaudeEndpoint(ep) {
					return fmt.Errorf("unexpected Anthropic endpoint policy for %q", ep.Host)
				}
				seen |= 1 << host
			}
			continue
		}
		route, ok := expectedRoutes[key]
		if !ok {
			return fmt.Errorf("unexpected network policy rule %q", key)
		}
		if !isExpectedSidecarListenerRule(rule, route) {
			return fmt.Errorf("effective policy for Sidecar listener %q does not match the Sidecar config", route.Name)
		}
		matchedRoutes++
	}
	if providerCount != 1 {
		return errors.New("expected one Anthropic provider network rule")
	}
	if matchedRoutes != len(routes) {
		return errors.New("not all Sidecar listener routes were applied in the effective policy")
	}
	return nil
}

func isExpectedSidecarListenerRule(rule types.NetworkPolicyRule, route sandboxListenerRoute) bool {
	if len(rule.Endpoints) != 1 || len(rule.Binaries) != len(route.Binaries) {
		return false
	}
	gotBins := make([]string, len(rule.Binaries))
	for i, b := range rule.Binaries {
		gotBins[i] = b.Path
	}
	wantBins := slices.Clone(route.Binaries)
	slices.Sort(gotBins)
	slices.Sort(wantBins)
	if !slices.Equal(gotBins, wantBins) {
		return false
	}
	ep := rule.Endpoints[0]
	if ep.Host != route.Host || ep.Port != route.Port ||
		(len(ep.Ports) != 0 && !slices.Equal(ep.Ports, []uint32{route.Port})) ||
		ep.Protocol != "tcp" || ep.TLS != types.NetworkTLSModeSkip {
		return false
	}
	gotIPs := slices.Clone(ep.AllowedIPs)
	wantIPs := slices.Clone(route.AllowedIPs)
	slices.Sort(gotIPs)
	slices.Sort(wantIPs)
	if !slices.Equal(gotIPs, wantIPs) {
		return false
	}
	// Clear only the exact checked fields; refuse any unexpected field.
	ep.Host, ep.Port, ep.Ports, ep.Protocol, ep.TLS, ep.AllowedIPs = "", 0, nil, "", 0, nil
	return reflect.ValueOf(ep).IsZero()
}

func isInspectedClaudeEndpoint(ep types.PolicyNetworkEndpoint) bool {
	if ep.Port != 443 || (len(ep.Ports) != 0 && !slices.Equal(ep.Ports, []uint32{443})) ||
		ep.Protocol != "rest" || ep.TLS != types.NetworkTLSModeUnspecified ||
		ep.Access != types.NetworkAccessPresetReadWrite || ep.Enforcement != types.NetworkEnforcementModeEnforce {
		return false
	}
	// Only these settings and OpenShell's credential provenance are expected.
	// Refuse any other setting, including ones added by a future SDK version.
	ep.Host, ep.Port, ep.Ports, ep.Protocol = "", 0, nil, ""
	ep.Access, ep.Enforcement, ep.ProviderCredentialed = 0, 0, false
	return reflect.ValueOf(ep).IsZero()
}
