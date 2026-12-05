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
	Gateway       string `json:"gateway"`
	Workspace     string `json:"workspace"`
	Image         string `json:"image"`
	Provider      string `json:"provider"`
	SidecarConfig string `json:"sidecar_config,omitempty"`
	SidecarHost   string `json:"sidecar_host,omitempty"`
}

var sandboxRunFlags = struct {
	SidecarConfig  string
	SidecarToken   string
	SidecarLicense string
	SidecarHost    string
}{}

type sandboxExitError struct {
	code int
	err  error
}

func (e *sandboxExitError) Error() string { return e.err.Error() }
func (e *sandboxExitError) Unwrap() error { return e.err }

func init() {
	const example = "  hoop sandbox run claude\n  hoop sandbox run claude --sidecar-config ~/.hoop/sandbox/sidecar.yaml"
	sandbox := &cobra.Command{
		Use:     "sandbox",
		Short:   "Manage isolated coding agent sessions",
		Example: example,
	}
	run := &cobra.Command{
		Use:   "run claude",
		Short: "Run Claude Code in an OpenShell sandbox",
		Long: `Run Claude Code with the local Hoop sandbox profile.
The sandbox starts with an empty workspace and is deleted after the session.
No OpenShell CLI installation is required.

Set gateway, workspace, image, and provider in ~/.hoop/sandbox/claude.json.
The gateway must already be registered in the local OpenShell configuration.
Hoop uses a built-in policy unless ~/.hoop/sandbox/claude-policy.yaml exists.
A local policy must preserve isolation and require Hoop inspection.

Pass --sidecar-config or --sidecar-token (same config as hoop start sidecar)
to run an embedded Hoop Sidecar for database, API, and OpenShell inspection.`,
		Example:      example,
		ValidArgs:    []string{"claude"},
		Args:         cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		SilenceUsage: true,
		RunE:         runClaudeSandbox,
	}
	run.Flags().StringVar(&sandboxRunFlags.SidecarConfig, "sidecar-config", "", "Path to Hoop Sidecar config file (YAML or JSON)")
	run.Flags().StringVar(&sandboxRunFlags.SidecarToken, "sidecar-token", "", "Control plane token for the embedded Hoop Sidecar")
	run.Flags().StringVar(&sandboxRunFlags.SidecarLicense, "sidecar-license", "", "License path or document for the embedded Hoop Sidecar")
	run.Flags().StringVar(&sandboxRunFlags.SidecarHost, "sidecar-host", "", "DNS hostname the sandbox uses to reach Sidecar listeners")
	sandbox.AddCommand(run)
	rootCmd.AddCommand(sandbox)
}

