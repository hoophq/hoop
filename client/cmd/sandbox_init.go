package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/hoophq/hoop/client/upgrade"
	"github.com/spf13/cobra"
)

var sandboxInitFlags = struct {
	Local           bool
	Gateway         string
	Workspace       string
	Image           string
	Providers       []string
	Auth            []string
	SidecarConfig   string
	SidecarHost     string
	SkipCredentials bool
}{}

func newSandboxInitCmd() *cobra.Command {
	const example = "  hoop sandbox init claude --local\n  hoop sandbox init claude --local --auth anthropic=oauth\n  hoop sandbox init claude --gateway hoop-host --auth anthropic=login\n  hoop sandbox init omp --local --providers anthropic,openai,vertex\n  hoop sandbox init omp --providers vertex --auth vertex=gcloud-adc\n  hoop sandbox init claude --gateway dev"
	cmd := &cobra.Command{
		Use:   "init <agent>",
		Short: "Initialize an OpenShell sandbox profile",
		Long: `Import Hoop's embedded provider profiles into an OpenShell gateway,
optionally configure provider credentials, and write ~/.hoop/sandbox/<agent>.json.

Pass --local to automatically download OpenShell, generate local mTLS/JWT
certificates, and start a local OpenShell gateway and Hoop middleware backed by
Docker. Credentials are sent directly to the OpenShell gateway and are never
written to <agent>.json.

Sign-in methods, chosen with --auth <provider>=<method>:
  anthropic  api-key          ANTHROPIC_API_KEY
             oauth            CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_OAUTH_TOKEN,
                              a Claude account token from ` + "`claude setup-token`" + `
             login            claude only: runs ` + "`claude setup-token`" + ` in the image
                              with Docker on this machine; you open its link in
                              any browser and paste the code back
  openai     api-key          OPENAI_API_KEY
  vertex     api-key          GOOGLE_CLOUD_API_KEY
             gcloud-adc       gcloud Application Default Credentials, from
                              ` + "`gcloud auth application-default login`" + `
             service-account  JSON key file at GOOGLE_APPLICATION_CREDENTIALS

Without --auth, the first method whose env var is set is used. In a terminal,
init asks for the method and the secret. For gcloud-adc and service-account,
OpenShell keeps the refresh material and refreshes the access token.`,
		Example:      example,
		ValidArgs:    []string{"claude", "omp"},
		Args:         cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		SilenceUsage: true,
		RunE:         runSandboxInit,
	}
	cmd.Flags().BoolVar(&sandboxInitFlags.Local, "local", false, "Auto-download and start a local OpenShell gateway + Hoop middleware (requires Docker)")
	cmd.Flags().StringVar(&sandboxInitFlags.Gateway, "gateway", "", "OpenShell gateway name (defaults to the active gateway)")
	cmd.Flags().StringVar(&sandboxInitFlags.Workspace, "workspace", "default", "OpenShell workspace name")
	cmd.Flags().StringVar(&sandboxInitFlags.Image, "image", "", "Sandbox OCI image reference (defaults to Hoop's published image)")
	cmd.Flags().StringSliceVar(&sandboxInitFlags.Providers, "providers", nil, "Model providers to configure (for omp: anthropic, openai, vertex)")
	// A string array, not a map flag: a map keeps only the last of two
	// values for one provider, so a repeat could not be refused.
	cmd.Flags().StringArrayVar(&sandboxInitFlags.Auth, "auth", nil, "Sign-in method per provider, as provider=method. One of: api-key, oauth (anthropic), login (claude), gcloud-adc, service-account (vertex)")
	cmd.Flags().StringVar(&sandboxInitFlags.SidecarConfig, "sidecar-config", "", "Optional Hoop Sidecar config path to record in the profile")
	cmd.Flags().StringVar(&sandboxInitFlags.SidecarHost, "sidecar-host", "", "Optional DNS hostname for Sidecar listeners")
	cmd.Flags().BoolVar(&sandboxInitFlags.SkipCredentials, "skip-credentials", false, "Import profiles and write config without modifying provider keys")
	return cmd
}

