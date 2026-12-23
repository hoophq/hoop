package cmd

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	openshellgateway "github.com/ai-openshell/sdk-go/openshell/v1/gateway"
	"github.com/hoophq/hoop/client/upgrade"
	"github.com/spf13/cobra"
)

const sandboxOpenShellVersion = "0.1.11"

type sandboxLaunchProfile struct {
	Gateway       string   `json:"gateway"`
	Workspace     string   `json:"workspace"`
	Image         string   `json:"image"`
	Provider      string   `json:"provider,omitempty"`
	Providers     []string `json:"providers,omitempty"`
	SidecarConfig string   `json:"sidecar_config,omitempty"`
	SidecarHost   string   `json:"sidecar_host,omitempty"`
	// User names the developer on a shared remote host; sandbox names and
	// list filters use it. Empty on a local gateway.
	User string `json:"user,omitempty"`
}

var sandboxRunFlags = struct {
	SidecarConfig  string
	SidecarToken   string
	SidecarLicense string
	SidecarHost    string
	Empty          bool
}{}

type sandboxExitError struct {
	code int
	err  error
}

func (e *sandboxExitError) Error() string { return e.err.Error() }
func (e *sandboxExitError) Unwrap() error { return e.err }

func init() {
	const example = "  hoop sandbox init claude --local\n  hoop sandbox run claude\n  hoop sandbox init omp --local --providers anthropic,openai,vertex\n  hoop sandbox run omp --sidecar-config ~/.hoop/sandbox/sidecar.yaml"
	sandbox := &cobra.Command{
		Use:     "sandbox",
		Short:   "Manage isolated coding agent sessions",
		Example: example,
	}
	run := &cobra.Command{
		Use:   "run <agent>",
		Short: "Run a coding agent in an OpenShell sandbox",
		Long: `Run Claude Code (claude) or Oh My Pi (omp) in an OpenShell sandbox.

In a GitHub repository, the sandbox clones the repository at the current
commit, adds your unpushed commits and uncommitted changes (never files git
ignores), and keeps running after you detach. Run the command again in the
same repository and branch to re-attach. Detach with Ctrl-D, or Ctrl-P then
Ctrl-Q. With --empty, or outside a repository, the sandbox starts empty and
is deleted after the session.

Configure ~/.hoop/sandbox/<agent>.json with gateway, workspace, image, and
provider (or providers for multi-provider agents such as omp: Anthropic,
OpenAI, and Vertex AI). The gateway must already be registered locally.
Hoop uses a built-in fail-closed policy unless ~/.hoop/sandbox/<agent>-policy.yaml
exists; a local policy must preserve isolation and require Hoop inspection.

Pass --sidecar-config or --sidecar-token (same config as hoop start sidecar)
to run an embedded Hoop Sidecar for database, API, and OpenShell inspection.`,
		Example:      example,
		ValidArgs:    []string{"claude", "omp"},
		Args:         cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		SilenceUsage: true,
		RunE:         runSandboxAgent,
	}
	run.Flags().StringVar(&sandboxRunFlags.SidecarConfig, "sidecar-config", "", "Path to Hoop Sidecar config file (YAML or JSON)")
	run.Flags().StringVar(&sandboxRunFlags.SidecarToken, "sidecar-token", "", "Control plane token for the embedded Hoop Sidecar")
	run.Flags().StringVar(&sandboxRunFlags.SidecarLicense, "sidecar-license", "", "License path or document for the embedded Hoop Sidecar")
	run.Flags().StringVar(&sandboxRunFlags.SidecarHost, "sidecar-host", "", "DNS hostname the sandbox uses to reach Sidecar listeners")
	run.Flags().BoolVar(&sandboxRunFlags.Empty, "empty", false, "Start an empty, temporary sandbox instead of one for the current git repository")
	sandbox.AddCommand(newSandboxInitCmd())
	sandbox.AddCommand(run)
	sandbox.AddCommand(newSandboxListCmd())
	sandbox.AddCommand(newSandboxStopCmd())
	sandbox.AddCommand(newSandboxSetupCmd())
	sandbox.AddCommand(newSandboxSSHConfigCmd())
	sandbox.AddCommand(newSandboxSSHProxyCmd())
	sandbox.AddCommand(newSandboxDeleteCmd())
	sandbox.AddCommand(newSandboxLocalCmd())
	sandbox.AddCommand(newSandboxHostCmd())
	sandbox.AddCommand(newSandboxEnrollCmd())
	sandbox.AddCommand(newSandboxLoginCmd())
	sandbox.AddCommand(newSandboxLogoutCmd())
	rootCmd.AddCommand(sandbox)
}

