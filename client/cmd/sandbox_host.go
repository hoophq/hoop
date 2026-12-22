package cmd

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/client/cmd/styles"
	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"github.com/hoophq/hoop/sidecar/daemon"
	hoopopenshell "github.com/hoophq/hoop/sidecar/openshell"
	"github.com/spf13/cobra"
)

const (
	sandboxHostGatewayName      = "hoop-host"
	sandboxEnrollPrefix         = "hoopsbx1."
	sandboxEnrollRequestPrefix  = "hoopreq1."
	sandboxEnrollVersion        = 2
	sandboxResourcePrefix       = "hoop-resource-"
	sandboxGitHubProvider       = "hoop-github"
	sandboxGitHubProfileID      = "hoop-github"
	sandboxResourceHost         = defaultSandboxSidecarHost
	sandboxHostConfigFile       = "host.json"
	sandboxDefaultRemoteGateway = "hoop-remote"
	sandboxHostListen           = "0.0.0.0:17671"
)

// sandboxHostConfig is what `hoop sandbox host init` remembers between runs.
// The systemd units read it at start, so they need no flags.
type sandboxHostConfig struct {
	Addresses     []string `json:"addresses,omitempty"`
	SidecarConfig string   `json:"sidecar_config,omitempty"`
	// Profiles replaces the middleware's built-in profiles when set.
	Profiles string `json:"profiles,omitempty"`
	// Image is the sandbox image every developer gets.
	Image string `json:"image,omitempty"`
	// IAP is set when developers reach the host through a Google IAP TCP
	// tunnel instead of a network address.
	IAP *sandboxIAPTarget `json:"iap,omitempty"`
	// IdleStop is the time after which an idle sandbox stops, or "off".
	// Empty is sandboxIdleDefault.
	IdleStop string `json:"idle_stop,omitempty"`
	// SandboxCPUs and SandboxMemory limit each new sandbox, or "off". Empty is
	// a default for the size of the host.
	SandboxCPUs   string `json:"sandbox_cpus,omitempty"`
	SandboxMemory string `json:"sandbox_memory,omitempty"`
}

// sandboxIAPTarget names the VM that `gcloud compute start-iap-tunnel` opens.
type sandboxIAPTarget struct {
	Instance string `json:"instance"`
	Zone     string `json:"zone"`
	Project  string `json:"project"`
}

func hostSandboxStack(cfg sandboxHostConfig) sandboxStackSpec {
	profiles := cfg.Profiles
	return sandboxStackSpec{GatewayName: sandboxHostGatewayName, Dir: "host", BindAddress: "127.0.0.1", ServerNames: cfg.Addresses, Profiles: &profiles, Hosted: true}
}

var sandboxHostFlags = struct {
	Addresses     []string
	SidecarConfig string
	Profiles      string
	Output        string
	Image         string
	Request       string
	IAPInstance   string
	IAPZone       string
	IAPProject    string
	IdleStop      string
	SandboxCPUs   string
	SandboxMemory string
	Yes           bool
}{}

