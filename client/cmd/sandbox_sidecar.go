package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/sidecar/analytics"
	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"github.com/hoophq/hoop/sidecar/daemon"
)

const defaultSandboxSidecarHost = "host.openshell.internal"

type sandboxSidecarOptions struct {
	ConfigPath string
	Token      string
	License    string
	Host       string
}

func (o sandboxSidecarOptions) enabled() bool {
	return strings.TrimSpace(o.ConfigPath) != "" || strings.TrimSpace(o.Token) != ""
}

type sandboxListenerRoute struct {
	RuleName   string
	Name       string
	Protocol   string
	Host       string
	Binaries   []string
	Port       uint32
	AllowedIPs []string
}

type runningSandboxSidecar struct {
	Routes    []sandboxListenerRoute
	AuditFile string
	LogFile   string
	stop      func() error
}

func startEmbeddedSandboxSidecar(ctx context.Context, sandboxDir string, opts sandboxSidecarOptions, agentBinaries []string) (*runningSandboxSidecar, error) {
	if err := os.MkdirAll(sandboxDir, 0o700); err != nil {
		return nil, fmt.Errorf("create sandbox state directory: %w", err)
	}
	sidecarHost := strings.TrimSpace(opts.Host)
	if sidecarHost == "" {
		sidecarHost = defaultSandboxSidecarHost
	}
	if err := validateSandboxSidecarHost(sidecarHost); err != nil {
		return nil, err
	}

	logPath := filepath.Join(sandboxDir, "sidecar.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open sidecar log file: %w", err)
	}

	ready := make(chan struct{})
	var readyOnce sync.Once
	setupOpts := []daemon.Option{
		daemon.WithLicense(opts.License),
		daemon.WithControlPlaneToken(opts.Token),
		daemon.WithEntrypoint(analytics.EntrypointCLI),
		daemon.WithContext(ctx),
		daemon.WithoutBootRetry(),
		daemon.WithBootLog(logFile),
		daemon.WithLogWriter(logFile),
		daemon.WithOnReady(func() { readyOnce.Do(func() { close(ready) }) }),
	}

	configPath := expandSandboxHomePath(strings.TrimSpace(opts.ConfigPath), filepath.Dir(sandboxDir))
	cfg, det, err := daemon.SetupWith(configPath, configyaml.Load, buildSidecarPlugin, setupOpts...)
	if err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("configure embedded sidecar: %w", err)
	}

	// Keep the agent's interactive terminal free of JSONL audit output.
	if cfg.Audit.File == "" || cfg.Audit.File == "-" {
		cfg.Audit.File = filepath.Join(sandboxDir, "sidecar-audit.jsonl")
	}

	routes, err := buildSandboxListenerRoutes(cfg.Listeners, sidecarHost, agentBinaries)
	if err != nil {
		_ = logFile.Close()
		return nil, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- daemon.RunContext(runCtx, cfg, det)
	}()

	stop := func() error {
		cancel()
		runErr := <-errCh
		closeErr := logFile.Close()
		return errors.Join(runErr, closeErr)
	}

	waitTimer := time.NewTimer(30 * time.Second)
	defer waitTimer.Stop()
	select {
	case <-ready:
		return &runningSandboxSidecar{
			Routes:    routes,
			AuditFile: cfg.Audit.File,
			LogFile:   logPath,
			stop:      stop,
		}, nil
	case runErr := <-errCh:
		cancel()
		_ = logFile.Close()
		if runErr == nil {
			runErr = errors.New("embedded sidecar exited before becoming ready")
		}
		return nil, fmt.Errorf("start embedded sidecar: %w (see %s)", runErr, logPath)
	case <-ctx.Done():
		_ = stop()
		return nil, sandboxCommandError(ctx, "start embedded sidecar", ctx.Err())
	case <-waitTimer.C:
		_ = stop()
		return nil, fmt.Errorf("timed out waiting for embedded sidecar readiness (see %s)", logPath)
	}
}

func expandSandboxHomePath(path, hoopHome string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	return filepath.Join(filepath.Dir(hoopHome), path[2:])
}

func validateSandboxSidecarHost(host string) error {
	if host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, " \t\r\n/:") {
		return fmt.Errorf("invalid sidecar host %q: expected a DNS hostname such as %s", host, defaultSandboxSidecarHost)
	}
	if net.ParseIP(host) != nil {
		return fmt.Errorf("sidecar host %q must be a DNS hostname, not an IP address; OpenShell blocks direct IP TCP policies", host)
	}
	return nil
}

