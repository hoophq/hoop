package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/client/upgrade"
	"github.com/spf13/cobra"
)

var sandboxLoginFlags = struct {
	Auth string
}{}

// newSandboxLoginCmd signs a developer in on a remote sandbox host. The
// credential goes to the developer's own workspace there, so only their
// sandboxes use it.
func newSandboxLoginCmd() *cobra.Command {
	login := &cobra.Command{
		Use:   "login <claude|github>",
		Short: "Store your Claude or GitHub credential on the sandbox host",
		Long: `Store a credential for your sandboxes on the remote sandbox host. It goes to
your own workspace there: only your sandboxes use it, and they get a
placeholder, never the value. Run ` + "`hoop sandbox enroll`" + ` first.

  claude  runs ` + "`claude setup-token`" + ` here: open its link, sign in, paste the code.
          --auth api-key asks for an Anthropic API key instead, --auth oauth
          for a token you made with ` + "`claude setup-token`" + `.
  github  asks for a GitHub token (or reads GITHUB_TOKEN). Use a fine-grained
          token limited to the repositories you work on, with Contents and
          Pull requests set to read and write.

Run it again to replace the credential. A new GitHub token reaches sandboxes
made after it; delete and run older ones again.`,
		Example:      "  hoop sandbox login claude\n  hoop sandbox login claude --auth api-key\n  hoop sandbox login github",
		ValidArgs:    []string{"claude", "github"},
		Args:         cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		SilenceUsage: true,
		RunE:         runSandboxLogin,
	}
	login.Flags().StringVar(&sandboxLoginFlags.Auth, "auth", "login", "Claude sign-in method. One of: login, oauth, api-key")
	return login
}

// loadSandboxEnrolledProfile reads the claude profile `hoop sandbox enroll`
// wrote; it may have no model credential yet.
func loadSandboxEnrolledProfile() (sandboxLaunchProfile, string, error) {
	var profile sandboxLaunchProfile
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return profile, "", err
	}
	path := filepath.Join(layout.Home, "sandbox", sandboxAgents["claude"].ProfileFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return profile, path, fmt.Errorf("this machine is not enrolled on a sandbox host (%w): run `hoop sandbox enroll --request` first", err)
	}
	if err := json.Unmarshal(raw, &profile); err != nil {
		return profile, path, fmt.Errorf("invalid %s: %w", path, err)
	}
	if profile.User == "" || profile.Gateway == "" || profile.Workspace == "" {
		return profile, path, fmt.Errorf("%s is not from `hoop sandbox enroll`. For a local gateway, use `hoop sandbox init claude`", path)
	}
	return profile, path, nil
}

// getSandboxHostProviderProfile reads a provider profile the host put in the
// developer's workspace. Only an OpenShell admin may import one, so a
// developer cannot widen where their credential goes.
func getSandboxHostProviderProfile(ctx context.Context, client *openshell.Client, workspace, id string) (*types.ProviderProfile, error) {
	p, err := client.Providers().Profiles().Get(ctx, workspace, id)
	if openshell.IsNotFound(err) {
		return nil, fmt.Errorf("the sandbox host has no provider profile %s for you: ask the host admin to run `hoop sandbox host init` again", id)
	}
	if err != nil {
		return nil, fmt.Errorf("read provider profile %q: %w", id, err)
	}
	return p, nil
}

