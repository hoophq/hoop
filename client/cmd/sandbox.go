package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/hoophq/hoop/client/upgrade"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const sandboxOpenShellVersion = "0.1.11"

type sandboxLaunchProfile struct {
	Gateway   string `json:"gateway"`
	Workspace string `json:"workspace"`
	Image     string `json:"image"`
	Provider  string `json:"provider"`
}

type sandboxExitError struct {
	code int
	err  error
}

func (e *sandboxExitError) Error() string { return e.err.Error() }
func (e *sandboxExitError) Unwrap() error { return e.err }

func init() {
	const example = "  hoop sandbox run claude"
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

Set gateway, workspace, image, and provider in ~/.hoop/sandbox/claude.json.
Copy agents/claude/policy.yaml from the hoop-openshell Claude pack to
~/.hoop/sandbox/claude-policy.yaml.`,
		Example:      example,
		ValidArgs:    []string{"claude"},
		Args:         cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		SilenceUsage: true,
		RunE:         runClaudeSandbox,
	}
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
	if info, err := os.Stat(policyPath); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("install the Claude sandbox policy at %s.\nSee `hoop sandbox run --help`", policyPath)
	}
	binary, err := exec.LookPath("openshell")
	if err != nil {
		return fmt.Errorf("OpenShell not found on PATH. Install OpenShell %s", sandboxOpenShellVersion)
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	launch := func(ctx context.Context, args ...string) *exec.Cmd {
		p := exec.CommandContext(ctx, binary, args...)
		p.Dir = filepath.Dir(layout.Home)
		// Don't pass provider keys or OpenShell endpoint/TLS overrides from the host.
		for _, entry := range os.Environ() {
			key, _, _ := strings.Cut(entry, "=")
			switch key {
			case "HOME", "PATH", "TERM", "COLORTERM", "NO_COLOR", "LANG",
				"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME":
				p.Env = append(p.Env, entry)
			}
		}
		p.Stderr = cmd.ErrOrStderr()
		return p
	}
	version, err := launch(ctx, "--version").Output()
	if err != nil || strings.TrimSpace(string(version)) != "openshell "+sandboxOpenShellVersion {
		return fmt.Errorf("this launcher requires OpenShell %s. Check `openshell --version`", sandboxOpenShellVersion)
	}
	openShell := func(ctx context.Context, args ...string) *exec.Cmd {
		return launch(ctx, append([]string{"--gateway", profile.Gateway, "--workspace", profile.Workspace}, args...)...)
	}

	if err := checkSandboxGateway(ctx, openShell); err != nil {
		return err
	}
	name := "hoop-c-" + strings.ToLower(rand.Text()[:12])
	return runClaudeSandboxSession(ctx, cmd, openShell, name, profile, policyPath)
}

func checkSandboxGateway(ctx context.Context, openShell func(context.Context, ...string) *exec.Cmd) error {
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, err := openShell(checkCtx, "gateway", "info", "--output", "json").Output()
	if err != nil {
		return sandboxCommandError(ctx, "check the OpenShell gateway", err)
	}
	var info struct {
		Version    string `json:"version"`
		Extensions []struct {
			Kind         string   `json:"kind"`
			Name         string   `json:"configured_name"`
			Impl         string   `json:"implementation_name"`
			Capabilities []string `json:"supported_capabilities"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(data, &info); err != nil || info.Version != sandboxOpenShellVersion {
		return fmt.Errorf("the configured gateway must run OpenShell %s. Check `openshell gateway info`", sandboxOpenShellVersion)
	}
	for _, extension := range info.Extensions {
		if extension.Kind == "supervisor-middleware" && extension.Name == "hoop-guard" &&
			extension.Impl == "hoop/openshell-middleware" &&
			slices.Contains(extension.Capabilities, "openshell.supervisor-middleware.http-hooks") {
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

func runClaudeSandboxSession(ctx context.Context, cmd *cobra.Command, openShell func(context.Context, ...string) *exec.Cmd, name string, profile sandboxLaunchProfile, policyPath string) (runErr error) {
	// A detached, ephemeral main process bounds the sandbox's lifetime even
	// if Hoop is killed. Claude starts only after checking the effective policy.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := openShell(cleanupCtx, "sandbox", "delete", name).Run(); err != nil {
			cleanupErr := fmt.Errorf("could not delete sandbox %s: %w. Retry `openshell --gateway %s --workspace %s sandbox delete %s`", name, err, profile.Gateway, profile.Workspace, name)
			runErr = errors.Join(runErr, cleanupErr)
		}
	}()

	create := openShell(ctx, "sandbox", "create", "--name", name,
		"--from", profile.Image, "--provider", profile.Provider, "--no-auto-providers",
		"--policy", policyPath, "--detach", "--no-keep", "--no-tty", "--", "/bin/sleep", "28800")
	create.Stdout = cmd.OutOrStdout()
	if err := create.Run(); err != nil {
		return sandboxCommandError(ctx, "create Claude sandbox", err)
	}
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	policy, err := openShell(checkCtx, "policy", "get", name, "--full", "--output", "json").Output()
	if err != nil {
		return sandboxCommandError(ctx, "read effective sandbox policy", err)
	}
	if err := checkClaudeSandboxPolicy(policy, name); err != nil {
		return fmt.Errorf("Claude was not started: %w. Check the Claude policy and provider in OpenShell", err)
	}

	claude := openShell(ctx, "sandbox", "exec", "--name", name, "--workdir", "/workspace", "--no-login-shell", "--", "/usr/local/bin/claude")
	claude.Stdin, claude.Stdout = cmd.InOrStdin(), cmd.OutOrStdout()
	if file, ok := claude.Stdin.(*os.File); ok {
		fd := int(file.Fd())
		if state, err := term.GetState(fd); err == nil {
			defer term.Restore(fd, state) // Restore the terminal even if OpenShell is killed.
		}
	}
	if err := claude.Run(); err != nil {
		if ctx.Err() != nil {
			return sandboxCommandError(ctx, "run Claude Code", err)
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			return &sandboxExitError{code: exit.ExitCode(), err: fmt.Errorf("Claude Code exited with status %d", exit.ExitCode())}
		}
		return fmt.Errorf("failed to attach to Claude Code: %w", err)
	}
	return nil
}

func sandboxCommandError(ctx context.Context, action string, err error) error {
	if ctx.Err() != nil {
		return &sandboxExitError{code: 130, err: fmt.Errorf("interrupted while trying to %s", action)}
	}
	return fmt.Errorf("failed to %s: %w", action, err)
}

func checkClaudeSandboxPolicy(data []byte, name string) error {
	var result struct {
		Sandbox string          `json:"sandbox"`
		Source  string          `json:"policy_source"`
		Status  string          `json:"status"`
		Policy  json.RawMessage `json:"policy"`
	}
	if err := json.Unmarshal(data, &result); err != nil || result.Sandbox != name || result.Source != "sandbox" || result.Status != "effective" {
		return errors.New("OpenShell did not report an effective sandbox policy")
	}
	var policy struct {
		Version    int `json:"version"`
		Filesystem struct {
			IncludeWorkdir bool     `json:"include_workdir"`
			ReadOnly       []string `json:"read_only"`
			ReadWrite      []string `json:"read_write"`
		} `json:"filesystem_policy"`
		Landlock struct {
			Compatibility string `json:"compatibility"`
		} `json:"landlock"`
		Middleware map[string]struct {
			Name      string            `json:"name"`
			Service   string            `json:"middleware"`
			OnError   string            `json:"on_error"`
			Order     int               `json:"order"`
			Config    map[string]string `json:"config"`
			Endpoints struct {
				Include []string `json:"include"`
				Exclude []string `json:"exclude"`
			} `json:"endpoints"`
		} `json:"network_middlewares"`
		Network map[string]struct {
			Name      string `json:"name"`
			Endpoints []struct {
				Host        string `json:"host"`
				Port        int    `json:"port"`
				Protocol    string `json:"protocol"`
				TLS         string `json:"tls"`
				Access      string `json:"access"`
				Enforcement string `json:"enforcement"`
			} `json:"endpoints"`
			Binaries []struct {
				Path string `json:"path"`
			} `json:"binaries"`
		} `json:"network_policies"`
	}
	dec := json.NewDecoder(bytes.NewReader(result.Policy))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&policy); err != nil || policy.Version != 1 {
		return errors.New("unexpected fields in the effective Claude policy")
	}
	slices.Sort(policy.Filesystem.ReadOnly)
	slices.Sort(policy.Filesystem.ReadWrite)
	// OpenShell adds its isolated Linux system paths to the authored policy.
	if policy.Filesystem.IncludeWorkdir || policy.Landlock.Compatibility != "hard_requirement" ||
		!slices.Equal(policy.Filesystem.ReadOnly, []string{"/bin", "/dev/urandom", "/etc", "/etc/ca-certificates", "/etc/ssl", "/lib", "/lib64", "/proc", "/usr", "/var/log"}) ||
		!slices.Equal(policy.Filesystem.ReadWrite, []string{"/dev/null", "/tmp", "/workspace"}) {
		return errors.New("effective filesystem policy does not match the isolated Claude workspace")
	}
	hosts := []string{"api.anthropic.com", "platform.claude.com"}
	mw := policy.Middleware["hoop-dlp"]
	slices.Sort(mw.Endpoints.Include)
	if len(policy.Middleware) != 1 || mw.Service != "hoop-guard" || mw.OnError != "fail_closed" ||
		len(mw.Config) != 1 || mw.Config["profile"] != "llm-dlp" || len(mw.Endpoints.Exclude) != 0 ||
		!slices.Equal(mw.Endpoints.Include, hosts) {
		return errors.New("effective policy does not require Hoop inspection for Anthropic")
	}
	for key, rule := range policy.Network {
		if len(policy.Network) != 1 || !strings.HasPrefix(key, "_provider_") || len(rule.Endpoints) != len(hosts) {
			break
		}
		seen := 0
		for _, ep := range rule.Endpoints {
			host := slices.Index(hosts, ep.Host)
			if host < 0 || seen&(1<<host) != 0 || ep.Port != 443 || ep.Protocol != "rest" ||
				(ep.TLS != "" && ep.TLS != "terminate") || ep.Access != "read-write" || ep.Enforcement != "enforce" {
				return errors.New("effective network policy must grant only inspected HTTPS access to Anthropic")
			}
			seen |= 1 << host
		}
		return nil
	}
	return errors.New("effective network policy must grant only inspected HTTPS access to Anthropic")
}
