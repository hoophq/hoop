package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"golang.org/x/term"
)

var sandboxInitFlags = struct {
	Local           bool
	Gateway         string
	Workspace       string
	Image           string
	Providers       []string
	SidecarConfig   string
	SidecarHost     string
	SkipCredentials bool
}{}

func newSandboxInitCmd() *cobra.Command {
	const example = "  hoop sandbox init claude --local\n  hoop sandbox init omp --local --providers anthropic,openai,vertex\n  hoop sandbox init claude --gateway dev"
	cmd := &cobra.Command{
		Use:   "init <agent>",
		Short: "Initialize an OpenShell sandbox profile",
		Long: `Import Hoop's embedded provider profiles into an OpenShell gateway,
optionally configure provider credentials, and write ~/.hoop/sandbox/<agent>.json.

Pass --local to automatically download OpenShell, generate local mTLS/JWT
certificates, and start a local OpenShell gateway and Hoop middleware backed by
Docker. Credentials are sent directly to the OpenShell gateway and are never
written to <agent>.json.`,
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
	for _, preset := range presets {
		profileID, profileChanged, err := upsertSandboxProviderProfile(initCtx, client.Providers().Profiles(), workspace, preset)
		if err != nil {
			return err
		}
		if profileChanged {
			fmt.Fprintf(cmd.OutOrStdout(), "Provider profile %s updated.\n", profileID)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "Provider profile %s unchanged.\n", profileID)
		}

		if !sandboxInitFlags.SkipCredentials {
			saved, err := ensureSandboxInitProvider(initCtx, cmd, client.Providers(), workspace, profileID, preset)
			if err != nil {
				return err
			}
			if saved {
				fmt.Fprintf(cmd.OutOrStdout(), "Provider %s saved.\n", preset.DefaultProviderName)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "Provider %s unchanged.\n", preset.DefaultProviderName)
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

func ensureSandboxInitProvider(ctx context.Context, cmd *cobra.Command, providers openshell.ProviderInterface, workspace, profileID string, preset sandboxProviderPreset) (bool, error) {
	secret := strings.TrimSpace(os.Getenv(preset.CredentialEnvVar))
	if secret == "" {
		if file, ok := cmd.InOrStdin().(*os.File); ok && term.IsTerminal(int(file.Fd())) {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s (%s, hidden, Enter to keep existing): ", preset.DisplayName, preset.CredentialEnvVar)
			raw, err := term.ReadPassword(int(file.Fd()))
			fmt.Fprintln(cmd.ErrOrStderr())
			if err != nil {
				return false, fmt.Errorf("read %s: %w", preset.CredentialEnvVar, err)
			}
			secret = strings.TrimSpace(string(raw))
		}
	}
	if secret == "" {
		existing, err := providers.Get(ctx, workspace, preset.DefaultProviderName)
		if err == nil {
			if existing.Type != profileID {
				return false, fmt.Errorf("existing provider %q has type %q, expected %q; delete it in OpenShell and re-run", preset.DefaultProviderName, existing.Type, profileID)
			}
			return false, nil
		}
		if !openshell.IsNotFound(err) {
			return false, fmt.Errorf("check provider %q: %w", preset.DefaultProviderName, err)
		}
		return false, fmt.Errorf("provider %q is not configured in OpenShell: set %s or pass --skip-credentials", preset.DefaultProviderName, preset.CredentialEnvVar)
	}

	if existing, err := providers.Get(ctx, workspace, preset.DefaultProviderName); err == nil && existing.Type != profileID {
		return false, fmt.Errorf("existing provider %q has type %q, expected %q; delete it in OpenShell and re-run", preset.DefaultProviderName, existing.Type, profileID)
	}
	for attempt := range 3 {
		_, err := providers.Ensure(ctx, workspace, &openshell.Provider{
			Name: preset.DefaultProviderName,
			Type: profileID,
			Spec: openshell.ProviderSpec{
				Credentials:      map[string]string{preset.CredentialEnvVar: secret},
				ProfileWorkspace: workspace,
			},
		})
		if err == nil {
			return true, nil
		}
		if (openshell.IsAlreadyExists(err) || openshell.IsConflict(err)) && attempt < 2 {
			continue
		}
		return false, fmt.Errorf("save provider %q in OpenShell: %w", preset.DefaultProviderName, err)
	}
	return false, fmt.Errorf("save provider %q in OpenShell: concurrent updates did not settle", preset.DefaultProviderName)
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
