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
	sandboxHostWorkspace        = "default"
	sandboxEnrollPrefix         = "hoopsbx1."
	sandboxEnrollRequestPrefix  = "hoopreq1."
	sandboxResourcePrefix       = "hoop-resource-"
	sandboxGitHubProvider       = "hoop-github"
	sandboxGitHubProfileID      = "hoop-github"
	sandboxResourceHost         = defaultSandboxSidecarHost
	sandboxHostConfigFile       = "host.json"
	sandboxDefaultRemoteGateway = "hoop-remote"
)

// sandboxHostConfig is what `hoop sandbox host init` remembers between runs,
// so a re-run (after a reboot) needs no flags and enroll knows the address.
type sandboxHostConfig struct {
	Addresses     []string `json:"addresses"`
	SidecarConfig string   `json:"sidecar_config,omitempty"`
	// Profiles replaces the middleware's built-in profiles when set.
	Profiles string `json:"profiles,omitempty"`
}

func hostSandboxStack(cfg sandboxHostConfig) sandboxStackSpec {
	profiles := cfg.Profiles
	return sandboxStackSpec{GatewayName: sandboxHostGatewayName, Dir: "host", BindAddress: "0.0.0.0", ServerNames: cfg.Addresses, Profiles: &profiles, Hosted: true}
}

var sandboxHostFlags = struct {
	Addresses     []string
	SidecarConfig string
	Profiles      string
	Output        string
	Image         string
	Request       string
}{}

