package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/client/cmd/styles"
	"github.com/spf13/cobra"
)

var sandboxSetupStatusFlags = struct {
	Gateway   string
	Workspace string
}{}

func newSandboxSetupCmd() *cobra.Command {
	setup := &cobra.Command{
		Use:     "setup",
		Short:   "Show the Claude Code setup a sandbox gets",
		Example: "  hoop sandbox setup status",
	}
	status := &cobra.Command{
		Use:   "status",
		Short: "Show what is copied, what is not, and why",
		Long: `Show which parts of your Claude Code setup go to a sandbox and which stay on
this machine, with the reason. In a git repository, compare it with the sandbox
of this repository and branch too. This command changes nothing: a sync runs
when ` + "`hoop sandbox run claude`" + ` creates or re-attaches.`,
		Example:      "  hoop sandbox setup status\n  hoop sandbox setup status --gateway dev",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxSetupStatus,
	}
	status.Flags().StringVar(&sandboxSetupStatusFlags.Gateway, "gateway", "", "OpenShell gateway name (defaults to the enrolled or active gateway)")
	status.Flags().StringVar(&sandboxSetupStatusFlags.Workspace, "workspace", "default", "OpenShell workspace name")
	setup.AddCommand(status)
	return setup
}

func runSandboxSetupStatus(cmd *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	out := cmd.OutOrStdout()
	src, err := claudeUserDir()
	if err != nil {
		return err
	}
	if !isDir(src) {
		fmt.Fprintf(out, "No Claude Code setup on this machine: %s does not exist.\n", src)
		return nil
	}
	setup, err := loadSandboxSetup(sandboxAgents["claude"], "/", "")
	if err != nil {
		return err
	}
	printSandboxSetup(out, setup.Res)

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if repo, err := detectSandboxRepo(cwd); err != nil {
		return err
	} else if repo == nil {
		fmt.Fprintln(out, "\nTo compare with a sandbox, run this command in its git repository.")
		return nil
	}
	scope, err := resolveSandboxManageScope(cmd, sandboxSetupStatusFlags.Gateway, sandboxSetupStatusFlags.Workspace)
	if err != nil {
		return err
	}
	client, err := newSandboxClient(scope.Gateway)
	if err != nil {
		return fmt.Errorf("connect to OpenShell gateway %q: %w.\nCheck its local configuration and credentials", scope.Gateway, err)
	}
	defer client.Close()
	sb, err := currentRepoSandbox(ctx, client, scope)
	if errors.Is(err, errNoRepoSandbox) {
		fmt.Fprintf(out, "\n%s.\n", strings.TrimSuffix(err.Error(), "."))
		return nil
	}
	if err != nil {
		return err
	}
	if err := scope.check(sb); err != nil {
		return err
	}
	fmt.Fprintf(out, "\nSandbox %s:\n", sb.Name)
	if sb.Labels[sandboxAgentLabelKey] != "claude" {
		fmt.Fprintln(out, "  Runs another agent, which does not use this setup.")
		return nil
	}
	if sb.Status.Phase != types.SandboxReady {
		fmt.Fprintf(out, "  Not compared, because it is %s. `hoop sandbox run claude` starts and syncs it.\n", strings.ToLower(string(sb.Status.Phase)))
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, sandboxSetupTimeout)
	defer cancel()
	sc, err := dialSandboxSSH(ctx, client, scope.Workspace, sb.Name)
	if err != nil {
		return sandboxCommandError(ctx, "connect to the sandbox", err)
	}
	defer sc.Close()
	return printSandboxSetupDiff(out, sandboxSetupSSH(sc), setup)
}

func printSandboxSetup(out io.Writer, res *sandboxDevConfig) {
	copied := "nothing"
	if len(res.Copied) > 0 {
		copied = strings.Join(res.Copied, ", ")
	}
	fmt.Fprintf(out, "Copied to a sandbox: %s.\n", copied)
	if len(res.Plugins.Plugins) > 0 {
		rows := make([][]string, 0, len(res.Plugins.Plugins))
		for _, p := range res.Plugins.Plugins {
			state := "on"
			if on, ok := res.Plugins.Enabled[p.ID]; p.Skip != "" {
				state = "not copied"
			} else if !ok || on != true {
				state = "off"
			}
			rows = append(rows, []string{printableLine(p.ID), printableLine(p.Version), state})
		}
		fmt.Fprintf(out, "\n%s\n", styles.RenderTable([]string{"PLUGIN", "VERSION", "IN A SANDBOX"}, rows))
	}
	if len(res.Skipped) > 0 {
		fmt.Fprintln(out, "\nNot copied from this machine:")
		for _, item := range res.Skipped {
			fmt.Fprintf(out, "  %s\n", printableLine(item))
		}
	}
	printWidenedRules(out, res)
}

