package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	openshellgateway "github.com/ai-openshell/sdk-go/openshell/v1/gateway"
	"github.com/hoophq/hoop/client/cmd/styles"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const (
	sandboxManagedLabelKey = "hoop.dev/managed"
	sandboxAgentLabelKey   = "hoop.dev/agent"
	sandboxManagedSelector = sandboxManagedLabelKey + "=true"
)

var sandboxListFlags = struct {
	Gateway   string
	Workspace string
	Output    string
}{}

var sandboxDeleteFlags = struct {
	Gateway   string
	Workspace string
	All       bool
	Yes       bool
}{}

func newSandboxListCmd() *cobra.Command {
	const example = "  hoop sandbox list\n  hoop sandbox list --gateway dev -o json"
	cmd := &cobra.Command{
		Use:          "list",
		Aliases:      []string{"ls"},
		Short:        "List managed OpenShell sandboxes",
		Long:         "List OpenShell sandboxes created by Hoop in the selected workspace.",
		Example:      example,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxList,
	}
	cmd.Flags().StringVar(&sandboxListFlags.Gateway, "gateway", "", "OpenShell gateway name (defaults to the active gateway)")
	cmd.Flags().StringVar(&sandboxListFlags.Workspace, "workspace", "default", "OpenShell workspace name")
	cmd.Flags().StringVarP(&sandboxListFlags.Output, "output", "o", "table", "Output format. One of: (table|json)")
	return cmd
}

func newSandboxDeleteCmd() *cobra.Command {
	const example = "  hoop sandbox delete hoop-c-abc123def456\n  hoop sandbox delete --all --yes"
	cmd := &cobra.Command{
		Use:   "delete [NAME...]",
		Short: "Delete managed OpenShell sandboxes",
		Long: `Delete named sandboxes or every Hoop-managed sandbox in a workspace.
Safe to retry: sandboxes that are already absent succeed without error.`,
		Example:      example,
		SilenceUsage: true,
		RunE:         runSandboxDelete,
	}
	cmd.Flags().StringVar(&sandboxDeleteFlags.Gateway, "gateway", "", "OpenShell gateway name (defaults to the active gateway)")
	cmd.Flags().StringVar(&sandboxDeleteFlags.Workspace, "workspace", "default", "OpenShell workspace name")
	cmd.Flags().BoolVar(&sandboxDeleteFlags.All, "all", false, "Delete all Hoop-managed sandboxes in the workspace")
	cmd.Flags().BoolVarP(&sandboxDeleteFlags.Yes, "yes", "y", false, "Skip confirmation prompt when deleting with --all")
	return cmd
}

func resolveSandboxGatewayAndWorkspace(gatewayFlag, workspaceFlag string) (string, string, error) {
	gatewayName := strings.TrimSpace(gatewayFlag)
	gwCfg, err := openshellgateway.LoadConfig(gatewayName)
	if err != nil {
		if gatewayName == "" {
			return "", "", fmt.Errorf("no active OpenShell gateway found: %w.\nPass --gateway NAME or configure a local OpenShell gateway", err)
		}
		return "", "", fmt.Errorf("load OpenShell gateway %q: %w.\nCheck ~/.config/openshell/gateways/%s", gatewayName, err, gatewayName)
	}
	if gatewayName == "" {
		gatewayName = gwCfg.Name
	}
	workspace := strings.TrimSpace(workspaceFlag)
	if workspace == "" || strings.HasPrefix(workspace, "-") {
		return "", "", errors.New("--workspace must be a non-empty workspace name, for example default")
	}
	return gatewayName, workspace, nil
}