func runSandboxAgent(cmd *cobra.Command, args []string) error {
	agent, ok := sandboxAgents[args[0]]
	if !ok {
		return fmt.Errorf("unsupported sandbox agent %q. Supported agents: claude, omp", args[0])
	}
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return err
	}
	dir := filepath.Join(layout.Home, "sandbox")
	profile, providers, err := loadSandboxLaunchProfile(agent, filepath.Join(dir, agent.ProfileFile))
	if err != nil {
		return err
	}
	policyPath := filepath.Join(dir, agent.PolicyFile)
	policy, err := loadSandboxPolicy(agent, policyPath)
	if err != nil {
		return fmt.Errorf("load %s sandbox policy at %s: %w.\nSee `hoop sandbox run --help`", agent.DisplayName, policyPath, err)
	}

	var repo *sandboxRepo
	if !sandboxRunFlags.Empty {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		if repo, err = detectSandboxRepo(cwd); err != nil {
			return fmt.Errorf("%w.\nPass --empty for an empty sandbox", err)
		}
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if profile.Gateway == sandboxLocalGatewayName {
		if err := ensureLocalSandboxStack(ctx, cmd.ErrOrStderr()); err != nil {
			return err
		}
	}

	sidecarOpts := sandboxSidecarOptions{
		ConfigPath: firstNonEmpty(sandboxRunFlags.SidecarConfig, profile.SidecarConfig),
		Token:      strings.TrimSpace(sandboxRunFlags.SidecarToken),
		License:    strings.TrimSpace(sandboxRunFlags.SidecarLicense),
		Host:       firstNonEmpty(sandboxRunFlags.SidecarHost, profile.SidecarHost),
	}
	var routes []sandboxListenerRoute
	if sidecarOpts.enabled() {
		running, err := startEmbeddedSandboxSidecar(ctx, dir, sidecarOpts, agent.AgentBinaries)
		if err != nil {
			return err
		}
		defer func() {
			if serr := running.stop(); serr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "Warning: embedded sidecar shutdown failed: %v\n", serr)
			}
		}()
		routes = running.Routes
		applySandboxListenerRoutes(policy, routes)
		for _, r := range routes {
			fmt.Fprintf(cmd.ErrOrStderr(), "Sidecar listener %s (%s) ready at %s:%d.\n", r.Name, r.Protocol, r.Host, r.Port)
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Sidecar audit log: %s\n", running.AuditFile)
	}

	client, err := newSandboxClient(profile.Gateway)
	if err != nil {
		return fmt.Errorf("connect to OpenShell gateway %q: %w.\nCheck its local configuration and credentials", profile.Gateway, err)
	}
	defer client.Close()
	if err := checkSandboxGateway(ctx, client); err != nil {
		return err
	}
	if repo != nil {
		return runSandboxRepoSession(ctx, cmd, client, sandboxRunTarget{
			agent: agent, profile: profile, providers: providers, policy: policy, routes: routes, repo: repo,
		})
	}
	name := agent.SandboxPrefix + strings.ToLower(rand.Text()[:12])
	return runSandboxSession(ctx, cmd, agent, client, name, profile, providers, policy, routes)
}

func newSandboxClient(name string) (*openshell.Client, error) {
	cfg, err := openshellgateway.LoadConfig(name)
	if err != nil {
		return nil, err
	}
	if cfg.AuthMode == openshellgateway.AuthModeMTLS {
		dir := filepath.Join(cfg.Dir, "mtls")
		config := openshell.Config{
			Address: cfg.Endpoint,
			TLS: &openshell.TLSConfig{
				CAFile: filepath.Join(dir, "ca.crt"), CertFile: filepath.Join(dir, "tls.crt"), KeyFile: filepath.Join(dir, "tls.key"),
			},
		}
		// The host gateway knows identities from tokens only; host commands
		// mint admin tokens with the host key.
		if name == sandboxHostGatewayName {
			if config.Auth, err = newSandboxHostAdminAuth(sandboxHostTokenTTL); err != nil {
				return nil, err
			}
		}
		iap, err := loadSandboxIAPTarget(cfg.Dir)
		if err != nil {
			return nil, err
		}
		if iap != nil {
			if config.Address, err = sandboxIAPEndpoint(name, iap); err != nil {
				return nil, err
			}
		}
		config.Address = sandboxDialAddress(config.Address)
		return openshell.NewClient(config)
	}
	return openshellgateway.NewClient(name)
}