func buildSandboxListenerRoutes(listeners []daemon.ListenerConfig, sidecarHost string, agentBinaries []string) ([]sandboxListenerRoute, error) {
	if err := validateSandboxSidecarHost(sidecarHost); err != nil {
		return nil, err
	}
	used := make(map[string]int, len(listeners))
	routes := make([]sandboxListenerRoute, 0, len(listeners))
	for i, l := range listeners {
		netKind := strings.ToLower(strings.TrimSpace(l.Network))
		if netKind != "" && netKind != "tcp" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(l.Protocol), "ica") {
			continue
		}
		bindHost, port, err := parseListenerAddress(l.Listen)
		if err != nil {
			return nil, fmt.Errorf("sidecar listener %q: %w", listenerDisplayName(l, i), err)
		}
		allowedIPs, err := resolveSidecarAllowedIPs(bindHost, sidecarHost)
		if err != nil {
			return nil, fmt.Errorf("sidecar listener %q: %w", listenerDisplayName(l, i), err)
		}
		name := listenerDisplayName(l, i)
		ruleBase := "hoop_listener_" + sanitizePolicyToken(name)
		ruleName := ruleBase
		if count := used[ruleBase]; count > 0 {
			ruleName = fmt.Sprintf("%s_%d", ruleBase, count+1)
		}
		used[ruleBase]++
		routes = append(routes, sandboxListenerRoute{
			RuleName:   ruleName,
			Name:       name,
			Protocol:   strings.ToLower(strings.TrimSpace(l.Protocol)),
			Host:       sidecarHost,
			Port:       port,
			AllowedIPs: allowedIPs,
			Binaries:   sandboxListenerBinaries(strings.ToLower(strings.TrimSpace(l.Protocol)), agentBinaries),
		})
	}
	return routes, nil
}

func listenerDisplayName(l daemon.ListenerConfig, i int) string {
	if s := strings.TrimSpace(l.Name); s != "" {
		return s
	}
	return fmt.Sprintf("listener_%d", i)
}

func sanitizePolicyToken(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	token := strings.Trim(b.String(), "_")
	if token == "" {
		return "lane"
	}
	return token
}

func parseListenerAddress(listen string) (string, uint32, error) {
	raw := strings.TrimSpace(listen)
	if raw == "" {
		return "", 0, errors.New("listen address is empty")
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", 0, fmt.Errorf("invalid listen URL %q: %w", raw, err)
		}
		portStr := u.Port()
		if portStr == "" {
			switch strings.ToLower(u.Scheme) {
			case "https":
				portStr = "443"
			case "http":
				portStr = "80"
			default:
				return "", 0, fmt.Errorf("listen URL %q must include a port", raw)
			}
		}
		port, err := parsePortUint32(portStr)
		if err != nil {
			return "", 0, err
		}
		return u.Hostname(), port, nil
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil {
		return "", 0, fmt.Errorf("invalid listen address %q: %w", raw, err)
	}
	port, err := parsePortUint32(portStr)
	if err != nil {
		return "", 0, err
	}
	return host, port, nil
}

func parsePortUint32(raw string) (uint32, error) {
	port, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("invalid TCP port %q", raw)
	}
	return uint32(port), nil
}

func resolveSidecarAllowedIPs(bindHost, sidecarHost string) ([]string, error) {
	var desktopBridgeIPs []string
	if sidecarHost == defaultSandboxSidecarHost || sidecarHost == "host.docker.internal" {
		// Best-effort probe: developers connecting to a remote OpenShell gateway
		// may not have Docker installed locally, so an unreachable socket falls
		// back to 127.0.0.1/32.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		env, err := detectLocalDocker(ctx)
		cancel()
		if err == nil && env.DockerDesktop {
			desktopBridgeIPs = []string{"192.168.65.254/32"}
		}
	}
	return resolveSidecarAllowedIPsWithBridge(bindHost, sidecarHost, desktopBridgeIPs)
}

