package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	openshellgateway "github.com/ai-openshell/sdk-go/openshell/v1/gateway"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/client/cmd/styles"
	"github.com/hoophq/hoop/client/upgrade"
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

var sandboxStopFlags = struct {
	Gateway   string
	Workspace string
}{}

func newSandboxListCmd() *cobra.Command {
	const example = "  hoop sandbox list\n  hoop sandbox list --gateway dev -o json"
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List managed OpenShell sandboxes",
		Long: `List OpenShell sandboxes created by Hoop in the selected workspace. On an
enrolled machine, it lists only your own sandboxes on the enrolled host.

The list says when the host stopped a sandbox for being idle, and names
sandboxes whose branch is merged on GitHub (public repositories only).`,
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
	const example = "  hoop sandbox delete\n  hoop sandbox delete hoop-c-abc123def456\n  hoop sandbox delete --all --yes"
	cmd := &cobra.Command{
		Use:   "delete [NAME...]",
		Short: "Delete managed OpenShell sandboxes",
		Long: `Delete named sandboxes, or every Hoop-managed sandbox in a workspace. With no
name, in a git repository, delete the sandbox of this repository and branch;
it asks first when that sandbox holds work that is not pushed, or cannot say.
Safe to retry: sandboxes that are already absent succeed without error.`,
		Example:      example,
		SilenceUsage: true,
		RunE:         runSandboxDelete,
	}
	cmd.Flags().StringVar(&sandboxDeleteFlags.Gateway, "gateway", "", "OpenShell gateway name (defaults to the active gateway)")
	cmd.Flags().StringVar(&sandboxDeleteFlags.Workspace, "workspace", "default", "OpenShell workspace name")
	cmd.Flags().BoolVar(&sandboxDeleteFlags.All, "all", false, "Delete all Hoop-managed sandboxes in the workspace")
	cmd.Flags().BoolVarP(&sandboxDeleteFlags.Yes, "yes", "y", false, "Skip the confirmation prompt")
	return cmd
}

func newSandboxStopCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stop [NAME]",
		Short: "Stop a sandbox and keep its files",
		Long: `Stop a sandbox. Its repository and the agent's conversation stay; the next
` + "`hoop sandbox run`" + ` in the same repository and branch starts it again and
resumes the conversation. With no name, stop the sandbox of this repository
and branch.`,
		Example:      "  hoop sandbox stop\n  hoop sandbox stop hoop-c-abc123def456",
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE:         runSandboxStop,
	}
	cmd.Flags().StringVar(&sandboxStopFlags.Gateway, "gateway", "", "OpenShell gateway name (defaults to the enrolled or active gateway)")
	cmd.Flags().StringVar(&sandboxStopFlags.Workspace, "workspace", "default", "OpenShell workspace name")
	return cmd
}

// sandboxManageScope is where list, stop and delete act. On an enrolled
// machine the Claude launch profile names the host and the developer, so
// these commands see only that developer's sandboxes.
type sandboxManageScope struct {
	Gateway   string
	Workspace string
	Owner     string
}

func (s sandboxManageScope) selector() string {
	if s.Owner == "" {
		return sandboxManagedSelector
	}
	return sandboxManagedSelector + "," + sandboxOwnerLabelKey + "=" + s.Owner
}

// check refuses a sandbox Hoop did not create, or one another developer owns.
func (s sandboxManageScope) check(sb *openshell.Sandbox) error {
	if sb.Labels[sandboxManagedLabelKey] != "true" {
		return fmt.Errorf("sandbox %s is not managed by Hoop (missing label %s=true)", sb.Name, sandboxManagedLabelKey)
	}
	if s.Owner != "" && sb.Labels[sandboxOwnerLabelKey] != s.Owner {
		return fmt.Errorf("sandbox %s belongs to another developer", sb.Name)
	}
	return nil
}