// sandboxDialAddress keeps gRPC from asking DNS for a service config of
// localhost, the address of each tunnel: some DNS servers answer only after
// seconds, and each command would wait. TLS still checks the name.
func sandboxDialAddress(endpoint string) string {
	if host, ok := strings.CutPrefix(endpoint, "https://localhost:"); ok {
		return "passthrough:///localhost:" + host
	}
	return endpoint
}

func checkSandboxGateway(ctx context.Context, client *openshell.Client) error {
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	info, err := client.Health().GetGatewayInfo(checkCtx)
	if openshell.IsPermissionDenied(err) {
		// A developer on a shared host may not read gateway info; the host
		// admin's `hoop sandbox host init` checked it. Confirm the identity.
		if _, err := client.Health().GetCurrentUser(checkCtx); err != nil {
			return sandboxCommandError(ctx, "check the OpenShell gateway", err)
		}
		return nil
	}
	if err != nil {
		return sandboxCommandError(ctx, "check the OpenShell gateway", err)
	}
	if info == nil || info.Version != sandboxOpenShellVersion {
		return fmt.Errorf("the configured gateway must run OpenShell %s", sandboxOpenShellVersion)
	}
	for _, extension := range info.Extensions {
		if extension.Kind == openshell.ExtensionKindSupervisorMiddleware && extension.ConfiguredName == "hoop-guard" &&
			extension.ImplementationName == "hoop/openshell-middleware" &&
			slices.Contains(extension.SupportedCapabilities, "openshell.supervisor-middleware.http-hooks") {
			return nil
		}
	}
	return errors.New("the configured gateway does not advertise Hoop HTTP inspection. Check `hoop openshell init --help`")
}

func loadSandboxLaunchProfile(agent sandboxAgentSpec, path string) (sandboxLaunchProfile, []string, error) {
	var profile sandboxLaunchProfile
	data, err := os.Open(path)
	if err != nil {
		return profile, nil, fmt.Errorf("open %s launch profile: %w.\nRun `hoop sandbox init %s` or see `hoop sandbox run --help`", agent.DisplayName, err, agent.ID)
	}
	defer data.Close()
	dec := json.NewDecoder(data)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&profile); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return profile, nil, fmt.Errorf("invalid %s launch profile at %s.\nSee `hoop sandbox run --help`", agent.DisplayName, path)
	}
	for _, value := range []string{profile.Gateway, profile.Workspace, profile.Image} {
		if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") {
			return profile, nil, fmt.Errorf("set gateway, workspace, and image in %s", path)
		}
	}
	if filepath.IsAbs(profile.Image) || strings.HasPrefix(profile.Image, ".") ||
		strings.HasSuffix(profile.Image, ".tar") || strings.HasSuffix(profile.Image, ".tar.gz") || strings.HasSuffix(profile.Image, ".tgz") {
		return profile, nil, fmt.Errorf("set image to an OCI image reference in %s, for example %s", path, agent.ExampleImage)
	}
	providers, err := resolveSandboxProviders(agent, profile, path)
	if err != nil {
		return profile, nil, err
	}
	return profile, providers, nil
}