func resolveSidecarAllowedIPsWithBridge(bindHost, sidecarHost string, desktopBridgeIPs []string) ([]string, error) {
	addBridgeIPs := func(base []string) []string {
		out := slices.Clone(base)
		for _, cidr := range desktopBridgeIPs {
			if !slices.Contains(out, cidr) {
				out = append(out, cidr)
			}
		}
		slices.Sort(out)
		return out
	}
	if ip := net.ParseIP(strings.TrimSpace(bindHost)); ip != nil && !ip.IsUnspecified() {
		if ip.IsLoopback() && (sidecarHost == defaultSandboxSidecarHost || sidecarHost == "host.docker.internal") {
			return addBridgeIPs([]string{ipToHostCIDR(ip)}), nil
		}
		return []string{ipToHostCIDR(ip)}, nil
	}
	if strings.EqualFold(strings.TrimSpace(bindHost), "localhost") {
		if sidecarHost == defaultSandboxSidecarHost || sidecarHost == "host.docker.internal" {
			return addBridgeIPs([]string{"127.0.0.1/32"}), nil
		}
		return []string{"127.0.0.1/32"}, nil
	}
	if sidecarHost == defaultSandboxSidecarHost || sidecarHost == "host.docker.internal" {
		return addBridgeIPs([]string{"127.0.0.1/32"}), nil
	}
	ips, err := net.LookupIP(sidecarHost)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("could not resolve sidecar host %q to pin allowed_ips; bind the listener to a specific IP or use a resolvable hostname", sidecarHost)
	}
	cidrs := make([]string, 0, len(ips))
	for _, ip := range ips {
		cidr := ipToHostCIDR(ip)
		if !slices.Contains(cidrs, cidr) {
			cidrs = append(cidrs, cidr)
		}
	}
	slices.Sort(cidrs)
	return cidrs, nil
}

func ipToHostCIDR(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String() + "/32"
	}
	return ip.String() + "/128"
}

func applySandboxListenerRoutes(policy *openshell.SandboxPolicy, routes []sandboxListenerRoute) {
	if len(routes) == 0 {
		return
	}
	if policy.NetworkPolicies == nil {
		policy.NetworkPolicies = make(map[string]types.NetworkPolicyRule, len(routes))
	}
	for _, route := range routes {
		bins := make([]types.PolicyNetworkBinary, 0, len(route.Binaries))
		for _, path := range route.Binaries {
			bins = append(bins, types.PolicyNetworkBinary{Path: path})
		}
		policy.NetworkPolicies[route.RuleName] = types.NetworkPolicyRule{
			Name: route.RuleName,
			Endpoints: []types.PolicyNetworkEndpoint{{
				Host:       route.Host,
				Port:       route.Port,
				Protocol:   "tcp",
				TLS:        types.NetworkTLSModeSkip,
				AllowedIPs: slices.Clone(route.AllowedIPs),
			}},
			Binaries: bins,
		}
	}
}

func sandboxListenerBinaries(protocol string, agentBinaries []string) []string {
	// OpenShell requires an explicit binaries list (empty matches nothing) and
	// propagates access to subprocesses spawned by a listed executable.
	bins := slices.Clone(agentBinaries)
	switch protocol {
	case "postgres":
		bins = append(bins, "/usr/bin/psql", "/usr/lib/postgresql/*/bin/psql")
	case "mysql":
		bins = append(bins, "/usr/bin/mysql")
	case "mongodb":
		bins = append(bins, "/usr/bin/mongosh", "/usr/local/bin/mongosh")
	case "ssh":
		bins = append(bins, "/usr/bin/ssh")
	case "http", "grpc", "mcp":
		bins = append(bins, "/usr/bin/curl", "/usr/local/bin/curl")
	}
	slices.Sort(bins)
	return bins
}

func sandboxListenerEnv(routes []sandboxListenerRoute) map[string]string {
	if len(routes) == 0 {
		return nil
	}
	env := make(map[string]string, len(routes)*3+1)
	env["HOOP_SIDECAR_HOST"] = routes[0].Host
	for _, route := range routes {
		key := strings.ToUpper(sanitizePolicyToken(route.Name))
		env["HOOP_LISTENER_"+key+"_HOST"] = route.Host
		env["HOOP_LISTENER_"+key+"_PORT"] = strconv.FormatUint(uint64(route.Port), 10)
		env["HOOP_LISTENER_"+key+"_PROTOCOL"] = route.Protocol
	}
	return env
}