func runSandboxLogin(cmd *cobra.Command, args []string) error {
	profile, profilePath, err := loadSandboxEnrolledProfile()
	if err != nil {
		return err
	}
	var save func(ctx context.Context) error
	switch args[0] {
	case "claude":
		preset := sandboxAgents["claude"].ProviderPresets[0]
		// No image: the sign-in runs the claude installed here, because the
		// sandbox image lives on the host.
		auths, err := resolveSandboxInitAuth(cmd, []sandboxProviderPreset{preset}, map[string]string{preset.Key: sandboxLoginFlags.Auth}, false, "")
		if err != nil {
			return err
		}
		save = func(ctx context.Context) error {
			client, err := newSandboxClient(profile.Gateway)
			if err != nil {
				return err
			}
			defer client.Close()
			if err := checkSandboxGateway(ctx, client); err != nil {
				return err
			}
			want, err := decodeEmbeddedProviderProfile(preset.ProfileYAML)
			if err != nil {
				return err
			}
			p, err := getSandboxHostProviderProfile(ctx, client, profile.Workspace, want.ID)
			if err != nil {
				return err
			}
			if err := saveSandboxProviderAuth(ctx, client.Providers(), profile.Workspace, *p, preset, auths[0]); err != nil {
				return err
			}
			profile.Provider, profile.Providers = preset.DefaultProviderName, nil
			if _, err := writeSandboxLaunchProfile(profilePath, profile); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Claude credential saved for %s's sandboxes (%s).\n", profile.User, auths[0].Method.DisplayName)
			return nil
		}
	case "github":
		if cmd.Flags().Changed("auth") {
			return errors.New("--auth applies to claude only")
		}
		token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
		if token == "" {
			prompt := newSandboxTerminalPrompter(cmd)
			if prompt == nil {
				return errors.New("set GITHUB_TOKEN, or run this command in a terminal to type the token")
			}
			if token, err = prompt.ReadSecret("GitHub token (input hidden): "); err != nil {
				return fmt.Errorf("read the GitHub token: %w", err)
			}
		}
		if token = strings.TrimSpace(token); token == "" {
			return errors.New("set GITHUB_TOKEN or type the token")
		}
		save = func(ctx context.Context) error {
			client, err := newSandboxClient(profile.Gateway)
			if err != nil {
				return err
			}
			defer client.Close()
			if err := checkSandboxGateway(ctx, client); err != nil {
				return err
			}
			p, err := getSandboxHostProviderProfile(ctx, client, profile.Workspace, sandboxGitHubProfileID)
			if err != nil {
				return err
			}
			if _, err := upsertSandboxProviderCredentials(ctx, client.Providers(), profile.Workspace, sandboxGitHubProvider, p.ID, map[string]string{"GITHUB_TOKEN": token}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "GitHub token saved for %s's sandboxes. They get a\nplaceholder, never the token. A sandbox made before this gets it after\n`hoop sandbox delete` and a new run.\n", profile.User)
			return nil
		}
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return save(opCtx)
}

// sandboxGitHubProfile lets git and gh read with the developer's token;
// push needs the per-sandbox rule for the cloned repository.
func sandboxGitHubProfile() types.ProviderProfile {
	allow := func(method, path string) types.L7Rule {
		return types.L7Rule{Allow: &types.L7Allow{Method: method, Path: path}}
	}
	return types.ProviderProfile{
		ID:          sandboxGitHubProfileID,
		DisplayName: "GitHub for Hoop sandboxes",
		Description: "Clone and fetch any repository the token reads; push needs the sandbox's own rule.",
		Category:    types.ProfileCategorySourceControl,
		Credentials: []types.ProfileCredential{{
			Name:        "api_token",
			Description: "GitHub token",
			EnvVars:     []string{"GITHUB_TOKEN", "GH_TOKEN"},
			Required:    true,
			AuthStyle:   "bearer",
			HeaderName:  "authorization",
		}},
		Discovery: types.ProfileDiscovery{Credentials: []string{"api_token"}},
		Endpoints: []types.NetworkEndpoint{
			{Host: "api.github.com", Port: 443, Protocol: "rest", Access: types.NetworkAccessPresetReadOnly, Enforcement: types.NetworkEnforcementModeEnforce},
			{Host: "github.com", Port: 443, Protocol: "rest", Enforcement: types.NetworkEnforcementModeEnforce, Rules: []types.L7Rule{
				allow("GET", "**"), allow("HEAD", "**"), allow("POST", "/**/git-upload-pack"),
			}},
		},
		Binaries: []types.NetworkBinary{{Path: "/usr/bin/gh"}, {Path: "/usr/bin/git"}},
	}
}
