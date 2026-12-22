package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/hoophq/hoop/client/upgrade"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
)

// Editors (VS Code and Cursor Remote-SSH) and `ssh -L` reach a sandbox with
// OpenSSH: `hoop sandbox ssh-config` writes a host entry whose ProxyCommand,
// `hoop sandbox ssh-proxy`, carries the SSH bytes over the authenticated
// OpenShell tunnel. Nothing listens on the developer's machine or the host.

var sandboxEditorFlags = struct {
	Gateway   string
	Workspace string
}{}

func newSandboxSSHConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ssh-config [NAME]",
		Short: "Add an SSH host entry for a sandbox, for editors and port forwards",
		Long: `Write an OpenSSH host entry for a sandbox to ~/.hoop/sandbox/ssh_config and
its host key to ~/.hoop/sandbox/known_hosts. With no name, use the sandbox of
this repository and branch.

Add this line once at the top of ~/.ssh/config:
  Include ~/.hoop/sandbox/ssh_config

Then connect VS Code or Cursor (Remote-SSH) to the host name it prints, or
forward a port: ssh -N -L 3000:localhost:3000 <host name>`,
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE:         runSandboxSSHConfig,
	}
	cmd.Flags().StringVar(&sandboxEditorFlags.Gateway, "gateway", "", "OpenShell gateway name (defaults to the enrolled or active gateway)")
	cmd.Flags().StringVar(&sandboxEditorFlags.Workspace, "workspace", "default", "OpenShell workspace name")
	return cmd
}

func newSandboxSSHProxyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "ssh-proxy NAME",
		Short:        "Carry an SSH connection to a sandbox over stdin and stdout",
		Long:         "Used as the ProxyCommand of the entry `hoop sandbox ssh-config` writes.",
		Hidden:       true,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE:         runSandboxSSHProxy,
	}
	cmd.Flags().StringVar(&sandboxEditorFlags.Gateway, "gateway", "", "OpenShell gateway name")
	cmd.Flags().StringVar(&sandboxEditorFlags.Workspace, "workspace", "default", "OpenShell workspace name")
	return cmd
}

var sandboxNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func runSandboxSSHProxy(cmd *cobra.Command, args []string) error {
	name := strings.TrimSpace(args[0])
	if !sandboxNameRE.MatchString(name) {
		return fmt.Errorf("invalid sandbox name %q", name)
	}
	scope, err := resolveSandboxManageScope(cmd, sandboxEditorFlags.Gateway, sandboxEditorFlags.Workspace)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(scope.Gateway)
	if err != nil {
		return err
	}
	defer client.Close()
	sb, err := getManagedSandbox(ctx, client, scope, name)
	if err != nil {
		return err
	}
	if err := resumeSandbox(ctx, cmd.ErrOrStderr(), client, scope.Workspace, sb); err != nil {
		return err
	}
	// ssh reads the saved key after this proxy sends the first bytes.
	if err := refreshSandboxHostKey(ctx, client, scope, name); err != nil {
		return err
	}
	tunnel, err := client.SSH().Tunnel(ctx, scope.Workspace, name, 22)
	if err != nil {
		return sandboxCommandError(ctx, "open the tunnel", err)
	}
	defer tunnel.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(tunnel, cmd.InOrStdin()); done <- struct{}{} }()
	go func() { _, _ = io.Copy(cmd.OutOrStdout(), tunnel); done <- struct{}{} }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}

func getManagedSandbox(ctx context.Context, client *openshell.Client, scope sandboxManageScope, name string) (*openshell.Sandbox, error) {
	getCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sb, err := client.Sandboxes().Get(getCtx, scope.Workspace, name)
	if err != nil {
		return nil, sandboxCommandError(ctx, "look up the sandbox", err)
	}
	if err := scope.check(sb); err != nil {
		return nil, err
	}
	return sb, nil
}