// printSandboxSetupDiff says what the next sync would do, without doing it.
func printSandboxSetupDiff(out io.Writer, run sandboxSetupExec, setup *sandboxSetup) error {
	plan, err := planSandboxSetup(run, setup)
	if err != nil {
		return fmt.Errorf("compare with the sandbox: %w", err)
	}
	kept, err := listKeptSandboxSetup(run, setup.Cfg)
	if err != nil {
		return fmt.Errorf("list the kept versions: %w", err)
	}
	next := slices.Sorted(maps.Keys(plan.Send))
	next = append(next, plan.Delete...)
	if len(next) == 0 && plan.Unread == "" {
		fmt.Fprintln(out, "  In sync with this machine.")
	} else if len(next) > 0 {
		fmt.Fprintf(out, "  %s to update at the next `hoop sandbox run claude`:\n", plural(len(next), "file", "files"))
		printSetupPaths(out, "    ", nameSetupChanges(next, plan.Plugins))
	}
	if plan.Unread != "" {
		fmt.Fprintf(out, "  Plugins stay as they are, because hoop cannot read %s in the sandbox.\n", plan.Unread)
	}
	for _, list := range []struct {
		title string
		names []string
	}{
		{"Changed on both sides, so this machine's version will win:", plan.Keep},
		{"Changed in the sandbox only, so it stays:", plan.Stay},
		{"Never updated, because the sandbox has a link or a folder there:", plan.Blocked},
		{"Kept versions from the sandbox, in " + path.Join(setup.Cfg, sandboxSetupStateDir, "kept") + ":", kept},
	} {
		if len(list.names) > 0 {
			fmt.Fprintf(out, "  %s\n", list.title)
			printSetupPaths(out, "    ", list.names)
		}
	}
	return nil
}

// nameSetupChanges replaces the files of plugins with the names of the plugins.
// A file under plugins/ that belongs to none of them keeps its path.
func nameSetupChanges(files, plugins []string) []string {
	var names []string
	for _, file := range files {
		market := ""
		if rest, ok := strings.CutPrefix(file, "plugins/marketplaces/"); ok {
			market, _, _ = strings.Cut(rest, "/")
		}
		named := pluginOfFile(file) != "" ||
			(file == sandboxPluginRegistry || file == sandboxPluginMarkets) && len(plugins) > 0 ||
			market != "" && slices.ContainsFunc(plugins, func(id string) bool { return strings.HasSuffix(id, "@"+market) })
		if !named {
			names = append(names, file)
		}
	}
	for _, id := range plugins {
		names = append(names, "plugin "+id)
	}
	return names
}

var sandboxKeptFile = regexp.MustCompile(`^\d{8}-\d{6}\.\d{3}/.`)

// listKeptSandboxSetup returns the versions the sync moved aside, newest first.
func listKeptSandboxSetup(run sandboxSetupExec, cfg string) ([]string, error) {
	answer, err := run(sandboxSetupCommand(cfg, `set -eu
k=`+sandboxSetupStateDir+`
if [ -L "$cfg" ] || [ -L "$cfg/$k" ] || [ -L "$cfg/$k/kept" ] || [ ! -d "$cfg/$k/kept" ]; then exit 0; fi
cd "$cfg/$k/kept"
find . -type f | sort -r | head -n 1000
`, nil), strings.NewReader(""))
	if err != nil {
		return nil, err
	}
	var kept []string
	for line := range strings.Lines(answer) {
		name := strings.TrimPrefix(strings.TrimSuffix(line, "\n"), "./")
		if sandboxKeptFile.MatchString(name) {
			kept = append(kept, name)
		}
	}
	return kept, nil
}