func runClaudeSandbox(cmd *cobra.Command, _ []string) error {
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return err
	}
	dir := filepath.Join(layout.Home, "sandbox")
	profile, err := loadSandboxLaunchProfile(filepath.Join(dir, "claude.json"))
	if err != nil {
		return err
	}
	policyPath := filepath.Join(dir, "claude-policy.yaml")
	policy, err := loadClaudeSandboxPolicy(policyPath)
	if err != nil {
		return fmt.Errorf("load Claude sandbox policy at %s: %w.\nSee `hoop sandbox run --help`", policyPath, err)
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sidecarOpts := sandboxSidecarOptions{
		ConfigPath: firstNonEmpty(sandboxRunFlags.SidecarConfig, profile.SidecarConfig),
		Token:      strings.TrimSpace(sandboxRunFlags.SidecarToken),
		License:    strings.TrimSpace(sandboxRunFlags.SidecarLicense),
		Host:       firstNonEmpty(sandboxRunFlags.SidecarHost, profile.SidecarHost),
	}
	var routes []sandboxListenerRoute
	if sidecarOpts.enabled() {
		running, err := startEmbeddedSandboxSidecar(ctx, dir, sidecarOpts)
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
	name := "hoop-c-" + strings.ToLower(rand.Text()[:12])
	return runClaudeSandboxSession(ctx, cmd, client, name, profile, policy, routes)
}

func newSandboxClient(name string) (*openshell.Client, error) {
	cfg, err := openshellgateway.LoadConfig(name)
	if err != nil {
		return nil, err
	}
	if cfg.AuthMode == openshellgateway.AuthModeMTLS {
		dir := filepath.Join(cfg.Dir, "mtls")
		return openshell.NewClient(openshell.Config{
			Address: cfg.Endpoint,
			TLS: &openshell.TLSConfig{
				CAFile: filepath.Join(dir, "ca.crt"), CertFile: filepath.Join(dir, "tls.crt"), KeyFile: filepath.Join(dir, "tls.key"),
			},
		})
	}
	return openshellgateway.NewClient(name)
}

func checkSandboxGateway(ctx context.Context, client *openshell.Client) error {
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	info, err := client.Health().GetGatewayInfo(checkCtx)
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

func loadSandboxLaunchProfile(path string) (sandboxLaunchProfile, error) {
	var profile sandboxLaunchProfile
	data, err := os.Open(path)
	if err != nil {
		return profile, fmt.Errorf("open Claude launch profile: %w.\nSee `hoop sandbox run --help`", err)
	}
	defer data.Close()
	dec := json.NewDecoder(data)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&profile); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return profile, fmt.Errorf("invalid Claude launch profile at %s.\nSee `hoop sandbox run --help`", path)
	}
	for _, value := range []string{profile.Gateway, profile.Workspace, profile.Image, profile.Provider} {
		if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") {
			return profile, fmt.Errorf("set gateway, workspace, image, and provider in %s", path)
		}
	}
	if filepath.IsAbs(profile.Image) || strings.HasPrefix(profile.Image, ".") ||
		strings.HasSuffix(profile.Image, ".tar") || strings.HasSuffix(profile.Image, ".tar.gz") || strings.HasSuffix(profile.Image, ".tgz") {
		return profile, fmt.Errorf("set image to an OCI image reference in %s, for example hoop-claude:2.1.114", path)
	}
	return profile, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func runClaudeSandboxSession(ctx context.Context, cmd *cobra.Command, client *openshell.Client, name string, profile sandboxLaunchProfile, policy *openshell.SandboxPolicy, routes []sandboxListenerRoute) (runErr error) {
	sandboxes := client.Sandboxes()
	workspace := profile.Workspace
	// A detached, ephemeral main process bounds the sandbox's lifetime even
	// if Hoop is killed. Claude starts only after checking the applied policy.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := deleteClaudeSandbox(cleanupCtx, sandboxes, workspace, name); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("could not confirm deletion of sandbox %s: %w.\nAsk the OpenShell gateway operator to delete it", name, err))
		}
	}()

	startCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	_, err := sandboxes.Create(startCtx, workspace, name, &openshell.SandboxSpec{
		Template:    &openshell.SandboxTemplate{Image: profile.Image},
		Environment: sandboxListenerEnv(routes),
		Providers:   []string{profile.Provider},
		Policy:      policy,
		Command:     []string{"/bin/sleep", "28800"},
	}, openshell.WithAnnotations(map[string]string{"openshell.nvidia.com/retention": "ephemeral"}))
	if err != nil {
		return sandboxCommandError(ctx, "create Claude sandbox", err)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Starting sandbox %s.\n", name)
	sandbox, err := sandboxes.WaitReady(startCtx, workspace, name)
	if err != nil {
		return sandboxCommandError(ctx, "wait for Claude sandbox", err)
	}
	config, err := client.Config().GetSandbox(startCtx, workspace, name)
	if err != nil {
		return sandboxCommandError(ctx, "read effective sandbox policy", err)
	}
	if err := checkClaudeSandboxPolicy(config, sandbox.Status.CurrentPolicyVersion, routes); err != nil {
		return fmt.Errorf("Claude was not started: %w.\nCheck the Claude policy and provider in OpenShell", err)
	}
	cancel()

	exit, err := attachClaudeSandbox(ctx, cmd, client.Exec(), workspace, name)
	if ctx.Err() != nil {
		return sandboxCommandError(ctx, "run Claude Code", ctx.Err())
	}
	if err != nil {
		err = fmt.Errorf("Claude terminal session: %w", err)
	}
	if exit > 0 {
		return &sandboxExitError{code: exit, err: errors.Join(fmt.Errorf("Claude Code exited with status %d", exit), err)}
	}
	return err
}

func deleteClaudeSandbox(ctx context.Context, sandboxes openshell.SandboxInterface, workspace, name string) error {
	result, err := sandboxes.Delete(ctx, workspace, name, openshell.DeleteOptions{AllowMissing: true})
	if err != nil {
		return err
	}
	switch result.Outcome {
	case openshell.DeletionCompleted, openshell.DeletionAlreadyAbsent:
		return nil
	case openshell.DeletionAccepted:
	default:
		return errors.New("OpenShell did not acknowledge deletion")
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			sandbox, err := sandboxes.Get(ctx, workspace, name)
			if openshell.IsNotFound(err) || (err == nil && sandbox != nil && sandbox.ID != result.SandboxID) {
				return nil
			}
			if err != nil {
				return err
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
