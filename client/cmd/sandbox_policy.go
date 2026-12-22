package cmd

import (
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

func loadSandboxPolicy(agent sandboxAgentSpec, path string) (*openshell.SandboxPolicy, error) {
	const maxPolicySize = 64 << 10
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		// A dangling override link is an error, not a missing override.
		if _, linkErr := os.Lstat(path); errors.Is(linkErr, os.ErrNotExist) {
			return decodeSandboxPolicy(agent, strings.NewReader(agent.DefaultPolicy))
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
	return decodeSandboxPolicy(agent, io.LimitReader(file, maxPolicySize))
}

// Decode only the agent pack's authored schema. Unsupported fields must not
// disappear when converting the policy to the SDK's wire types.
func decodeSandboxPolicy(agent sandboxAgentSpec, r io.Reader) (*openshell.SandboxPolicy, error) {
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
		return nil, fmt.Errorf("expected one valid %s sandbox policy", agent.DisplayName)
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
	if err := checkSandboxPolicyBase(agent, policy, false); err != nil {
		return nil, err
	}
	return policy, nil
}

// sandboxDLPProfile is the middleware profile every agent policy sends model
// traffic to. A host profiles file must define it.
const sandboxDLPProfile = "llm-dlp"

func checkSandboxPolicyBase(agent sandboxAgentSpec, policy *openshell.SandboxPolicy, effective bool) error {
	if policy == nil || policy.Version != 1 || policy.Process != nil || policy.CedarPolicy != nil ||
		len(policy.EndpointSettings) != 0 || len(policy.ProviderCredentialRules) != 0 {
		return fmt.Errorf("unexpected fields in the %s policy", agent.DisplayName)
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
		return fmt.Errorf("filesystem policy does not match the isolated %s workspace", agent.DisplayName)
	}
	mw := policy.NetworkMiddlewares["hoop-dlp"]
	if len(policy.NetworkMiddlewares) != 1 || mw.Middleware != "hoop-guard" || mw.OnError != "fail_closed" ||
		len(mw.Config) != 1 || mw.Config["profile"] != sandboxDLPProfile || mw.Endpoints == nil || len(mw.Endpoints.Exclude) != 0 ||
		!sandboxPolicyPathsEqual(mw.Endpoints.Include, agent.AllowedHosts) {
		return fmt.Errorf("policy does not require Hoop inspection for all %s model providers", agent.DisplayName)
	}
	return nil
}

func sandboxPolicyPathsEqual(got, want []string) bool {
	gotCopy := slices.Clone(got)
	wantCopy := slices.Clone(want)
	slices.Sort(gotCopy)
	slices.Sort(wantCopy)
	return slices.Equal(gotCopy, wantCopy)
}

// sandboxPolicyExpectation lists what a sandbox policy may hold beyond the
// agent's base policy. Anything else in the effective policy refuses the
// start.
type sandboxPolicyExpectation struct {
	ModelProviders int
	Routes         []sandboxListenerRoute
	GitHub         bool
	Registries     bool
	// RepoRead expects the credential-free clone rule of Repo.
	RepoRead bool
	// Resources are the sidecar listeners the host published, read from
	// their provider profiles.
	Resources []types.ProviderProfile
	Repo      *sandboxRepo
}

func checkSandboxPolicy(agent sandboxAgentSpec, config *openshell.SandboxConfig, applied uint32, expectedProviders int, routes []sandboxListenerRoute) error {
	return checkSandboxPolicyWith(agent, config, applied, sandboxPolicyExpectation{ModelProviders: expectedProviders, Routes: routes})
}

func checkSandboxPolicyWith(agent sandboxAgentSpec, config *openshell.SandboxConfig, applied uint32, want sandboxPolicyExpectation) error {
	if config == nil || config.PolicySource != openshell.PolicySourceSandbox || applied == 0 || config.PolicyVersion != applied {
		return errors.New("OpenShell did not report the applied sandbox policy")
	}
	if want.ModelProviders < 1 || want.ModelProviders > agent.MaxProviders {
		return fmt.Errorf("expected between 1 and %d provider rules for %s", agent.MaxProviders, agent.DisplayName)
	}
	if err := checkSandboxPolicyBase(agent, config.Policy, true); err != nil {
		return err
	}
	expectedRoutes := make(map[string]sandboxListenerRoute, len(want.Routes))
	for _, r := range want.Routes {
		expectedRoutes[r.RuleName] = r
	}
	pushRules := 0
	if want.GitHub && want.Repo != nil {
		pushRules = 1
	}
	providerCount, githubCount, matchedRoutes, pushCount, registryCount, readCount := 0, 0, 0, 0, 0, 0
	resourcesLeft := slices.Clone(want.Resources)
	seenHosts := make(map[string]bool, len(agent.AllowedHosts))
	for key, rule := range config.Policy.NetworkPolicies {
		if strings.HasPrefix(key, "_provider_") {
			if len(rule.Endpoints) == 0 {
				return fmt.Errorf("provider rule %q has no endpoints", key)
			}
			switch {
			case want.GitHub && isGitHubProviderRule(rule):
				githubCount++
			case len(want.Resources) > 0 && isSandboxResourceRule(rule):
				i := slices.IndexFunc(resourcesLeft, func(p types.ProviderProfile) bool { return sandboxResourceRuleMatches(rule, p) })
				if i < 0 {
					return fmt.Errorf("effective policy for resource rule %q does not match a resource the host published", key)
				}
				resourcesLeft = slices.Delete(resourcesLeft, i, i+1)
			default:
				for _, ep := range rule.Endpoints {
					if !slices.Contains(agent.AllowedHosts, ep.Host) || !isInspectedProviderEndpoint(ep) {
						return fmt.Errorf("unexpected %s provider endpoint policy for %q", agent.DisplayName, ep.Host)
					}
					seenHosts[ep.Host] = true
				}
				providerCount++
			}
			continue
		}
		if key == sandboxPushRuleName && pushRules == 1 {
			if !sandboxPushRuleMatches(rule, sandboxRepoPushRule(want.Repo)) {
				return errors.New("effective policy for git push does not match the repository")
			}
			pushCount++
			continue
		}
		if key == sandboxRepoReadRule && want.RepoRead && want.Repo != nil {
			if !sandboxPushRuleMatches(rule, sandboxRepoReadOnlyRule(want.Repo)) {
				return errors.New("effective policy for cloning the repository does not match")
			}
			readCount++
			continue
		}
		if key == sandboxRegistryRule && want.Registries {
			if !sandboxPushRuleMatches(rule, sandboxPackageRegistryRule()) {
				return errors.New("effective policy for the package registries does not match")
			}
			registryCount++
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
	if providerCount != want.ModelProviders {
		return fmt.Errorf("expected %d provider network rule(s) for %s, got %d", want.ModelProviders, agent.DisplayName, providerCount)
	}
	if want.GitHub && githubCount != 1 {
		return errors.New("effective policy has no GitHub provider rule")
	}
	if len(resourcesLeft) != 0 {
		return fmt.Errorf("expected %d resource rule(s), got %d", len(want.Resources), len(want.Resources)-len(resourcesLeft))
	}
	if want.RepoRead && want.Repo != nil && readCount != 1 {
		return errors.New("effective policy has no clone rule for the repository")
	}
	if want.Registries && registryCount != 1 {
		return errors.New("effective policy has no package registry rule")
	}
	if pushCount != pushRules {
		return errors.New("effective policy has no git push rule for the repository")
	}
	if agent.RequireAllHosts && len(seenHosts) != len(agent.AllowedHosts) {
		return fmt.Errorf("effective policy does not cover all required %s provider endpoints", agent.DisplayName)
	}
	if matchedRoutes != len(want.Routes) {
		return errors.New("not all Sidecar listener routes were applied in the effective policy")
	}
	return nil
}

func isGitHubProviderRule(rule types.NetworkPolicyRule) bool {
	for _, ep := range rule.Endpoints {
		if (ep.Host != "github.com" && ep.Host != "api.github.com") || ep.Port != 443 || ep.Protocol != "rest" || len(ep.AllowedIPs) != 0 {
			return false
		}
	}
	return true
}

// isSandboxResourceRule accepts a sidecar listener published by
// `hoop sandbox host init`: plain TCP to the host's loopback only.
func isSandboxResourceRule(rule types.NetworkPolicyRule) bool {
	if len(rule.Endpoints) != 1 || len(rule.Binaries) == 0 {
		return false
	}
	ep := rule.Endpoints[0]
	if ep.Host != sandboxResourceHost || ep.Protocol != "tcp" || len(ep.AllowedIPs) == 0 || len(ep.Rules) != 0 {
		return false
	}
	for _, cidr := range ep.AllowedIPs {
		if cidr != "127.0.0.1/32" {
			return false
		}
	}
	return true
}

// sandboxResourceRuleMatches holds the rule to the port and binaries of the
// resource profile: a wider rule must not pass as the published resource.
func sandboxResourceRuleMatches(rule types.NetworkPolicyRule, p types.ProviderProfile) bool {
	if len(p.Endpoints) != 1 || rule.Endpoints[0].Port != p.Endpoints[0].Port {
		return false
	}
	var got, want []string
	for _, b := range rule.Binaries {
		got = append(got, b.Path)
	}
	for _, b := range p.Binaries {
		want = append(want, b.Path)
	}
	slices.Sort(got)
	slices.Sort(want)
	return slices.Equal(got, want)
}

func sandboxPushRuleMatches(got, want types.NetworkPolicyRule) bool {
	bins := func(r types.NetworkPolicyRule) []string {
		var out []string
		for _, b := range r.Binaries {
			out = append(out, b.Path)
		}
		slices.Sort(out)
		return out
	}
	eps := func(r types.NetworkPolicyRule) []string {
		var out []string
		for _, ep := range r.Endpoints {
			if !onlySandboxEndpointFields(ep) {
				return []string{"unexpected"}
			}
			endpoint := fmt.Sprintf("%s:%d%s/%s %d", ep.Host, ep.Port, ep.Path, ep.Protocol, ep.GraphqlMaxBodyBytes)
			out = append(out, endpoint)
			for _, rule := range ep.Rules {
				a := rule.Allow
				if a == nil || a.Command != "" || len(a.Query) != 0 || len(a.Params) != 0 {
					return []string{"unexpected"}
				}
				fields := slices.Clone(a.Fields)
				slices.Sort(fields)
				out = append(out, fmt.Sprintf("%s %q %q %q %q %q", endpoint, a.Method, a.Path, a.OperationType, a.OperationName, fields))
			}
			for _, d := range ep.DenyRules {
				if d.Command != "" || d.OperationType != "" || d.OperationName != "" || len(d.Fields) != 0 || len(d.Query) != 0 || len(d.Params) != 0 {
					return []string{"unexpected"}
				}
				out = append(out, fmt.Sprintf("%s deny %q %q", endpoint, d.Method, d.Path))
			}
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(bins(got), bins(want)) && slices.Equal(eps(got), eps(want))
}

// onlySandboxEndpointFields says whether ep enforces its rules and sets no
// field that sandboxPushRuleMatches does not compare.
func onlySandboxEndpointFields(ep types.PolicyNetworkEndpoint) bool {
	if ep.Enforcement != types.NetworkEnforcementModeEnforce || (len(ep.Ports) != 0 && !slices.Equal(ep.Ports, []uint32{ep.Port})) ||
		len(ep.AllowedIPs) != 0 || len(ep.GraphqlPersistedQueries) != 0 {
		return false
	}
	ep.Host, ep.Port, ep.Path, ep.Protocol, ep.GraphqlMaxBodyBytes, ep.Rules, ep.DenyRules = "", 0, "", "", 0, nil, nil
	ep.Enforcement, ep.Ports, ep.AllowedIPs, ep.GraphqlPersistedQueries = 0, nil, nil, nil
	ep.ProviderCredentialed = false // OpenShell sets it in the effective policy.
	return reflect.ValueOf(ep).IsZero()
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

func isInspectedProviderEndpoint(ep types.PolicyNetworkEndpoint) bool {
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