func runSandboxInit(cmd *cobra.Command, args []string) error {
	agent, ok := sandboxAgents[args[0]]
	if !ok {
		return fmt.Errorf("unsupported sandbox agent %q. Supported agents: claude, omp", args[0])
	}

	if sandboxInitFlags.Local && strings.TrimSpace(sandboxInitFlags.Gateway) != "" {
		return errors.New("pass either --local or --gateway, not both")
	}

	image := strings.TrimSpace(sandboxInitFlags.Image)
	if image == "" {
		image = agent.ExampleImage
	}
	if filepath.IsAbs(image) || strings.HasPrefix(image, ".") ||
		strings.HasSuffix(image, ".tar") || strings.HasSuffix(image, ".tar.gz") || strings.HasSuffix(image, ".tgz") {
		return fmt.Errorf("--image must be an OCI image reference, for example %s", agent.ExampleImage)
	}

	presets, err := selectSandboxProviderPresets(agent, sandboxInitFlags.Providers)
	if err != nil {
		return err
	}

	workspace := strings.TrimSpace(sandboxInitFlags.Workspace)
	if workspace == "" || strings.HasPrefix(workspace, "-") {
		return errors.New("--workspace must be a non-empty workspace name, for example default")
	}

	// Read secrets and key files before any gateway work, so a missing file
	// fails early and a prompt does not run on the gateway timeout.
	requested, err := parseSandboxAuthFlags(sandboxInitFlags.Auth)
	if err != nil {
		return err
	}
	auths, err := resolveSandboxInitAuth(cmd, presets, requested, sandboxInitFlags.SkipCredentials, image)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var gatewayName string
	if sandboxInitFlags.Local {
		if err := ensureLocalSandboxStack(ctx, cmd.OutOrStdout()); err != nil {
			return err
		}
		gatewayName = sandboxLocalGatewayName
	} else {
		gatewayName, workspace, err = resolveSandboxGatewayAndWorkspace(sandboxInitFlags.Gateway, sandboxInitFlags.Workspace)
		if err != nil {
			return err
		}
	}

	client, err := newSandboxClient(gatewayName)
	if err != nil {
		return fmt.Errorf("connect to OpenShell gateway %q: %w.\nCheck its local configuration and credentials", gatewayName, err)
	}
	defer client.Close()

	if err := checkSandboxGateway(ctx, client); err != nil {
		return err
	}

	initCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	providerNames := make([]string, 0, len(presets))
	for i, preset := range presets {
		profile, profileChanged, err := upsertSandboxProviderProfile(initCtx, client.Providers().Profiles(), workspace, preset)
		if err != nil {
			return err
		}
		if profileChanged {
			fmt.Fprintf(cmd.OutOrStdout(), "Provider profile %s updated.\n", profile.ID)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "Provider profile %s unchanged.\n", profile.ID)
		}

		if !sandboxInitFlags.SkipCredentials {
			auth := auths[i]
			if auth.Method == nil {
				if err := checkSandboxInitProvider(initCtx, client.Providers(), workspace, profile.ID, preset); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Provider %s unchanged.\n", preset.DefaultProviderName)
			} else {
				if err := saveSandboxProviderAuth(initCtx, client.Providers(), workspace, profile, preset, auth); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Provider %s saved with %s.\n", preset.DefaultProviderName, auth.Method.DisplayName)
			}
		}
		providerNames = append(providerNames, preset.DefaultProviderName)
	}

	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return err
	}
	sandboxDir := filepath.Join(layout.Home, "sandbox")
	if err := os.MkdirAll(sandboxDir, 0o700); err != nil {
		return fmt.Errorf("create sandbox config directory %s: %w", sandboxDir, err)
	}

	profile := sandboxLaunchProfile{
		Gateway:       gatewayName,
		Workspace:     workspace,
		Image:         image,
		SidecarConfig: strings.TrimSpace(sandboxInitFlags.SidecarConfig),
		SidecarHost:   strings.TrimSpace(sandboxInitFlags.SidecarHost),
	}
	if len(providerNames) == 1 {
		profile.Provider = providerNames[0]
	} else {
		profile.Providers = providerNames
	}

	profilePath := filepath.Join(sandboxDir, agent.ProfileFile)
	profileChanged, err := writeSandboxLaunchProfile(profilePath, profile)
	if err != nil {
		return err
	}
	if profileChanged {
		fmt.Fprintf(cmd.OutOrStdout(), "Sandbox profile saved to %s.\n\nNext step: run `hoop sandbox run %s`.\n", profilePath, agent.ID)
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "Sandbox profile %s unchanged.\n\nNext step: run `hoop sandbox run %s`.\n", profilePath, agent.ID)
	}
	return nil
}

func selectSandboxProviderPresets(agent sandboxAgentSpec, requested []string) ([]sandboxProviderPreset, error) {
	if len(requested) == 0 {
		return []sandboxProviderPreset{agent.ProviderPresets[0]}, nil
	}
	allowed := make([]string, 0, len(agent.ProviderPresets))
	byKey := make(map[string]sandboxProviderPreset, len(agent.ProviderPresets))
	for _, p := range agent.ProviderPresets {
		allowed = append(allowed, p.Key)
		byKey[p.Key] = p
	}
	out := make([]sandboxProviderPreset, 0, len(requested))
	seen := make([]string, 0, len(requested))
	for _, raw := range requested {
		key := strings.ToLower(strings.TrimSpace(raw))
		preset, ok := byKey[key]
		if !ok {
			return nil, fmt.Errorf("unsupported provider %q for %s. Supported: %s", raw, agent.DisplayName, strings.Join(allowed, ", "))
		}
		if slices.Contains(seen, key) {
			continue
		}
		seen = append(seen, key)
		out = append(out, preset)
	}
	return out, nil
}