func newSandboxHostCmd() *cobra.Command {
	host := &cobra.Command{
		Use:   "host",
		Short: "Run sandboxes on this Linux host for remote developers",
		Long: `Turn a Linux host with Docker and systemd into a remote sandbox host.

The host runs the OpenShell gateway, the Hoop middleware, a front door that
admits enrolled developers and, with --sidecar-config, a Hoop Sidecar that
holds database credentials. Each developer gets a workspace only they can
use, and signs in there with their own Claude account and GitHub token.`,
		Example: `  hoop sandbox host init --image hoophq/sandbox-claude:local --iap-instance sandbox-vm --iap-zone us-central1-a --iap-project my-project
  hoop sandbox host init --image hoophq/sandbox-claude:local --address sandbox.example.com
  hoop sandbox host enroll alice --request hoopreq1.MIIB...
  hoop sandbox host remove alice`,
	}

	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Start the sandbox host services, or change their settings",
		Long: `Download OpenShell, create the host PKI, and install systemd user units for
the front door (port 17671 on every interface), the OpenShell gateway
(loopback), the Hoop middleware and the Hoop Sidecar. The units start at boot,
restart after a crash, and restart sandboxes that a reboot stopped. They need
lingering on for this account: sudo loginctl enable-linger <user>.

Safe to re-run: it reuses the PKI and the saved flags, and restarts only the
services whose settings changed.

Developers reach the host through a Google IAP TCP tunnel (--iap-instance,
--iap-zone, --iap-project) or a network address (--address).

--sidecar-config names a Hoop Sidecar config. Each listener must listen on
127.0.0.1; it becomes a resource that every developer's sandboxes can reach
through OpenShell, from the client binary of its protocol only. A license or
control plane token goes in ~/.hoop/sandbox/host/sidecar.env (HOOP_LICENSE=...);
without one the sidecar runs the free plan.

--profiles names a middleware profiles file that replaces the built-in
masking of model traffic. It must define the profile ` + sandboxDLPProfile + `. Pass
--profiles "" to go back to the built-in default.

A sandbox stops after 8 hours in which nobody was attached and its agent made
no model request and ran no command. It keeps its files and conversation, and
the next ` + "`hoop sandbox run`" + ` starts it. --idle-stop changes the time.

Each new sandbox gets a CPU and a memory limit, so that one build cannot take
the whole host: half of the CPUs and a quarter of the memory, but at least 4 GiB
or, on a small host, half of the memory. --sandbox-cpus and --sandbox-memory
change it. A sandbox that exists keeps the limit it was made with.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxHostInit,
	}
	initCmd.Flags().StringSliceVar(&sandboxHostFlags.Addresses, "address", nil, "DNS name or IP address developers use to reach this host (repeatable)")
	initCmd.Flags().StringVar(&sandboxHostFlags.Image, "image", "", "Sandbox image for every developer, present on this host's Docker")
	initCmd.Flags().StringVar(&sandboxHostFlags.IAPInstance, "iap-instance", "", "VM name developers open a Google IAP TCP tunnel to")
	initCmd.Flags().StringVar(&sandboxHostFlags.IAPZone, "iap-zone", "", "Zone of the IAP VM")
	initCmd.Flags().StringVar(&sandboxHostFlags.IAPProject, "iap-project", "", "Google Cloud project of the IAP VM")
	initCmd.Flags().StringVar(&sandboxHostFlags.IdleStop, "idle-stop", "", "Stop idle sandboxes after this `time`, for example 8h (the default), or off")
	initCmd.Flags().StringVar(&sandboxHostFlags.SandboxCPUs, "sandbox-cpus", "", sandboxCPUsFlagUsage)
	initCmd.Flags().StringVar(&sandboxHostFlags.SandboxMemory, "sandbox-memory", "", sandboxMemoryFlagUsage)
	initCmd.Flags().StringVar(&sandboxHostFlags.SidecarConfig, "sidecar-config", "", "Hoop Sidecar config with the resources sandboxes may use")
	initCmd.Flags().StringVar(&sandboxHostFlags.Profiles, "profiles", "", "Middleware profiles file that replaces the built-in masking of model traffic")

	enrollCmd := &cobra.Command{
		Use:   "enroll <developer> --request <line>",
		Short: "Sign a developer's enrollment request",
		Long: `Sign the request a developer printed with ` + "`hoop sandbox enroll --request`" + `,
give them a workspace only they can use, and print the line that finishes
their enrollment. The developer's machine made the private key and keeps it;
neither line holds a secret.

The certificate names the developer and expires in one year. Enrolling a
name again replaces its certificate: the old one stops working.`,
		Example:      "  hoop sandbox host enroll alice --request hoopreq1.MIIB...",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE:         runSandboxHostEnroll,
	}
	enrollCmd.Flags().StringVar(&sandboxHostFlags.Request, "request", "", "Enrollment request `line` the developer sent you")

	removeCmd := &cobra.Command{
		Use:   "remove <developer>",
		Short: "Remove a developer, their sandboxes and their credentials",
		Long: `Refuse the developer's certificate from the next call, then delete their
sandboxes, their Claude and GitHub credentials and their workspace. Work
that is not pushed is lost.`,
		Example:      "  hoop sandbox host remove alice",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE:         runSandboxHostRemove,
	}
	removeCmd.Flags().BoolVarP(&sandboxHostFlags.Yes, "yes", "y", false, "Do not ask for confirmation")

	statusCmd := &cobra.Command{
		Use:          "status",
		Short:        "Show the sandbox host services and the enrolled developers",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxHostStatus,
	}
	statusCmd.Flags().StringVarP(&sandboxHostFlags.Output, "output", "o", "table", "Output format. One of: (table|json)")

	stopCmd := &cobra.Command{
		Use:          "stop",
		Short:        "Stop the sandbox host services",
		Long:         "Stop the front door, gateway, middleware and sidecar, and keep them off at\nboot. Sandboxes stop answering until the next `hoop sandbox host init`.",
		Example:      "  hoop sandbox host stop",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxHostStop,
	}

	runCmd := &cobra.Command{
		Use:          "run <frontdoor|gateway|middleware|sidecar>",
		Short:        "Run one host service in the foreground (used by the systemd units)",
		Hidden:       true,
		Args:         cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs:    []string{"frontdoor", "gateway", "middleware", "sidecar"},
		SilenceUsage: true,
		RunE:         runSandboxHostService,
	}
	resumeCmd := &cobra.Command{
		Use:          "resume",
		Short:        "Restart the sandboxes a host restart stopped",
		Hidden:       true,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxHostResume,
	}
	host.AddCommand(initCmd, enrollCmd, removeCmd, statusCmd, stopCmd, runCmd, resumeCmd)
	return host
}

func sandboxHostPaths() (localSandboxPaths, sandboxHostConfig, error) {
	cfg, err := loadSandboxHostConfig()
	if err != nil {
		return localSandboxPaths{}, cfg, err
	}
	paths, err := resolveSandboxStackPaths(hostSandboxStack(cfg))
	return paths, cfg, err
}

func sandboxHostConfigPath() (string, error) {
	paths, err := resolveSandboxStackPaths(hostSandboxStack(sandboxHostConfig{}))
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.LocalDir, sandboxHostConfigFile), nil
}

func loadSandboxHostConfig() (sandboxHostConfig, error) {
	var cfg sandboxHostConfig
	path, err := sandboxHostConfigPath()
	if err != nil {
		return cfg, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("invalid %s: %w", path, err)
	}
	return cfg, nil
}

// applySandboxHostInitFlags returns the saved config with the flags given
// on this run applied, and checks the result.
func applySandboxHostInitFlags(cmd *cobra.Command, saved sandboxHostConfig) (sandboxHostConfig, error) {
	cfg := saved
	if cmd.Flags().Changed("address") {
		cfg.Addresses = nil
		for _, a := range sandboxHostFlags.Addresses {
			if a = strings.TrimSpace(a); a != "" {
				cfg.Addresses = append(cfg.Addresses, a)
			}
		}
	}
	for _, a := range cfg.Addresses {
		if strings.ContainsAny(a, "/: \t") {
			return cfg, fmt.Errorf("invalid --address %q: give a DNS name or an IP address, without a scheme or port", a)
		}
	}
	absPath := func(flag string, dst *string) {
		if cmd.Flags().Changed(flag) {
			v, _ := cmd.Flags().GetString(flag)
			*dst = strings.TrimSpace(v)
			if *dst != "" {
				if abs, err := filepath.Abs(*dst); err == nil {
					*dst = abs
				}
			}
		}
	}
	absPath("sidecar-config", &cfg.SidecarConfig)
	absPath("profiles", &cfg.Profiles)
	if cmd.Flags().Changed("image") {
		cfg.Image = strings.TrimSpace(sandboxHostFlags.Image)
	}
	if cmd.Flags().Changed("idle-stop") {
		cfg.IdleStop = strings.TrimSpace(sandboxHostFlags.IdleStop)
	}
	if _, err := parseSandboxIdleStop(cfg.IdleStop); err != nil {
		return cfg, err
	}
	if cmd.Flags().Changed("sandbox-cpus") {
		cfg.SandboxCPUs = strings.TrimSpace(sandboxHostFlags.SandboxCPUs)
	}
	if cmd.Flags().Changed("sandbox-memory") {
		cfg.SandboxMemory = strings.TrimSpace(sandboxHostFlags.SandboxMemory)
	}
	if cfg.Image == "" {
		return cfg, errors.New("pass --image with the sandbox image developers get, for example hoophq/sandbox-claude:local")
	}
	iapFlags := []string{"iap-instance", "iap-zone", "iap-project"}
	if slices.ContainsFunc(iapFlags, cmd.Flags().Changed) {
		t := sandboxIAPTarget{
			Instance: strings.TrimSpace(sandboxHostFlags.IAPInstance),
			Zone:     strings.TrimSpace(sandboxHostFlags.IAPZone),
			Project:  strings.TrimSpace(sandboxHostFlags.IAPProject),
		}
		switch {
		case t == (sandboxIAPTarget{}):
			cfg.IAP = nil
		case t.Instance == "" || t.Zone == "" || t.Project == "":
			return cfg, errors.New("pass --iap-instance, --iap-zone and --iap-project together, or all three empty to stop using IAP")
		default:
			cfg.IAP = &t
		}
	}
	if len(cfg.Addresses) == 0 && cfg.IAP == nil {
		return cfg, errors.New("pass --iap-instance, --iap-zone and --iap-project for developers who reach this host through Google IAP, or --address with the DNS name or IP address they use")
	}
	return cfg, nil
}

// sandboxHostEndpoint is the gateway address a developer's machine uses. A
// tunnel replaces the port at run time; localhost is in the server
// certificate.
func sandboxHostEndpoint(cfg sandboxHostConfig) string {
	if cfg.IAP != nil {
		return fmt.Sprintf("https://localhost:%d", sandboxLocalGatewayPort)
	}
	return fmt.Sprintf("https://%s:%d", cfg.Addresses[0], sandboxLocalGatewayPort)
}

func runSandboxHostInit(cmd *cobra.Command, _ []string) error {
	if runtime.GOOS != "linux" {
		return errors.New("run `hoop sandbox host init` on the Linux host. On a Mac, use `hoop sandbox enroll`")
	}
	saved, err := loadSandboxHostConfig()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cfg, err := applySandboxHostInitFlags(cmd, saved)
	if err != nil {
		return err
	}
	hostSize, err := sandboxHostSize()
	if err != nil {
		return err
	}
	if err := checkSandboxLimitFlags(cfg, hostSize, cmd.Flags().Changed("sandbox-cpus"), cmd.Flags().Changed("sandbox-memory")); err != nil {
		return err
	}
	limits, err := resolveSandboxLimits(cfg, hostSize)
	if err != nil {
		return err
	}
	// Check the saved file too: it may have changed since the last run.
	if err := checkSandboxHostProfiles(cfg.Profiles); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	out := cmd.OutOrStdout()

	// Parse the sidecar config before starting anything, so a listener that
	// would expose a credential to the network stops the run early.
	var listeners []daemon.ListenerConfig
	if cfg.SidecarConfig != "" {
		if listeners, err = loadSandboxHostListeners(cfg.SidecarConfig); err != nil {
			return err
		}
	}
	if err := checkSandboxSystemd(ctx); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}

	stack := hostSandboxStack(cfg)
	paths, _, err := prepareSandboxStack(ctx, out, stack)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if _, err := writeFileAtomicIfChanged(filepath.Join(paths.LocalDir, sandboxHostConfigFile), append(raw, '\n'), 0o600); err != nil {
		return err
	}
	stopSandboxHostLegacyProcesses(out, paths)

	restarted, err := installSandboxHostUnits(ctx, paths, sandboxHostUnits(paths, cfg, exe), exe)
	if err != nil {
		return err
	}
	for _, u := range restarted {
		fmt.Fprintf(out, "Started %s.\n", u)
	}
	var addrs []string
	for _, l := range listeners {
		addrs = append(addrs, l.Listen)
	}
	if err := waitSandboxHostReady(ctx, paths, addrs); err != nil {
		return err
	}

	client, err := newSandboxClient(sandboxHostGatewayName)
	if err != nil {
		return err
	}
	defer client.Close()
	devs, err := loadSandboxHostDevelopers(sandboxHostDevelopersPath(paths))
	if err != nil {
		return err
	}
	syncCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for _, user := range sortedSandboxDevelopers(devs) {
		if err := prepareSandboxDeveloperWorkspace(syncCtx, client, user, listeners); err != nil {
			return fmt.Errorf("prepare the workspace of %s: %w", user, err)
		}
	}
	for i, l := range listeners {
		fmt.Fprintf(out, "Resource %s published to sandboxes.\n", sandboxResourceName(listenerDisplayName(l, i)))
	}
	fmt.Fprintf(out, "Model traffic masking: %s.\n", sandboxProfilesLabel(cfg.Profiles))
	fmt.Fprintf(out, "Each new sandbox gets: %s.\n", limits)
	reach := fmt.Sprintf("Open TCP port %d to developers.", sandboxLocalGatewayPort)
	if cfg.IAP != nil {
		reach = fmt.Sprintf("Developers reach it through IAP: VM %s, zone %s, project %s.\nAllow TCP %d from 35.235.240.0/20, and give each developer\nroles/iap.tunnelResourceAccessor.", cfg.IAP.Instance, cfg.IAP.Zone, cfg.IAP.Project, sandboxLocalGatewayPort)
	}
	fmt.Fprintf(out, `
Sandbox host ready: %d developer(s) enrolled, image %s.
%s

Each developer runs `+"`hoop sandbox enroll --request`"+` and sends you a line.
The services start at boot. Status: hoop sandbox host status
`, len(devs), cfg.Image, reach)
	return nil
}

// stopSandboxHostLegacyProcesses stops processes a host init before the
// systemd units started, so they free their ports.
func stopSandboxHostLegacyProcesses(out io.Writer, paths localSandboxPaths) {
	for _, proc := range []struct{ pidPath, match string }{
		{paths.GatewayPID, "openshell-gateway"},
		{paths.MiddlewarePID, "start openshell"},
		{paths.SidecarPID, "start sidecar"},
	} {
		if pid, ok := readLocalPID(proc.pidPath); ok {
			if outcome, err := stopLocalProcess(pid, proc.match, 5*time.Second); err == nil && outcome == localStopStopped {
				fmt.Fprintf(out, "Stopped process %d started by an older host init.\n", pid)
			}
			removeLocalPIDIfMatches(proc.pidPath, pid)
		}
	}
}

// runSandboxHostService runs one service in the foreground for its unit.
func runSandboxHostService(cmd *cobra.Command, args []string) error {
	paths, cfg, err := sandboxHostPaths()
	if err != nil {
		return fmt.Errorf("read the host config: %w. Run `hoop sandbox host init` first", err)
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	switch args[0] {
	case "frontdoor":
		return runSandboxFrontDoor(ctx, paths, sandboxHostListen)
	case "gateway":
		stateHome, err := ensureLocalGatewayRuntimeStateDir(paths.StateDir)
		if err != nil {
			return err
		}
		return execSandboxService(paths.BinPath, sandboxGatewayArgs(paths), sandboxGatewayEnv(stateHome))
	case "middleware":
		return execSandboxService(exe, sandboxMiddlewareArgs(paths), nil)
	case "sidecar":
		if cfg.SidecarConfig == "" {
			return errors.New("the host config names no sidecar config: run `hoop sandbox host init --sidecar-config <file>`")
		}
		sargs := []string{"start", "sidecar", "--config", cfg.SidecarConfig, "--log-format", "json"}
		// A license or token in the unit's environment wins. Without one the
		// sidecar runs the free plan standalone instead of waiting for a login.
		if os.Getenv("HOOP_LICENSE") == "" && os.Getenv(daemon.SidecarTokenEnv) == "" {
			sargs = append(sargs, "--free-standalone")
		}
		return execSandboxService(exe, sargs, nil)
	}
	return fmt.Errorf("unknown service %q", args[0])
}

// runSandboxHostResume recovers the sandboxes a host or gateway restart left
// broken. A sandbox the developer stopped stays stopped.
func runSandboxHostResume(cmd *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	out := cmd.OutOrStdout()
	deadline := time.Now().Add(3 * time.Minute)
	for !localGatewayHealthy(ctx, sandboxHostGatewayName) {
		if time.Now().After(deadline) {
			return errors.New("the OpenShell gateway did not answer within 3 minutes")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	client, err := newSandboxClient(sandboxHostGatewayName)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	return sandboxRecovery{
		List: func(ctx context.Context) (map[string]*openshell.Sandbox, error) {
			return listDeveloperSandboxes(ctx, client)
		},
		Restart: func(ctx context.Context, sb *openshell.Sandbox) error {
			return restartHostSandbox(ctx, client, sb.Workspace, sb.Name)
		},
		Poll: 5 * time.Second, StuckAfter: 90 * time.Second, Settle: time.Minute, Attempts: 3,
	}.Run(ctx, out)
}

// listDeveloperSandboxes returns every developer's sandboxes by workspace/name.
func listDeveloperSandboxes(ctx context.Context, client *openshell.Client) (map[string]*openshell.Sandbox, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	workspaces, err := client.Workspaces().ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	all := map[string]*openshell.Sandbox{}
	for _, ws := range workspaces {
		if !strings.HasPrefix(ws.Name, sandboxDeveloperWSPref) {
			continue
		}
		sbs, err := client.Sandboxes().ListAll(ctx, ws.Name, openshell.ListOptions{LabelSelector: sandboxManagedSelector})
		if err != nil {
			return nil, fmt.Errorf("list sandboxes of %s: %w", ws.Name, err)
		}
		for _, sb := range sbs {
			all[ws.Name+"/"+sb.Name] = sb
		}
	}
	return all, nil
}

func runSandboxHostStatus(cmd *cobra.Command, _ []string) error {
	format := strings.ToLower(strings.TrimSpace(sandboxHostFlags.Output))
	if format != "table" && format != "json" {
		return fmt.Errorf("--output must be table or json, got %q", sandboxHostFlags.Output)
	}
	paths, cfg, err := sandboxHostPaths()
	if err != nil {
		return fmt.Errorf("read the host config: %w. Run `hoop sandbox host init` first", err)
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	devs, err := loadSandboxHostDevelopers(sandboxHostDevelopersPath(paths))
	if err != nil {
		return err
	}
	units := writeSandboxUnitStatus(ctx, sandboxHostUnitNames(cfg.SidecarConfig != ""))
	gwHealthy := localGatewayHealthy(ctx, sandboxHostGatewayName)
	limits, limitsErr := sandboxHostLimits(cfg)
	if format == "json" {
		svc := map[string]any{}
		for _, u := range units {
			svc[u[0]] = map[string]string{"state": u[1], "enabled": u[2]}
		}
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetEscapeHTML(false)
		status := map[string]any{
			"endpoint": sandboxHostEndpoint(cfg), "image": cfg.Image, "iap": cfg.IAP,
			"profiles": sandboxProfilesLabel(cfg.Profiles), "sidecar_config": cfg.SidecarConfig,
			"gateway_healthy": gwHealthy, "services": svc, "developers": devs, "idle_stop": sandboxIdleLabel(cfg.IdleStop), "audit_log": paths.AuditLog,
		}
		if limitsErr != nil {
			status["sandbox_limits_error"] = limitsErr.Error()
		} else {
			status["sandbox_limits"] = limits // 0 is off
		}
		return enc.Encode(status)
	}
	w := cmd.OutOrStdout()
	fmt.Fprintln(w, styles.RenderTable([]string{"SERVICE", "STATE", "AT BOOT"}, units))
	rows := [][]string{}
	for _, n := range sortedSandboxDevelopers(devs) {
		rows = append(rows, []string{n, sandboxDeveloperWorkspace(n), devs[n].ExpiresAt.Format("2006-01-02")})
	}
	if len(rows) > 0 {
		fmt.Fprintln(w, styles.RenderTable([]string{"DEVELOPER", "WORKSPACE", "CERTIFICATE EXPIRES"}, rows))
	} else {
		fmt.Fprintln(w, "No developers enrolled yet. Add one:\n  hoop sandbox host enroll NAME --request LINE\nThe developer gets LINE from `hoop sandbox enroll --request`.")
	}
	gw := "not answering"
	if gwHealthy {
		gw = "answering"
	}
	limitsText := limits.String()
	if limitsErr != nil {
		limitsText = "cannot read (" + limitsErr.Error() + ")"
	}
	fmt.Fprintf(w, "Gateway: %s. Image: %s. Model traffic masking: %s.\nIdle sandboxes stop: %s.\nEach new sandbox gets: %s.\nAudit log: %s\n", gw, cfg.Image, sandboxProfilesLabel(cfg.Profiles), sandboxIdleLabel(cfg.IdleStop), limitsText, paths.AuditLog)
	return nil
}

func runSandboxHostStop(cmd *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var errs []error
	for _, n := range sandboxHostUnitNames(true) {
		if out, err := systemctlUser(ctx, "disable", "--now", n+".service"); err != nil && !strings.Contains(out, "does not exist") && !strings.Contains(out, "not loaded") {
			errs = append(errs, fmt.Errorf("stop %s: %w: %s", n, err, out))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), "Sandbox host services stopped. Run `hoop sandbox host init` to start them again.")
	return nil
}

// checkSandboxHostProfiles refuses a profiles file the middleware cannot
// load, or one without the profile every sandbox policy names.
func checkSandboxHostProfiles(path string) error {
	if path == "" {
		return nil
	}
	err := hoopopenshell.ValidateProfiles(path, sandboxDLPProfile)
	if errors.Is(err, hoopopenshell.ErrMissingProfile) {
		return fmt.Errorf("profiles file %s does not define profile %q. Add it under profiles: every sandbox policy sends model traffic to it", path, sandboxDLPProfile)
	}
	if err != nil {
		return fmt.Errorf("profiles file %s: %w", path, err)
	}
	return nil
}

// loadSandboxHostListeners returns the TCP listeners of a sidecar config and
// refuses one a network peer could reach: a listener holds a credential and
// asks the client for none, so loopback plus the OpenShell policy is the
// whole access control.
func loadSandboxHostListeners(path string) ([]daemon.ListenerConfig, error) {
	cfg, _, err := daemon.SetupWith(path, configyaml.Load, buildSidecarPlugin, daemon.WithoutBootRetry(), daemon.WithBootLog(io.Discard))
	if err != nil {
		return nil, fmt.Errorf("read sidecar config %s: %w", path, err)
	}
	var out []daemon.ListenerConfig
	for i, l := range cfg.Listeners {
		if n := strings.ToLower(strings.TrimSpace(l.Network)); n != "" && n != "tcp" {
			continue
		}
		host, _, err := parseListenerAddress(l.Listen)
		if err != nil {
			return nil, fmt.Errorf("sidecar listener %q: %w", listenerDisplayName(l, i), err)
		}
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() || ip.To4() == nil {
			return nil, fmt.Errorf("sidecar listener %q listens on %q: listen on 127.0.0.1 so only sandboxes on this host reach it", listenerDisplayName(l, i), l.Listen)
		}
		out = append(out, l)
	}
	return out, nil
}

var sandboxResourceNameRE = regexp.MustCompile(`[^a-z0-9-]+`)

func sandboxResourceName(listener string) string {
	n := strings.Trim(sandboxResourceNameRE.ReplaceAllString(strings.ToLower(listener), "-"), "-")
	if n == "" {
		n = "resource"
	}
	return sandboxResourcePrefix + n
}

// sandboxResourceProfile publishes one sidecar listener as a credential-free
// OpenShell provider. Attaching it adds one TCP rule to a sandbox: the
// listener's loopback port, from the protocol's client binary only.
func sandboxResourceProfile(l daemon.ListenerConfig, i int) (types.ProviderProfile, error) {
	_, port, err := parseListenerAddress(l.Listen)
	if err != nil {
		return types.ProviderProfile{}, err
	}
	name := listenerDisplayName(l, i)
	protocol := strings.ToLower(strings.TrimSpace(l.Protocol))
	bins := sandboxListenerBinaries(protocol, nil)
	if len(bins) == 0 {
		return types.ProviderProfile{}, fmt.Errorf("sidecar listener %q: protocol %q has no known client binary for sandboxes", name, protocol)
	}
	nb := make([]types.NetworkBinary, 0, len(bins))
	for _, b := range bins {
		nb = append(nb, types.NetworkBinary{Path: b})
	}
	return types.ProviderProfile{
		ID:          sandboxResourceName(name),
		DisplayName: name + " (" + protocol + " through Hoop)",
		Description: sandboxResourceHint(name, protocol, port),
		Category:    types.ProfileCategoryData,
		Endpoints: []types.NetworkEndpoint{{
			Host:       sandboxResourceHost,
			Port:       port,
			Protocol:   "tcp",
			TLS:        types.NetworkTLSModeSkip,
			AllowedIPs: []string{"127.0.0.1/32"},
		}},
		Binaries: nb,
	}, nil
}

func sandboxResourceHint(name, protocol string, port uint32) string {
	switch protocol {
	case "postgres":
		return fmt.Sprintf("Postgres %s: psql -h %s -p %d -d <database>. No password: Hoop logs in.", name, sandboxResourceHost, port)
	case "mysql":
		return fmt.Sprintf("MySQL %s: mysql -h %s -P %d. No password: Hoop logs in.", name, sandboxResourceHost, port)
	case "mongodb":
		return fmt.Sprintf("MongoDB %s: mongosh mongodb://%s:%d. No password: Hoop logs in.", name, sandboxResourceHost, port)
	default:
		return fmt.Sprintf("%s %s at %s:%d through Hoop.", protocol, name, sandboxResourceHost, port)
	}
}

// syncSandboxHostResources makes the resource providers of a workspace
// match the sidecar listeners and returns their names.
func syncSandboxHostResources(ctx context.Context, client *openshell.Client, workspace string, listeners []daemon.ListenerConfig) ([]string, error) {
	want := map[string]bool{}
	var names []string
	for i, l := range listeners {
		profile, err := sandboxResourceProfile(l, i)
		if err != nil {
			return nil, err
		}
		if want[profile.ID] {
			return nil, fmt.Errorf("two sidecar listeners map to resource %s; rename one", profile.ID)
		}
		want[profile.ID] = true
		if _, _, err := upsertSandboxProfile(ctx, client.Providers().Profiles(), workspace, profile, "hoop:sidecar"); err != nil {
			return nil, err
		}
		if _, err := writeSandboxProviderCredentials(ctx, client.Providers(), workspace, profile.ID, profile.ID, nil, nil, true); err != nil {
			return nil, err
		}
		names = append(names, profile.ID)
	}
	existing, err := client.Providers().ListAll(ctx, workspace)
	if err != nil {
		return nil, fmt.Errorf("list providers: %w", err)
	}
	for _, p := range existing {
		if strings.HasPrefix(p.Name, sandboxResourcePrefix) && !want[p.Name] {
			if _, err := client.Providers().Delete(ctx, workspace, p.Name, openshell.DeleteOptions{AllowMissing: true}); err != nil {
				return nil, fmt.Errorf("remove resource %s: %w", p.Name, err)
			}
		}
	}
	return names, nil
}

// sandboxEnrollment is what a developer's machine keeps: the gateway address,
// its workspace and a client certificate. Credentials stay on the host.
type sandboxEnrollment struct {
	Version   int               `json:"v"`
	User      string            `json:"user"`
	Endpoint  string            `json:"endpoint"`
	CA        string            `json:"ca"`
	Cert      string            `json:"cert"`
	Workspace string            `json:"workspace"`
	Image     string            `json:"image"`
	IAP       *sandboxIAPTarget `json:"iap,omitempty"`
}

var sandboxUserRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

func parseSandboxDeveloper(raw string) (string, error) {
	user := strings.ToLower(strings.TrimSpace(raw))
	if !sandboxUserRE.MatchString(user) {
		return "", fmt.Errorf("invalid developer name %q: use up to 31 lowercase letters, digits and dashes", raw)
	}
	return user, nil
}

// ensureSandboxDeveloperWorkspace makes the developer's workspace with the
// developer as its only User, plus the identity that writes their credentials.
func ensureSandboxDeveloperWorkspace(ctx context.Context, client *openshell.Client, user string) error {
	ws := sandboxDeveloperWorkspace(user)
	if _, err := client.Workspaces().Get(ctx, ws); openshell.IsNotFound(err) {
		if _, err := client.Workspaces().Create(ctx, ws, map[string]string{sandboxManagedLabelKey: "true"}); err != nil && !openshell.IsAlreadyExists(err) {
			return fmt.Errorf("create workspace %s: %w", ws, err)
		}
	} else if err != nil {
		return fmt.Errorf("read workspace %s: %w", ws, err)
	}
	members, err := client.Workspaces().ListAllMembers(ctx, ws)
	if err != nil {
		return fmt.Errorf("list members of %s: %w", ws, err)
	}
	for _, want := range []struct {
		subject string
		role    openshell.WorkspaceRole
	}{
		{user, openshell.WorkspaceRoleUser},
		{sandboxCredentialSubject(user), openshell.WorkspaceRoleAdmin},
	} {
		if slices.ContainsFunc(members, func(m *openshell.WorkspaceMember) bool { return m.PrincipalSubject == want.subject }) {
			continue
		}
		if _, err := client.Workspaces().AddMember(ctx, ws, want.subject, want.role); err != nil && !openshell.IsAlreadyExists(err) {
			return fmt.Errorf("add %s to workspace %s: %w", want.subject, ws, err)
		}
	}
	return nil
}

// prepareSandboxDeveloperWorkspace makes the workspace and what only an
// OpenShell admin may write in it: the provider profiles that say where each
// credential may go, and the sidecar resources. The developer stays a User
// and writes their own credentials.
func prepareSandboxDeveloperWorkspace(ctx context.Context, client *openshell.Client, user string, listeners []daemon.ListenerConfig) error {
	if err := ensureSandboxDeveloperWorkspace(ctx, client, user); err != nil {
		return err
	}
	ws, profiles := sandboxDeveloperWorkspace(user), client.Providers().Profiles()
	for _, preset := range sandboxAgents["claude"].ProviderPresets {
		if _, _, err := upsertSandboxProviderProfile(ctx, profiles, ws, preset); err != nil {
			return err
		}
	}
	if _, _, err := upsertSandboxProfile(ctx, profiles, ws, sandboxGitHubProfile(), "hoop:github"); err != nil {
		return err
	}
	_, err := syncSandboxHostResources(ctx, client, ws, listeners)
	return err
}

func runSandboxHostEnroll(cmd *cobra.Command, args []string) error {
	user, err := parseSandboxDeveloper(args[0])
	if err != nil {
		return err
	}
	pub, err := decodeSandboxEnrollRequest(sandboxHostFlags.Request)
	if err != nil {
		return err
	}
	paths, cfg, err := sandboxHostPaths()
	if err != nil {
		return fmt.Errorf("read the host config: %w. Run `hoop sandbox host init` first", err)
	}
	var listeners []daemon.ListenerConfig
	if cfg.SidecarConfig != "" {
		if listeners, err = loadSandboxHostListeners(cfg.SidecarConfig); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(sandboxHostGatewayName)
	if err != nil {
		return err
	}
	defer client.Close()
	opCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := prepareSandboxDeveloperWorkspace(opCtx, client, user, listeners); err != nil {
		return fmt.Errorf("%w. Check `hoop sandbox host status`", err)
	}

	caCert, caKey, err := loadSandboxCA(paths)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Add(-5 * time.Minute)
	serial, err := randomCertSerial()
	if err != nil {
		return err
	}
	// The certificate names the developer from the admin's argument; the
	// request's own subject is ignored.
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: user, OrganizationalUnit: []string{"openshell-user"}},
		NotBefore:    now,
		NotAfter:     now.AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, pub, caKey)
	if err != nil {
		return fmt.Errorf("issue the client certificate: %w", err)
	}
	caPEM, err := os.ReadFile(paths.CACert)
	if err != nil {
		return err
	}
	devPath := sandboxHostDevelopersPath(paths)
	devs, err := loadSandboxHostDevelopers(devPath)
	if err != nil {
		return err
	}
	_, again := devs[user]
	devs[user] = sandboxHostDeveloper{Serial: serial.Text(16), EnrolledAt: time.Now().UTC(), ExpiresAt: tpl.NotAfter}
	if err := saveSandboxHostDevelopers(devPath, devs); err != nil {
		return err
	}
	bundle := sandboxEnrollment{
		Version:   sandboxEnrollVersion,
		User:      user,
		Endpoint:  sandboxHostEndpoint(cfg),
		CA:        string(caPEM),
		Cert:      string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Workspace: sandboxDeveloperWorkspace(user),
		Image:     cfg.Image,
		IAP:       cfg.IAP,
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	if again {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s was enrolled before: the old certificate no longer works.\nTheir sandboxes and credentials are kept.\n", user)
	}
	fp, err := sandboxCAFingerprint(string(caPEM))
	if err != nil {
		return err
	}
	fmt.Fprintf(cmd.ErrOrStderr(), `%s runs this line on the machine that made the request. It holds no secret.
Tell %s this host CA fingerprint; enroll shows it for them to compare:
  %s

`, user, user, fp)
	fmt.Fprintf(cmd.OutOrStdout(), "hoop sandbox enroll %s%s\n", sandboxEnrollPrefix, base64.RawURLEncoding.EncodeToString(raw))
	return nil
}

func runSandboxHostRemove(cmd *cobra.Command, args []string) error {
	user, err := parseSandboxDeveloper(args[0])
	if err != nil {
		return err
	}
	paths, _, err := sandboxHostPaths()
	if err != nil {
		return fmt.Errorf("read the host config: %w. Run `hoop sandbox host init` first", err)
	}
	devPath := sandboxHostDevelopersPath(paths)
	devs, err := loadSandboxHostDevelopers(devPath)
	if err != nil {
		return err
	}
	ws := sandboxDeveloperWorkspace(user)
	if !sandboxHostFlags.Yes {
		ok, err := confirmSandboxDelete(cmd, fmt.Sprintf("Remove %s and delete every sandbox and credential in %s?\nWork that is not pushed is lost. [y/N] ", user, ws))
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("canceled")
		}
	}
	out := cmd.OutOrStdout()
	// Refuse the certificate first: the front door rereads the file on the
	// next call, so the developer cannot start anything during the cleanup.
	if _, ok := devs[user]; ok {
		delete(devs, user)
		if err := saveSandboxHostDevelopers(devPath, devs); err != nil {
			return err
		}
		fmt.Fprintf(out, "Certificate of %s refused from now on.\n", user)
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(sandboxHostGatewayName)
	if err != nil {
		return err
	}
	defer client.Close()
	opCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return deleteSandboxDeveloperWorkspace(opCtx, out, client, user)
}

// sandboxWorkspaceClient is the part of openshell.Client that a workspace
// removal uses.
type sandboxWorkspaceClient interface {
	Sandboxes() openshell.SandboxInterface
	Providers() openshell.ProviderInterface
	Workspaces() openshell.WorkspaceInterface
}

// deleteSandboxDeveloperWorkspace deletes the developer's workspace and what
// it holds, in the order OpenShell needs: it refuses to delete a provider that
// a sandbox uses, and a workspace that still holds a provider or a profile.
func deleteSandboxDeveloperWorkspace(ctx context.Context, out io.Writer, client sandboxWorkspaceClient, user string) error {
	ws := sandboxDeveloperWorkspace(user)
	if _, err := client.Workspaces().Get(ctx, ws); openshell.IsNotFound(err) {
		fmt.Fprintf(out, "Workspace %s does not exist. %s is removed.\n", ws, user)
		return nil
	} else if err != nil {
		return fmt.Errorf("read workspace %s: %w", ws, err)
	}
	sbs, err := client.Sandboxes().ListAll(ctx, ws)
	if err != nil {
		return fmt.Errorf("list sandboxes of %s: %w", ws, err)
	}
	// A sandbox that OpenShell refuses to delete must not keep the credentials.
	var errs []error
	for _, sb := range sbs {
		if _, err := deleteSandboxIdempotent(ctx, client.Sandboxes(), ws, sb.Name); err != nil {
			errs = append(errs, fmt.Errorf("delete sandbox %s: %w", sb.Name, err))
			continue
		}
		fmt.Fprintf(out, "Deleted sandbox %s.\n", sb.Name)
	}
	providers, err := client.Providers().ListAll(ctx, ws)
	if err != nil {
		return fmt.Errorf("list providers of %s: %w", ws, err)
	}
	for _, p := range providers {
		if _, err := client.Providers().Delete(ctx, ws, p.Name, openshell.DeleteOptions{AllowMissing: true}); err != nil {
			errs = append(errs, fmt.Errorf("delete credential %s: %w", p.Name, err))
			continue
		}
		fmt.Fprintf(out, "Deleted credential %s.\n", p.Name)
	}
	if len(errs) == 0 {
		profiles, err := client.Providers().Profiles().ListAll(ctx, ws)
		if err != nil {
			return fmt.Errorf("list provider profiles of %s: %w", ws, err)
		}
		for _, p := range profiles {
			if p.Scope != "workspace" {
				continue // built in, or shared by the whole host
			}
			if _, err := client.Providers().Profiles().Delete(ctx, ws, p.ID, openshell.DeleteOptions{AllowMissing: true}); err != nil {
				errs = append(errs, fmt.Errorf("delete provider profile %s: %w", p.ID, err))
			}
		}
	}
	if _, err := client.Workspaces().RemoveMember(ctx, ws, user, openshell.DeleteOptions{AllowMissing: true}); err != nil {
		errs = append(errs, fmt.Errorf("remove %s from %s: %w", user, ws, err))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s has no access any more, but workspace %s is not empty:\n%w\nRun the same command again to finish", user, ws, err)
	}
	if _, err := client.Workspaces().Delete(ctx, ws, openshell.DeleteOptions{AllowMissing: true}); err != nil {
		return fmt.Errorf("delete workspace %s: %w", ws, err)
	}
	fmt.Fprintf(out, "Deleted workspace %s. %s is removed; enroll them again to give access back.\n", ws, user)
	return nil
}

func decodeSandboxEnrollRequest(line string) (*ecdsa.PublicKey, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil, errors.New("pass --request with the line the developer printed with `hoop sandbox enroll --request`")
	}
	if !strings.HasPrefix(line, sandboxEnrollRequestPrefix) {
		return nil, errors.New("--request is not an enrollment request: it starts with " + sandboxEnrollRequestPrefix)
	}
	der, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(line, sandboxEnrollRequestPrefix))
	if err != nil {
		return nil, errors.New("the enrollment request is damaged: copy it again, as one line")
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return nil, errors.New("the enrollment request is damaged: copy it again, as one line")
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("the enrollment request has a bad signature: %w", err)
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("the enrollment request must hold a P-256 ECDSA key, as `hoop sandbox enroll --request` makes")
	}
	return pub, nil
}

func loadSandboxCA(paths localSandboxPaths) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	pair, err := tls.LoadX509KeyPair(paths.CACert, paths.CAKey)
	if err != nil {
		return nil, nil, fmt.Errorf("read the host CA: %w", err)
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, nil, err
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("the host CA key is not an ECDSA key")
	}
	return cert, key, nil
}

func sandboxServerDNSNames(stack sandboxStackSpec) []string {
	names := []string{"localhost", "openshell", "openshell.localhost", "host.docker.internal", "host.containers.internal", "host.openshell.internal"}
	for _, n := range stack.ServerNames {
		if net.ParseIP(n) == nil && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

func sandboxServerIPs(stack sandboxStackSpec) []net.IP {
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	for _, n := range stack.ServerNames {
		if ip := net.ParseIP(n); ip != nil && !slices.ContainsFunc(ips, ip.Equal) {
			ips = append(ips, ip)
		}
	}
	return ips
}

// ensureSandboxServerCertNames re-issues only the server certificate when a
// new address is added, so enrolled developers keep their certificates.
func ensureSandboxServerCertNames(paths localSandboxPaths) (bool, error) {
	pair, err := tls.LoadX509KeyPair(paths.ServerCert, paths.ServerKey)
	if err != nil {
		return false, err
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return false, err
	}
	missing := false
	for _, n := range paths.Stack.ServerNames {
		if cert.VerifyHostname(n) != nil {
			missing = true
		}
	}
	if !missing {
		return false, nil
	}
	caCert, caKey, err := loadSandboxCA(paths)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC().Add(-5 * time.Minute)
	key, der, err := issueSignedECDSACert(caCert, caKey, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "openshell-server"},
		NotBefore:   now,
		NotAfter:    caCert.NotAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    sandboxServerDNSNames(paths.Stack),
		IPAddresses: sandboxServerIPs(paths.Stack),
	})
	if err != nil {
		return false, err
	}
	keyPEM, err := marshalECPrivateKeyPEM(key)
	if err != nil {
		return false, err
	}
	if _, err := writeFileAtomicIfChanged(paths.ServerKey, keyPEM, 0o600); err != nil {
		return false, err
	}
	if _, err := writeFileAtomicIfChanged(paths.ServerCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return false, err
	}
	return true, nil
}