func resolveSandboxProviders(agent sandboxAgentSpec, profile sandboxLaunchProfile, path string) ([]string, error) {
	single := strings.TrimSpace(profile.Provider)
	if single != "" && len(profile.Providers) > 0 {
		return nil, fmt.Errorf("set either provider or providers in %s, not both", path)
	}
	raw := profile.Providers
	if single != "" {
		raw = []string{single}
	}
	if len(raw) == 0 {
		if profile.User != "" {
			return nil, fmt.Errorf("sign in first: hoop sandbox login %s", agent.ID)
		}
		return nil, fmt.Errorf("set provider or providers in %s", path)
	}
	if len(raw) > agent.MaxProviders {
		return nil, fmt.Errorf("%s supports at most %d provider(s) in %s", agent.DisplayName, agent.MaxProviders, path)
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" || strings.HasPrefix(p, "-") {
			return nil, fmt.Errorf("invalid provider name in %s", path)
		}
		if slices.Contains(out, p) {
			return nil, fmt.Errorf("duplicate provider %q in %s", p, path)
		}
		out = append(out, p)
	}
	return out, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func runSandboxSession(ctx context.Context, cmd *cobra.Command, agent sandboxAgentSpec, client *openshell.Client, name string, profile sandboxLaunchProfile, providers []string, policy *openshell.SandboxPolicy, routes []sandboxListenerRoute) (runErr error) {
	sandboxes := client.Sandboxes()
	workspace := profile.Workspace
	// A detached, ephemeral main process bounds the sandbox's lifetime even
	// if Hoop is killed. The agent starts only after checking the applied policy.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := deleteSandbox(cleanupCtx, sandboxes, workspace, name); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("could not confirm deletion of sandbox %s: %w.\nAsk the OpenShell gateway operator to delete it", name, err))
		}
	}()

	startCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	sessionEnv := sandboxSessionEnv(agent, routes)
	_, err := sandboxes.Create(startCtx, workspace, name, &openshell.SandboxSpec{
		Template:    &openshell.SandboxTemplate{Image: profile.Image},
		Environment: sessionEnv,
		Providers:   providers,
		Policy:      policy,
		Command:     []string{"/bin/sleep", "28800"},
	},
		openshell.WithLabels(map[string]string{
			sandboxManagedLabelKey: "true",
			sandboxAgentLabelKey:   agent.ID,
		}),
		openshell.WithAnnotations(map[string]string{"openshell.nvidia.com/retention": "ephemeral"}),
	)
	if err != nil {
		return sandboxCommandError(ctx, fmt.Sprintf("create %s sandbox", agent.DisplayName), err)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Starting sandbox %s.\n", name)
	sandbox, err := sandboxes.WaitReady(startCtx, workspace, name)
	if err != nil {
		return sandboxCommandError(ctx, fmt.Sprintf("wait for %s sandbox", agent.DisplayName), err)
	}
	config, err := client.Config().GetSandbox(startCtx, workspace, name)
	if err != nil {
		return sandboxCommandError(ctx, "read effective sandbox policy", err)
	}
	if err := checkSandboxPolicy(agent, config, sandbox.Status.CurrentPolicyVersion, len(providers), routes); err != nil {
		return fmt.Errorf("%s was not started: %w.\nCheck the %s policy and providers in OpenShell", agent.DisplayName, err, agent.DisplayName)
	}
	cancel()

	exit, err := attachSandboxTerminal(ctx, cmd, client.Exec(), workspace, name, agent.Command, agent.DefaultEnv)
	if ctx.Err() != nil {
		return sandboxCommandError(ctx, fmt.Sprintf("run %s", agent.DisplayName), ctx.Err())
	}
	if err != nil {
		err = fmt.Errorf("%s terminal session: %w", agent.DisplayName, err)
	}
	if exit > 0 {
		return &sandboxExitError{code: exit, err: errors.Join(fmt.Errorf("%s exited with status %d", agent.DisplayName, exit), err)}
	}
	return err
}

func sandboxSessionEnv(agent sandboxAgentSpec, routes []sandboxListenerRoute) map[string]string {
	listenerEnv := sandboxListenerEnv(routes)
	if len(agent.DefaultEnv) == 0 && len(listenerEnv) == 0 {
		return nil
	}
	env := make(map[string]string, len(agent.DefaultEnv)+len(listenerEnv))
	for k, v := range agent.DefaultEnv {
		env[k] = v
	}
	for k, v := range listenerEnv {
		env[k] = v
	}
	return env
}

func deleteSandbox(ctx context.Context, sandboxes openshell.SandboxInterface, workspace, name string) error {
	_, err := deleteSandboxIdempotent(ctx, sandboxes, workspace, name)
	return err
}

func deleteSandboxIdempotent(ctx context.Context, sandboxes openshell.SandboxInterface, workspace, name string) (existed bool, err error) {
	result, err := sandboxes.Delete(ctx, workspace, name, openshell.DeleteOptions{AllowMissing: true})
	if err != nil {
		return false, err
	}
	switch result.Outcome {
	case openshell.DeletionAlreadyAbsent:
		return false, nil
	case openshell.DeletionCompleted:
		return true, nil
	case openshell.DeletionAccepted:
	default:
		return false, errors.New("OpenShell did not acknowledge deletion")
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-ticker.C:
			sandbox, err := sandboxes.Get(ctx, workspace, name)
			if openshell.IsNotFound(err) || (err == nil && sandbox != nil && sandbox.ID != result.SandboxID) {
				return true, nil
			}
			if err != nil {
				return true, err
			}
		}
	}
}

func sandboxCommandError(ctx context.Context, action string, err error) error {
	if ctx.Err() != nil {
		return &sandboxExitError{code: 130, err: fmt.Errorf("interrupted while trying to %s", action)}
	}
	return fmt.Errorf("failed to %s: %w", action, err)
}