func newSandboxHostCmd() *cobra.Command {
	host := &cobra.Command{
		Use:   "host",
		Short: "Run sandboxes on this Linux host for remote developers",
		Long: `Turn a Linux host with Docker and systemd into a remote sandbox host.

The host runs the OpenShell gateway, the Hoop middleware and, with
--sidecar-config, a Hoop Sidecar that holds database credentials. An admin
sets every credential here. A developer's machine makes its own key and gets
a client certificate from ` + "`hoop sandbox host enroll`" + `; it holds no credential.`,
		Example: `  hoop sandbox host init --address sandbox.example.com
  hoop sandbox init claude --gateway hoop-host --image hoophq/sandbox-claude:latest --auth anthropic=login
  hoop sandbox host github
  hoop sandbox host enroll alice --request hoopreq1.MIIB...`,
	}

	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Start the sandbox host services, or restart them with new settings",
		Long: `Download OpenShell, create the host PKI, and install systemd user units for
the OpenShell gateway (port 17671 on every interface), the Hoop middleware
and the Hoop Sidecar. The units start at boot, restart after a crash, and
restart sandboxes that a reboot stopped. They need lingering on for this
account: sudo loginctl enable-linger <user>.

Safe to re-run: it reuses the PKI and the saved flags, and restarts only the
services whose settings changed.

--sidecar-config names a Hoop Sidecar config. Each listener must listen on
127.0.0.1; it becomes a resource that every sandbox on this host can reach
through OpenShell, from the client binary of its protocol only. A license or
control plane token goes in ~/.hoop/sandbox/host/sidecar.env (HOOP_LICENSE=...);
without one the sidecar runs the free plan.

--profiles names a middleware profiles file that replaces the built-in
masking of model traffic. It must define the profile ` + sandboxDLPProfile + `. Pass
--profiles "" to go back to the built-in default.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxHostInit,
	}
	initCmd.Flags().StringSliceVar(&sandboxHostFlags.Addresses, "address", nil, "DNS name or IP address developers use to reach this host (repeatable)")
	initCmd.Flags().StringVar(&sandboxHostFlags.SidecarConfig, "sidecar-config", "", "Hoop Sidecar config with the resources sandboxes may use")
	initCmd.Flags().StringVar(&sandboxHostFlags.Profiles, "profiles", "", "Middleware profiles file that replaces the built-in masking of model traffic")

	githubCmd := &cobra.Command{
		Use:   "github",
		Short: "Store the GitHub token that sandboxes use to clone and push",
		Long: `Store a GitHub token in OpenShell. Sandboxes get a placeholder; OpenShell puts
the token on requests to github.com and api.github.com only. A sandbox can
push only to the repository it cloned.

The token comes from GITHUB_TOKEN, or a prompt. Use a fine-grained token,
or a GitHub App token, limited to the repositories developers work on.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxHostGitHub,
	}

	enrollCmd := &cobra.Command{
		Use:   "enroll <developer> --request <line>",
		Short: "Sign a developer's enrollment request",
		Long: `Sign the request a developer printed with ` + "`hoop sandbox enroll --request`" + `
and print the line that finishes their enrollment. The developer's machine
made the private key and keeps it; neither line holds a secret.

The certificate names the developer and expires in one year.`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE:         runSandboxHostEnroll,
	}
	enrollCmd.Flags().StringVar(&sandboxHostFlags.Request, "request", "", "Enrollment request from `hoop sandbox enroll --request`")
	enrollCmd.Flags().StringVar(&sandboxHostFlags.Image, "image", "", "Sandbox image for the developer (defaults to the image in ~/.hoop/sandbox/claude.json)")

	statusCmd := &cobra.Command{
		Use:          "status",
		Short:        "Show the sandbox host services",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxHostStatus,
	}
	statusCmd.Flags().StringVarP(&sandboxHostFlags.Output, "output", "o", "table", "Output format. One of: (table|json)")

	stopCmd := &cobra.Command{
		Use:          "stop",
		Short:        "Stop the sandbox host services",
		Long:         "Stop the gateway, middleware and sidecar, and keep them off at boot. Sandboxes stop answering until the next `hoop sandbox host init`.",
		Example:      "  hoop sandbox host stop",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxHostStop,
	}

	runCmd := &cobra.Command{
		Use:          "run <gateway|middleware|sidecar>",
		Short:        "Run one host service in the foreground, for its systemd unit",
		Hidden:       true,
		Args:         cobra.ExactArgs(1),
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
	host.AddCommand(initCmd, githubCmd, enrollCmd, statusCmd, stopCmd, runCmd, resumeCmd)
	return host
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

func runSandboxHostInit(cmd *cobra.Command, _ []string) error {
	if runtime.GOOS != "linux" {
		return errors.New("run `hoop sandbox host init` on the Linux host. On a Mac, use `hoop sandbox enroll`")
	}
	saved, err := loadSandboxHostConfig()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cfg := saved
	if len(sandboxHostFlags.Addresses) > 0 {
		cfg.Addresses = nil
		for _, a := range sandboxHostFlags.Addresses {
			if a = strings.TrimSpace(a); a != "" {
				cfg.Addresses = append(cfg.Addresses, a)
			}
		}
	}
	if len(cfg.Addresses) == 0 {
		return errors.New("pass --address with the DNS name or IP address developers use to reach this host")
	}
	for _, a := range cfg.Addresses {
		if strings.ContainsAny(a, "/: \t") {
			return fmt.Errorf("invalid --address %q: give a DNS name or an IP address, without a scheme or port", a)
		}
	}
	if cmd.Flags().Changed("sidecar-config") {
		cfg.SidecarConfig = strings.TrimSpace(sandboxHostFlags.SidecarConfig)
		if cfg.SidecarConfig != "" {
			if abs, err := filepath.Abs(cfg.SidecarConfig); err == nil {
				cfg.SidecarConfig = abs
			}
		}
	}

	if cmd.Flags().Changed("profiles") {
		cfg.Profiles = strings.TrimSpace(sandboxHostFlags.Profiles)
		if cfg.Profiles != "" {
			if abs, err := filepath.Abs(cfg.Profiles); err == nil {
				cfg.Profiles = abs
			}
		}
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
		listeners, err = loadSandboxHostListeners(cfg.SidecarConfig)
		if err != nil {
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

	paths, _, err := prepareSandboxStack(ctx, out, hostSandboxStack(cfg))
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
	syncCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	names, err := syncSandboxHostResources(syncCtx, client, listeners)
	if err != nil {
		return err
	}
	for _, n := range names {
		fmt.Fprintf(out, "Resource %s published to sandboxes.\n", n)
	}

	fmt.Fprintf(out, "Model traffic masking: %s.\n", sandboxProfilesLabel(cfg.Profiles))

	endpoint := fmt.Sprintf("https://%s:%d", cfg.Addresses[0], sandboxLocalGatewayPort)
	fmt.Fprintf(out, `
Sandbox host ready at %s.

Next steps on this host:
  1. Model credential, an Anthropic API key (needs a terminal):
       hoop sandbox init claude --gateway %s --image <image> --auth anthropic=api-key
     or a Claude account: the same with --auth anthropic=login
  2. GitHub token (needs a terminal):  hoop sandbox host github
  3. Each developer runs `+"`hoop sandbox enroll --request`"+` and sends you a line to run here.

Open TCP port %d to developers, or to 35.235.240.0/20 for a Google IAP
tunnel. The services start at boot. Status: hoop sandbox host status
`, endpoint, sandboxHostGatewayName, sandboxLocalGatewayPort)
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

// syncSandboxHostResources makes the gateway's resource providers match the
// sidecar listeners and returns their names.
func syncSandboxHostResources(ctx context.Context, client *openshell.Client, listeners []daemon.ListenerConfig) ([]string, error) {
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
		if _, _, err := upsertSandboxProfile(ctx, client.Providers().Profiles(), sandboxHostWorkspace, profile, "hoop:sidecar"); err != nil {
			return nil, err
		}
		if _, err := writeSandboxProviderCredentials(ctx, client.Providers(), sandboxHostWorkspace, profile.ID, profile.ID, nil, nil, true); err != nil {
			return nil, err
		}
		names = append(names, profile.ID)
	}
	existing, err := client.Providers().ListAll(ctx, sandboxHostWorkspace)
	if err != nil {
		return nil, fmt.Errorf("list providers: %w", err)
	}
	for _, p := range existing {
		if strings.HasPrefix(p.Name, sandboxResourcePrefix) && !want[p.Name] {
			if _, err := client.Providers().Delete(ctx, sandboxHostWorkspace, p.Name, openshell.DeleteOptions{AllowMissing: true}); err != nil {
				return nil, fmt.Errorf("remove resource %s: %w", p.Name, err)
			}
		}
	}
	return names, nil
}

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

func runSandboxHostGitHub(cmd *cobra.Command, _ []string) error {
	token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
	if token == "" {
		prompt := newSandboxTerminalPrompter(cmd)
		if prompt == nil {
			return errors.New("set GITHUB_TOKEN, or run this command in a terminal to type the token")
		}
		var err error
		if token, err = prompt.ReadSecret("GitHub token (input hidden): "); err != nil {
			return fmt.Errorf("read the GitHub token: %w", err)
		}
	}
	if token == "" {
		return errors.New("set GITHUB_TOKEN or type the token")
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(sandboxHostGatewayName)
	if err != nil {
		return fmt.Errorf("connect to the host gateway: %w. Run `hoop sandbox host init` first", err)
	}
	defer client.Close()
	opCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	profile, _, err := upsertSandboxProfile(opCtx, client.Providers().Profiles(), sandboxHostWorkspace, sandboxGitHubProfile(), "hoop:github")
	if err != nil {
		return err
	}
	if _, err := upsertSandboxProviderCredentials(opCtx, client.Providers(), sandboxHostWorkspace, sandboxGitHubProvider, profile.ID, map[string]string{"GITHUB_TOKEN": token}); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "GitHub token saved in provider %s. New sandboxes get a placeholder, never the token.\n", sandboxGitHubProvider)
	return nil
}

// sandboxEnrollment is what a developer's machine keeps: the gateway address
// and a client certificate. Credentials stay on the host.
type sandboxEnrollment struct {
	Version   int      `json:"v"`
	User      string   `json:"user"`
	Endpoint  string   `json:"endpoint"`
	CA        string   `json:"ca"`
	Cert      string   `json:"cert"`
	Workspace string   `json:"workspace"`
	Image     string   `json:"image"`
	Providers []string `json:"providers"`
}

var sandboxUserRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

func runSandboxHostEnroll(cmd *cobra.Command, args []string) error {
	user := strings.ToLower(strings.TrimSpace(args[0]))
	if !sandboxUserRE.MatchString(user) {
		return fmt.Errorf("invalid developer name %q: use up to 31 lowercase letters, digits and dashes", args[0])
	}
	pub, err := decodeSandboxEnrollRequest(sandboxHostFlags.Request)
	if err != nil {
		return err
	}
	cfg, err := loadSandboxHostConfig()
	if err != nil {
		return fmt.Errorf("read the host config: %w. Run `hoop sandbox host init` first", err)
	}
	paths, err := resolveSandboxStackPaths(hostSandboxStack(cfg))
	if err != nil {
		return err
	}
	image := strings.TrimSpace(sandboxHostFlags.Image)
	providers := []string{}
	if layoutProfile, _, err := loadSandboxLaunchProfile(sandboxAgents["claude"], filepath.Join(paths.SandboxDir, "claude.json")); err == nil {
		if image == "" {
			image = layoutProfile.Image
		}
		providers = append(providers, firstNonEmpty(layoutProfile.Provider))
	}
	if image == "" || len(providers) == 0 || providers[0] == "" {
		return errors.New("set the model credential first: hoop sandbox init claude --gateway " + sandboxHostGatewayName + " --image <image> --auth anthropic=login")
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
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: user, OrganizationalUnit: []string{"openshell-user"}},
		NotBefore:    now,
		NotAfter:     now.AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, caCert, pub, caKey)
	if err != nil {
		return fmt.Errorf("issue the client certificate: %w", err)
	}
	caPEM, err := os.ReadFile(paths.CACert)
	if err != nil {
		return err
	}
	bundle := sandboxEnrollment{
		Version:   1,
		User:      user,
		Endpoint:  fmt.Sprintf("https://%s:%d", cfg.Addresses[0], sandboxLocalGatewayPort),
		CA:        string(caPEM),
		Cert:      string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Workspace: sandboxHostWorkspace,
		Image:     image,
		Providers: providers,
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		return err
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

// decodeSandboxEnrollRequest returns the public key of a request line after
// it checks the request's self-signature, so a typo cannot be signed.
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

// stopSandboxHostLegacyProcesses stops processes that a host init before the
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

func sandboxHostPaths() (localSandboxPaths, sandboxHostConfig, error) {
	cfg, err := loadSandboxHostConfig()
	if err != nil {
		return localSandboxPaths{}, cfg, err
	}
	paths, err := resolveSandboxStackPaths(hostSandboxStack(cfg))
	return paths, cfg, err
}

// runSandboxHostService runs one service in the foreground for its unit.
func runSandboxHostService(cmd *cobra.Command, args []string) error {
	paths, cfg, err := sandboxHostPaths()
	if err != nil {
		return fmt.Errorf("read the host config: %w. Run `hoop sandbox host init` first", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	switch args[0] {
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
		// A license or token from sidecar.env wins. Without one the sidecar
		// runs the free plan standalone instead of waiting for a login.
		if os.Getenv("HOOP_LICENSE") == "" && os.Getenv(daemon.SidecarTokenEnv) == "" {
			sargs = append(sargs, "--free-standalone")
		}
		return execSandboxService(exe, sargs, nil)
	}
	return fmt.Errorf("unknown service %q: use gateway, middleware or sidecar", args[0])
}

// runSandboxHostResume starts again the sandboxes a host restart left in
// Error. A sandbox the developer stopped stays stopped.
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
	listCtx, cancel := context.WithTimeout(ctx, time.Minute)
	sbs, err := client.Sandboxes().ListAll(listCtx, sandboxHostWorkspace, openshell.ListOptions{LabelSelector: sandboxManagedSelector})
	cancel()
	if err != nil {
		return fmt.Errorf("list sandboxes: %w", err)
	}
	var errs []error
	for _, sb := range sbs {
		if sb.Status.Phase != types.SandboxError {
			continue
		}
		if err := resumeSandbox(ctx, out, client, sandboxHostWorkspace, sb); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sb.Name, err))
		}
	}
	return errors.Join(errs...)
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
	units := writeSandboxUnitStatus(ctx, sandboxHostUnitNames(cfg.SidecarConfig != ""))
	gwHealthy := localGatewayHealthy(ctx, sandboxHostGatewayName)
	endpoint := fmt.Sprintf("https://%s:%d", firstNonEmpty(cfg.Addresses...), sandboxLocalGatewayPort)
	if format == "json" {
		svc := map[string]any{}
		for _, u := range units {
			svc[u[0]] = map[string]string{"state": u[1], "enabled": u[2]}
		}
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetEscapeHTML(false)
		return enc.Encode(map[string]any{
			"endpoint": endpoint, "profiles": sandboxProfilesLabel(cfg.Profiles), "sidecar_config": cfg.SidecarConfig,
			"gateway_healthy": gwHealthy, "services": svc, "audit_log": paths.AuditLog,
		})
	}
	w := cmd.OutOrStdout()
	fmt.Fprintln(w, styles.RenderTable([]string{"SERVICE", "STATE", "AT BOOT"}, units))
	gw := "not answering"
	if gwHealthy {
		gw = "answering"
	}
	fmt.Fprintf(w, "Gateway %s: %s. Model traffic masking: %s.\nAudit log: %s\n", endpoint, gw, sandboxProfilesLabel(cfg.Profiles), paths.AuditLog)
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