func runSandboxSSHConfig(cmd *cobra.Command, args []string) error {
	scope, err := resolveSandboxManageScope(cmd, sandboxEditorFlags.Gateway, sandboxEditorFlags.Workspace)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(scope.Gateway)
	if err != nil {
		return err
	}
	defer client.Close()

	var sb *openshell.Sandbox
	if len(args) == 1 {
		sb, err = getManagedSandbox(ctx, client, scope, strings.TrimSpace(args[0]))
	} else {
		sb, err = currentRepoSandbox(ctx, client, scope)
	}
	if err != nil {
		return err
	}
	if err := resumeSandbox(ctx, cmd.ErrOrStderr(), client, scope.Workspace, sb); err != nil {
		return err
	}
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return err
	}
	dir := filepath.Join(layout.Home, "sandbox")
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := refreshSandboxHostKey(ctx, client, scope, sb.Name); err != nil {
		return err
	}
	knownHosts := filepath.Join(dir, sandboxKnownHostsFile)
	workdir := sb.Annotations[sandboxWorkdirAnnot]
	gatewayArgs := fmt.Sprintf(" --gateway %s --workspace %s", scope.Gateway, scope.Workspace)
	entry := fmt.Sprintf(`Host %[1]s
  User %[2]s
  ProxyCommand "%[3]s" sandbox ssh-proxy %[1]s%[4]s
  HostKeyAlias %[1]s
  UserKnownHostsFile "%[5]s"
  StrictHostKeyChecking yes
  ServerAliveInterval 30
`, sb.Name, sandboxSSHUser, exe, gatewayArgs, knownHosts)
	configPath := filepath.Join(dir, "ssh_config")
	if err := upsertSandboxSSHFile(configPath, sb.Name, entry); err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "SSH host %s written to %s.\n", sb.Name, configPath)
	if home, err := os.UserHomeDir(); err == nil {
		if raw, err := os.ReadFile(filepath.Join(home, ".ssh", "config")); err != nil || !strings.Contains(string(raw), configPath) && !strings.Contains(string(raw), "~/.hoop/sandbox/ssh_config") {
			fmt.Fprintf(out, "\nAdd this line once at the top of ~/.ssh/config:\n  Include %s\n", configPath)
		}
	}
	fmt.Fprintf(out, "\nEditor: Remote-SSH, connect to %s, open %s.\nPort:   ssh -N -L 3000:localhost:3000 %s\n", sb.Name, firstNonEmpty(workdir, "/workspace"), sb.Name)
	return nil
}

const sandboxKnownHostsFile = "known_hosts"

// refreshSandboxHostKey saves the sandbox's SSH host key when the saved one is
// not the one the gateway publishes. A sandbox deleted and made again for the
// same branch has the same name and a new key.
func refreshSandboxHostKey(ctx context.Context, client *openshell.Client, scope sandboxManageScope, name string) error {
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return err
	}
	path := filepath.Join(layout.Home, "sandbox", sandboxKnownHostsFile)
	sb, err := getManagedSandbox(ctx, client, scope, name)
	if err != nil {
		return err
	}
	if savedSandboxHostKey(path, name) == sb.HostKeyFingerprint && sb.HostKeyFingerprint != "" {
		return nil
	}
	key, err := sandboxSSHHostKey(ctx, client, scope.Workspace, name)
	if err != nil {
		return sandboxCommandError(ctx, "read the sandbox SSH host key", err)
	}
	return upsertSandboxSSHFile(path, name, name+" "+strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))+"\n")
}

// savedSandboxHostKey returns the fingerprint of the saved key, or "".
func savedSandboxHostKey(path, name string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(raw)) {
		if key, ok := strings.CutPrefix(line, name+" "); ok {
			if pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key)); err == nil {
				return ssh.FingerprintSHA256(pub)
			}
		}
	}
	return ""
}

// sandboxSSHHostKey returns the sandbox's SSH host key after it checks the key
// against the fingerprint the gateway published.
func sandboxSSHHostKey(ctx context.Context, client *openshell.Client, workspace, name string) (ssh.PublicKey, error) {
	var got ssh.PublicKey
	dialCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	sc, err := dialSandboxSSHWithKey(dialCtx, client, workspace, name, func(k ssh.PublicKey) { got = k })
	if err != nil {
		return nil, err
	}
	_ = sc.Close()
	if got == nil {
		return nil, errors.New("no host key")
	}
	return got, nil
}

// upsertSandboxSSHFile replaces the block of one sandbox in a file that holds
// one block per sandbox, between marker comments.
func upsertSandboxSSHFile(path, name, block string) error {
	begin, end := "# hoop sandbox "+name+" begin\n", "# hoop sandbox "+name+" end\n"
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	text := string(raw)
	if i := strings.Index(text, begin); i >= 0 {
		if j := strings.Index(text[i:], end); j >= 0 {
			text = text[:i] + text[i+j+len(end):]
		}
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += begin + block + end
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_, err = writeFileAtomicIfChanged(path, []byte(text), 0o600)
	return err
}