func runSandboxList(cmd *cobra.Command, _ []string) error {
	format := strings.ToLower(strings.TrimSpace(sandboxListFlags.Output))
	if format != "table" && format != "json" {
		return fmt.Errorf("--output must be table or json, got %q", sandboxListFlags.Output)
	}
	gatewayName, workspace, err := resolveSandboxGatewayAndWorkspace(sandboxListFlags.Gateway, sandboxListFlags.Workspace)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(gatewayName)
	if err != nil {
		return fmt.Errorf("connect to OpenShell gateway %q: %w.\nCheck its local configuration and credentials", gatewayName, err)
	}
	defer client.Close()

	listCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sandboxes, err := client.Sandboxes().ListAll(listCtx, workspace, openshell.ListOptions{
		LabelSelector: sandboxManagedSelector,
	})
	if err != nil {
		return sandboxCommandError(ctx, "list managed sandboxes", err)
	}
	slices.SortFunc(sandboxes, func(a, b *openshell.Sandbox) int {
		return strings.Compare(a.Name, b.Name)
	})

	if format == "json" {
		items := make([]map[string]string, 0, len(sandboxes))
		for _, sb := range sandboxes {
			items = append(items, map[string]string{
				"name":      sb.Name,
				"agent":     sb.Labels[sandboxAgentLabelKey],
				"phase":     string(sb.Status.Phase),
				"workspace": workspace,
				"gateway":   gatewayName,
				"created":   sb.CreatedAt.UTC().Format(time.RFC3339),
			})
		}
		raw, err := json.MarshalIndent(items, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
		return err
	}

	if len(sandboxes) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No managed sandboxes running. Try `hoop sandbox run claude` or `hoop sandbox run omp`.")
		return nil
	}

	rows := make([][]string, 0, len(sandboxes))
	for _, sb := range sandboxes {
		agent := sb.Labels[sandboxAgentLabelKey]
		if agent == "" {
			agent = "unknown"
		}
		created := "-"
		if !sb.CreatedAt.IsZero() {
			created = sb.CreatedAt.UTC().Format(time.RFC3339)
		}
		rows = append(rows, []string{sb.Name, agent, string(sb.Status.Phase), workspace, created})
	}
	fmt.Fprintln(cmd.OutOrStdout(), styles.RenderTable([]string{"NAME", "AGENT", "PHASE", "WORKSPACE", "CREATED"}, rows))
	return nil
}

func runSandboxDelete(cmd *cobra.Command, args []string) error {
	if sandboxDeleteFlags.All && len(args) > 0 {
		return errors.New("pass either sandbox names or --all, not both")
	}
	if !sandboxDeleteFlags.All && len(args) == 0 {
		return errors.New("specify at least one sandbox name, or pass --all. Run `hoop sandbox list`")
	}
	gatewayName, workspace, err := resolveSandboxGatewayAndWorkspace(sandboxDeleteFlags.Gateway, sandboxDeleteFlags.Workspace)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(gatewayName)
	if err != nil {
		return fmt.Errorf("connect to OpenShell gateway %q: %w.\nCheck its local configuration and credentials", gatewayName, err)
	}
	defer client.Close()

	targets := make([]string, 0, len(args))
	if sandboxDeleteFlags.All {
		listCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		sandboxes, err := client.Sandboxes().ListAll(listCtx, workspace, openshell.ListOptions{
			LabelSelector: sandboxManagedSelector,
		})
		cancel()
		if err != nil {
			return sandboxCommandError(ctx, "list managed sandboxes", err)
		}
		if len(sandboxes) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "No managed sandboxes to delete.")
			return nil
		}
		for _, sb := range sandboxes {
			targets = append(targets, sb.Name)
		}
		slices.Sort(targets)
		if !sandboxDeleteFlags.Yes {
			ok, err := confirmSandboxBulkDelete(cmd, targets)
			if err != nil {
				return err
			}
			if !ok {
				fmt.Fprintln(cmd.OutOrStdout(), "Deletion canceled.")
				return nil
			}
		}
	} else {
		for _, raw := range args {
			name := strings.TrimSpace(raw)
			if name == "" || strings.HasPrefix(name, "-") {
				return fmt.Errorf("invalid sandbox name %q", raw)
			}
			if !slices.Contains(targets, name) {
				targets = append(targets, name)
			}
		}
	}

	var errs []error
	for _, name := range targets {
		delCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if !sandboxDeleteFlags.All {
			sb, err := client.Sandboxes().Get(delCtx, workspace, name)
			if err != nil {
				cancel()
				if openshell.IsNotFound(err) {
					fmt.Fprintf(cmd.OutOrStdout(), "Sandbox %s already absent.\n", name)
					continue
				}
				errs = append(errs, fmt.Errorf("check sandbox %s: %w", name, err))
				continue
			}
			if sb.Labels[sandboxManagedLabelKey] != "true" {
				cancel()
				errs = append(errs, fmt.Errorf("refusing to delete sandbox %s: not managed by Hoop (missing label %s=true)", name, sandboxManagedLabelKey))
				continue
			}
		}
		existed, err := deleteSandboxIdempotent(delCtx, client.Sandboxes(), workspace, name)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("delete sandbox %s: %w", name, err))
			continue
		}
		if existed {
			fmt.Fprintf(cmd.OutOrStdout(), "Sandbox %s deleted.\n", name)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "Sandbox %s already absent.\n", name)
		}
	}
	return errors.Join(errs...)
}

func confirmSandboxBulkDelete(cmd *cobra.Command, names []string) (bool, error) {
	file, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return false, errors.New("refusing to delete all sandboxes without a terminal. Re-run with --yes")
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Delete %d managed sandbox(es) (%s)? [y/N] ", len(names), strings.Join(names, ", "))
	line, err := bufio.NewReader(file).ReadString('\n')
	if err != nil && len(line) == 0 {
		return false, nil
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}