func resolveSandboxManageScope(cmd *cobra.Command, gatewayFlag, workspaceFlag string) (sandboxManageScope, error) {
	gatewayFlag = strings.TrimSpace(gatewayFlag)
	if layout, err := upgrade.DefaultLayout(); err == nil {
		path := filepath.Join(layout.Home, "sandbox", sandboxAgents["claude"].ProfileFile)
		profile, _, err := loadSandboxLaunchProfile(sandboxAgents["claude"], path)
		if err != nil {
			// Enrolled but not signed in yet: list and delete still work.
			profile, _, err = loadSandboxEnrolledProfile()
		}
		// Naming the enrolled gateway keeps the developer's scope.
		if err == nil && (gatewayFlag == "" || gatewayFlag == profile.Gateway) {
			scope := sandboxManageScope{Gateway: profile.Gateway, Workspace: profile.Workspace, Owner: profile.User}
			if cmd.Flags().Changed("workspace") {
				scope.Workspace = strings.TrimSpace(workspaceFlag)
			}
			return scope, nil
		}
	}
	gatewayName, workspace, err := resolveSandboxGatewayAndWorkspace(gatewayFlag, workspaceFlag)
	return sandboxManageScope{Gateway: gatewayName, Workspace: workspace}, err
}

var errNoRepoSandbox = errors.New("no sandbox")

// currentRepoSandbox returns the sandbox of the git repository and branch in
// the working directory, for stop and delete with no name.
func currentRepoSandbox(ctx context.Context, client *openshell.Client, scope sandboxManageScope) (*openshell.Sandbox, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	repo, err := detectSandboxRepo(cwd)
	if err != nil {
		return nil, err
	}
	if repo == nil {
		return nil, errors.New("not in a git repository: name the sandbox. Run `hoop sandbox list`")
	}
	for _, id := range []string{"claude", "omp"} {
		name := repo.SandboxName(sandboxAgents[id].SandboxPrefix, scope.Owner)
		getCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		sb, err := client.Sandboxes().Get(getCtx, scope.Workspace, name)
		cancel()
		if err == nil {
			return sb, nil
		}
		if !openshell.IsNotFound(err) {
			return nil, sandboxCommandError(ctx, "look up the sandbox", err)
		}
	}
	return nil, fmt.Errorf("%w for %s on %s. Run `hoop sandbox list`", errNoRepoSandbox, repo.Slug(), repo.BranchLabel())
}