// parseSandboxAuthFlags reads --auth provider=method values, also comma
// separated, and refuses a provider named twice.
func parseSandboxAuthFlags(values []string) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range values {
		for _, pair := range strings.Split(v, ",") {
			key, method, ok := strings.Cut(pair, "=")
			key = strings.ToLower(strings.TrimSpace(key))
			if !ok || key == "" {
				return nil, fmt.Errorf("--auth %q must be provider=method", pair)
			}
			if _, dup := out[key]; dup {
				return nil, fmt.Errorf("--auth names provider %q more than once", key)
			}
			out[key] = strings.TrimSpace(method)
		}
	}
	return out, nil
}

// resolveSandboxInitAuth resolves the sign-in of each preset, in order.
// requested maps a provider key to an --auth method.
func resolveSandboxInitAuth(cmd *cobra.Command, presets []sandboxProviderPreset, requested map[string]string, skipCredentials bool, image string) ([]sandboxProviderAuth, error) {
	if skipCredentials {
		if len(requested) > 0 {
			return nil, errors.New("pass either --auth or --skip-credentials, not both")
		}
		return nil, nil
	}
	byKey := make(map[string]sandboxProviderPreset, len(presets))
	selected := make([]string, len(presets))
	for i, p := range presets {
		selected[i] = p.Key
		byKey[p.Key] = p
	}
	methods := make(map[string]string, len(requested))
	for _, raw := range slices.Sorted(maps.Keys(requested)) {
		key := strings.ToLower(strings.TrimSpace(raw))
		preset, ok := byKey[key]
		if !ok {
			return nil, fmt.Errorf("--auth names provider %q, which this run does not configure. Configured: %s", key, strings.Join(selected, ", "))
		}
		if _, dup := methods[key]; dup {
			return nil, fmt.Errorf("--auth names provider %q more than once", key)
		}
		method := strings.TrimSpace(requested[raw])
		if method == "" {
			return nil, fmt.Errorf("--auth %s= needs a sign-in method. One of: %s", key, preset.authMethodKeys())
		}
		// Reject an unknown method before any prompt for an earlier provider.
		if _, err := preset.requestedAuthMethod(method); err != nil {
			return nil, err
		}
		methods[key] = method
	}

	prompt := newSandboxTerminalPrompter(cmd)
	auths := make([]sandboxProviderAuth, len(presets))
	for i, p := range presets {
		auth, err := resolveSandboxProviderAuth(p, methods[p.Key], os.Getenv, prompt)
		if err != nil {
			return nil, err
		}
		if auth.Method != nil && auth.Method.Login {
			if prompt == nil {
				return nil, fmt.Errorf("--auth %s=%s signs in through a browser: run it in a terminal", p.Key, auth.Method.Key)
			}
			if auth.Secret, err = runSandboxClaudeLogin(cmd.Context(), image, cmd.InOrStdin(), cmd.ErrOrStderr()); err != nil {
				return nil, err
			}
			if err := auth.Method.Validate(auth.Secret); err != nil {
				return nil, fmt.Errorf("%s rejected: %w", auth.Method.DisplayName, err)
			}
		}
		auths[i] = auth
	}
	return auths, nil
}

// checkSandboxInitProvider confirms that a provider init keeps unchanged
// exists in OpenShell with the expected profile.
func checkSandboxInitProvider(ctx context.Context, providers openshell.ProviderInterface, workspace, profileID string, preset sandboxProviderPreset) error {
	existing, err := providers.Get(ctx, workspace, preset.DefaultProviderName)
	if err == nil {
		if existing.Type != profileID {
			return fmt.Errorf("existing provider %q has type %q, expected %q; delete it in OpenShell and re-run", preset.DefaultProviderName, existing.Type, profileID)
		}
		return nil
	}
	if !openshell.IsNotFound(err) {
		return fmt.Errorf("check provider %q: %w", preset.DefaultProviderName, err)
	}
	var envVars []string
	for _, m := range preset.AuthMethods {
		envVars = append(envVars, m.HostEnvVars...)
	}
	var hints []string
	if len(envVars) > 0 {
		hints = append(hints, "set "+strings.Join(envVars, " or "))
	}
	if len(preset.AuthMethods) > 1 {
		hints = append(hints, fmt.Sprintf("pass --auth %s=<method> (%s)", preset.Key, preset.authMethodKeys()))
	}
	hints = append(hints, "pass --skip-credentials")
	hint := hints[0]
	switch n := len(hints); {
	case n == 2:
		hint += " or " + hints[1]
	case n > 2:
		hint = strings.Join(hints[:n-1], ", ") + ", or " + hints[n-1]
	}
	return fmt.Errorf("provider %q is not configured in OpenShell: %s", preset.DefaultProviderName, hint)
}

func writeSandboxLaunchProfile(path string, profile sandboxLaunchProfile) (bool, error) {
	raw, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		return false, fmt.Errorf("encode sandbox profile: %w", err)
	}
	raw = append(raw, '\n')
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, raw) {
		return false, nil
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".sandbox-profile-*.tmp")
	if err != nil {
		return false, fmt.Errorf("create temp sandbox profile in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("set permissions on sandbox profile %s: %w", path, err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("write sandbox profile %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("close sandbox profile %s: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return false, fmt.Errorf("replace sandbox profile %s: %w", path, err)
	}
	cleanup = false
	return true, nil
}