func runSandboxStop(cmd *cobra.Command, args []string) error {
	scope, err := resolveSandboxManageScope(cmd, sandboxStopFlags.Gateway, sandboxStopFlags.Workspace)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(scope.Gateway)
	if err != nil {
		return fmt.Errorf("connect to OpenShell gateway %q: %w.\nCheck its local configuration and credentials", scope.Gateway, err)
	}
	defer client.Close()

	var sb *openshell.Sandbox
	if len(args) == 1 {
		getCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		sb, err = client.Sandboxes().Get(getCtx, scope.Workspace, strings.TrimSpace(args[0]))
		cancel()
		if err != nil {
			return sandboxCommandError(ctx, "look up the sandbox", err)
		}
	} else if sb, err = currentRepoSandbox(ctx, client, scope); err != nil {
		return err
	}
	if err := scope.check(sb); err != nil {
		return fmt.Errorf("refusing to stop: %w", err)
	}
	if sb.Status.Phase == types.SandboxStopped {
		fmt.Fprintf(cmd.OutOrStdout(), "Sandbox %s is already stopped.\n", sb.Name)
		return nil
	}
	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := client.Sandboxes().Stop(stopCtx, scope.Workspace, sb.Name); err != nil && !openshell.IsConflict(err) {
		return sandboxCommandError(ctx, "stop the sandbox", err)
	}
	if _, err := client.Sandboxes().WaitStopped(stopCtx, scope.Workspace, sb.Name); err != nil {
		return sandboxCommandError(ctx, "wait for the sandbox to stop", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Sandbox %s stopped. Its files stay; `hoop sandbox run` in the same repository and branch starts it again.\n", sb.Name)
	return nil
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
	scope, err := resolveSandboxManageScope(cmd, sandboxListFlags.Gateway, sandboxListFlags.Workspace)
	if err != nil {
		return err
	}
	gatewayName, workspace := scope.Gateway, scope.Workspace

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
		LabelSelector: scope.selector(),
	})
	if err != nil {
		return sandboxCommandError(ctx, "list managed sandboxes", err)
	}
	slices.SortFunc(sandboxes, func(a, b *openshell.Sandbox) int {
		return strings.Compare(a.Name, b.Name)
	})

	merged := findMergedSandboxes(ctx, client, sandboxes)

	if format == "json" {
		items := make([]map[string]string, 0, len(sandboxes))
		for _, sb := range sandboxes {
			item := map[string]string{
				"name":      sb.Name,
				"agent":     sb.Labels[sandboxAgentLabelKey],
				"phase":     string(sb.Status.Phase),
				"repo":      sb.Annotations[sandboxRepoAnnotation],
				"branch":    sb.Annotations[sandboxBranchAnnot],
				"workspace": workspace,
				"gateway":   gatewayName,
				"created":   sb.CreatedAt.UTC().Format(time.RFC3339),
			}
			if at, ok := sandboxIdleStoppedAt(sb); ok {
				item["idle_stopped"] = at.UTC().Format(time.RFC3339)
			}
			if m := merged[sb.Name]; m != nil {
				item["merged_pull_request"] = strconv.Itoa(m.PR.Number)
				item["unpushed_work"] = sandboxPendingWork(m.Work.Ahead, m.Work.Dirty)
				if !m.Work.Known {
					item["unpushed_work"] = "unknown"
				}
			}
			items = append(items, item)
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
		repo, branch := sb.Annotations[sandboxRepoAnnotation], sb.Annotations[sandboxBranchAnnot]
		if repo == "" {
			repo, branch = "-", "-"
		}
		phase := string(sb.Status.Phase)
		if _, ok := sandboxIdleStoppedAt(sb); ok {
			phase += " (idle)"
		}
		rows = append(rows, []string{sb.Name, agent, repo, branch, phase, created})
	}
	fmt.Fprintln(cmd.OutOrStdout(), styles.RenderTable([]string{"NAME", "AGENT", "REPOSITORY", "BRANCH", "PHASE", "CREATED"}, rows))
	for _, sb := range sandboxes {
		if at, ok := sandboxIdleStoppedAt(sb); ok {
			fmt.Fprintf(cmd.OutOrStdout(), "%s stopped for being idle at %s.\n", sb.Name, at.UTC().Format(time.RFC3339))
		}
	}
	for _, sb := range sandboxes {
		if m := merged[sb.Name]; m != nil {
			fmt.Fprintln(cmd.OutOrStdout())
			m.write(cmd.OutOrStdout(), sb)
		}
	}
	return nil
}

func runSandboxDelete(cmd *cobra.Command, args []string) error {
	if sandboxDeleteFlags.All && len(args) > 0 {
		return errors.New("pass either sandbox names or --all, not both")
	}
	scope, err := resolveSandboxManageScope(cmd, sandboxDeleteFlags.Gateway, sandboxDeleteFlags.Workspace)
	if err != nil {
		return err
	}
	gatewayName, workspace := scope.Gateway, scope.Workspace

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
			LabelSelector: scope.selector(),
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
	} else if len(args) == 0 {
		sb, err := currentRepoSandbox(ctx, client, scope)
		if err != nil {
			return err
		}
		if !sandboxDeleteFlags.Yes {
			if warning := sandboxDeleteWarning(ctx, client, sb); warning != "" {
				ok, err := confirmSandboxDelete(cmd, warning+" Delete it anyway? [y/N] ")
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(cmd.OutOrStdout(), "Deletion canceled.")
					return nil
				}
			}
		}
		targets = append(targets, sb.Name)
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
			if err := scope.check(sb); err != nil {
				cancel()
				errs = append(errs, fmt.Errorf("refusing to delete: %w", err))
				continue
			}
			if len(args) > 0 && !sandboxDeleteFlags.Yes {
				if warning := sandboxDeleteWarning(ctx, client, sb); warning != "" {
					ok, err := confirmSandboxDelete(cmd, warning+" Delete it anyway? [y/N] ")
					if err != nil {
						cancel()
						errs = append(errs, err)
						continue
					}
					if !ok {
						cancel()
						fmt.Fprintf(cmd.OutOrStdout(), "Sandbox %s kept.\n", name)
						continue
					}
					// The answer may have taken longer than the time limit.
					cancel()
					delCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
				}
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
	return confirmSandboxDelete(cmd, fmt.Sprintf("Delete %d managed sandbox(es) (%s)? [y/N] ", len(names), strings.Join(names, ", ")))
}

func confirmSandboxDelete(cmd *cobra.Command, question string) (bool, error) {
	file, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return false, errors.New("refusing to delete without a terminal to confirm. Re-run with --yes")
	}
	fmt.Fprint(cmd.ErrOrStderr(), question)
	line, err := bufio.NewReader(file).ReadString('\n')
	if err != nil && len(line) == 0 {
		return false, nil
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}
